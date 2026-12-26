package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

const maxRecord = 8 << 20

type stream struct {
	id, sessionID string
	yield         func(contract.TurnEvent, error) bool
	done          bool
	// Stream-json repeats partial text in assistant snapshots and result.
	// Only the final result (or the last snapshot on clean exit) is authoritative.
	snapshot string
	deltas   strings.Builder
}

func (s *stream) emit(ev contract.TurnEvent, err error) {
	if !s.done {
		ev.TurnID = s.id
		s.done = !s.yield(ev, err)
	}
}

func (s *stream) send(kind contract.TurnEventKind, text string) {
	if text != "" {
		s.emit(contract.TurnEvent{Kind: kind, Text: text}, nil)
	}
}

func (s *stream) session(id string) {
	if id != "" && id != s.sessionID {
		s.sessionID = id
		s.emit(contract.TurnEvent{Kind: contract.EventStatus, Status: contract.TurnRunning, ProviderThreadID: id}, nil)
	}
}

func (s *stream) fail() {
	s.send(contract.EventError, "Engine reported an error.")
	s.done = true
}

// C2 writes arbitrary byte chunks. Keep stdout framing independent of stderr,
// which may contain credentials or diagnostics that are not protocol events.
func parseLines(id string, chunks iter.Seq2[contract.RunChunk, error], decode func(*stream, []byte) error) iter.Seq2[contract.TurnEvent, error] {
	return func(yield func(contract.TurnEvent, error) bool) {
		s := &stream{id: id, yield: yield}
		var pending []byte
		flush := func() {
			if line := bytes.TrimSpace(pending); len(line) > 0 {
				if decode(s, line) != nil {
					s.emit(contract.TurnEvent{}, errors.New("invalid engine response"))
					s.done = true
				}
			}
			pending = pending[:0]
		}
		for chunk, err := range chunks {
			if err != nil {
				s.emit(contract.TurnEvent{}, err)
				return
			}
			if chunk.ExitCode != nil {
				if code := *chunk.ExitCode; code != 0 {
					s.emit(contract.TurnEvent{Kind: contract.EventError, Text: "Engine exited unsuccessfully."}, fmt.Errorf("engine exit code %d", code))
					return
				}
				flush()
				s.send(contract.EventAnswer, first(s.snapshot, s.deltas.String()))
				return
			}
			if chunk.Stream == "stderr" {
				continue
			}
			for data := chunk.Data; len(data) != 0; {
				part, rest, complete := bytes.Cut(data, []byte{'\n'})
				if len(pending)+len(part) > maxRecord {
					s.emit(contract.TurnEvent{}, errors.New("engine record too large"))
					return
				}
				pending = append(pending, part...)
				if complete {
					flush()
					if s.done {
						return
					}
				}
				data = rest
			}
		}
		s.emit(contract.TurnEvent{}, io.ErrUnexpectedEOF)
	}
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

type block struct {
	Type, Name, Text string
}

type partial struct {
	Type         string
	ContentBlock block `json:"content_block"`
	Delta        block
}

func (s *stream) partial(p partial) {
	switch p.Type {
	case "message_start":
		s.snapshot = ""
		s.deltas.Reset()
	case "content_block_start":
		if p.ContentBlock.Type == "tool_use" {
			s.send(contract.EventDetail, p.ContentBlock.Name)
		}
	case "content_block_delta":
		if text := p.Delta.Text; text != "" {
			if s.deltas.Len()+len(text) > maxRecord {
				s.fail()
				return
			}
			s.deltas.WriteString(text)
			s.send(contract.EventProgress, text)
		}
	case "error":
		s.fail()
	}
}

func streamJSON(s *stream, line []byte) error {
	var msg struct {
		partial
		Subtype, Text string
		SessionID     string `json:"session_id"`
		IsError       bool   `json:"is_error"`
		ToolName      string `json:"tool_name"`
		Message       json.RawMessage
		Event         partial
		Result        json.RawMessage
	}
	if err := json.Unmarshal(line, &msg); err != nil {
		return err
	}
	s.session(msg.SessionID)
	if msg.IsError || msg.Type == "error" || strings.HasPrefix(msg.Subtype, "error") {
		s.fail()
		return nil
	}
	switch msg.Type {
	case "system":
		s.send(contract.EventProgress, "Working…")
	case "stream_event":
		s.partial(msg.Event)
	case "content_block_start", "content_block_delta", "message_start":
		s.partial(msg.partial)
	case "assistant":
		var message struct{ Content json.RawMessage }
		if err := json.Unmarshal(msg.Message, &message); err != nil {
			return err
		}
		var blocks []block
		var text string
		if json.Unmarshal(message.Content, &text) != nil {
			if err := json.Unmarshal(message.Content, &blocks); err != nil {
				return err
			}
			var parts strings.Builder
			for _, b := range blocks {
				switch b.Type {
				case "tool_use":
					s.send(contract.EventDetail, b.Name)
				case "text":
					parts.WriteString(b.Text)
				}
			}
			text = parts.String()
		}
		if text != "" {
			s.snapshot = text
			if s.deltas.Len() == 0 {
				s.send(contract.EventProgress, text)
			}
			s.deltas.Reset()
		}
	case "tool_use", "tool_progress":
		s.send(contract.EventDetail, first(msg.ToolName, msg.Type))
	case "result":
		var result string
		if len(msg.Result) > 0 {
			if err := json.Unmarshal(msg.Result, &result); err != nil {
				return err
			}
		}
		s.send(contract.EventAnswer, first(result, msg.Text, s.snapshot, s.deltas.String()))
		s.snapshot = ""
		s.deltas.Reset()
	}
	return nil
}
