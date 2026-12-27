package contract

// OAuthDiagnostic is shared by C1 and C5. Reconstruct messages locally at
// each boundary, even when the caller sends a recognized code.
func OAuthDiagnostic(code, reason string) *ProjectedError {
	var message string
	switch code {
	case "antigravity_unavailable":
		message = "Antigravity CLI is not configured on this gateway host."
	case "flow_not_found", "flow_expired":
		message = "This sign-in session expired. Start a new sign-in."
	case "callback_invalid":
		message = "Paste the full redirect URL from your browser address bar, or the authorization code."
	case "callback_mismatch":
		message = "That callback URL doesn't match this sign-in session. Copy the URL from the latest sign-in tab."
	case "oauth_denied":
		message = "Sign-in was canceled or denied by the provider."
	case "network_unreachable":
		message = "Gateway could not reach the provider's sign-in server. If this machine needs a proxy, configure Outbound proxy in Settings → Network."
	case "missing_client_secret":
		message = "This provider's OAuth client requires a Client Secret. Add it under Advanced or use an API key."
	case "invalid_grant":
		message = "The authorization code was rejected or already used. Start a new sign-in."
	case "invalid_client":
		message = "The provider rejected this OAuth client configuration. Check Client ID/Secret under Advanced."
	case "rate_limited":
		message = "The provider rate-limited sign-in requests. Wait a moment and try again."
	case "upstream_blocked":
		message = "The provider host is not in the gateway allowlist. Add it in Settings → Network."
	case "provider_rejected":
		message = "The provider rejected the sign-in request."
		for _, token := range []string{"invalid_request", "invalid_scope", "unauthorized_client", "unsupported_grant_type", "unsupported_response_type", "server_error", "temporarily_unavailable"} {
			canonical := message + " (" + token + ")"
			if reason == token || reason == canonical {
				message = canonical
				break
			}
		}
	default:
		return nil
	}
	return &ProjectedError{Code: code, Message: message}
}
