package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
	"github.com/jiwei-dot/yumibot/internal/modelcatalog"
	"github.com/jiwei-dot/yumibot/internal/policy"
	"github.com/jiwei-dot/yumibot/internal/store"
)

func (s *Server) settings(w http.ResponseWriter, r *http.Request, _ store.User) error {
	ctx := r.Context()
	if r.Method == http.MethodPut {
		var in store.Settings
		if err := decode(w, r, &in); err != nil {
			return err
		}
		// Keep accepting the legacy list for older admin clients. Provider
		// visibility and operator restrictions now define the picker.
		for _, model := range in.AllowedModels {
			if !modelcatalog.ValidRestriction(model) {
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
	if err := decode(w, r, &q); err != nil || q == nil || contract.ValidateQuota(*q) != nil {
		return contract.UserQuota{}, control.ErrInvalidRequest
	}
	return *q, nil
}

// Serialize pre-lease refreshes against admin writes. A stale registration
// or launch must never overwrite a suspension or a newer policy in C1.
func (s *Server) syncQuota(ctx context.Context, id string) (contract.UserQuota, error) {
	s.quotaMu.RLock()
	defer s.quotaMu.RUnlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	q, err := s.db.EffectiveQuota(ctx, id)
	if err != nil {
		return q, err
	}
	if q.Status == contract.UserDisabled {
		return q, control.ErrUserDisabled
	}
	if err = s.gateway.SyncUserQuota(ctx, id, q); err != nil {
		return q, errGateway
	}
	return q, nil
}

func (s *Server) setUserStatus(w http.ResponseWriter, r *http.Request, admin store.User) error {
	id := r.PathValue("id")
	var in struct {
		Status contract.UserStatus `json:"status"`
	}
	if decode(w, r, &in) != nil || (in.Status != contract.UserActive && in.Status != contract.UserDisabled) || (id == admin.ID && in.Status == contract.UserDisabled) {
		return control.ErrInvalidRequest
	}

	s.quotaMu.Lock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
	defer cancel()
	if err := s.db.SetUserStatus(ctx, id, in.Status); err != nil {
		s.quotaMu.Unlock()
		return err
	}
	// Keep the local suspension in force even when C1 is unreachable. Start
	// cleanup immediately and wait outside the lock used by child admission.
	var cleanup chan error
	var err error
	if in.Status == contract.UserDisabled {
		err = s.db.DeleteUserSessions(ctx, id)
		s.live.closeUser(id)
		cleanup = make(chan error, 2)
		go func() { cleanup <- s.turns.CancelUserTurns(ctx, id) }()
		go func() {
			if ext, ok := s.gateway.(contract.GatewayQuotaExt); ok && ext.RevokeUser(ctx, id) != nil {
				cleanup <- errGateway
				return
			}
			cleanup <- nil
		}()
	}
	q, syncErr := s.db.EffectiveQuota(ctx, id)
	if syncErr == nil && s.gateway.SyncUserQuota(ctx, id, q) != nil {
		syncErr = errGateway
	}
	s.quotaMu.Unlock()
	if cleanup != nil {
		err = errors.Join(err, <-cleanup, <-cleanup)
	}
	if err = errors.Join(err, syncErr); err != nil {
		return err
	}
	reply(w, 200, object{"status": in.Status})
	return nil
}

func (s *Server) manageDefaultQuota(w http.ResponseWriter, r *http.Request, u store.User) error {
	if r.Method == http.MethodGet {
		if s.admin.endpoint != "" {
			return s.defaultQuota(w, r, u)
		}
		q, err := s.db.DefaultQuota(r.Context())
		if err != nil {
			return err
		}
		reply(w, 200, q)
		return nil
	}
	q, err := decodeQuota(w, r)
	if err != nil {
		return err
	}
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	if s.gateway.SyncUserQuota(r.Context(), "_default", q) != nil {
		return errGateway
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	if err = s.db.SaveDefaultQuota(ctx, q); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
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
	u, err := s.db.User(r.Context(), id)
	if err != nil {
		return err
	}
	if reset {
		q, err = s.db.InheritedQuota(r.Context(), u)
		if err != nil {
			return err
		}
	} else if u.Status == contract.UserDisabled || q.Status != "" {
		// Account status is controlled exclusively by the suspension endpoint.
		q.Status = u.Status
	}
	if err := s.gateway.SyncUserQuota(r.Context(), id, q); err != nil {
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
	filter := contract.UsageFilter{UserID: query.Get("user_id"), RootTurnID: query.Get("root_turn_id"), TurnID: query.Get("turn_id"),
		Engine: contract.EngineKind(query.Get("engine")), Model: query.Get("model"), Cursor: query.Get("cursor")}
	if v := query.Get("limit"); v != "" {
		limit, err := strconv.Atoi(v)
		if err != nil || limit < 0 {
			return control.ErrInvalidRequest
		}
		filter.Limit = limit
	}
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
	if len(result.ByUser) > 0 {
		users, err := s.db.Users(r.Context())
		if err != nil {
			return err
		}
		labels := make(map[string]string, len(users))
		for _, u := range users {
			labels[u.ID] = u.Username + " (" + u.Email + ")"
		}
		for i, b := range result.ByUser {
			result.ByUser[i].Label = labels[b.Key]
		}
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

// A nil result means C1 could not be reached. An empty array means the
// scheduler positively reported that no engines can run HTTP inference.
func (c *adminClient) availableEngines(ctx context.Context) []contract.EngineKind {
	return c.availability(ctx, false).Engines
}

type catalogSnapshot struct {
	Engines []contract.EngineKind                              `json:"engines"`
	Cached  map[contract.EngineKind][]modelcatalog.ModelOption `json:"cached_models"`
}

func (c *adminClient) availability(ctx context.Context, includeModels bool) catalogSnapshot {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var snapshot catalogSnapshot
	var headers http.Header
	if includeModels {
		headers = http.Header{"X-Include-Cached-Models": {"1"}}
	}
	if err := c.callWithHeaders(ctx, http.MethodGet, "availability", nil, &snapshot, headers); err != nil {
		return catalogSnapshot{}
	}
	return snapshot
}

func (c *adminClient) models(ctx context.Context, engine contract.EngineKind, refresh bool) []modelcatalog.ModelOption {
	path := "models/" + url.PathEscape(string(engine))
	if refresh {
		path += "?refresh=1"
	}
	var result struct {
		Models []modelcatalog.ModelOption `json:"models"`
	}
	if err := c.call(ctx, http.MethodGet, path, nil, &result); err != nil {
		return nil
	}
	return result.Models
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
	return c.callWithHeaders(ctx, method, path, body, out, nil)
}

func (c *adminClient) callWithHeaders(ctx context.Context, method, path string, body []byte, out any, headers http.Header) error {
	if c == nil || c.endpoint == "" || c.secret == "" {
		return errGateway
	}
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+"/control/"+path, bytes.NewReader(body))
	if err != nil {
		return errGateway
	}
	if headers != nil {
		req.Header = headers.Clone()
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

// Keep the write-only credential out of sandboxd settings and project both
// read and write responses onto strictly public fields.
func (s *Server) realtime(w http.ResponseWriter, r *http.Request, _ store.User) error {
	var body []byte
	if r.Method == http.MethodPut {
		in := &contract.RealtimeUpdateRequest{RealtimeConfig: contract.DefaultRealtimeConfig()}
		if err := decode(w, r, &in); err != nil || in == nil {
			return control.ErrInvalidRequest
		}
		var err error
		body, err = json.Marshal(in)
		if err != nil {
			return control.ErrInvalidRequest
		}
	}
	var result contract.RealtimePublicSettings
	if err := s.admin.call(r.Context(), r.Method, "realtime", body, &result); err != nil {
		return err
	}
	reply(w, http.StatusOK, result)
	return nil
}

func (s *Server) realtimeTest(w http.ResponseWriter, r *http.Request, _ store.User) error {
	var result contract.RealtimeTestResult
	if err := s.admin.call(r.Context(), http.MethodPost, "realtime/test", nil, &result); err != nil {
		return err
	}
	reply(w, http.StatusOK, result)
	return nil
}
