package policy

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/modelcatalog"
)

func TestPolicyEnforcement(t *testing.T) {
	turn := contract.Turn{ID: "main", RootTurnID: "main", ThreadID: "thread", UserID: "owner", Engine: contract.EngineCodex, Model: "chosen", Effort: "high", Status: contract.TurnRunning}
	turn.CreatedAt = time.Now().UTC()
	secret := "account-45 upstream /srv/private stack trace Bearer TOPSECRET"
	events := []contract.TurnEvent{
		{Kind: contract.EventStatus, Status: turn.Status, Text: secret},
		{Kind: contract.EventProgress, Text: "bash /workspace/raw"},
		{Kind: contract.EventDetail, Text: "tool started\nAPI_KEY=TOPSECRET", Work: &contract.WorkDetail{
			ID: "operation", Kind: "command", Phase: "running", Name: "Ran command", Target: "TOKEN=TOPSECRET",
		}},
		{Kind: contract.EventAnswer, Text: "Done"},
		{Kind: contract.EventFile, Text: secret, File: &contract.AttachmentRef{UserID: "owner", ThreadID: "thread", ID: "file", Name: "/workspace/private/report.csv", WorkspacePath: "/workspace/private/report.csv", SizeBytes: 42}},
		{Kind: contract.EventError, Text: secret},
		{Kind: "future", Text: secret},
		{Kind: contract.EventStatus, Status: turn.Status, ProviderThreadID: "provider-id"},
		{Kind: contract.EventProgress, Text: "Working…"},
	}
	for i := range events {
		events[i].TurnID = turn.ID
		events[i].Time = turn.CreatedAt.Add(time.Duration(i+1) * time.Second)
		events[i].Sequence = int64(i + 1)
	}
	for mask := range 8 {
		p := contract.ProductPolicy{AllowModelSelection: mask&1 != 0, ShowExecutionDetails: mask&2 != 0, AllowMultiAgent: mask&4 != 0}
		t.Run(fmt.Sprintf("model=%t/details=%t/multi=%t", p.AllowModelSelection, p.ShowExecutionDetails, p.AllowMultiAgent), func(t *testing.T) {
			catalog := []modelcatalog.ProviderCatalog{{Engine: contract.EngineCodex, Available: true, Models: []modelcatalog.ModelOption{{ID: "chosen"}}}}
			for _, requested := range []string{"", "auto", "codex:chosen", "forbidden"} {
				mode, err := ValidateModelSelection(p, catalog, requested, "")
				allowed := requested == "" || requested == "auto" || (requested == "codex:chosen" && p.AllowModelSelection)
				want := "auto"
				if allowed && requested == "codex:chosen" {
					want = requested
				}
				if (err == nil) != allowed || mode != want {
					t.Fatalf("selection %q: %q %v", requested, mode, err)
				}
			}
			check := func(label string, out contract.ProjectedResponse) {
				t.Helper()
				b, err := json.Marshal(out)
				if err != nil {
					t.Fatal(err)
				}
				forbidden := []string{"account-45", "upstream", "/srv", "stack trace", "TOPSECRET", "provider-id", "/workspace/private", "owner", "provider_thread_id", "Working…"}
				if !p.ShowExecutionDetails {
					forbidden = append(forbidden, "codex", "chosen", "tool started", "bash", "detail", "engine", "model", "effort", "high", "operation", "parent_turn_id", `"work"`)
				}
				for _, s := range forbidden {
					if strings.Contains(string(b), s) {
						t.Fatalf("%s leaked %q in %s", label, s, b)
					}
				}
			}
			rest := Projector{}.Project(p, contract.ProjectionInput{Turn: &turn})
			check("REST", rest)
			if rest.CreatedAt != turn.CreatedAt || rest.TurnID != turn.ID || rest.ThreadID != turn.ThreadID || rest.Status != turn.Status || p.ShowExecutionDetails && (rest.Engine != turn.Engine || rest.Model != turn.Model || rest.Effort != turn.Effort) {
				t.Fatal(rest)
			}
			const prompt = "Review this\nAuthorization: Bearer example\nAPI_KEY=example\nReport back"
			history := Project(p, contract.ProjectionInput{Turn: &turn, Prompt: prompt, Events: events})
			check("history", history)
			if history.Prompt != prompt {
				t.Fatal("root prompt changed", history.Prompt)
			}
			var live []contract.ProjectedEvent
			for _, ev := range events {
				out := ProjectEvent(p, turn, ev)
				check("WS", out)
				live = append(live, out.Events...)
			}
			if !reflect.DeepEqual(live, history.Events) {
				t.Fatal("live/replay mismatch")
			}
			if p.ShowExecutionDetails {
				if len(live) != 6 || live[1].Text != events[1].Text || live[2].Kind != contract.EventDetail || live[2].Text != "tool started\n[redacted]" {
					t.Fatal(live)
				}
				want := contract.ProjectedWork{ID: "operation", Kind: "command", Phase: "running", Name: "Ran command", Target: "[redacted]"}
				if live[2].Work == nil || *live[2].Work != want {
					t.Fatal(live[2])
				}
				live = append(live[:1:1], live[3:]...)
			}
			if len(live) != 4 || live[0].Status != turn.Status || live[1].Time != events[3].Time || live[1].Text != "Done" || live[2].File == nil || *live[2].File != (contract.ProjectedFile{ID: "file", Name: "report.csv", SizeBytes: 42}) || live[3].Text != history.Error.Message {
				t.Fatal(live)
			}
			reconnect := Project(p, contract.ProjectionInput{Turn: &turn, Events: events[3:]})
			check("reconnect", reconnect)
			if !reflect.DeepEqual(reconnect.Events, live[1:]) {
				t.Fatal(reconnect)
			}
			errOut := Project(p, contract.ProjectionInput{Err: fmt.Errorf("%s: %w", secret, context.DeadlineExceeded)})
			check("error", errOut)
			if errOut.Error == nil || (errOut.Error.Code == "timeout") != p.ShowExecutionDetails {
				t.Fatal(errOut)
			}
			child := turn
			child.ID = "sub"
			child.ParentTurnID = turn.ID
			child.Title, child.Role = "Review\nAPI_KEY=TOPSECRET", "Bearer TOPSECRET"
			out := Project(p, contract.ProjectionInput{Turn: &child, Prompt: prompt, Events: []contract.TurnEvent{{TurnID: "sub", Kind: contract.EventAnswer, Text: "child answer"}}, Err: fmt.Errorf("%s", secret)})
			check("child", out)
			if p.ShowExecutionDetails && out.Prompt != "Review this\n[redacted]\n[redacted]\nReport back" {
				t.Fatal("unexpected child prompt", out.Prompt)
			}
			if p.ShowExecutionDetails && (out.Title != "Review\n[redacted]" || out.Role != "[redacted]" || out.Engine != child.Engine || out.Model != child.Model || out.Effort != child.Effort) {
				t.Fatal(out)
			}
			if p.ShowExecutionDetails && (len(out.Events) != 1 || out.ParentTurnID != turn.ID || out.CreatedAt != turn.CreatedAt) || !p.ShowExecutionDetails && !reflect.DeepEqual(out, contract.ProjectedResponse{}) {
				t.Fatal(out)
			}
		})
	}
}

func TestUnattributedEventsAndForeignFiles(t *testing.T) {
	turn := contract.Turn{ID: "t", UserID: "owner"}
	events := []contract.TurnEvent{{TurnID: "other", Kind: contract.EventAnswer, Text: "hidden"}, {TurnID: "t", Kind: contract.EventFile, File: &contract.AttachmentRef{ID: "file", UserID: "other"}}}
	for _, tr := range []*contract.Turn{nil, &turn} {
		if out := Project(contract.ProductPolicy{}, contract.ProjectionInput{Turn: tr, Events: events}); len(out.Events) > 0 {
			t.Fatal(out)
		}
	}
}

func TestDetailedDiagnostics(t *testing.T) {
	p := contract.ProductPolicy{ShowExecutionDetails: true}
	turn := contract.Turn{ID: "main"}
	for _, line := range []string{"Authorization: Bearer opaque", `{"access_token":"opaque"}`, "sk-opaque", "--api-key opaque", "RUNNER_TOKEN=opaque", "turn_lease: opaque"} {
		out := ProjectEvent(p, turn, contract.TurnEvent{TurnID: "main", Kind: contract.EventDetail, Text: line})
		if out.Events[0].Text != "[redacted]" {
			t.Error(out)
		}
	}
	out := ProjectEvent(p, turn, contract.TurnEvent{TurnID: "main", Kind: contract.EventError, Text: context.DeadlineExceeded.Error()})
	if out.Error == nil || out.Error.Code != "timeout" || out.Events[0].Text != out.Error.Message {
		t.Fatal(out)
	}
}

type testDenial struct{ d *contract.TurnDenial }

func (e testDenial) Error() string                    { return "account-private pool-private upstream stderr" }
func (e testDenial) TurnDenial() *contract.TurnDenial { return e.d }

func TestTypedDenialProjection(t *testing.T) {
	turn := contract.Turn{ID: "t"}
	for _, code := range []string{contract.ErrCodeQuotaWindowExceeded, contract.ErrCodeQuotaRootExceeded, contract.ErrCodeRateLimited, contract.ErrCodeConcurrencyExceeded, contract.ErrCodeModelNotAllowed, contract.ErrCodeUserDisabled, contract.ErrCodeCapacityUnavailable} {
		t.Run(code, func(t *testing.T) {
			d := &contract.TurnDenial{Code: code, Window: "pool-private", RetryAfterSeconds: 7, NextReleaseAt: time.Now().UTC().Add(time.Hour)}
			ev, ok := DenialEvent(d)
			if !ok || strings.Contains(ev.Text, "private") {
				t.Fatal(ev)
			}
			ev.TurnID = turn.ID
			for _, details := range []bool{false, true} {
				p := contract.ProductPolicy{ShowExecutionDetails: details}
				direct := Project(p, contract.ProjectionInput{Err: fmt.Errorf("upstream: %w", testDenial{d})})
				replay := ProjectEvent(p, turn, ev)
				if direct.Error == nil || direct.Error.Code != code || direct.Error.RetryAfterSeconds != 7 || direct.Error.NextReleaseAt != d.NextReleaseAt || direct.Error.Message == "" || !reflect.DeepEqual(direct.Error, replay.Error) || replay.Events[0].Text != direct.Error.Message {
					t.Fatal(direct, replay)
				}
				raw, _ := json.Marshal(replay)
				if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "stderr") {
					t.Fatal(string(raw))
				}
			}
		})
	}
	unknown := &contract.TurnDenial{Code: "account-private", RetryAfterSeconds: 7}
	if _, ok := DenialEvent(unknown); ok {
		t.Fatal("unknown code accepted")
	}
	if got := Project(contract.ProductPolicy{}, contract.ProjectionInput{Err: testDenial{unknown}}); got.Error.Code != "request_failed" || got.Error.RetryAfterSeconds != 0 {
		t.Fatal(got)
	}
}

func TestRootHandoffProjection(t *testing.T) {
	root := contract.Turn{ID: "root", RootTurnID: "root", ThreadID: "thread", UserID: "owner", ResumeOfTurnID: "previous", Status: contract.TurnWaitingForUser}
	file := contract.AttachmentRef{ID: "id", UserID: root.UserID, ThreadID: root.ThreadID, Name: "dir/report.pdf", WorkspacePath: "/workspace/.uploads/report.pdf"}
	foreign := file
	foreign.ThreadID = "foreign"
	ev := contract.TurnEvent{TurnID: root.ID, Kind: contract.EventStatus, Status: root.Status, ThreadStatus: contract.TurnRunning, ThreadRevision: 7,
		Handoff:      &contract.HumanHandoffRequest{Reason: "Confirm", Instruction: "Open the desktop\nAuthorization: Bearer private", OpenDesktop: true},
		Deliverables: []contract.DeliverableFile{{Path: "reports/output.pdf", Name: "/srv/hidden", Kind: "pdf"}, {Path: ".uploads/hidden"}, {Path: "../private"}, {Path: "/srv/hidden"}}}
	in := contract.ProjectionInput{Turn: &root, Attachments: []contract.AttachmentRef{file, foreign}, Events: []contract.TurnEvent{ev}}
	for _, details := range []bool{true, false} {
		p := contract.ProductPolicy{ShowExecutionDetails: details}
		out := Project(p, in)
		if out.ThreadStatus != contract.TurnRunning || out.ThreadRevision != 7 || out.ResumeOfTurnID != "previous" || len(out.Attachments) != 1 || out.Attachments[0].Name != "report.pdf" {
			t.Fatal(out)
		}
		got := out.Events[0]
		if got.Handoff == nil || got.Handoff.Instruction != "Open the desktop\n[redacted]" || len(got.Deliverables) != 1 || got.Deliverables[0].Name != "output.pdf" {
			t.Fatal(got)
		}
		raw, _ := json.Marshal(out)
		for _, hidden := range []string{"owner", "workspace", "private", "hidden", "foreign"} {
			if strings.Contains(string(raw), hidden) {
				t.Fatal(string(raw))
			}
		}
	}
	root.ParentTurnID = "parent"
	child := Project(contract.ProductPolicy{ShowExecutionDetails: true}, in)
	if len(child.Attachments) != 0 || child.ResumeOfTurnID != "" || child.ThreadRevision != 0 || child.Events[0].Handoff != nil || len(child.Events[0].Deliverables) != 0 {
		t.Fatal(child)
	}
}
