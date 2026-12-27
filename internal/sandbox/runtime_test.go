package sandbox

import (
	"io"
	"net"
	"testing"
	"time"
)

func TestDesktopAuthentication(t *testing.T) {
	authenticateDesktop(t, "\x02\x01\x02")
}

func authenticateDesktop(t *testing.T, securityTypes string) (net.Conn, net.Conn) {
	t.Helper()
	desktop, host := net.Pipe()
	t.Cleanup(func() {
		desktop.Close()
		host.Close()
	})
	desktop.SetDeadline(time.Now().Add(3 * time.Second))
	done := make(chan error, 1)
	go func() { done <- authenticateVNC(host, "password-extra") }()
	// RFB password authentication uses the first eight characters only.
	const response = "\x45\x35\x2a\x48\x95\x27\xdb\x48\x8f\xb5\x3d\x04\x7f\xef\x27\x8a"
	for _, pair := range [][2]string{
		{rfbVersion, rfbVersion},
		{securityTypes, "\x02"},
		{"abcdefghijklmnop", response},
	} {
		if _, err := io.WriteString(desktop, pair[0]); err != nil || expect(desktop, pair[1]) != nil {
			t.Fatal("unexpected RFB negotiation")
		}
	}
	if _, err := desktop.Write([]byte{0, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return desktop, host
}

func TestBrowserRFBBridge(t *testing.T) {
	desktop, host := net.Pipe()
	defer desktop.Close()
	browser := connectBrowser(t, host)
	desktop.SetDeadline(time.Now().Add(3 * time.Second))
	if err := expect(desktop, "\x01"); err != nil {
		t.Fatal("missing ClientInit")
	}
	if _, err := io.WriteString(desktop, "frame"); err != nil || expect(browser, "frame") != nil {
		t.Fatal("desktop data did not reach browser")
	}
}

func connectBrowser(t *testing.T, host net.Conn) net.Conn {
	t.Helper()
	browser, local := net.Pipe()
	t.Cleanup(func() { browser.Close() })
	browser.SetDeadline(time.Now().Add(3 * time.Second))
	go bridgeVNC(local, host)
	for _, pair := range [][2]string{
		{rfbVersion, rfbVersion},
		{"\x01\x01", "\x01"},
		{"\x00\x00\x00\x00", "\x01"},
	} {
		if err := expect(browser, pair[0]); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(browser, pair[1]); err != nil {
			t.Fatal(err)
		}
	}
	return browser
}
