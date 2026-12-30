package live

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/store"
)

// Embeddings exist only on the loopback link and in the account store.
// Only explicitly reconstructed transcripts cross the browser boundary.
type asrResult struct {
	contract.LiveServerEvent
	GateV1           bool      `json:"gate_v1"`
	SegmentID        uint64    `json:"segment_id"`
	StartSample      uint64    `json:"start_sample"`
	ThroughSample    uint64    `json:"through_sample"`
	EndSample        uint64    `json:"end_sample"`
	EnrollmentID     uint64    `json:"enrollment_id,omitempty"`
	SpeakerAvailable bool      `json:"speaker_available"`
	OK               bool      `json:"ok"`
	Embedding        []float32 `json:"embedding"`
}

type speakerCommand struct {
	EnrollmentID uint64    `json:"enrollment_id,omitempty"`
	Type         string    `json:"type"`
	Enabled      *bool     `json:"enabled,omitempty"`
	Embedding    []float32 `json:"embedding,omitempty"`
}

type asrClient struct {
	gate    bool
	audio   chan input
	results chan asrResult
	cancel  context.CancelFunc
}

const asrPingInterval = 5 * time.Second

// Queue the first recording while dialing. A slow handshake must never
// delay an interrupt on the browser socket.
func connectASR(parent context.Context, addr string, workers *sync.WaitGroup, gate bool) *asrClient {
	switch strings.ToLower(addr) {
	case "", "off", "disabled", "false", "0":
		return nil
	}
	if !strings.Contains(addr, "://") {
		addr = "ws://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || u.Host == "" {
		return nil
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/ws/asr"
	}
	ctx, cancel := context.WithCancel(parent)
	a := &asrClient{gate: gate, audio: make(chan input, 256), results: make(chan asrResult), cancel: cancel}
	workers.Go(func() {
		defer close(a.results)
		defer cancel()
		dialer := websocket.Dialer{HandshakeTimeout: 1500 * time.Millisecond}
		conn, _, err := dialer.DialContext(ctx, u.String(), http.Header{"X-Asr-Capabilities": {"1"}})
		if err != nil {
			if ctx.Err() == nil {
				log.Print("live asr disconnect reason=dial_failed")
			}
			return
		}
		defer conn.Close()
		conn.SetReadLimit(32 << 10)
		// Never send gated PCM to a legacy transcriber. Keep the writer
		// parked until the loopback service has advertised the protocol.
		if gate {
			var caps asrResult
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			if conn.ReadJSON(&caps) != nil || caps.Type != "capabilities" || !caps.GateV1 {
				return
			}
			select {
			case a.results <- caps:
			case <-ctx.Done():
				return
			}
		}
		// A pong after start associates legacy untagged transcripts with
		// their stream. A commit pong does not guarantee a final result.
		starts := make(chan string, cap(a.audio))
		workers.Go(func() { a.write(ctx, conn, starts) })
		a.read(ctx, conn, starts)
	})
	return a
}

func (a *asrClient) write(ctx context.Context, conn *websocket.Conn, starts chan<- string) {
	defer conn.Close()
	ping := time.NewTicker(asrPingInterval)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)) != nil {
				return
			}
		case msg := <-a.audio:
			_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
			if msg.pcm != nil {
				if conn.WriteMessage(websocket.BinaryMessage, msg.pcm) != nil {
					return
				}
				continue
			}
			if msg.speaker != nil {
				if conn.WriteJSON(msg.speaker) != nil {
					return
				}
				continue
			}
			var payload any = msg.event
			if a.gate && msg.event.Type == "start" {
				payload = struct {
					contract.LiveClientEvent
					Gate bool `json:"gate"`
				}{msg.event, true}
			}
			if conn.WriteJSON(payload) != nil {
				return
			}
			kind := msg.event.Type
			if kind == "start" && !a.gate {
				select {
				case starts <- msg.event.UtteranceID:
				default:
					log.Print("live asr disconnect reason=start_queue_full")
					return
				}
				if conn.WriteMessage(websocket.PingMessage, []byte(kind)) != nil {
					return
				}
			}
		}
	}
}

func (a *asrClient) read(ctx context.Context, conn *websocket.Conn, starts <-chan string) {
	deliver := func(ev asrResult) error {
		select {
		case a.results <- ev:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var current string
	renew := func() error { return conn.SetReadDeadline(time.Now().Add(3 * asrPingInterval)) }
	if renew() != nil {
		return
	}
	conn.SetPongHandler(func(marker string) error {
		if marker == "start" {
			select {
			case current = <-starts:
			default:
			}
		}
		return renew()
	})
	available := true
	if deliver(asrResult{LiveServerEvent: contract.LiveServerEvent{Type: "state", ASRAvailable: &available}}) != nil {
		return
	}
	for {
		var ev asrResult
		if conn.ReadJSON(&ev) != nil {
			if ctx.Err() == nil {
				log.Print("live asr disconnect reason=read_closed")
			}
			return
		}
		if ev.Type == "capabilities" || ev.Type == "speaker_enrolled" || a.gate && ev.Type == "speech_gate" {
			if deliver(ev) != nil {
				return
			}
			continue
		}
		if a.gate || ev.Type != "transcript" {
			continue
		}
		if ev.UtteranceID == "" {
			ev.UtteranceID = current
		}
		transcript := contract.LiveServerEvent{
			Type: "transcript", UtteranceID: ev.UtteranceID, Text: ev.Text, Final: ev.Final, Empty: ev.Empty,
		}
		if deliver(asrResult{LiveServerEvent: transcript}) != nil {
			return
		}
	}
}

// Drop the ASR connection on overload, never delay the browser's stop command.
func (a *asrClient) send(msg input) {
	select {
	case a.audio <- msg:
	default:
		log.Print("live asr disconnect reason=audio_queue_full")
		a.cancel()
	}
}

// The input loop owns all listening state. Only a non-empty final is
// eligible for arbitration with the current desktop turn.
type listener struct {
	*session
	gateMode         bool
	client           *asrClient
	results          <-chan asrResult
	voiceprint       store.Voiceprint
	speakerAvailable bool
	capabilityWait   <-chan time.Time
	enrolling        bool
	enrollmentID     uint64
	loadFailed       bool
	retry, finalWait <-chan time.Time
	backoff          time.Duration
	modeProbe        bool
	stream           contract.LiveClientEvent
	recording        bool
	stateName        string
}

func (l *listener) state(name string, available *bool) {
	if name == "speech" && name == l.stateName && available == nil {
		return
	}
	l.stateName = name
	l.emit(l.epoch.Load(), contract.LiveServerEvent{Type: "state", ListenState: name, ASRAvailable: available})
}

func (l *listener) connect(ctx context.Context) {
	l.retry = nil
	if db := l.cfg.Voiceprints; db != nil {
		loadCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		v, enrolled, err := db.GetVoiceprint(loadCtx, l.user.ID)
		cancel()
		if !enrolled || err != nil {
			v = store.Voiceprint{}
		}
		l.voiceprint, l.loadFailed = v, err != nil
	}
	l.client = connectASR(ctx, l.cfg.ASRURL, &l.workers, l.gateMode)
	if l.client == nil {
		l.recording = false
		l.state("unavailable", new(false))
		l.voiceprintState()
		return
	}
	l.results = l.client.results
	// Restore the saved lock before even the first queued start/PCM.
	if l.voiceprint.Enabled {
		l.setSpeaker()
	}
	if l.recording {
		l.client.send(input{event: l.stream})
	}
}

func (l *listener) reset() {
	if l.client != nil && (l.stream.UtteranceID != "" || l.enrolling) {
		l.client.send(input{event: contract.LiveClientEvent{Type: "reset", UtteranceID: l.stream.UtteranceID}})
	}
	if l.enrolling {
		l.enrolling = false
		l.voiceprintState()
	}
	l.stream = contract.LiveClientEvent{}
	l.recording, l.finalWait = false, nil
}

func (l *listener) start(ctx context.Context, ev contract.LiveClientEvent) {
	// Enrollment may be armed before the browser opens its microphone.
	// A start already discards the old audio and preserves that request.
	if !l.enrolling {
		l.reset()
	}
	mode := "single"
	if ev.Mode == "continuous" || ev.UtteranceID == "" {
		mode = "continuous"
	}
	if ev.UtteranceID == "" {
		ev.UtteranceID = uuid.NewString()
	}
	if ev.SampleRate < 8000 || ev.SampleRate > 48000 {
		ev.SampleRate = 16000
	}
	l.stream = contract.LiveClientEvent{Type: "start", Mode: mode, SampleRate: ev.SampleRate, UtteranceID: ev.UtteranceID}
	l.recording, l.audioStart, l.audioFrames, l.finalWait = true, time.Now(), 0, nil
	if l.client == nil {
		l.connect(ctx)
	} else {
		l.client.send(input{event: l.stream})
	}
	if l.recording {
		l.state("listening", nil)
	}
}

func (l *listener) commit() {
	if !l.recording || l.client == nil || l.finalWait != nil {
		return
	}
	l.client.send(input{event: contract.LiveClientEvent{Type: "commit", UtteranceID: l.stream.UtteranceID}})
	if l.stream.Mode == "single" {
		l.finalWait = time.After(2500 * time.Millisecond)
	}
	l.state("decoding", nil)
}

func (l *listener) empty() {
	l.emit(l.epoch.Load(), contract.LiveServerEvent{Type: "transcript", UtteranceID: l.stream.UtteranceID, Final: true, Empty: true})
	UtteranceMetrics{Source: "asr", AudioFrames: l.audioFrames}.record(l.audioStart, "empty")
}

func (l *listener) disconnected() {
	l.client, l.results, l.finalWait = nil, nil, nil
	l.speakerAvailable, l.enrolling, l.capabilityWait = false, false, nil
	l.voiceprintState()
	if l.recording && l.stream.Mode == "single" {
		if !l.gateMode {
			l.empty()
		}
		l.reset()
	}
	// Even a failed initial dial closes results. Recording changes must
	// never disarm recovery of the session's ASR connection.
	l.backoff = min(10*time.Second, max(time.Second, 2*l.backoff))
	l.retry = time.After(l.backoff)
	l.state("unavailable", new(false))
}

func (l *listener) voiceprintState() {
	if l.cfg.Voiceprints == nil {
		return
	}
	l.emit(l.epoch.Load(), contract.LiveServerEvent{
		Type: "voiceprint", VoiceprintAvailable: new(l.speakerAvailable && !l.loadFailed),
		VoiceprintEnrolled: new(len(l.voiceprint.Embedding) != 0),
		VoiceprintEnabled:  new(l.voiceprint.Enabled), VoiceprintEnrolling: new(l.enrolling),
	})
}

func (l *listener) setSpeaker() {
	if l.client == nil {
		return
	}
	// Omit threshold so the ASR service owns calibration.
	cmd := &speakerCommand{Type: "set_speaker", Enabled: new(l.voiceprint.Enabled)}
	if l.voiceprint.Enabled {
		cmd.Embedding = l.voiceprint.Embedding
	}
	l.client.send(input{speaker: cmd})
}

func (l *listener) armEnrollment() {
	// A canceled final may still be running when a new attempt starts.
	l.enrollmentID++
	l.enrolling = true
	l.client.send(input{speaker: &speakerCommand{Type: "enroll_speaker", EnrollmentID: l.enrollmentID}})
}

func (l *listener) voiceprintControl(ctx context.Context, ev contract.LiveClientEvent) {
	db := l.cfg.Voiceprints
	if db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	var err error
	switch ev.Type {
	case "voiceprint_enroll":
		if !l.speakerAvailable || l.enrolling || l.loadFailed || l.finalWait != nil {
			return
		}
		l.armEnrollment()
		l.voiceprintState()
		return
	case "voiceprint_toggle":
		if ev.Enabled != nil && !*ev.Enabled && l.enrolling {
			l.enrolling, l.finalWait = false, nil
			if l.client != nil {
				l.client.send(input{speaker: &speakerCommand{Type: "cancel_enroll"}})
			}
			l.setSpeaker()
			l.voiceprintState()
			return
		}
		if ev.Enabled == nil || len(l.voiceprint.Embedding) == 0 || *ev.Enabled && !l.speakerAvailable {
			return
		}
		err = db.SetVoiceprintEnabled(ctx, l.user.ID, *ev.Enabled)
		if err == nil {
			l.voiceprint.Enabled = *ev.Enabled
		}
	case "voiceprint_clear":
		err = db.DeleteVoiceprint(ctx, l.user.ID)
		if err == nil {
			l.voiceprint, l.loadFailed = store.Voiceprint{}, false
		}
	}
	if err == nil {
		l.enrolling = false
		l.setSpeaker()
	} else {
		l.notice(l.epoch.Load(), "声纹设置未保存，请重试", 0, 0, false)
	}
	l.voiceprintState()
}

func (l *listener) speakerResult(ctx context.Context, result asrResult) {
	if l.cfg.Voiceprints == nil {
		return
	}
	if result.Type == "capabilities" {
		l.speakerAvailable, l.capabilityWait = result.SpeakerAvailable, nil
		l.voiceprintState()
		return
	}
	if !l.enrolling || result.EnrollmentID != 0 && result.EnrollmentID != l.enrollmentID {
		return // unsolicited or canceled enrollment
	}
	message := "没听清，请完整朗读「你好小鱼，帮我打开今天的浏览器」"
	if !result.OK {
		// The ASR worker gates PCM until we explicitly re-arm or restore the lock.
		l.armEnrollment()
	} else {
		l.enrolling = false
		ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		if err := l.cfg.Voiceprints.SaveVoiceprint(ctx, l.user.ID, result.Embedding, true); err != nil {
			message = "声纹未保存，请重试"
		} else {
			l.voiceprint = store.Voiceprint{Embedding: result.Embedding, Enabled: true}
			message = "已记住你的声音，以后只听你的指令"
		}
		l.setSpeaker()
	}
	l.voiceprintState()
	l.notice(l.epoch.Load(), message, 0, 0, false)
	l.finalWait = nil
	if l.recording {
		if l.stream.Mode == "single" {
			l.recording = false
			l.state("off", nil)
		} else {
			l.audioStart, l.audioFrames = time.Now(), 0
			l.state("listening", nil)
		}
	}
}
