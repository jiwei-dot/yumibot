package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	runners "github.com/jiwei-dot/yumibot/internal/engine"
	"github.com/jiwei-dot/yumibot/internal/localbridge"
	"github.com/jiwei-dot/yumibot/internal/store"
)

type deviceBridge struct {
	contract.LocalBridge
	user, device            string
	connected, disconnected bool
}

func (b *deviceBridge) ServeDeviceWS(w http.ResponseWriter, r *http.Request, user, device string) {
	b.connected = user == b.user && device == b.device
	w.WriteHeader(204)
}
func (b *deviceBridge) DeviceOnline(user, device string) (bool, []contract.LocalRoot) {
	return user == b.user && device == b.device && b.connected, []contract.LocalRoot{{ID: "root", Name: "Project", AccessMode: contract.WorkspaceReadWrite}}
}
func (b *deviceBridge) DisconnectDevice(user, device string) {
	b.disconnected = user == b.user && device == b.device
}
func (b *deviceBridge) ListDir(_ context.Context, user, device, root, path string) ([]contract.LocalEntry, error) {
	if user != b.user || device != b.device || root != "root" || path != "." {
		return nil, fmt.Errorf("wrong scope")
	}
	return []contract.LocalEntry{{Name: "page.html"}}, nil
}
func (b *deviceBridge) ReadFile(_ context.Context, user, device, root, path string, n int64) ([]byte, string, error) {
	if user != b.user || device != b.device || root != "root" || path != "page.html" || n <= 0 {
		return nil, "", fmt.Errorf("wrong scope")
	}
	return []byte("<script>alert(1)</script>"), "untrusted\r\nname.html", nil
}

func TestDevicePairingAndScopedLocalFiles(t *testing.T) {
	f := setup(t)
	admin, u := f.register(t, "admin"), f.register(t, "owner")
	b := &deviceBridge{user: u.ID}
	f.SetLocalBridge(b)
	f.call(t, browser{}, "POST", "/api/local/pair", "{}", 401)
	var pair struct {
		Token, Command string
		Expires        time.Time `json:"expires_at"`
	}
	check(t, json.Unmarshal([]byte(f.call(t, u, "POST", "/api/local/pair", `{"name":"laptop"}`, 201)), &pair))
	if pair.Token == "" || time.Until(pair.Expires) < 9*time.Minute || time.Until(pair.Expires) > 10*time.Minute || pair.Command != "yumibot-local connect --server http://example.com --token "+pair.Token+" --mount project=." {
		t.Fatal("bad pairing command or expiry")
	}
	body := fmt.Sprintf(`{"token":%q,"platform":"linux"}`, pair.Token)
	var exchange struct {
		ID     string `json:"device_id"`
		Secret string `json:"device_token"`
		Name   string
	}
	check(t, json.Unmarshal([]byte(f.call(t, browser{}, "POST", "/api/local/exchange", body, 200)), &exchange))
	if exchange.ID == "" || exchange.Secret == "" || exchange.Name != "laptop" {
		t.Fatal("missing device details")
	}
	f.call(t, u, "POST", "/api/local/exchange", body, 401)
	b.device = exchange.ID
	connect := func(secret string, want int) {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/local/connect", nil)
		if secret != "" {
			r.Header.Set("Authorization", "Bearer "+secret)
		}
		r.AddCookie(admin.cookie)
		w := httptest.NewRecorder()
		f.public.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(w.Code, w.Body)
		}
	}
	connect("", 401)
	connect(pair.Token, 401)
	check(t, f.db.SetUserStatus(t.Context(), u.ID, contract.UserDisabled))
	connect(exchange.Secret, 401)
	check(t, f.db.SetUserStatus(t.Context(), u.ID, contract.UserActive))
	connect(exchange.Secret, 204)
	if !b.connected {
		t.Fatal("wrong WS identity")
	}
	out := f.call(t, u, "GET", "/api/workspaces", "", 200)
	contains(t, out, true, "laptop", "Project", `"online":true`, `"cloud":[]`)
	contains(t, out, false, "user_id", pair.Token, exchange.Secret)
	contains(t, f.call(t, admin, "GET", "/api/workspaces", "", 200), false, exchange.ID)
	selection := fmt.Sprintf(`{"workspace":{"kind":"local","device_id":%q,"root_id":"root"}}`, exchange.ID)
	f.call(t, admin, "POST", "/api/threads", selection, 404)
	var created struct{ Thread store.Thread }
	check(t, json.Unmarshal([]byte(f.call(t, u, "POST", "/api/threads", selection, 201)), &created))
	if !created.Thread.Workspace.Online || created.Thread.Workspace.Name != "Project" {
		t.Fatal(created)
	}
	q := "?workspace_kind=local&root_id=root&device_id=" + exchange.ID
	contains(t, f.call(t, u, "GET", "/api/sandbox/files"+q, "", 200), true, "page.html")
	f.call(t, admin, "GET", "/api/sandbox/files"+q, "", 404)
	for _, route := range []string{"download", "preview", "media", "source"} {
		url := "/api/sandbox/" + route + q + "&path=page.html"
		f.call(t, admin, "GET", url, "", 404)
		w := request(t, f.public, u, "GET", url, "", 200)
		if !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") || w.Header().Get("X-Content-Type-Options") != "nosniff" || strings.Contains(w.Header().Get("Content-Type"), "html") || !strings.Contains(w.Body.String(), "script") {
			t.Fatal(w.Header(), w.Body)
		}
	}
	b.connected = false
	f.call(t, u, "GET", "/api/sandbox/files"+q, "", 409)
	endpoint := "/api/threads/" + created.Thread.ID + "/turns"
	contains(t, f.call(t, u, "POST", endpoint, `{"prompt":"hi"}`, 409), true, "device_offline")
	b.connected = true
	f.call(t, u, "POST", endpoint, `{"prompt":"hi"}`, 202)
	run := <-f.rt.runs
	if !run.Ephemeral || !strings.Contains(run.Stdin, "local_read") {
		t.Fatal(run)
	}
	check(t, f.turns.CancelTurn(u.ID, run.TurnID))
	revoke := "/api/local/devices/" + exchange.ID
	f.call(t, admin, "DELETE", revoke, "", 404)
	f.call(t, u, "DELETE", revoke, "", 204)
	if !b.disconnected {
		t.Fatal("not disconnected")
	}
	connect(exchange.Secret, 401)
	contains(t, f.call(t, u, "GET", "/api/threads/"+created.Thread.ID, "", 200), false, `"online":true`)
	f.call(t, u, "GET", "/api/sandbox/files"+q, "", 404)
	f.call(t, u, "POST", endpoint, `{"prompt":"hi"}`, 404)
}

func TestScopedCloudFilesAndDeliverables(t *testing.T) {
	f := setup(t)
	admin, u := f.register(t, "admin"), f.register(t, "owner")
	var out struct{ Workspace contract.CloudWorkspace }
	uri := "/api/workspaces/cloud"
	check(t, json.Unmarshal([]byte(f.call(t, u, "POST", uri, `{"name":"Demo"}`, 201)), &out))
	id := out.Workspace.ID
	uri += "/" + id
	f.call(t, admin, "PUT", uri, `{"name":"other"}`, 404)
	f.call(t, admin, "DELETE", uri, "", 404)
	contains(t, f.call(t, u, "PUT", uri, `{"name":"Renamed"}`, 200), true, id, "Renamed")
	selection := fmt.Sprintf(`{"workspace":{"kind":"cloud","id":%q}}`, id)
	f.call(t, admin, "POST", "/api/threads", selection, 404)
	var th struct{ Thread store.Thread }
	check(t, json.Unmarshal([]byte(f.call(t, u, "POST", "/api/threads", selection, 201)), &th))
	q := "?workspace_kind=cloud&workspace_id=" + id
	f.call(t, admin, "GET", "/api/sandbox/files"+q, "", 404)
	contains(t, f.call(t, u, "GET", "/api/sandbox/files"+q, "", 200), true, `"entries":[]`)
	w, err := f.db.GetCloudWorkspace(t.Context(), u.ID, id)
	check(t, err)
	dir := filepath.Join(f.rt.dir, ".workspaces", w.DirName)
	check(t, os.WriteFile(filepath.Join(dir, "old.txt"), []byte("project"), 0600))
	check(t, os.WriteFile(filepath.Join(f.rt.dir, "old.txt"), []byte("legacy"), 0600))
	check(t, os.Symlink(f.rt.dir, filepath.Join(dir, "escape")))
	for _, route := range []string{"download", "source"} {
		url := "/api/sandbox/" + route + q + "&path="
		if got := f.call(t, u, "GET", url+"old.txt", "", 200); got != "project" {
			t.Fatal(got)
		}
		f.call(t, u, "GET", url+"../../old.txt", "", 404)
		f.call(t, u, "GET", url+"escape/old.txt", "", 404)
	}
	contains(t, f.call(t, u, "GET", "/api/sandbox/files?workspace_kind=none", "", 200), true, `"entries":[]`)
	f.call(t, u, "GET", "/api/sandbox/download?workspace_kind=none&path=old.txt", "", 404)
	contains(t, f.call(t, u, "GET", "/api/sandbox/download?path=old.txt", "", 200), true, "legacy")
	endpoint := "/api/threads/" + th.Thread.ID + "/turns"
	f.call(t, u, "POST", endpoint, `{"prompt":"go"}`, 202)
	run := <-f.rt.runs
	if run.WorkDir != "/workspace/.workspaces/"+w.DirName || run.Ephemeral {
		t.Fatal(run)
	}
	f.call(t, u, "DELETE", uri, "", 409)
	check(t, os.WriteFile(filepath.Join(dir, "new.txt"), []byte("answer"), 0600))
	check(t, os.WriteFile(filepath.Join(f.rt.dir, "outside.txt"), []byte("outside"), 0600))
	check(t, f.turns.CancelTurn(u.ID, run.TurnID))
	history := f.call(t, u, "GET", "/api/threads/"+th.Thread.ID, "", 200)
	contains(t, history, true, `"path":"new.txt"`)
	contains(t, history, false, "old.txt", "outside.txt", ".workspaces")
	f.call(t, u, "DELETE", uri, "", 204)
	f.call(t, u, "GET", "/api/sandbox/files"+q, "", 404)
	f.call(t, u, "POST", endpoint, `{"prompt":"go"}`, 404)
}

func TestWorkspaceCapabilityRouting(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	u := f.register(t, "user")
	f.availability(t, "antigravity", "codex", "dsh")
	check(t, f.db.SaveSettings(ctx, store.Settings{Policy: contract.ProductPolicy{AllowModelSelection: true}}))
	cfg := store.DefaultRuntimeSettings()
	cfg.AutoEngineOrder = []string{"antigravity", "codex", "dsh"}
	check(t, f.db.SaveRuntimeSettings(ctx, cfg))
	out := f.call(t, u, "GET", "/api/bootstrap", "", 200)
	contains(t, out, true, `"supports_cloud_files":false`, `"supports_local_mcp":false`, `"supports_cloud_files":true`, `"supports_local_mcp":true`)
	for _, kind := range []contract.WorkspaceKind{"", contract.WorkspaceNone, contract.WorkspaceCloud, contract.WorkspaceLocal} {
		for _, exclude := range []contract.EngineKind{"", contract.EngineCodex} {
			runner, _, err := f.resolveAuto(ctx, runners.NewRegistry().Resolve, exclude, kind)
			check(t, err)
			want := contract.EngineAntigravity
			if kind == contract.WorkspaceCloud || kind == contract.WorkspaceLocal {
				want = contract.EngineCodex
				if exclude == want {
					want = contract.EngineDSH
				}
			}
			if runner.Kind() != want {
				t.Fatal(kind, exclude, runner.Kind())
			}
		}
	}
}

func TestBrowserBridge(t *testing.T) {
	f := setup(t)
	other, u := f.register(t, "admin"), f.register(t, "owner")
	const endpoint = "/api/local/browser-connect"
	const path = endpoint + "?device_id=tab-1"
	origin := "http" + strings.TrimPrefix(f.url, "ws")
	dial := func(b browser, path, origin string, want int) *websocket.Conn {
		t.Helper()
		header := http.Header{"Origin": {origin}}
		if b.cookie != nil {
			header.Set("Cookie", b.cookie.String())
		}
		ws, resp, err := websocket.DefaultDialer.Dial(f.url+path, header)
		if ws != nil {
			t.Cleanup(func() { ws.Close() })
		}
		if resp == nil || resp.StatusCode != want || (want == 101) != (err == nil) {
			t.Fatalf("dial %s: want %d, got %v, %v", path, want, resp, err)
		}
		return ws
	}
	dial(browser{}, path, origin, 401)
	dial(u, path, origin, 503)

	events := make(chan bool, 8)
	f.SetLocalBridge(localbridge.NewHub(localbridge.OnDeviceEvent(func(user, id string, online bool, _ []contract.LocalRoot) {
		if user == u.ID && id == "tab-1" {
			events <- online
		}
	})))
	expect := func(online bool) {
		t.Helper()
		select {
		case got := <-events:
			if got != online {
				t.Fatalf("online = %v, want %v", got, online)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("missing browser device event")
		}
	}
	dial(u, endpoint, origin, 400)
	dial(u, endpoint+"?device_id=a%2Fb", origin, 400)
	dial(u, path+"&name="+url.QueryEscape(strings.Repeat("名", 81)), origin, 400)
	dial(u, path, "https://other.example", 403)
	dial(u, path, "https"+strings.TrimPrefix(origin, "http"), 403)
	f.call(t, u, "GET", path, "", 400)
	devices, err := f.db.ListLocalDevices(t.Context(), u.ID)
	check(t, err)
	if len(devices) != 0 {
		t.Fatal("failed request registered a device", devices)
	}

	ws := dial(u, path, origin, 101)
	send := func(msg string) {
		t.Helper()
		check(t, ws.WriteMessage(websocket.TextMessage, []byte(msg)))
	}
	send(`{"type":"hello","version":1,"platform":"browser","roots":[{"id":"one","name":"Project"}]}`)
	expect(true)
	dial(other, path, origin, 404)
	list := func() string { return f.call(t, u, "GET", "/api/workspaces", "", 200) }
	contains(t, list(), true, "This browser", `"platform":"browser"`, "tab-1", "Project", `"online":true`)
	contains(t, f.call(t, other, "GET", "/api/workspaces", "", 200), false, "tab-1")

	const files = "/api/sandbox/files?workspace_kind=local&device_id=tab-1&root_id=one"
	f.call(t, other, "GET", files, "", 404)
	req := httptest.NewRequest("GET", files, nil)
	req.AddCookie(u.cookie)
	out := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.public.ServeHTTP(out, req)
	}()
	var call struct {
		ID             uint64
		Type, Op, Path string
		Root           string `json:"root_id"`
		Content        []byte
	}
	check(t, json.Unmarshal([]byte(readEvent(t, ws)), &call))
	if call.Type != "request" || call.Op != "list" || call.Root != "one" || call.Path != "." {
		t.Fatal(call)
	}
	send(fmt.Sprintf(`{"type":"result","id":%d,"entries":[{"name":"note.txt"}]}`, call.ID))
	<-done
	if out.Code != 200 {
		t.Fatal(out.Code, out.Body)
	}
	contains(t, out.Body.String(), true, "note.txt")

	send(`{"type":"roots","roots":[{"id":"one","name":"Project"},{"id":"two","name":"Second"}]}`)
	expect(true)
	contains(t, list(), true, "Project", "Second")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var written contract.LocalWriteResult
	writeErr := make(chan error, 1)
	go func() {
		var err error
		written, err = f.localBridge.WriteFile(ctx, u.ID, "tab-1", "two", "new.txt", "contents", "", false)
		writeErr <- err
	}()
	check(t, json.Unmarshal([]byte(readEvent(t, ws)), &call))
	if call.Op != "write" || call.Root != "two" || call.Path != "new.txt" || string(call.Content) != "contents" {
		t.Fatal(call)
	}
	send(fmt.Sprintf(`{"type":"result","id":%d,"write":{"path":"new.txt","created":true}}`, call.ID))
	check(t, <-writeErr)
	if !written.Created || written.Path != "new.txt" {
		t.Fatal(written)
	}

	token, err := f.db.CreatePairingToken(t.Context(), u.ID, "Laptop", time.Minute)
	check(t, err)
	// Even a paired client that reports "browser" must remain visible.
	cli, _, err := f.db.ConsumePairingToken(t.Context(), token, "", "browser")
	check(t, err)
	check(t, ws.Close())
	expect(false)
	offline := list()
	contains(t, offline, false, "tab-1", "This browser")
	contains(t, offline, true, cli.ID, "Laptop", `"online":false`)
	ws = dial(u, path+"&name="+url.QueryEscape(strings.Repeat("名", 80)), origin, 101)
	send(`{"type":"hello","version":1,"platform":"browser","roots":[]}`)
	expect(true)
	contains(t, list(), true, strings.Repeat("名", 80))
	f.call(t, u, "DELETE", "/api/local/devices/tab-1", "", 204)
	expect(false)
	dial(u, path, origin, 404)
}
