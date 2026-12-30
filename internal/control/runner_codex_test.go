package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func liveClientSpec() contract.LiveCodexSpec {
	return contract.LiveCodexSpec{
		TurnID: "turn", RootTurnID: "root", GatewayURL: "http://gateway/openai/v1",
		RealtimeURL: "ws://control/internal/live/realtime/ticket", ProxyLease: "private",
	}
}

// Exercise the actual authenticated runner across the package boundary.
// Only the Codex binary is replaced, with a line-oriented echo process.
func TestRunnerClientLiveCodex(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "turn-runner")
	if output, err := exec.Command("go", "build", "-o", bin, "../../cmd/turn-runner").CombinedOutput(); err != nil {
		t.Fatalf("build runner: %v: %s", err, output)
	}
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nexec cat\n"), 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	cmd := exec.Command(bin, "-listen", addr, "-workspace", dir)
	cmd.Env = []string{"RUNNER_TOKEN=runner", "PATH=" + dir, "HOME=" + dir}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := NewRunnerClient("http://"+addr, "runner")
	for client.Health(ctx) != nil {
		if ctx.Err() != nil {
			t.Fatal("runner did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stream, err := client.OpenLiveCodex(ctx, liveClientSpec())
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if stream.Send(json.RawMessage(`{}{}`)) == nil || stream.Send(make(json.RawMessage, contract.LiveCodexMaxFrame+1)) == nil {
		t.Fatal("invalid send accepted")
	}
	for i := range 3 {
		frame := fmt.Sprintf("{\n\"id\":%d,\n\"method\":\"test\"}", i)
		if err := stream.Send(json.RawMessage(frame)); err != nil {
			t.Fatal(err)
		}
		got, err := stream.Recv()
		if err != nil || string(got) != strings.ReplaceAll(frame, "\n", "") {
			t.Fatalf("frame %d: %q, %v", i, got, err)
		}
	}
	// A burst longer than the runner's queue must preserve frame boundaries.
	for i := range 64 {
		if err := stream.Send(json.RawMessage(fmt.Sprintf(`{"id":%d}`, i))); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 64 {
		got, err := stream.Recv()
		if err != nil || string(got) != fmt.Sprintf(`{"id":%d}`, i) {
			t.Fatalf("burst frame %d: %q, %v", i, got, err)
		}
	}
	if err := client.KillTree(ctx, "root"); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err == nil || ctx.Err() != nil {
		t.Fatalf("stream did not end after kill-tree: %v", err)
	}
	if stream.Close() != nil || stream.Send(json.RawMessage(`{}`)) == nil {
		t.Fatal("stream did not stay closed")
	}
}

func TestLiveCodexCancel(t *testing.T) {
	for _, mode := range []string{"cancel", "close", "invalid", "oversize"} {
		t.Run(mode, func(t *testing.T) {
			done := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				rc := http.NewResponseController(w)
				var got contract.LiveCodexSpec
				if r.Proto != "HTTP/1.1" || r.Method != "POST" || r.URL.Path != "/live/codex" ||
					r.Header.Get("Authorization") != "Bearer runner" || rc.EnableFullDuplex() != nil ||
					json.NewDecoder(r.Body).Decode(&got) != nil || got != liveClientSpec() {
					t.Error("invalid live request")
					w.WriteHeader(400)
					return
				}
				switch mode {
				case "invalid":
					fmt.Fprintln(w, "private")
				case "oversize":
					fmt.Fprintln(w, `{"x":"`+strings.Repeat("x", contract.LiveCodexMaxFrame)+`"}`)
				}
				rc.Flush()
				io.Copy(io.Discard, r.Body)
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			stream, err := NewRunnerClient(srv.URL, "runner").OpenLiveCodex(ctx, liveClientSpec())
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			received := make(chan error, 1)
			go func() {
				_, err := stream.Recv()
				received <- err
			}()
			switch mode {
			case "close":
				stream.Close()
			case "cancel":
				cancel()
			}
			select {
			case err := <-received:
				if err == nil || strings.Contains(err.Error(), "private") {
					t.Fatalf("unexpected receive result: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("Recv blocked")
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("upload left open")
			}
		})
	}
}

func TestLiveCodexStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "private", http.StatusUnauthorized)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, err := NewRunnerClient(srv.URL, "bad").OpenLiveCodex(ctx, liveClientSpec()); !errors.Is(err, rpcStatus(http.StatusUnauthorized)) {
		t.Fatalf("status error: %v", err)
	}
}
