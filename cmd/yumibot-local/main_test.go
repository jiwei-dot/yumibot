package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/localbridge"
)

func configPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	t.Setenv("HOME", dir)
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(base, "yumibot-local", "device.json")
}

func TestPairAndRevocation(t *testing.T) {
	config := configPath(t)
	var connects atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/local/exchange":
			var body map[string]string
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body["token"] != "pair-secret" || body["name"] != "My Mac" || body["platform"] != runtime.GOOS {
				t.Error("bad exchange request")
			}
			io.WriteString(w, `{"device_id":"d","device_token":"device-secret","name":"My Mac"}`)
		case "/api/local/connect":
			if r.Header.Get("Authorization") != "Bearer device-secret" {
				t.Error("wrong bearer")
			}
			if connects.Add(1) == 1 {
				w.WriteHeader(401)
			} else {
				w.WriteHeader(403)
			}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer s.Close()
	out, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	prev := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = prev }()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if err := run(ctx, []string{"pair", "--server", s.URL, "--token", "pair-secret", "--name", "My Mac"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	var got credential
	want := credential{Server: s.URL, DeviceID: "d", Token: "device-secret", Name: "My Mac"}
	if json.Unmarshal(data, &got) != nil || got != want || strings.Contains(string(data), "pair-secret") {
		t.Fatal("wrong saved credential")
	}
	info, err := os.Stat(config)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
	for range 2 {
		if err := run(ctx, []string{"connect"}); err == nil || !strings.Contains(err.Error(), "revoked") {
			t.Fatalf("authorization failure: %v", err)
		}
	}
	if connects.Load() != 2 {
		t.Fatal("retried revoked credential")
	}
	output, err := os.ReadFile(out.Name())
	if err != nil || strings.Contains(string(output), "secret") {
		t.Fatal("secret in stdout")
	}
}

func TestOneShotConnect(t *testing.T) {
	configPath(t)
	var paired atomic.Int32
	connected := make(chan []contract.LocalRoot, 2)
	hub := localbridge.NewHub(localbridge.OnDeviceEvent(func(_, _ string, online bool, roots []contract.LocalRoot) {
		if online {
			connected <- roots
		}
	}))
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/local/exchange" {
			paired.Add(1)
			io.WriteString(w, `{"device_id":"d","device_token":"secret"}`)
			return
		}
		if r.URL.Path != "/api/local/connect" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("bad request")
			w.WriteHeader(401)
			return
		}
		hub.ServeDeviceWS(w, r, "u", "d")
	}))
	defer s.Close()
	if err := run(t.Context(), []string{"connect", "--server", s.URL, "--token", "pair", "--mount", "bad="}); err == nil || paired.Load() != 0 {
		t.Fatal("invalid mount consumed token")
	}
	for _, force := range []bool{false, true} {
		args := []string{"connect", "--mount", "a=" + t.TempDir(), "--mount", "b=" + t.TempDir() + ":ro"}
		if force {
			args = append(args, "--read-only")
		} else {
			args = append(args, "--server", s.URL, "--token", "pair")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		done := make(chan error, 1)
		go func() { done <- run(ctx, args) }()
		select {
		case roots := <-connected:
			if len(roots) != 2 || roots[0].Name != "a" || roots[1].Name != "b" || roots[1].AccessMode != contract.WorkspaceReadOnly || (roots[0].AccessMode == contract.WorkspaceReadOnly) != force {
				t.Errorf("bad mounts: %+v", roots)
			}
		case err := <-done:
			cancel()
			t.Fatalf("early return: %v", err)
		case <-ctx.Done():
			cancel()
			t.Fatal("no connection")
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	if paired.Load() != 1 {
		t.Fatal("saved credentials not reused")
	}
}

func TestServerURLAndRedirects(t *testing.T) {
	for _, raw := range []string{"", "http://remote.example", "file:///local", "https://user:pass@example.org", "https://host/?token=x", "ws://host"} {
		if _, err := serverURL(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, raw := range []string{"https://example.com/", "http://localhost:1234", "http://[::1]:8000"} {
		if _, err := serverURL(raw); err != nil {
			t.Error(err)
		}
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			t.Error("pair token forwarded")
			return
		}
		http.Redirect(w, r, "/redirect", 307)
	}))
	defer s.Close()
	if _, err := pair(t.Context(), s.URL, "secret", "name"); err == nil {
		t.Fatal("accepted redirect")
	}
}
