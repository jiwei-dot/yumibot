package acp

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/jiwei/agent-sandbox/internal/gateway/netguard"
)

var destinations = []string{
	"cloudcode-pa.googleapis.com", "daily-cloudcode-pa.googleapis.com",
	"generativelanguage.googleapis.com", "oauth2.googleapis.com", "accounts.google.com",
}
var guard = netguard.New(destinations...)

type relay struct {
	auth  string
	proxy *url.URL
}

func basic(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

// The gateway listens on a Unix socket inside the only mounted directory.
// The worker has no bridge interface or default route, even if the agent
// ignores HTTP_PROXY. A fresh secret also invalidates stale proxy URLs.
func startRelay(ctx context.Context, dir, upstream string) (string, func(), error) {
	password := rand.Text()
	handler := &relay{auth: basic("acp", password)}
	if upstream != "" {
		if netguard.New().SetOutboundProxy(upstream) != nil {
			return "", nil, netguard.ErrDestination
		}
		handler.proxy, _ = url.Parse(upstream)
	}
	// Use a short descriptor path even when the database lives deep in a worktree.
	d, err := os.Open(dir)
	if err != nil {
		return "", nil, err
	}
	path := fmt.Sprintf("/proc/self/fd/%d/.acp-proxy.sock", d.Fd())
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSocket != 0 {
		os.Remove(path)
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		d.Close()
		return "", nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	go srv.Serve(listener)
	return "http://acp:" + password + "@127.0.0.1:8080", func() {
		cancel()
		srv.Close()
		listener.Close()
		d.Close()
	}, nil
}

func (h *relay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Proxy-Authorization")), []byte(h.auth)) != 1 {
		w.Header().Set("Proxy-Authenticate", `Basic realm="acp"`)
		w.WriteHeader(http.StatusProxyAuthRequired)
		return
	}
	host, port, err := net.SplitHostPort(r.Host)
	if r.Method != "CONNECT" || r.RequestURI != r.Host || err != nil || port != "443" ||
		!slices.Contains(destinations, host) || guard.Validate("https://"+r.Host) != nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	upstream, err := h.dial(r.Context(), host)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	client, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	// Server.Close does not own hijacked connections.
	stop := context.AfterFunc(r.Context(), func() { client.Close(); upstream.Close() })
	defer stop()
	if _, err = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	go func() { io.Copy(upstream, rw.Reader); upstream.Close() }()
	io.Copy(client, upstream)
}

func publicIPs(ips []netip.Addr) bool {
	for _, ip := range ips {
		host := ip.Unmap().String()
		// Validate each literal with netguard's public-address rules, then dial
		// that exact address without another hostname lookup.
		if netguard.New(host).Validate("https://"+net.JoinHostPort(host, "443")) != nil {
			return false
		}
	}
	return len(ips) > 0
}

func (h *relay) dial(parent context.Context, host string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	var d net.Dialer
	if h.proxy == nil {
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil || !publicIPs(ips) {
			return nil, netguard.ErrDestination
		}
		for _, ip := range ips {
			var conn net.Conn
			conn, err = d.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), "443"))
			if err == nil {
				return conn, nil
			}
		}
		return nil, err
	}
	// Match netguard's remote DNS policy for trusted operator proxies.
	p := h.proxy
	conn, err := d.DialContext(ctx, "tcp", p.Host)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	switch p.Scheme {
	case "socks5":
		err = socksConnect(conn, p.User, host)
	default:
		tunnel := conn
		if p.Scheme == "https" {
			tunnel = tls.Client(conn, &tls.Config{ServerName: p.Hostname()})
		}
		err = httpConnect(tunnel, p.User, host)
		if err == nil {
			tunnel.SetDeadline(time.Time{})
			return tunnel, nil
		}
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	conn.SetDeadline(time.Time{})
	return conn, nil
}

func httpConnect(conn net.Conn, user *url.Userinfo, host string) error {
	addr := net.JoinHostPort(host, "443")
	req := &http.Request{Method: "CONNECT", URL: &url.URL{Host: addr}, Host: addr, Header: make(http.Header)}
	if user != nil {
		pass, _ := user.Password()
		req.Header.Set("Proxy-Authorization", basic(user.Username(), pass))
	}
	if err := req.Write(conn); err != nil {
		return err
	}
	resp, err := http.ReadResponse(bufio.NewReader(io.LimitReader(conn, 32<<10)), req)
	if err != nil || resp.StatusCode != 200 {
		return netguard.ErrDestination
	}
	return nil
}

// RFC 1928 domain-name CONNECT, with optional RFC 1929 authentication.
func socksConnect(c net.Conn, user *url.Userinfo, host string) error {
	exchange := func(request []byte, want byte) bool {
		var reply [2]byte
		_, err := c.Write(request)
		if err != nil {
			return false
		}
		_, err = io.ReadFull(c, reply[:])
		return err == nil && reply == [2]byte{request[0], want}
	}
	if user != nil {
		u := user.Username()
		p, _ := user.Password()
		if len(u) > 255 || len(p) > 255 || !exchange([]byte{5, 1, 2}, 2) {
			return netguard.ErrDestination
		}
		auth := append([]byte{1, byte(len(u))}, u...)
		auth = append(auth, byte(len(p)))
		if !exchange(append(auth, p...), 0) {
			return netguard.ErrDestination
		}
	} else if !exchange([]byte{5, 1, 0}, 0) {
		return netguard.ErrDestination
	}
	req := append([]byte{5, 1, 0, 3, byte(len(host))}, host...)
	if !exchange(append(req, 1, 187), 0) {
		return netguard.ErrDestination
	}
	var tail [2]byte
	if _, err := io.ReadFull(c, tail[:]); err != nil {
		return err
	}
	n := map[byte]int{1: 4, 4: 16}[tail[1]]
	if tail[1] == 3 {
		if _, err := io.ReadFull(c, tail[:1]); err != nil {
			return err
		}
		n = int(tail[0])
	}
	if n == 0 {
		return netguard.ErrDestination
	}
	_, err := io.CopyN(io.Discard, c, int64(n+2))
	return err
}
