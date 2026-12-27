package acp

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

type Model struct {
	ID, Name      string
	Efforts       []string
	DefaultEffort string
}

type acpChoice struct {
	Value, Name string
	Options     []struct{ Value, Name string }
}

type session struct {
	SessionID string
	Models    struct {
		CurrentModelID  string
		AvailableModels []struct{ ModelID, Name string }
	}
	ConfigOptions []option
}
type option struct {
	ID, Category, Type, CurrentValue string
	Options                          []acpChoice
}

var acpEffort = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

func (cfg option) choices(add func(string, string)) {
	if cfg.Type != "" && cfg.Type != "select" {
		return
	}
	for _, item := range cfg.Options {
		if item.Value != "" {
			add(item.Value, item.Name)
		}
		for _, sub := range item.Options {
			if sub.Value != "" {
				add(sub.Value, sub.Name)
			}
		}
	}
}

func (s session) effort() Model {
	var m Model
	for _, cfg := range s.ConfigOptions {
		switch strings.ToLower(cmp.Or(cfg.ID, cfg.Category)) {
		case "thought_level", "thinking", "thinking_level", "effort", "reasoning_effort":
			cfg.choices(func(v, _ string) {
				if acpEffort.MatchString(v) && !slices.Contains(m.Efforts, v) {
					m.Efforts = append(m.Efforts, v)
				}
			})
			if slices.Contains(m.Efforts, cfg.CurrentValue) {
				m.DefaultEffort = cfg.CurrentValue
			}
		}
	}
	return m
}

func (s session) models() ([]Model, error) {
	var list []Model
	current := s.Models.CurrentModelID
	seen := make(map[string]bool)
	add := func(id, name string) {
		if id != "" && !seen[id] {
			seen[id] = true
			list = append(list, Model{ID: id, Name: name})
		}
	}
	for _, cfg := range s.ConfigOptions {
		if cfg.ID == "model" || cfg.Category == "model" {
			current = cmp.Or(cfg.CurrentValue, current)
			cfg.choices(add)
		}
	}
	if len(list) == 0 {
		if s.Models.AvailableModels == nil {
			return nil, ErrProtocol
		}
		for _, m := range s.Models.AvailableModels {
			add(m.ModelID, m.Name)
		}
	}
	for i, m := range list {
		if m.ID == current || current == "" && len(list) == 1 {
			e := s.effort()
			list[i].Efforts, list[i].DefaultEffort = e.Efforts, e.DefaultEffort
		}
	}
	return list, nil
}

func (c *client) discover() ([]Model, error) {
	s, err := c.open("/scratch")
	if err != nil {
		return nil, err
	}
	list, err := s.models()
	if err != nil || c.id == "" {
		return list, err
	}
	// thought_level is specific to the selected model. Bound extra RPCs even
	// if an agent returns an unexpectedly large catalog.
	for i, m := range list {
		if i >= 32 {
			break
		}
		if m.Efforts != nil || !validModel.MatchString(m.ID) {
			continue
		}
		config, err := c.set("model", m.ID)
		if err != nil {
			if err == ErrTool {
				return nil, err
			}
			break
		}
		e := config.effort()
		list[i].Efforts, list[i].DefaultEffort = e.Efforts, e.DefaultEffort
	}
	return list, nil
}

var validModel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

func (r Request) Valid() bool {
	return strings.TrimSpace(r.Prompt) != "" && (r.Model == "" || validModel.MatchString(r.Model)) && (r.Effort == "" || acpEffort.MatchString(r.Effort))
}
