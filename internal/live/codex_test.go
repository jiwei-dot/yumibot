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

func TestCodexInterleavedFinals(t *testing.T) {
	s := &session{out: make(chan contract.LiveServerEvent, 16)}
	s.playback.Store(7)
	r := &codexRelay{codexWake: &codexWake{session: s}, generation: 7, utterance: "first"}
	observe := func(types ...string) {
		t.Helper()
		for _, typ := range types {
			if !r.observe(relayFrame{Type: typ}) {
				t.Fatalf("rejected %s", typ)
			}
		}
	}
	send := func(kind, role, text string) {
		t.Helper()
		rpc := codexRPC{Method: "thread/realtime/" + kind}
		rpc.Params.Role = role
		switch kind {
		case "outputAudio/delta":
			rpc.Params.Audio.Data, rpc.Params.Audio.SampleRate = text, 24000
		case "transcript/done":
			rpc.Params.Text = text
		case "transcript/delta":
			rpc.Params.Delta = text
		}
		if !r.notification(rpc) {
			t.Fatalf("rejected %s", kind)
		}
	}
	want := func(kind string) contract.LiveServerEvent {
		t.Helper()
		ev := receive(t, s.out)
		if ev.Type != kind || ev.Generation != 7 {
			t.Fatalf("expected %s from generation 7, got %s from %d", kind, ev.Type, ev.Generation)
		}
		return ev
	}

	observe("response.created", "conversation.item.input_audio_transcription.completed",
		"response.output_audio_transcript.delta", "response.output_audio.delta",
		"response.output_audio_transcript.done", "response.output_audio.delta", "response.done")
	send("outputAudio/delta", "", "YWE=")
	send("outputAudio/delta", "", "YmI=")
	if want("state").State != contract.LiveSpeaking {
		t.Fatal("missing speaking state")
	}
	for _, chunk := range []string{"YWE=", "YmI="} {
		if ev := want("audio"); ev.AudioPCM16B64 != chunk || ev.SampleRate != 24000 {
			t.Fatal("lost audio while waiting for transcripts")
		}
	}
	if !want("audio").Done || want("state").State != contract.LiveIdle || len(s.out) != 0 {
		t.Fatal("audio completion depends on transcript delivery")
	}
	// A handoff can create a second response within one playback generation.
	r.utterance = "second"
	observe("response.created", "response.output_audio_transcript.delta")
	send("transcript/done", "user", "hello")
	if ev := want("transcript"); !ev.Final || ev.Text != "hello" || ev.UtteranceID != "first" {
		t.Fatal("late user transcript lost its source")
	}
	send("transcript/done", "assistant", "first answer")
	if ev := want("notice"); !ev.Done || ev.Text != "first answer" {
		t.Fatal("lost the delayed final")
	}
	send("transcript/delta", "assistant", "first")
	send("transcript/delta", "assistant", "second answer")
	observe("response.done")
	if want("state").State != contract.LiveIdle || want("notice").Text != "second answer" || len(s.out) != 0 {
		t.Fatal("late deltas leaked into the next response")
	}
}

func TestCodexPendingCreateSuperseded(t *testing.T) {
	s := &session{out: make(chan contract.LiveServerEvent, 4)}
	s.playback.Store(1)
	r := &codexRelay{codexWake: &codexWake{session: s}, generation: 1, responding: true, backgroundCall: "tool"}
	r.observe(relayFrame{Type: "response.created"})
	// A matching tool output authorizes just one create. A duplicate
	// request while the response is active must not consume a second turn.
	r.finalReady = true
	for range 2 {
		if !r.forward(relayFrame{Type: "response.create"}) || !r.pendingCreate || r.finalReady {
			t.Fatal("early create was not coalesced")
		}
	}
	r.responding = false
	if !r.accept(codexInput{gatedInput: gatedInput{Kind: gatedOpen}, generation: 2}) || r.pendingCreate || r.backgroundCall != "" {
		t.Fatal("barge-in retained the prior tool result")
	}
}
