// Package engine describes sandbox commands and converts their output to turn events.
package engine

import (
	"errors"
	"net/url"
	"regexp"
	"strings"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

type Registry struct {
	runners map[contract.EngineKind]contract.EngineRunner
}

// NewRegistry uses the built-in runners unless a set is explicitly supplied.
func NewRegistry(runners ...contract.EngineRunner) *Registry {
	if len(runners) == 0 {
		runners = []contract.EngineRunner{Claude{}, Codex{}, Grok{}, Antigravity{}, DSH{}}
	}
	r := &Registry{runners: make(map[contract.EngineKind]contract.EngineRunner)}
	for _, runner := range runners {
		r.runners[runner.Kind()] = runner
	}
	return r
}

// Resolve accepts a policy-approved mode. A child hint overrides routing,
// without forwarding a model belonging to a different engine.
func (r *Registry) Resolve(hint contract.EngineKind, mode string) (contract.EngineRunner, string, error) {
	name, model, specified := strings.Cut(mode, ":")
	if specified && (name == "" || name == "auto" || strings.TrimSpace(model) == "" || strings.HasPrefix(model, "-")) {
		return nil, "", errors.New("invalid engine model")
	}
	kind := contract.EngineKind(name)
	if hint != "" && hint != kind {
		kind, model = hint, ""
	}
	if kind == "" || kind == "auto" {
		for _, k := range []contract.EngineKind{contract.EngineClaude, contract.EngineCodex, contract.EngineGrok, contract.EngineAntigravity, contract.EngineDSH} {
			if runner := r.runners[k]; runner != nil {
				return runner, "", nil
			}
		}
	}
	if runner := r.runners[kind]; runner != nil {
		return runner, model, nil
	}
	return nil, "", errors.New("engine unavailable")
}

var effortToken = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

func runSpec(in contract.RunBuildInput, command string, args ...string) (contract.RunSpec, error) {
	if strings.TrimSpace(in.Lease.Token) == "" || strings.ContainsAny(in.Lease.Token, "\r\n\x00") {
		return contract.RunSpec{}, errors.New("invalid turn lease")
	}
	if !validEndpoint(in.GatewayURL) || (in.DelegateURL != "" && !validEndpoint(in.DelegateURL)) {
		return contract.RunSpec{}, errors.New("invalid sandbox endpoint")
	}
	if in.Turn.Effort != "" && !effortToken.MatchString(in.Turn.Effort) {
		return contract.RunSpec{}, errors.New("invalid effort")
	}
	if strings.HasPrefix(in.SessionID, "-") || strings.HasPrefix(in.Turn.Model, "-") {
		return contract.RunSpec{}, errors.New("invalid session or model")
	}
	return contract.RunSpec{
		TurnID: in.Turn.ID, RootTurnID: in.Turn.RootTurnID, ParentTurnID: in.Turn.ParentTurnID,
		WorkDir: in.WorkDir, Ephemeral: in.Ephemeral,
		Command: command, Args: args, Env: make(map[string]string),
	}, nil
}

func validEndpoint(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") &&
		u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}
