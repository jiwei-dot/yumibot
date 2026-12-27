package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

func TestOAuthDiagnosticProjection(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	f := setup(t)
	admin := f.register(t, "admin")
	for _, code := range []string{"flow_not_found", "flow_expired", "callback_invalid", "callback_mismatch", "oauth_denied", "network_unreachable", "missing_client_secret", "invalid_grant", "invalid_client", "provider_rejected", "upstream_blocked", "antigravity_unavailable", "private-unknown"} {
		t.Run(code, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Set-Cookie", "private-access")
				w.WriteHeader(400)
				fmt.Fprintf(w, `{"error":{"code":%q,"message":"private-code private-token","raw":"private-secret"},"access_token":"private-token"}`, code)
			}))
			defer upstream.Close()
			f.admin = newAdminClient(upstream.URL, "control-key")
			for _, path := range []string{"start", "complete"} {
				w := request(t, f.public, admin, "POST", "/api/admin/oauth/"+path, `{"callback_url":"http://localhost:1234/?code=private-code","client_secret":"private-secret"}`, 400)
				if strings.Contains(fmt.Sprint(w.Header(), w.Body.String(), logs.String()), "private-") {
					t.Fatal("private OAuth data in HTTP response or logs")
				}
				want := contract.OAuthDiagnostic(code, "")
				if want == nil {
					continue
				}
				var got contract.ProjectedResponse
				if json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Error == nil || *got.Error != *want {
					t.Fatal("diagnostic was not reconstructed")
				}
				if code == "network_unreachable" || code == "upstream_blocked" {
					contains(t, got.Error.Message, true, "Settings → Network")
				}
			}
		})
	}
}

func TestHostedCodeAndSlotProjection(t *testing.T) {
	f := setup(t)
	admin := f.register(t, "admin")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/control/oauth/start":
			fmt.Fprint(w, `{"flow_id":"flow","callback_kind":"code","mode":"code","authorize_url":"https://accounts.google.com/auth","antigravity_slot":"private-slot"}`)
		case "/control/accounts/fixture/test":
			fmt.Fprint(w, `{"ok":true,"status_code":200,"message":"Antigravity slot ready","slot":"private-slot"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	f.admin = newAdminClient(upstream.URL, "control-key")
	for path, want := range map[string]string{"oauth/start": `"callback_kind":"code"`, "accounts/fixture/test": `"message":"Antigravity slot ready"`} {
		w := request(t, f.public, admin, "POST", "/api/admin/"+path, `{}`, 200)
		if !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), "private-") {
			t.Fatal("incorrect projection", path)
		}
	}
}
