package live

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

type relayFrame struct {
	Type    string
	Audio   string
	Session object
	Item    struct {
		Type, Name, Role string
		CallID           string `json:"call_id"`
		Content          []struct{ Text string }
	}
	Response struct{ ID, Status string }
	Error    struct{ Code string }
	raw      json.RawMessage
}

func (c *codexWake) readSocket(conn *websocket.Conn) <-chan relayFrame {
	out := make(chan relayFrame)
	conn.SetReadLimit(4 << 20)
	c.workers.Go(func() {
		defer close(out)
		for {
			_, data, err := conn.ReadMessage()
			var f relayFrame
			if err != nil || json.Unmarshal(data, &f) != nil {
				return
			}
			f.raw = data
			select {
			case out <- f:
			case <-c.ctx.Done():
				return
			}
		}
	})
	return out
}

func relayWrite(conn *websocket.Conn, v any) bool {
	conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	return conn.WriteJSON(v) == nil
}

type codexRelay struct {
	*codexWake
	ws, up     *websocket.Conn
	generation uint64
	utterance  string

	forwardedSamples, submitted, segmentSamples uint64
	closing                                     <-chan time.Time
	image                                       <-chan []byte
	capturing                                   bool

	typed, responding, backing bool
	backgroundCall             string
	finalReady                 bool

	output             []outputEvent
	speaking           bool
	responseGeneration uint64
	text               strings.Builder
}

// This loop is the only C3 writer. Stop dequeuing new segments while the
// previous tail is in C2/C4 transit, but keep draining both sockets and C2.
func (r *codexRelay) run(events <-chan codexRPC, startup *time.Timer) bool {
	fromCodex, fromGateway := r.readSocket(r.ws), r.readSocket(r.up)
	ready := false
	for {
		var inputs <-chan codexInput
		if ready && r.closing == nil && !r.typed {
			inputs = r.input
		}
		select {
		case <-r.ctx.Done():
			return false
		case rpc, ok := <-events:
			if !ok || rpc.Error != nil || !r.notification(rpc) {
				return false
			}
		case ev := <-inputs:
			if !r.accept(ev) {
				return false
			}
		case f, ok := <-fromCodex:
			if !ok || !r.forward(f) {
				return false
			}
		case f, ok := <-fromGateway:
			if !ok {
				return false
			}
			if f.Type == "error" {
				if f.Error.Code == "budget_exceeded" {
					r.emit(0, contract.LiveServerEvent{Type: "error", Code: "budget_exceeded", Message: "今日实时语音额度已用完。"})
				}
				return f.Error.Code == "idle_timeout"
			}
			if f.Type == "session.updated" {
				startup.Stop()
				ready = true
			}
			if !r.observe(f) {
				return false
			}
			if !relayWrite(r.ws, f.raw) {
				return false
			}
		case data := <-r.image:
			r.image = nil
			if len(data) > 0 && !relayWrite(r.up, object{"type": "yumibot.image.append", "image": data}) {
				return false
			}
		case <-r.closing:
			// Do not let late samples contaminate another segment after a loss.
			return false
		}
		if r.closing != nil && r.forwardedSamples >= r.submitted && r.image == nil {
			if !relayWrite(r.up, object{"type": "input_audio_buffer.commit"}) || !relayWrite(r.up, object{"type": "response.create"}) {
				return false
			}
			r.closing = nil
			r.segmentSamples = 0
			r.responding = true
		}
	}
}

func (r *codexRelay) accept(in codexInput) bool {
	switch in.Kind {
	case gatedOpen, gatedControl:
		if r.responding && !relayWrite(r.up, object{"type": "response.cancel"}) {
			return false
		}
		r.responding = false
		r.generation = in.generation
		r.utterance = in.UtteranceID
		r.text.Reset()
		r.segmentSamples = 0
		r.capturing = false
		r.speaking = false
		r.typed = in.Event.Type == "utterance"
		if r.typed {
			return r.request("thread/realtime/appendText", object{"threadId": r.thread, "text": in.Event.Text, "role": "user"})
		}
	case gatedAudio:
		samples := uint64(len(in.PCM) / 2)
		r.segmentSamples += samples
		r.submitted += samples
		return r.request("thread/realtime/appendAudio", object{"threadId": r.thread, "audio": object{"data": in.PCM, "numChannels": 1, "sampleRate": 16000, "samplesPerChannel": samples}})
	case gatedClose:
		// EndSample counts the whole local mic (including rejected speech).
		// Only [EndSample-segmentSamples, EndSample) was submitted to Codex.
		if r.segmentSamples == 0 || in.EndSample < r.segmentSamples {
			return false
		}
		r.closing = time.After(600 * time.Millisecond)
	}
	return true
}

func (r *codexRelay) forward(f relayFrame) bool {
	switch f.Type {
	case "session.update":
		if f.Session == nil {
			return false
		}
		f.Session["turn_detection"] = nil
		if audio, ok := f.Session["audio"].(object); ok {
			if input, ok := audio["input"].(object); ok {
				input["turn_detection"] = nil
			}
		}
		return relayWrite(r.up, object{"type": f.Type, "session": f.Session})
	case "input_audio_buffer.append":
		pcm, err := base64.StdEncoding.DecodeString(f.Audio)
		if err != nil || len(pcm) == 0 || len(pcm)%2 != 0 || r.forwardedSamples+uint64(len(pcm)/2) > r.submitted {
			return false
		}
		if !relayWrite(r.up, f.raw) {
			return false
		}
		r.forwardedSamples += uint64(len(pcm) / 2)
		if !r.capturing {
			r.capturing = true
			result := make(chan []byte, 1)
			r.image = result
			r.workers.Go(func() {
				ctx, cancel := context.WithTimeout(r.ctx, 450*time.Millisecond)
				defer cancel()
				frame, _, err := r.safeCapture(ctx, captureWidth())
				if err != nil || ctx.Err() != nil {
					result <- nil
					return
				}
				result <- frame.ImageJPEG
			})
		}
		return true
	case "response.create":
		// Only a matching background tool output can authorize a Codex
		// create. This excludes silent acknowledgements and duplicate creates.
		if !r.finalReady || r.responding || r.typed || r.segmentSamples != 0 {
			return true
		}
		r.finalReady = false
		r.responding = true
	case "conversation.item.create":
		if f.Item.Type == "function_call_output" && r.backgroundCall != "" && f.Item.CallID == r.backgroundCall {
			r.finalReady = true
			r.backgroundCall = ""
		}
		// In v2 appendText adds a [USER] message but does not start a
		// response. Codex itself owns the final create after a tool result.
		if r.typed && f.Item.Type == "message" && f.Item.Role == "user" && len(f.Item.Content) > 0 && !strings.HasPrefix(f.Item.Content[0].Text, "[BACKEND]") {
			r.typed = false
			r.responding = true
			return relayWrite(r.up, f.raw) && relayWrite(r.up, object{"type": "response.create"})
		}
	case "response.cancel":
		if !r.responding {
			return true
		}
		r.responding = false
	default:
		// Only the local gate may commit audio or attach desktop pixels.
		return true
	}
	return relayWrite(r.up, f.raw)
}

// App-server v2 emits ordered audio and transcript notifications without
// response IDs. Queue their generations before writing C4. Codex 0.180 may
// consume response.done internally, so drain that marker after the last
// matching C2 notification instead of waiting for an optional itemAdded.
type outputEvent struct {
	kind       string
	generation uint64
}

func (r *codexRelay) observe(f relayFrame) bool {
	switch f.Type {
	case "response.created":
		r.responseGeneration = r.generation
	case "response.output_audio.delta":
		r.output = append(r.output, outputEvent{"audio", r.responseGeneration})
	case "response.output_audio_transcript.delta":
		r.output = append(r.output, outputEvent{"assistant", r.responseGeneration})
	case "conversation.item.input_audio_transcription.completed":
		r.output = append(r.output, outputEvent{"user", r.generation})
	case "response.done":
		if f.Response.Status != "cancelled" {
			r.responding = false
			r.output = append(r.output, outputEvent{"done", r.responseGeneration})
			r.drainDone()
		}
	case "conversation.item.done":
		if f.Item.Name == "background_agent" {
			r.backgroundCall = f.Item.CallID
			r.backing = true
		}
	}
	return len(r.output) <= 512
}

func (r *codexRelay) drainDone() {
	for len(r.output) > 0 && r.output[0].kind == "done" {
		gen := r.output[0].generation
		r.output = r.output[1:]
		if gen == 0 || gen != r.playback.Load() {
			continue
		}
		if r.speaking {
			r.emit(0, contract.LiveServerEvent{Type: "audio", Done: true, Generation: gen})
			r.speaking = false
		}
		r.emit(0, contract.LiveServerEvent{Type: "state", State: contract.LiveIdle, Generation: gen})
		if r.text.Len() > 0 {
			r.emit(0, contract.LiveServerEvent{Type: "notice", Text: publicText(r.text.String(), 800), Done: true, Generation: gen})
			r.text.Reset()
		}
	}
}

func (r *codexRelay) notification(rpc codexRPC) bool {
	p := rpc.Params
	if p.ThreadID != "" && p.ThreadID != r.thread {
		return true
	}
	var kind string
	switch rpc.Method {
	case "thread/realtime/closed", "thread/realtime/error":
		return false
	case "turn/started":
		r.backing = true
		r.state(r.epoch.Load(), contract.LiveThinking)
	case "turn/completed":
		r.backing = false
		r.state(r.epoch.Load(), contract.LiveIdle)
	case "thread/realtime/outputAudio/delta":
		kind = "audio"
	case "thread/realtime/transcript/delta", "thread/realtime/transcript/done":
		kind = p.Role
	}
	if kind == "" || len(r.output) == 0 || r.output[0].kind != kind {
		return true
	}
	gen := r.output[0].generation
	r.output = r.output[1:]
	defer r.drainDone()
	if gen == 0 || gen != r.playback.Load() {
		return true
	}
	switch kind {
	case "audio":
		pcm, err := base64.StdEncoding.DecodeString(p.Audio.Data)
		if err != nil || len(pcm) == 0 || len(pcm)%2 != 0 {
			return false
		}
		// Existing clients may ignore audio_duck. Attenuate new PCM locally
		// while the speaker check is pending without dropping the response.
		if r.ducked.Load() {
			for i := 0; i < len(pcm); i += 2 {
				sample := int16(binary.LittleEndian.Uint16(pcm[i:]))
				binary.LittleEndian.PutUint16(pcm[i:], uint16(sample/5))
			}
			p.Audio.Data = base64.StdEncoding.EncodeToString(pcm)
		}
		if !r.speaking {
			r.speaking = true
			r.emit(0, contract.LiveServerEvent{Type: "state", State: contract.LiveSpeaking, Generation: gen})
		}
		r.emit(0, contract.LiveServerEvent{Type: "audio", Generation: gen, AudioPCM16B64: p.Audio.Data, SampleRate: p.Audio.SampleRate})
	case "user", "assistant":
		final := strings.HasSuffix(rpc.Method, "/done")
		text := p.Delta
		if final {
			text = p.Text
		}
		if kind == "assistant" && r.text.Len()+len(text) <= 8192 {
			r.text.WriteString(text)
			text = r.text.String()
		}
		for _, secret := range []string{r.spec.ProxyLease, r.spec.MCPToken, r.spec.WSTicket} {
			if strings.Contains(text, secret) {
				return false
			}
		}
		if kind == "user" {
			r.emit(0, contract.LiveServerEvent{Type: "transcript", Text: publicText(text, 2048), Final: final, UtteranceID: r.utterance, Generation: gen})
		}
	}
	return true
}
