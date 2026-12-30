// Package proxy implements two disjoint HTTP surfaces: authenticated loopback
// control (C1) and sandbox-facing, lease-only inference (C3).
package proxy

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/netguard"
	"github.com/jiwei-dot/yumibot/internal/gateway/oauth"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
)

func validBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	return dec.Decode(dst) == nil && dec.Decode(new(any)) == io.EOF
}

func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	if !validBody(w, r, dst) {
		http.Error(w, "invalid request", 400)
		return false
	}
	return true
}

func reply(w http.ResponseWriter, data any, err error) {
	if err != nil {
		http.Error(w, "operation failed", 400)
		return
	}
	if data == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

func oauthReply(w http.ResponseWriter, data any, err error) {
	if err == nil {
		reply(w, data, nil)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if errors.Is(err, oauth.ErrPending) {
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(data)
		return
	}
	w.WriteHeader(http.StatusBadRequest)
	json.NewEncoder(w).Encode(contract.ProjectedResponse{Error: oauth.Diagnostic(err)})
}

func bearer(r *http.Request) string {
	v := r.Header.Values("Authorization")
	if len(v) != 1 {
		return ""
	}
	scheme, token, ok := strings.Cut(v[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return token
}

func (s *Server) Control(secret string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /control/leases", func(w http.ResponseWriter, r *http.Request) {
		var v contract.LeaseRequest
		if !decode(w, r, &v) {
			return
		}
		lease, err := s.ledger.IssueLease(v)
		reply(w, lease, err)
	})
	mux.HandleFunc("POST /control/leases/verify", func(w http.ResponseWriter, r *http.Request) {
		var v struct {
			Token    string              `json:"token"`
			Required contract.LeaseScope `json:"required_scope"`
			Scope    contract.LeaseScope `json:"scope"`
		}
		if !decode(w, r, &v) {
			return
		}
		if v.Required == "" {
			v.Required = v.Scope
		}
		c, err := s.ledger.VerifyLease(v.Token, v.Required)
		if err != nil {
			http.Error(w, "invalid lease", 401)
			return
		}
		reply(w, c, nil)
	})
	mux.HandleFunc("POST /control/leases/revoke-tree", func(w http.ResponseWriter, r *http.Request) {
		var v struct {
			Turn string `json:"turn_id"`
		}
		if !decode(w, r, &v) {
			return
		}
		if v.Turn == "" {
			http.Error(w, "missing turn", 400)
			return
		}
		s.ledger.RevokeTree(v.Turn)
		reply(w, nil, nil)
	})
	mux.HandleFunc("GET /control/quotas/default", func(w http.ResponseWriter, r *http.Request) {
		q, err := s.db.DefaultQuota()
		reply(w, q, err)
	})
	mux.HandleFunc("PUT /control/quotas/{user_id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("user_id")
		switch id {
		case store.DefaultUser:
			http.Error(w, "reserved user", 400)
			return
		case "default":
			id = store.DefaultUser
		}
		var q contract.UserQuota
		if decode(w, r, &q) {
			reply(w, nil, s.db.SyncUserQuota(id, q))
		}
	})
	mux.HandleFunc("DELETE /control/quotas/{user_id}", func(w http.ResponseWriter, r *http.Request) {
		reply(w, nil, s.db.ResetUserQuota(r.PathValue("user_id")))
	})
	mux.HandleFunc("POST /control/users/{id}/revoke", func(w http.ResponseWriter, r *http.Request) {
		s.ledger.RevokeUser(r.PathValue("id"))
		reply(w, nil, nil)
	})
	mux.HandleFunc("GET /control/quotas/{id}/snapshot", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		v, err := s.db.QueryQuotaSnapshot(id)
		v.ActiveRoots.Used = s.ledger.ActiveRoots(id)
		reply(w, v, err)
	})
	mux.HandleFunc("GET /control/usage/turns/{root}", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.db.QueryTurnUsage(r.URL.Query().Get("user_id"), r.PathValue("root"))
		reply(w, v, err)
	})
	mux.HandleFunc("GET /control/turns/{id}/denial", func(w http.ResponseWriter, r *http.Request) {
		d, err := s.db.QueryTurnDenial(r.PathValue("id"))
		if d == nil {
			reply(w, nil, err)
			return
		}
		reply(w, d, err)
	})
	mux.HandleFunc("GET /control/usage", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f := contract.UsageFilter{UserID: q.Get("user_id"), RootTurnID: q.Get("root_turn_id"), TurnID: q.Get("turn_id"), Engine: contract.EngineKind(q.Get("engine")), Model: q.Get("model"), Cursor: q.Get("cursor")}
		var err error
		if q.Has("limit") {
			f.Limit, err = strconv.Atoi(q.Get("limit"))
		}
		if err == nil && q.Has("from") {
			f.From, err = time.Parse(time.RFC3339Nano, q.Get("from"))
		}
		if err == nil && q.Has("until") {
			f.Until, err = time.Parse(time.RFC3339Nano, q.Get("until"))
		}
		if err != nil {
			reply(w, nil, err)
			return
		}
		u, err := s.db.QueryUsage(f)
		reply(w, u, err)
	})
	mux.HandleFunc("POST /control/usage/query", func(w http.ResponseWriter, r *http.Request) {
		var f contract.UsageFilter
		if !decode(w, r, &f) {
			return
		}
		usage, err := s.db.QueryUsage(f)
		reply(w, usage, err)
	})
	s.admin(mux)
	expected := sha256.Sum256([]byte(secret))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		hash := sha256.Sum256([]byte(bearer(r)))
		if secret == "" || subtle.ConstantTimeCompare(hash[:], expected[:]) != 1 {
			http.Error(w, "unauthorized", 401)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) admin(mux *http.ServeMux) {
	models := s.models
	mux.HandleFunc("GET /control/models/{engine}", models.serve)
	mux.HandleFunc("GET /control/availability", func(w http.ResponseWriter, r *http.Request) {
		engines, err := s.pool.AvailableEngines(s.workerReady)
		result := map[string]any{"engines": engines}
		if r.Header.Get("X-Include-Cached-Models") == "1" {
			result["cached_models"] = models.snapshot(engines)
		}
		reply(w, result, err)
	})
	mux.HandleFunc("GET /control/realtime", s.realtimeSettings)
	mux.HandleFunc("PUT /control/realtime", s.realtimeSettings)
	mux.HandleFunc("POST /control/realtime/test", s.testRealtime)
	mux.HandleFunc("GET /control/network", s.network)
	mux.HandleFunc("PUT /control/network", s.network)
	mux.HandleFunc("POST /control/accounts/{id}/test", s.testAccount)
	mux.HandleFunc("POST /control/oauth/start", func(w http.ResponseWriter, r *http.Request) {
		var req oauth.StartRequest
		if !validBody(w, r, &req) {
			oauthReply(w, nil, oauth.ErrFlow)
			return
		}
		v, err := s.flows.Start(r.Context(), req)
		oauthReply(w, v, err)
	})
	mux.HandleFunc("POST /control/oauth/complete", func(w http.ResponseWriter, r *http.Request) {
		var req oauth.CompleteRequest
		if !validBody(w, r, &req) {
			oauthReply(w, nil, oauth.ErrFlow)
			return
		}
		v, err := s.flows.Complete(r.Context(), req)
		if err == nil {
			models.invalidate()
		}
		oauthReply(w, v, err)
	})
	putPool := func(w http.ResponseWriter, r *http.Request) {
		var p store.Pool
		if !decode(w, r, &p) {
			return
		}
		if id := r.PathValue("id"); id != "" {
			p.ID = id
		}
		err := s.db.PutPool(p)
		if err == nil {
			models.invalidate()
		}
		reply(w, nil, err)
	}
	mux.HandleFunc("POST /control/pools", putPool)
	mux.HandleFunc("PUT /control/pools/{id}", putPool)
	mux.HandleFunc("GET /control/pools", func(w http.ResponseWriter, r *http.Request) {
		pools, err := s.db.Pools()
		reply(w, pools, err)
	})
	mux.HandleFunc("DELETE /control/pools/{id}", func(w http.ResponseWriter, r *http.Request) {
		err := s.db.DeletePool(r.PathValue("id"))
		if err == nil {
			models.invalidate()
		}
		reply(w, nil, err)
	})
	putAccount := func(w http.ResponseWriter, r *http.Request) {
		var v struct {
			store.Account
			Credential *store.Credential `json:"credential"`
		}
		if !decode(w, r, &v) {
			return
		}
		if id := r.PathValue("id"); id != "" {
			v.ID = id
		}
		// Only a successful CLI login may bind a new local slot.
		if (v.Engine == contract.EngineAntigravity && v.Auth != contract.AuthAPIKey && v.Credential != nil) || s.guard.Validate(v.BaseURL) != nil {
			reply(w, nil, netguard.ErrDestination)
			return
		}
		err := s.db.PutAccount(v.Account, v.Credential)
		if err == nil {
			models.invalidate()
		}
		reply(w, nil, err)
	}
	mux.HandleFunc("POST /control/accounts", putAccount)
	mux.HandleFunc("PUT /control/accounts/{id}", putAccount)
	mux.HandleFunc("GET /control/accounts", func(w http.ResponseWriter, r *http.Request) {
		accounts, err := s.db.Accounts(contract.EngineKind(r.URL.Query().Get("engine_family")))
		reply(w, accounts, err)
	})
	mux.HandleFunc("DELETE /control/accounts/{id}", func(w http.ResponseWriter, r *http.Request) {
		err := s.db.DeleteAccount(r.PathValue("id"))
		if err == nil {
			models.invalidate()
		}
		reply(w, nil, err)
	})
}

func (s *Server) network(w http.ResponseWriter, r *http.Request) {
	g, ok := s.guard.(*netguard.Guard)
	if !ok {
		http.Error(w, "network settings unavailable", 503)
		return
	}
	v := store.NetworkSettings{AllowedHosts: []string{}}
	if r.Method == http.MethodPut && !decode(w, r, &v) {
		return
	}
	s.networkMu.Lock()
	defer s.networkMu.Unlock()
	if r.Method == http.MethodPut {
		if v.AllowedHosts == nil {
			v.AllowedHosts = []string{}
		}
		for i, host := range v.AllowedHosts {
			v.AllowedHosts[i] = strings.ToLower(strings.TrimSpace(host))
		}
		err := g.Configure(v.AllowedHosts, v.OutboundProxy, func() error { return s.db.PutNetwork(v) })
		reply(w, nil, err)
		return
	}
	v, err := s.db.Network()
	if err != nil {
		reply(w, nil, err)
		return
	}
	u, err := url.Parse(v.OutboundProxy)
	if err != nil {
		reply(w, nil, err)
		return
	}
	v.OutboundProxy = u.Redacted()
	reply(w, struct {
		store.NetworkSettings
		Defaults []string `json:"default_hosts"`
	}{v, g.DefaultHosts()}, nil)
}
