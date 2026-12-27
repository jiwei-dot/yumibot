package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
	"github.com/jiwei/agent-sandbox/internal/modelcatalog"
)

func getModels(t *testing.T, h http.Handler, suffix string) []modelcatalog.ModelOption {
	t.Helper()
	w := send(h, "GET", "/control/models/"+suffix, "admin", "")
	var result struct{ Models []modelcatalog.ModelOption }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Models == nil {
		t.Fatalf("invalid response %d: %s", w.Code, w.Body.String())
	}
	return result.Models
}

func TestCodexSubscriptionModels(t *testing.T) {
	s, lease := testServer(t)
	h := s.Control("admin")
	if send(h, "GET", "/control/models/codex", lease, "").Code != 401 || send(h, "GET", "/control/models/unknown", "admin", "").Code != 400 {
		t.Fatal("C1 authentication or engine validation")
	}
	add(t, s, "key", contract.EngineCodex, contract.AuthAPIKey, 100)
	a := store.Account{ID: "sub", PoolID: "p", Engine: contract.EngineCodex, Auth: contract.AuthOAuthSubscription, BaseURL: "https://chatgpt.com/backend-api/codex"}
	if err := s.db.PutAccount(a, &store.Credential{AccessToken: "private-token", ChatGPTAccountID: "acct"}); err != nil {
		t.Fatal(err)
	}
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.String() != "https://chatgpt.com/backend-api/codex/models?client_version=0.180.0" ||
			r.Header.Get("Authorization") != "Bearer private-token" || r.Header.Get("ChatGPT-Account-Id") != "acct" || r.Header.Get("Originator") != "codex_cli_rs" {
			t.Errorf("bad Codex request %s", r.URL)
		}
		return response(200, `{"models":[
			{"slug":"gpt-7-codex","priority":8,"additional_speed_tiers":["fast"]},
			{"slug":"secret","visibility":"hide"},
			{"slug":"--unsafe"},{"slug":"contains space"},{"slug":"bad:id"},
			{"slug":"live","display_name":"Live model","priority":1,"visibility":"list","service_tiers":[{"id":"priority"}],
			 "supported_reasoning_levels":["minimal",{"effort":"LOW"},"medium",{"effort":"high"},"xhigh","high","--flag",{"evil":"high"}],
			 "default_reasoning_level":"HIGH"},
			{"id":"other","priority":1,"default_reasoning_level":"--bad"},
			{"slug":"live","priority":4}
		]}`), nil
	})
	got := getModels(t, h, "codex")
	if len(got) != 3 || got[0].ID != "live" || got[0].Name != "Live model" || !got[0].FastMode ||
		!slices.Equal(got[0].Efforts, []string{"minimal", "low", "medium", "high", "xhigh"}) || got[0].DefaultEffort != "high" ||
		got[1].ID != "other" || got[1].DefaultEffort != "" || got[1].FastMode || got[2].Name != "GPT-7 Codex" || !got[2].FastMode {
		t.Fatal(got)
	}
}

func checkGrokModelsRequest(t *testing.T, r *http.Request) {
	t.Helper()
	want := grokSubscriptionHeaders()
	want.Set("Accept", "*/*")
	if r.Method != "GET" || r.URL.String() != "https://cli-chat-proxy.grok.com/v1/models" || !reflect.DeepEqual(r.Header, want) {
		t.Errorf("unexpected Grok models request %s %s %v", r.Method, r.URL, r.Header)
	}
}

func TestGrokSubscriptionModels(t *testing.T) {
	s, _ := testServer(t)
	h := s.Control("admin")
	a := store.Account{ID: "sub", PoolID: "p", Engine: contract.EngineGrok, Auth: contract.AuthOAuthSubscription, BaseURL: "https://api.x.ai/v1"}
	if err := s.db.PutAccount(a, &store.Credential{AccessToken: "fixture-access"}); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"data", "models"} {
		s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			checkGrokModelsRequest(t, r)
			return response(200, fmt.Sprintf(`{"%s":[{"id":"grok-%s"}]}`, field, field)), nil
		})
		if got := getModels(t, h, "grok?refresh=1"); len(got) != 1 || got[0].ID != "grok-"+field {
			t.Fatalf("unexpected models for %s: %v", field, got)
		}
	}
}

func TestLiveModelProviders(t *testing.T) {
	s, _ := testServer(t)
	h := s.Control("admin")
	add(t, s, "open", contract.EngineCodex, contract.AuthAPIKey, 1)
	add(t, s, "claude", contract.EngineClaude, contract.AuthOAuthSubscription, 1)
	add(t, s, "xai", contract.EngineGrok, contract.AuthAPIKey, 1)
	add(t, s, "gemini", contract.EngineAntigravity, contract.AuthAPIKey, 1)
	add(t, s, "private-api", contract.EngineDSH, contract.AuthAPIKey, 1)
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if _, ok := r.Context().Deadline(); !ok || r.Method != "GET" || r.Header.Get("Accept") != "application/json" {
			t.Error("unbounded or invalid request")
		}
		if r.Header.Get("X-Api-Key") == "key-private-api" {
			checkDSHAuth(t, r, false, "/models")
			return response(200, dshListing), nil
		}
		if r.Header.Get("X-Goog-Api-Key") == "key-gemini" {
			switch r.URL.RequestURI() {
			case "/v1beta/models":
				return response(200, `{"models":[{"name":"models/gemini-live","displayName":"Live Gemini","supportedGenerationMethods":["countTokens","generateContent"]},
					{"name":"models/embed","supportedGenerationMethods":["embedContent"]},{"name":"models/imagen-1","supportedGenerationMethods":["generateContent"]},
					{"name":"models/aqa","supportedGenerationMethods":["generateContent"]},{"name":"models/veo-2","supportedGenerationMethods":["generateContent"]},
					{"name":"models/bad/slug","supportedGenerationMethods":["generateContent"]}],"nextPageToken":"two+"}`), nil
			case "/v1beta/models?pageToken=two%2B":
				return response(200, `{"models":[{"name":"models/gemini-next","supportedGenerationMethods":["generateContent"]}]}`), nil
			}
		}
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected URL %s", r.URL)
		}
		switch r.Header.Get("Authorization") {
		case "Bearer key-open":
			return response(200, `{"data":[{"id":"gpt-7-mini"},{"id":"o4-mini"},{"id":"codex-live"},{"id":"text-embedding-3-small"},{"id":"whisper-1"},{"id":"tts-1"},{"id":"gpt-7-audio-preview"},{"id":"dall-e-3"},{"id":"omni-moderation-latest"},{"id":"gpt-image-1"},{"id":"gpt-4o-transcribe"}]}`), nil
		case "Bearer access-claude":
			if r.Header.Get("Anthropic-Version") != "2023-06-01" || !strings.Contains(r.Header.Get("Anthropic-Beta"), "oauth-") {
				t.Error("missing OAuth headers")
			}
			if r.URL.Query().Get("after_id") == "last" {
				return response(200, `{"data":[{"id":"claude-haiku-4-5"},{"id":"claude-opus-4-5-20251101"},{"id":"claude-sonnet-5-5"}]}`), nil
			}
			return response(200, `{"data":[{"id":"claude-sonnet-4-6","display_name":"Sonnet Live"},{"id":"claude-sonnet-4-5"}],"has_more":true,"last_id":"last"}`), nil
		case "Bearer key-xai":
			return response(200, `{"data":[{"id":"grok-4-fast-reasoning","name":"Fast"},{"id":"grok-4-fast-non-reasoning"},{"id":"grok-2-image"},{"id":"grok-imagine"},{"id":"grok-video"}]}`), nil
		}
		t.Error("unexpected credentials")
		return response(500, ""), nil
	})
	if got := getModels(t, h, "codex"); len(got) != 3 || got[0].Name != "GPT-7 Mini" || got[1].ID != "o4-mini" || got[2].ID != "codex-live" || got[0].FastMode {
		t.Fatal(got)
	}
	if got := getModels(t, h, "claude"); len(got) != 5 || got[0].Name != "Sonnet Live" || !slices.Equal(got[0].Efforts, []string{"low", "medium", "high", "max"}) || len(got[1].Efforts) != 0 || len(got[2].Efforts) != 0 || len(got[3].Efforts) != 3 || !slices.Contains(got[4].Efforts, "xhigh") {
		t.Fatal(got)
	}
	if got := getModels(t, h, "grok"); len(got) != 2 || got[0].Name != "Fast" || !slices.Equal(got[0].Efforts, []string{"low", "medium", "high"}) || len(got[1].Efforts) != 0 {
		t.Fatal(got)
	}
	if got := getModels(t, h, "antigravity"); len(got) != 2 || got[0].Name != "Live Gemini" || got[0].ID != "gemini-live" || got[1].ID != "gemini-next" {
		t.Fatal(got)
	}
	if got := getModels(t, h, "dsh"); len(got) != 2 || got[0].ID != "deepseek-flash" || got[1].ID != "deepseek-v4-pro" {
		t.Fatal(got)
	}
}

func TestModelDiscoveryFailureLog(t *testing.T) {
	s, _ := testServer(t)
	addDSHGrant(t, s)
	h := s.Control("admin")
	body := `{"data":[{"id":"--unsafe","api_capabilities":{"anthropic_messages":{}}},{"id":"deepseek-flash"}]}`
	s.client.Transport = transport(func(*http.Request) (*http.Response, error) {
		return response(200, body), nil
	})
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	if got := getModels(t, h, "dsh"); len(got) != 1 || got[0].ID != "deepseek-flash" || logs.Len() != 0 {
		t.Fatal(got, logs.String())
	}
	body = "private-response"
	if got := getModels(t, h, "dsh?refresh=1"); len(got) != 1 || got[0].ID != "deepseek-flash" {
		t.Fatal(got)
	}
	if line := logs.String(); strings.Count(line, "\n") != 1 || !strings.Contains(line, "model discovery failed engine=dsh") || strings.Contains(line, "private") {
		t.Fatalf("unexpected discovery log %q", line)
	}
}

func TestModelCacheControl(t *testing.T) {
	s, _ := testServer(t)
	h := s.Control("admin")
	calls := 0
	status, body := 500, "upstream error"
	s.client.Transport = transport(func(*http.Request) (*http.Response, error) {
		calls++
		return response(status, body), nil
	})
	check := func(query, id string, count int) {
		t.Helper()
		got := getModels(t, h, "grok"+query)
		if calls != count || (id == "" && len(got) != 0) || (id != "" && (len(got) != 1 || got[0].ID != id)) {
			t.Fatalf("models %v after %d calls", got, calls)
		}
	}
	check("", "", 0)
	const account = `{"id":"g","engine_family":"grok","auth_kind":"api_key","pool_id":"p","base_url":"https://up.example","metadata":{"reserve_micros":1},"credential":{"api_key":"key"}}`
	if w := send(h, "POST", "/control/accounts", "admin", account); w.Code != 204 {
		t.Fatal(w.Code)
	}
	check("", "", 1)
	status, body = 200, `{"models":[{"id":"grok-one"}]}`
	check("", "grok-one", 2)
	body = `{"models":[{"id":"grok-two"}]}`
	check("", "grok-one", 2)
	check("?refresh=1", "grok-two", 3)
	for i, bad := range []string{`{}`, `{"models":[`, `{"models":[]}` + strings.Repeat(" ", 2<<20)} {
		body = bad
		check("?refresh=1", "grok-two", 4+i)
	}
	status = 503
	check("?refresh=1", "grok-two", 7)
	if w := send(h, "PUT", "/control/accounts/g", "admin", account); w.Code != 204 {
		t.Fatal(w.Code)
	}
	check("", "", 8)
	status, body = 200, `{"models":[{"id":"grok-three"}]}`
	check("", "grok-three", 9)
	if w := send(h, "DELETE", "/control/accounts/g", "admin", ""); w.Code != 204 {
		t.Fatal(w.Code)
	}
	check("", "", 9)
}

func TestModelCacheExpiryAndConcurrentInvalidation(t *testing.T) {
	s, _ := testServer(t)
	add(t, s, "x", contract.EngineGrok, contract.AuthAPIKey, 1)
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	s.client.Transport = transport(func(*http.Request) (*http.Response, error) {
		n := calls.Add(1)
		if n == 2 {
			close(started)
			<-release
		}
		return response(200, fmt.Sprintf(`{"data":[{"id":"grok-%d"}]}`, n)), nil
	})
	c := modelCache{server: s}
	get := func() []modelcatalog.ModelOption { return c.get(t.Context(), contract.EngineGrok, false) }
	if got := get(); len(got) != 1 || got[0].ID != "grok-1" {
		t.Fatal(got)
	}
	if warm := c.snapshot([]contract.EngineKind{contract.EngineGrok, contract.EngineClaude}); len(warm) != 1 || warm[contract.EngineGrok][0].ID != "grok-1" {
		t.Fatal(warm)
	}
	e := c.entries[contract.EngineGrok]
	if ttl := time.Until(e.expires); ttl > 5*time.Minute || ttl < 4*time.Minute {
		t.Fatal(ttl)
	}
	e.expires = time.Now().Add(-time.Second)
	if warm := c.snapshot([]contract.EngineKind{contract.EngineGrok}); len(warm) != 0 {
		t.Fatal(warm)
	}
	done := make(chan []modelcatalog.ModelOption, 1)
	go func() { done <- get() }()
	<-started
	c.invalidate()
	got := get()
	close(release)
	if old := <-done; len(old) != 0 || len(got) != 1 || got[0].ID != "grok-3" || get()[0].ID != "grok-3" || calls.Load() != 3 {
		t.Fatal(old, got, calls.Load())
	}
}
