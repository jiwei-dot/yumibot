// Package modelcatalog composes provider settings with gateway-discovered capabilities.
package modelcatalog

import (
	"cmp"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

type ModelOption struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Custom        bool     `json:"custom,omitempty"`
	Legacy        bool     `json:"legacy,omitempty"`
	FastMode      bool     `json:"fast_mode,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"default_effort,omitempty"`
	Hidden        bool     `json:"hidden,omitempty"`
}

type ProviderCatalog struct {
	Engine    contract.EngineKind `json:"engine"`
	Name      string              `json:"name"`
	Available bool                `json:"available,omitempty"`
	Revision  int64               `json:"revision,omitempty"`
	Models    []ModelOption       `json:"models"`
}

type CustomModel struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type ProviderModelSettings struct {
	HiddenModels []string      `json:"hidden_models"`
	CustomModels []CustomModel `json:"custom_models"`
	Revision     int64         `json:"revision"`
}

func Engines() []contract.EngineKind {
	return []contract.EngineKind{contract.EngineClaude, contract.EngineCodex, contract.EngineGrok, contract.EngineAntigravity, contract.EngineDSH}
}

func providerName(engine contract.EngineKind) string {
	switch engine {
	case contract.EngineClaude:
		return "Claude Code"
	case contract.EngineCodex:
		return "Codex"
	case contract.EngineGrok:
		return "Grok"
	case contract.EngineAntigravity:
		return "Antigravity"
	case contract.EngineDSH:
		return "DeepSeek"
	}
	return ""
}

var (
	ErrInvalid = errors.New("invalid provider model settings")
	geminiID   = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

func validID(engine contract.EngineKind, id string) bool {
	return id != "" && utf8.ValidString(id) && utf8.RuneCountInString(id) <= 128 &&
		!strings.ContainsRune(id, unicode.ReplacementChar) && !strings.HasPrefix(id, "-") && !strings.Contains(id, ":") &&
		!strings.ContainsFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) &&
		(engine != contract.EngineAntigravity || geminiID.MatchString(id))
}

// ValidRestriction accepts an entire engine or a single qualified model.
// A custom model may be provisioned after the server starts.
func ValidRestriction(mode string) bool {
	name, id, qualified := strings.Cut(mode, ":")
	engine := contract.EngineKind(name)
	return slices.Contains(Engines(), engine) && (!qualified || validID(engine, id))
}

// Compose preserves gateway order and capabilities. A formerly custom model
// may now be published by the provider, in which case its live entry wins.
func Compose(engine contract.EngineKind, discovered []ModelOption, cfg ProviderModelSettings) (ProviderCatalog, error) {
	return compose(engine, discovered, cfg, false)
}

// ComposeReplacement rejects attempts to redefine a live model on write.
func ComposeReplacement(engine contract.EngineKind, discovered []ModelOption, cfg ProviderModelSettings) (ProviderCatalog, error) {
	return compose(engine, discovered, cfg, true)
}

func compose(engine contract.EngineKind, discovered []ModelOption, cfg ProviderModelSettings, writing bool) (ProviderCatalog, error) {
	p := ProviderCatalog{Engine: engine, Name: providerName(engine), Revision: cfg.Revision, Models: []ModelOption{}}
	if p.Name == "" || cfg.Revision < 0 {
		return ProviderCatalog{}, ErrInvalid
	}
	index := make(map[string]int, len(discovered)+len(cfg.CustomModels))
	for _, m := range discovered {
		if _, exists := index[m.ID]; exists || !validID(engine, m.ID) {
			continue
		}
		m.Custom, m.Hidden = false, false
		m.Name = cmp.Or(strings.TrimSpace(m.Name), m.ID)
		index[m.ID] = len(p.Models)
		p.Models = append(p.Models, m)
	}
	custom := make(map[string]bool, len(cfg.CustomModels))
	for _, m := range cfg.CustomModels {
		if custom[m.ID] || !validID(engine, m.ID) {
			return ProviderCatalog{}, ErrInvalid
		}
		custom[m.ID] = true
		if _, exists := index[m.ID]; exists {
			if writing {
				return ProviderCatalog{}, ErrInvalid
			}
			continue
		}
		index[m.ID] = len(p.Models)
		p.Models = append(p.Models, ModelOption{ID: m.ID, Name: cmp.Or(strings.TrimSpace(m.Name), m.ID), Custom: true})
	}
	hidden := make(map[string]bool, len(cfg.HiddenModels))
	for _, id := range cfg.HiddenModels {
		if writing && (hidden[id] || !validID(engine, id)) {
			return ProviderCatalog{}, ErrInvalid
		}
		hidden[id] = true
		i, ok := index[id]
		if !ok {
			continue // Retired or temporarily unavailable.
		}
		if p.Models[i].Hidden {
			return ProviderCatalog{}, ErrInvalid
		}
		p.Models[i].Hidden = true
	}
	return p, nil
}

// Visible returns the picker options for an inference-eligible provider.
func (p ProviderCatalog) Visible(restrictions []string) ProviderCatalog {
	out := ProviderCatalog{Engine: p.Engine, Name: p.Name, Available: p.Available, Models: []ModelOption{}}
	if !p.Available {
		return out
	}
	for _, m := range p.Models {
		if m.Hidden {
			continue
		}
		if len(restrictions) == 0 || slices.Contains(restrictions, string(p.Engine)) || slices.Contains(restrictions, string(p.Engine)+":"+m.ID) {
			out.Models = append(out.Models, m)
		}
	}
	return out
}

func Modes(catalog []ProviderCatalog) []string {
	out := []string{}
	for _, p := range catalog {
		for _, m := range p.Models {
			out = append(out, string(p.Engine)+":"+m.ID)
		}
	}
	return out
}
