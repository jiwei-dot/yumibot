package pricing

import (
	"math"
	"testing"
)

func TestRealtimeCost(t *testing.T) {
	r := RealtimePricing("qwen3.8-omni-flash-realtime", "dashscope.aliyuncs.com")
	for _, tc := range []struct {
		usage string
		want  int64
	}{
		{`{"input_tokens":3000,"output_tokens":2000,"input_tokens_details":{"text_tokens":1000,"audio_tokens":1000,"image_tokens":1000},"output_tokens_details":{"text_tokens":1000,"audio_tokens":1000}}`, 3604},
		{`{"input_tokens":1,"output_tokens":1,"input_tokens_details":{"text_tokens":1},"output_tokens_details":{"text_tokens":1}}`, 1},
		{`{"input_tokens":1000,"output_tokens":1000}`, 2544},
		{`{"input_tokens":1000,"output_tokens":0,"input_tokens_details":{"image_tokens":500}}`, 530},
		{`{"input_tokens":9223372036854775807,"output_tokens":9223372036854775807}`, math.MaxInt64},
		{`{"input_tokens":2000000}`, 1696000},
	} {
		if got := r.CostMicros([]byte(tc.usage)); got != tc.want {
			t.Errorf("%s: got %d want %d", tc.usage, got, tc.want)
		}
	}
	for _, raw := range []string{"", "null", "{}", `{"input_tokens":1}`, `{"output_tokens":1}`, `{"input_tokens":-1,"output_tokens":0}`, `{"input_tokens":10,"output_tokens":0,"input_tokens_details":{"audio_tokens":11}}`, `{"input_tokens":`} {
		if r.CostMicros([]byte(raw)) != r.HoldMicros() || r.HoldMicros() <= 0 {
			t.Errorf("unsafe fallback %s", raw)
		}
	}
	intl := RealtimePricing("qwen3.8-omni-flash-realtime", "dashscope-intl.aliyuncs.com")
	if intl.Version == r.Version || intl.CostMicros([]byte(`{"input_tokens":0,"output_tokens":100}`)) != 187 {
		t.Fatal("regional rates")
	}
	if RealtimePricing("unknown", "").HoldMicros() <= r.HoldMicros() {
		t.Fatal("unknown model fallback")
	}
}
