package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

const dshPath = "/deepseek/anthropic/v1/messages"

func addDSHGrant(t *testing.T, s *Server) {
	t.Helper()
	a := store.Account{ID: "private-grant", PoolID: "p", Engine: contract.EngineDSH, Auth: contract.AuthOAuthSubscription, BaseURL: store.DSHBaseURL}
	if err := s.db.PutAccount(a, &store.Credential{AccessToken: "private-access"}); err != nil {
		t.Fatal(err)
	}
}

func TestDSHAccountBinding(t *testing.T) {
	s, _ := testServer(t)
	addDSHGrant(t, s)
	a, err := s.db.Account("private-grant")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []store.Credential{
		{AccessToken: " "}, {AccessToken: "token", RefreshToken: "refresh"}, {AccessToken: "token", ExpiresAt: time.Now()},
		{AccessToken: "token", ClientID: "oauth"}, {AccessToken: "token", TokenURL: "https://up.example"}, {APIKey: "key"},
	} {
		if s.db.PutAccount(a, &c) == nil {
			t.Fatal("invalid credential accepted")
		}
	}
	for _, base := range []string{"https://up.example", store.DSHBaseURL + "/other", store.DSHBaseURL + ".evil.example"} {
		a.BaseURL = base
		if s.db.PutAccount(a, nil) == nil || s.db.PutAccount(a, &store.Credential{AccessToken: "token"}) == nil {
			t.Fatal("grant allowed for", base)
		}
	}
}

func checkDSHAuth(t *testing.T, r *http.Request, grant bool, path string) {
	t.Helper()
	base, key, access := "https://up.example", "key-private-api", ""
	if grant {
		base, key, access = "https://api.deepseek.com", "", "private-access"
	}
	if r.URL.String() != base+path || r.Header.Get("Authorization") != "" || r.Header.Get("X-DSH-Auth-Token") != access || r.Header.Get("X-Api-Key") != key {
		t.Fatalf("wrong destination or credential for grant=%t: %s", grant, r.URL)
	}
}

func TestDSHInferenceAndFailover(t *testing.T) {
	for _, tc := range []struct {
		code         int
		body, status string
	}{
		{401, "", "unauthorized"}, {403, `{"error":{"code":"40003"}}`, "unauthorized"},
		{200, `{"code":40003,"error":"expired"}`, "unauthorized"}, {200, `{"code":0,"data":{"biz_code":40003}}`, "unauthorized"},
		{402, "Insufficient Balance", "window_exhausted"}, {429, `{"error":{"type":"rate_limit_error"}}`, "rate_limited"},
		{429, `{"error":{"code":"insufficient_quota"}}`, "window_exhausted"},
	} {
		t.Run(fmt.Sprint(tc.code, "-", tc.status), func(t *testing.T) {
			s, lease := testServer(t)
			addDSHGrant(t, s)
			add(t, s, "private-api", contract.EngineDSH, contract.AuthAPIKey, 100)
			calls := 0
			const beta = "mid-conversation-tool-changes-2026-07-01"
			const body = `{"model":"deepseek-flash","messages":[]}`
			s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				calls++
				checkDSHAuth(t, r, calls == 1, "/anthropic/v1/messages")
				b, err := io.ReadAll(r.Body)
				if err != nil || string(b) != body || r.Method != "POST" || r.Header.Get("Anthropic-Version") != "2023-06-01" ||
					r.Header.Get("Anthropic-Beta") != beta || r.Header.Get("X-DeepSeek-Harness-Compact") != "1" ||
					strings.Contains(fmt.Sprint(r.Header), lease) || strings.Contains(fmt.Sprint(r.Header), "spoof") {
					t.Fatal("incorrect request forwarding")
				}
				if calls == 1 {
					resp := response(tc.code, tc.body)
					if tc.status == "rate_limited" {
						resp.Header.Set("Retry-After", "120")
					}
					return resp, nil
				}
				return response(200, `{"content":[{"text":"40003 key-private-api"}],"usage":{"input_tokens":2,"cache_read_input_tokens":5,"cache_creation_input_tokens":3,"output_tokens":4}}`), nil
			})
			if send(s, "POST", dshPath, "bad", "").Code != 401 || send(s, "GET", "/deepseek/models", lease, "").Code != 404 ||
				send(s, "POST", "/deepseek/anthropic/v1/messages/count_tokens", lease, "").Code != 404 {
				t.Fatal("unexpected C3 access")
			}
			r := httptest.NewRequest("POST", dshPath+"?beta=true&token=spoof", strings.NewReader(body))
			r.Header.Set("X-Api-Key", lease)
			r.Header.Set("Anthropic-Version", "2023-06-01")
			r.Header.Set("Anthropic-Beta", beta)
			r.Header.Set("X-DeepSeek-Harness-Compact", "1")
			for _, name := range []string{"X-DSH-Auth-Token", "X-DeepSeek-User-Id", "X-DeepSeek-Session-Id", "Cookie", "X-Forwarded-For"} {
				r.Header.Set(name, "spoof")
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if calls != 2 || w.Code != 200 || !strings.Contains(w.Body.String(), "40003 [redacted]") {
				t.Fatal("bad failover", calls, w.Code, w.Body.String())
			}
			u, err := s.db.QueryUsage(contract.UsageFilter{})
			if err != nil || len(u.Attempts) != 2 || u.Attempts[0].Status != tc.status || u.Attempts[1].Status != "succeeded" ||
				u.Attempts[0].RequestID != u.Attempts[1].RequestID || u.CostMicros != 18 || u.InputTokens != 10 || u.OutputTokens != 4 {
				t.Fatal(u, err)
			}
			a, err := s.db.Account("private-grant")
			if err != nil {
				t.Fatal(err)
			}
			switch tc.status {
			case "unauthorized":
				if a.Status != store.Unhealthy || !a.CooldownUntil.IsZero() {
					t.Fatal(a)
				}
			case "rate_limited":
				if remaining := time.Until(a.CooldownUntil); remaining < 119*time.Second || remaining > 121*time.Second {
					t.Fatal(a)
				}
			case "window_exhausted":
				if time.Until(a.CooldownUntil) < 59*time.Minute {
					t.Fatal(a)
				}
			}
		})
	}
}

func TestDSHDiscoveryAndProbe(t *testing.T) {
	s, _ := testServer(t)
	addDSHGrant(t, s)
	add(t, s, "private-api", contract.EngineDSH, contract.AuthAPIKey, 100)
	h := s.Control("admin")
	const models = `{"data":[
		{"id":"deepseek-flash","name":"Flash","effort":{"supported_levels":["off","low","high","max","max","medium","--unsafe"],"default_level":"high"}},
		{"id":"deepseek-v4-pro","client_requirements":{"deepseek-harness":{"min_version":"0.2.2-rc.5"}}},
		{"id":"future","api_capabilities":{"anthropic_messages":true},"client_requirements":{"deepseek-harness":{"min_version":"0.2.2-rc.10"}}},
		{"id":"unsupported","api_capabilities":{"anthropic_messages":false}},
		{"id":"unknown"},
		{"id":"--unsafe","api_capabilities":{"anthropic_messages":true}},
		{"id":"new-model","name":"New","api_capabilities":{"anthropic_messages":true},"effort":{"supported_levels":["OFF","High"],"default_level":"low"}}
	]}`
	calls := 0
	grant, status, body := true, 200, models
	s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		calls++
		checkDSHAuth(t, r, grant, "/models")
		if r.Method != "GET" || r.Header.Get("Accept") != "application/json" {
			t.Fatal("wrong models request")
		}
		if body == "reject grant" {
			grant, body = false, models
			return response(200, `{"code":40003}`), nil
		}
		return response(status, body), nil
	})
	got := getModels(t, h, "dsh")
	if len(got) != 3 || got[0].Name != "Flash" || !slices.Equal(got[0].Efforts, []string{"off", "low", "high", "max"}) || got[0].DefaultEffort != "high" ||
		got[1].ID != "deepseek-v4-pro" || got[2].Name != "New" || !slices.Equal(got[2].Efforts, []string{"off", "high"}) || got[2].DefaultEffort != "" {
		t.Fatal(got)
	}
	if len(getModels(t, h, "dsh")) != 3 || calls != 1 {
		t.Fatal("not cached")
	}
	body = "reject grant"
	if len(getModels(t, h, "dsh?refresh=1")) != 3 || calls != 3 {
		t.Fatal("discovery did not fail over")
	}
	for _, id := range []string{"private-grant", "private-api"} {
		grant = id == "private-grant"
		for _, code := range []int{200, 400, 401, 404, 405, 429} {
			status = code
			w := send(h, "POST", "/control/accounts/"+id+"/test", "admin", "")
			var probe probeResult
			if json.Unmarshal(w.Body.Bytes(), &probe) != nil || probe.OK != (code == 200) || probe.StatusCode != code {
				t.Fatal(w.Body.String())
			}
		}
	}
	for _, raw := range []string{`{"id":"deepseek-flash","api_capabilities":{"anthropic_messages":false}}`, `{"id":"deepseek-v4-pro","client_requirements":{"deepseek-harness":{"min_version":"0.2.2"}}}`} {
		got, err := dshModels([]byte(`{"data":[` + raw + `]}`))
		if err != nil || len(got) != 0 {
			t.Fatal("incompatible built-in", got, err)
		}
	}
}

func TestDSHMinimumVersion(t *testing.T) {
	for _, v := range []string{"", "0.1.99", "0.2.1", "0.2.2-alpha", "0.2.2-rc", "0.2.2-rc.4", "0.2.2-rc.5+build.1"} {
		if !dshCompatible(v) {
			t.Error("rejected", v)
		}
	}
	for _, v := range []string{"0.2.2", "0.2.2-rc.6", "0.2.2-rc.10", "0.2.2-rc.5.1", "0.2.3-alpha", "0.10.0", "1.0.0", "0.2.2-rc.04", "broken"} {
		if dshCompatible(v) {
			t.Error("accepted", v)
		}
	}
}

func TestDSHStreamAccounting(t *testing.T) {
	const events = `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":5,"output_tokens":1,"cache_read_input_tokens":7,"cache_creation_input_tokens":3}}}

event: message_delta
data: {"type":"message_delta","usage":{"input_tokens":5,"cache_read_input_tokens":7,"output_tokens":6}}

data: {"type":"message_delta","usage":{"input_tokens":0,"cache_creation_input_tokens":3,"output_tokens":8}}

`
	const stop = "event: message_stop\r\ndata: {\"type\":\"message_stop\"}\r\n\r\n"
	for _, tc := range []struct {
		status, ending string
		cost           int64
	}{
		{"succeeded", stop, 31},
		{"interrupted", "", 100},
		{"failed", "event: error\ndata: {\"error\":{\"type\":\"overloaded_error\"}}\n\n" + stop, 100},
		{"failed", "data: {\"type\":\"error\"}\n\n", 100},
		{"unauthorized", "data: {\"type\":\"error\",\"error\":{\"code\":40003}}\n\n", 0},
	} {
		t.Run(tc.status, func(t *testing.T) {
			s, lease := testServer(t)
			add(t, s, "private-api", contract.EngineDSH, contract.AuthAPIKey, 100)
			grant := tc.status == "unauthorized"
			if grant {
				addDSHGrant(t, s)
			}
			calls := 0
			s.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
				calls++
				checkDSHAuth(t, r, grant, "/anthropic/v1/messages")
				res := response(200, events+tc.ending)
				res.Header.Set("Content-Type", "text/event-stream; charset=utf-8")
				res.Body = io.NopCloser(iotest.OneByteReader(res.Body))
				return res, nil
			})
			w := send(s, "POST", dshPath, lease, `{"stream":true}`)
			u, err := s.db.QueryUsage(contract.UsageFilter{})
			if err != nil || calls != 1 || !w.Flushed || w.Body.String() != events+tc.ending ||
				len(u.Attempts) != 1 || u.Attempts[0].Status != tc.status || u.InputTokens != 15 || u.OutputTokens != 8 || u.CostMicros != tc.cost {
				t.Fatal(calls, u, err)
			}
			if grant {
				a, err := s.db.Account("private-grant")
				if err != nil || a.Status != store.Unhealthy {
					t.Fatal("expired stream grant remained eligible", err)
				}
			}
		})
	}
}

func TestDSHInterruptedJSONIsNotReplayed(t *testing.T) {
	s, lease := testServer(t)
	add(t, s, "private-api", contract.EngineDSH, contract.AuthAPIKey, 100)
	add(t, s, "backup", contract.EngineDSH, contract.AuthAPIKey, 50)
	calls := 0
	s.client.Transport = transport(func(*http.Request) (*http.Response, error) {
		calls++
		res := response(200, "")
		res.Body = io.NopCloser(io.MultiReader(strings.NewReader(`{"code":40003}`), iotest.ErrReader(io.ErrUnexpectedEOF)))
		return res, nil
	})
	w := send(s, "POST", dshPath, lease, "{}")
	u, err := s.db.QueryUsage(contract.UsageFilter{})
	if w.Code != 502 || calls != 1 || err != nil || len(u.Attempts) != 1 || u.Attempts[0].Status != "interrupted" || u.CostMicros != 100 {
		t.Fatal(w.Code, calls, u, err)
	}
}
