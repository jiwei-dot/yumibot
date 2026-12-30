package contract

import "encoding/json"

// RealtimeConfig contains only non-secret fields common to all three views.
type RealtimeConfig struct {
	Enabled            bool    `json:"enabled"`
	Provider           string  `json:"provider"`
	Model              string  `json:"model"`
	EndpointURL        string  `json:"endpoint_url"`
	Voice              string  `json:"voice"`
	AllowInvited       bool    `json:"allow_invited"`
	IdleTimeoutSeconds int     `json:"idle_timeout_seconds"`
	ImageMinIntervalMS int     `json:"image_min_interval_ms"`
	DailyBudgetMicros  int64   `json:"daily_budget_micros"`
	VADThreshold       float64 `json:"vad_threshold"`
	SilenceDurationMS  int     `json:"silence_duration_ms"`
}

const QwenOmniRealtime = "qwen-omni-realtime"

func DefaultRealtimeConfig() RealtimeConfig {
	return RealtimeConfig{
		Provider: QwenOmniRealtime, Model: "qwen3.8-omni-flash-realtime",
		EndpointURL: "wss://dashscope.aliyuncs.com/api-ws/v1/realtime",
		Voice:       "Cherry", AllowInvited: true, IdleTimeoutSeconds: 60, ImageMinIntervalMS: 3000,
		DailyBudgetMicros: 5000000, VADThreshold: 0.5, SilenceDurationMS: 600,
	}
}

// RealtimeSettings is private to gatewayd's encrypted store.
type RealtimeSettings struct {
	RealtimeConfig
	APIKey string `json:"api_key,omitempty"`
}

type RealtimePublicSettings struct {
	RealtimeConfig
	APIKeyConfigured bool   `json:"api_key_configured"`
	APIKeyHint       string `json:"api_key_hint,omitempty"`
}

type RealtimeUpdateRequest struct {
	RealtimeConfig
	APIKey *string `json:"api_key,omitempty"` // nil keeps the stored key, "" clears it.
}

type RealtimeTestResult struct {
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms"`
	SessionID string `json:"session_id,omitempty"`
	Error     string `json:"error,omitempty"`
}

type RealtimeTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// RealtimeClientFrame starts with setup. After ready, send audio (mono 16 kHz),
// image (after audio), text, tool_result, cancel or commit.
type RealtimeClientFrame struct {
	Type         string         `json:"type"`
	Instructions string         `json:"instructions,omitempty"`
	Tools        []RealtimeTool `json:"tools,omitempty"`
	PCM16B64     string         `json:"pcm16_b64,omitempty"`
	JPEGB64      string         `json:"jpeg_b64,omitempty"`
	Text         string         `json:"text,omitempty"`
	CallID       string         `json:"call_id,omitempty"`
	Output       string         `json:"output,omitempty"`
}

// RealtimeServerFrame carries ready, speech_started/stopped, user_transcript,
// audio_delta, text_delta, response_done, tool_call or error. Arguments is
// the JSON argument string. Cancel advances the playback generation.
type RealtimeServerFrame struct {
	Type               string `json:"type"`
	Provider           string `json:"provider,omitempty"`
	Model              string `json:"model,omitempty"`
	Voice              string `json:"voice,omitempty"`
	IdleTimeoutSeconds int    `json:"idle_timeout_seconds,omitempty"`
	ImageMinIntervalMS int    `json:"image_min_interval_ms,omitempty"`
	Text               string `json:"text,omitempty"`
	Final              bool   `json:"final,omitempty"`
	PCM16B64           string `json:"pcm16_b64,omitempty"`
	SampleRate         int    `json:"sample_rate,omitempty"`
	Generation         uint64 `json:"generation,omitempty"`
	CallID             string `json:"call_id,omitempty"`
	Name               string `json:"name,omitempty"`
	Arguments          string `json:"arguments,omitempty"`
	Code               string `json:"code,omitempty"`
	Message            string `json:"message,omitempty"`
}
