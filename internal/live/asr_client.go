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
	conn        *websocket.Conn
	audio       chan input
	transcripts chan contract.LiveServerEvent
}

func connectASR(ctx context.Context, addr string, workers *sync.WaitGroup) *asrClient {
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
	dialer := websocket.Dialer{HandshakeTimeout: 300 * time.Millisecond}
	conn, _, err := dialer.DialContext(ctx, u.String(), nil)
	if err != nil {
		return nil
	}
	conn.SetReadLimit(16 << 10)
	a := &asrClient{conn: conn, audio: make(chan input, 32), transcripts: make(chan contract.LiveServerEvent)}
	done := make(chan struct{})
	workers.Go(func() {
		defer close(done)
		defer close(a.transcripts)
		defer conn.Close()
		for {
			var ev contract.LiveServerEvent
			if conn.ReadJSON(&ev) != nil {
				return
			}
			if ev.Type != "transcript" {
				continue
			}
			select {
			case a.transcripts <- contract.LiveServerEvent{Type: "transcript", Text: ev.Text, Final: ev.Final}:
			case <-ctx.Done():
				return
			}
		}
	})
	workers.Go(func() {
		defer conn.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case msg := <-a.audio:
				_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
				if msg.pcm != nil {
					if conn.WriteMessage(websocket.BinaryMessage, msg.pcm) != nil {
						return
					}
				} else if conn.WriteJSON(msg.event) != nil {
					return
				}
			}
		}
	})
	return a
}

// Drop the ASR connection on overload, never delay the browser's stop command.
func (a *asrClient) send(msg input) {
	select {
	case a.audio <- msg:
	default:
		_ = a.conn.Close()
	}
}
