// Package policy is the C5 boundary for every response and live or replayed event.
package policy

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/modelcatalog"
)

type Projector struct{}

var _ contract.PolicyProjector = Projector{}

func (Projector) Project(p contract.ProductPolicy, in contract.ProjectionInput) contract.ProjectedResponse {
	return Project(p, in)
}

var (
	ErrDeviceOffline       = errors.New("local device is offline or the selected root is not mounted")
	ErrWorkspaceEngine     = errors.New("selected engine does not support this workspace")
	ErrModelNotAllowed     = errors.New("model selection not allowed")
	ErrUserDisabled        = errors.New("user disabled")
	ErrConcurrencyExceeded = errors.New("active root limit reached")
)

var denialMessages = map[string]string{
	contract.ErrCodeQuotaWindowExceeded: "You’ve reached your usage limit. Try again when more budget becomes available.",
	contract.ErrCodeQuotaRootExceeded:   "This task has reached its budget. Start a new task to continue.",
	contract.ErrCodeRateLimited:         "You’re sending requests too quickly. Wait before trying again.",
	contract.ErrCodeConcurrencyExceeded: "You already have the maximum number of active tasks running. Wait for a task to finish or stop it.",
	contract.ErrCodeModelNotAllowed:     "This model is unavailable.",
	contract.ErrCodeUserDisabled:        "Your account has been paused. Contact an administrator.",
	contract.ErrCodeCapacityUnavailable: "No capacity is available right now. Please try again later.",
}

func projectDenial(d *contract.TurnDenial) *contract.ProjectedError {
	if d == nil || denialMessages[d.Code] == "" {
		return nil
	}
	return &contract.ProjectedError{Code: d.Code, Message: denialMessages[d.Code], RetryAfterSeconds: d.RetryAfterSeconds, NextReleaseAt: d.NextReleaseAt}
}

// Only the orchestrator writes error events. Persist the allowlisted fields
// in the existing text column and reapply C5 on both live delivery and replay.
const denialPrefix = "turn-denial/v1:"

func DenialEvent(d *contract.TurnDenial) (contract.TurnEvent, bool) {
	if projectDenial(d) == nil {
		return contract.TurnEvent{}, false
	}
	data, err := json.Marshal(contract.TurnDenial{Code: d.Code, RetryAfterSeconds: d.RetryAfterSeconds, NextReleaseAt: d.NextReleaseAt})
	return contract.TurnEvent{Kind: contract.EventError, Text: denialPrefix + string(data)}, err == nil
}

// ValidateModelSelection returns the requested mode, defaulting to server routing.
func ValidateModelSelection(p contract.ProductPolicy, catalog []modelcatalog.ProviderCatalog, model, effort string) (string, error) {
	if model == "" || model == "auto" {
		if effort != "" {
			return "auto", ErrModelNotAllowed
		}
		return "auto", nil
	}
	name, id, ok := strings.Cut(model, ":")
	if !p.AllowModelSelection || !ok {
		return "auto", ErrModelNotAllowed
	}
	for _, provider := range catalog {
		if !provider.Available || string(provider.Engine) != name {
			continue
		}
		for _, m := range provider.Models {
			if !m.Hidden && m.ID == id && (effort == "" || slices.Contains(m.Efforts, effort)) {
				return model, nil
			}
		}
	}
	return "auto", ErrModelNotAllowed
}

func projectFile(t *contract.Turn, f *contract.AttachmentRef) *contract.ProjectedFile {
	if f == nil || f.ID == "" || f.UserID != t.UserID || f.ThreadID != t.ThreadID {
		return nil
	}
	return &contract.ProjectedFile{ID: f.ID, Name: scrub(path.Base(strings.ReplaceAll(f.Name, "\\", "/"))), SizeBytes: f.SizeBytes}
}

func projectDeliverables(files []contract.DeliverableFile) []contract.ProjectedDeliverable {
	var out []contract.ProjectedDeliverable
	for _, f := range files {
		if !fs.ValidPath(f.Path) || strings.HasPrefix(f.Path, ".") || strings.Contains(f.Path, "/.") || strings.ContainsAny(f.Path, "\\\x00") || scrub(f.Path) != f.Path {
			continue
		}
		out = append(out, contract.ProjectedDeliverable{Path: f.Path, Name: path.Base(f.Path), Kind: f.Kind, SizeBytes: f.SizeBytes})
	}
	return out
}

func Project(p contract.ProductPolicy, in contract.ProjectionInput) contract.ProjectedResponse {
	var out contract.ProjectedResponse
	if t := in.Turn; t != nil {
		root := t.ParentTurnID == "" && (t.RootTurnID == "" || t.RootTurnID == t.ID)
		if !p.ShowExecutionDetails && !root {
			return out
		}
		out.TurnID, out.Status, out.CreatedAt = t.ID, t.Status, t.CreatedAt
		out.ThreadID = t.ThreadID
		if root {
			out.Prompt = in.Prompt
			out.ReviewOfTurnID, out.ResumeOfTurnID = t.ReviewOfTurnID, t.ResumeOfTurnID
			for i := range in.Attachments {
				if f := projectFile(t, &in.Attachments[i]); f != nil {
					out.Attachments = append(out.Attachments, *f)
				}
			}
		} else {
			out.Prompt = scrub(in.Prompt)
		}
		if p.ShowExecutionDetails {
			out.ParentTurnID = t.ParentTurnID
			out.Title, out.Role = scrub(t.Title), scrub(t.Role)
			out.Engine, out.Model, out.Effort = t.Engine, t.Model, t.Effort
		}
		for _, ev := range in.Events {
			if ev.TurnID != t.ID {
				continue
			}
			e := contract.ProjectedEvent{TurnID: t.ID, Sequence: ev.Sequence, Time: ev.Time, Kind: ev.Kind}
			switch ev.Kind {
			case contract.EventStatus:
				if ev.ProviderThreadID != "" {
					continue // Internal session checkpoint.
				}
				e.Status = ev.Status
				if root {
					if ev.ThreadRevision > out.ThreadRevision {
						out.ThreadStatus, out.ThreadRevision = ev.ThreadStatus, ev.ThreadRevision
					}
					if h := ev.Handoff; h != nil && ev.Status == contract.TurnWaitingForUser {
						e.Handoff = &contract.ProjectedHandoff{Reason: scrub(h.Reason), Instruction: scrub(h.Instruction), OpenDesktop: h.OpenDesktop}
					}
					if ev.Status != contract.TurnRunning && ev.Status != contract.TurnPending {
						e.Deliverables = projectDeliverables(ev.Deliverables)
					}
				}
			case contract.EventProgress:
				// Older histories may contain CLI output or synthetic activity.
				if !p.ShowExecutionDetails || ev.Text == "Working…" {
					continue
				}
				e.Text = scrub(ev.Text)
			case contract.EventDetail:
				if !p.ShowExecutionDetails {
					continue
				}
				e.Text = scrub(ev.Text)
				if w := ev.Work; w != nil {
					e.Work = &contract.ProjectedWork{
						ID: scrub(w.ID), Kind: scrub(w.Kind), Phase: scrub(w.Phase),
						Name: scrub(w.Name), Target: scrub(w.Target),
					}
				}
			case contract.EventAnswer:
				e.Text = scrub(ev.Text)
			case contract.EventFile:
				e.File = projectFile(t, ev.File)
				if e.File == nil {
					continue
				}
			case contract.EventError:
				var cause error
				switch ev.Text {
				case context.DeadlineExceeded.Error():
					cause = context.DeadlineExceeded
				case context.Canceled.Error():
					cause = context.Canceled
				}
				out.Error = projectError(p, cause)
				if data, ok := strings.CutPrefix(ev.Text, denialPrefix); ok {
					var d contract.TurnDenial
					if json.Unmarshal([]byte(data), &d) == nil {
						if pe := projectDenial(&d); pe != nil {
							out.Error = pe
						}
					}
				}
				e.Text = out.Error.Message
			default:
				continue
			}
			out.Events = append(out.Events, e)
		}
	}
	if in.Err != nil {
		out.Error = projectError(p, in.Err)
	}
	return out
}

// ProjectEvent returns an empty response for suppressed live updates.
func ProjectEvent(p contract.ProductPolicy, turn contract.Turn, ev contract.TurnEvent) contract.ProjectedResponse {
	out := Project(p, contract.ProjectionInput{Turn: &turn, Events: []contract.TurnEvent{ev}})
	if len(out.Events) == 0 {
		return contract.ProjectedResponse{}
	}
	return out
}

// Never copy error strings or stack traces, even in detailed mode. Only
// recognized causes may select a more specific public diagnostic.
func projectError(p contract.ProductPolicy, err error) *contract.ProjectedError {
	var denial interface{ TurnDenial() *contract.TurnDenial }
	if errors.As(err, &denial) {
		if pe := projectDenial(denial.TurnDenial()); pe != nil {
			return pe
		}
	}
	switch {
	case errors.Is(err, ErrDeviceOffline):
		return &contract.ProjectedError{Code: "device_offline", Message: "The local device is offline or the selected folder is no longer mounted."}
	case errors.Is(err, ErrWorkspaceEngine):
		return &contract.ProjectedError{Code: "workspace_unsupported", Message: "Choose an available model that supports this workspace."}
	case errors.Is(err, ErrUserDisabled):
		return projectDenial(&contract.TurnDenial{Code: contract.ErrCodeUserDisabled})
	case errors.Is(err, ErrConcurrencyExceeded):
		return projectDenial(&contract.TurnDenial{Code: contract.ErrCodeConcurrencyExceeded})
	case errors.Is(err, ErrModelNotAllowed):
		return projectDenial(&contract.TurnDenial{Code: contract.ErrCodeModelNotAllowed})
	}
	if p.ShowExecutionDetails {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return &contract.ProjectedError{Code: "timeout", Message: "The operation timed out."}
		case errors.Is(err, context.Canceled):
			return &contract.ProjectedError{Code: "canceled", Message: "The operation was canceled."}
		}
	}
	return &contract.ProjectedError{Code: "request_failed", Message: "The request could not be completed."}
}

// Drop credential-bearing lines as a unit, including quoted assignments and
// authorization headers. Provider errors have a separate allowlist above.
var sensitive = regexp.MustCompile(`(?im)^.*(\bbearer\b|\b(?:authorization|cookie)\s*:|(?:token|secret|password|api[_-]?key|lease)["']?(?:\s*[:=]|\s+\S+)|\b(?:sk-|gh[pousr]_|ya29\.|eyJ)[a-z0-9_.-]+).*$`)

func scrub(s string) string { return sensitive.ReplaceAllString(s, "[redacted]") }
