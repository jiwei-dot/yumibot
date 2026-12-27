package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/modelcatalog"
)

const harnessCallback = "/oauth/callback?code=private-c&state=private-s"

type harnessProvider struct {
	model          modelcatalog.ModelOption
	mode, callback string
}

func harnessGateway(t *testing.T, engines []contract.EngineKind, providers map[contract.EngineKind]harnessProvider) *adminClient {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /control/availability", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, object{"engines": engines})
	})
	mux.HandleFunc("GET /control/models/{engine}", func(w http.ResponseWriter, r *http.Request) {
		provider, ok := providers[contract.EngineKind(r.PathValue("engine"))]
		if !ok {
			http.NotFound(w, r)
			return
		}
		reply(w, 200, object{"models": []modelcatalog.ModelOption{provider.model}})
	})
	mux.HandleFunc("POST /control/oauth/start", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Engine contract.EngineKind `json:"engine_family"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || !slices.Contains(engines, in.Engine) {
			http.Error(w, "invalid engine", 400)
			return
		}
		p := providers[in.Engine]
		out := object{"flow_id": "flow-" + string(in.Engine), "mode": p.mode}
		if p.mode == "device" {
			out["verification_uri"], out["user_code"] = "https://login.example/device", "ABCD"
		} else {
			out["callback_kind"], out["authorize_url"] = p.callback, "https://login.example/authorize"
			out["state"] = "private-s"
		}
		reply(w, 200, out)
	})
	mux.HandleFunc("POST /control/oauth/complete", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Flow     string `json:"flow_id"`
			Callback string `json:"callback_url"`
			Code     string `json:"code"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			http.Error(w, "invalid completion", 400)
			return
		}
		name, ok := strings.CutPrefix(in.Flow, "flow-")
		eng := contract.EngineKind(name)
		if !ok || !slices.Contains(engines, eng) ||
			(providers[eng].callback == "url" && in.Callback != "http://127.0.0.1:53682"+harnessCallback) ||
			(providers[eng].callback == "code" && in.Code != "private-c") {
			http.Error(w, "invalid handoff", 400)
			return
		}
		reply(w, 200, object{"status": "healthy", "engine_family": eng, "account_id": "account-" + name})
	})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer control-key" {
			t.Error("missing C1 authorization")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	return newAdminClient(upstream.URL, "control-key")
}

func TestAllHarnessesEndToEndMatrix(t *testing.T) {
	engines := modelcatalog.Engines()
	if len(engines) == 0 {
		t.Fatal("empty engine catalog")
	}
	// Only C1 responses are provider-specific. The catalog drives discovery
	// and every assertion, so a missing fixture cannot skip a new harness.
	providers := map[contract.EngineKind]harnessProvider{
		contract.EngineClaude:      {modelcatalog.ModelOption{ID: "claude-opus-4-6", Efforts: []string{"low", "medium", "high", "max"}, DefaultEffort: "high"}, "pkce", "code"},
		contract.EngineCodex:       {modelcatalog.ModelOption{ID: "gpt-5.4", Efforts: []string{"high", "xhigh"}, DefaultEffort: "high"}, "device", ""},
		contract.EngineGrok:        {modelcatalog.ModelOption{ID: "grok-4.3-reasoning", Efforts: []string{"low", "medium", "high"}}, "device", ""},
		contract.EngineAntigravity: {modelcatalog.ModelOption{ID: "gemini-2.5-pro"}, "code", "code"},
		contract.EngineDSH:         {modelcatalog.ModelOption{ID: "deepseek-v4-pro", Efforts: []string{"off", "low", "high", "max"}, DefaultEffort: "high"}, "pkce", "url"},
	}
	for _, eng := range engines {
		if providers[eng].model.ID == "" || providers[eng].mode == "" {
			t.Fatalf("missing C1 model and OAuth fixture for %s", eng)
		}
	}
	f := setup(t)
	f.admin = harnessGateway(t, engines, providers)
	admin := f.register(t, "admin")
	f.call(t, admin, "PUT", "/api/admin/policy", `{"policy":{"allow_model_selection":true,"allow_multi_agent":true}}`, 200)

	// Both C4 calls must be authorized against a running turn.
	f.call(t, admin, "POST", "/api/threads/"+f.create(t, admin)+"/turns", `{"prompt":"run"}`, 202)
	root := <-f.rt.runs
	t.Cleanup(func() { _ = f.turns.CancelTurn(admin.ID, root.TurnID) })
	mcp := func(body string, result any) {
		t.Helper()
		r := httptest.NewRequest("POST", "/internal/mcp", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer ticket-"+root.TurnID)
		w := httptest.NewRecorder()
		f.internal.ServeHTTP(w, r)
		var envelope struct{ Result json.RawMessage }
		check(t, json.Unmarshal(w.Body.Bytes(), &envelope))
		if w.Code != 200 || envelope.Result == nil {
			t.Fatalf("MCP %s: %d %s", body, w.Code, w.Body)
		}
		check(t, json.Unmarshal(envelope.Result, result))
	}
	var bootstrap struct {
		Catalog []modelcatalog.ProviderCatalog `json:"model_catalog"`
	}
	check(t, json.Unmarshal([]byte(f.call(t, admin, "GET", "/api/bootstrap", "", 200)), &bootstrap))
	var list struct {
		Tools []struct {
			Name        string
			InputSchema struct {
				Properties map[string]struct{ Enum []contract.EngineKind }
			}
		}
	}
	mcp(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, &list)
	var enum []contract.EngineKind
	for _, tool := range list.Tools {
		if tool.Name == "delegate_task" {
			enum = tool.InputSchema.Properties["engine"].Enum
		}
	}
	var caps struct {
		StructuredContent struct {
			Providers []modelcatalog.ProviderCatalog
		}
	}
	mcp(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"orchestrator_capabilities","arguments":{}}}`, &caps)

	for _, eng := range engines {
		t.Run(string(eng), func(t *testing.T) {
			want := providers[eng]
			var provider modelcatalog.ProviderCatalog
			data := f.call(t, admin, "GET", "/api/admin/providers/"+string(eng)+"/models", "", 200)
			check(t, json.Unmarshal([]byte(data), &provider))
			for layer, catalog := range map[string][]modelcatalog.ProviderCatalog{
				"admin":                     {provider},
				"bootstrap":                 bootstrap.Catalog,
				"orchestrator_capabilities": caps.StructuredContent.Providers,
			} {
				i := slices.IndexFunc(catalog, func(p modelcatalog.ProviderCatalog) bool { return p.Engine == eng })
				if i < 0 || !catalog[i].Available || !slices.ContainsFunc(catalog[i].Models, func(m modelcatalog.ModelOption) bool {
					return !m.Hidden && m.ID == want.model.ID && slices.Equal(m.Efforts, want.model.Efforts) && m.DefaultEffort == want.model.DefaultEffort
				}) {
					t.Errorf("%s: missing available %s model %+v in %+v", layer, eng, want.model, catalog)
				}
			}
			if !slices.Contains(enum, eng) {
				t.Errorf("delegate_task engine enum missing %s: %v", eng, enum)
			}
			checkHarnessOAuth(t, f, admin, eng, want)
		})
	}
}

func checkHarnessOAuth(t *testing.T, f *fixture, admin browser, eng contract.EngineKind, want harnessProvider) {
	t.Helper()
	var start struct {
		Flow            string `json:"flow_id"`
		Mode            string
		Callback        string `json:"callback_kind"`
		State           string
		AuthorizeURL    string `json:"authorize_url"`
		VerificationURI string `json:"verification_uri"`
		UserCode        string `json:"user_code"`
	}
	body := fmt.Sprintf(`{"engine_family":%q,"pool_id":"pool"}`, eng)
	data := f.call(t, admin, "POST", "/api/admin/oauth/start", body, 200)
	check(t, json.Unmarshal([]byte(data), &start))
	if start.Flow != "flow-"+string(eng) || start.Mode != want.mode || start.Callback != want.callback ||
		(start.Mode == "device" && (start.VerificationURI == "" || start.UserCode == "")) ||
		(start.Mode != "device" && start.AuthorizeURL == "") {
		t.Fatalf("unexpected OAuth start: %s", data)
	}
	completion := object{"flow_id": start.Flow}
	switch start.Callback {
	case "url":
		if start.State != "private-s" {
			t.Fatal("missing loopback state")
		}
		w := request(t, f.public, browser{}, "GET", harnessCallback, "", 200)
		h := w.Header()
		nonce := regexp.MustCompile(`script-src 'nonce-([^']+)'`).FindStringSubmatch(h.Get("Content-Security-Policy"))
		if h.Get("Cache-Control") != "no-store" || h.Get("Referrer-Policy") != "no-referrer" ||
			nonce == nil || !strings.Contains(w.Body.String(), `<script nonce="`+nonce[1]+`">`) {
			t.Fatalf("invalid loopback protections: %v", h)
		}
		contains(t, fmt.Sprint(h, w.Body.String()), false, "private-c", "private-s")
		completion["callback_url"] = "http://127.0.0.1:53682" + harnessCallback
	case "code":
		completion["code"] = "private-c"
	}
	payload, err := json.Marshal(completion)
	check(t, err)
	data = f.call(t, admin, "POST", "/api/admin/oauth/complete", string(payload), 200)
	var done struct {
		Engine contract.EngineKind `json:"engine_family"`
		Status string
	}
	check(t, json.Unmarshal([]byte(data), &done))
	if done.Engine != eng || done.Status != "healthy" {
		t.Fatalf("unexpected OAuth completion: %s", data)
	}
}
