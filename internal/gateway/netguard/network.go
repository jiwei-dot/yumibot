package netguard

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func validHost(host string, proxy bool) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == "" && (proxy || public(ip))
	}
	if !proxy && (!strings.Contains(host, ".") || strings.HasSuffix(host, ".localhost")) {
		return false
	}
	if len(host) > 253 || strings.Trim(host, "0123456789.") == "" {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func parseProxy(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") ||
		!validHost(strings.ToLower(u.Hostname()), true) || (u.Path != "" && u.EscapedPath() != "/") ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return nil, ErrDestination
	}
	if port, err := strconv.ParseUint(u.Port(), 10, 16); err != nil || port == 0 {
		return nil, ErrDestination
	}
	return u, nil
}

func extraHosts(hosts []string) (map[string]bool, error) {
	extra := make(map[string]bool)
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if !validHost(h, false) {
			return nil, ErrDestination
		}
		extra[h] = true
	}
	return extra, nil
}

func (g *Guard) SetExtraHosts(hosts []string) {
	extra, _ := extraHosts(hosts) // Invalid lists deny all extra destinations.
	g.network.Lock()
	defer g.network.Unlock()
	g.network.extra = extra
}

func (g *Guard) SetOutboundProxy(rawURL string) error {
	proxy, err := parseProxy(rawURL)
	if err != nil {
		return err
	}
	g.network.Lock()
	defer g.network.Unlock()
	g.network.setProxy(proxy)
	return nil
}

func (n *network) setProxy(proxy *url.URL) {
	for _, t := range n.tunnels {
		t.CloseIdleConnections()
	}
	n.tunnels = make(map[string]*http.Transport)
	n.proxy = proxy
}

// Configure validates both fields before persisting and publishing one snapshot.
// The caller serializes settings writes. No network lock is held during SQL.
func (g *Guard) Configure(hosts []string, raw string, persist func() error) error {
	proxy, err := parseProxy(raw)
	if err != nil {
		return err
	}
	extra, err := extraHosts(hosts)
	if err != nil {
		return err
	}
	if persist != nil {
		if err := persist(); err != nil {
			return err
		}
	}
	g.network.Lock()
	defer g.network.Unlock()
	g.network.extra = extra
	g.network.setProxy(proxy)
	return nil
}

// Tunnel to a checked numeric address, even with SOCKS. Keep the original
// hostname for Host, SNI and certificate verification. Separate connection
// pools prevent two origins sharing an IP from sharing a TLS connection.
func (g *Guard) tunnel(r *http.Request, proxy *url.URL) (*http.Response, error) {
	host := r.URL.Hostname()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	ips, err := g.resolve(ctx, host)
	cancel()
	if err != nil {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, err
	}
	n := g.network
	n.Lock()
	if n.proxy != proxy || !g.allowed(host) {
		n.Unlock()
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, ErrDestination
	}
	t := n.tunnels[host]
	if t == nil {
		d := &net.Dialer{Timeout: 15 * time.Second}
		t = &http.Transport{
			Proxy: http.ProxyURL(proxy), DialContext: d.DialContext,
			TLSClientConfig:     &tls.Config{ServerName: host},
			TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 2 * time.Minute,
			IdleConnTimeout: 90 * time.Second, MaxIdleConns: 64, MaxResponseHeaderBytes: 64 << 10,
		}
		if proxy.Scheme == "https" {
			// The outer TLS session authenticates the proxy independently.
			t.DialTLSContext = (&tls.Dialer{NetDialer: d}).DialContext
		}
		n.tunnels[host] = t
	}
	n.Unlock()
	pinned := r.Clone(r.Context())
	pinned.Host = r.URL.Host
	pinned.URL.Host = net.JoinHostPort(ips[0].Unmap().String(), "443")
	return t.RoundTrip(pinned)
}
