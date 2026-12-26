package netguard

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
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
