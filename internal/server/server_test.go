package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
	runners "github.com/jiwei-dot/yumibot/internal/engine"
	"github.com/jiwei-dot/yumibot/internal/fsroot"
	"github.com/jiwei-dot/yumibot/internal/policy"
	"github.com/jiwei-dot/yumibot/internal/sandbox"
	"github.com/jiwei-dot/yumibot/internal/store"
)

type runtimeStub struct {
	settings sandbox.Config
	dir      string
	vnc      net.Conn
	released chan struct{}
	runs     chan contract.RunSpec
}

func (rt *runtimeStub) UpdateRuntime(cfg sandbox.Config) { rt.settings = cfg }
func (rt *runtimeStub) ValidateSkillsDir(dir string) error {
	return sandbox.NewManager(sandbox.Config{DataDir: rt.dir}).ValidateSkillsDir(dir)
}
func (rt *runtimeStub) Status(_ context.Context, id string) (contract.SandboxInfo, error) {
	return contract.SandboxInfo{ID: "box-" + id, UserID: id, State: contract.SandboxRunning}, nil
}
func (rt *runtimeStub) Wake(ctx context.Context, id string) (contract.SandboxInfo, error) {
	return rt.Status(ctx, id)
}
func (rt *runtimeStub) Reset(ctx context.Context, id string) (contract.SandboxInfo, error) {
	info, err := rt.Status(ctx, id)
	info.State = contract.SandboxStopped
	return info, err
}
func (rt *runtimeStub) WorkspaceDir(id string) (string, error) { return rt.dir, nil }
func (rt *runtimeStub) AcquireVNC(context.Context, string) (net.Conn, func(), error) {
	return rt.vnc, func() { close(rt.released) }, nil
}
func (rt *runtimeStub) StartRun(_ context.Context, s contract.RunSpec) (contract.RunHandle, error) {
	rt.runs <- s
	return contract.RunHandle{TurnID: s.TurnID}, nil
}
func (rt *runtimeStub) StreamRun(ctx context.Context, _ string) iter.Seq2[contract.RunChunk, error] {
	return func(yield func(contract.RunChunk, error) bool) {
		if yield(contract.RunChunk{Data: []byte("live detail")}, nil) {
			<-ctx.Done()
		}
	}
}
func (rt *runtimeStub) KillTree(context.Context, string) error { return nil }
func (rt *runtimeStub) Health(context.Context) error           { return nil }

type engine struct{}

func (engine) Kind() contract.EngineKind { return contract.EngineCodex }
func (engine) BuildRunSpec(in contract.RunBuildInput) (contract.RunSpec, error) {
	return contract.RunSpec{Stdin: in.Prompt}, nil
}
func (engine) ParseStream(_ string, stream iter.Seq2[contract.RunChunk, error]) iter.Seq2[contract.TurnEvent, error] {
	return func(yield func(contract.TurnEvent, error) bool) {
		for data, err := range stream {
			if !yield(contract.TurnEvent{Kind: contract.EventDetail, Text: string(data.Data)}, err) {
				return
			}
		}
	}
}

type gateway struct {
	leases  sync.Map
	quota   contract.UserQuota
	quotaID string
	filter  contract.UsageFilter
}

func (g *gateway) IssueLease(_ context.Context, r contract.LeaseRequest) (contract.Lease, error) {
	token := "ticket-" + r.TurnID
	g.leases.Store(token, r)
	return contract.Lease{Token: token}, nil
}
func (g *gateway) VerifyLease(_ context.Context, token string, _ contract.LeaseScope) (contract.LeaseClaims, error) {
	v, ok := g.leases.Load(token)
	if !ok {
		return contract.LeaseClaims{}, errors.New("invalid lease")
	}
	r := v.(contract.LeaseRequest)
	return contract.LeaseClaims{TurnID: r.TurnID, RootTurnID: r.RootTurnID, ParentTurnID: r.ParentTurnID, UserID: r.UserID, SandboxID: r.SandboxID, ThreadID: r.ThreadID, Scopes: r.Scopes}, nil
}
func (g *gateway) RevokeTree(context.Context, string) error { return nil }
func (g *gateway) SyncUserQuota(_ context.Context, id string, q contract.UserQuota) error {
	g.quotaID, g.quota = id, q
	return nil
}
func (g *gateway) QueryUsage(_ context.Context, f contract.UsageFilter) (contract.UsageSummary, error) {
	g.filter = f
	return contract.UsageSummary{CostMicros: 42}, nil
}

type fixture struct {
	*Server
	rt       *runtimeStub
	gw       *gateway
	public   http.Handler
	internal http.Handler
	url      string
}

type browser struct {
	store.User
	cookie *http.Cookie
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) *fixture {
	t.Helper()
	return setupWithGateway(t, nil)
}

func setupWithGateway(t *testing.T, client contract.GatewayControlClient) *fixture {
	t.Helper()
	db, err := store.Open(":memory:")
	check(t, err)
	t.Cleanup(func() { db.Close() })
	rt := &runtimeStub{dir: t.TempDir(), runs: make(chan contract.RunSpec, 10), released: make(chan struct{})}
	gw := &gateway{}
	if client == nil {
		client = gw
	}
	srv := New(Config{Store: db, Sandbox: rt, Control: control.Config{Gateway: client,
		Acquire: func(ctx context.Context, user, box string) (contract.TurnRunnerClient, func(), error) {
			if box != "box-"+user {
				return nil, nil, errors.New("wrong sandbox")
			}
			return rt, func() {}, nil
		},
		Resolve: func(hint contract.EngineKind, mode string) (contract.EngineRunner, string, error) {
			return engine{}, strings.TrimPrefix(mode, "codex:"), nil
		},
	}})
	h := srv.Handler()
	hs := httptest.NewServer(h)
	t.Cleanup(hs.Close)
	return &fixture{srv, rt, gw, h, srv.DelegateHandler(), "ws" + strings.TrimPrefix(hs.URL, "http")}
}

func request(t *testing.T, h http.Handler, b browser, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if b.cookie != nil {
		r.AddCookie(b.cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, want, w.Body.String())
	}
	return w
}
func (f *fixture) call(t *testing.T, b browser, method, path, body string, status int) string {
	t.Helper()
	return request(t, f.public, b, method, path, body, status).Body.String()
}
func (f *fixture) register(t *testing.T, name string) browser {
	t.Helper()
	ctx := t.Context()
	initialized, err := f.db.HasUsers(ctx)
	check(t, err)
	var code string
	if initialized {
		users, err := f.db.Users(ctx)
		check(t, err)
		_, code, err = f.db.CreateInvite(ctx, users[0].ID, "", 1, nil)
		check(t, err)
	}
	return f.registerWithInvite(t, name, code)
}

func (f *fixture) registerWithInvite(t *testing.T, name, code string) browser {
	t.Helper()
	body := fmt.Sprintf(`{"email":"%s@example.org","username":%q,"password":"test-pass","invite_code":%q}`, name, name, code)
	w := request(t, f.public, browser{}, "POST", "/api/auth/register", body, 201)
	var response struct{ User store.User }
	check(t, json.Unmarshal(w.Body.Bytes(), &response))
	return browser{response.User, w.Result().Cookies()[0]}
}
func (f *fixture) create(t *testing.T, b browser) string {
	t.Helper()
	var v struct{ Thread store.Thread }
	check(t, json.Unmarshal([]byte(f.call(t, b, "POST", "/api/threads", `{"title":"Example"}`, 201)), &v))
	if v.Thread.ID == "" {
		t.Fatal("missing thread id")
	}
	return v.Thread.ID
}
func (f *fixture) dial(t *testing.T, b browser, path string) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.DefaultDialer.Dial(f.url+path, http.Header{"Cookie": {b.cookie.String()}})
	check(t, err)
	t.Cleanup(func() { c.Close() })
	return c
}
func readEvent(t *testing.T, c *websocket.Conn) string {
	t.Helper()
	check(t, c.SetReadDeadline(time.Now().Add(3*time.Second)))
	kind, data, err := c.ReadMessage()
	check(t, err)
	if kind != websocket.TextMessage {
		t.Fatal(kind)
	}
	return string(data)
}
func contains(t *testing.T, text string, want bool, values ...string) {
	t.Helper()
	for _, value := range values {
		if strings.Contains(text, value) != want {
			t.Fatalf("contains %q = %v wanted in %s", value, want, text)
		}
	}
}

func TestInviteOnlyRegistration(t *testing.T) {
	f := setup(t)
	const invites = "/api/admin/invites"
	const register = "/api/auth/register"
	status := func(want bool) {
		t.Helper()
		got := f.call(t, browser{}, "GET", "/api/auth/status", "", 200)
		if strings.TrimSpace(got) != fmt.Sprintf(`{"initialized":%t}`, want) {
			t.Fatal(got)
		}
	}
	status(false)
	admin := f.register(t, "admin")
	if admin.Role != "admin" {
		t.Fatal(admin)
	}
	status(true)
	f.call(t, browser{}, "GET", invites, "", 401)
	if got := f.call(t, admin, "GET", invites, "", 200); strings.TrimSpace(got) != `{"invites":[]}` {
		t.Fatal(got)
	}
	for _, body := range []string{"null", `{"max_uses":-1}`, `{"max_uses":1001}`, `{"expires_hours":-1}`, `{"expires_hours":8761}`, `{"label":"x\ny"}`} {
		f.call(t, admin, "POST", invites, body, 400)
	}
	f.call(t, admin, "DELETE", invites+"/invalid", "", 400)
	f.call(t, admin, "DELETE", invites+"/"+admin.ID, "", 404)

	rejected := func(code string) {
		t.Helper()
		body := `{"email":"guest@example.org","username":"guest","password":"test-pass"`
		if code != "" {
			body += fmt.Sprintf(`,"invite_code":%q`, code)
		}
		w := request(t, f.public, browser{}, "POST", register, body+"}", 403)
		if strings.TrimSpace(w.Body.String()) != `{"error":{"code":"invite_required","message":"Valid invite code required."}}` || len(w.Result().Cookies()) != 0 {
			t.Fatalf("unexpected rejection: %s", w.Body.String())
		}
	}
	rejected("")
	rejected("wrong")
	past := time.Now().Add(-time.Hour)
	_, expired, err := f.db.CreateInvite(t.Context(), admin.ID, "", 1, &past)
	check(t, err)
	rejected(expired)

	mint := func(body string) (store.Invite, string) {
		t.Helper()
		var reply struct {
			Invite store.Invite
			Code   string
		}
		got := f.call(t, admin, "POST", invites, body, 201)
		check(t, json.Unmarshal([]byte(got), &reply))
		if !reply.Invite.Active || reply.Invite.ID == "" || len(reply.Code) != 27 || reply.Invite.CodePrefix != reply.Code[:7] || strings.Count(got, reply.Code) != 1 {
			t.Fatal("missing invite metadata or incorrect code disclosure")
		}
		return reply.Invite, reply.Code
	}
	single, revoked := mint("{}")
	if single.MaxUses != 1 || single.ExpiresAt != nil {
		t.Fatal(single)
	}
	f.call(t, admin, "DELETE", invites+"/"+single.ID, "", 204)
	f.call(t, admin, "DELETE", invites+"/"+single.ID, "", 204)
	rejected(revoked)

	team, code := mint(`{"label":"team","max_uses":2,"expires_hours":24}`)
	if team.MaxUses != 2 || team.Label != "team" || team.ExpiresAt == nil || time.Until(*team.ExpiresAt) < 23*time.Hour {
		t.Fatal(team)
	}
	if got := strings.TrimSpace(f.call(t, browser{}, "POST", register, fmt.Sprintf(`{"email":"a@example.org","username":" ","password":"test-pass","invite_code":%q}`, code), 400)); got != `{"error":{"code":"invalid_username","message":"Enter a valid username."}}` {
		t.Fatal(got)
	}
	if got := strings.TrimSpace(f.call(t, browser{}, "POST", register, fmt.Sprintf(`{"email":"short@example.org","username":"short","password":"123","invite_code":%q}`, code), 400)); got != `{"error":{"code":"invalid_password","message":"Password must be 8 to 72 bytes. Some characters use more than one byte."}}` {
		t.Fatal(got)
	}
	if got := strings.TrimSpace(f.call(t, browser{}, "POST", register, fmt.Sprintf(`{"email":"not-an-email","username":"badmail","password":"test-pass","invite_code":%q}`, code), 400)); got != `{"error":{"code":"invalid_email","message":"Enter a valid email address."}}` {
		t.Fatal(got)
	}
	if got := strings.TrimSpace(f.call(t, browser{}, "POST", register, fmt.Sprintf(`{"email":"admin@example.org","username":"other","password":"test-pass","invite_code":%q}`, code), 409)); got != `{"error":{"code":"duplicate_user","message":"That email or username is already registered."}}` {
		t.Fatal(got)
	}
	if got := strings.TrimSpace(f.call(t, browser{}, "POST", "/api/auth/login", `{"email":"admin@example.org","password":"wrong-pass"}`, 401)); got != `{"error":{"code":"invalid_credentials","message":"Invalid email or password."}}` {
		t.Fatal(got)
	}
	alice := f.registerWithInvite(t, "alice", code)
	f.call(t, alice, "GET", invites, "", 403)
	f.call(t, alice, "POST", invites, "{}", 403)
	f.call(t, alice, "DELETE", invites+"/"+team.ID, "", 403)
	bob := f.registerWithInvite(t, "bob", code)
	if alice.Role != "user" || bob.Role != "user" {
		t.Fatal(alice.Role, bob.Role)
	}
	rejected(code)
	got := f.call(t, admin, "GET", invites, "", 200)
	contains(t, got, false, code, expired, revoked, "code_hash", `"code":`)
	var list struct{ Invites []store.Invite }
	check(t, json.Unmarshal([]byte(got), &list))
	items := list.Invites
	if len(items) != 3 || items[0].ID != team.ID || items[0].UsedCount != 2 || items[0].Active ||
		items[1].ID != single.ID || items[1].RevokedAt == nil || items[1].Active || items[2].Active {
		t.Fatal(items)
	}
}

func TestAuthAndAdminAccess(t *testing.T) {
	f := setup(t)
	for _, p := range []string{
		"/api/auth/me", "/api/bootstrap", "/api/threads", "/api/events", "/api/admin/users",
		"/api/sandbox/vnc", "/api/sandbox/download", "/api/sandbox/preview", "/api/sandbox/media", "/api/sandbox/source",
		"/api/threads/t/attachments/a/preview", "/api/threads/t/attachments/a/download",
	} {
		f.call(t, browser{}, "GET", p, "", 401)
	}
	a, b := f.register(t, "admin"), f.register(t, "user")
	if a.Role != "admin" || b.Role != "user" {
		t.Fatal(a.Role, b.Role)
	}
	me := f.call(t, a, "GET", "/api/auth/me", "", 200)
	contains(t, me, true, a.Email)
	contains(t, me, false, "password", "hash", a.cookie.Value)
	for _, s := range []string{"GET policy", "PUT policy", "GET users", "PUT quotas/" + b.ID, "GET usage", "GET pools", "POST accounts", "DELETE accounts/x", "PUT pools/x",
		"GET runtime", "PUT runtime", "GET quotas/default", "PUT quotas/default", "GET network", "PUT network",
		"GET realtime", "PUT realtime", "POST realtime/test",
		"POST oauth/start", "POST oauth/complete", "POST accounts/x/test"} {
		method, name, _ := strings.Cut(s, " ")
		f.call(t, b, method, "/api/admin/"+name, "{}", 403)
	}
	f.call(t, b, "POST", "/api/auth/logout", "", 204)
	f.call(t, b, "GET", "/api/auth/me", "", 401)
	f.call(t, browser{}, "POST", "/api/auth/login", `{"email":"user@example.org","password":"wrong"}`, 401)
	w := request(t, f.public, browser{}, "POST", "/api/auth/login", `{"email":"user@example.org","password":"test-pass"}`, 200)
	if w.Result().Cookies()[0].Value == b.cookie.Value {
		t.Fatal("cookie reused")
	}
	f.call(t, a, "PUT", "/api/admin/quotas/"+b.ID, `{"daily_api_micros":12,"requests_per_minute":9}`, 200)
	if f.gw.quotaID != b.ID || f.gw.quota.DailyAPIMicros != 12 {
		t.Fatal("quota not synced")
	}
	contains(t, f.call(t, a, "GET", "/api/admin/users", "", 200), true, `"daily_api_micros":12`, b.Email)
	contains(t, f.call(t, a, "GET", "/api/admin/usage?user_id="+b.ID+"&turn_id=t", "", 200), true, `"cost_micros":42`)
	if f.gw.filter.UserID != b.ID || f.gw.filter.TurnID != "t" {
		t.Fatal(f.gw.filter)
	}
	f.call(t, a, "GET", "/api/admin/usage?from=bad", "", 400)
	f.call(t, a, "GET", "/api/sandbox", "", 200)
	f.call(t, a, "POST", "/api/sandbox/wake", "", 200)
	contains(t, f.call(t, a, "POST", "/api/sandbox/reset", "", 200), true, "stopped")
}

func TestAdminQuotaOverrideAndReset(t *testing.T) {
	f := setup(t)
	admin, user := f.register(t, "admin"), f.register(t, "user")
	path := "/api/admin/quotas/" + user.ID
	var resets atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.URL.Path != "/control/quotas/"+user.ID || r.Header.Get("Authorization") != "Bearer control-key" {
			t.Errorf("unexpected gateway request: %s %s", r.Method, r.URL.Path)
		}
		var got contract.UserQuota
		want, _ := contract.PresetQuota(contract.PresetInvited)
		if json.NewDecoder(r.Body).Decode(&got) != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("reset sent %+v", got)
		}
		if resets.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	}))
	defer upstream.Close()
	assertOverride := func(want bool, quota contract.UserQuota) {
		t.Helper()
		body := f.call(t, admin, "GET", "/api/admin/users", "", 200)
		var result struct {
			Users []struct {
				ID               string              `json:"id"`
				HasQuotaOverride *bool               `json:"has_quota_override"`
				Quota            *contract.UserQuota `json:"quota"`
			}
		}
		check(t, json.Unmarshal([]byte(body), &result))
		if len(result.Users) != 2 || result.Users[1].ID != user.ID {
			t.Fatal(body)
		}
		for _, u := range result.Users {
			expected := contract.UserQuota{}
			if u.ID == user.ID {
				expected = quota
			}
			if u.HasQuotaOverride == nil || *u.HasQuotaOverride != (u.ID == user.ID && want) || u.Quota == nil || !reflect.DeepEqual(*u.Quota, expected) {
				t.Fatalf("want user override %v: %s", want, body)
			}
		}
	}
	assertOverride(false, contract.UserQuota{})
	f.call(t, admin, "PUT", path, `{"daily_api_micros":0,"root_turn_api_micros":0,"requests_per_minute":0}`, 200)
	if f.gw.quotaID != user.ID || !reflect.DeepEqual(f.gw.quota, contract.UserQuota{}) {
		t.Fatal("zero quota not synced")
	}
	assertOverride(true, contract.UserQuota{})
	f.gateway = control.NewGatewayClient(upstream.URL, "control-key")
	f.call(t, user, "DELETE", path, "", 403)
	f.call(t, admin, "DELETE", "/api/admin/quotas/absent", "", 404)
	f.call(t, admin, "DELETE", path, "", 502)
	assertOverride(true, contract.UserQuota{})
	if body := f.call(t, admin, "DELETE", path, "", 204); body != "" {
		t.Fatal(body)
	}
	assertOverride(false, contract.UserQuota{})
	f.call(t, admin, "DELETE", path, "", 204)
	if resets.Load() != 3 {
		t.Fatalf("got %d gateway resets, want 3", resets.Load())
	}
}

func (f *fixture) uploadFile(t *testing.T, b browser, id, name string, data io.Reader, want int) string {
	t.Helper()
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	part, err := form.CreateFormFile("file", name)
	check(t, err)
	_, err = io.Copy(part, data)
	check(t, err)
	check(t, form.Close())
	r := httptest.NewRequest("POST", "/api/threads/"+id+"/attachments", &buf)
	r.AddCookie(b.cookie)
	r.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	f.public.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	if want != 201 {
		return ""
	}
	contains(t, w.Body.String(), false, "workspace", "user_id", "thread_id")
	var v struct{ Attachment contract.ProjectedFile }
	check(t, json.Unmarshal(w.Body.Bytes(), &v))
	return v.Attachment.ID
}

func TestThreadOwnershipAndFiles(t *testing.T) {
	f := setup(t)
	a, b := f.register(t, "alice"), f.register(t, "bob")
	th, other, foreign := f.create(t, a), f.create(t, a), f.create(t, b)
	contains(t, f.call(t, a, "GET", "/api/threads", "", 200), false, foreign)
	f.call(t, b, "GET", "/api/threads/"+th, "", 404)
	f.call(t, b, "DELETE", "/api/threads/"+th, "", 404)
	f.uploadFile(t, b, th, "x", strings.NewReader("wrong"), 404)
	id := f.uploadFile(t, a, th, `..\report 1.csv`, strings.NewReader("test"), 201)
	ref, err := f.db.Attachment(t.Context(), a.ID, th, id)
	check(t, err)
	rel := ".uploads/" + id + "-report_1.csv"
	if ref.WorkspacePath != "/workspace/"+rel || ref.SizeBytes != 4 {
		t.Fatal(ref)
	}
	w := request(t, f.public, a, "GET", "/api/sandbox/download?path="+rel, "", 200)
	if w.Body.String() != "test" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatal(w.Header(), w.Body)
	}
	check(t, os.WriteFile(filepath.Join(f.rt.dir, "pic.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0o640))
	wp := request(t, f.public, a, "GET", "/api/sandbox/preview?path=pic.svg", "", 200)
	if wp.Header().Get("Content-Type") != "image/svg+xml" || !strings.Contains(wp.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatal(wp.Header())
	}
	f.call(t, a, "GET", "/api/sandbox/preview?path="+rel, "", 415)
	check(t, os.Symlink(rel, filepath.Join(f.rt.dir, "link")))
	check(t, os.Symlink(t.TempDir(), filepath.Join(f.rt.dir, "escape")))
	for _, bad := range []string{"link", "escape/foo", "../bad", "/etc/passwd", ".uploads"} {
		f.call(t, a, "GET", "/api/sandbox/download?path="+bad, "", 404)
	}
	f.call(t, a, "GET", "/api/sandbox/files?path=escape", "", 400)
	listing := f.call(t, a, "GET", "/api/sandbox/files", "", 200)
	contains(t, listing, false, "link", "escape")
	contains(t, listing, true, ".uploads", `"is_dir":true`)
	contains(t, f.call(t, a, "GET", "/api/sandbox/files?path=.uploads", "", 200), true, id, `"size_bytes":4`)
	for _, tc := range []struct {
		b      browser
		th, id string
	}{{a, other, id}, {b, foreign, id}, {a, th, "missing"}, {b, th, id}} {
		base := "/api/threads/" + tc.th + "/attachments/" + tc.id
		for _, action := range []string{"/preview", "/download"} {
			body := f.call(t, tc.b, "GET", base+action, "", 404)
			contains(t, body, false, ref.Name, ref.WorkspacePath)
		}
		f.call(t, tc.b, "POST", "/api/threads/"+tc.th+"/turns", fmt.Sprintf(`{"prompt":"read","attachment_ids":["%s"]}`, tc.id), 404)
	}
	if len(f.rt.runs) != 0 {
		t.Fatal("foreign attachment launched")
	}
	body := f.call(t, a, "POST", "/api/threads/"+th+"/turns", fmt.Sprintf(`{"prompt":"read","attachment_ids":["%s"]}`, id), 202)
	run := <-f.rt.runs
	contains(t, body, true, run.TurnID)
	contains(t, body, false, "engine", "model", "workspace")
	contains(t, run.Stdin, true, "read", ref.WorkspacePath)
	f.call(t, b, "POST", "/api/turns/"+run.TurnID+"/cancel", "", 403)
	f.call(t, a, "POST", "/api/turns/"+run.TurnID+"/cancel", "", 200)
	history := f.call(t, a, "GET", "/api/threads/"+th, "", 200)
	contains(t, history, true, "canceled", `"prompt":"read"`)
	contains(t, history, false, ".uploads", "Attachment:")
	saved, err := f.db.Turn(t.Context(), a.ID, th, run.TurnID)
	check(t, err)
	if saved.Prompt != "read" || saved.CreatedAt.IsZero() {
		t.Fatal(saved)
	}
	contains(t, body, true, saved.CreatedAt.Format(time.RFC3339Nano))
	f.call(t, a, "DELETE", "/api/threads/"+th, "", 204)
	f.call(t, a, "GET", "/api/threads/"+th, "", 404)
}

func TestUploadLimitsAndSymlink(t *testing.T) {
	f := setup(t)
	b := f.register(t, "b")
	id := f.create(t, b)
	f.uploadFile(t, b, id, "big", bytes.NewReader(make([]byte, maxUpload+1)), 413)
	root, err := fsroot.Open(f.rt.dir)
	check(t, err)
	defer root.Close()
	files, err := root.ListDir(".")
	check(t, err)
	if len(files) != 0 {
		t.Fatal("oversized upload left files")
	}
	check(t, os.Symlink(t.TempDir(), filepath.Join(f.rt.dir, ".uploads")))
	f.uploadFile(t, b, id, "doc", strings.NewReader("small"), 400)
}

func TestPolicyMatrixRESTAndWS(t *testing.T) {
	f := setup(t)
	f.availability(t, "codex")
	f.restrictions = []string{"codex:gpt-5.4"}
	a, b := f.register(t, "admin"), f.register(t, "friend")
	th := f.create(t, b)
	root := contract.Turn{ID: "main", RootTurnID: "main", UserID: b.ID, ThreadID: th, SandboxID: "box", Engine: contract.EngineCodex, Model: "private-model", Status: contract.TurnRunning}
	root.CreatedAt = time.Now().UTC()
	child := root
	child.ID, child.ParentTurnID = "child", "main"
	child.Title, child.Role, child.Effort = "Inspect patch", "reviewer", "high"
	child.CreatedAt = root.CreatedAt.Add(time.Second)
	check(t, f.db.CreateTurn(t.Context(), root, "root prompt"))
	check(t, f.db.CreateTurn(t.Context(), child, "private child prompt\nAuthorization: Bearer hidden-key\nAPI_KEY=hidden-value\nReport back"))
	const childPrompt = `"prompt":"private child prompt\n[redacted]\n[redacted]\nReport back"`
	other := contract.Turn{ID: "other", RootTurnID: "other", UserID: a.ID, ThreadID: f.create(t, a), Status: contract.TurnRunning}
	check(t, f.db.CreateTurn(t.Context(), other, "unrelated"))
	otherEvent := contract.TurnEvent{TurnID: other.ID, Sequence: 1, Kind: contract.EventAnswer, Text: "other user's answer"}
	check(t, f.db.AppendEvent(t.Context(), otherEvent))
	events := []contract.TurnEvent{
		{TurnID: "main", Sequence: 1, Kind: contract.EventDetail, Text: "detail-log", Work: &contract.WorkDetail{ID: "cmd-1", Kind: "command", Phase: "running", Name: "Ran command", Target: "ls"}},
		{TurnID: "child", Sequence: 1, Kind: contract.EventStatus, Status: contract.TurnRunning},
		{TurnID: "child", Sequence: 2, Kind: contract.EventAnswer, Text: "child-output"},
		{TurnID: "main", Sequence: 2, Kind: contract.EventProgress, Text: "shell-progress"},
		{TurnID: "main", Sequence: 3, Kind: contract.EventError, Text: "secret-error"},
		{TurnID: "main", Sequence: 4, Time: root.CreatedAt.Add(3 * time.Second), Kind: contract.EventAnswer, Text: "finished\nAuthorization: Bearer secret-key"},
	}
	for _, e := range events {
		check(t, f.db.AppendEvent(t.Context(), e))
	}
	for i := range 8 {
		t.Run(fmt.Sprintf("%03b", i), func(t *testing.T) {
			p := contract.ProductPolicy{AllowModelSelection: i&1 != 0, ShowExecutionDetails: i&2 != 0, AllowMultiAgent: i&4 != 0}
			settings := store.Settings{Policy: p, AllowedModels: []string{"codex:gpt-5.4"}}
			data, err := json.Marshal(settings)
			check(t, err)
			f.call(t, a, "PUT", "/api/admin/policy", string(data), 200)
			contains(t, f.call(t, a, "GET", "/api/admin/policy", "", 200), true, `"allowed_models":["codex:gpt-5.4"]`)
			bootstrap := f.call(t, b, "GET", "/api/bootstrap", "", 200)
			contains(t, bootstrap, p.AllowModelSelection, `"allowed_models":["codex:gpt-5.4"]`)
			contains(t, bootstrap, !p.AllowModelSelection, `"allowed_models":[]`)
			endpoint := "/api/threads/" + th
			f.call(t, a, "GET", endpoint, "", 404)
			history := f.call(t, b, "GET", endpoint, "", 200)
			contains(t, history, true, "root prompt", "created_at")
			wantTimes := 1
			if p.ShowExecutionDetails {
				wantTimes++
			}
			if strings.Count(history, "created_at") != wantTimes {
				t.Fatal(history)
			}
			conn := f.dial(t, b, "/api/events")
			defer conn.Close()
			otherConn := f.dial(t, a, "/api/events")
			defer otherConn.Close()
			// Simulate enqueued updates from before a policy change, and an
			// unrelated user's update. Neither can bypass the live projection.
			full := contract.ProductPolicy{ShowExecutionDetails: true}
			f.Emit(a.ID, th, policy.ProjectEvent(full, child, events[1]))
			for _, e := range events {
				turn := root
				if e.TurnID == child.ID {
					turn = child
				}
				f.Emit(b.ID, th, policy.ProjectEvent(full, turn, e))
			}
			f.Emit(a.ID, other.ThreadID, policy.ProjectEvent(full, other, otherEvent))
			contains(t, readEvent(t, otherConn), true, otherEvent.Text)
			var live string
			for range len(events) {
				msg := readEvent(t, conn)
				if strings.Contains(msg, `"turn_id":"child"`) {
					contains(t, msg, strings.Contains(msg, `"sequence":1`), `"prompt":`, childPrompt)
				}
				live += msg
				if strings.Contains(msg, "finished") {
					break
				}
			}
			contains(t, live, p.ShowExecutionDetails, `"prompt":`)
			for _, out := range []string{history, live} {
				contains(t, out, true, "finished", "[redacted]", "request_failed")
				contains(t, out, false, "hidden-key", "hidden-value", "secret-key", "secret-error", "sandbox_id", "user_id")
				contains(t, out, p.ShowExecutionDetails, "private child prompt", childPrompt)
				contains(t, out, p.ShowExecutionDetails, "codex", "private-model", "detail-log", "child-output", "shell-progress")
				contains(t, out, p.ShowExecutionDetails, `"turn_id":"child"`, `"title":"Inspect patch"`, `"role":"reviewer"`, `"effort":"high"`)
				contains(t, out, false, "Working…")
				contains(t, out, true, `"created_at":"`+root.CreatedAt.Format(time.RFC3339Nano), `"time":"`+events[len(events)-1].Time.Format(time.RFC3339Nano))
				contains(t, out, p.ShowExecutionDetails, `"parent_turn_id":"main"`, child.CreatedAt.Format(time.RFC3339Nano), `"work":{"id":"cmd-1"`, `"target":"ls"`)
			}
			f.call(t, b, "POST", endpoint+"/turns", `{"prompt":"test","model":"codex:gpt-5.3-codex"}`, 400)
			if !p.AllowModelSelection {
				f.call(t, b, "POST", endpoint+"/turns", `{"prompt":"test","model":"codex:gpt-5.4"}`, 400)
			}
			request(t, f.internal, browser{}, "POST", "/internal/mcp", "{}", 401)
			f.call(t, a, "POST", "/internal/mcp", "{}", 404)
		})
	}
}

func TestOrchestratorEmitAndDelegation(t *testing.T) {
	f := setup(t)
	f.availability(t, "codex")
	a := f.register(t, "a")
	th := f.create(t, a)
	p := `{"policy":{"show_execution_details":true,"allow_model_selection":true,"allow_multi_agent":true},"allowed_models":["codex:gpt-5.4"]}`
	f.call(t, a, "PUT", "/api/admin/policy", p, 200)
	c := f.dial(t, a, "/api/events")
	response := f.call(t, a, "POST", "/api/threads/"+th+"/turns", `{"prompt":"run","model":"codex:gpt-5.4"}`, 202)
	root := <-f.rt.runs
	t.Cleanup(func() { _ = f.turns.CancelTurn(a.ID, root.TurnID) })
	contains(t, response, true, root.TurnID, `"engine":"codex"`, `"model":"gpt-5.4"`)
	contains(t, readEvent(t, c), true, root.TurnID, "running")
	contains(t, readEvent(t, c), true, "live detail")
	token := "ticket-" + root.TurnID
	for _, method := range []string{"initialize", "tools/list"} {
		r := httptest.NewRequest("POST", "/internal/mcp", strings.NewReader(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q}`, method)))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		f.internal.ServeHTTP(w, r)
		contains(t, w.Body.String(), true, "DeepSeek")
		if method == "tools/list" {
			var out struct {
				Result struct {
					Tools []struct {
						Name, Description string
						InputSchema       struct {
							Properties map[string]struct{ Enum []string }
						}
					}
				}
			}
			check(t, json.Unmarshal(w.Body.Bytes(), &out))
			found := false
			for _, tool := range out.Result.Tools {
				switch tool.Name {
				case "delegate_task":
					found = slices.Contains(tool.InputSchema.Properties["engine"].Enum, "dsh")
					fallthrough
				case "orchestrator_capabilities":
					contains(t, tool.Description, true, "DeepSeek")
				}
			}
			if !found {
				t.Fatal("missing dsh in delegate_task engine choices")
			}
		}
	}
	delegate := func(want int) {
		r := httptest.NewRequest("POST", "/internal/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delegate_task","arguments":{
			"prompt":"private instructions `+token+`\nBearer hidden-key\nReport back","mode":"async","user_id":"forged",
			"title":" Check changes `+token+` ","role":" reviewer `+token+` ",
			"engine":"codex","model":"gpt-5.4","effort":"high"}}}`))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		f.internal.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("delegate %d: %s", w.Code, w.Body.String())
		}
		if want == 200 {
			contains(t, w.Body.String(), true, "task_id")
		}
	}
	delegate(200)
	child := <-f.rt.runs
	if child.ParentTurnID != root.TurnID || child.RootTurnID != root.TurnID {
		t.Fatal(child)
	}
	running, detail := readEvent(t, c), readEvent(t, c)
	saved, err := f.db.Turn(t.Context(), a.ID, th, child.TurnID)
	check(t, err)
	contains(t, saved.Prompt, false, token)
	contains(t, running, true, `"kind":"status"`, `"created_at"`, `"time"`)
	contains(t, detail, true, "live detail")
	var thread struct{ Turns []json.RawMessage }
	check(t, json.Unmarshal([]byte(f.call(t, a, "GET", "/api/threads/"+th, "", 200)), &thread))
	if len(thread.Turns) != 2 {
		t.Fatalf("expected root and child, got %d turns", len(thread.Turns))
	}
	for _, out := range []string{running, detail, string(thread.Turns[1])} {
		contains(t, out, true, child.TurnID, `"status":"running"`, `"parent_turn_id":"`+root.TurnID,
			`"title":"Check changes [redacted]"`, `"role":"reviewer [redacted]"`, `"engine":"codex"`, `"model":"gpt-5.4"`, `"effort":"high"`)
		contains(t, out, false, token, "hidden-key", "forged", "delegate_task")
	}
	for _, out := range []string{running, string(thread.Turns[1])} {
		contains(t, out, true, `"prompt":"private instructions [redacted]\n[redacted]\nReport back"`)
	}
	contains(t, detail, false, `"prompt"`)
	f.call(t, a, "PUT", "/api/admin/policy", `{"policy":{},"allowed_models":[]}`, 200)
	delegate(403)
	f.call(t, a, "POST", "/api/turns/"+root.TurnID+"/cancel", "", 200)
	history := f.call(t, a, "GET", "/api/threads/"+th, "", 200)
	for _, out := range []string{history, readEvent(t, c)} {
		contains(t, out, true, root.TurnID, "canceled")
		contains(t, out, false, "live detail", "private instructions", child.TurnID, "Check changes", "reviewer", `"engine"`, `"model"`, `"effort"`)
	}
}

func TestVNCBinaryAndRelease(t *testing.T) {
	f := setup(t)
	b := f.register(t, "a")
	client, peer := net.Pipe()
	defer peer.Close()
	f.rt.vnc = client
	c := f.dial(t, b, "/api/sandbox/vnc")
	check(t, peer.SetDeadline(time.Now().Add(3*time.Second)))
	check(t, c.SetReadDeadline(time.Now().Add(3*time.Second)))
	greeting := []byte("RFB 003.008\n")
	_, err := peer.Write(greeting)
	check(t, err)
	kind, got, err := c.ReadMessage()
	check(t, err)
	if kind != websocket.BinaryMessage || !bytes.Equal(got, greeting) {
		t.Fatal(kind, got)
	}
	data := []byte{0, 1, 255, 0}
	check(t, c.WriteMessage(websocket.BinaryMessage, data))
	buf := make([]byte, len(data))
	_, err = io.ReadFull(peer, buf)
	check(t, err)
	if !bytes.Equal(buf, data) {
		t.Fatal(buf)
	}
	select {
	case <-f.rt.released:
		t.Fatal("released while active")
	default:
	}
	check(t, c.Close())
	select {
	case <-f.rt.released:
	case <-time.After(3 * time.Second):
		t.Fatal("activity leaked")
	}
}

func TestGatewayProvisioning(t *testing.T) {
	f := setup(t)
	b := f.register(t, "admin")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer control-key" || r.Header.Get("Cookie") != "" {
			t.Error("wrong gateway headers")
		}
		w.Header().Set("Set-Cookie", "token=secret")
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /control/pools":
			io.WriteString(w, `[{"id":"p","name":"pool","secret":"bad-secret"}]`)
		case "GET /control/accounts?engine_family=codex":
			io.WriteString(w, `[{"id":"a","credential":{"api_key":"bad-secret"},"access_token":"bad-secret","metadata":{"refresh_token":"bad-secret","reserve_micros":3}}]`)
		case "POST /control/accounts", "PUT /control/accounts/a":
			data, _ := io.ReadAll(r.Body)
			if !bytes.Contains(data, []byte("write-only")) {
				t.Error("missing write body")
			}
			io.WriteString(w, "bad-secret")
		case "DELETE /control/pools/p", "DELETE /control/accounts/a", "PUT /control/pools/p", "POST /control/pools":
			w.WriteHeader(204)
		case "GET /control/accounts":
			http.Error(w, "bad-secret", 500)
		default:
			t.Errorf("unexpected route %s %s", r.Method, r.URL)
			w.WriteHeader(400)
		}
	}))
	defer upstream.Close()
	f.admin = newAdminClient(upstream.URL, "control-key")
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", "pools", "", 200}, {"GET", "accounts?engine_family=codex", "", 200}, {"GET", "accounts", "", 502},
		{"PUT", "accounts/a", `{"credential":{"api_key":"write-only"}}`, 204},
		{"POST", "accounts", `{"id":"a","credential":{"api_key":"write-only"}}`, 204},
		{"PUT", "pools", `{"id":"p"}`, 204}, {"POST", "pools", `{"id":"p"}`, 204},
		{"DELETE", "pools?id=p", "", 204}, {"DELETE", "accounts/a", "", 204},
		{"DELETE", "accounts?id=..%2Fleases", "", 400},
	} {
		w := request(t, f.public, b, tc.method, "/api/admin/"+tc.path, tc.body, tc.status)
		contains(t, w.Body.String(), false, "bad-secret", "credential", "access_token", "refresh_token", "control-key", "write-only")
		if w.Header().Get("Set-Cookie") != "" {
			t.Fatal("gateway headers exposed")
		}
		if tc.status == 200 && strings.Contains(tc.path, "accounts") {
			contains(t, w.Body.String(), true, "reserve_micros")
		}
	}
}

func TestAdminRuntime(t *testing.T) {
	f := setup(t)
	a := f.register(t, "admin")
	const path = "/api/admin/runtime"
	got := f.call(t, a, "GET", path, "", 200)
	contains(t, got, true, `"memory_mb":4096`, `"cpus":2`, `"idle_pause_minutes":10`, `"idle_stop_minutes":60`,
		`"auto_engine_order":["claude","codex","grok","antigravity","dsh"]`)
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	check(t, os.WriteFile(file, []byte("test"), 0o600))
	link := filepath.Join(dir, "link")
	check(t, os.Symlink(f.rt.dir, link))
	valid := store.RuntimeSettings{MemoryMB: 512, CPUs: 0.5, IdlePauseMinutes: 1, IdleStopMinutes: 1, SkillsDir: dir, AutoEngineOrder: []string{"grok", "antigravity"}}
	put := func(v store.RuntimeSettings, want int) string {
		data, err := json.Marshal(v)
		check(t, err)
		return f.call(t, a, "PUT", path, string(data), want)
	}
	saved := put(valid, 200)
	assertRuntime := func() {
		cfg := f.rt.settings
		if cfg.SkillsDir != dir || cfg.MemoryMB != 512 || cfg.CPUs != 0.5 || cfg.IdlePauseAfter != time.Minute || cfg.IdleStopAfter != time.Minute {
			t.Fatal(cfg)
		}
	}
	assertRuntime()
	f.rt.settings = sandbox.Config{}
	check(t, f.InitRuntime(t.Context(), "/ignored"))
	assertRuntime()
	for _, path := range []string{"/mnt/c", "/mnt/c/skills", dir + ":/home", dir + "/../" + filepath.Base(dir), file, link, f.rt.dir, "/", "relative", dir + "/missing"} {
		bad := valid
		bad.SkillsDir = path
		put(bad, 400)
	}
	for _, change := range []func(*store.RuntimeSettings){
		func(v *store.RuntimeSettings) { v.MemoryMB = 511 }, func(v *store.RuntimeSettings) { v.MemoryMB = 65537 },
		func(v *store.RuntimeSettings) { v.CPUs = 0.49 }, func(v *store.RuntimeSettings) { v.CPUs = 32.1 },
		func(v *store.RuntimeSettings) { v.IdlePauseMinutes = 0 }, func(v *store.RuntimeSettings) { v.IdlePauseMinutes = 2 },
		func(v *store.RuntimeSettings) { v.IdleStopMinutes = 200000000 },
		func(v *store.RuntimeSettings) { v.AutoEngineOrder = []string{"unknown"} },
		func(v *store.RuntimeSettings) { v.AutoEngineOrder = []string{"gemini"} },
		func(v *store.RuntimeSettings) { v.AutoEngineOrder = []string{"grok", "grok"} },
		func(v *store.RuntimeSettings) { v.AutoEngineOrder = []string{} },
	} {
		bad := valid
		change(&bad)
		put(bad, 400)
	}
	f.call(t, a, "PUT", path, `{"unknown":true}`, 400)
	if got := f.call(t, a, "GET", path, "", 200); got != saved {
		t.Fatal(got)
	}
	assertRuntime()
	contains(t, f.call(t, a, "GET", "/api/bootstrap", "", 200), false, dir, "skills_dir", "auto_engine_order")
	resolve := f.withAutoOrder(func(hint contract.EngineKind, mode string) (contract.EngineRunner, string, error) {
		if mode == "grok" {
			return nil, "", errors.New("unavailable")
		}
		return engine{}, string(hint) + mode, nil
	})
	for _, tc := range []struct{ hint, mode, want string }{{"", "auto", "antigravity"}, {"", "manual", "manual"}, {"codex", "auto", "codexauto"}} {
		_, model, err := resolve(contract.EngineKind(tc.hint), tc.mode)
		check(t, err)
		if model != tc.want {
			t.Fatal(model)
		}
	}
	valid.MemoryMB, valid.CPUs, valid.SkillsDir = 65536, 32, ""
	put(valid, 200)
}

func TestAutoConnectedAccounts(t *testing.T) {
	f := setup(t)
	for _, tc := range []struct {
		name    string
		engines []string
		want    contract.EngineKind
	}{
		{"only Codex connected", []string{"codex"}, contract.EngineCodex},
		{"both connected", []string{"codex", "claude"}, contract.EngineClaude},
		{"none eligible", []string{}, ""},
		{"gateway error", nil, contract.EngineClaude},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.RequestURI() != "/control/availability" || r.Header.Get("Authorization") != "Bearer control-key" {
					t.Errorf("unexpected gateway request %s %s", r.Method, r.URL)
				}
				if tc.engines == nil {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				reply(w, 200, object{"engines": tc.engines})
			}))
			defer upstream.Close()
			f.admin = newAdminClient(upstream.URL, "control-key")
			resolve := f.withAutoOrder(runners.NewRegistry().Resolve)
			got, _, err := resolve("", "auto")
			if tc.want == "" {
				if err == nil || got != nil {
					t.Fatal("selected unavailable engine")
				}
				return
			}
			check(t, err)
			if got.Kind() != tc.want {
				t.Fatalf("got %s, want %s", got.Kind(), tc.want)
			}
		})
	}
}

func TestAutoOrderChangesImmediately(t *testing.T) {
	f := setup(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"engines":["claude","codex"]}`)
	}))
	defer upstream.Close()
	f.admin = newAdminClient(upstream.URL, "control-key")
	resolve := f.withAutoOrder(runners.NewRegistry().Resolve)
	cfg := store.DefaultRuntimeSettings()
	for _, want := range []contract.EngineKind{contract.EngineClaude, contract.EngineCodex} {
		check(t, f.db.SaveRuntimeSettings(t.Context(), cfg))
		got, _, err := resolve("", "auto")
		check(t, err)
		if got.Kind() != want {
			t.Fatalf("order %v selected %s, want %s", cfg.AutoEngineOrder, got.Kind(), want)
		}
		cfg.AutoEngineOrder[0], cfg.AutoEngineOrder[1] = cfg.AutoEngineOrder[1], cfg.AutoEngineOrder[0]
	}
}

func TestLegacyAutoEngineOrder(t *testing.T) {
	f := setup(t)
	cfg := store.DefaultRuntimeSettings()
	cfg.AutoEngineOrder = []string{"grok", "gemini", "claude", "antigravity", "gemini", "codex"}
	check(t, f.db.SaveRuntimeSettings(t.Context(), cfg))
	got, err := f.db.RuntimeSettings(t.Context())
	check(t, err)
	if !slices.Equal(got.AutoEngineOrder, []string{"grok", "antigravity", "claude", "codex"}) || !validRuntime(got) {
		t.Fatal(got.AutoEngineOrder)
	}
}

func TestGatewayAdminRoutes(t *testing.T) {
	f := setup(t)
	a := f.register(t, "admin")
	const (
		quota    = `{"daily_api_micros":123,"root_turn_api_micros":22,"requests_per_minute":8}`
		network  = `{"outbound_proxy":"http://proxy.example:3128","allowed_hosts":["api.example"]}`
		start    = `{"pool_id":"pool","engine_family":"codex","mode":"pkce"}`
		device   = `{"pool_id":"pool","engine_family":"grok","mode":"device"}`
		complete = `{"flow_id":"F","code":"write-only","state":"state"}`
	)
	cases := []struct {
		method, path, body, upstream, want string
		status                             int
	}{
		{"GET", "quotas/default", "", `{"daily_api_micros":123,"root_turn_api_micros":22,"requests_per_minute":8,"api_key":"private"}`, quota, 200},
		{"PUT", "quotas/default", quota, "", "", 204},
		{"GET", "network", "", `{"outbound_proxy":"http://private:private@proxy.example:3128/?token=private","allowed_hosts":["api.example"],"default_hosts":["api.x.ai"],"password":"private"}`,
			`{"outbound_proxy":"http://proxy.example:3128","allowed_hosts":["api.example"],"default_hosts":["api.x.ai"]}`, 200},
		{"PUT", "network", network, "", "", 204},
		{"POST", "oauth/start", start, `{"flow_id":"F","mode":"pkce","authorize_url":"https://auth.example/authorize","state":"state","expires_at":"2026-12-27T00:00:00Z","code_verifier":"private","client_secret":"private"}`,
			`{"flow_id":"F","mode":"pkce","authorize_url":"https://auth.example/authorize","state":"state","expires_at":"2026-12-27T00:00:00Z"}`, 200},
		{"POST", "oauth/start", device, `{"flow_id":"D","mode":"device","verification_uri":"https://auth.example/device","user_code":"ABCD","interval_seconds":5,"expires_at":"2026-12-27T00:00:00Z","device_code":"private"}`,
			`{"flow_id":"D","mode":"device","verification_uri":"https://auth.example/device","user_code":"ABCD","interval_seconds":5,"expires_at":"2026-12-27T00:00:00Z"}`, 200},
		{"POST", "oauth/complete", complete, `{"account_id":"a","engine_family":"codex","status":"healthy","access_token":"private","refresh_token":"private","code":"write-only"}`,
			`{"account_id":"a","engine_family":"codex","status":"healthy"}`, 200},
		{"POST", "oauth/complete", `{"flow_id":"D"}`, `{"status":"pending","interval_seconds":10,"device_code":"private"}`,
			`{"status":"pending","interval_seconds":10}`, 202},
		{"POST", "accounts/b/test", "", `{"ok":false,"status_code":403,"latency_ms":15,"message":"authentication failed","api_key":"private"}`,
			`{"ok":false,"status_code":403,"latency_ms":15,"message":"authentication failed"}`, 200},
		{"POST", "accounts/a%20b/test", "", `{"ok":true,"status_code":200,"latency_ms":143,"message":"private","api_key":"private"}`,
			`{"ok":true,"status_code":200,"latency_ms":143,"message":"OK"}`, 200},
		{"POST", "accounts/a/test", "", `{"ok":false,"status_code":401,"latency_ms":120,"message":"Bearer private"}`,
			`{"ok":false,"status_code":401,"latency_ms":120,"message":"Unauthorized"}`, 200},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				target := tc.path
				if tc.method == "PUT" && target == "quotas/default" {
					target = "quotas/_default"
				}
				if r.Method != tc.method || r.URL.RequestURI() != "/control/"+target || r.Header.Get("Authorization") != "Bearer control-key" || r.Header.Get("Cookie") != "" {
					t.Errorf("wrong C1 request %s %s", r.Method, r.URL)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != tc.body {
					t.Error("wrong C1 body")
				}
				w.Header().Set("Set-Cookie", "secret=private")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.upstream)
			}))
			defer upstream.Close()
			f.admin = newAdminClient(upstream.URL, "control-key")
			f.gateway = control.NewGatewayClient(upstream.URL, "control-key")
			w := request(t, f.public, a, tc.method, "/api/admin/"+tc.path+"?ignored=1", tc.body, tc.status)
			if w.Header().Get("Set-Cookie") != "" || strings.TrimSpace(w.Body.String()) != tc.want {
				t.Fatalf("unexpected browser response %s", w.Body.String())
			}
		})
	}
}

func TestRealtimeAdmin(t *testing.T) {
	f := setup(t)
	a := f.register(t, "admin")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer control-key" || r.Header.Get("Cookie") != "" {
			t.Error("control auth")
		}
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /control/realtime":
		case "PUT /control/realtime":
			var in contract.RealtimeUpdateRequest
			if json.NewDecoder(r.Body).Decode(&in) != nil || in.APIKey == nil || *in.APIKey != "private" || in.Voice != "Tina" {
				t.Error("write-only credential not forwarded")
			}
		case "POST /control/realtime/test":
			if r.ContentLength != 0 {
				t.Error("unexpected probe override")
			}
			io.WriteString(w, `{"ok":true,"latency_ms":142,"api_key":"private"}`)
			return
		default:
			t.Error("wrong path")
		}
		io.WriteString(w, `{"voice":"Tina","api_key_configured":true,"api_key":"private"}`)
	}))
	defer upstream.Close()
	f.admin = newAdminClient(upstream.URL, "control-key")
	for _, method := range []string{"GET", "PUT"} {
		body := ""
		if method == "PUT" {
			body = `{"voice":"Tina","api_key":"private"}`
		}
		resp := f.call(t, a, method, "/api/admin/realtime", body, 200)
		contains(t, resp, true, `"voice":"Tina"`, `"api_key_configured":true`)
		contains(t, resp, false, "private", `"api_key"`)
	}
	resp := f.call(t, a, "POST", "/api/admin/realtime/test", `{"endpoint":"private"}`, 200)
	contains(t, resp, true, `"latency_ms":142`)
	contains(t, resp, false, "private")
	f.call(t, a, "PUT", "/api/admin/realtime", "null", 400)
}

func TestGatewayAdminErrors(t *testing.T) {
	f := setup(t)
	a := f.register(t, "admin")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/control/oauth/complete":
			http.Error(w, "private", 400)
		case "/control/oauth/start":
			io.WriteString(w, `{"authorize_url":"https://auth.example/?access_token=private"}`)
		case "/control/network":
			http.Error(w, "private", 500)
		case "/control/accounts/a/test":
			http.Redirect(w, r, "/control/leases", 307)
		case "/control/quotas/default":
			if r.Method != "GET" {
				t.Error("invalid quota reached gateway")
			}
			io.WriteString(w, "private")
		default:
			t.Errorf("unexpected C1 request %s", r.URL)
		}
	}))
	defer upstream.Close()
	f.admin = newAdminClient(upstream.URL, "control-key")
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"PUT", "network", "null", 400}, {"PUT", "quotas/default", "null", 400},
		{"GET", "network", "", 502}, {"PUT", "network", `{"unknown":1}`, 400},
		{"GET", "quotas/default", "", 502}, {"PUT", "quotas/default", `{"daily_api_micros":-2}`, 400},
		{"PUT", "quotas/default", `{"requests_per_minute":-2}`, 400},
		{"POST", "oauth/start", `{"pool_id":"p","engine_family":"codex"}`, 502},
		{"POST", "oauth/start", `null`, 400}, {"POST", "oauth/complete", `{}{}`, 400},
		{"POST", "oauth/complete", `{"flow_id":"F","code":"private"}`, 400},
		{"POST", "accounts/a/test", "", 502}, {"POST", "accounts/..%2Fleases/test", "", 400},
	} {
		body := f.call(t, a, tc.method, "/api/admin/"+tc.path, tc.body, tc.status)
		contains(t, body, false, "private", "control-key")
	}
}

func TestMediaAndAttachmentRanges(t *testing.T) {
	f := setup(t)
	b := f.register(t, "alice")
	th := f.create(t, b)
	const data = "\x00\x00\x00\x18ftypisom"
	check(t, os.WriteFile(filepath.Join(f.rt.dir, "movie.mp4"), []byte(data), 0o600))
	id := f.uploadFile(t, b, th, "movie.MP4", strings.NewReader(data), 201)
	base := "/api/threads/" + th + "/attachments/" + id
	for _, target := range []string{"/api/sandbox/media?path=movie.mp4", base + "/preview?path=ignored.html"} {
		for _, tc := range []struct {
			requestRange, responseRange, body string
			status                            int
		}{
			{"bytes=0-3", "bytes 0-3/12", data[:4], 206},
			{"bytes=-4", "bytes 8-11/12", data[8:], 206},
			{"bytes=12-", "bytes */12", "", 416},
		} {
			req := httptest.NewRequest("GET", target, nil)
			req.Header.Set("Range", tc.requestRange)
			req.AddCookie(b.cookie)
			w := httptest.NewRecorder()
			f.public.ServeHTTP(w, req)
			h := w.Result().Header
			if w.Code != tc.status || h.Get("Content-Range") != tc.responseRange {
				t.Fatalf("%s range %s: got %d, %v", target, tc.requestRange, w.Code, h)
			}
			if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "private, no-store" ||
				h.Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
				t.Fatalf("%s: missing security headers: %v", target, h)
			}
			if tc.status == 206 && (w.Body.String() != tc.body || h.Get("Content-Type") != "video/mp4") {
				t.Fatalf("%s: unexpected response: %v, %q", target, h, w.Body)
			}
		}
	}
	check(t, f.db.RenameAttachment(t.Context(), b.ID, th, id, "Movie clip.mp4"))
	w := request(t, f.public, b, "GET", base+"/download?path=ignored.html", "", 200)
	kind, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
	check(t, err)
	if kind != "attachment" || params["filename"] != "Movie clip.mp4" || w.Body.String() != data ||
		w.Header().Get("Content-Type") != "application/octet-stream" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal(w.Header(), w.Body)
	}

	ref, err := f.db.Attachment(t.Context(), b.ID, th, id)
	check(t, err)
	file := filepath.Join(f.rt.dir, strings.TrimPrefix(ref.WorkspacePath, "/workspace/"))
	check(t, os.WriteFile(file, []byte("<html>"), 0o600))
	f.call(t, b, "GET", base+"/preview", "", 415)
	check(t, os.Remove(file))
	check(t, os.Symlink("../movie.mp4", file))
	for _, action := range []string{"/preview", "/download"} {
		f.call(t, b, "GET", base+action, "", 404)
	}
}

func TestWorkspaceAndAttachmentPreviews(t *testing.T) {
	f := setup(t)
	b := f.register(t, "alice")
	th := f.create(t, b)
	upload := func(name, data string) string {
		t.Helper()
		id := f.uploadFile(t, b, th, name, strings.NewReader(data), 201)
		return "/api/threads/" + th + "/attachments/" + id + "/preview"
	}
	for _, tc := range []struct{ name, data, ct string }{
		{"art.png", "\x89PNG\r\n\x1a\n", "image/png"},
		{"art.jpg", "\xff\xd8\xff", "image/jpeg"},
		{"art.jpeg", "\xff\xd8\xff", "image/jpeg"},
		{"art.gif", "GIF89a", "image/gif"},
		{"art.webp", "RIFF1234WEBPVP8 ", "image/webp"},
		{"art.avif", "\x00\x00\x00\x18ftypavif", "image/avif"},
		{"art.svg", "<svg><script>alert(1)</script></svg>", "image/svg+xml"},
	} {
		check(t, os.WriteFile(filepath.Join(f.rt.dir, tc.name), []byte(tc.data), 0o600))
		for _, target := range []string{"/api/sandbox/preview?path=" + tc.name, upload(tc.name, tc.data)} {
			w := request(t, f.public, b, "GET", target, "", 200)
			h := w.Result().Header
			if w.Body.String() != tc.data || h.Get("Content-Type") != tc.ct || h.Get("X-Content-Type-Options") != "nosniff" ||
				!strings.HasPrefix(h.Get("Content-Disposition"), "inline;") || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") {
				t.Fatalf("%s: unexpected image response: %v", target, h)
			}
		}
	}
	const html = "<html><script>alert(1)</script></html>"
	check(t, os.WriteFile(filepath.Join(f.rt.dir, "page.html"), []byte(html), 0o600))
	w := request(t, f.public, b, "GET", "/api/sandbox/source?path=page.html", "", 200)
	h := w.Result().Header
	if w.Body.String() != html || h.Get("Content-Type") != "text/plain; charset=utf-8" ||
		!strings.HasPrefix(h.Get("Content-Disposition"), "attachment;") || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Cache-Control") != "private, no-store" {
		t.Fatal(h, w.Body)
	}
	f.call(t, b, "GET", upload("page.html", html), "", 415)
	f.call(t, b, "GET", upload("spoof.png", html), "", 415)
	f.call(t, b, "GET", "/api/sandbox/source?path=../page.html", "", 404)
	f.call(t, b, "GET", "/api/sandbox/media?path=../movie.mp4", "", 404)
}

func TestInvitePoliciesAndDefaultQuota(t *testing.T) {
	f := setup(t)
	admin := f.register(t, "admin")
	if admin.HasQuotaOverride || admin.Status != contract.UserActive || f.gw.quota.Preset != contract.PresetAdmin {
		t.Fatal(admin, f.gw.quota)
	}
	const invites = "/api/admin/invites"
	var minted struct {
		Invite store.Invite
		Code   string
	}
	check(t, json.Unmarshal([]byte(f.call(t, admin, "POST", invites, `{}`, 201)), &minted))
	user := f.registerWithInvite(t, "new-user", minted.Code)
	wantDefault, _ := contract.PresetQuota(contract.PresetInvited)
	q, err := f.db.EffectiveQuota(t.Context(), user.ID)
	check(t, err)
	if user.Role != "user" || user.HasQuotaOverride || !reflect.DeepEqual(q, wantDefault) || f.gw.quotaID != user.ID || !reflect.DeepEqual(f.gw.quota, wantDefault) {
		t.Fatal(user, q, f.gw.quota)
	}
	const path = "/api/admin/quotas/default"
	const body = `{"revision":9,"preset":"custom","rolling_5h_micros":-1,"rolling_7d_micros":100,"rolling_30d_micros":200,"root_budget_micros":0,"daily_api_micros":-1,"root_turn_api_micros":-1,"requests_per_minute":-1,"max_active_roots":3,"max_parallel_requests":2,"allow_api_fallback":true,"allowed_models":["codex:m"]}`
	for _, target := range []string{path, "/api/admin/quotas/" + user.ID} {
		for _, invalid := range []string{`{"rolling_5h_micros":-2}`, `{"max_active_roots":-3}`, `{"status":"unknown"}`, `{"preset":"unknown"}`} {
			f.call(t, admin, "PUT", target, invalid, 400)
		}
	}
	f.call(t, admin, "PUT", path, body, 204)
	var want, got contract.UserQuota
	check(t, json.Unmarshal([]byte(body), &want))
	check(t, json.Unmarshal([]byte(f.call(t, admin, "GET", path, "", 200)), &got))
	if !reflect.DeepEqual(got, want) || f.gw.quotaID != "_default" || !reflect.DeepEqual(f.gw.quota, want) {
		t.Fatal(got, f.gw.quota)
	}
	f.call(t, admin, "DELETE", "/api/admin/quotas/"+user.ID, "", 204)
	effective, err := f.db.EffectiveQuota(t.Context(), user.ID)
	check(t, err)
	want.Status = contract.UserActive
	if !reflect.DeepEqual(want, effective) || !reflect.DeepEqual(want, f.gw.quota) {
		t.Fatal(effective, f.gw.quota)
	}
}

func TestSuspendUserCancelsAndClosesSockets(t *testing.T) {
	f := setup(t)
	f.availability(t, "codex")
	admin, b := f.register(t, "admin"), f.register(t, "bob")
	status := "/api/admin/users/" + b.ID + "/status"
	const disable = `{"status":"disabled"}`
	f.call(t, admin, "PUT", "/api/admin/users/"+admin.ID+"/status", disable, 400)
	f.call(t, b, "PUT", status, disable, 403)
	f.call(t, admin, "PUT", status, `{"status":"bad"}`, 400)
	f.call(t, admin, "PUT", "/api/admin/users/missing/status", disable, 404)
	th := f.create(t, b)
	path := "/api/threads/" + th + "/turns"
	events := f.dial(t, b, "/api/events")
	client, peer := net.Pipe()
	defer peer.Close()
	f.rt.vnc = client
	desktop := f.dial(t, b, "/api/sandbox/vnc")
	f.call(t, b, "POST", path, `{"prompt":"work"}`, 202)
	root := <-f.rt.runs
	contains(t, readEvent(t, events), true, "running")
	contains(t, f.call(t, b, "POST", path, `{"prompt":"more"}`, 429), true, "concurrency_exceeded", "maximum number of active tasks")
	var snapshot contract.QuotaSnapshot
	check(t, json.Unmarshal([]byte(f.call(t, b, "GET", "/api/usage/me", "", 200)), &snapshot))
	if snapshot.ActiveRoots.Used != 1 || snapshot.ActiveRoots.Limit != 1 {
		t.Fatal(snapshot)
	}
	var revoked atomic.Bool
	var synced atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /control/users/" + b.ID + "/revoke":
			revoked.Store(true)
		case "PUT /control/quotas/" + b.ID:
			var q contract.UserQuota
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q.Preset != contract.PresetInvited {
				t.Error(q, err)
			}
			n := synced.Add(1)
			if n == 1 && q.Status != contract.UserDisabled || n == 2 && q.Status != contract.UserActive {
				t.Error(n, q)
			}
		default:
			t.Error(r.URL)
		}
		w.WriteHeader(204)
	}))
	defer upstream.Close()
	f.gateway = control.NewGatewayClient(upstream.URL, "test")
	f.call(t, admin, "PUT", status, disable, 200)
	if !revoked.Load() || synced.Load() != 1 || f.turns.ActiveRootCount(b.ID) != 0 {
		t.Fatal("missing suspension cleanup")
	}
	turn, err := f.db.Turn(t.Context(), b.ID, th, root.TurnID)
	check(t, err)
	if turn.Status != contract.TurnCanceled {
		t.Fatal(turn.Status)
	}
	for _, c := range []*websocket.Conn{events, desktop} {
		check(t, c.SetReadDeadline(time.Now().Add(2*time.Second)))
		_, _, err := c.ReadMessage()
		var netErr net.Error
		if err == nil || errors.As(err, &netErr) && netErr.Timeout() {
			t.Fatalf("socket still active: %v", err)
		}
	}
	select {
	case <-f.rt.released:
	case <-time.After(2 * time.Second):
		t.Fatal("VNC still held")
	}
	f.call(t, b, "GET", "/api/auth/me", "", 401)
	const login = `{"email":"bob@example.org","password":"test-pass"}`
	contains(t, f.call(t, b, "POST", "/api/auth/login", login, 403), true, "user_disabled", "Your account has been paused. Contact an administrator.")
	f.call(t, admin, "PUT", status, `{"status":"active"}`, 200)
	if synced.Load() != 2 {
		t.Fatal("reactivation not synced")
	}
	f.call(t, b, "GET", "/api/auth/me", "", 401)
	f.call(t, b, "POST", "/api/auth/login", login, 200)
}

func TestScopedUsageAndAdminFilters(t *testing.T) {
	f := setup(t)
	a, b := f.register(t, "admin"), f.register(t, "bob")
	th := f.create(t, a)
	root := contract.Turn{ID: "root", RootTurnID: "root", UserID: a.ID, ThreadID: th}
	check(t, f.db.CreateTurn(t.Context(), root, "prompt"))
	child := root
	child.ID, child.ParentTurnID = "child", "root"
	check(t, f.db.CreateTurn(t.Context(), child, "child"))
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/control/quotas/" + b.ID + "/snapshot":
			if r.URL.RawQuery != "" {
				t.Error(r.URL)
			}
			fmt.Fprint(w, `{"status":"disabled","preset":"invited","active_roots":{"used":111,"limit":222},"today":{"input_tokens":8},"windows":[{"kind":"rolling_5h","limit_micros":100,"pool_id":"private"}],"account_id":"private","provider_request_id":"private","user_id":"private"}`)
		case "/control/usage/turns/root":
			calls.Add(1)
			if r.URL.Query().Get("user_id") != a.ID {
				t.Error(r.URL)
			}
			fmt.Fprint(w, `{"root_turn_id":"root","attempts":2,"account_id":"private","pool_id":"private","provider_request_id":"private"}`)
		case "/control/usage":
			for k, v := range map[string]string{"engine": "codex", "model": "a+b", "limit": "8", "cursor": "a&b", "root_turn_id": "root", "turn_id": "child", "user_id": b.ID, "from": "2026-01-01T00:00:00Z", "until": "2026-02-01T00:00:00Z"} {
				if r.URL.Query().Get(k) != v {
					t.Error(k, r.URL)
				}
			}
			fmt.Fprintf(w, `{"by_user":[{"key":%q,"attempts":3}],"next_cursor":"next"}`, b.ID)
		default:
			t.Error(r.URL)
			w.WriteHeader(500)
		}
	}))
	defer upstream.Close()
	f.gateway = control.NewGatewayClient(upstream.URL, "internal")
	const me = "/api/usage/me"
	f.call(t, browser{}, "GET", me, "", 401)
	got := f.call(t, b, "GET", me+"?user_id="+a.ID, "", 200)
	contains(t, got, true, `"input_tokens":8`, `"status":"active"`, `"active_roots":{"used":0,"limit":1}`, "rolling_5h")
	contains(t, got, false, "private", a.ID, "account_id", "pool_id", "provider_request_id")
	const turn = me + "/turns/root"
	f.call(t, b, "GET", turn+"?user_id="+a.ID, "", 404)
	f.call(t, a, "GET", me+"/turns/child", "", 404)
	got = f.call(t, a, "GET", turn+"?user_id="+b.ID, "", 200)
	contains(t, got, true, `"attempts":2`)
	contains(t, got, false, "private", "account_id", "pool_id", "provider_request_id")
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	const usage = "/api/admin/usage"
	f.call(t, a, "GET", usage+"?limit=-1", "", 400)
	got = f.call(t, a, "GET", usage+"?engine=codex&model=a%2Bb&limit=8&cursor=a%26b&root_turn_id=root&turn_id=child&from=2026-01-01T00:00:00Z&until=2026-02-01T00:00:00Z&user_id="+b.ID, "", 200)
	contains(t, got, true, "bob (bob@example.org)", `"next_cursor":"next"`)
	contains(t, got, false, "password", "test-pass")
}

func TestPreLeaseSyncFailsClosedAndRetries(t *testing.T) {
	f := setup(t)
	f.availability(t, "codex")
	f.register(t, "admin")
	var attempts atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q contract.UserQuota
		if r.Method != "PUT" || json.NewDecoder(r.Body).Decode(&q) != nil || q.Preset != contract.PresetInvited {
			t.Error(r.URL, q)
		}
		if attempts.Add(1) < 3 {
			http.Error(w, "private", 503)
			return
		}
		w.WriteHeader(204)
	}))
	defer upstream.Close()
	f.gateway = control.NewGatewayClient(upstream.URL, "internal")
	b := f.register(t, "user")
	path := "/api/threads/" + f.create(t, b) + "/turns"
	contains(t, f.call(t, b, "POST", path, `{"prompt":"first"}`, 502), false, "private")
	if len(f.rt.runs) != 0 || f.turns.ActiveRootCount(b.ID) != 0 {
		t.Fatal("admitted without quota")
	}
	f.call(t, b, "POST", path, `{"prompt":"second"}`, 202)
	root := <-f.rt.runs
	check(t, f.turns.CancelTurn(b.ID, root.TurnID))
	if attempts.Load() != 3 {
		t.Fatal(attempts.Load())
	}
}

func TestGatewayDenialHTTPWebSocketAndReplay(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /control/quotas/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	mux.HandleFunc("POST /control/leases", func(w http.ResponseWriter, r *http.Request) {
		var req contract.LeaseRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.UserRole != "admin" || req.Engine != contract.EngineCodex {
			t.Error(req, err)
		}
		http.Error(w, "private account-id CLI stderr", 403)
	})
	mux.HandleFunc("POST /control/leases/revoke-tree", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	mux.HandleFunc("GET /control/turns/{id}/denial", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"code":"quota_window_exceeded","retry_after_seconds":55,"next_release_at":"2027-01-01T00:00:00Z","window":"pool-private","account_id":"private"}`)
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	f := setupWithGateway(t, control.NewGatewayClient(upstream.URL, "test"))
	f.availability(t, "codex")
	a := f.register(t, "admin")
	path := "/api/threads/" + f.create(t, a)
	conn := f.dial(t, a, "/api/events")
	start := f.call(t, a, "POST", path+"/turns", `{"prompt":"run"}`, 429)
	live := readEvent(t, conn)
	history := f.call(t, a, "GET", path, "", 200)
	for _, out := range []string{start, live, history} {
		contains(t, out, true, `"code":"quota_window_exceeded"`, `"retry_after_seconds":55`, `"next_release_at":"2027-01-01T00:00:00Z"`)
		contains(t, out, false, "private", "account-id", "stderr", "request_failed", "turn-denial/v1")
	}
	if len(f.rt.runs) != 0 || f.turns.ActiveRootCount(a.ID) != 0 {
		t.Fatal("denied lease left a run or reservation")
	}
}

func TestLiveJobsSurviveDisconnectAndReconcile(t *testing.T) {
	f := setup(t)
	owner := f.register(t, "live-owner")
	other := f.register(t, "other")
	_, err := f.db.CreateThread(t.Context(), other.ID, "Live Tasks")
	check(t, err)
	bridge := &liveJobs{server: f.Server, userID: owner.ID}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer f.turns.Shutdown(t.Context())
	job, err := bridge.Start(ctx, "write a report")
	check(t, err)
	spec := <-f.rt.runs
	rows, err := f.db.Threads(ctx, owner.ID)
	check(t, err)
	if len(rows) != 1 || rows[0].Title != "Live Tasks" || job.ID != spec.TurnID || job.Status != "started" {
		t.Fatal("missing durable thread or wrong job")
	}
	thread := rows[0].ID
	row, err := f.db.Turn(ctx, owner.ID, thread, job.ID)
	check(t, err)
	if row.RequestedMode != "auto" || row.SandboxID != "box-"+owner.ID || row.Prompt != "write a report" || row.ID != row.RootTurnID {
		t.Fatal("unexpected root identity")
	}
	watch, err := bridge.Watch(ctx, job.ID)
	check(t, err)
	cancel()
	select {
	case _, ok := <-watch:
		if ok {
			t.Fatal("disconnect reported a terminal result")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watch did not exit")
	}
	if f.turns.ActiveRootCount(owner.ID) != 1 {
		t.Fatal("disconnect canceled durable job")
	}
	check(t, f.turns.CancelUserTurns(t.Context(), owner.ID))
	// Terminal status was committed before the subscription.
	watch, err = bridge.Watch(t.Context(), job.ID)
	check(t, err)
	select {
	case ev := <-watch:
		if ev.JobID != job.ID || ev.Status != "canceled" || ev.Summary != "" {
			t.Fatal("missed committed cancellation")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing reconciliation")
	}
	next := &liveJobs{server: f.Server, userID: owner.ID}
	second, err := next.Start(t.Context(), "second task")
	check(t, err)
	_, err = f.db.Turn(t.Context(), owner.ID, thread, second.ID)
	check(t, err)
	if _, err = next.Watch(t.Context(), job.ID); err == nil {
		t.Fatal("unrelated job accepted")
	}
	watch, err = next.Watch(t.Context(), second.ID)
	check(t, err)
	check(t, f.turns.CancelUserTurns(t.Context(), owner.ID))
	select {
	case ev := <-watch:
		if ev.Status != "canceled" || ev.JobID != second.ID {
			t.Fatal("wrong active watch result")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing event")
	}
}

func TestLiveJobResultProjection(t *testing.T) {
	row := store.TurnRecord{Turn: contract.Turn{ID: "root", RootTurnID: "root", Status: contract.TurnSucceeded}, Events: []contract.TurnEvent{
		{TurnID: "root", Kind: contract.EventDetail, Text: "internal"},
		{TurnID: "root", Kind: contract.EventAnswer, Text: "Bea"},
		{TurnID: "root", Kind: contract.EventAnswer, Text: "rer private\n" + strings.Repeat("字", 260)},
	}}
	event, done := jobResult(contract.ProductPolicy{ShowExecutionDetails: true}, row)
	if !done || event.Status != "done" || !strings.HasPrefix(event.Summary, "[redacted]\n字") || len([]rune(event.Summary)) != 240 {
		t.Fatal("unsafe or unbounded job result")
	}
	row.Status = contract.TurnFailed
	if ev, _ := jobResult(contract.ProductPolicy{}, row); ev.Status != "failed" || ev.Summary != "" {
		t.Fatal("failure exposed answer")
	}
}

func TestLiveRealtimeEnabled(t *testing.T) {
	f := setup(t)
	var enabled, configured, invited atomic.Bool
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/control/realtime" || r.Header.Get("Authorization") != "Bearer control" {
			t.Error("wrong control request")
		}
		json.NewEncoder(w).Encode(contract.RealtimePublicSettings{APIKeyConfigured: configured.Load(), RealtimeConfig: contract.RealtimeConfig{Enabled: enabled.Load(), AllowInvited: invited.Load()}})
	}))
	defer gateway.Close()
	f.admin = newAdminClient(gateway.URL, "control")
	if f.realtimeEnabled(t.Context(), "admin") {
		t.Fatal("default on")
	}
	enabled.Store(true)
	if f.realtimeEnabled(t.Context(), "admin") {
		t.Fatal("unconfigured key")
	}
	configured.Store(true)
	if !f.realtimeEnabled(t.Context(), "admin") || f.realtimeEnabled(t.Context(), "user") {
		t.Fatal("wrong role gating")
	}
	invited.Store(true)
	if !f.realtimeEnabled(t.Context(), "user") {
		t.Fatal("invited user denied")
	}
}
