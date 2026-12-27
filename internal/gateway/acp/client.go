// Package acp runs text-only Antigravity sessions over JSON-RPC stdio.
package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

var (
	ErrProtocol = errors.New("ACP session failed")
	ErrQuota    = errors.New("ACP quota exhausted")
	ErrRate     = errors.New("ACP rate limited")
	ErrTool     = errors.New("ACP tool use denied")
)

type Request struct {
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Prompt string `json:"prompt"`
}

type Event struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type Usage struct {
	InputTokens, OutputTokens, ThoughtTokens int64
}

type client struct {
	ctx     context.Context
	scan    *bufio.Scanner
	next    int
	mu      sync.Mutex // cancel may race an in-flight request
	enc     *json.Encoder
	id      string
	emit    func(Event) error
	summary int
}

func newClient(ctx context.Context, in io.Writer, out io.Reader) *client {
	scan := bufio.NewScanner(out)
	scan.Buffer(nil, 2<<20)
	return &client{ctx: ctx, scan: scan, enc: json.NewEncoder(in)}
}

func (c *client) cancel() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.id != "" {
		c.enc.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]string{"sessionId": c.id}})
	}
}

func (c *client) send(msg map[string]any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil || c.enc.Encode(msg) != nil {
		return ErrProtocol
	}
	return nil
}

type message struct {
	ID, Result, Error json.RawMessage
	Method            string
	Params            struct {
		SessionID string
		Update    struct {
			SessionUpdate string
			Content       json.RawMessage
		}
	}
}

func rejection(raw json.RawMessage) error {
	var e struct {
		Code    int
		Message string
		Data    struct {
			Status string
			Code   int
		}
	}
	_ = json.Unmarshal(raw, &e)
	text := strings.ToLower(e.Message + " " + e.Data.Status)
	switch {
	case strings.Contains(text, "resource_exhausted"), strings.Contains(text, "quota exceeded"), strings.Contains(text, "quota exhausted"), strings.Contains(text, "quota_exceeded"):
		return ErrQuota
	case e.Code == 429, e.Data.Code == 429, strings.Contains(text, "http 429"), strings.Contains(text, "rate limit"), strings.Contains(text, "rate_limit"), strings.Contains(text, "too many requests"):
		return ErrRate
	}
	return ErrProtocol
}

func (c *client) notification(m message) error {
	switch m.Method {
	case "session/request_permission":
		return c.send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"outcome": map[string]string{"outcome": "cancelled"}}})
	case "session/update":
		u := m.Params.Update
		if u.SessionUpdate == "tool_call" || u.SessionUpdate == "tool_call_update" {
			return ErrTool
		}
		if c.emit == nil || m.Params.SessionID != "" && m.Params.SessionID != c.id {
			return nil
		}
		var content struct{ Type, Text string }
		if json.Unmarshal(u.Content, &content) != nil || content.Type != "text" {
			return nil
		}
		text := content.Text
		switch u.SessionUpdate {
		case "agent_message_chunk":
			return c.emit(Event{"answer", text})
		case "agent_thought_chunk":
			text = BoundSummary(text, &c.summary)
			if text != "" {
				return c.emit(Event{"summary", text})
			}
		}
	case "tool_call", "tool_call_update":
		return ErrTool
	default:
		// The client provides no tools or filesystem access.
		if len(m.ID) > 0 {
			return ErrProtocol
		}
	}
	return nil
}

func BoundSummary(text string, used *int) string {
	if remaining := (16 << 10) - *used; len(text) > remaining {
		text = text[:remaining]
		for len(text) > 0 && !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	*used += len(text)
	return text
}

func (c *client) call(method string, params any, result any) error {
	c.next++
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": c.next, "method": method, "params": params}); err != nil {
		return err
	}
	if method == "session/prompt" {
		if sent, _ := c.ctx.Value(promptSentKey{}).(*bool); sent != nil {
			*sent = true
		}
	}
	for c.scan.Scan() && c.ctx.Err() == nil {
		var m message
		if json.Unmarshal(c.scan.Bytes(), &m) != nil {
			return ErrProtocol
		}
		if m.Method != "" {
			if err := c.notification(m); err != nil {
				return err
			}
			continue
		}
		if string(m.ID) != strconv.Itoa(c.next) {
			return ErrProtocol
		}
		if len(m.Error) > 0 && string(m.Error) != "null" {
			return rejection(m.Error)
		}
		if len(m.Result) == 0 || m.Result[0] != '{' || json.Unmarshal(m.Result, result) != nil {
			return ErrProtocol
		}
		return nil
	}
	return ErrProtocol
}

func (c *client) open(cwd string) (session, error) {
	var s session
	var init struct{ ProtocolVersion int }
	if err := c.call("initialize", map[string]any{
		"protocolVersion": 1, "clientCapabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "yumibot", "version": "1.0.0"},
	}, &init); err != nil {
		return s, err
	}
	if init.ProtocolVersion != 1 {
		return s, ErrProtocol
	}
	err := c.call("session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}}, &s)
	c.mu.Lock()
	c.id = s.SessionID
	c.mu.Unlock()
	return s, err
}

func (c *client) set(key, value string) (session, error) {
	var s session
	err := c.call("session/set_config_option", map[string]string{"sessionId": c.id, "configId": key, "value": value}, &s)
	return s, err
}

type promptSentKey struct{}

// TrackPrompt lets the caller distinguish worker setup failures from
// interruptions after session/prompt was written. Inspect sent after Run.
func TrackPrompt(ctx context.Context) (tracked context.Context, sent *bool) {
	sent = new(bool)
	return context.WithValue(ctx, promptSentKey{}, sent), sent
}

func (c *client) prompt(req Request, emit func(Event) error) (*Usage, error) {
	s, err := c.open("/scratch")
	if err != nil {
		return nil, err
	}
	if c.id == "" {
		return nil, ErrProtocol
	}
	if req.Model != "" {
		s, err = c.set("model", req.Model)
		if err != nil {
			return nil, err
		}
	}
	if req.Effort != "" && slices.Contains(s.effort().Efforts, req.Effort) {
		if _, err = c.set("thought_level", req.Effort); err != nil {
			return nil, err
		}
	}
	c.emit = emit
	var final struct {
		StopReason string
		Usage      *struct {
			InputTokens, OutputTokens *int64
			ThoughtTokens             int64
		}
	}
	err = c.call("session/prompt", map[string]any{"sessionId": c.id, "prompt": []map[string]string{{"type": "text", "text": req.Prompt}}}, &final)
	if err == nil && final.StopReason != "end_turn" && final.StopReason != "max_tokens" {
		err = ErrProtocol
	}
	u := final.Usage
	if u == nil || u.InputTokens == nil || u.OutputTokens == nil {
		return nil, err
	}
	return &Usage{InputTokens: *u.InputTokens, OutputTokens: *u.OutputTokens, ThoughtTokens: u.ThoughtTokens}, err
}

// DiscoverStdio performs only the metadata handshake, never a prompt.
func DiscoverStdio(in io.Writer, out io.Reader, cwd string) ([]Model, error) {
	c := newClient(context.Background(), in, io.LimitReader(out, 2<<20))
	s, err := c.open(cwd)
	if err != nil {
		return nil, err
	}
	return s.models()
}
