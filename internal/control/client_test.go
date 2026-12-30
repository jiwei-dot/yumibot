package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func TestGatewayClient(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer internal" {
			w.WriteHeader(401)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && r.Method != http.MethodGet {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		switch r.Method + " " + r.URL.EscapedPath() {
		case "POST /control/leases":
			if body["root_turn_id"] != "root" {
				t.Error(body)
			}
			fmt.Fprint(w, `{"token":"ticket"}`)
		case "POST /control/leases/verify":
			if body["token"] != "ticket" || body["required_scope"] != "delegate_task" {
				t.Error(body)
			}
			fmt.Fprint(w, `{"turn_id":"parent"}`)
		case "POST /control/leases/revoke-tree":
			if body["turn_id"] != "child" {
				t.Error(body)
			}
			w.WriteHeader(204)
		case "PUT /control/quotas/a%2Fb":
			if body["daily_api_micros"] != float64(42) {
				t.Error(body)
			}
			w.WriteHeader(204)
		case "GET /control/usage":
			if r.URL.Query().Get("user_id") != "a/b" {
				t.Error(body)
			}
			fmt.Fprint(w, `{"input_tokens":5}`)
		default:
			t.Error(r.URL)
			w.WriteHeader(404)
		}
	})
	for _, network := range []string{"tcp", "unix"} {
		t.Run(network, func(t *testing.T) {
			s := httptest.NewUnstartedServer(handler)
			var endpoint string
			if network == "unix" {
				path := filepath.Join(t.TempDir(), "gw.sock")
				s.Listener.Close()
				listener, err := net.Listen("unix", path)
				if err != nil {
					t.Fatal(err)
				}
				s.Listener = listener
				endpoint = "unix://" + path
			}
			s.Start()
			defer s.Close()
			if network == "tcp" {
				endpoint = s.URL
			}
			ctx := t.Context()
			c := NewGatewayClient(endpoint, "internal")
			lease, err := c.IssueLease(ctx, contract.LeaseRequest{RootTurnID: "root"})
			if err != nil || lease.Token != "ticket" {
				t.Fatal(err)
			}
			claims, err := c.VerifyLease(ctx, lease.Token, contract.ScopeDelegateTask)
			if err != nil || claims.TurnID != "parent" {
				t.Fatal(claims, err)
			}
			if err = c.RevokeTree(ctx, "child"); err != nil {
				t.Fatal(err)
			}
			if err = c.SyncUserQuota(ctx, "a/b", contract.UserQuota{DailyAPIMicros: 42}); err != nil {
				t.Fatal(err)
			}
			usage, err := c.QueryUsage(ctx, contract.UsageFilter{UserID: "a/b"})
			if err != nil || usage.InputTokens != 5 {
				t.Fatal(usage, err)
			}
		})
	}
}

func TestRunnerClient(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer runner" {
			http.Error(w, "sensitive", 401)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /runs":
			var spec contract.RunSpec
			if json.NewDecoder(r.Body).Decode(&spec) != nil || spec.TurnID != "root" {
				t.Error("bad spec")
			}
			fmt.Fprint(w, `{"turn_id":"root"}`)
		case "GET /runs/root/stream":
			if r.Header.Get("Accept") != "text/event-stream" {
				t.Error(r.Header.Get("Accept"))
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, ": heartbeat\r\n\r\nevent: chunk\r\ndata: {\"stream\":\"stdout\",\r\ndata: \"data\":\"aGk=\"}\r\n\r\ndata: {\"exit_code\":0}\n\n")
		case "GET /runs/disconnect/stream":
			fmt.Fprint(w, ": heartbeat\n\n")
		case "GET /runs/invalid/stream":
			fmt.Fprint(w, "data: broken\n\n")
		case "POST /runs/kill-tree/root", "GET /health":
			w.WriteHeader(204)
		default:
			t.Error(r.URL)
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	ctx := t.Context()
	if err := NewRunnerClient(s.URL, "bad").Health(ctx); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatal(err)
	}
	c := NewRunnerClient(s.URL, "runner")
	if err := c.Health(ctx); err != nil {
		t.Fatal(err)
	}
	handle, err := c.StartRun(ctx, contract.RunSpec{TurnID: "root"})
	if err != nil || handle.TurnID != "root" {
		t.Fatal(handle, err)
	}
	var chunks []contract.RunChunk
	for chunk, err := range c.StreamRun(ctx, handle.TurnID) {
		if err != nil {
			t.Fatal(err)
		}
		chunks = append(chunks, chunk)
	}
	if len(chunks) != 2 || string(chunks[0].Data) != "hi" || chunks[1].ExitCode == nil || *chunks[1].ExitCode != 0 {
		t.Fatal(chunks)
	}
	for _, id := range []string{"disconnect", "invalid"} {
		var streamErr error
		for _, err := range c.StreamRun(ctx, id) {
			streamErr = err
		}
		if streamErr == nil || id == "disconnect" && !errors.Is(streamErr, io.ErrUnexpectedEOF) {
			t.Fatal(id, streamErr)
		}
	}
	if err := c.KillTree(ctx, "root"); err != nil {
		t.Fatal(err)
	}
}

func TestQuotaExtensionClient(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer internal" {
			t.Error("authentication")
		}
		switch r.Method + " " + r.URL.EscapedPath() {
		case "POST /control/users/a%2Fb/revoke":
			w.WriteHeader(204)
		case "GET /control/quotas/a%2Fb/snapshot":
			fmt.Fprint(w, `{"today":{"input_tokens":4},"pool_id":"private"}`)
		case "GET /control/usage/turns/root%2Fid":
			if r.URL.Query().Get("user_id") != "a/b" {
				t.Error(r.URL)
			}
			fmt.Fprint(w, `{"root_turn_id":"root/id","attempts":2}`)
		case "GET /control/turns/x%2Fy/denial":
			fmt.Fprint(w, `{"code":"rate_limited","retry_after_seconds":9}`)
		case "GET /control/turns/none/denial":
			w.WriteHeader(204)
		case "GET /control/turns/absent/denial":
			http.Error(w, "private", 404)
		case "GET /control/turns/error/denial":
			http.Error(w, "private", 500)
		case "GET /control/usage":
			for k, v := range map[string]string{"user_id": "a/b", "root_turn_id": "root/id", "turn_id": "t", "engine": "codex", "model": "a+b", "from": now.Format(time.RFC3339Nano), "until": now.Add(time.Second).Format(time.RFC3339Nano), "limit": "12", "cursor": "a&b"} {
				if r.URL.Query().Get(k) != v {
					t.Error(k, r.URL)
				}
			}
			fmt.Fprint(w, `{"next_cursor":"next"}`)
		default:
			t.Error(r.URL)
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	c := NewGatewayClient(s.URL, "internal")
	if err := c.RevokeUser(ctx, "a/b"); err != nil {
		t.Fatal(err)
	}
	if q, err := c.QueryQuotaSnapshot(ctx, "a/b"); err != nil || q.Today.InputTokens != 4 {
		t.Fatal(q, err)
	}
	if q, err := c.QueryTurnUsage(ctx, "a/b", "root/id"); err != nil || q.Attempts != 2 {
		t.Fatal(q, err)
	}
	if d, err := c.QueryTurnDenial(ctx, "x/y"); err != nil || d == nil || d.RetryAfterSeconds != 9 {
		t.Fatal(d, err)
	}
	for _, id := range []string{"none", "absent"} {
		if d, err := c.QueryTurnDenial(ctx, id); d != nil || err != nil {
			t.Fatal(d, err)
		}
	}
	if _, err := c.QueryTurnDenial(ctx, "error"); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
	if q, err := c.QueryUsage(ctx, contract.UsageFilter{UserID: "a/b", RootTurnID: "root/id", TurnID: "t", Engine: contract.EngineCodex, Model: "a+b", From: now, Until: now.Add(time.Second), Limit: 12, Cursor: "a&b"}); err != nil || q.NextCursor != "next" {
		t.Fatal(q, err)
	}
}

func TestRunnerDesktopClient(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer runner" || r.Header.Get("Accept") != "application/json" {
			t.Error("missing authentication or JSON accept header")
		}
		if r.Method == "POST" && r.Header.Get("Content-Type") != "application/json" {
			t.Error("missing JSON content type")
		}
		switch r.Method + " " + r.RequestURI {
		case "GET /desktop/frame?max_width=960":
			fmt.Fprint(w, `{"width":960,"height":540,"screen_epoch":7,"frame_hash":"0123456789abcdef","image_jpeg":"/9j/2Q=="}`)
		case "GET /desktop/frame?max_width=640":
			fmt.Fprint(w, `{"width":640,"screen_epoch":9,"image_jpeg":"/9j/2Q==","frame_hash":123}`)
		case "POST /desktop/act":
			var a contract.DesktopAction
			if err := json.NewDecoder(r.Body).Decode(&a); err != nil || a.Kind != contract.DesktopTypeText || a.Text != "你好" || a.ControlEpoch != 5 || a.ScreenEpoch != 7 {
				t.Error(a, err)
			}
			fmt.Fprint(w, `{"applied":false,"stale":true,"reason":"stale screen_epoch","screen_epoch":8}`)
		case "POST /desktop/control":
			var req map[string]int64
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req["control_epoch"] != 6 {
				t.Error(req, err)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Error(r.Method, r.RequestURI)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer s.Close()
	c := NewRunnerClient(s.URL, "runner")
	ctx := t.Context()
	f, err := c.CaptureDesktop(ctx, 960)
	if err != nil || f.Width != 960 || f.Height != 540 || f.ScreenEpoch != 7 || f.FrameHash != "0123456789abcdef" || string(f.ImageJPEG) != "\xff\xd8\xff\xd9" {
		t.Fatal(f, err)
	}
	if bad, err := c.CaptureDesktop(ctx, 640); err == nil || bad.ScreenEpoch != 0 || len(bad.ImageJPEG) != 0 {
		t.Fatal("malformed frame hash returned usable frame", bad, err)
	}
	got, err := c.PerformDesktopAction(ctx, contract.DesktopAction{
		Kind: contract.DesktopTypeText, Text: "你好", ControlEpoch: 5, ScreenEpoch: f.ScreenEpoch,
	})
	if err != nil || got != (contract.DesktopActionResult{Stale: true, Reason: "stale screen_epoch", ScreenEpoch: 8}) {
		t.Fatal(got, err)
	}
	if err := c.ResetDesktopControl(ctx, 6); err != nil {
		t.Fatal(err)
	}
}
