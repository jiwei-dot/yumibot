package live

import (
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/store"
)

func samplePCM(start, count int) []byte {
	pcm := make([]byte, count*2)
	for i := range count {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(start+i))
	}
	return pcm
}

func TestPCMWindowBoundAndOwnership(t *testing.T) {
	var ring pcmRing
	frame := samplePCM(0, 641)
	if n := testing.AllocsPerRun(10000, func() { ring.append(frame) }); n != 0 {
		t.Fatalf("ring allocated %v times per frame", n)
	}
	if len(ring.data) != 80000 || ring.end-ring.first != gateSamples {
		t.Fatalf("ring retained [%d,%d)", ring.first, ring.end)
	}
	big := samplePCM(0, gateSamples+37)
	ring.append(big)
	pcm, ok := ring.slice(ring.first, ring.end)
	if !ok || !bytes.Equal(pcm, big[74:]) {
		t.Fatal("oversized append lost the retained window")
	}
	for _, interval := range [][2]uint64{{ring.first - 1, ring.end}, {ring.first, ring.end + 1}, {ring.end, ring.first}} {
		if _, ok := ring.slice(interval[0], interval[1]); ok {
			t.Fatal("returned an invalid range", interval)
		}
	}
	ring.append(make([]byte, len(big)))
	if !bytes.Equal(pcm, big[74:]) {
		t.Fatal("ring overwrote an emitted audio slice")
	}
}

type gateFixture struct {
	*websocket.Conn
	in     chan input
	out    chan gatedInput
	events chan contract.LiveServerEvent
	db     *store.Store
	uid    string
}

func runGate(t *testing.T, locked, available, supported bool) *gateFixture {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	account, err := db.CreateUser(ctx, "gate@example.org", "gate", []byte("hash"))
	if err != nil {
		t.Fatal(err)
	}
	vector := make([]float32, 512)
	vector[0] = 1
	if locked {
		if err := db.SaveVoiceprint(ctx, account.ID, vector, true); err != nil {
			t.Fatal(err)
		}
	}
	peers := make(chan *websocket.Conn, 4)
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		up := websocket.Upgrader{}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		if r.Header.Get("X-ASR-Capabilities") != "1" {
			t.Error("missing capabilities header")
		}
		if err := c.WriteJSON(map[string]any{"type": "capabilities", "gate_v1": supported, "speaker_available": available}); err != nil {
			t.Error(err)
		}
		peers <- c
		<-ctx.Done()
		c.Close()
	})
	f := &gateFixture{in: make(chan input, 4), out: make(chan gatedInput, 64), events: make(chan contract.LiveServerEvent, 64), db: db, uid: account.ID}
	s := &session{user: User{ID: account.ID}, cfg: Config{ASRURL: addr, Voiceprints: db}, cancel: cancel, out: f.events}
	s.workers.Go(func() { newSpeechGate(s).Run(ctx, f.in, f.out) })
	t.Cleanup(func() { cancel(); s.workers.Wait() })
	f.Conn = receive(t, peers)
	_ = f.SetReadDeadline(time.Now().Add(5 * time.Second))
	if supported {
		f.voice(t, available, locked, locked, false)
		if locked {
			cmd := f.command(t, "set_speaker")
			if cmd.Enabled == nil || !*cmd.Enabled || !slices.Equal(cmd.Embedding, vector) {
				t.Fatal("lock not restored before start")
			}
		}
	}
	return f
}

func (f *gateFixture) command(t *testing.T, kind string) speakerCommand {
	t.Helper()
	var cmd speakerCommand
	if err := f.ReadJSON(&cmd); err != nil || cmd.Type != kind {
		t.Fatalf("expected %s, got %s (%v)", kind, cmd.Type, err)
	}
	return cmd
}

func (f *gateFixture) voice(t *testing.T, available, enrolled, enabled, enrolling bool) {
	t.Helper()
	for {
		ev := receive(t, f.events)
		if ev.Type == "voiceprint" {
			if *ev.VoiceprintAvailable != available || *ev.VoiceprintEnrolled != enrolled ||
				*ev.VoiceprintEnabled != enabled || *ev.VoiceprintEnrolling != enrolling {
				t.Fatalf("unexpected account state %+v", ev)
			}
			return
		}
	}
}

func (f *gateFixture) control(t *testing.T, ev contract.LiveClientEvent) {
	t.Helper()
	f.in <- input{event: ev}
	got := receive(t, f.out)
	if got.Kind != gatedControl || got.Event != ev || got.PCM != nil || got.Speaker != nil {
		t.Fatalf("expected control %s, got %s %s", ev.Type, got.Kind, got.Event.Type)
	}
}

func (f *gateFixture) start(t *testing.T) {
	t.Helper()
	f.control(t, contract.LiveClientEvent{Type: "audio_start", UtteranceID: "mic", Mode: "continuous"})
	var start struct {
		contract.LiveClientEvent
		Gate bool
	}
	if err := f.ReadJSON(&start); err != nil || start.Type != "start" || !start.Gate ||
		start.UtteranceID != "mic" || start.SampleRate != 16000 || start.Mode != "continuous" {
		t.Fatalf("invalid gate start %+v (%v)", start, err)
	}
}

func (f *gateFixture) audio(t *testing.T, pcm []byte) {
	t.Helper()
	f.in <- input{pcm: pcm}
	kind, raw, err := f.ReadMessage()
	if err != nil || kind != websocket.BinaryMessage || !bytes.Equal(raw, pcm) {
		t.Fatalf("bad loopback audio (%v)", err)
	}
}

func (f *gateFixture) gate(t *testing.T, state string, id, start, end int) {
	t.Helper()
	if err := f.WriteJSON(map[string]any{"type": "speech_gate", "utterance_id": "mic", "state": state, "segment_id": id,
		"start_sample": start, "through_sample": end, "end_sample": end}); err != nil {
		t.Fatal(err)
	}
}

func (f *gateFixture) want(t *testing.T, kind gatedKind, segment uint64) gatedInput {
	t.Helper()
	ev := receive(t, f.out)
	if ev.Kind != kind || ev.SegmentID != segment || ev.UtteranceID != "mic" || (ev.PCM != nil) != (kind == gatedAudio) {
		t.Fatalf("want %s %d, got %s %d (%d bytes)", kind, segment, ev.Kind, ev.SegmentID, len(ev.PCM))
	}
	return ev
}

func TestSpeechGateSilenceStrangerAndVerifiedPCM(t *testing.T) {
	f := runGate(t, true, true, true)
	f.start(t)
	silence := make([]byte, 32000)
	for range 60 {
		f.audio(t, silence)
	}
	f.control(t, contract.LiveClientEvent{Type: "utterance", Text: "typed"})
	const base = 60 * 16000
	f.audio(t, samplePCM(base, 25600))
	f.gate(t, "candidate", 1, base, 0)
	f.gate(t, "rejected", 1, 0, 0)
	f.gate(t, "open", 1, base, base+12800) // late approval cannot resurrect a rejection
	f.want(t, gatedCandidate, 1)
	f.want(t, gatedReject, 1)

	// Opening crosses the physical end of the ring after 200 ms of pre-roll.
	const onset = base + 32000
	const first = onset - 3200
	f.audio(t, samplePCM(base+25600, 19200))
	f.gate(t, "candidate", 2, first, 0)
	f.gate(t, "open", 2, first, onset+12800)
	f.want(t, gatedCandidate, 2)
	f.want(t, gatedOpen, 2)
	pcm := f.want(t, gatedAudio, 2).PCM
	if !bytes.Equal(pcm, samplePCM(first, 16000)) {
		t.Fatal("lost or duplicated pre-roll and initial speech")
	}
	f.audio(t, samplePCM(onset+12800, 2001))
	f.gate(t, "advance", 2, 0, onset+14400)
	f.gate(t, "advance", 2, 0, onset+14400)
	f.gate(t, "closed", 2, 0, onset+14801)
	pcm = append(pcm, f.want(t, gatedAudio, 2).PCM...)
	pcm = append(pcm, f.want(t, gatedAudio, 2).PCM...)
	if end := f.want(t, gatedClose, 2).EndSample; end != onset+14801 || !bytes.Equal(pcm, samplePCM(first, 18001)) {
		t.Fatalf("incorrect segment end %d or PCM length %d", end, len(pcm))
	}
	for _, kind := range []string{"confirm", "interrupt", "audio_commit", "audio_stop", "reset"} {
		f.control(t, contract.LiveClientEvent{Type: kind})
	}
	f.command(t, "commit")
	f.command(t, "reset")
}

func TestSpeechGateEnrollmentIsolationAndAccountControls(t *testing.T) {
	f := runGate(t, false, true, true)
	f.start(t)
	f.control(t, contract.LiveClientEvent{Type: "speaker_enroll_start"})
	cmd := f.command(t, "enroll_speaker")
	f.voice(t, true, false, false, true)
	f.audio(t, samplePCM(0, 24000))
	f.gate(t, "candidate", 1, 0, 0)
	f.gate(t, "open", 1, 0, 24000)
	vector := make([]float32, 512)
	vector[1] = 1
	speakerPeer{Conn: f.Conn}.enrolled(t, cmd, vector)
	f.voice(t, true, true, true, false)
	if !slices.Equal(f.command(t, "set_speaker").Embedding, vector) {
		t.Fatal("missing newly enrolled speaker")
	}
	stored, ok, err := f.db.GetVoiceprint(t.Context(), f.uid)
	if err != nil || !ok || !stored.Enabled || !slices.Equal(stored.Embedding, vector) {
		t.Fatal("missing account enrollment", err)
	}
	f.audio(t, samplePCM(24000, 2048))
	f.gate(t, "candidate", 2, 22000, 0)
	f.gate(t, "open", 2, 22000, 25000) // overlaps calibration, including after save
	f.gate(t, "candidate", 3, 24000, 0)
	f.gate(t, "rejected", 3, 0, 0)
	f.want(t, gatedCandidate, 3)
	f.want(t, gatedReject, 3)

	f.control(t, contract.LiveClientEvent{Type: "voiceprint_enroll"})
	f.command(t, "enroll_speaker")
	f.voice(t, true, true, true, true)
	f.control(t, contract.LiveClientEvent{Type: "speaker_enroll_cancel"})
	f.command(t, "cancel_enroll")
	f.command(t, "set_speaker")
	f.voice(t, true, true, true, false)
	for _, enabled := range []bool{false, true} {
		f.control(t, contract.LiveClientEvent{Type: "speaker_set_enabled", Enabled: &enabled})
		if cmd := f.command(t, "set_speaker"); *cmd.Enabled != enabled {
			t.Fatal("wrong lock setting")
		}
		f.voice(t, true, true, enabled, false)
	}
	f.control(t, contract.LiveClientEvent{Type: "speaker_clear"})
	f.command(t, "set_speaker")
	f.voice(t, true, false, false, false)
}

func TestSpeechGateUnavailableAndDisconnect(t *testing.T) {
	f := runGate(t, true, false, true)
	f.start(t)
	f.audio(t, samplePCM(0, 16000))
	f.gate(t, "candidate", 1, 0, 0)
	f.gate(t, "open", 1, 0, 16000)
	f.want(t, gatedCandidate, 1)
	f.want(t, gatedReject, 1)
	f.gate(t, "candidate", 2, 8000, 0)
	f.want(t, gatedCandidate, 2)
	f.Close()
	f.want(t, gatedReject, 2)
	f.voice(t, false, true, true, false)
	f.in <- input{pcm: samplePCM(16000, 16000)}
	f.control(t, contract.LiveClientEvent{Type: "interrupt"})
}

func TestSpeechGateLegacyServerFailsClosed(t *testing.T) {
	f := runGate(t, false, true, false)
	for {
		ev := receive(t, f.events)
		if ev.ASRAvailable != nil && !*ev.ASRAvailable {
			break
		}
	}
	f.control(t, contract.LiveClientEvent{Type: "utterance", Text: "still available"})
	if _, _, err := f.ReadMessage(); err == nil {
		t.Fatal("sent audio or controls to legacy service")
	}
}

func TestSpeechGateExpiredAndStaleApprovals(t *testing.T) {
	f := runGate(t, false, false, true)
	f.start(t)
	f.audio(t, samplePCM(0, 8000))
	f.gate(t, "candidate", 1, 0, 0)
	f.want(t, gatedCandidate, 1)
	f.audio(t, samplePCM(8000, 32000))
	f.audio(t, samplePCM(40000, 8000))
	f.gate(t, "open", 1, 0, 12800)
	f.want(t, gatedReject, 1)
	if err := f.WriteJSON(map[string]any{"type": "speech_gate", "utterance_id": "old", "state": "candidate", "segment_id": 3, "start_sample": 40000}); err != nil {
		t.Fatal(err)
	}
	f.gate(t, "candidate", 2, 41000, 0)
	f.gate(t, "open", 2, 41000, 42000)
	f.want(t, gatedCandidate, 2)
	f.want(t, gatedOpen, 2)
	if !bytes.Equal(f.want(t, gatedAudio, 2).PCM, samplePCM(41000, 1000)) {
		t.Fatal("wrong audio after overrun")
	}
	f.gate(t, "advance", 2, 0, 49000)
	f.want(t, gatedReject, 2)
}

func TestSpeechGatePolicyChangeInvalidatesPendingPCM(t *testing.T) {
	f := runGate(t, true, true, true)
	f.start(t)
	f.control(t, contract.LiveClientEvent{Type: "voiceprint_toggle", Enabled: new(false)})
	f.command(t, "set_speaker")
	f.audio(t, samplePCM(0, 12000))
	f.control(t, contract.LiveClientEvent{Type: "voiceprint_toggle", Enabled: new(true)})
	f.command(t, "set_speaker")
	f.audio(t, samplePCM(12000, 16000))
	// Both events from the previously unlocked policy arrived after re-locking.
	f.gate(t, "candidate", 1, 0, 0)
	f.gate(t, "open", 1, 0, 12000)
	f.gate(t, "candidate", 2, 12000, 0)
	f.gate(t, "rejected", 2, 0, 0)
	f.want(t, gatedCandidate, 2)
	f.want(t, gatedReject, 2)
}

func TestSpeechGateNoServiceStillHandlesControls(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	s := &session{cfg: Config{ASRURL: "off"}, cancel: cancel, out: make(chan contract.LiveServerEvent, 8)}
	in, out := make(chan input, 4), make(chan gatedInput)
	s.workers.Go(func() { newSpeechGate(s).Run(ctx, in, out) })
	t.Cleanup(func() { cancel(); s.workers.Wait() })
	if state := receive(t, s.out); state.ASRAvailable == nil || *state.ASRAvailable {
		t.Fatal("missing explicit ASR outage")
	}
	in <- input{event: contract.LiveClientEvent{Type: "audio_start"}}
	in <- input{pcm: samplePCM(0, 16000)}
	in <- input{event: contract.LiveClientEvent{Type: "interrupt"}}
	close(in)
	for _, kind := range []string{"audio_start", "interrupt"} {
		if ev := receive(t, out); ev.Kind != gatedControl || ev.Event.Type != kind {
			t.Fatalf("expected %s, got %s", kind, ev.Kind)
		}
	}
	if ev, ok := <-out; ok {
		t.Fatalf("unexpected frame after shutdown %s", ev.Kind)
	}
}
