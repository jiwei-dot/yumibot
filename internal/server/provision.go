package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/control"
	"github.com/jiwei/agent-sandbox/internal/store"
)

func (s *Server) defaultQuota(w http.ResponseWriter, r *http.Request, _ store.User) error {
	if r.Method == http.MethodPut {
		q, err := decodeQuota(w, r)
		if err != nil {
			return err
		}
		return s.admin.put(w, r, "quotas/default", q)
	}
	var q contract.UserQuota
	if err := s.admin.call(r.Context(), r.Method, "quotas/default", nil, &q); err != nil {
		return err
	}
	reply(w, 200, q)
	return nil
}

func (c *adminClient) put(w http.ResponseWriter, r *http.Request, path string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := c.call(r.Context(), http.MethodPut, path, body, nil); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type networkView struct {
	OutboundProxy string   `json:"outbound_proxy"`
	AllowedHosts  []string `json:"allowed_hosts"`
	DefaultHosts  []string `json:"default_hosts,omitempty"`
}

func (s *Server) network(w http.ResponseWriter, r *http.Request, _ store.User) error {
	if r.Method == http.MethodPut {
		var cfg *networkView
		if err := decode(w, r, &cfg); err != nil || cfg == nil {
			return control.ErrInvalidRequest
		}
		cfg.DefaultHosts = nil // gateway-owned, even when round-tripping GET
		return s.admin.put(w, r, "network", cfg)
	}
	var cfg networkView
	if err := s.admin.call(r.Context(), r.Method, "network", nil, &cfg); err != nil {
		return err
	}
	if cfg.OutboundProxy != "" {
		u, err := url.Parse(cfg.OutboundProxy)
		if err != nil || u.Hostname() == "" {
			return errGateway
		}
		cfg.OutboundProxy = (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
	}
	if cfg.AllowedHosts == nil {
		cfg.AllowedHosts = []string{}
	}
	reply(w, 200, cfg)
	return nil
}

type signInError struct{ public *contract.ProjectedError }

func (e signInError) Error() string { return e.public.Code }

func oauthDiagnostic(body io.Reader) error {
	var envelope struct {
		Error contract.ProjectedError `json:"error"`
	}
	data, err := io.ReadAll(io.LimitReader(body, 4097))
	if err != nil || len(data) > 4096 || json.Unmarshal(data, &envelope) != nil {
		return nil
	}
	// Rebuild exclusively from known constants. Never trust C1's message.
	if safe := contract.OAuthDiagnostic(envelope.Error.Code, envelope.Error.Message); safe != nil {
		return signInError{safe}
	}
	return nil
}

// The gateway owns provider-specific options and exchanges. Forward a bounded
// object and decode only the public steps of the authorization ceremony.
func (s *Server) startOAuth(w http.ResponseWriter, r *http.Request, _ store.User) error {
	var out struct {
		FlowID          string `json:"flow_id"`
		Mode            string `json:"mode"`
		CallbackKind    string `json:"callback_kind,omitempty"`
		AuthorizeURL    string `json:"authorize_url,omitempty"`
		State           string `json:"state,omitempty"`
		VerificationURI string `json:"verification_uri,omitempty"`
		UserCode        string `json:"user_code,omitempty"`
		IntervalSeconds int    `json:"interval_seconds,omitempty"`
		ExpiresAt       string `json:"expires_at"`
	}
	if err := s.admin.oauth(w, r, "oauth/start", &out); err != nil {
		return err
	}
	if out.CallbackKind != "" && out.CallbackKind != "url" && out.CallbackKind != "code" {
		return errGateway
	}
	for _, link := range []string{out.AuthorizeURL, out.VerificationURI} {
		if link == "" {
			continue
		}
		u, err := url.Parse(link)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return errGateway
		}
		for key := range u.Query() {
			switch strings.ToLower(key) {
			case "access_token", "refresh_token", "id_token", "client_secret", "code_verifier", "device_code", "api_key":
				return errGateway
			}
		}
	}
	reply(w, 200, out)
	return nil
}

func (s *Server) completeOAuth(w http.ResponseWriter, r *http.Request, _ store.User) error {
	var out struct {
		AccountID       string              `json:"account_id,omitempty"`
		Engine          contract.EngineKind `json:"engine_family,omitempty"`
		Status          string              `json:"status"`
		IntervalSeconds int                 `json:"interval_seconds,omitempty"`
	}
	if err := s.admin.oauth(w, r, "oauth/complete", &out); err != nil {
		return err
	}
	if out.Status == "pending" {
		reply(w, http.StatusAccepted, out)
	} else {
		reply(w, 200, out)
	}
	return nil
}

func (c *adminClient) oauth(w http.ResponseWriter, r *http.Request, path string, out any) error {
	var body json.RawMessage
	if err := decode(w, r, &body); err != nil || body[0] != '{' {
		return control.ErrInvalidRequest
	}
	return c.call(r.Context(), r.Method, path, body, out)
}

func (s *Server) testAccount(w http.ResponseWriter, r *http.Request, _ store.User) error {
	id := r.PathValue("id")
	if !validAdminID(id) {
		return control.ErrInvalidRequest
	}
	var result struct {
		OK         bool   `json:"ok"`
		StatusCode int    `json:"status_code"`
		LatencyMS  int64  `json:"latency_ms"`
		Message    string `json:"message"`
	}
	if err := s.admin.call(r.Context(), r.Method, "accounts/"+url.PathEscape(id)+"/test", nil, &result); err != nil {
		return err
	}
	// Never expose an upstream diagnostic that might echo authorization data.
	switch result.Message {
	case "credential unavailable", "account unavailable", "connection failed",
		"Antigravity slot ready", "upstream reachable", "authentication failed", "upstream rejected probe",
		"Check Gemini Code Assist access and the gateway’s Google Cloud project.":
	default:
		result.Message = http.StatusText(result.StatusCode)
		if result.OK {
			result.Message = "OK"
		} else if result.Message == "" {
			result.Message = "Connection failed"
		}
	}
	reply(w, 200, result)
	return nil
}
