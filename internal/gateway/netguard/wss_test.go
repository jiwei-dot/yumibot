package netguard

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

func TestWSSPolicy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	g := New("8.8.8.8", "127.0.0.1", "198.18.0.1")
	g.SetExtraHosts([]string{"custom.example"})
	for _, raw := range []string{
		"wss://dashscope.aliyuncs.com/api-ws/v1/realtime?model=qwen", "wss://dashscope-intl.aliyuncs.com",
		"wss://ws.cn-beijing.maas.aliyuncs.com", "wss://ws.ap-southeast-1.maas.aliyuncs.com",
		"wss://custom.example:443",
	} {
		if g.ValidateWSS(raw) != nil {
			t.Error("denied", raw)
		}
	}
	g.SetExtraHosts(nil)
	for _, raw := range []string{
		"wss://127.0.0.1", "wss://198.18.0.1", "wss://8.8.8.8", "wss://[::1]", "wss://custom.example",
		"ws://dashscope.aliyuncs.com", "https://dashscope.aliyuncs.com", "wss://dashscope.aliyuncs.com:8080",
		"wss://key@dashscope.aliyuncs.com", "wss://dashscope.aliyuncs.com.evil.org",
		"wss://evilmaas.aliyuncs.com", "wss://x..maas.aliyuncs.com", "wss://evil.org",
		"wss://dashscope.aliyuncs.com?api_key=x", "wss://dashscope.aliyuncs.com#x",
	} {
		if g.ValidateWSS(raw) == nil {
			t.Error("allowed", raw)
		}
	}
	g.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("198.18.0.1")}, nil
	}
	if _, err := g.DialWSS(t.Context(), "wss://dashscope.aliyuncs.com", nil); !errors.Is(err, ErrDestination) {
		t.Fatal("unsafe DNS or ambient proxy", err)
	}
}

func TestWSSTunnel(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := websocket.Upgrader{}
		c, err := u.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		c.WriteMessage(websocket.TextMessage, []byte("verified"))
	}))
	defer upstream.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Host != "example.com:443" || r.Header.Get("Authorization") != "" || r.Header.Get("Proxy-Authorization") == "" {
			t.Error("unexpected CONNECT")
			w.WriteHeader(403)
			return
		}
		remote, err := net.Dial("tcp", upstream.Listener.Addr().String())
		if err != nil {
			t.Error(err)
			return
		}
		defer remote.Close()
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer client.Close()
		io.WriteString(client, "HTTP/1.1 200 OK\r\n\r\n")
		go io.Copy(remote, client)
		io.Copy(client, remote)
	}))
	defer proxy.Close()
	g := New()
	g.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		t.Error("local DNS")
		return nil, ErrDestination
	}
	if err := g.Configure([]string{"example.com"}, strings.Replace(proxy.URL, "://", "://user:pw@", 1), nil); err != nil {
		t.Fatal(err)
	}
	const endpoint = "wss://example.com/realtime"
	if _, err := g.DialWSS(t.Context(), endpoint, nil); err == nil {
		t.Fatal("trusted unknown certificate")
	}
	d, err := g.wssDialer(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	d.TLSClientConfig.RootCAs = x509.NewCertPool()
	d.TLSClientConfig.RootCAs.AddCert(upstream.Certificate())
	c, _, err := d.DialContext(t.Context(), endpoint, http.Header{"Authorization": {"Bearer only-inside-tls"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, b, err := c.ReadMessage(); err != nil || string(b) != "verified" {
		t.Fatal("tunnel failed", err)
	}
}
