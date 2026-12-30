package live

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

func TestCodexCapabilities(t *testing.T) {
	h := NewHub(Config{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &codexWake{session: &session{}, ctx: ctx, attached: make(chan *websocket.Conn, 1), spec: contract.LiveCodexSpec{ProxyLease: "proxy", MCPToken: "desktop"}, expires: time.Now().Add(time.Minute)}
	h.capabilities.Store(sha256.Sum256([]byte("desktop")), c)
	h.tickets.Store("once", c)
	expired := &codexWake{ctx: ctx, spec: c.spec, expires: time.Now().Add(-time.Second)}
	h.tickets.Store("expired", expired)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws/{ticket}", h.HandleCodexRealtime)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	var accepted atomic.Int32
	dial := func(ticket string) {
		conn, r, err := new(websocket.Dialer).Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/"+ticket, http.Header{"Authorization": {"Bearer proxy"}})
		if err == nil {
			accepted.Add(1)
			conn.Close()
			return
		}
		if r == nil || r.StatusCode != 401 {
			t.Error("unexpected handshake failure")
		}
	}
	dial("expired")
	if accepted.Load() != 0 {
		t.Fatal("expired ticket accepted")
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { dial("once") })
	}
	wg.Wait()
	if accepted.Load() != 1 {
		t.Fatal("ticket was not atomic")
	}
	receive(t, c.attached).Close()
	request := func(headers []string, want int) {
		r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		r.Header["Authorization"] = headers
		w := httptest.NewRecorder()
		h.HandleDesktopMCP(w, r)
		if w.Code != want {
			t.Fatalf("MCP status %d, want %d", w.Code, want)
		}
	}
	request([]string{"Bearer desktop", "Bearer desktop"}, 401)
	request([]string{"Bearer proxy"}, 401)
	request([]string{"Bearer desktop"}, 200)
	cancel()
	request([]string{"Bearer desktop"}, 401)
}

func TestCodexDelayedPlayback(t *testing.T) {
	s := &session{out: make(chan contract.LiveServerEvent, 10)}
	s.playback.Store(1)
	r := &codexRelay{codexWake: &codexWake{session: s}, generation: 1}
	r.observe(relayFrame{Type: "response.created"})
	r.observe(relayFrame{Type: "response.output_audio.delta"})
	r.observe(relayFrame{Type: "response.done"})
	if len(s.out) != 0 {
		t.Fatal("completion overtook C2 audio")
	}
	var audio codexRPC
	audio.Method = "thread/realtime/outputAudio/delta"
	audio.Params.Audio.Data = "ZAA="
	s.playback.Store(2)
	r.generation = 2
	r.notification(audio)
	if len(s.out) != 0 {
		t.Fatal("stale C2 audio or completion leaked")
	}
	r.observe(relayFrame{Type: "response.created"})
	r.observe(relayFrame{Type: "response.output_audio.delta"})
	s.ducked.Store(true)
	r.notification(audio)
	receive(t, s.out)
	if ev := receive(t, s.out); ev.AudioPCM16B64 != "FAA=" || ev.Generation != 2 {
		t.Fatal("pending speaker check did not duck audio")
	}
	s.ducked.Store(false)
	r.observe(relayFrame{Type: "response.output_audio.delta"})
	r.notification(audio)
	if ev := receive(t, s.out); ev.AudioPCM16B64 != "ZAA=" {
		t.Fatal("rejection did not restore playback")
	}
}
