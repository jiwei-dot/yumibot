// Package server serves the public C5 application and a separate internal C4 handler.
package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/jiwei-dot/yumibot/internal/auth"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
	"github.com/jiwei-dot/yumibot/internal/modelcatalog"
	"github.com/jiwei-dot/yumibot/internal/policy"
	"github.com/jiwei-dot/yumibot/internal/sandbox"
	"github.com/jiwei-dot/yumibot/internal/store"
)

// SandboxRuntime accepts authenticated user IDs. AcquireVNC returns the private
// RFB stream and an activity release function, both owned by the caller.
type SandboxRuntime interface {
	ValidateSkillsDir(string) error
	UpdateRuntime(sandbox.Config)
	Status(context.Context, string) (contract.SandboxInfo, error)
	Wake(context.Context, string) (contract.SandboxInfo, error)
	Reset(context.Context, string) (contract.SandboxInfo, error)
	WorkspaceDir(string) (string, error)
	AcquireVNC(context.Context, string) (net.Conn, func(), error)
}

type Config struct {
	Store   *store.Store
	Sandbox SandboxRuntime
	// Supply Gateway, Acquire, Resolve, optional operator model restrictions
	// and internal URLs. New wires storage, policy, history and live delivery.
	Control                        control.Config
	GatewayEndpoint, GatewaySecret string
	SecureCookies                  bool
	Static                         fs.FS
}

type Server struct {
	localBridge  contract.LocalBridge
	db           *store.Store
	auth         *auth.Service
	sandbox      SandboxRuntime
	turns        *control.Orchestrator
	gateway      contract.GatewayControlClient
	restrictions []string
	admin        *adminClient
	quotaMu      sync.RWMutex
	runtimeMu    sync.Mutex
	live         subscribers
	static       fs.FS
}

func New(c Config) *Server {
	cfg := c.Control
	if cfg.Gateway == nil {
		cfg.Gateway = control.NewGatewayClient(c.GatewayEndpoint, c.GatewaySecret)
	}
	s := &Server{db: c.Store, auth: auth.New(c.Store, c.SecureCookies), sandbox: c.Sandbox, gateway: cfg.Gateway,
		restrictions: cfg.AllowedModels, admin: newAdminClient(c.GatewayEndpoint, c.GatewaySecret)}
	cfg.Store, cfg.History, cfg.Policy, cfg.Emit = c.Store, c.Store.LoadHandoff, s.currentPolicy, s.Emit
	cfg.UserQuota, cfg.PrepareLease = s.db.EffectiveQuota, s.syncQuota
	cfg.UserRole = func(ctx context.Context, id string) (string, error) {
		u, err := s.db.User(ctx, id)
		if u.Status == contract.UserDisabled {
			return "", control.ErrUserDisabled
		}
		return u.Role, err
	}
	cfg.ModelCatalog = s.effectiveCatalog
	cfg.Workspace = s.workspace
	resolve := cfg.Resolve
	cfg.ResolveAuto = func(ctx context.Context, exclude contract.EngineKind, kind contract.WorkspaceKind) (contract.EngineRunner, string, error) {
		return s.resolveAuto(ctx, resolve, exclude, kind)
	}
	cfg.ResolveReview = s.reviewResolver(cfg.Resolve)
	cfg.Resolve = s.withAutoOrder(cfg.Resolve)
	s.turns = control.NewOrchestrator(cfg)
	s.static = c.Static
	return s
}

func (s *Server) currentPolicy() contract.ProductPolicy {
	settings, err := s.db.Settings(context.Background())
	if err != nil {
		return contract.ProductPolicy{}
	}
	return settings.Policy
}

type endpoint func(http.ResponseWriter, *http.Request, store.User) error

func (s *Server) protected(admin bool, fn endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, err := s.auth.Authenticate(r)
		if err == nil && admin && u.Role != "admin" {
			err = control.ErrForbidden
		}
		if err == nil {
			err = fn(w, r, u)
		}
		if err != nil {
			s.failure(w, err)
		}
	}
}

// Handler is safe to expose publicly. DelegateHandler belongs on its own listener.
func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/auth/status", s.authStatus)
	m.HandleFunc("POST /api/auth/register", s.signIn)
	m.HandleFunc("POST /api/auth/login", s.signIn)
	m.HandleFunc("POST /api/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		if err := s.auth.Logout(w, r); err != nil {
			s.failure(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	api := func(pattern string, fn endpoint) { m.HandleFunc(pattern, s.protected(false, fn)) }
	api("GET /api/auth/me", func(w http.ResponseWriter, r *http.Request, u store.User) error {
		reply(w, 200, object{"user": u})
		return nil
	})
	api("GET /api/bootstrap", s.bootstrap)
	api("GET /api/usage/me", s.myUsage)
	api("GET /api/usage/me/turns/{root_turn_id}", s.myTurnUsage)
	api("GET /api/workspaces", s.workspaces)
	api("POST /api/workspaces/cloud", s.cloudWorkspace)
	api("PUT /api/workspaces/cloud/{id}", s.cloudWorkspace)
	api("DELETE /api/workspaces/cloud/{id}", s.cloudWorkspace)
	api("GET /api/local/browser-connect", s.browserConnect)
	api("DELETE /api/local/devices/{id}", s.revokeDevice)
	api("GET /api/threads", s.listThreads)
	api("POST /api/threads", s.createThread)
	api("GET /api/threads/{id}", s.thread)
	api("DELETE /api/threads/{id}", s.deleteThread)
	api("POST /api/threads/{id}/attachments", s.upload)
	api("GET /api/threads/{id}/attachments/{attachmentID}/preview", s.attachmentPreview)
	api("GET /api/threads/{id}/attachments/{attachmentID}/download", s.attachmentDownload)
	api("POST /api/threads/{id}/turns", s.start)
	api("GET /api/threads/{id}/turns/{turn}", s.turn)
	api("POST /api/turns/{id}/cancel", s.cancel)
	api("GET /api/sandbox", s.sandboxAction)
	api("POST /api/sandbox/wake", s.sandboxAction)
	api("POST /api/sandbox/reset", s.sandboxAction)
	api("GET /api/sandbox/files", s.files)
	api("GET /api/sandbox/download", s.files)
	api("GET /api/sandbox/preview", s.files)
	api("GET /api/sandbox/media", s.files)
	api("GET /api/sandbox/source", s.files)
	api("GET /api/sandbox/vnc", s.vnc)
	api("GET /api/events", s.events)
	admin := func(pattern string, fn endpoint) { m.HandleFunc(pattern, s.protected(true, fn)) }
	admin("GET /api/admin/policy", s.settings)
	admin("PUT /api/admin/policy", s.settings)
	admin("GET /api/admin/users", s.users)
	admin("PUT /api/admin/users/{id}/status", s.setUserStatus)
	admin("GET /api/admin/invites", s.listInvites)
	admin("POST /api/admin/invites", s.createInvite)
	admin("DELETE /api/admin/invites/{id}", s.revokeInvite)
	for _, method := range []string{"GET", "PUT"} {
		admin(method+" /api/admin/runtime", s.runtime)
		admin(method+" /api/admin/providers/{engine}/models", s.providerModels)
		admin(method+" /api/admin/quotas/default", s.manageDefaultQuota)
		admin(method+" /api/admin/network", s.network)
	}
	admin("POST /api/admin/oauth/start", s.startOAuth)
	admin("POST /api/admin/oauth/complete", s.completeOAuth)
	admin("POST /api/admin/accounts/{id}/test", s.testAccount)
	admin("PUT /api/admin/quotas/{user_id}", s.updateQuota)
	admin("DELETE /api/admin/quotas/{user_id}", s.updateQuota)
	admin("GET /api/admin/usage", s.usage)
	for _, collection := range []string{"pools", "accounts"} {
		for _, method := range []string{"GET", "POST", "PUT", "DELETE"} {
			pattern := method + " /api/admin/" + collection
			admin(pattern, s.collection(collection))
			if method == "PUT" || method == "DELETE" {
				admin(pattern+"/{id}", s.collection(collection))
			}
		}
	}
	m.HandleFunc("GET /oauth/callback", s.oauthCallback)
	if s.static != nil {
		m.Handle("/api/", http.NotFoundHandler())
		m.Handle("/internal/", http.NotFoundHandler())
		m.Handle("/", http.FileServerFS(s.static))
	}
	return http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		m.ServeHTTP(w, r)
	}))
}

func (s *Server) DelegateHandler() http.Handler {
	m := http.NewServeMux()
	m.Handle("/internal/mcp", s.turns.MCPHandler())
	return m
}

type object = map[string]any

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

var (
	errLarge   = errors.New("request too large")
	errGateway = errors.New("gateway request failed")
)

func (s *Server) failure(w http.ResponseWriter, err error) {
	if signIn, ok := err.(signInError); ok {
		reply(w, http.StatusBadRequest, contract.ProjectedResponse{Error: signIn.public})
		return
	}
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, control.ErrDeviceOffline):
		status = http.StatusConflict
	case errors.Is(err, control.ErrWorkspaceEngine):
		status = http.StatusBadRequest
	case errors.Is(err, auth.ErrInvalidInvite):
		reply(w, http.StatusForbidden, contract.ProjectedResponse{Error: &contract.ProjectedError{
			Code: "invite_required", Message: "Valid invite code required.",
		}})
		return
	case errors.Is(err, auth.ErrInvalidEmail):
		reply(w, http.StatusBadRequest, contract.ProjectedResponse{Error: &contract.ProjectedError{
			Code: "invalid_email", Message: "Enter a valid email address.",
		}})
		return
	case errors.Is(err, auth.ErrInvalidUsername):
		reply(w, http.StatusBadRequest, contract.ProjectedResponse{Error: &contract.ProjectedError{
			Code: "invalid_username", Message: "Enter a valid username.",
		}})
		return
	case errors.Is(err, auth.ErrInvalidPassword):
		reply(w, http.StatusBadRequest, contract.ProjectedResponse{Error: &contract.ProjectedError{
			Code: "invalid_password", Message: "Password must be 8 to 72 characters.",
		}})
		return
	case errors.Is(err, store.ErrDuplicateUser):
		reply(w, http.StatusConflict, contract.ProjectedResponse{Error: &contract.ProjectedError{
			Code: "duplicate_user", Message: "That email or username is already registered.",
		}})
		return
	case errors.Is(err, auth.ErrUnauthorized):
		status = 401
	case errors.Is(err, control.ErrForbidden):
		status = 403
	case errors.Is(err, sql.ErrNoRows):
		status = 404
	case errors.Is(err, store.ErrConflict):
		status = 409
	case errors.Is(err, store.ErrInvalidWorkspace), errors.Is(err, store.ErrInvalidInviteOptions), errors.Is(err, auth.ErrInvalidRegistration),
		errors.Is(err, control.ErrInvalidRequest), errors.Is(err, policy.ErrModelNotAllowed), errors.Is(err, modelcatalog.ErrInvalid):
		status = 400
	case errors.Is(err, errLarge):
		status = 413
	case errors.Is(err, errGateway):
		status = 502
	}
	out := policy.Project(s.currentPolicy(), contract.ProjectionInput{Err: err})
	switch out.Error.Code {
	case contract.ErrCodeUserDisabled:
		status = http.StatusForbidden
	case contract.ErrCodeConcurrencyExceeded, contract.ErrCodeQuotaWindowExceeded, contract.ErrCodeQuotaRootExceeded, contract.ErrCodeRateLimited:
		status = http.StatusTooManyRequests
	case contract.ErrCodeModelNotAllowed:
		status = http.StatusBadRequest
	case contract.ErrCodeCapacityUnavailable:
		status = http.StatusServiceUnavailable
	}
	reply(w, status, out)
}

func decode(w http.ResponseWriter, r *http.Request, out any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil || d.Decode(new(any)) != io.EOF {
		return control.ErrInvalidRequest
	}
	return nil
}

func (s *Server) authStatus(w http.ResponseWriter, r *http.Request) {
	initialized, err := s.auth.HasUsers(r.Context())
	if err != nil {
		if r.URL.Path == "/api/auth/login" && errors.Is(err, auth.ErrUnauthorized) {
			reply(w, http.StatusUnauthorized, contract.ProjectedResponse{Error: &contract.ProjectedError{
				Code: "invalid_credentials", Message: "Invalid email or password.",
			}})
			return
		}
		s.failure(w, err)
		return
	}
	reply(w, 200, object{"initialized": initialized})
}

func (s *Server) signIn(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email, Username, Password string
		InviteCode                string `json:"invite_code"`
	}
	if err := decode(w, r, &in); err != nil {
		s.failure(w, err)
		return
	}
	var u store.User
	var err error
	status := 200
	if r.URL.Path == "/api/auth/register" {
		status = 201
		u, err = s.auth.Register(w, r, in.Email, in.Username, in.Password, in.InviteCode)
	} else {
		u, err = s.auth.Login(w, r, in.Email, in.Password)
	}
	if err != nil {
		if r.URL.Path == "/api/auth/login" && errors.Is(err, auth.ErrUnauthorized) {
			reply(w, http.StatusUnauthorized, contract.ProjectedResponse{Error: &contract.ProjectedError{
				Code: "invalid_credentials", Message: "Invalid email or password.",
			}})
			return
		}
		s.failure(w, err)
		return
	}
	if status == http.StatusCreated {
		// Redemption and session creation are already committed. A later lease
		// always requires a successful sync, even if gatewayd is offline now.
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		_, _ = s.syncQuota(ctx, u.ID)
	}
	reply(w, status, object{"user": u})
}

func (s *Server) bootstrap(w http.ResponseWriter, r *http.Request, u store.User) error {
	cfg, err := s.db.Settings(r.Context())
	if err != nil {
		return err
	}
	catalog := []modelcatalog.ProviderCatalog{}
	if cfg.Policy.AllowModelSelection {
		catalog, err = s.effectiveCatalog(r.Context())
		if err != nil {
			return err
		}
	}
	info, err := s.sandbox.Status(r.Context(), u.ID)
	if err != nil {
		return err
	}
	type provider struct {
		modelcatalog.ProviderCatalog
		contract.EngineCapabilities
	}
	providers := make([]provider, len(catalog))
	for i, p := range catalog {
		providers[i] = provider{p, contract.CapabilitiesFor(p.Engine)}
	}
	reply(w, 200, object{"user": u, "policy": cfg.Policy, "model_catalog": providers, "allowed_models": modelcatalog.Modes(catalog), "sandbox": info})
	return nil
}

// Shutdown stops background turns after both HTTP listeners have drained.
func (s *Server) Shutdown(ctx context.Context) error {
	return s.turns.Shutdown(ctx)
}
