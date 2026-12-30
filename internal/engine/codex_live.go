package engine

import (
	"errors"
	"net/url"
	"strings"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

// BuildLiveCodexSpec uses the sandbox-facing delegate origin for both live
// routes. An empty MCP token leaves desktop tools disabled.
func BuildLiveCodexSpec(in contract.RunBuildInput, wsTicket, mcpToken string) (contract.LiveCodexSpec, error) {
	if wsTicket == "" || !validEndpoint(in.DelegateURL) || !validEndpoint(in.GatewayURL) {
		return contract.LiveCodexSpec{}, errors.New("invalid live codex endpoints or ticket")
	}
	delegate, _ := url.Parse(in.DelegateURL)
	origin := delegate.Scheme + "://" + delegate.Host
	spec := contract.LiveCodexSpec{
		TurnID: in.Turn.ID, RootTurnID: in.Turn.RootTurnID,
		Model: in.Turn.Model, Effort: in.Turn.Effort,
		GatewayURL:  strings.TrimRight(in.GatewayURL, "/") + "/openai/v1",
		RealtimeURL: "ws" + strings.TrimPrefix(origin, "http") + "/internal/live/realtime/" + url.PathEscape(wsTicket),
		ProxyLease:  in.Lease.Token, WSTicket: wsTicket, MCPToken: mcpToken,
	}
	if mcpToken != "" {
		spec.MCPURL = origin + "/internal/live/mcp"
	}
	if err := spec.Validate(); err != nil {
		return contract.LiveCodexSpec{}, err
	}
	return spec, nil
}
