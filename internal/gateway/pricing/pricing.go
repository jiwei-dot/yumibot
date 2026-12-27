// Package pricing computes integer USD micros for gateway attempts.
package pricing

import (
	"math"
	"math/big"
	"strings"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

const PricingVersion = "2026-12-v1"

// Rates are USD micros per million tokens. Zero creation rate means ordinary input.
type Rates struct{ Input, CachedInput, CacheCreation, Output int64 }

var (
	normalize = strings.NewReplacer("_", "-", " ", "-")
	opus      = Rates{5_000_000, 500_000, 6_250_000, 25_000_000}
	sonnet    = Rates{3_000_000, 300_000, 3_750_000, 15_000_000}
	haiku     = Rates{1_000_000, 100_000, 1_250_000, 5_000_000}
	gpt       = Rates{2_500_000, 250_000, 0, 15_000_000}
	mini      = Rates{750_000, 75_000, 0, 4_500_000}
	gemini    = Rates{1_250_000, 125_000, 0, 10_000_000}
	flash     = Rates{300_000, 30_000, 0, 2_500_000}
	lite      = Rates{100_000, 10_000, 0, 400_000}
	grok      = Rates{1_250_000, 200_000, 0, 2_500_000}
	fast      = Rates{300_000, 75_000, 0, 500_000}
	deepseek  = Rates{1_320_000, 44_000, 0, 3_960_000}
	chat      = Rates{300_000, 6_000, 0, 1_200_000}
)

// Lookup returns the highest tier for unknown models, with known=false.
func Lookup(engine contract.EngineKind, model string) (rates Rates, known bool) {
	m := strings.ToLower(strings.TrimSpace(model))
	m = m[strings.LastIndexAny(m, ":/")+1:]
	m = normalize.Replace(m)
	has := func(names ...string) bool {
		for _, n := range names {
			if strings.Contains("-"+m+"-", "-"+n+"-") {
				return true
			}
		}
		return false
	}
	switch engine {
	case contract.EngineClaude:
		if has("haiku") {
			return haiku, true
		}
		if has("sonnet") {
			return sonnet, true
		}
		return opus, has("opus")
	case contract.EngineCodex:
		if has("mini", "nano", "flash") {
			return mini, true
		}
		return gpt, strings.HasPrefix(m, "gpt-5") || strings.HasPrefix(m, "gpt-6") || strings.HasPrefix(m, "o3") || strings.HasPrefix(m, "o4") || has("standard", "pro", "codex", "astra", "sol", "terra", "luna")
	case contract.EngineAntigravity:
		if has("haiku") {
			return haiku, true
		}
		if has("sonnet") {
			return sonnet, true
		}
		if has("opus") {
			return opus, true
		}
		if has("flash-lite") {
			return lite, true
		}
		if has("flash", "helium", "hydrogen") {
			return flash, true
		}
		return gemini, has("pro", "neon", "carbon", "high", "orchestrator")
	case contract.EngineGrok:
		if has("mini", "fast") {
			return fast, true
		}
		return grok, strings.HasPrefix(m, "grok-4") || strings.HasPrefix(m, "grok4")
	case contract.EngineDSH:
		if has("chat", "flash", "v3") {
			return chat, true
		}
		return deepseek, has("pro", "reasoner", "r1")
	}
	return opus, false
}

type AccountMeta struct {
	Auth                                                         contract.AuthKind
	ReserveMicros, InputMicrosPerMillion, OutputMicrosPerMillion int64
}

func EstimateReserve(engine contract.EngineKind, model string, meta AccountMeta) int64 {
	if meta.ReserveMicros > 0 {
		return meta.ReserveMicros
	}
	r, _ := Lookup(engine, model)
	switch {
	case r.Output >= 20_000_000:
		return 250_000
	case r.Output >= 10_000_000:
		return 150_000
	default:
		return 50_000
	}
}

type Tokens struct {
	InputTokens, OutputTokens              int64
	CachedInputTokens, CacheCreationTokens int64
	ReasoningTokens                        int64
	ProviderMicros                         int64
}

type Cost struct {
	EquivalentCostMicros, APICostMicros, BudgetChargeMicros int64
	CostSource                                              contract.CostSource
}

func TicksToMicros(ticks int64) int64 {
	if ticks <= 0 {
		return 0
	}
	return 1 + (ticks-1)/10_000
}

// CalculateCost rounds once after summing all components. OutputTokens includes
// reasoning (Gemini and ACP are normalized on ingestion).
func CalculateCost(engine contract.EngineKind, model string, t Tokens, meta AccountMeta) Cost {
	r, known := Lookup(engine, model)
	if meta.InputMicrosPerMillion > 0 {
		r.Input = meta.InputMicrosPerMillion
	}
	if meta.OutputMicrosPerMillion > 0 {
		r.Output = meta.OutputMicrosPerMillion
	}
	if r.CacheCreation == 0 {
		r.CacheCreation = r.Input
	}
	if engine != contract.EngineClaude && engine != contract.EngineDSH {
		t.InputTokens = max(0, t.InputTokens-t.CachedInputTokens)
	}
	var sum, term big.Int
	for _, v := range [][2]int64{
		{t.InputTokens, r.Input},
		{t.CachedInputTokens, r.CachedInput},
		{t.CacheCreationTokens, r.CacheCreation},
		{max(t.OutputTokens, t.ReasoningTokens), r.Output},
	} {
		if v[0] > 0 {
			sum.Add(&sum, term.Mul(big.NewInt(v[0]), big.NewInt(v[1])))
		}
	}
	sum.Add(&sum, big.NewInt(999_999)).Quo(&sum, big.NewInt(1_000_000))
	c := Cost{CostSource: contract.CostPriceTable, EquivalentCostMicros: math.MaxInt64}
	if sum.IsInt64() {
		c.EquivalentCostMicros = sum.Int64()
	}
	if !known && (meta.InputMicrosPerMillion == 0 || meta.OutputMicrosPerMillion == 0) {
		c.CostSource = contract.CostUnpriced
	}
	if t.ProviderMicros > 0 {
		c.CostSource = contract.CostProviderReported
		if c.EquivalentCostMicros == 0 {
			c.EquivalentCostMicros = t.ProviderMicros
		}
	}
	if meta.Auth == contract.AuthAPIKey {
		c.APICostMicros = t.ProviderMicros
		if c.APICostMicros <= 0 {
			c.APICostMicros = c.EquivalentCostMicros
		}
	}
	c.BudgetChargeMicros = max(c.APICostMicros, c.EquivalentCostMicros)
	return c
}
