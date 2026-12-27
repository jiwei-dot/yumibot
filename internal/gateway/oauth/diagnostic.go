package oauth

import (
	"errors"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

type diagnostic struct {
	public *contract.ProjectedError
}

func (d diagnostic) Error() string { return d.public.Code }
func (d diagnostic) Unwrap() error { return ErrFlow }

func failure(code string) diagnostic { return diagnostic{contract.OAuthDiagnostic(code, "")} }

// Diagnostic never serializes err, provider text, or request parameters.
func Diagnostic(err error) *contract.ProjectedError {
	var d diagnostic
	if errors.As(err, &d) && d.public != nil {
		return d.public
	}
	return contract.OAuthDiagnostic("provider_rejected", "")
}

type providerError struct {
	ErrorCode   string `json:"error"`
	Description string `json:"error_description"`
}

func (e providerError) rejection() diagnostic {
	description := strings.ToLower(strings.ReplaceAll(e.Description, "_", " "))
	if strings.Contains(description, "client secret") && (strings.Contains(description, "missing") || strings.Contains(description, "required")) {
		return failure("missing_client_secret")
	}
	switch e.ErrorCode {
	case "invalid_client", "invalid_grant", "missing_client_secret":
		return failure(e.ErrorCode)
	case "access_denied":
		return failure("oauth_denied")
	case "expired_token":
		return failure("flow_expired")
	}
	return diagnostic{contract.OAuthDiagnostic("provider_rejected", e.ErrorCode)}
}
