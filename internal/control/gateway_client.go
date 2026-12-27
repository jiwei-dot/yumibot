// Package control orchestrates sandbox runs using the C1 and C2 contracts.
package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
)

type internalClient struct {
	base, token string
	client      *http.Client
}

func newInternalClient(base, token string) internalClient {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		ResponseHeaderTimeout: 15 * time.Second,
		DialContext:           dialer.DialContext,
		IdleConnTimeout:       time.Minute,
	}
	if strings.HasPrefix(base, "unix://") || strings.HasPrefix(base, "/") {
		socket := strings.TrimPrefix(base, "unix://")
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		}
		base = "http://localhost"
	}
	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return internalClient{strings.TrimRight(base, "/"), token, client}
}

func (c internalClient) request(ctx context.Context, method, path string, in any, accept string) (io.ReadCloser, error) {
	if strings.TrimSpace(c.token) == "" {
		return nil, errors.New("missing internal authentication")
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", accept)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		resp.Body.Close()
		// The remote response may echo credentials.
		return nil, fmt.Errorf("internal RPC returned HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func (c internalClient) call(ctx context.Context, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body, err := c.request(ctx, method, path, in, "application/json")
	if err != nil {
		return err
	}
	defer body.Close()
	if out == nil {
		_, err = io.Copy(io.Discard, io.LimitReader(body, 4096))
		return err
	}
	return json.NewDecoder(io.LimitReader(body, 16<<20)).Decode(out)
}

type GatewayClient struct{ internalClient }

var _ contract.GatewayControlClient = (*GatewayClient)(nil)

// NewGatewayClient accepts a loopback URL or unix:///absolute/socket/path.
func NewGatewayClient(endpoint, secret string) *GatewayClient {
	return &GatewayClient{newInternalClient(endpoint, secret)}
}

func (c *GatewayClient) IssueLease(ctx context.Context, req contract.LeaseRequest) (out contract.Lease, err error) {
	err = c.call(ctx, http.MethodPost, "/control/leases", req, &out)
	return
}

func (c *GatewayClient) VerifyLease(ctx context.Context, token string, scope contract.LeaseScope) (out contract.LeaseClaims, err error) {
	err = c.call(ctx, http.MethodPost, "/control/leases/verify", map[string]any{"token": token, "required_scope": scope}, &out)
	return
}

func (c *GatewayClient) RevokeTree(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/control/leases/revoke-tree", map[string]string{"turn_id": id}, nil)
}

func (c *GatewayClient) SyncUserQuota(ctx context.Context, userID string, quota contract.UserQuota) error {
	return c.call(ctx, http.MethodPut, "/control/quotas/"+url.PathEscape(userID), quota, nil)
}

func (c *GatewayClient) QueryUsage(ctx context.Context, filter contract.UsageFilter) (out contract.UsageSummary, err error) {
	err = c.call(ctx, http.MethodPost, "/control/usage/query", filter, &out)
	return
}
