package acp

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRelay(t *testing.T) {
	const target = "cloudcode-pa.googleapis.com:443"
	calls := make(chan string, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- r.Host
		if r.Method != "CONNECT" || r.Host != target || r.Header.Get("Proxy-Authorization") != basic("operator", "password") {
			t.Error("bad upstream CONNECT")
			w.WriteHeader(403)
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
		io.Copy(conn, rw.Reader)
	}))
	defer upstream.Close()
	dir := testSlot(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	proxy, closeRelay, err := startRelay(ctx, dir, strings.Replace(upstream.URL, "http://", "http://operator:password@", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer closeRelay()
	u, _ := url.Parse(proxy)
	pass, _ := u.User.Password()
	if u.Host != "127.0.0.1:8080" || strings.Contains(proxy, "password") || len(pass) < 20 {
		t.Fatal("bad proxy secret")
	}
	auth := basic("acp", pass)
	path := filepath.Join(dir, ".acp-proxy.sock")
	connect := func(method, addr, header string, status int) net.Conn {
		t.Helper()
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(2 * time.Second))
		fmt.Fprintf(c, "%s %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: %s\r\n\r\n", method, addr, target, header)
		resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: method})
		if err != nil || resp.StatusCode != status {
			t.Fatal(addr, err, resp)
		}
		return c
	}
	connect("CONNECT", target, "bad", 407).Close()
	for _, addr := range []string{"127.0.0.1:9091", "192.168.0.1:443", "[::1]:443", "cloudcode-pa.googleapis.com:80", "api.openai.com:443", "cloudcode-pa.googleapis.com.evil:443"} {
		connect("CONNECT", addr, auth, 403).Close()
	}
	connect("GET", "https://"+target+"/", auth, 403).Close()
	if len(calls) != 0 {
		t.Fatal("forbidden tunnel reached upstream")
	}
	c := connect("CONNECT", target, auth, 200)
	defer c.Close()
	io.WriteString(c, "hello")
	b := make([]byte, 5)
	if _, err = io.ReadFull(c, b); err != nil || string(b) != "hello" || len(calls) != 1 {
		t.Fatal(err, string(b))
	}
	cancel()
	if _, err = c.Read(b); err == nil || os.IsTimeout(err) {
		t.Fatal("revocation left tunnel open")
	}
}

func TestDirectDNSPolicy(t *testing.T) {
	public := netip.MustParseAddr("8.8.8.8")
	if !publicIPs([]netip.Addr{public}) || publicIPs(nil) {
		t.Fatal("public IP policy")
	}
	for _, addr := range []string{"127.0.0.1", "172.17.0.1", "::1", "::ffff:192.168.1.2", "198.18.0.2", "169.254.169.254", "fc00::1"} {
		if publicIPs([]netip.Addr{public, netip.MustParseAddr(addr)}) {
			t.Fatal(addr)
		}
	}
}

// Opt-in smoke test against the pinned image. Everything runs with a new
// empty slot and a rejecting local proxy, with no real Google credentials.
func TestDockerRelay(t *testing.T) {
	image := os.Getenv("ACP_TEST_IMAGE")
	if image == "" {
		t.Skip("set ACP_TEST_IMAGE to a locally built worker")
	}
	calls := make(chan string, 8)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- r.Host
		w.WriteHeader(403)
	}))
	defer upstream.Close()
	dir := testSlot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	r := Runner{Image: image, OutboundProxy: func() (string, error) { return upstream.URL, nil }}
	err := r.withClient(ctx, dir, nil, func(c *client) error {
		var init struct{ ProtocolVersion int }
		if err := c.call("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}}, &init); err != nil || init.ProtocolVersion != 1 {
			return ErrProtocol
		}
		out, err := exec.CommandContext(ctx, "docker", "ps", "--filter", "volume="+dir, "--format", "{{.ID}}").Output()
		if err != nil || len(strings.Fields(string(out))) != 1 {
			return fmt.Errorf("worker lookup failed: %q", out)
		}
		id := strings.TrimSpace(string(out))
		for _, host := range []string{"127.0.0.1:9091", "cloudcode-pa.googleapis.com:443"} {
			out, err = exec.CommandContext(ctx, "docker", "exec", id, "curl", "-s", "--max-time", "3", "-o", "/dev/null", "-w", "%{http_connect}", "https://"+host).Output()
			if err == nil || host == "127.0.0.1:9091" && string(out) != "403" || host == "cloudcode-pa.googleapis.com:443" && string(out) != "502" {
				return fmt.Errorf("unexpected CONNECT response %q to %s", out, host)
			}
		}
		return nil
	})
	if err != nil || len(calls) != 1 || <-calls != "cloudcode-pa.googleapis.com:443" {
		t.Fatal("docker smoke test failed", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".acp-proxy.sock")); !os.IsNotExist(err) {
		t.Fatal("socket leaked")
	}
}
