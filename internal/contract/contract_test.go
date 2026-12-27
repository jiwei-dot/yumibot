package contract

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestDelegateRequest(t *testing.T) {
	const input = `{"prompt":"review","engine_hint":"codex","mode":"async","user_id":"forged","sandbox_id":"other","root_turn_id":"fake","budget":100}`
	var req DelegateRequest
	if err := json.Unmarshal([]byte(input), &req); err != nil {
		t.Fatal(err)
	}
	if reflect.TypeOf(req).NumField() != 9 || req != (DelegateRequest{Prompt: "review", EngineHint: EngineCodex, Mode: DelegateModeAsync}) {
		t.Fatalf("unexpected delegation input: %+v", req)
	}
}

func TestWireFormat(t *testing.T) {
	zero := 0
	for _, tc := range []struct {
		value any
		want  string
	}{
		{DelegateRequest{Prompt: "review"}, `{"prompt":"review"}`},
		{DelegateRequest{Task: "review", Engine: EngineAntigravity, Model: "gemini-4-neon", Effort: "high", Role: "review", Title: "Review", Mode: DelegateModeAsync}, `{"task":"review","engine":"antigravity","model":"gemini-4-neon","effort":"high","role":"review","title":"Review","mode":"async"}`},
		{RunChunk{ExitCode: &zero}, `{"exit_code":0}`},
		{[]LeaseScope{ScopeGatewayProxy, ScopeDelegateTask}, `["gateway_proxy","delegate_task"]`},
		{ProductPolicy{}, `{"allow_model_selection":false,"show_execution_details":false,"allow_multi_agent":false}`},
		{UsageFilter{}, `{}`},
	} {
		got, err := json.Marshal(tc.value)
		if err != nil || string(got) != tc.want {
			t.Errorf("%T: got %s, %v, want %s", tc.value, got, err, tc.want)
		}
	}
}
