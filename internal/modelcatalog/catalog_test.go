package modelcatalog

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

func TestCatalog(t *testing.T) {
	if !slices.Equal(Engines(), []contract.EngineKind{contract.EngineClaude, contract.EngineCodex, contract.EngineGrok, contract.EngineAntigravity, contract.EngineDSH}) {
		t.Fatal(Engines())
	}
	for _, e := range Engines() {
		discovered := []ModelOption{{ID: "first", Name: "First", Hidden: true}, {ID: "second", Legacy: true}, {ID: "third"}, {ID: "first"}, {ID: "--flag"}}
		p, err := Compose(e, discovered, ProviderModelSettings{Revision: 3, CustomModels: []CustomModel{{ID: "custom"}, {ID: "private", Name: "Private"}}, HiddenModels: []string{"retired", "private"}})
		if err != nil || p.Revision != 3 || p.Name == "" || p.Engine != e || len(p.Models) != 5 || p.Models[0].Name != "First" || p.Models[1].ID != "second" || p.Models[2].ID != "third" {
			t.Fatal(e, p, err)
		}
		var legacy bool
		for _, m := range p.Models {
			legacy = legacy || m.Legacy
			if m.Name == "" || m.ID == "" || (len(m.Efforts) > 0 && !slices.Contains(m.Efforts, m.DefaultEffort)) {
				t.Fatal(m)
			}
			if m.Custom && (m.Efforts != nil || m.FastMode || m.Legacy) {
				t.Fatal(m)
			}
			if e == contract.EngineAntigravity && len(m.Efforts) != 0 {
				t.Fatal(m)
			}
		}
		if !legacy || len(p.Visible(nil).Models) != 0 {
			t.Fatal(p)
		}
		p.Available = true
		full := p.Visible(nil)
		if len(full.Models) != len(p.Models)-1 || full.Models[len(full.Models)-1].Name != "custom" {
			t.Fatal(full)
		}
		if len(p.Visible([]string{string(e)}).Models) != len(full.Models) {
			t.Fatal(e)
		}
		qualified := string(e) + ":custom"
		if got := Modes([]ProviderCatalog{p.Visible([]string{qualified, string(e) + ":private"})}); !slices.Equal(got, []string{qualified}) {
			t.Fatal(got)
		}
	}
}

func TestValidation(t *testing.T) {
	for _, id := range []string{"", " x", "x ", "x\tx", "x\ny", "\x00", "x\u0085y", "x\u3000y", "x:y", "--flag", strings.Repeat("ø", 129), "gpt-5.4", "exists"} {
		_, err := ComposeReplacement(contract.EngineCodex, []ModelOption{{ID: "gpt-5.4"}}, ProviderModelSettings{CustomModels: []CustomModel{{ID: "exists"}, {ID: id}}})
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted %q", id)
		}
	}
	for _, mode := range []string{"", "auto", "other:model", "antigravity:a/b", "antigravity:星", "codex:-x", "codex:a:b", "codex:"} {
		if ValidRestriction(mode) {
			t.Errorf("accepted %q", mode)
		}
	}
	for _, mode := range []string{"codex", "codex:vendor/model", "claude:" + strings.Repeat("ø", 128), "antigravity:ok_1.0-rc"} {
		if !ValidRestriction(mode) {
			t.Errorf("rejected %q", mode)
		}
	}
	for _, cfg := range []ProviderModelSettings{
		{Revision: -1}, {CustomModels: []CustomModel{{ID: "a/b"}}}, {HiddenModels: []string{"gemini-2.5-pro", "gemini-2.5-pro"}},
	} {
		if _, err := Compose(contract.EngineAntigravity, []ModelOption{{ID: "gemini-2.5-pro"}}, cfg); err == nil {
			t.Fatal(cfg)
		}
	}
	if _, err := Compose("unknown", nil, ProviderModelSettings{}); err == nil {
		t.Fatal("unknown engine")
	}
}
