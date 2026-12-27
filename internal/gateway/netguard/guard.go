// Package netguard confines provider requests, including OAuth refreshes, to
// approved HTTPS destinations. The transport never uses environment proxies.
package netguard

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

var ErrDestination = errors.New("upstream destination denied")
var ErrTooLarge = errors.New("request too large")

type Guard struct {
	hosts     map[string]bool
	network   *network
	lookup    func(context.Context, string, string) ([]netip.Addr, error)
	transport http.RoundTripper
}

type network struct {
	sync.RWMutex
	extra   map[string]bool
	proxy   *url.URL
	tunnels map[string]*http.Transport
}

const defaults = "api.anthropic.com,api.deepseek.com,api.openai.com,api.x.ai,cli-chat-proxy.grok.com,generativelanguage.googleapis.com,cloudcode-pa.googleapis.com,chatgpt.com"

func New(hosts ...string) *Guard {
	g := &Guard{network: &network{}, hosts: make(map[string]bool), lookup: net.DefaultResolver.LookupNetIP}
	for _, host := range append(strings.Split(defaults, ","), hosts...) {
		host = strings.ToLower(strings.TrimSpace(host))
		if host != "" {
			g.hosts[host] = true
		}
	}
	g.transport = &http.Transport{
		DialContext: g.dial, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute, IdleConnTimeout: 90 * time.Second,
		MaxIdleConns: 64, MaxResponseHeaderBytes: 64 << 10,
	}
	return g
}

func (g *Guard) DefaultHosts() []string {
	return slices.Sorted(maps.Keys(g.hosts))
}

// WithHosts confines provider login hosts to the OAuth client while sharing
// live proxy settings and operator-approved destinations with inference.
func (g *Guard) WithHosts(hosts ...string) *Guard {
	child := New(append(g.DefaultHosts(), hosts...)...)
	child.network = g.network
	child.lookup = g.lookup
	return child
}

func (g *Guard) Client() *http.Client {
	return &http.Client{Transport: g, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (g *Guard) Validate(raw string) error {
	g.network.RLock()
	defer g.network.RUnlock()
	return g.validate(raw)
}

func (g *Guard) validate(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Opaque != "" || u.User != nil || strings.Contains(raw, "#") || u.RawQuery != "" || u.ForceQuery || !g.allowed(u.Hostname()) ||
		(u.Port() != "" && u.Port() != "443") || strings.HasSuffix(u.Host, ":") {
		return ErrDestination
	}
	return nil
}

func (g *Guard) allowed(host string) bool {
	host = strings.ToLower(host)
	if !g.hosts[host] && !g.network.extra[host] {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err != nil || public(ip)
}

var special = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("::/96"), netip.MustParsePrefix("fec0::/10"),
	netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:db8::/32"),
}

func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, prefix := range special {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func (g *Guard) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	g.network.RLock()
	allowed := g.allowed(host)
	g.network.RUnlock()
	if err != nil || port != "443" || !allowed {
		return nil, ErrDestination
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ips, err := g.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	// Pin the validated address. Never resolve the hostname a second time.
	var d net.Dialer
	for _, ip := range ips {
		conn, e := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if e == nil {
			return conn, nil
		}
		err = e
	}
	return nil, err
}

func (g *Guard) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	ips, err := g.lookup(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return nil, ErrDestination
	}
	for _, ip := range ips {
		if !public(ip) {
			return nil, ErrDestination
		}
	}
	return ips, nil
}

func (g *Guard) RoundTrip(r *http.Request) (*http.Response, error) {
	u := *r.URL
	u.RawQuery = "" // Proxy constructs the allowed query parameters itself.
	n := g.network
	n.RLock()
	valid := g.validate(u.String()) == nil && (r.Host == "" || r.Host == u.Host)
	proxy := n.proxy
	n.RUnlock()
	if !valid {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, ErrDestination
	}
	if proxy == nil {
		return g.transport.RoundTrip(r)
	}
	return g.tunnel(r, proxy)
}

func ReadBody(r *http.Request, max int64) ([]byte, error) {
	if max < 0 || r.ContentLength > max {
		return nil, ErrTooLarge
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, max+1))
	if int64(len(b)) > max {
		return nil, ErrTooLarge
	}
	return b, err
}
