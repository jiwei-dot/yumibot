package proxy

import (
	"encoding/base64"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/gateway/store"
)

// A RawMessage distinguishes omitted detection (gateway default) from
// explicit null (manual). Accept the GA audio.input nesting and flat clients.
type realtimeInput struct {
	contract.RealtimeClientFrame
	Session struct {
		Instructions  string
		Tools         []contract.RealtimeTool
		TurnDetection json.RawMessage `json:"turn_detection"`
		Audio         struct {
			Input struct {
				TurnDetection json.RawMessage `json:"turn_detection"`
			}
		}
	}
	Item struct {
		ID, Type, Role string
		Content        []struct{ Type, Text string }
		CallID         string `json:"call_id"`
		Output         *string
	}
	ResponseID   string `json:"response_id"`
	Audio, Image string
}

func realtimeToolAllowed(name string) bool {
	return name == "background_agent" || name == "remain_silent"
}

func (b *realtimeBridge) forwardOpenAI(f realtimeInput) error {
	switch f.Type {
	case "session.update":
		setup := contract.RealtimeClientFrame{Instructions: f.Session.Instructions}
		for _, tool := range f.Session.Tools {
			if (tool.Type == "" || tool.Type == "function") && realtimeToolAllowed(tool.Name) {
				tool.Type = "function"
				setup.Tools = append(setup.Tools, tool)
			}
		}
		msg := sessionUpdate(b.cfg, &setup)
		session := msg["session"].(qwenMessage)
		if f.Session.Tools != nil && len(setup.Tools) == 0 {
			session["tools"] = []contract.RealtimeTool{}
		}
		td := f.Session.Audio.Input.TurnDetection
		if td == nil {
			td = f.Session.TurnDetection
		}
		if string(td) == "null" {
			session["turn_detection"] = nil
			b.vad = false
		} else {
			var mode struct{ Type string }
			if td != nil && (json.Unmarshal(td, &mode) != nil || mode.Type != "server_vad") {
				return store.ErrInvalid
			}
			b.vad = true
		}
		return realtimeWrite(b.up, msg)
	case "conversation.item.create":
		i := f.Item
		var item qwenMessage
		switch i.Type {
		case "function_call_output":
			if i.CallID == "" || i.Output == nil {
				return store.ErrInvalid
			}
			item = qwenMessage{"type": i.Type, "call_id": i.CallID, "output": *i.Output}
		case "message":
			if (i.Role != "user" && i.Role != "assistant" && i.Role != "system") || len(i.Content) == 0 {
				return store.ErrInvalid
			}
			content := make([]qwenMessage, 0, len(i.Content))
			for _, c := range i.Content {
				if c.Type != "input_text" && c.Type != "text" && c.Type != "output_text" {
					return store.ErrInvalid
				}
				content = append(content, qwenMessage{"type": c.Type, "text": c.Text})
			}
			item = qwenMessage{"type": i.Type, "role": i.Role, "content": content}
		default:
			return store.ErrInvalid
		}
		if i.ID != "" {
			item["id"] = i.ID
		}
		return realtimeWrite(b.up, qwenMessage{"type": f.Type, "item": item})
	case "input_audio_buffer.append":
		return b.audio(f.Audio)
	case "input_audio_buffer.commit":
		b.audioSent = false
		b.commitAcks++
		return realtimeWrite(b.up, qwenMessage{"type": f.Type})
	case "yumibot.image.append":
		const limit = 2 << 20
		if !b.audioSent || len(f.Image) > base64.StdEncoding.EncodedLen(limit) {
			return nil
		}
		data, err := base64.StdEncoding.DecodeString(f.Image)
		if err != nil || len(data) > limit {
			return nil
		}
		return b.image(f.Image)
	case "response.create":
		return b.create(nil)
	case "response.cancel":
		return b.cancelResponse(f.ResponseID)
	default:
		return store.ErrInvalid
	}
}

// Rebuild the public envelope from allowlisted fields. Never relay raw
// provider events (including response.output, usage extensions and errors).
func (b *realtimeBridge) openAIEvent(e qwenEvent) qwenMessage {
	out := qwenMessage{"type": e.Type, "event_id": "event_" + uuid.NewString()}
	switch e.Type {
	case "session.created", "session.updated":
		if e.Session.ID != "" {
			b.providerSession = e.Session.ID
		}
		input := qwenMessage{"format": qwenMessage{"type": "audio/pcm", "rate": 16000}, "turn_detection": nil,
			"transcription": qwenMessage{"model": "qwen3-asr-flash-realtime"}}
		if b.vad {
			input["turn_detection"] = qwenMessage{"type": "server_vad", "threshold": b.cfg.VADThreshold, "silence_duration_ms": b.cfg.SilenceDurationMS}
		}
		output := qwenMessage{"format": qwenMessage{"type": "audio/pcm", "rate": 24000}, "voice": b.cfg.Voice}
		out["session"] = qwenMessage{"type": "realtime", "id": b.providerSession, "model": b.cfg.Model,
			"audio": qwenMessage{"input": input, "output": output}}
	case "input_audio_buffer.speech_started":
		out["item_id"], out["audio_start_ms"] = e.ItemID, e.AudioStartMS
	case "input_audio_buffer.speech_stopped":
		out["item_id"], out["audio_end_ms"] = e.ItemID, e.AudioEndMS
	case "conversation.item.input_audio_transcription.completed":
		out["item_id"], out["transcript"] = e.ItemID, e.Transcript
	case "response.created", "response.done":
		status := e.Response.Status
		if status == "" {
			status = "completed"
			if e.Type == "response.created" {
				status = "in_progress"
			}
		}
		out["response"] = qwenMessage{"id": e.Response.ID, "status": status, "object": "realtime.response", "output": []any{}}
	case "response.audio.delta", "response.audio_transcript.delta", "response.text.delta":
		out["type"] = "response.output_audio_transcript.delta"
		if e.Type == "response.audio.delta" {
			out["type"] = "response.output_audio.delta"
		}
		out["response_id"], out["item_id"], out["delta"] = e.ResponseID, e.ItemID, e.Delta
		out["output_index"], out["content_index"] = 0, 0
	case "response.function_call_arguments.done":
		if e.CallID == "" || b.calls[e.CallID] || !realtimeToolAllowed(e.Name) {
			return nil
		}
		b.calls[e.CallID] = true
		id := e.ItemID
		if id == "" {
			id = "item_" + uuid.NewString()
		}
		out["type"] = "conversation.item.done"
		out["item"] = qwenMessage{"id": id, "type": "function_call", "status": "completed", "call_id": e.CallID, "name": e.Name, "arguments": e.Arguments}
	default:
		return nil
	}
	return out
}
