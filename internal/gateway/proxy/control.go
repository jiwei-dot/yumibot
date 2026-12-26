// Package proxy implements two disjoint HTTP surfaces: authenticated loopback
// control (C1) and sandbox-facing, lease-only inference (C3).
package proxy

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/netguard"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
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
	mux.HandleFunc("PUT /control/quotas/{user_id}", func(w http.ResponseWriter, r *http.Request) {
		var q contract.UserQuota
		if decode(w, r, &q) {
			reply(w, nil, s.db.SyncUserQuota(r.PathValue("user_id"), q))
		}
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
	putPool := func(w http.ResponseWriter, r *http.Request) {
		var p store.Pool
		if !decode(w, r, &p) {
			return
		}
		if id := r.PathValue("id"); id != "" {
			p.ID = id
		}
		reply(w, nil, s.db.PutPool(p))
	}
	mux.HandleFunc("POST /control/pools", putPool)
	mux.HandleFunc("PUT /control/pools/{id}", putPool)
	mux.HandleFunc("GET /control/pools", func(w http.ResponseWriter, r *http.Request) {
		pools, err := s.db.Pools()
		reply(w, pools, err)
	})
	mux.HandleFunc("DELETE /control/pools/{id}", func(w http.ResponseWriter, r *http.Request) {
		reply(w, nil, s.db.DeletePool(r.PathValue("id")))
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
		if s.guard.Validate(v.BaseURL) != nil {
			reply(w, nil, netguard.ErrDestination)
			return
		}
		reply(w, nil, s.db.PutAccount(v.Account, v.Credential))
	}
	mux.HandleFunc("POST /control/accounts", putAccount)
	mux.HandleFunc("PUT /control/accounts/{id}", putAccount)
	mux.HandleFunc("GET /control/accounts", func(w http.ResponseWriter, r *http.Request) {
		accounts, err := s.db.Accounts(contract.EngineKind(r.URL.Query().Get("engine_family")))
		reply(w, accounts, err)
	})
	mux.HandleFunc("DELETE /control/accounts/{id}", func(w http.ResponseWriter, r *http.Request) {
		reply(w, nil, s.db.DeleteAccount(r.PathValue("id")))
	})
}
