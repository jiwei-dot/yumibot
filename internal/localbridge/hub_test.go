package localbridge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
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
		user := strings.TrimPrefix(r.URL.Path, "/")
		l.ServeDeviceWS(w, r, user, "shared")
	}))
	t.Cleanup(l.server.Close)
	return l
}

func (l *loopback) dial(t *testing.T, user string) *websocket.Conn {
	t.Helper()
	dialer := websocket.Dialer{TLSClientConfig: l.server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()}
	ws, _, err := dialer.Dial("wss"+strings.TrimPrefix(l.server.URL, "https")+"/"+user, nil)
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

func checkErr(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got error %v, want %v", got, want)
	}
}

func (l *loopback) browser(t *testing.T, user, root string) *websocket.Conn {
	t.Helper()
	ws := l.dial(t, user)
	checkErr(t, ws.SetReadDeadline(time.Now().Add(5*time.Second)), nil)
	checkErr(t, ws.WriteJSON(frame{Type: "hello", Version: 1, Platform: "browser", Roots: []contract.LocalRoot{{ID: root, Name: "Project"}}}), nil)
	l.expect(t, user, true)
	return ws
}

type exchange struct {
	request, result frame
}

// Script only the wire messages. No filesystem is needed on either side.
func serveReplies(t *testing.T, ws *websocket.Conn, steps ...exchange) {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() { ws.Close(); <-done })
	go func() {
		defer close(done)
		for _, step := range steps {
			var req frame
			if err := ws.ReadJSON(&req); err != nil {
				t.Error(err)
				ws.Close()
				return
			}
			want := step.request
			want.Type, want.ID = "request", req.ID
			if req.ID == 0 || !reflect.DeepEqual(req, want) {
				t.Errorf("unexpected request for %s %q: got %s %q on root %q", want.Op, want.Path, req.Op, req.Path, req.Root)
				ws.Close()
				return
			}
			res := step.result
			res.Type, res.ID = "result", req.ID
			if err := ws.WriteJSON(res); err != nil {
				t.Error(err)
				ws.Close()
				return
			}
		}
	}()
}

func TestBridgeOperations(t *testing.T) {
	l := newLoopback(t)
	const u, d, id = "alice", "shared", "r"
	ws := l.browser(t, u, id)
	ctx := t.Context()
	online, roots := l.DeviceOnline(u, d)
	if !online || len(roots) != 1 || roots[0].ID != id {
		t.Fatal(online, roots)
	}
	roots[0].ID = "changed"
	if ok, _ := l.DeviceOnline("bob", d); ok {
		t.Fatal("cross-user online disclosure")
	}
	_, err := l.ListDir(ctx, "bob", d, id, "")
	checkErr(t, err, ErrDeviceOffline)
	l.DisconnectDevice("bob", d)
	_, err = l.ListDir(ctx, u, d, "other", "")
	checkErr(t, err, ErrRootNotFound)

	const path = "sub/note"
	serveReplies(t, ws,
		exchange{frame{Op: "mkdir", Root: id, Path: "sub"}, frame{}},
		exchange{frame{Op: "write", Root: id, Path: path, Content: []byte("before"), CreateDirs: true},
			frame{Write: &contract.LocalWriteResult{Created: true, SHA256: "v1"}}},
		exchange{frame{Op: "patch", Root: id, Path: path, OldText: "before", NewText: "after", Expected: "wrong"},
			frame{Error: "conflict"}},
		exchange{frame{Op: "patch", Root: id, Path: path, OldText: "before", NewText: "after", Expected: "v1"},
			frame{Write: &contract.LocalWriteResult{SizeBytes: 5, SHA256: "v2"}}},
		exchange{frame{Op: "text", Root: id, Path: path, MaxBytes: 3},
			frame{Read: &contract.LocalReadResult{Content: "aft", Truncated: true, SHA256: "v2"}}},
		exchange{frame{Op: "list", Root: id, Path: "sub"},
			frame{Entries: []contract.LocalEntry{{Name: "note", SizeBytes: 5}}}},
		exchange{frame{Op: "search", Root: id, Path: "sub", Query: "after", MaxResults: 1},
			frame{Matches: []contract.LocalSearchMatch{{Path: path, Line: 1}}}},
		exchange{frame{Op: "text", Root: id, Path: "../outside"}, frame{Error: "invalid_path"}},
	)
	checkErr(t, l.Mkdir(ctx, u, d, id, "sub"), nil)
	wrote, err := l.WriteFile(ctx, u, d, id, path, "before", "", true)
	checkErr(t, err, nil)
	if !wrote.Created || wrote.SHA256 != "v1" {
		t.Fatal(wrote)
	}
	_, err = l.PatchFile(ctx, u, d, id, path, "before", "after", "wrong")
	checkErr(t, err, ErrConflict)
	patch, err := l.PatchFile(ctx, u, d, id, path, "before", "after", wrote.SHA256)
	checkErr(t, err, nil)
	if patch.Created || patch.SizeBytes != 5 || patch.SHA256 != "v2" {
		t.Fatal(patch)
	}
	text, err := l.ReadText(ctx, u, d, id, path, 3)
	checkErr(t, err, nil)
	if !text.Truncated || text.Content != "aft" || text.SHA256 != patch.SHA256 {
		t.Fatal(text)
	}
	entries, err := l.ListDir(ctx, u, d, id, "sub")
	checkErr(t, err, nil)
	if len(entries) != 1 || entries[0].Name != "note" || entries[0].SizeBytes != 5 {
		t.Fatal(entries)
	}
	found, err := l.Search(ctx, u, d, id, "after", "sub", 1)
	checkErr(t, err, nil)
	if len(found) != 1 || found[0].Path != path || found[0].Line != 1 {
		t.Fatal(found)
	}
	_, err = l.ReadText(ctx, u, d, id, "../outside", 0)
	checkErr(t, err, ErrInvalidPath)
	l.DisconnectDevice(u, d)
	l.expect(t, u, false)
	_, err = l.ListDir(ctx, u, d, id, "")
	checkErr(t, err, ErrDeviceOffline)
}

func TestInterleavedDownloads(t *testing.T) {
	l := newLoopback(t)
	ws := l.browser(t, "alice", "r")
	chunk := func(name string) []byte {
		data := bytes.Repeat([]byte{0xff}, chunkSize)
		copy(data, name)
		return data
	}
	var wg sync.WaitGroup
	for i := range maxCalls {
		name := fmt.Sprintf("blob%d", i)
		wg.Go(func() {
			got, base, err := l.ReadFile(t.Context(), "alice", "shared", "r", name, int64(chunkSize+len(name)))
			want := append(chunk(name), name...)
			if err != nil || base != name || !bytes.Equal(got, want) {
				t.Errorf("download %q: %d bytes, name=%s, err=%v", name, len(got), base, err)
			}
		})
	}
	// Send every first chunk before completing any download.
	var requests [maxCalls]frame
	for i := range requests {
		req := &requests[i]
		checkErr(t, ws.ReadJSON(req), nil)
		if req.Type != "request" || req.Op != "file" || req.Root != "r" || req.MaxBytes != int64(chunkSize+len(req.Path)) {
			t.Fatal(req)
		}
		checkErr(t, ws.WriteJSON(frame{Type: "chunk", ID: req.ID, Data: chunk(req.Path)}), nil)
	}
	for _, req := range requests {
		checkErr(t, ws.WriteJSON(frame{Type: "chunk", ID: req.ID, Data: []byte(req.Path)}), nil)
		checkErr(t, ws.WriteJSON(frame{Type: "result", ID: req.ID, Name: req.Path}), nil)
	}
	wg.Wait()
}

func TestReconnectAndUserIsolation(t *testing.T) {
	l := newLoopback(t)
	old := l.browser(t, "alice", "first")
	bob := l.browser(t, "bob", "first")
	ctx := t.Context()
	pending := make(chan error, 1)
	go func() { pending <- l.Mkdir(ctx, "alice", "shared", "first", "pending") }()
	var req frame
	checkErr(t, old.ReadJSON(&req), nil)
	current := l.browser(t, "alice", "second")
	checkErr(t, <-pending, ErrDeviceOffline)
	_, _, err := old.ReadMessage()
	var closed *websocket.CloseError
	if !errors.As(err, &closed) {
		t.Fatalf("stale connection still open: %v", err)
	}
	serveReplies(t, current, exchange{frame{Op: "list", Root: "second"}, frame{}})
	serveReplies(t, bob, exchange{frame{Op: "list", Root: "first"}, frame{}})
	_, err = l.ListDir(ctx, "alice", "shared", "first", "")
	checkErr(t, err, ErrRootNotFound)
	_, err = l.ListDir(ctx, "alice", "shared", "second", "")
	checkErr(t, err, nil)
	l.DisconnectDevice("alice", "shared")
	l.expect(t, "alice", false)
	_, err = l.ListDir(ctx, "bob", "shared", "first", "")
	checkErr(t, err, nil)
	l.DisconnectDevice("bob", "shared")
	l.expect(t, "bob", false)
}

func TestCancellationAndLateResponse(t *testing.T) {
	l := newLoopback(t)
	ws := l.browser(t, "alice", "r")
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
	ws := l.browser(t, "alice", "r")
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

func TestBridgeWriteLimit(t *testing.T) {
	l := newLoopback(t)
	ws := l.browser(t, "alice", "r")
	// JSON escaping of markup must not prevent a full 4 MiB write.
	content := strings.Repeat("<", maxWrite)
	serveReplies(t, ws, exchange{frame{Op: "write", Root: "r", Path: "large", Content: []byte(content)},
		frame{Write: &contract.LocalWriteResult{SizeBytes: maxWrite}}})
	wrote, err := l.WriteFile(t.Context(), "alice", "shared", "r", "large", content, "", false)
	checkErr(t, err, nil)
	if wrote.SizeBytes != maxWrite {
		t.Fatal(wrote)
	}
	_, err = l.WriteFile(t.Context(), "alice", "shared", "r", "large", content+"x", "", false)
	checkErr(t, err, ErrTooLarge)
}

func TestOversizeMessage(t *testing.T) {
	l := newLoopback(t)
	ws := l.browser(t, "alice", "r")
	// The reader must close the connection before accepting a frame over 6 MiB.
	_ = ws.WriteJSON(frame{Type: "result", ID: 1, Query: strings.Repeat("x", maxMessage)})
	l.expect(t, "alice", false)
}

func TestDynamicRoots(t *testing.T) {
	l := newLoopback(t)
	ws := l.browser(t, "alice", "r")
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
	ws := l.browser(t, "alice", "r")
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
