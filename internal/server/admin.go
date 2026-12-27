package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/control"
	"github.com/jiwei/agent-sandbox/internal/policy"
	"github.com/jiwei/agent-sandbox/internal/store"
)

func (s *Server) settings(w http.ResponseWriter, r *http.Request, _ store.User) error {
	ctx := r.Context()
	if r.Method == http.MethodPut {
		var in store.Settings
		if err := decode(w, r, &in); err != nil {
			return err
		}
		// The persisted selection is a subset of the configured engine catalog.
		for _, model := range in.AllowedModels {
			if !slices.Contains(s.catalog, model) {
				return policy.ErrModelNotAllowed
			}
		}
		if err := s.db.SaveSettings(ctx, in); err != nil {
			return err
		}
	}
	cfg, err := s.db.Settings(ctx)
	if err != nil {
		return err
	}
	reply(w, 200, cfg)
	return nil
}

func (s *Server) users(w http.ResponseWriter, r *http.Request, _ store.User) error {
	users, err := s.db.Users(r.Context())
	if err != nil {
		return err
	}
	reply(w, 200, object{"users": users})
	return nil
}

func decodeQuota(w http.ResponseWriter, r *http.Request) (contract.UserQuota, error) {
	var q *contract.UserQuota
	if err := decode(w, r, &q); err != nil || q == nil || q.DailyAPIMicros < 0 || q.RootTurnAPIMicros < 0 || q.RequestsPerMinute < 0 {
		return contract.UserQuota{}, control.ErrInvalidRequest
	}
	return *q, nil
}

func (s *Server) updateQuota(w http.ResponseWriter, r *http.Request, _ store.User) error {
	id := r.PathValue("user_id")
	reset := r.Method == http.MethodDelete
	var q contract.UserQuota
	if !reset {
		var err error
		q, err = decodeQuota(w, r)
		if err != nil {
			return err
		}
	}
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	if _, err := s.db.User(r.Context(), id); err != nil {
		return err
	}
	if reset {
		if err := s.admin.call(r.Context(), http.MethodDelete, "quotas/"+url.PathEscape(id), nil, nil); err != nil {
			return err
		}
	} else if err := s.gateway.SyncUserQuota(r.Context(), id, q); err != nil {
		return errGateway
	}
	// Finish recording an acknowledged C1 mutation even after disconnection.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	if reset {
		if err := s.db.ResetQuota(ctx, id); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	if err := s.db.SaveQuota(ctx, id, q); err != nil {
		return err
	}
	reply(w, 200, object{"quota": q})
	return nil
}

func (s *Server) usage(w http.ResponseWriter, r *http.Request, _ store.User) error {
	query := r.URL.Query()
	filter := contract.UsageFilter{UserID: query.Get("user_id"), RootTurnID: query.Get("root_turn_id"), TurnID: query.Get("turn_id")}
	for key, dst := range map[string]*time.Time{"from": &filter.From, "until": &filter.Until} {
		if v := query.Get(key); v != "" {
			parsed, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return control.ErrInvalidRequest
			}
			*dst = parsed
		}
	}
	result, err := s.gateway.QueryUsage(r.Context(), filter)
	if err != nil {
		return errGateway
	}
	if result.Attempts == nil {
		result.Attempts = []contract.AttemptSummary{}
	}
	reply(w, 200, object{"usage": result})
	return nil
}

// C1's provisioning endpoints are outside GatewayControlClient. Forward only
// fixed routes and bounded write bodies. Never relay gateway headers or errors.
type adminClient struct {
	client           *http.Client
	endpoint, secret string
}

func newAdminClient(endpoint, secret string) *adminClient {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{DialContext: dialer.DialContext, IdleConnTimeout: time.Minute}
	if strings.HasPrefix(endpoint, "unix://") || strings.HasPrefix(endpoint, "/") {
		socket := strings.TrimPrefix(endpoint, "unix://")
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		}
		endpoint = "http://localhost"
	}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &adminClient{client, strings.TrimRight(endpoint, "/"), secret}
}

type poolView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type accountView struct {
	ID            string              `json:"id"`
	PoolID        string              `json:"pool_id"`
	Engine        contract.EngineKind `json:"engine_family"`
	Auth          contract.AuthKind   `json:"auth_kind"`
	Priority      int                 `json:"priority"`
	BaseURL       string              `json:"base_url"`
	Status        string              `json:"status"`
	UpdatedAt     time.Time           `json:"updated_at,omitzero"`
	CooldownUntil time.Time           `json:"cooldown_until,omitzero"`
	Metadata      struct {
		Reserve int64 `json:"reserve_micros,omitempty"`
		Input   int64 `json:"input_micros_per_million,omitempty"`
		Output  int64 `json:"output_micros_per_million,omitempty"`
	} `json:"metadata"`
}

// Account discovery is advisory. Auto can still resolve a runner when C1 is down.
func (c *adminClient) healthyEngines() map[string]bool {
	if c == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var accounts []struct {
		Engine        string `json:"engine_family"`
		Status        string `json:"status"`
		CooldownUntil string `json:"cooldown_until"`
	}
	if err := c.call(ctx, http.MethodGet, "accounts", nil, &accounts); err != nil {
		return nil
	}
	healthy := make(map[string]bool)
	now := time.Now()
	for _, a := range accounts {
		if a.Status != "healthy" {
			continue
		}
		if a.CooldownUntil != "" {
			until, err := time.Parse(time.RFC3339, a.CooldownUntil)
			if err != nil || until.After(now) {
				continue
			}
		}
		healthy[a.Engine] = true
	}
	return healthy
}

func (s *Server) collection(name string) endpoint {
	return func(w http.ResponseWriter, r *http.Request, _ store.User) error {
		target := name
		var body []byte
		if r.Method == "PUT" || r.Method == "POST" || r.Method == "DELETE" && r.ContentLength != 0 {
			data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
			if err != nil {
				return errLarge
			}
			if !json.Valid(data) {
				return control.ErrInvalidRequest
			}
			body = data
		}
		if r.Method == "PUT" || r.Method == "DELETE" {
			id := r.PathValue("id")
			if id == "" {
				id = r.URL.Query().Get("id")
			}
			if id == "" {
				var in struct{ ID string }
				if json.Unmarshal(body, &in) != nil {
					return control.ErrInvalidRequest
				}
				id = in.ID
			}
			if !validAdminID(id) {
				return control.ErrInvalidRequest
			}
			target += "/" + url.PathEscape(id)
		}
		if r.Method == "GET" && name == "accounts" {
			if engine := r.URL.Query().Get("engine_family"); engine != "" {
				target += "?engine_family=" + url.QueryEscape(engine)
			}
		}
		if r.Method != "GET" {
			if err := s.admin.call(r.Context(), r.Method, target, body, nil); err != nil {
				return err
			}
			w.WriteHeader(http.StatusNoContent)
			return nil
		}
		if name == "pools" {
			var pools []poolView
			if err := s.admin.call(r.Context(), r.Method, target, nil, &pools); err != nil {
				return err
			}
			if pools == nil {
				pools = []poolView{}
			}
			reply(w, 200, object{"pools": pools})
		} else {
			var accounts []accountView
			if err := s.admin.call(r.Context(), r.Method, target, nil, &accounts); err != nil {
				return err
			}
			if accounts == nil {
				accounts = []accountView{}
			}
			reply(w, 200, object{"accounts": accounts})
		}
		return nil
	}
}

func validAdminID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\")
}

func (c *adminClient) call(ctx context.Context, method, path string, body []byte, out any) error {
	if c.endpoint == "" || c.secret == "" {
		return errGateway
	}
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+"/control/"+path, bytes.NewReader(body))
	if err != nil {
		return errGateway
	}
	req.Header.Set("Authorization", "Bearer "+c.secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return errGateway
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 && (path == "oauth/start" || path == "oauth/complete") {
		if err := oauthDiagnostic(resp.Body); err != nil {
			return err
		}
	}
	if resp.StatusCode == http.StatusBadRequest {
		return control.ErrInvalidRequest
	}
	if resp.StatusCode/100 != 2 {
		return errGateway
	}
	if out != nil && json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out) != nil {
		return errGateway
	}
	return nil
}
