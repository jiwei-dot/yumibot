// Package modelcatalog composes provider settings with server-owned capabilities.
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
	return []contract.EngineKind{contract.EngineClaude, contract.EngineCodex, contract.EngineGrok, contract.EngineAntigravity}
}

func defaults(engine contract.EngineKind) ProviderCatalog {
	p := ProviderCatalog{Engine: engine}
	standard := func() []string { return []string{"low", "medium", "high"} }
	extended := func() []string { return append(standard(), "xhigh") }
	switch engine {
	case contract.EngineClaude:
		p.Name = "Claude Code"
		p.Models = []ModelOption{
			{ID: "claude-sonnet-5-5", Name: "Claude Sonnet 5.5", Efforts: extended(), DefaultEffort: "high"},
			{ID: "claude-opus-5-5", Name: "Claude Opus 5.5", Efforts: extended(), DefaultEffort: "high"},
			{ID: "claude-sonnet-4-6", Name: "Claude Sonnet 4.6", Efforts: standard(), DefaultEffort: "high"},
			{ID: "claude-opus-4-6", Name: "Claude Opus 4.6", Efforts: standard(), DefaultEffort: "high"},
			{ID: "claude-haiku-4-5", Name: "Claude Haiku 4.5", FastMode: true},
			{ID: "claude-sonnet-4-5", Name: "Claude Sonnet 4.5", Legacy: true},
			{ID: "claude-opus-4-5", Name: "Claude Opus 4.5", Legacy: true, Efforts: standard(), DefaultEffort: "high"},
		}
	case contract.EngineCodex:
		p.Name = "Codex"
		p.Models = []ModelOption{
			{ID: "gpt-6.3-astra", Name: "GPT-6.3 Astra", FastMode: true, Efforts: extended(), DefaultEffort: "medium"},
			{ID: "gpt-5.4", Name: "GPT-5.4", FastMode: true, Efforts: extended(), DefaultEffort: "medium"},
			{ID: "gpt-5.3-codex", Name: "GPT-5.3 Codex", Efforts: extended(), DefaultEffort: "medium"},
			{ID: "gpt-5.2-codex", Name: "GPT-5.2 Codex", Efforts: extended(), DefaultEffort: "medium"},
			{ID: "gpt-5.1-codex-max", Name: "GPT-5.1 Codex Max", Legacy: true, Efforts: extended(), DefaultEffort: "medium"},
			{ID: "gpt-5.1-codex-mini", Name: "GPT-5.1 Codex Mini", Legacy: true, FastMode: true, Efforts: []string{"medium", "high"}, DefaultEffort: "medium"},
			{ID: "o3", Name: "o3", Legacy: true, Efforts: standard(), DefaultEffort: "medium"},
		}
	case contract.EngineGrok:
		p.Name = "Grok"
		p.Models = []ModelOption{
			{ID: "grok-4.6", Name: "Grok 4.6", Efforts: standard(), DefaultEffort: "medium"},
			{ID: "grok-4.5", Name: "Grok 4.5", Efforts: standard(), DefaultEffort: "medium"},
			{ID: "grok-4", Name: "Grok 4", Legacy: true},
			{ID: "grok-3-mini", Name: "Grok 3 Mini", Legacy: true, Efforts: []string{"low", "high"}, DefaultEffort: "low"},
		}
	case contract.EngineAntigravity:
		p.Name = "Antigravity"
		p.Models = []ModelOption{
			{ID: "gemini-2.5-pro", Name: "Gemini 2.5 Pro"},
			{ID: "gemini-2.5-flash", Name: "Gemini 2.5 Flash", FastMode: true},
			{ID: "gemini-2.5-flash-lite", Name: "Gemini 2.5 Flash Lite", FastMode: true, Legacy: true},
		}
	}
	return p
}

var (
	ErrInvalid = errors.New("invalid provider model settings")
	geminiID   = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

func validID(engine contract.EngineKind, id string) bool {
	return id != "" && utf8.ValidString(id) && utf8.RuneCountInString(id) <= 128 &&
		!strings.HasPrefix(id, "-") && !strings.Contains(id, ":") &&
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

// Compose validates a complete replacement, including hidden custom models.
// Only built-ins can advertise CLI capabilities.
func Compose(engine contract.EngineKind, cfg ProviderModelSettings) (ProviderCatalog, error) {
	p := defaults(engine)
	if p.Name == "" || cfg.Revision < 0 {
		return ProviderCatalog{}, ErrInvalid
	}
	p.Revision = cfg.Revision
	index := make(map[string]int, len(p.Models)+len(cfg.CustomModels))
	for i, m := range p.Models {
		index[m.ID] = i
	}
	for _, m := range cfg.CustomModels {
		if _, exists := index[m.ID]; exists || !validID(engine, m.ID) {
			return ProviderCatalog{}, ErrInvalid
		}
		index[m.ID] = len(p.Models)
		p.Models = append(p.Models, ModelOption{ID: m.ID, Name: cmp.Or(strings.TrimSpace(m.Name), m.ID), Custom: true})
	}
	for _, id := range cfg.HiddenModels {
		i, ok := index[id]
		if !ok || p.Models[i].Hidden {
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
