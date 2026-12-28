package localbridge

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

var _ contract.LocalBridge = (*Hub)(nil)

type deviceKey struct{ user, device string }

type Hub struct {
	mu         sync.Mutex
	generation uint64
	devices    map[deviceKey]*session
	joining    map[deviceKey]uint64
	onEvent    func(string, string, bool, []contract.LocalRoot)
}

type Option func(*Hub)

func OnDeviceEvent(fn func(userID, deviceID string, online bool, roots []contract.LocalRoot)) Option {
	return func(h *Hub) { h.onEvent = fn }
}

func NewHub(opts ...Option) *Hub {
	h := &Hub{devices: make(map[deviceKey]*session), joining: make(map[deviceKey]uint64)}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

type session struct {
	*peer
	generation uint64
	roots      []contract.LocalRoot
	mu         sync.Mutex
	nextID     uint64
	pending    map[uint64]*call
}

type call struct {
	result chan frame
	limit  int64
	data   []byte
}

func validHello(msg frame) bool {
	return msg.Type == "hello" && msg.Version == ProtocolVersion && msg.Platform != "" && len(msg.Platform) <= 128 && validRoots(msg.Roots)
}

func validRoots(roots []contract.LocalRoot) bool {
	if len(roots) > maxMounts {
		return false
	}
	seen := make(map[string]bool)
	for i, r := range roots {
		if strings.TrimSpace(r.ID) == "" || len(r.ID) > 128 || seen[r.ID] || strings.TrimSpace(r.Name) == "" || len(r.Name) > 128 {
			return false
		}
		seen[r.ID] = true
		switch r.AccessMode {
		case "":
			roots[i].AccessMode = contract.WorkspaceReadWrite
		case contract.WorkspaceReadOnly, contract.WorkspaceReadWrite:
		default:
			return false
		}
	}
	return true
}

// ServeDeviceWS receives the authenticated identity from the HTTP handler.
// Identity fields are never taken from an untrusted device message.
func (h *Hub) ServeDeviceWS(w http.ResponseWriter, r *http.Request, userID, deviceID string) {
	if userID == "" || deviceID == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// Reserve the generation before upgrading. A delayed hello must never
	// undo DisconnectDevice or replace a more recent connection.
	key := deviceKey{userID, deviceID}
	h.mu.Lock()
	h.generation++
	generation := h.generation
	h.joining[key] = generation
	h.mu.Unlock()
	defer h.remove(key, generation)
	upgrader := websocket.Upgrader{HandshakeTimeout: writeTimeout}
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	s := &session{peer: newPeer(ws), generation: generation, pending: make(map[uint64]*call)}
	defer s.close()
	ws.SetReadDeadline(time.Now().Add(writeTimeout))
	var hello frame
	if ws.ReadJSON(&hello) != nil || !validHello(hello) {
		return
	}
	s.setRoots(hello.Roots)
	s.keepalive()
	h.mu.Lock()
	if h.joining[key] != generation {
		h.mu.Unlock()
		return
	}
	delete(h.joining, key)
	old := h.devices[key]
	h.devices[key] = s
	h.mu.Unlock()
	if old != nil {
		old.close()
	}
	if h.onEvent != nil {
		h.onEvent(userID, deviceID, true, slices.Clone(hello.Roots))
	}
	for {
		var msg frame
		if ws.ReadJSON(&msg) != nil {
			return
		}
		if msg.Type == "roots" {
			if !validRoots(msg.Roots) || h.lookup(key) != s {
				return
			}
			s.setRoots(msg.Roots)
			if h.onEvent != nil {
				h.onEvent(userID, deviceID, true, slices.Clone(msg.Roots))
			}
			continue
		}
		if !s.receive(msg) {
			return
		}
	}
}

func (s *session) setRoots(roots []contract.LocalRoot) {
	s.mu.Lock()
	s.roots = roots
	s.mu.Unlock()
}

func (s *session) snapshotRoots() []contract.LocalRoot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.roots)
}

// A zero generation explicitly disconnects both active and joining sessions.
func (h *Hub) remove(key deviceKey, generation uint64) {
	h.mu.Lock()
	if generation == 0 || h.joining[key] == generation {
		delete(h.joining, key)
	}
	s := h.devices[key]
	if s == nil || (generation != 0 && s.generation != generation) {
		h.mu.Unlock()
		return
	}
	delete(h.devices, key)
	h.mu.Unlock()
	s.close()
	if h.onEvent != nil {
		h.onEvent(key.user, key.device, false, s.snapshotRoots())
	}
}

func (h *Hub) lookup(key deviceKey) *session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.devices[key]
}

func (h *Hub) DeviceOnline(userID, deviceID string) (bool, []contract.LocalRoot) {
	s := h.lookup(deviceKey{userID, deviceID})
	if s == nil {
		return false, nil
	}
	return true, s.snapshotRoots()
}

func (h *Hub) DisconnectDevice(userID, deviceID string) {
	h.remove(deviceKey{userID, deviceID}, 0)
}

// The reader never waits for a caller. Removing the ID also discards late
// results after cancellation and prevents duplicate terminal responses.
func (s *session) receive(msg frame) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.pending[msg.ID]
	if c == nil {
		return true
	}
	switch msg.Type {
	case "chunk":
		if c.limit == 0 || len(msg.Data) == 0 || len(msg.Data) > chunkSize || int64(len(c.data)+len(msg.Data)) > c.limit {
			msg = frame{ID: msg.ID, Error: "too_large"}
		} else {
			c.data = append(c.data, msg.Data...)
			return true
		}
	case "result":
		if len(msg.Data) > 0 {
			return false
		}
		msg.Data = c.data
	default:
		return false
	}
	delete(s.pending, msg.ID)
	c.result <- msg
	return true
}

func (h *Hub) request(ctx context.Context, user, device string, req frame) (frame, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return frame{}, err
	}
	s := h.lookup(deviceKey{user, device})
	if s == nil {
		return frame{}, ErrDeviceOffline
	}
	c := &call{result: make(chan frame, 1)}
	if req.Op == "file" {
		c.limit = bounded(req.MaxBytes, maxDownload)
	}
	s.mu.Lock()
	i := slices.IndexFunc(s.roots, func(r contract.LocalRoot) bool { return r.ID == req.Root })
	if i < 0 {
		s.mu.Unlock()
		return frame{}, ErrRootNotFound
	}
	if (req.Op == "write" || req.Op == "patch" || req.Op == "mkdir") && s.roots[i].AccessMode != contract.WorkspaceReadWrite {
		s.mu.Unlock()
		return frame{}, ErrReadOnly
	}
	if len(s.pending) >= maxCalls {
		s.mu.Unlock()
		return frame{}, errBusy
	}
	s.nextID++
	req.ID = s.nextID
	req.Type = "request"
	s.pending[req.ID] = c
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.pending, req.ID); s.mu.Unlock() }()
	if err := s.send(ctx, req); err != nil {
		return frame{}, err
	}
	select {
	case <-s.done:
		return frame{}, ErrDeviceOffline
	case <-ctx.Done():
		go s.send(context.Background(), frame{Type: "cancel", ID: req.ID})
		return frame{}, ctx.Err()
	case result := <-c.result:
		if err := resultError(result.Error); err != nil {
			return frame{}, err
		}
		return result, nil
	}
}

func (h *Hub) ListDir(ctx context.Context, u, d, r, p string) ([]contract.LocalEntry, error) {
	res, err := h.request(ctx, u, d, frame{Op: "list", Root: r, Path: p})
	return res.Entries, err
}

func (h *Hub) ReadText(ctx context.Context, u, d, r, p string, maxBytes int) (contract.LocalReadResult, error) {
	res, err := h.request(ctx, u, d, frame{Op: "text", Root: r, Path: p, MaxBytes: int64(maxBytes)})
	if err != nil {
		return contract.LocalReadResult{}, err
	}
	if res.Read == nil {
		return contract.LocalReadResult{}, errProtocol
	}
	return *res.Read, nil
}

func (h *Hub) ReadFile(ctx context.Context, u, d, r, p string, maxBytes int64) ([]byte, string, error) {
	res, err := h.request(ctx, u, d, frame{Op: "file", Root: r, Path: p, MaxBytes: maxBytes})
	return res.Data, res.Name, err
}

func (h *Hub) write(ctx context.Context, u, d string, req frame) (contract.LocalWriteResult, error) {
	res, err := h.request(ctx, u, d, req)
	if err != nil {
		return contract.LocalWriteResult{}, err
	}
	if res.Write == nil {
		return contract.LocalWriteResult{}, errProtocol
	}
	return *res.Write, nil
}

func (h *Hub) WriteFile(ctx context.Context, u, d, r, p, content, expected string, createDirs bool) (contract.LocalWriteResult, error) {
	if len(content) > maxWrite {
		return contract.LocalWriteResult{}, ErrTooLarge
	}
	return h.write(ctx, u, d, frame{Op: "write", Root: r, Path: p, Content: []byte(content), Expected: expected, CreateDirs: createDirs})
}

func (h *Hub) PatchFile(ctx context.Context, u, d, r, p, oldText, newText, expected string) (contract.LocalWriteResult, error) {
	return h.write(ctx, u, d, frame{Op: "patch", Root: r, Path: p, OldText: oldText, NewText: newText, Expected: expected})
}

func (h *Hub) Mkdir(ctx context.Context, u, d, r, p string) error {
	_, err := h.request(ctx, u, d, frame{Op: "mkdir", Root: r, Path: p})
	return err
}

func (h *Hub) Search(ctx context.Context, u, d, r, query, p string, maxResults int) ([]contract.LocalSearchMatch, error) {
	res, err := h.request(ctx, u, d, frame{Op: "search", Root: r, Path: p, Query: query, MaxResults: maxResults})
	return res.Matches, err
}
