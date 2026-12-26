// Package policy is the C5 boundary for every response and live or replayed event.
package policy

import (
	"context"
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

type Projector struct{}

var _ contract.PolicyProjector = Projector{}

func (Projector) Project(p contract.ProductPolicy, in contract.ProjectionInput) contract.ProjectedResponse {
	return Project(p, in)
}

var ErrModelNotAllowed = errors.New("model selection not allowed")

// ValidateModelSelection returns the requested mode, defaulting to server routing.
func ValidateModelSelection(p contract.ProductPolicy, allowedModels []string, requestedModel string) (string, error) {
	if requestedModel == "" || requestedModel == "auto" {
		return "auto", nil
	}
	if !p.AllowModelSelection || !slices.Contains(allowedModels, requestedModel) {
		return "auto", ErrModelNotAllowed
	}
	return requestedModel, nil
}

func Project(p contract.ProductPolicy, in contract.ProjectionInput) contract.ProjectedResponse {
	var out contract.ProjectedResponse
	if t := in.Turn; t != nil {
		if !p.ShowExecutionDetails && (t.ParentTurnID != "" || (t.RootTurnID != "" && t.RootTurnID != t.ID)) {
			return out
		}
		out.TurnID, out.Status = t.ID, t.Status
		if p.ShowExecutionDetails {
			out.Engine, out.Model = t.Engine, t.Model
		}
		for _, ev := range in.Events {
			if ev.TurnID != t.ID {
				continue
			}
			e := contract.ProjectedEvent{TurnID: t.ID, Sequence: ev.Sequence, Kind: ev.Kind}
			switch ev.Kind {
			case contract.EventStatus:
				e.Status = ev.Status
			case contract.EventProgress:
				// Progress can contain arbitrary CLI output. In compact mode expose only
				// the progress signal, independent of the adapter's command formatting.
				e.Text = "Working…"
				if p.ShowExecutionDetails {
					e.Text = scrub(ev.Text)
				}
			case contract.EventDetail:
				if !p.ShowExecutionDetails {
					continue
				}
				e.Text = scrub(ev.Text)
			case contract.EventAnswer:
				e.Text = scrub(ev.Text)
			case contract.EventFile:
				f := ev.File
				if f == nil || f.ID == "" || f.UserID != t.UserID || f.ThreadID != t.ThreadID {
					continue
				}
				e.File = &contract.ProjectedFile{ID: f.ID, Name: scrub(path.Base(strings.ReplaceAll(f.Name, "\\", "/"))), SizeBytes: f.SizeBytes}
			case contract.EventError:
				var cause error
				switch ev.Text {
				case context.DeadlineExceeded.Error():
					cause = context.DeadlineExceeded
				case context.Canceled.Error():
					cause = context.Canceled
				}
				out.Error = projectError(p, cause)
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
	if p.ShowExecutionDetails {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return &contract.ProjectedError{Code: "timeout", Message: "The operation timed out."}
		case errors.Is(err, context.Canceled):
			return &contract.ProjectedError{Code: "canceled", Message: "The operation was canceled."}
		case errors.Is(err, ErrModelNotAllowed):
			return &contract.ProjectedError{Code: "model_not_allowed", Message: "This model is unavailable."}
		}
	}
	return &contract.ProjectedError{Code: "request_failed", Message: "The request could not be completed."}
}

// Drop credential-bearing lines as a unit, including quoted assignments and
// authorization headers. Provider errors have a separate allowlist above.
var sensitive = regexp.MustCompile(`(?im)^.*(\bbearer\b|\b(?:authorization|cookie)\s*:|(?:token|secret|password|api[_-]?key|lease)["']?(?:\s*[:=]|\s+\S+)|\b(?:sk-|gh[pousr]_|ya29\.|eyJ)[a-z0-9_.-]+).*$`)

func scrub(s string) string { return sensitive.ReplaceAllString(s, "[redacted]") }
