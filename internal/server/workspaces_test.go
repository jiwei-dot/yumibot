package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	runners "github.com/jiwei-dot/yumibot/internal/engine"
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
	if pair.Token == "" || time.Until(pair.Expires) < 9*time.Minute || time.Until(pair.Expires) > 10*time.Minute || pair.Command != "yumibot-local connect --server http://example.com --token "+pair.Token+" --mount project=/path/to/folder" {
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
