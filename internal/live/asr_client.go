package live

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

type asrClient struct {
	audio       chan input
	transcripts chan contract.LiveServerEvent
	cancel      context.CancelFunc
}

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
	a := &asrClient{audio: make(chan input, 96), transcripts: make(chan contract.LiveServerEvent), cancel: cancel}
	workers.Go(func() {
		defer close(a.transcripts)
		defer cancel()
		dialer := websocket.Dialer{HandshakeTimeout: 1500 * time.Millisecond}
		conn, _, err := dialer.DialContext(ctx, u.String(), nil)
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetReadLimit(16 << 10)
		// The legacy Python listener emits untagged transcripts and no
		// final on silence. It processes messages serially, so a pong after
		// start/commit delimits the corresponding results on the read side.
		starts := make(chan string, cap(a.audio))
		workers.Go(func() { a.write(ctx, conn, starts) })
		a.read(ctx, conn, starts)
	})
	return a
}

func (a *asrClient) write(ctx context.Context, conn *websocket.Conn, starts chan<- string) {
	defer conn.Close()
	for {
		select {
		case <-ctx.Done():
			return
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
					return
				}
			}
			if kind == "start" || kind == "commit" {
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
	conn.SetPongHandler(func(marker string) error {
		switch marker {
		case "start":
			select {
			case current = <-starts:
			default:
			}
		case "commit":
			if current != "" {
				id := current
				current = ""
				return deliver(contract.LiveServerEvent{Type: "transcript", UtteranceID: id, Final: true, Empty: true})
			}
		}
		return nil
	})
	available := true
	if deliver(contract.LiveServerEvent{Type: "state", ASRAvailable: &available}) != nil {
		return
	}
	for {
		var ev contract.LiveServerEvent
		if conn.ReadJSON(&ev) != nil {
			return
		}
		if ev.Type != "transcript" {
			continue
		}
		if ev.UtteranceID == "" {
			ev.UtteranceID = current
		}
		if ev.UtteranceID == current && (ev.Final || ev.Empty) {
			current = ""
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
		a.cancel()
	}
}
