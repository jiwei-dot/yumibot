package live

import (
	"context"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

type asrClient struct {
	audio       chan input
	transcripts chan contract.LiveServerEvent
	cancel      context.CancelFunc
}

const asrPingInterval = 5 * time.Second

// Queue the first recording while dialing. A slow handshake must never
// delay an interrupt on the browser socket.
func connectASR(parent context.Context, addr string, workers *sync.WaitGroup) *asrClient {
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
	a := &asrClient{audio: make(chan input, 256), transcripts: make(chan contract.LiveServerEvent), cancel: cancel}
	workers.Go(func() {
		defer close(a.transcripts)
		defer cancel()
		dialer := websocket.Dialer{HandshakeTimeout: 1500 * time.Millisecond}
		conn, _, err := dialer.DialContext(ctx, u.String(), nil)
		if err != nil {
			if ctx.Err() == nil {
				log.Print("live asr disconnect reason=dial_failed")
			}
			return
		}
		defer conn.Close()
		conn.SetReadLimit(16 << 10)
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
			if conn.WriteJSON(msg.event) != nil {
				return
			}
			kind := msg.event.Type
			if kind == "start" {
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
	deliver := func(ev contract.LiveServerEvent) error {
		select {
		case a.transcripts <- ev:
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
	if deliver(contract.LiveServerEvent{Type: "state", ASRAvailable: &available}) != nil {
		return
	}
	for {
		var ev contract.LiveServerEvent
		if conn.ReadJSON(&ev) != nil {
			if ctx.Err() == nil {
				log.Print("live asr disconnect reason=read_closed")
			}
			return
		}
		if ev.Type != "transcript" {
			continue
		}
		if ev.UtteranceID == "" {
			ev.UtteranceID = current
		}
		if deliver(contract.LiveServerEvent{Type: "transcript", UtteranceID: ev.UtteranceID, Text: ev.Text, Final: ev.Final, Empty: ev.Empty}) != nil {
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
	client           *asrClient
	results          <-chan contract.LiveServerEvent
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
	l.client = connectASR(ctx, l.cfg.ASRURL, &l.workers)
	if l.client == nil {
		l.recording = false
		l.state("unavailable", new(false))
		return
	}
	l.results = l.client.transcripts
	if l.recording {
		l.client.send(input{event: l.stream})
	}
}

func (l *listener) reset() {
	if l.client != nil && l.stream.UtteranceID != "" {
		l.client.send(input{event: contract.LiveClientEvent{Type: "reset", UtteranceID: l.stream.UtteranceID}})
	}
	l.stream = contract.LiveClientEvent{}
	l.recording, l.finalWait = false, nil
}

func (l *listener) start(ctx context.Context, ev contract.LiveClientEvent) {
	l.reset()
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
	l.recording, l.audioStart, l.audioFrames = true, time.Now(), 0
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
	if l.recording && l.stream.Mode == "single" {
		l.empty()
		l.reset()
	}
	// Even a failed initial dial closes results. Recording changes must
	// never disarm recovery of the session's ASR connection.
	l.backoff = min(10*time.Second, max(time.Second, 2*l.backoff))
	l.retry = time.After(l.backoff)
	l.state("unavailable", new(false))
}
