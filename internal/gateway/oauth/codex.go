package oauth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

func (f *flow) startCodex(ctx context.Context, endpoint string, out *Started) error {
	var d struct {
		providerError
		ID       string      `json:"device_auth_id"`
		UserCode string      `json:"user_code"`
		Interval json.Number `json:"interval"` // OpenAI sends either "5" or 5.
	}
	status, err := post(ctx, f.endpoint.Guard, endpoint, url.Values{"client_id": {f.endpoint.ClientID}}, true, &d)
	if err != nil {
		return err
	}
	if status != http.StatusOK || d.code() != "" {
		return d.rejection()
	}
	interval, err := d.Interval.Int64()
	if err != nil || interval < 1 || interval > 600 || d.ID == "" || d.UserCode == "" {
		return ErrFlow
	}
	f.deviceCode, f.userCode, f.interval = d.ID, d.UserCode, int(interval)
	out.VerificationURI, out.UserCode, out.Interval = "https://auth.openai.com/codex/device", d.UserCode, f.interval
	return nil
}

// OpenAI's device poll yields a PKCE grant, not a bearer token.
func (f *flow) exchange(ctx context.Context, form url.Values) (store.Credential, string, error) {
	if f.account.Engine == contract.EngineDSH {
		c, err := f.exchangeDSH(ctx, form.Get("code"))
		return c, "", err
	}
	if f.account.Engine != contract.EngineCodex || f.deviceCode == "" {
		return f.endpoint.exchange(ctx, form)
	}
	var poll struct {
		providerError
		Code     string `json:"authorization_code"`
		Verifier string `json:"code_verifier"`
	}
	status, err := post(ctx, f.endpoint.Guard, "https://auth.openai.com/api/accounts/deviceauth/token", form, true, &poll)
	// Pending responses need not have a JSON body.
	if status == http.StatusForbidden || status == http.StatusNotFound {
		return store.Credential{}, "", ErrPending
	}
	if err != nil {
		return store.Credential{}, "", err
	}
	if status != http.StatusOK || poll.code() != "" {
		return store.Credential{}, "", poll.rejection()
	}
	if poll.Code == "" || poll.Verifier == "" {
		return store.Credential{}, "", ErrFlow
	}
	return f.endpoint.exchange(ctx, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {f.endpoint.ClientID},
		"code": {poll.Code}, "code_verifier": {poll.Verifier},
		"redirect_uri": {"https://auth.openai.com/deviceauth/callback"},
	})
}
