package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/modelcatalog"
)

func (f *fixture) availability(t *testing.T, engines ...string) {
	t.Helper()
	if engines == nil {
		engines = []string{}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.RequestURI() != "/control/availability" || r.Header.Get("Authorization") != "Bearer control-key" {
			t.Errorf("unexpected discovery %s %s", r.Method, r.URL)
		}
		reply(w, 200, object{"engines": engines, "account_id": "private", "base_url": "https://private", "credential": "private"})
	}))
	t.Cleanup(upstream.Close)
	f.admin = newAdminClient(upstream.URL, "control-key")
}

func TestProviderCatalogAndAdmission(t *testing.T) {
	f := setup(t)
	a := f.register(t, "admin")
	u := f.register(t, "other")
	f.availability(t, "codex", "antigravity", "unknown")
	thread := "/api/threads/" + f.create(t, u)
	const path = "/api/admin/providers/codex/models"
	const update = `{"revision":0,"hidden_models":["gpt-5.3-codex"],"custom_models":[{"id":"vendor/custom","name":"New option"}]}`
	f.call(t, u, "GET", path, "", 403)
	f.call(t, u, "PUT", path, update, 403)
	f.call(t, a, "GET", "/api/admin/providers/unknown/models", "", 400)
	initial := f.call(t, a, "GET", path, "", 200)
	contains(t, initial, true, `"revision":0`, `"available":true`, `"hidden":false`, `"gpt-5.4"`)
	contains(t, f.call(t, a, "GET", "/api/admin/providers/grok/models", "", 200), true, `"available":false`, `"grok-4.6"`)
	for _, body := range []string{"null", `{"custom_models":[{"id":"gpt-5.4"}]}`, `{"custom_models":[{"id":"-x"}]}`, `{"custom_models":[{"id":"x","efforts":["high"]}]}`} {
		f.call(t, a, "PUT", path, body, 400)
	}
	f.call(t, a, "PUT", "/api/admin/providers/antigravity/models", update, 400)
	updated := f.call(t, a, "PUT", path, update, 200)
	contains(t, updated, true, `"revision":1`, `"hidden":true`, `"custom":true`, `"New option"`)
	f.call(t, a, "PUT", path, update, 409)
	if got := f.call(t, a, "GET", path, "", 200); got != updated {
		t.Fatal(got)
	}
	bootstrap := func() string { return f.call(t, u, "GET", "/api/bootstrap", "", 200) }
	contains(t, bootstrap(), true, `"model_catalog":[]`, `"allowed_models":[]`)
	start := func(model, effort string, status int) {
		t.Helper()
		body := fmt.Sprintf(`{"prompt":"test","model":%q,"effort":%q}`, model, effort)
		out := f.call(t, u, "POST", thread+"/turns", body, status)
		contains(t, out, false, `"model":`, `"effort":`, "vendor/custom", "xhigh")
		if status == 202 {
			spec := <-f.rt.runs
			check(t, f.turns.CancelTurn(u.ID, spec.TurnID))
		}
	}
	start("codex:gpt-5.4", "", 400)
	start("", "high", 400)
	start("auto", "low", 400)
	start("auto", "", 202)
	f.call(t, a, "PUT", "/api/admin/policy", `{"policy":{"allow_model_selection":true}}`, 200)
	data := bootstrap()
	contains(t, data, false, "private", "https://", "hidden", "gpt-5.3-codex", "claude", "grok", "unknown")
	contains(t, data, true, "codex:gpt-5.4", "codex:vendor/custom", "antigravity:gemini-2.5-pro")
	var got struct {
		Catalog []modelcatalog.ProviderCatalog `json:"model_catalog"`
		Allowed []string                       `json:"allowed_models"`
	}
	check(t, json.Unmarshal([]byte(data), &got))
	if len(got.Catalog) != 2 || !slices.Equal(got.Allowed, modelcatalog.Modes(got.Catalog)) {
		t.Fatal(got)
	}
	for _, model := range []string{"codex", "codex:missing", "codex:gpt-5.3-codex", "grok:grok-4.6", "codex:gpt-5.4:more"} {
		start(model, "", 400)
	}
	for _, model := range []string{"", "auto", "antigravity:gemini-2.5-pro", "codex:vendor/custom"} {
		start(model, "high", 400)
	}
	start("codex:gpt-5.4", "--flag", 400)
	start("codex:gpt-5.4", "ultra", 400)
	start("codex:gpt-5.4", "xhigh", 202)
	start("codex:vendor/custom", "", 202)
	contains(t, f.call(t, u, "GET", thread, "", 200), false, "xhigh", "vendor/custom")
	f.call(t, a, "PUT", path, `{"revision":1,"hidden_models":["vendor/custom"],"custom_models":[{"id":"vendor/custom"}]}`, 200)
	start("codex:vendor/custom", "", 400)
	start("codex:gpt-5.3-codex", "", 202)
	f.availability(t)
	contains(t, bootstrap(), true, `"model_catalog":[]`, `"allowed_models":[]`)
	start("codex:gpt-5.4", "", 400)
}

func TestPolicyOnlyUpdatePreservesCompatibilityList(t *testing.T) {
	f := setup(t)
	a := f.register(t, "admin")
	const path = "/api/admin/policy"
	f.call(t, a, "PUT", path, `{"policy":{},"allowed_models":["codex"]}`, 200)
	out := f.call(t, a, "PUT", path, `{"policy":{"allow_model_selection":true}}`, 200)
	contains(t, out, true, `"allow_model_selection":true`, `"allowed_models":["codex"]`)
	// C1 is unavailable. Explicit selection must fail closed.
	contains(t, f.call(t, a, "GET", "/api/bootstrap", "", 200), true, `"model_catalog":[]`, `"allowed_models":[]`)
}
