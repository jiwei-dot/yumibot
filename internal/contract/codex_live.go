package contract

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

const LiveCodexMaxFrame = 4 << 20 // JSON bytes, excluding the NDJSON delimiter.

// LiveCodexSpec is the first frame on C2. It contains short-lived secrets,
// including the ticket in RealtimeURL. Never log it or include it in replay.
type LiveCodexSpec struct {
	TurnID      string `json:"turn_id"`
	RootTurnID  string `json:"root_turn_id"`
	Model       string `json:"model,omitempty"`
	Effort      string `json:"effort,omitempty"`
	GatewayURL  string `json:"gateway_url"`
	RealtimeURL string `json:"realtime_url"`
	MCPURL      string `json:"mcp_url,omitempty"`
	ProxyLease  string `json:"proxy_lease"`
	WSTicket    string `json:"ws_ticket,omitempty"`
	MCPToken    string `json:"mcp_token,omitempty"`
}

type LiveCodexRunner interface {
	OpenLiveCodex(ctx context.Context, spec LiveCodexSpec) (LiveCodexStream, error)
}

// LiveCodexStream supports concurrent Send and Recv. Close interrupts both.
type LiveCodexStream interface {
	Send(msg json.RawMessage) error
	Recv() (json.RawMessage, error)
	Close() error
}

// Validate applies the same checks before dispatch and at the runner boundary.
// Errors deliberately omit the offending values.
func (s LiveCodexSpec) Validate() error {
	for _, v := range []string{s.TurnID, s.RootTurnID, s.Model, s.Effort, s.GatewayURL,
		s.RealtimeURL, s.MCPURL, s.ProxyLease, s.WSTicket, s.MCPToken} {
		if strings.IndexFunc(v, unicode.IsControl) >= 0 || strings.IndexFunc(v, unicode.IsSpace) >= 0 {
			return errors.New("invalid live codex field")
		}
	}
	for _, id := range []string{s.TurnID, s.RootTurnID, s.WSTicket} {
		if id == "." || id == ".." || strings.ContainsAny(id, "/\\?#") {
			return errors.New("invalid live codex identifier")
		}
	}
	if s.TurnID == "" || s.RootTurnID == "" || s.ProxyLease == "" ||
		strings.HasPrefix(s.Model, "-") || strings.HasPrefix(s.Effort, "-") ||
		(s.MCPURL == "") != (s.MCPToken == "") {
		return errors.New("invalid live codex configuration")
	}
	if !liveEndpoint(s.GatewayURL, "http") || !liveEndpoint(s.RealtimeURL, "ws") ||
		(s.MCPURL != "" && !liveEndpoint(s.MCPURL, "http")) {
		return errors.New("invalid live codex endpoint")
	}
	return nil
}

func liveEndpoint(raw, scheme string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != scheme && u.Scheme != scheme+"s") ||
		u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#\\") ||
		strings.IndexFunc(u.Path, unicode.IsControl) >= 0 || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		return err == nil && n > 0
	}
	return true
}
