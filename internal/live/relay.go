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

	receivedSamples, submitted, segmentSamples uint64
	discardThrough                             uint64
	buffered                                   []byte
	closing                                    <-chan time.Time
	image                                      <-chan []byte
	captureDeadline                            <-chan time.Time

	ready, typed, responding, backing bool
	backgroundCall                    string
	finalReady, pendingCreate         bool

	response *relayResponse
	audio    []*relayResponse
	deltas   []*relayResponse
	finals   []*relayResponse
	users    []transcriptSource
}

// This loop is the only C3 writer. Stop dequeuing new segments while the
// previous tail is in C2/C4 transit, but keep draining both sockets and C2.
func (r *codexRelay) run(events <-chan codexRPC, startup *time.Timer) string {
	fromCodex, fromGateway := r.readSocket(r.ws), r.readSocket(r.up)
	for {
		var inputs <-chan codexInput
		if r.ready && r.closing == nil && !r.typed {
			inputs = r.input
		}
		// The gateway accepts a sideband image only after the first PCM.
		var image <-chan []byte
		if r.closing != nil && r.receivedSamples > r.submitted-r.segmentSamples {
			image = r.image
		}
		select {
		case <-r.ctx.Done():
			return "cancelled"
		case <-r.takeover:
			if r.backing {
				r.backgroundCall, r.finalReady, r.pendingCreate = "", false, false
				if !r.interruptTurn() {
					return "interrupt"
				}
			}
		case rpc, ok := <-events:
			if !ok || rpc.Error != nil || !r.notification(rpc) {
				return "app_server"
			}
		case ev := <-inputs:
			if !r.accept(ev) {
				return "input"
			}
		case f, ok := <-fromCodex:
			if !ok || !r.forward(f) {
				return "codex_socket"
			}
		case f, ok := <-fromGateway:
			if !ok {
				return "gateway_closed"
			}
			if f.Type == "error" {
				if f.Error.Code == "budget_exceeded" {
					r.emit(0, contract.LiveServerEvent{Type: "error", Code: "budget_exceeded", Message: "今日实时语音额度已用完。"})
				}
				if f.Error.Code == "idle_timeout" {
					return "idle_timeout"
				}
				return "gateway_error"
			}
			if f.Type == "session.updated" {
				startup.Stop()
				r.ready = true
			}
			if !r.observe(f) {
				return "output"
			}
			if !relayWrite(r.ws, f.raw) {
				return "codex_write"
			}
		case <-r.captureDeadline:
			r.image, r.captureDeadline = nil, nil
		case data := <-image:
			r.image, r.captureDeadline = nil, nil
			if len(data) > 0 && !relayWrite(r.up, object{"type": "yumibot.image.append", "image": data}) {
				return "image"
			}
		case <-r.closing:
			// Do not let late samples contaminate another segment after a loss.
			if r.receivedSamples != r.submitted {
				return "missing_audio_tail"
			}
			r.image, r.captureDeadline = nil, nil
		}
		if r.closing != nil && r.receivedSamples == r.submitted && r.image == nil {
			if !relayWrite(r.up, object{"type": "input_audio_buffer.commit"}) || !relayWrite(r.up, object{"type": "response.create"}) {
				return "commit"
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
		r.backgroundCall, r.finalReady, r.pendingCreate = "", false, false
		r.segmentSamples = 0
		r.typed = in.Event.Type == "utterance"
		if r.typed {
			return r.request("thread/realtime/appendText", object{"threadId": r.thread, "text": in.Event.Text, "role": "user"})
		}
	case gatedAudio:
		samples := uint64(len(in.PCM) / 2)
		r.segmentSamples += samples
		r.submitted += samples
		return r.request("thread/realtime/appendAudio", object{"threadId": r.thread, "audio": object{"data": in.PCM, "numChannels": 1, "sampleRate": 16000, "samplesPerChannel": samples}})
	case gatedReject:
		r.buffered = nil
		r.discardThrough = r.submitted
		r.segmentSamples = 0
	case gatedClose:
		// EndSample counts the whole local mic (including rejected speech).
		// Only [EndSample-segmentSamples, EndSample) was submitted to Codex.
		if r.segmentSamples == 0 || in.EndSample < r.segmentSamples {
			return false
		}
		r.closing = time.After(2 * time.Second)
		r.captureImage()
		if !r.appendAudio(r.buffered) {
			return false
		}
		r.buffered = nil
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
		if err != nil || len(pcm) == 0 || len(pcm)%2 != 0 || r.receivedSamples+uint64(len(pcm)/2) > r.submitted {
			return false
		}
		first := r.receivedSamples
		r.receivedSamples += uint64(len(pcm) / 2)
		if r.receivedSamples <= r.discardThrough {
			return true
		}
		if first < r.discardThrough {
			// Codex may coalesce a rejected tail and a new segment.
			pcm = pcm[2*(r.discardThrough-first):]
		}
		// The gateway has no input_audio_buffer.clear. Stage the open
		// segment until the gate accepts it, bounded to two minutes.
		if r.closing == nil {
			if len(r.buffered)+len(pcm) > 120*16000*2 {
				return false
			}
			r.buffered = append(r.buffered, pcm...)
			return true
		}
		return r.appendAudio(pcm)
	case "response.create":
		// Only a matching background tool output can authorize a Codex
		// create. This excludes silent acknowledgements and duplicate creates.
		if !r.finalReady || r.typed || r.segmentSamples != 0 {
			return true
		}
		r.finalReady = false
		if r.responding {
			r.pendingCreate = true
			return true
		}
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
		r.responding, r.pendingCreate = false, false
	default:
		// Only the local gate may commit audio or attach desktop pixels.
		return true
	}
	return relayWrite(r.up, f.raw)
}

func (r *codexRelay) appendAudio(pcm []byte) bool {
	// Keep a staged segment within the websocket frame limit.
	for len(pcm) > 0 {
		n := min(len(pcm), 32000)
		if !relayWrite(r.up, object{"type": "input_audio_buffer.append", "audio": pcm[:n]}) {
			return false
		}
		pcm = pcm[n:]
	}
	return true
}

func (r *codexRelay) captureImage() {
	const limit = 350 * time.Millisecond
	result := make(chan []byte, 1)
	r.image = result
	// Don't depend on the desktop transport honoring cancellation.
	r.captureDeadline = time.After(limit)
	ctx, cancel := context.WithTimeout(r.ctx, limit)
	r.workers.Go(func() {
		defer cancel()
		frame, _, err := r.safeCapture(ctx, captureWidth())
		if err != nil || ctx.Err() != nil {
			result <- nil
			return
		}
		result <- frame.ImageJPEG
	})
}

// C2 notifications lack response IDs. Preserve order within each stream,
// never between audio, transcript deltas and final transcripts. A queued
// notification keeps its original response even after the next create.
type transcriptSource struct {
	generation uint64
	utterance  string
}

type relayResponse struct {
	generation           uint64
	audio, deltas        int
	done, speaking, idle bool

	finalExpected, finalReceived, noticed bool
	text                                  strings.Builder
}

func (r *codexRelay) observe(f relayFrame) bool {
	if r.response == nil || f.Type == "response.created" {
		r.response = &relayResponse{generation: r.generation}
	}
	resp := r.response
	switch f.Type {
	case "response.output_audio.delta":
		r.audio = append(r.audio, resp)
		resp.audio++
	case "response.output_audio_transcript.delta":
		r.deltas = append(r.deltas, resp)
		resp.deltas++
	case "response.output_audio_transcript.done":
		r.finals = append(r.finals, resp)
		resp.finalExpected = true
	case "response.done":
		if f.Response.Status == "cancelled" {
			return true
		}
		resp.done = true
		r.responding = false
		r.complete(resp)
		if r.pendingCreate {
			r.pendingCreate, r.responding = false, true
			return relayWrite(r.up, object{"type": "response.create"})
		}
	case "conversation.item.input_audio_transcription.completed":
		r.users = append(r.users, transcriptSource{r.generation, r.utterance})
	case "conversation.item.done":
		if f.Item.Name == "background_agent" {
			r.backgroundCall = f.Item.CallID
			r.backing = true
		}
	}
	return len(r.audio)+len(r.deltas)+len(r.finals)+len(r.users) <= 512
}

func (r *codexRelay) complete(resp *relayResponse) {
	gen := resp.generation
	if !resp.done || resp.audio != 0 || gen == 0 || gen != r.playback.Load() {
		return
	}
	if resp.speaking {
		r.emit(0, contract.LiveServerEvent{Type: "audio", Done: true, Generation: gen})
		resp.speaking = false
	}
	if !resp.idle {
		r.emit(0, contract.LiveServerEvent{Type: "state", State: contract.LiveIdle, Generation: gen})
		resp.idle = true
	}
	if !resp.noticed && (resp.finalReceived || !resp.finalExpected && resp.deltas == 0) && resp.text.Len() != 0 {
		r.emit(0, contract.LiveServerEvent{Type: "notice", Text: publicText(resp.text.String(), 800), Done: true, Generation: gen})
		resp.noticed = true
	}
}

func (r *codexRelay) notification(rpc codexRPC) bool {
	p := rpc.Params
	if p.ThreadID != "" && p.ThreadID != r.thread {
		return true
	}
	switch rpc.Method {
	case "thread/realtime/closed", "thread/realtime/error":
		return false
	case "turn/started":
		r.backing = true
		r.state(r.epoch.Load(), contract.LiveThinking)
		return r.startTurn(rpc)
	case "turn/completed":
		r.backing, r.interruptPending, r.turnID = false, false, ""
		r.state(r.epoch.Load(), contract.LiveIdle)
	case "thread/realtime/transcript/delta", "thread/realtime/transcript/done":
		return r.transcript(rpc)
	case "thread/realtime/outputAudio/delta":
		if len(r.audio) == 0 {
			return true
		}
		resp := r.audio[0]
		r.audio = r.audio[1:]
		resp.audio--
		gen := resp.generation
		if gen == 0 || gen != r.playback.Load() {
			return true
		}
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
		if !resp.speaking {
			resp.speaking = true
			r.emit(0, contract.LiveServerEvent{Type: "state", State: contract.LiveSpeaking, Generation: gen})
		}
		r.emit(0, contract.LiveServerEvent{Type: "audio", Generation: gen, AudioPCM16B64: p.Audio.Data, SampleRate: p.Audio.SampleRate})
		r.complete(resp)
	}
	return true
}

func (r *codexRelay) transcript(rpc codexRPC) bool {
	p := rpc.Params
	final := rpc.Method == "thread/realtime/transcript/done"
	text := p.Delta
	if final {
		text = p.Text
	}
	if p.Role == "user" && len(r.users) != 0 {
		source := r.users[0]
		if final {
			r.users = r.users[1:]
		}
		if source.generation == r.playback.Load() {
			if !r.safeTranscript(text) {
				return false
			}
			r.emit(0, contract.LiveServerEvent{Type: "transcript", Text: publicText(text, 2048), Final: final, UtteranceID: source.utterance, Generation: source.generation})
		}
		return true
	}
	if p.Role != "assistant" {
		return true
	}
	var resp *relayResponse
	switch {
	case final && len(r.finals) > 0:
		resp, r.finals = r.finals[0], r.finals[1:]
		resp.finalReceived = true
		resp.text.Reset() // Done carries the full text, not another delta.
	case !final && len(r.deltas) > 0:
		resp, r.deltas = r.deltas[0], r.deltas[1:]
		resp.deltas--
		if resp.finalReceived {
			return true
		}
	default:
		return true
	}
	if resp.generation != r.playback.Load() {
		return true
	}
	if resp.text.Len()+len(text) <= 8192 {
		resp.text.WriteString(text)
	}
	if !r.safeTranscript(resp.text.String()) {
		return false
	}
	r.complete(resp)
	return true
}

func (r *codexRelay) safeTranscript(text string) bool {
	for _, secret := range []string{r.spec.ProxyLease, r.spec.MCPToken, r.spec.WSTicket} {
		if secret != "" && strings.Contains(text, secret) {
			return false
		}
	}
	return true
}
