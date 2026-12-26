package server

import (
	"database/sql"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/control"
	"github.com/jiwei/agent-sandbox/internal/policy"
	"github.com/jiwei/agent-sandbox/internal/store"
)

var upgrade = websocket.Upgrader{HandshakeTimeout: 10 * time.Second, Subprotocols: []string{"binary"}}

type update struct {
	thread, turn string
	seq          int64
}

type subscribers struct {
	sync.Mutex
	users map[string]map[chan update]struct{}
}

func (b *subscribers) subscribe(id string) (chan update, func()) {
	b.Lock()
	defer b.Unlock()
	if b.users == nil {
		b.users = make(map[string]map[chan update]struct{})
	}
	if b.users[id] == nil {
		b.users[id] = make(map[chan update]struct{})
	}
	ch := make(chan update, 128)
	b.users[id][ch] = struct{}{}
	return ch, func() {
		b.Lock()
		defer b.Unlock()
		delete(b.users[id], ch)
		if len(b.users[id]) == 0 {
			delete(b.users, id)
		}
	}
}

// Emit never blocks a runner on a browser. A lagging client reconnects and
// refreshes history via REST. Queue only references to committed events.
func (s *Server) Emit(userID, threadID string, out contract.ProjectedResponse) {
	s.live.Lock()
	defer s.live.Unlock()
	for _, e := range out.Events {
		for ch := range s.live.users[userID] {
			select {
			case ch <- update{threadID, e.TurnID, e.Sequence}:
			default:
				delete(s.live.users[userID], ch)
				close(ch)
			}
		}
	}
}

// The peer must remain reachable even when there is no event or RFB traffic.
func watchPeer(conn *websocket.Conn) {
	renew := func(string) error { return conn.SetReadDeadline(time.Now().Add(90 * time.Second)) }
	conn.SetPongHandler(renew)
	_ = renew("")
}

func (s *Server) ping(r *http.Request, conn *websocket.Conn) bool {
	if _, err := s.auth.Authenticate(r); err != nil {
		return false
	}
	return conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) == nil
}

func (s *Server) events(w http.ResponseWriter, r *http.Request, u store.User) error {
	ch, unsubscribe := s.live.subscribe(u.ID)
	defer unsubscribe()
	conn, err := upgrade.Upgrade(w, r, nil)
	if err != nil {
		return nil
	}
	defer conn.Close()
	watchPeer(conn)
	conn.SetReadLimit(1024)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.NextReader(); err != nil {
				return
			}
		}
	}()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return nil
		case <-r.Context().Done():
			return nil
		case <-ticker.C:
			if !s.ping(r, conn) {
				return nil
			}
		case ref, ok := <-ch:
			if !ok {
				return nil
			}
			if _, err = s.auth.Authenticate(r); err != nil {
				return nil
			}
			in, err := s.db.Event(r.Context(), u.ID, ref.thread, ref.turn, ref.seq)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil
			}
			// The admin may have changed visibility since the orchestrator emitted.
			projected := policy.Project(s.currentPolicy(), in)
			if len(projected.Events) == 0 {
				continue
			}
			conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if conn.WriteJSON(projected) != nil {
				return nil
			}
		}
	}
}

func (s *Server) vnc(w http.ResponseWriter, r *http.Request, u store.User) error {
	if !websocket.IsWebSocketUpgrade(r) {
		return control.ErrInvalidRequest
	}
	stream, release, err := s.sandbox.AcquireVNC(r.Context(), u.ID)
	if err != nil {
		return err
	}
	defer release()

	conn, err := upgrade.Upgrade(w, r, nil)
	if err != nil {
		stream.Close()
		return nil
	}

	watchPeer(conn)
	conn.SetReadLimit(16 << 20)
	// Closing both sockets unblocks either direction, even during a partial
	// RFB frame. Wait for both pumps before releasing the activity hold.
	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		buf := make([]byte, 32<<10)
		for {
			n, err := stream.Read(buf)
			if n > 0 {
				conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
				if conn.WriteMessage(websocket.BinaryMessage, buf[:n]) != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			kind, rd, err := conn.NextReader()
			if err != nil || kind != websocket.BinaryMessage {
				return
			}
			if _, err = io.Copy(stream, rd); err != nil {
				return
			}
		}
	}()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	pending := 2
	for {
		select {
		case <-done:
			pending--
		case <-r.Context().Done():
		case <-ticker.C:
			if s.ping(r, conn) {
				continue
			}
		}
		stream.Close()
		conn.Close()
		for range pending {
			<-done
		}
		return nil
	}
}
