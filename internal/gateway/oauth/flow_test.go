package oauth

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/netguard"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

func flowDB(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "gateway.db"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.PutPool(store.Pool{ID: "p", Name: "Main"}); err != nil {
		t.Fatal(err)
	}
	return db
}

type flowPolicy struct {
	*netguard.Guard
	reply func(*http.Request) (int, string)
}

func (p flowPolicy) Client() *http.Client { return &http.Client{Transport: p} }
func (p flowPolicy) RoundTrip(r *http.Request) (*http.Response, error) {
	code, body := p.reply(r)
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestProviderDefaultsAndExpiry(t *testing.T) {
	g := netguard.New()
	m := NewFlowManager(flowDB(t), g)
	for _, kind := range []contract.EngineKind{contract.EngineClaude, contract.EngineCodex, contract.EngineGrok, contract.EngineGemini} {
		r := StartRequest{Engine: kind, PoolID: "p", Mode: "pkce"}
		if kind == contract.EngineGemini {
			r.ClientID, r.ClientSecret = "fixture", "fixture-secret"
		}
		a, err := m.Start(t.Context(), r)
		if err != nil {
			t.Fatal(kind, err)
		}
		b, err := m.Start(t.Context(), r)
		if err != nil || a.State == b.State || a.FlowID == b.FlowID {
			t.Fatal("flow randomness", err)
		}
		u, err := url.Parse(a.AuthorizeURL)
		if err != nil || u.Scheme != "https" || u.Query().Get("client_id") == "" || u.Query().Get("redirect_uri") == "" {
			t.Fatal(kind, err)
		}
		if g.Validate(defaults[kind].token) == nil {
			t.Fatal("login host allowed for inference")
		}
		m.flows[a.FlowID].expires = time.Now().Add(-time.Second)
		if _, err = m.Complete(t.Context(), CompleteRequest{FlowID: a.FlowID, Code: "code", State: a.State}); !errors.Is(err, ErrFlow) {
			t.Fatal("accepted expired flow")
		}
	}
	for _, r := range []StartRequest{
		{PoolID: "p", Engine: "other"}, {Engine: contract.EngineClaude, PoolID: "none"},
		{PoolID: "p", Engine: contract.EngineGrok, BaseURL: "https://auth.x.ai"},
		{PoolID: "p", Engine: contract.EngineCodex, TokenURL: "https://unknown.example/token"},
		{PoolID: "p", Engine: contract.EngineClaude, RedirectURI: "http://example.com/callback"},
		{PoolID: "p", Engine: contract.EngineGemini, DeviceURL: "http://localhost", Mode: "device"},
	} {
		if _, err := m.Start(t.Context(), r); err == nil {
			t.Fatal("bad flow accepted", r)
		}
	}
}

func TestDevicePendingAndSlowDown(t *testing.T) {
	calls := 0
	p := flowPolicy{netguard.New("up.example"), func(r *http.Request) (int, string) {
		calls++
		if err := r.ParseForm(); err != nil || r.Form.Get("client_id") != "operator" {
			t.Fatal("device client")
		}
		switch calls {
		case 1:
			if r.URL.Path != "/device" || r.Form.Get("scope") != "offline_access" {
				t.Fatal("device request")
			}
			return 200, `{"verification_uri":"https://login.example/activate","device_code":"hidden","user_code":"ABCD","interval":3,"expires_in":180}`
		default:
			if r.URL.Path != "/token" || r.Form.Get("device_code") != "hidden" || r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:device_code" {
				t.Fatal("poll request")
			}
			switch calls {
			case 2:
				return 400, `{"error":"authorization_pending"}`
			case 3:
				return 400, `{"error":"slow_down"}`
			}
			return 200, `{"access_token":"access","refresh_token":"refresh","expires_in":3600}`
		}
	}}
	t.Setenv("GATEWAY_GROK_CLIENT_ID", "operator")
	t.Setenv("GATEWAY_GROK_DEVICE_URL", "https://up.example/device")
	m := NewFlowManager(flowDB(t), p)
	start, err := m.Start(t.Context(), StartRequest{PoolID: "p", Engine: contract.EngineGrok, Mode: "device", TokenURL: "https://up.example/token", Scopes: Scopes{"offline_access"}})
	if err != nil || start.Interval != 3 || start.UserCode != "ABCD" || start.VerificationURI != "https://login.example/activate" || start.State != "" || time.Until(start.ExpiresAt) > 180*time.Second {
		t.Fatal("device start", err)
	}
	r := CompleteRequest{FlowID: start.FlowID}
	for i, interval := range []int{3, 8} {
		for range 2 {
			out, err := m.Complete(t.Context(), r)
			if !errors.Is(err, ErrPending) || out.Interval != interval || calls != i+2 {
				t.Fatal("device poll interval", calls, err)
			}
		}
		m.flows[r.FlowID].nextPoll = time.Time{}
	}
	done, err := m.Complete(t.Context(), r)
	if err != nil || done.AccountID == "" || done.Status != store.Healthy || calls != 4 {
		t.Fatal("device completion", err)
	}
	if _, err = m.Complete(t.Context(), r); !errors.Is(err, ErrFlow) {
		t.Fatal("device flow replay")
	}
}

func TestConcurrentRawCodeExchange(t *testing.T) {
	var calls, success atomic.Int32
	p := flowPolicy{netguard.New("up.example"), func(r *http.Request) (int, string) {
		calls.Add(1)
		return 200, `{"access_token":"access","expires_in":3600}`
	}}
	m := NewFlowManager(flowDB(t), p)
	start, err := m.Start(t.Context(), StartRequest{PoolID: "p", Engine: contract.EngineCodex, Mode: "pkce", AuthorizeURL: "https://up.example/authorize", TokenURL: "https://up.example/token"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if _, err := m.Complete(t.Context(), CompleteRequest{FlowID: start.FlowID, State: start.State, Code: "code"}); err == nil {
				success.Add(1)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 || success.Load() != 1 {
		t.Fatal("duplicate exchange")
	}
}
