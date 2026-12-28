package localbridge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

type event struct {
	user, device string
	online       bool
	roots        []contract.LocalRoot
}

type loopback struct {
	*Hub
	server *httptest.Server
	events chan event
}

func newLoopback(t *testing.T) *loopback {
	t.Helper()
	l := &loopback{events: make(chan event, 16)}
	l.Hub = NewHub(OnDeviceEvent(func(u, d string, online bool, roots []contract.LocalRoot) {
		l.events <- event{u, d, online, roots}
	}))
	l.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		l.ServeDeviceWS(w, r, user, "shared")
	}))
	t.Cleanup(l.server.Close)
	return l
}

func (l *loopback) dial(t *testing.T, user string) *websocket.Conn {
	t.Helper()
	dialer := websocket.Dialer{TLSClientConfig: l.server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	ws, _, err := dialer.Dial("wss"+strings.TrimPrefix(l.server.URL, "https"), http.Header{"Authorization": {"Bearer " + user}})
	checkErr(t, err, nil)
	t.Cleanup(func() { ws.Close() })
	return ws
}

func (l *loopback) expect(t *testing.T, user string, online bool) []contract.LocalRoot {
	t.Helper()
	select {
	case e := <-l.events:
		if e.user != user || e.device != "shared" || e.online != online {
			t.Fatalf("unexpected event: %+v", e)
		}
		return e.roots
	case <-time.After(3 * time.Second):
		t.Fatal("missing device event")
	}
	return nil
}

func (l *loopback) agent(t *testing.T, user string, f *FS) <-chan struct{} {
	t.Helper()
	ws := l.dial(t, user)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.ServeAgent(ctx, ws) }()
	t.Cleanup(func() { cancel(); <-done })
	l.expect(t, user, true)
	return done
}

func TestBridgeOperations(t *testing.T) {
	l := newLoopback(t)
	dir := t.TempDir()
	files := mountFS(t, Mount{Name: "project", Path: dir}, Mount{Name: "readonly", Path: t.TempDir(), AccessMode: contract.WorkspaceReadOnly})
	done := l.agent(t, "alice", files)
	ctx := t.Context()
	const u, d = "alice", "shared"
	online, roots := l.DeviceOnline(u, d)
	if !online || len(roots) != 2 {
		t.Fatal(online, roots)
	}
	id, ro := roots[0].ID, roots[1].ID
	roots[0].ID = "changed"
	if ok, _ := l.DeviceOnline("bob", d); ok {
		t.Fatal("cross-user online disclosure")
	}
	_, err := l.ListDir(ctx, "bob", d, id, "")
	checkErr(t, err, ErrDeviceOffline)
	l.DisconnectDevice("bob", d)
	_, err = l.ListDir(ctx, u, d, "other", "")
	checkErr(t, err, ErrRootNotFound)
	checkErr(t, l.Mkdir(ctx, u, d, ro, "no"), ErrReadOnly)
	checkErr(t, l.Mkdir(ctx, u, d, id, "sub"), nil)
	wrote, err := l.WriteFile(ctx, u, d, id, "sub/note", "before", "", false)
	checkErr(t, err, nil)
	if !wrote.Created || wrote.SHA256 != digest("before") {
		t.Fatal(wrote)
	}
	_, err = l.PatchFile(ctx, u, d, id, "sub/note", "before", "after", "wrong")
	checkErr(t, err, ErrConflict)
	patch, err := l.PatchFile(ctx, u, d, id, "sub/note", "before", "after", wrote.SHA256)
	checkErr(t, err, nil)
	if patch.Created || patch.SizeBytes != 5 || patch.SHA256 != digest("after") {
		t.Fatal(patch)
	}
	text, err := l.ReadText(ctx, u, d, id, "sub/note", 3)
	checkErr(t, err, nil)
	if !text.Truncated || text.Content != "aft" || text.SHA256 != patch.SHA256 {
		t.Fatal(text)
	}
	entries, err := l.ListDir(ctx, u, d, id, "sub")
	checkErr(t, err, nil)
	if len(entries) != 1 || entries[0].Name != "note" || entries[0].SizeBytes != 5 {
		t.Fatal(entries)
	}
	found, err := l.Search(ctx, u, d, id, "after", "", 1)
	checkErr(t, err, nil)
	if len(found) != 1 || found[0].Path != "sub/note" || found[0].Line != 1 {
		t.Fatal(found)
	}
	_, err = l.ReadText(ctx, u, d, id, "../outside", 0)
	checkErr(t, err, ErrInvalidPath)

	// Multiple interleaved multi-chunk responses must stay with their caller.
	var wg sync.WaitGroup
	for i := range maxCalls {
		name := fmt.Sprintf("blob%d", i)
		want := bytes.Repeat([]byte{0, byte(i), 0xff}, chunkSize+1)
		put(t, dir, name, string(want))
		wg.Go(func() {
			got, base, err := l.ReadFile(ctx, u, d, id, name, 0)
			if err != nil || base != name || !bytes.Equal(got, want) {
				t.Errorf("download %q: %d bytes, name=%s, err=%v", name, len(got), base, err)
			}
		})
	}
	wg.Wait()
	_, _, err = l.ReadFile(ctx, u, d, id, "blob1", 123)
	checkErr(t, err, ErrTooLarge)
	l.DisconnectDevice(u, d)
	l.expect(t, u, false)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("agent still connected")
	}
	_, err = l.ListDir(ctx, u, d, id, "")
	checkErr(t, err, ErrDeviceOffline)
}

func TestReconnectAndUserIsolation(t *testing.T) {
	l := newLoopback(t)
	first, id, _ := fixture(t)
	second, other, _ := fixture(t)
	old := l.agent(t, "alice", first)
	l.agent(t, "bob", first)
	l.agent(t, "alice", second)
	select {
	case <-old:
	case <-time.After(3 * time.Second):
		t.Fatal("stale agent still connected")
	}
	_, err := l.ListDir(t.Context(), "alice", "shared", id, "")
	checkErr(t, err, ErrRootNotFound)
	_, err = l.ListDir(t.Context(), "alice", "shared", other, "")
	checkErr(t, err, nil)
	_, err = l.ListDir(t.Context(), "bob", "shared", id, "")
	checkErr(t, err, nil)
	l.DisconnectDevice("alice", "shared")
	l.expect(t, "alice", false)
	if ok, _ := l.DeviceOnline("bob", "shared"); !ok {
		t.Fatal("wrong user disconnected")
	}
	l.DisconnectDevice("bob", "shared")
	l.expect(t, "bob", false)
}

func (l *loopback) manual(t *testing.T) *websocket.Conn {
	t.Helper()
	ws := l.dial(t, "alice")
	checkErr(t, ws.SetReadDeadline(time.Now().Add(5*time.Second)), nil)
	checkErr(t, ws.WriteJSON(frame{Type: "hello", Version: 1, Platform: "test", Roots: []contract.LocalRoot{{ID: "r", Name: "root"}}}), nil)
	l.expect(t, "alice", true)
	return ws
}

func TestCancellationAndLateResponse(t *testing.T) {
	l := newLoopback(t)
	ws := l.manual(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := make(chan error, 1)
	call := func(ctx context.Context) { out <- l.Mkdir(ctx, "alice", "shared", "r", "dir") }
	go call(ctx)
	var first, stop, next frame
	checkErr(t, ws.ReadJSON(&first), nil)
	cancel()
	checkErr(t, <-out, context.Canceled)
	checkErr(t, ws.ReadJSON(&stop), nil)
	if stop.Type != "cancel" || stop.ID != first.ID {
		t.Fatal(stop)
	}
	go call(t.Context())
	checkErr(t, ws.ReadJSON(&next), nil)
	if first.ID == next.ID {
		t.Fatal("ID reused")
	}
	checkErr(t, ws.WriteJSON(frame{Type: "result", ID: first.ID, Error: "invalid_path"}), nil)
	checkErr(t, ws.WriteJSON(frame{Type: "result", ID: next.ID}), nil)
	checkErr(t, <-out, nil)
	go call(t.Context())
	var pending frame
	checkErr(t, ws.ReadJSON(&pending), nil)
	l.DisconnectDevice("alice", "shared")
	checkErr(t, <-out, ErrDeviceOffline)
}

func TestAgentCancelsQueuedWrite(t *testing.T) {
	l := newLoopback(t)
	f, id, dir := fixture(t)
	done := l.agent(t, "alice", f)
	checkErr(t, f.lock(), nil)
	defer f.unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err := l.WriteFile(ctx, "alice", "shared", id, "late", "no", "", false)
	checkErr(t, err, context.DeadlineExceeded)
	// A concurrent request still completes while the write is blocked.
	_, err = l.ListDir(t.Context(), "alice", "shared", id, "")
	checkErr(t, err, nil)
	l.DisconnectDevice("alice", "shared")
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("agent did not cancel blocked operation")
	}
	_, err = os.Stat(filepath.Join(dir, "late"))
	checkErr(t, err, os.ErrNotExist)
}

func TestDisconnectDuringHello(t *testing.T) {
	l := newLoopback(t)
	ws := l.dial(t, "alice")
	l.DisconnectDevice("alice", "shared")
	checkErr(t, ws.SetReadDeadline(time.Now().Add(2*time.Second)), nil)
	checkErr(t, ws.WriteJSON(frame{Type: "hello", Version: 1, Platform: "test"}), nil)
	_, _, err := ws.ReadMessage()
	var closed *websocket.CloseError
	if !errors.As(err, &closed) {
		t.Fatalf("expected closed connection: %v", err)
	}
	if ok, _ := l.DeviceOnline("alice", "shared"); ok {
		t.Fatal("delayed hello reactivated device")
	}
}

func TestPendingLimitAndOversizeChunk(t *testing.T) {
	l := newLoopback(t)
	ws := l.manual(t)
	results := make(chan error, maxCalls)
	for range maxCalls {
		go func() { _, _, err := l.ReadFile(t.Context(), "alice", "shared", "r", "x", 1); results <- err }()
	}
	var req frame
	for range maxCalls {
		checkErr(t, ws.ReadJSON(&req), nil)
	}
	_, err := l.ListDir(t.Context(), "alice", "shared", "r", "")
	checkErr(t, err, errBusy)
	checkErr(t, ws.WriteJSON(frame{Type: "chunk", ID: req.ID, Data: []byte("xx")}), nil)
	checkErr(t, <-results, ErrTooLarge)
	ws.Close()
	for range maxCalls - 1 {
		checkErr(t, <-results, ErrDeviceOffline)
	}
}

func TestInvalidHello(t *testing.T) {
	l := newLoopback(t)
	root := contract.LocalRoot{ID: "dup", Name: "root"}
	for _, hello := range []frame{{Type: "hello", Version: 2, Platform: "test"}, {Type: "hello", Version: 1, Platform: "test", Roots: []contract.LocalRoot{root, root}}, {Type: "request"}} {
		ws := l.dial(t, "alice")
		checkErr(t, ws.SetReadDeadline(time.Now().Add(time.Second)), nil)
		checkErr(t, ws.WriteJSON(hello), nil)
		_, _, err := ws.ReadMessage()
		var closeErr *websocket.CloseError
		if !errors.As(err, &closeErr) {
			t.Fatalf("expected closed connection: %v", err)
		}
		if ok, _ := l.DeviceOnline("alice", "shared"); ok {
			t.Fatal("accepted invalid hello")
		}
	}
}

func TestBridgeWriteLimitAndMalformedFrame(t *testing.T) {
	l := newLoopback(t)
	f, id, _ := fixture(t)
	l.agent(t, "alice", f)
	// JSON escaping of markup must not prevent a full 4 MiB write.
	content := strings.Repeat("<", maxWrite)
	wrote, err := l.WriteFile(t.Context(), "alice", "shared", id, "large", content, "", false)
	checkErr(t, err, nil)
	if wrote.SizeBytes != maxWrite || wrote.SHA256 != digest(content) {
		t.Fatal(wrote)
	}
	_, err = l.WriteFile(t.Context(), "alice", "shared", id, "large", content+"x", "", false)
	checkErr(t, err, ErrTooLarge)
	ws := l.manual(t)
	// The reader must close the connection before accepting a frame over 6 MiB.
	_ = ws.WriteJSON(frame{Type: "result", ID: 1, Query: strings.Repeat("x", maxMessage)})
	l.expect(t, "alice", false)
}

func TestAgentReceivesCancel(t *testing.T) {
	f, id, _ := fixture(t)
	checkErr(t, f.lock(), nil)
	defer f.unlock()
	accepted := make(chan *websocket.Conn, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		accepted <- ws
	}))
	defer server.Close()
	l := loopback{server: server}
	ws := l.dial(t, "alice")
	done := make(chan struct{})
	go func() { defer close(done); f.ServeAgent(t.Context(), ws) }()
	remote := <-accepted
	defer func() { remote.Close(); <-done }()
	checkErr(t, remote.SetReadDeadline(time.Now().Add(3*time.Second)), nil)
	var hello, reply frame
	checkErr(t, remote.ReadJSON(&hello), nil)
	checkErr(t, remote.WriteJSON(frame{Type: "request", ID: 1, Op: "mkdir", Root: id, Path: "never"}), nil)
	checkErr(t, remote.WriteJSON(frame{Type: "cancel", ID: 1}), nil)
	checkErr(t, remote.ReadJSON(&reply), nil)
	if reply.ID != 1 || reply.Type != "result" || reply.Error != "canceled" {
		t.Fatal(reply)
	}
}

func TestDynamicRoots(t *testing.T) {
	l := newLoopback(t)
	ws := l.manual(t)
	ctx := t.Context()
	const u, d = "alice", "shared"
	// An update must not consume the result of an in-flight request.
	done := make(chan error, 1)
	go func() { done <- l.Mkdir(ctx, u, d, "r", "before") }()
	var req frame
	checkErr(t, ws.ReadJSON(&req), nil)
	roots := []contract.LocalRoot{
		{ID: "r", Name: "original", AccessMode: contract.WorkspaceReadOnly},
		{ID: "new", Name: "picked"},
	}
	checkErr(t, ws.WriteJSON(frame{Type: "roots", Roots: roots}), nil)
	got := l.expect(t, u, true)
	if len(got) != 2 || got[1].AccessMode != contract.WorkspaceReadWrite {
		t.Fatal(got)
	}
	got[1].ID = "mutated"
	checkErr(t, ws.WriteJSON(frame{Type: "result", ID: req.ID}), nil)
	checkErr(t, <-done, nil)
	checkErr(t, l.Mkdir(ctx, u, d, "r", "after"), ErrReadOnly)
	go func() { done <- l.Mkdir(ctx, u, d, "new", "after") }()
	checkErr(t, ws.ReadJSON(&req), nil)
	if req.Root != "new" || req.Path != "after" {
		t.Fatal(req)
	}
	checkErr(t, ws.WriteJSON(frame{Type: "result", ID: req.ID}), nil)
	checkErr(t, <-done, nil)
	checkErr(t, ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"roots","roots":[]}`)), nil)
	if got := l.expect(t, u, true); len(got) != 0 {
		t.Fatal(got)
	}
	checkErr(t, l.Mkdir(ctx, u, d, "new", "gone"), ErrRootNotFound)

	// Duplicate IDs are just as invalid as in hello.
	checkErr(t, ws.WriteJSON(frame{Type: "roots", Roots: []contract.LocalRoot{roots[0], roots[0]}}), nil)
	if got := l.expect(t, u, false); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestConcurrentRootsLookup(t *testing.T) {
	l := newLoopback(t)
	ws := l.manual(t)
	const u, d = "alice", "shared"
	stop := make(chan struct{})
	var readers sync.WaitGroup
	defer func() { close(stop); readers.Wait() }()
	for range 3 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				online, roots := l.DeviceOnline(u, d)
				if !online || len(roots) != 1 || roots[0].ID != "r" {
					t.Errorf("incomplete snapshot: %v %v", online, roots)
					return
				}
				roots[0].ID = "mutated"
				if _, err := l.ListDir(t.Context(), u, d, "missing", "."); !errors.Is(err, ErrRootNotFound) {
					t.Error(err)
					return
				}
			}
		})
	}
	for i := range 32 {
		root := contract.LocalRoot{ID: "r", Name: fmt.Sprintf("folder%d", i)}
		checkErr(t, ws.WriteJSON(frame{Type: "roots", Roots: []contract.LocalRoot{root}}), nil)
		if got := l.expect(t, u, true); len(got) != 1 || got[0].Name != root.Name {
			t.Fatal(got)
		}
	}
}
