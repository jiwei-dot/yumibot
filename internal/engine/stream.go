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
	active        map[string]contract.WorkDetail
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

func relativePath(path string) string {
	return strings.TrimPrefix(path, "/workspace/")
}

func toolKind(name string) string {
	switch strings.TrimPrefix(name, "mcp__yumibot__") {
	case "delegate_task", "wait_task", "cancel_task":
		return "delegation"
	}
	return "tool"
}

// Only summarize known input fields. Arguments can also contain file contents,
// delegated prompts, credentials and other data that do not belong in a label.
func toolTarget(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var input struct {
		Command, Path, Pattern, Query, URL string
		FilePath                           string   `json:"file_path"`
		TaskID                             string   `json:"task_id"`
		TaskIDs                            []string `json:"task_ids"`
		EngineHint                         string   `json:"engine_hint"`
	}
	if json.Unmarshal(raw, &input) != nil {
		return ""
	}
	return first(input.Command, input.Pattern, input.Query, relativePath(first(input.FilePath, input.Path)),
		input.URL, input.TaskID, strings.Join(input.TaskIDs, ", "), input.EngineHint)
}

// A partial tool start, an assistant snapshot and progress heartbeats can all
// describe the same operation. Keep richer inputs for the matching result.
func (s *stream) detail(w contract.WorkDetail, text string) {
	w.Target = contract.BriefTarget(w.Target)
	if w.ID != "" && w.Kind != "reasoning" && w.Kind != "commentary" {
		prior, known := s.active[w.ID]
		if known {
			if w.Name == "" {
				w.Kind, w.Name = prior.Kind, prior.Name
			}
			w.Target = first(w.Target, prior.Target)
		}
		if w.Phase == "running" {
			if s.active == nil {
				s.active = make(map[string]contract.WorkDetail)
			}
			s.active[w.ID] = w
			if known {
				return
			}
		} else {
			delete(s.active, w.ID)
		}
	}
	s.emit(contract.TurnEvent{Kind: contract.EventDetail, Text: text, Work: &w}, nil)
}

type block struct {
	Type, ID, Name, Text string
	ToolUseID            string `json:"tool_use_id"`
	ToolName             string `json:"tool_name"`
	IsError              bool   `json:"is_error"`
	Input                json.RawMessage
	ToolInput            json.RawMessage `json:"tool_input"`
}

func (s *stream) toolResult(id string, failed bool) {
	if w, ok := s.active[id]; ok {
		w.Phase = "succeeded"
		if failed {
			w.Phase = "failed"
		}
		s.detail(w, "")
	}
}

func (s *stream) tool(b block) {
	id := first(b.ToolUseID, b.ID)
	if b.Type == "tool_result" {
		s.toolResult(id, b.IsError)
		return
	}
	name := first(b.Name, b.ToolName)
	if name == "" {
		return
	}
	w := contract.WorkDetail{ID: id, Kind: toolKind(name), Name: name, Phase: "running",
		Target: first(toolTarget(b.Input), toolTarget(b.ToolInput))}
	switch name {
	case "Bash":
		w.Kind, w.Name = "command", "Ran command"
	case "Read":
		w.Kind = "file"
	case "Edit", "Write":
		w.Kind, w.Name = "file", "Edited"
	case "Grep", "Glob":
		w.Name = "Searched"
	}
	s.detail(w, "")
}

type partial struct {
	block
	ContentBlock block `json:"content_block"`
	Delta        block
}

func (s *stream) delta(text string) {
	if s.deltas.Len()+len(text) > maxRecord {
		s.fail()
		return
	}
	s.deltas.WriteString(text)
}

func (s *stream) partial(p partial) {
	switch p.Type {
	case "message_start":
		s.snapshot = ""
		s.deltas.Reset()
	case "content_block_start":
		if p.ContentBlock.Type == "tool_use" || p.ContentBlock.Type == "tool_result" {
			s.tool(p.ContentBlock)
		}
	case "content_block_delta":
		s.delta(p.Delta.Text)
	case "error":
		s.fail()
	}
}

func streamJSON(s *stream, line []byte) error {
	var msg struct {
		partial
		Subtype   string
		SessionID string `json:"session_id"`
		Message   json.RawMessage
		Event     partial
		Result    json.RawMessage
	}
	if err := json.Unmarshal(line, &msg); err != nil {
		return err
	}
	s.session(msg.SessionID)
	// A failed tool can be retried by the assistant without failing the turn.
	if msg.Type == "tool_result" {
		s.tool(msg.block)
		return nil
	}
	if msg.IsError || msg.Type == "error" || strings.HasPrefix(msg.Subtype, "error") {
		s.fail()
		return nil
	}
	switch msg.Type {
	case "stream_event":
		s.partial(msg.Event)
	case "content_block_start", "content_block_delta", "message_start":
		s.partial(msg.partial)
	case "user":
		var message struct{ Content []block }
		if json.Unmarshal(msg.Message, &message) == nil {
			for _, b := range message.Content {
				if b.Type == "tool_result" {
					s.tool(b)
				}
			}
		}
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
				case "tool_use", "tool_result":
					s.tool(b)
				case "text":
					parts.WriteString(b.Text)
				}
			}
			text = parts.String()
		}
		if text != "" {
			s.snapshot = text
			s.deltas.Reset()
		}
	case "tool_use", "tool_progress":
		s.tool(msg.block)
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
