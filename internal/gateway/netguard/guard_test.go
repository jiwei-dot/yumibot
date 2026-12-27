package netguard

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
)

func TestProxyPolicy(t *testing.T) {
	g := New("up.example")
	for _, raw := range []string{"http://up.example", "https://up.example:8080", "https://up.example.evil", "https://foo@up.example", "https://up.example/?key=abc", "//up.example", "file:///etc/passwd", "https://up.example@private.test"} {
		if g.Validate(raw) == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if g.Validate("https://up.example/v1") != nil {
		t.Fatal("allowed URL rejected")
	}
	for _, s := range []string{"127.0.0.1", "10.0.0.1", "172.31.0.1", "192.168.0.1", "169.254.169.254", "0.0.0.0", "224.0.0.1", "::", "::1", "fc00::1", "fe80::1", "ff02::1", "::ffff:127.0.0.1", "64:ff9b::a00:1", "100.100.100.200"} {
		host := s
		if strings.Contains(s, ":") {
			host = "[" + s + "]"
		}
		if New(s).Validate("https://"+host) == nil {
			t.Errorf("allowed literal %s", s)
		}
		g.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr(s)}, nil
		}
		if _, err := g.dial(t.Context(), "tcp", "up.example:443"); !errors.Is(err, ErrDestination) {
			t.Fatalf("unsafe DNS answer %s: %v", s, err)
		}
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRedirectAndLimit(t *testing.T) {
	g := New("up.example")
	calls := 0
	g.transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 307, Header: http.Header{"Location": {"https://up.example/next"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	resp, err := g.Client().Get("https://up.example")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if calls != 1 || resp.StatusCode != 307 {
		t.Fatal("followed redirect")
	}
	for _, n := range []int64{-1, 5} {
		r := httptest.NewRequest("POST", "/", strings.NewReader("12345"))
		r.ContentLength = n
		if _, err = ReadBody(r, 4); err != ErrTooLarge {
			t.Fatalf("body limit: %v", err)
		}
	}
}

func TestProxyTunnelAllowsHostAndBlocksUnlisted(t *testing.T) {
	g := New()
	g.SetExtraHosts([]string{"up.example"})
	proxyCalls := make(chan string, 5)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyCalls <- r.Method + " " + r.Host
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	for _, raw := range []string{"http://proxy.example", "ftp://proxy.example:21", "http://:88", "https://proxy.example:65536", "socks5://proxy.example:0", "https://proxy.example:443/x", "http://proxy.example:80?x=y", "http://proxy.example:80#bad"} {
		if g.SetOutboundProxy(raw) == nil {
			t.Error("accepted", raw)
		}
	}
	for _, raw := range []string{"https://proxy.example:443", "socks5://127.0.0.1:1080", server.URL} {
		if err := g.SetOutboundProxy(raw); err != nil {
			t.Fatal(err)
		}
	}
	for _, host := range []string{"*.example", "bad path", "10.1.1.1", "localhost", "a..b", "example.com:8080", "http://host.example"} {
		if g.Configure([]string{host}, "", nil) == nil {
			t.Fatal("accepted", host)
		}
	}
	for _, raw := range []string{"http://up.example", "https://evil.example", "https://127.0.0.1", "https://198.18.0.14"} {
		if _, err := g.Client().Get(raw); !errors.Is(err, ErrDestination) {
			t.Fatal(raw, err)
		}
	}
	if len(proxyCalls) != 0 {
		t.Fatal("invalid host reached proxy")
	}
	// Even if local DNS returns a fake-IP (198.18.0.14), the allowlisted host
	// tunnels by hostname so the operator proxy resolves DNS remotely.
	g.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("198.18.0.14")}, nil
	}
	if _, err := g.Client().Get("https://up.example"); err == nil || len(proxyCalls) != 1 || <-proxyCalls != "CONNECT up.example:443" {
		t.Fatal("CONNECT did not forward allowlisted hostname", err)
	}
	if err := g.SetOutboundProxy(""); err != nil {
		t.Fatal(err)
	}
	if g.network.proxy != nil {
		t.Fatal("proxy still enabled")
	}
}

func TestNetworkUpdatesConcurrent(t *testing.T) {
	g := New()
	auth := g.WithHosts("auth.example")
	if g.Validate("https://auth.example") == nil || auth.Validate("https://auth.example") != nil {
		t.Fatal("login policy leaked")
	}
	g.lookup = func(context.Context, string, string) ([]netip.Addr, error) { return nil, ErrDestination }
	g.transport = transportFunc(func(r *http.Request) (*http.Response, error) { return nil, ErrDestination })
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			g.SetExtraHosts([]string{"up.example"})
			g.SetOutboundProxy("http://127.0.0.1:8118")
			g.Client().Get("https://up.example")
			g.SetExtraHosts(nil)
			auth.Validate("https://up.example")
			g.SetOutboundProxy("")
		})
	}
	wg.Wait()
}
