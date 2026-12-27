package engine

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

func TestAntigravityAdapter(t *testing.T) {
	in := buildInput()
	in.Turn.Model, in.Turn.Effort = "gemini-4-neon", "high"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Model, Effort, Prompt string }
		if r.Method != "POST" || r.URL.Path != "/antigravity/v1/turns" || r.Header.Get("Authorization") != "Bearer "+in.Lease.Token || json.NewDecoder(r.Body).Decode(&body) != nil ||
			body.Model != in.Turn.Model || body.Effort != in.Turn.Effort || body.Prompt != in.Prompt {
			t.Error("wrong C3 request")
		}
		io.WriteString(w, "data: {\"type\":\"done\"}\n\n")
	}))
	defer server.Close()
	in.GatewayURL = server.URL
	spec, err := (Antigravity{}).BuildRunSpec(in)
	if err != nil || spec.Stdin != in.Prompt || spec.Env["ANTIGRAVITY_EFFORT"] != "high" || spec.Env["ANTIGRAVITY_MODEL"] != in.Turn.Model || spec.Env["ANTIGRAVITY_LEASE"] != in.Lease.Token {
		t.Fatal("invalid spec", err)
	}
	for _, secret := range []string{in.Lease.Token, in.Prompt, in.Turn.Model} {
		if strings.Contains(strings.Join(spec.Args, " "), secret) {
			t.Fatal("input in argv")
		}
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node runtime unavailable")
	}
	cmd := exec.CommandContext(t.Context(), spec.Command, spec.Args...)
	cmd.Stdin = strings.NewReader(spec.Stdin)
	for k, v := range spec.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.Output()
	if err != nil || string(out) != "data: {\"type\":\"done\"}\n\n" {
		t.Fatal(err, string(out))
	}
}

func TestAntigravityEvents(t *testing.T) {
	const stream = `data: {"type":"summary","text":"checking"}

data: {"type":"answer","text":"hello"}

data: {"type":"done"}

data: {"type":"answer","text":"ignored"}
`
	var events []contract.TurnEvent
	for e, err := range (Antigravity{}).ParseStream("turn", chunks(stream, 0)) {
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	if len(events) != 2 || events[0].Kind != contract.EventDetail || events[0].Work.Kind != "reasoning" || events[0].Work.Phase != "succeeded" || events[0].Text != "checking" || events[1].Kind != contract.EventAnswer || events[1].Text != "hello" {
		t.Fatal(events)
	}
	for e, err := range (Antigravity{}).ParseStream("turn", chunks(`data: {"type":"error","text":"private"}`, 0)) {
		if err != nil || e.Kind != contract.EventError || strings.Contains(e.Text, "private") {
			t.Fatal(e, err)
		}
	}
	var failure error
	for _, err := range (Antigravity{}).ParseStream("turn", chunks(`data: {"type":"answer","text":"truncated"}`, 0)) {
		failure = err
	}
	if !errors.Is(failure, io.ErrUnexpectedEOF) {
		t.Fatal(failure)
	}
}
