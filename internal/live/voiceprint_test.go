package live

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/store"
)

type speakerPeer struct {
	*websocket.Conn
	commands chan speakerCommand
}

func serveSpeaker(t *testing.T, available bool) (string, <-chan speakerPeer) {
	t.Helper()
	peers := make(chan speakerPeer, 4)
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		up := websocket.Upgrader{}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		if r.Header.Get("X-ASR-Capabilities") != "1" {
			t.Error("missing ASR capability request")
			return
		}
		p := speakerPeer{c, make(chan speakerCommand, 16)}
		if err := c.WriteJSON(map[string]any{"type": "capabilities", "speaker_available": available}); err != nil {
			t.Error(err)
			return
		}
		peers <- p
		for {
			var cmd speakerCommand
			if c.ReadJSON(&cmd) != nil {
				return
			}
			p.commands <- cmd
		}
	})
	return addr, peers
}

func (p speakerPeer) expect(t *testing.T, kind string, vector []float32) {
	t.Helper()
	cmd := receive(t, p.commands)
	if cmd.Type != kind || !slices.Equal(cmd.Embedding, vector) ||
		kind == "set_speaker" && (cmd.Enabled == nil || *cmd.Enabled != (vector != nil)) {
		t.Fatalf("expected %s, received %s with %d dimensions", kind, cmd.Type, len(cmd.Embedding))
	}
}

func (p speakerPeer) enrolled(t *testing.T, vector []float32) {
	t.Helper()
	if err := p.WriteJSON(map[string]any{"type": "speaker_enrolled", "ok": vector != nil,
		"embedding": vector, "text": "private-calibration"}); err != nil {
		t.Fatal(err)
	}
}

// Inspect raw frames, including fields unknown to the frozen browser contract.
func readVoiceEvent(t *testing.T, c *websocket.Conn, kind string) contract.LiveServerEvent {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, raw, err := c.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"embedding", "0.1234567", "private-calibration", "speaker_enrolled"} {
			if bytes.Contains(raw, []byte(forbidden)) {
				t.Fatal("private speaker data reached the browser")
			}
		}
		var ev contract.LiveServerEvent
		if json.Unmarshal(raw, &ev) != nil || ev.Type == "error" {
			t.Fatal("invalid live event")
		}
		if ev.Type == kind {
			if kind == "notice" && !bytes.Contains(raw, []byte(`"done":false`)) {
				t.Fatal("notice must be non-terminal")
			}
			return ev
		}
		if ev.Type != "state" {
			t.Fatalf("unexpected %s while waiting for %s", ev.Type, kind)
		}
	}
}

func checkVoiceState(t *testing.T, c *websocket.Conn, available, enrolled, enabled, enrolling bool) {
	t.Helper()
	ev := readVoiceEvent(t, c, "voiceprint")
	if ev.VoiceprintAvailable == nil || *ev.VoiceprintAvailable != available ||
		ev.VoiceprintEnrolled == nil || *ev.VoiceprintEnrolled != enrolled ||
		ev.VoiceprintEnabled == nil || *ev.VoiceprintEnabled != enabled ||
		ev.VoiceprintEnrolling == nil || *ev.VoiceprintEnrolling != enrolling {
		raw, _ := json.Marshal(ev)
		t.Fatalf("unexpected voiceprint state %s", raw)
	}
}

func TestVoiceprintAccountLockAndActiveVision(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	account, err := db.CreateUser(ctx, "alice@example.org", "alice", []byte("hash"))
	if err != nil {
		t.Fatal(err)
	}
	asr, peers := serveSpeaker(t, true)
	entered, release := make(chan struct{}), make(chan struct{})
	model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		modelInput(t, r)
		select {
		case <-entered:
			t.Error("speaker control started another vision turn")
			return
		default:
			close(entered)
		}
		select {
		case <-release:
			tool(w, `{"action":"click","x":5,"y":6,"done":true}`)
		case <-r.Context().Done():
			t.Error("voiceprint control or rejected speech canceled vision")
		}
	})
	f := &fixture{
		desktopStub: &desktopStub{resets: make(chan int64, 8), actions: make(chan contract.DesktopAction, 8)},
		gatewayStub: &gatewayStub{issued: make(chan contract.LeaseRequest, 8), revoked: make(chan string, 8)},
		done:        make(chan struct{}, 2),
	}
	hub := NewHub(Config{ASRURL: asr, ProxyURL: model, Voiceprints: db})
	f.url = "ws" + strings.TrimPrefix(proxy(t, func(w http.ResponseWriter, r *http.Request) {
		up := websocket.Upgrader{}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		hub.Serve(r.Context(), c, f.desktopStub, User{ID: account.ID, Role: "user", Gateway: f.gatewayStub}, nil)
		f.done <- struct{}{}
	}), "http")

	vector := make([]float32, 512)
	vector[0] = 0.1234567
	checkStored := func(enrolled, enabled bool) {
		t.Helper()
		v, ok, err := db.GetVoiceprint(ctx, account.ID)
		if err != nil || ok != enrolled || v.Enabled != enabled || enrolled && !slices.Equal(v.Embedding, vector) {
			t.Fatalf("account lock enrolled=%t enabled=%t err=%v", ok, v.Enabled, err)
		}
	}
	t.Run("enroll", func(t *testing.T) {
		c := f.dial(t)
		p := receive(t, peers)
		checkVoiceState(t, c, true, false, false, false)
		send(t, c, "voiceprint_enroll", "")
		p.expect(t, "enroll_speaker", nil)
		checkVoiceState(t, c, true, false, false, true)
		writeEvent(t, c, contract.LiveClientEvent{Type: "audio_start", UtteranceID: "calibration"})
		p.expect(t, "start", nil)
		send(t, c, "audio_commit", "")
		p.expect(t, "commit", nil)
		p.enrolled(t, nil)
		p.expect(t, "set_speaker", nil)
		checkVoiceState(t, c, true, false, false, false)
		if ev := readVoiceEvent(t, c, "notice"); ev.Text != "说话太短，请自然说一句 3 秒左右的话" {
			t.Fatal(ev.Text)
		}
		checkStored(false, false)
		writeEvent(t, c, contract.LiveClientEvent{Type: "audio_start", Mode: "continuous", UtteranceID: "stream"})
		p.expect(t, "reset", nil)
		p.expect(t, "start", nil)
		send(t, c, "voiceprint_enroll", "")
		p.expect(t, "enroll_speaker", nil)
		checkVoiceState(t, c, true, false, false, true)
		p.enrolled(t, vector)
		p.expect(t, "set_speaker", vector)
		checkVoiceState(t, c, true, true, true, false)
		if ev := readVoiceEvent(t, c, "notice"); ev.Text != "已锁定你的声纹" {
			t.Fatal(ev.Text)
		}
		checkStored(true, true)
	})
	if t.Failed() {
		return
	}
	receive(t, f.resets) // Prior browser disconnected.
	c := f.dial(t)
	writeEvent(t, c, contract.LiveClientEvent{Type: "audio_start", Mode: "continuous", UtteranceID: "mic"})
	p := receive(t, peers)
	p.expect(t, "set_speaker", vector)
	p.expect(t, "start", nil)
	checkVoiceState(t, c, true, true, true, false)
	p.Close()
	checkVoiceState(t, c, false, true, true, false)
	p = receive(t, peers)
	p.expect(t, "set_speaker", vector)
	p.expect(t, "start", nil)
	checkVoiceState(t, c, true, true, true, false)

	send(t, c, "utterance", "打开文件")
	receive(t, entered)
	epoch := receive(t, f.resets)
	speechPeer{p.Conn, "mic"}.result(t, "", true)
	if ev := readVoiceEvent(t, c, "transcript"); ev.ControlEpoch != epoch || !ev.Empty || !ev.Final {
		t.Fatal("rejected speaker changed active execution")
	}
	for _, enabled := range []bool{false, true} {
		writeEvent(t, c, contract.LiveClientEvent{Type: "voiceprint_toggle", Enabled: &enabled})
		var want []float32
		if enabled {
			want = vector
		}
		p.expect(t, "set_speaker", want)
		checkVoiceState(t, c, true, true, enabled, false)
		checkStored(true, enabled)
	}
	send(t, c, "voiceprint_clear", "")
	p.expect(t, "set_speaker", nil)
	checkVoiceState(t, c, true, false, false, false)
	checkStored(false, false)
	close(release)
	if act := receive(t, f.actions); act.ControlEpoch != epoch || len(f.resets) != 0 {
		t.Fatal("vision did not finish on its original epoch")
	}
	readUntil(t, c, "idle")
}

func TestVoiceprintUnavailable(t *testing.T) {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	asr, peers := serveSpeaker(t, false)
	f := newFixture(t, Config{ASRURL: asr, Voiceprints: db}, "")
	c := f.dial(t)
	p := receive(t, peers)
	checkVoiceState(t, c, false, false, false, false)
	send(t, c, "voiceprint_enroll", "")
	send(t, c, "audio_start", "")
	p.expect(t, "start", nil)
}
