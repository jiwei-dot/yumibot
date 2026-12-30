package pricing

import (
	"encoding/json"
	"math"
	"math/big"
	"strings"
)

// USD micros per million tokens. Images and text share the same input rate.
// https://www.alibabacloud.com/help/en/model-studio/model-pricing (Qwen Omni-Realtime)
type RealtimeRates struct {
	Version                            string
	textIn, audioIn, textOut, audioOut int64
}

func RealtimePricing(model, host string) RealtimeRates {
	switch {
	case strings.HasPrefix(model, "qwen3.8-omni-flash-realtime"):
		if host == "dashscope.aliyuncs.com" {
			return RealtimeRates{"qwen3.8-beijing-v1", 212_000, 848_000, 636_000, 1_696_000}
		}
		return RealtimeRates{"qwen3.8-intl-v1", 230_000, 930_000, 700_000, 1_870_000}
	case strings.HasPrefix(model, "qwen3.5-omni-flash-realtime"):
		if host == "dashscope.aliyuncs.com" {
			return RealtimeRates{"qwen3.5-flash-beijing-v1", 450_000, 3_710_000, 2_750_000, 14_710_000}
		}
		return RealtimeRates{"qwen3.5-flash-intl-v1", 550_000, 4_500_000, 3_300_000, 17_700_000}
	default:
		// Use the highest tier for unknown models.
		return RealtimeRates{"qwen-omni-plus-intl-v1", 2_100_000, 16_500_000, 12_400_000, 62_000_000}
	}
}

// Reserve a full Qwen3.8 context and output at audio rates. Older models
// use a smaller context estimate. Always settle the actual reported usage.
func (r RealtimeRates) HoldMicros() int64 {
	if strings.HasPrefix(r.Version, "qwen3.8-") {
		return (196608*r.audioIn + 65536*r.audioOut + 999999) / 1_000_000
	}
	return (32768*r.audioIn + 8192*r.audioOut + 999999) / 1_000_000
}

type realtimeDetails struct {
	Text  int64 `json:"text_tokens"`
	Audio int64 `json:"audio_tokens"`
	Image int64 `json:"image_tokens"`
}

// CostMicros rounds once. Charge unclassified tokens at the higher audio
// rate. Incomplete totals or malformed receipts cost at least the hold.
func (r RealtimeRates) CostMicros(raw json.RawMessage) int64 {
	var u struct {
		Input  *int64          `json:"input_tokens"`
		Output *int64          `json:"output_tokens"`
		In     realtimeDetails `json:"input_tokens_details"`
		Out    realtimeDetails `json:"output_tokens_details"`
	}
	if json.Unmarshal(raw, &u) != nil {
		return r.HoldMicros()
	}
	var sum, term big.Int
	incomplete := u.Input == nil || u.Output == nil
	add := func(n, rate int64) {
		if n < 0 {
			incomplete = true
		} else {
			sum.Add(&sum, term.Mul(big.NewInt(n), big.NewInt(rate)))
		}
	}
	for _, side := range []struct {
		total       *int64
		d           realtimeDetails
		text, audio int64
	}{{u.Input, u.In, r.textIn, r.audioIn}, {u.Output, u.Out, r.textOut, r.audioOut}} {
		var left int64
		if side.total != nil {
			left = *side.total
		}
		for _, n := range []int64{side.d.Text, side.d.Image, side.d.Audio} {
			if n < 0 || n > left {
				incomplete = true
				left = 0
			} else {
				left -= n
			}
		}
		add(side.d.Text, side.text)
		add(side.d.Image, side.text)
		add(side.d.Audio, side.audio)
		add(left, side.audio)
	}
	sum.Add(&sum, big.NewInt(999999)).Quo(&sum, big.NewInt(1_000_000))
	if !sum.IsInt64() {
		return math.MaxInt64
	}
	if incomplete || sum.Sign() == 0 {
		return max(r.HoldMicros(), sum.Int64())
	}
	return sum.Int64()
}
