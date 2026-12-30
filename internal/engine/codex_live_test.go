package engine

import (
	"strings"
	"testing"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func TestBuildLiveCodexSpec(t *testing.T) {
	in := contract.RunBuildInput{
		Turn:       contract.Turn{ID: "live", RootTurnID: "root", Model: "gpt-5.4", Effort: "high"},
		GatewayURL: "https://gateway:8899/prefix/", DelegateURL: "https://[::1]:8091/internal/mcp",
		Lease: contract.Lease{Token: "private-lease"},
	}
	got, err := BuildLiveCodexSpec(in, "ticket", "desktop")
	want := contract.LiveCodexSpec{
		TurnID: "live", RootTurnID: "root", Model: "gpt-5.4", Effort: "high",
		GatewayURL: "https://gateway:8899/prefix/openai/v1", RealtimeURL: "wss://[::1]:8091/internal/live/realtime/ticket",
		MCPURL: "https://[::1]:8091/internal/live/mcp", ProxyLease: "private-lease", WSTicket: "ticket", MCPToken: "desktop",
	}
	if err != nil || got != want {
		t.Fatalf("unexpected live spec: %v", err)
	}
	in.DelegateURL = "http://control:8091/internal/mcp"
	got, err = BuildLiveCodexSpec(in, "ticket", "")
	if err != nil || got.MCPURL != "" || got.RealtimeURL != "ws://control:8091/internal/live/realtime/ticket" {
		t.Fatalf("unexpected non-TLS spec: %v", err)
	}
	for _, change := range []func(*contract.RunBuildInput){
		func(i *contract.RunBuildInput) { i.Turn.ID = "" },
		func(i *contract.RunBuildInput) { i.Turn.RootTurnID = "" },
		func(i *contract.RunBuildInput) { i.Lease.Token = "" },
		func(i *contract.RunBuildInput) { i.Turn.Model = "private\x7f" },
		func(i *contract.RunBuildInput) { i.DelegateURL = "https://private@host" },
		func(i *contract.RunBuildInput) { i.GatewayURL = "file:///private" },
	} {
		bad := in
		change(&bad)
		if s, err := BuildLiveCodexSpec(bad, "private", "private"); err == nil || strings.Contains(err.Error(), "private") || s != (contract.LiveCodexSpec{}) {
			t.Error("invalid input accepted or secrets disclosed")
		}
	}
	for _, ticket := range []string{"", "..", "a/b", "private\n"} {
		if _, err := BuildLiveCodexSpec(in, ticket, ""); err == nil {
			t.Error("invalid ticket accepted")
		}
	}
}
