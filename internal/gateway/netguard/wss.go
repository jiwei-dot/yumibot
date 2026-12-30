package netguard

import (
	"context"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

func (g *Guard) ValidateWSS(raw string) error {
	_, err := g.wssDialer(raw)
	return err
}

// Restrict the extra built-ins to realtime. A child shares the live network
// configuration and reuses dial's DNS checks and address pinning.
func (g *Guard) wssDialer(raw string) (*websocket.Dialer, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "wss" || u.User != nil || u.Opaque != "" || strings.Contains(raw, "#") ||
		strings.Contains(u.Host, "[") || strings.HasSuffix(u.Host, ":") || (u.Port() != "" && u.Port() != "443") {
		return nil, ErrDestination
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || (u.RawQuery != "" && (len(q) != 1 || len(q["model"]) != 1 || q.Get("model") == "")) {
		return nil, ErrDestination
	}
	host := strings.ToLower(u.Hostname())
	if _, err := netip.ParseAddr(host); err == nil || !validHost(host, false) {
		return nil, ErrDestination
	}
	if host == "dashscope.aliyuncs.com" || host == "dashscope-intl.aliyuncs.com" || strings.HasSuffix(host, ".maas.aliyuncs.com") {
		g = g.WithHosts(host)
	}
	g.network.RLock()
	defer g.network.RUnlock()
	if !g.allowed(host) {
		return nil, ErrDestination
	}
	d := &websocket.Dialer{NetDialContext: g.dial, HandshakeTimeout: 8 * time.Second}
	if proxy := g.network.proxy; proxy != nil {
		t := proxyTransport(host, proxy)
		d.Proxy, d.NetDialContext, d.TLSClientConfig = t.Proxy, t.DialContext, t.TLSClientConfig
		if proxy.Scheme == "https" {
			// Gorilla implements HTTP CONNECT. Wrap the proxy hop in its
			// own verified TLS session before sending the CONNECT request.
			connect := *proxy
			connect.Scheme = "http"
			d.Proxy, d.NetDialContext = http.ProxyURL(&connect), t.DialTLSContext
		}
	}
	return d, nil
}

func (g *Guard) DialWSS(ctx context.Context, raw string, headers http.Header) (*websocket.Conn, error) {
	d, err := g.wssDialer(raw)
	if err != nil {
		return nil, err
	}
	conn, resp, err := d.DialContext(ctx, raw, headers)
	if err != nil && resp != nil {
		resp.Body.Close()
	}
	return conn, err
}
