package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/gateway/store"
)

const DSHVersion = "0.2.2-rc.5"

type dshData struct {
	AuthorizeURL string `json:"authorize_url"`
	Token        string `json:"token"`
}

func (f *flow) dshPost(ctx context.Context, endpoint string, fields map[string]string) (dshData, error) {
	g := f.endpoint.Guard
	if g.Validate(endpoint) != nil {
		return dshData{}, failure("upstream_blocked")
	}
	body, _ := json.Marshal(fields)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return dshData{}, ErrFlow
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Client-Platform", "web")
	req.Header.Set("X-Client-Version", DSHVersion)
	req.Header.Set("X-Client-Locale", "en_US")
	req.Header.Set("X-Client-Timezone-Offset", "0")
	req.Header.Set("X-Client-Bundle-Id", "")
	resp, err := g.Client().Do(req)
	if err != nil {
		return dshData{}, failure("network_unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return dshData{}, failure("rate_limited")
	}
	if resp.StatusCode != http.StatusOK {
		return dshData{}, ErrFlow
	}
	var result struct {
		Code *int `json:"code"`
		Data struct {
			Code  *int    `json:"biz_code"`
			Grant dshData `json:"biz_data"`
		} `json:"data"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 || json.Unmarshal(raw, &result) != nil ||
		result.Code == nil || *result.Code != 0 || result.Data.Code == nil || *result.Data.Code != 0 {
		return dshData{}, ErrFlow
	}
	return result.Data.Grant, nil
}

func (f *flow) startDSH(ctx context.Context, challenge string, out *Started) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	data, err := f.dshPost(ctx, "https://platform.deepseek.com/auth-api/v0/dsh/auth_init", map[string]string{
		"code_challenge": challenge, "code_challenge_method": "S256", "state": f.state,
		"redirect_uri": f.redirect, "locale": "en_US", "login_source": "web",
	})
	if err != nil {
		return err
	}
	u, err := url.Parse(data.AuthorizeURL)
	if err != nil || u.User != nil || strings.Contains(data.AuthorizeURL, "#") ||
		u.Scheme+"://"+u.Host+u.EscapedPath() != defaults[contract.EngineDSH].authorize {
		return failure("upstream_blocked")
	}
	out.AuthorizeURL, out.State = data.AuthorizeURL, f.state
	return nil
}

func (f *flow) exchangeDSH(ctx context.Context, code string) (store.Credential, error) {
	data, err := f.dshPost(ctx, f.endpoint.Endpoint, map[string]string{
		"code": code, "code_verifier": f.verifier, "redirect_uri": f.redirect,
		"device_id": uuid.NewString(), "device_model": "linux-x64", "os_version": "linux",
	})
	if err != nil {
		return store.Credential{}, err
	}
	if strings.TrimSpace(data.Token) == "" {
		return store.Credential{}, failure("invalid_grant")
	}
	return store.Credential{AccessToken: data.Token}, nil
}
