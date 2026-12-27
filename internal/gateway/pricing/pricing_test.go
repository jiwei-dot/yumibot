package pricing

import (
	"math"
	"testing"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func TestPrices(t *testing.T) {
	for _, tc := range []struct {
		engine contract.EngineKind
		model  string
		want   Rates
	}{
		{"claude", "anthropic/claude-opus-4-6", Rates{5000000, 500000, 6250000, 25000000}},
		{"claude", "claude:claude-sonnet-4.5", Rates{3000000, 300000, 3750000, 15000000}},
		{"claude", "claude-haiku-4-5-20251001", Rates{1000000, 100000, 1250000, 5000000}},
		{"codex", "GPT-6-pro", Rates{2500000, 250000, 0, 15000000}},
		{"codex", "gpt-6.3-astra", Rates{2500000, 250000, 0, 15000000}},
		{"codex", "gpt-5.6-luna", Rates{2500000, 250000, 0, 15000000}},
		{"codex", "gpt-5.4-nano", Rates{750000, 75000, 0, 4500000}},
		{"antigravity", "models/gemini-4-neon", Rates{1250000, 125000, 0, 10000000}},
		{"antigravity", "gemini-pro-orchestrator-neon", Rates{1250000, 125000, 0, 10000000}},
		{"antigravity", "gemini-4-helium", Rates{300000, 30000, 0, 2500000}},
		{"antigravity", "gemini-4-hydrogen", Rates{300000, 30000, 0, 2500000}},
		{"antigravity", "gemini-2.5-flash-lite", Rates{100000, 10000, 0, 400000}},
		{"antigravity", "claude-opus-5-5", Rates{5000000, 500000, 6250000, 25000000}},
		{"antigravity", "claude-sonnet-5-5", Rates{3000000, 300000, 3750000, 15000000}},
		{"antigravity", "claude-haiku-4-5", Rates{1000000, 100000, 1250000, 5000000}},
		{"grok", "grok-4.7", Rates{1250000, 200000, 0, 2500000}},
		{"grok", "xai/grok-4.3-reasoning", Rates{1250000, 200000, 0, 2500000}},
		{"grok", "grok-4-fast", Rates{300000, 75000, 0, 500000}},
		{"dsh", "deepseek-v4-pro", Rates{1320000, 44000, 0, 3960000}},
		{"dsh", "deepseek-flash", Rates{300000, 6000, 0, 1200000}},
		{"dsh", "deepseek-v4.1-flash", Rates{300000, 6000, 0, 1200000}},
	} {
		r, ok := Lookup(tc.engine, tc.model)
		if r != tc.want || !ok {
			t.Errorf("%s: %v %v", tc.model, r, ok)
		}
		meta := AccountMeta{Auth: contract.AuthOAuthSubscription}
		c := CalculateCost(tc.engine, "unknown", Tokens{InputTokens: 1}, meta)
		if c.CostSource != contract.CostUnpriced || c.APICostMicros != 0 || c.BudgetChargeMicros <= 0 || c.BudgetChargeMicros != c.EquivalentCostMicros || EstimateReserve(tc.engine, "unknown", meta) <= 0 {
			t.Fatal(tc, c)
		}
	}
}

func TestCost(t *testing.T) {
	api := AccountMeta{Auth: contract.AuthAPIKey}
	tok := Tokens{InputTokens: 100, CachedInputTokens: 80, OutputTokens: 20, ReasoningTokens: 10}
	c := CalculateCost("codex", "gpt-5.4", tok, api)
	if c.EquivalentCostMicros != 370 || c.APICostMicros != 370 || c.BudgetChargeMicros != 370 {
		t.Fatal(c)
	}
	tok.CacheCreationTokens = 10
	if c := CalculateCost("claude", "sonnet", tok, api); c.APICostMicros != 662 {
		t.Fatal(c)
	}
	if c := CalculateCost("dsh", "deepseek-chat", tok, api); c.APICostMicros != 58 {
		t.Fatal(c)
	}
	tok.CacheCreationTokens = 0
	tok.ProviderMicros = TicksToMicros(990001)
	if c := CalculateCost("grok", "grok-4", tok, api); c.EquivalentCostMicros != 91 || c.APICostMicros != 100 || c.BudgetChargeMicros != 100 || c.CostSource != contract.CostProviderReported {
		t.Fatal(c)
	}
	tok.ProviderMicros = 1
	if c := CalculateCost("grok", "grok-4", tok, api); c.BudgetChargeMicros != 91 || c.APICostMicros != 1 {
		t.Fatal(c)
	}
	api.ReserveMicros = 27
	api.InputMicrosPerMillion = 123
	api.OutputMicrosPerMillion = 456
	if c := CalculateCost("codex", "gpt-6", Tokens{InputTokens: 1000000, OutputTokens: 1000000}, api); c.APICostMicros != 579 || EstimateReserve("codex", "", api) != 27 {
		t.Fatal(c)
	}
	if c := CalculateCost("claude", "opus", Tokens{InputTokens: math.MaxInt64}, AccountMeta{}); c.BudgetChargeMicros != math.MaxInt64 {
		t.Fatal(c)
	}
}
