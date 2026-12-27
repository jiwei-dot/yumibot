package oauth

import (
	"encoding/json"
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

// providerError accepts both RFC 6749 flat string errors (Google, xAI) and
// nested object errors (OpenAI, Anthropic).
type providerError struct {
	ErrorRaw    json.RawMessage `json:"error"`
	Description string          `json:"error_description"`
}

func (e providerError) parse() (code, description string) {
	description = e.Description
	if len(e.ErrorRaw) == 0 {
		return "", description
	}
	var flat string
	if json.Unmarshal(e.ErrorRaw, &flat) == nil {
		return flat, description
	}
	var nested struct {
		Code    string `json:"code"`
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	if json.Unmarshal(e.ErrorRaw, &nested) == nil {
		code = nested.Code
		if code == "" {
			code = nested.Type
		}
		if description == "" {
			description = nested.Message
		}
	}
	return code, description
}

func (e providerError) code() string {
	code, _ := e.parse()
	return code
}

func providerCode(code string) diagnostic {
	raw, _ := json.Marshal(code)
	return providerError{ErrorRaw: raw}.rejection()
}

func (e providerError) rejection() diagnostic {
	code, rawDesc := e.parse()
	description := strings.ToLower(strings.ReplaceAll(rawDesc, "_", " "))
	if strings.Contains(description, "client secret") && (strings.Contains(description, "missing") || strings.Contains(description, "required")) {
		return failure("missing_client_secret")
	}
	switch code {
	case "invalid_client", "invalid_grant", "missing_client_secret":
		return failure(code)
	case "token_expired":
		return failure("invalid_grant")
	case "rate_limit_error", "rate_limited":
		return failure("rate_limited")
	case "access_denied":
		return failure("oauth_denied")
	case "expired_token":
		return failure("flow_expired")
	}
	return diagnostic{contract.OAuthDiagnostic("provider_rejected", code)}
}
