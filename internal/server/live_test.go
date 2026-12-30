package server

import (
	"testing"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func TestLiveDelegateRoutesAndModelPolicy(t *testing.T) {
	f := setup(t)
	for method, path := range map[string]string{"GET": "/internal/live/realtime/unknown", "POST": "/internal/live/mcp"} {
		request(t, f.public, browser{}, method, path, "", 404)
		request(t, f.internal, browser{}, method, path, "", 401)
	}
	user := f.register(t, "live")
	f.availability(t, "codex")
	if model := f.liveCodexModel(t.Context(), user.ID); model != "gpt-5.4" {
		t.Fatal("provider order", model)
	}
	check(t, f.db.SaveQuota(t.Context(), user.ID, contract.UserQuota{AllowedModels: []string{"codex:gpt-5.3-codex"}}))
	if model := f.liveCodexModel(t.Context(), user.ID); model != "gpt-5.3-codex" {
		t.Fatal("quota", model)
	}
	f.restrictions = []string{"codex:gpt-5.4"}
	if model := f.liveCodexModel(t.Context(), user.ID); model != "" {
		t.Fatal("operator restrictions", model)
	}
}
