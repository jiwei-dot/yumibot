package live

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func TestLocalAppLaunch(t *testing.T) {
	f := newFixture(t, Config{}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	for _, tc := range []struct {
		app, label, phrases string
	}{
		{"browser", "打开浏览器", "打开浏览器|打开谷歌浏览器|打开 Chrome|启动浏览器|open browser|open chrome|launch browser|Launch Chrome!"},
		{"terminal", "打开终端", "打开终端|打开命令行|open terminal|launch terminal"},
		{"file_manager", "打开文件管理器", "打开文件管理器|打开文件夹|open files|open file manager"},
	} {
		for phrase := range strings.SplitSeq(tc.phrases, "|") {
			send(t, c, "utterance", phrase)
			hud := readUntil(t, c, "cursor")
			readUntil(t, c, "idle")
			a := receive(t, f.actions)
			if a.Kind != contract.DesktopOpenApp || a.App != tc.app || hud.Label != tc.label || len(f.actions) != 0 {
				t.Fatalf("%q: action %+v, HUD %+v", phrase, a, hud)
			}
			if m := lastTurn(t); m.VisionCalls != 0 || m.AppliedActions != 1 || f.captures.Load() != 0 || len(f.issued) != 0 {
				t.Fatalf("%q required extra work: %+v", phrase, m)
			}
		}
	}
	for _, phrase := range []string{
		"打开浏览器搜百度", "打开浏览器并访问github", "open chrome and search weather",
		"open chrome and go to baidu", "打开终端输入命令", "打开文件夹并删除文件", "don't open browser",
	} {
		if _, _, _, matched := ParseCommand(phrase); matched {
			t.Errorf("matched part of %q", phrase)
		}
	}
}

func TestStandaloneConfirmation(t *testing.T) {
	for _, tc := range []struct {
		phrases           string
		approved, matched bool
	}{
		{"确认|好的|确认发送|yes| YES! |好的。", true, true},
		{"取消|算了|cancel|No.", false, true},
		{"打开百度确认一下|嗯好的等下吃饭|嗯好的等一下晚上吃什么|yes but wait|确认，取消|y.e.s|yes❌", false, false},
	} {
		for phrase := range strings.SplitSeq(tc.phrases, "|") {
			if approved, matched := ParseConfirmation(phrase); approved != tc.approved || matched != tc.matched {
				t.Errorf("%q: approved=%t matched=%t", phrase, approved, matched)
			}
		}
	}
}

// Run one Responses decision with voice enabled. Inspect the turn boundary
// directly so the caller's handling of errWaiting and errIgnored is independent.
func runVisionDecision(t *testing.T, text, plan string) (*session, *desktopStub, TurnMetrics, error) {
	t.Helper()
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		tool(w, plan)
	})
	desktop := &desktopStub{actions: make(chan contract.DesktopAction, 64)}
	gateway := &gatewayStub{issued: make(chan contract.LeaseRequest, 4), revoked: make(chan string, 1)}
	s := &session{
		cfg: Config{ProxyURL: addr}, desktop: desktop, user: User{Gateway: gateway},
		out: make(chan contract.LiveServerEvent, 128), cancel: func() { t.Fatal("event overflow") },
	}
	s.epoch.Store(42)
	s.memory.steer(text)
	m := newTurnRecorder(time.Now(), false)
	err := s.newVisionTurn(s.epoch.Load(), m).run(t.Context(), text, contract.DesktopFrame{}, step{})
	close(s.out)
	if m.VisionCalls != 1 {
		t.Fatalf("expected a single decision, got %+v, err=%v", m.TurnMetrics, err)
	}
	return s, desktop, m.TurnMetrics, err
}

func TestVisionAskKind(t *testing.T) {
	for _, tc := range []struct {
		kind, want, question string
	}{
		{"confirm", "confirm", "确认发送吗？"},
		{"clarify", "clarify", "搜索什么？"},
		{"", "confirm", "确认删除吗？"},
	} {
		plan := fmt.Sprintf(`{"actions":[{"action":"ask_user","ask_kind":%q,"text":" %s ","keys":[""],"anchor":[0,0,0,0],"status":"","wait_ms":0}],"done":true}`, tc.kind, tc.question)
		start := time.Now()
		s, desktop, m, err := runVisionDecision(t, "继续操作", plan)
		q := s.pending
		if !errors.Is(err, errWaiting) || m.AskCount != 1 || len(desktop.actions) != 0 || s.memory.completed {
			t.Fatalf("question did not pause the turn: %+v, err=%v", m, err)
		}
		if q.id == "" || q.kind != tc.want || q.text != tc.question || q.epoch != s.epoch.Load() ||
			q.expiresAt.Before(start.Add(2*time.Minute)) || q.expiresAt.After(time.Now().Add(2*time.Minute)) {
			t.Fatalf("invalid pending question %+v", q)
		}
		asks := 0
		for ev := range s.out {
			if ev.Done {
				t.Fatalf("question completed the goal: %+v", ev)
			}
			if ev.Type == "ask" {
				asks++
				if ev.ActionID != q.id || ev.AskKind != tc.want || ev.Text != q.text || ev.ControlEpoch != q.epoch {
					t.Fatalf("question mismatch: %+v, %+v", q, ev)
				}
			}
		}
		if asks != 1 {
			t.Fatalf("got %d questions", asks)
		}
	}
}

func TestVisionBlockedReply(t *testing.T) {
	const blocked = `{"action":"reply","text":"需要登录","status":"blocked"}`
	for _, actions := range []string{
		blocked,
		`{"action":"annotate","items":[{"kind":"box","box":[10,10,90,90]}]},` + blocked,
		blocked + `,{"action":"click","x":10,"y":10}`,
		`{"action":"click","x":10,"y":10},{"action":"type_text","text":"unsafe"},` + blocked,
		`{"action":"press_key","keys":["Return"]},` + blocked + `,{"action":"click","x":1,"y":2}`,
	} {
		plan := `{"actions":[` + actions + `],"done":true}`
		s, desktop, m, err := runVisionDecision(t, "查看订单", plan)
		if err != nil || m.DoneReason != "blocked" || m.AppliedActions != 0 || m.AnnotationCount != 0 || s.memory.completed || len(desktop.actions) != 0 {
			t.Fatalf("unexpected blocked result: %+v, err=%v", m, err)
		}
		replies := 0
		for ev := range s.out {
			if ev.Done {
				t.Fatalf("false completion: %+v", ev)
			}
			if ev.Type == "reply" && ev.Status == "blocked" && ev.Text == "需要登录" {
				replies++
			}
		}
		if replies != 1 {
			t.Fatalf("got %d blocked replies", replies)
		}
	}
}

func TestVisionIgnoresAmbientSpeechSilently(t *testing.T) {
	s, desktop, m, err := runVisionDecision(t, "今晚吃什么", `{"actions":[{"action":"ignore"}],"say":"不应播报","done":true}`)
	if !errors.Is(err, errIgnored) || m.DoneReason != "ignored" || len(desktop.actions) != 0 || s.memory.completed {
		t.Fatalf("unexpected ignore result: %+v, err=%v", m, err)
	}
	for ev := range s.out {
		if ev.Type != "state" {
			t.Fatalf("unexpected output on ignore: %+v", ev)
		}
	}
}

func TestVisionForegroundAppInstructions(t *testing.T) {
	for _, rule := range []string{
		"already in the foreground, never call open_app",
		"interact directly in Step 1",
		`press_key ["ctrl+l"], type_text`,
		"bring a hidden or background window forward",
	} {
		if !strings.Contains(instructions, rule) {
			t.Errorf("missing app instruction %q", rule)
		}
	}
}

func TestVisionProxyTimeouts(t *testing.T) {
	transport, ok := proxyClient.Transport.(*http.Transport)
	if !ok || transport.DialContext == nil {
		t.Fatalf("expected custom dialer on vision transport %T", proxyClient.Transport)
	}
	if transport.ResponseHeaderTimeout != 6*time.Second || proxyClient.Timeout != 12*time.Second {
		t.Fatalf("vision timeouts: headers %v, total %v", transport.ResponseHeaderTimeout, proxyClient.Timeout)
	}
}

func TestVisionRateLimitError(t *testing.T) {
	for _, tc := range []struct {
		header string
		want   time.Duration
	}{
		{"", 0}, {"invalid", 0}, {"-1", 0}, {"0", 0}, {"5", 5 * time.Second}, {"120", time.Minute},
	} {
		addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
			if tc.header != "" {
				w.Header().Set("Retry-After", tc.header)
			}
			w.WriteHeader(http.StatusTooManyRequests)
		})
		_, err := providers[0].request(t.Context(), addr, "token", "prompt", nil, screenshotSize{960, 540}, &modelTiming{})
		limit, ok := errors.AsType[*rateLimitError](err)
		if !errors.Is(err, errRateLimit) || !ok || limit.retryAfter != tc.want {
			t.Errorf("Retry-After %q: got %#v, want rate limit with delay %v", tc.header, err, tc.want)
		}
	}
}

func TestVisionGatewayRateLimit(t *testing.T) {
	for _, tc := range []struct {
		name, retryAfter string
		recover          bool
		wantCalls        int
	}{
		{"short wait succeeds", "1", true, 2},
		{"persistent limit", "1", false, 2},
		{"long wait", "30", false, 1},
		{"no wait", "0", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Model string
					Tier  string `json:"service_tier"`
				}
				p := providers[0]
				if json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != p.model || body.Tier != p.tier ||
					r.Header.Get("Authorization") != "Bearer ticket-"+p.model {
					t.Errorf("unexpected provider, tier or lease: %+v", body)
				}
				if calls.Add(1) == 2 && tc.recover {
					tool(w, `{"action":"done"}`)
					return
				}
				w.Header().Set("Retry-After", tc.retryAfter)
				w.WriteHeader(http.StatusTooManyRequests)
			})
			f := newFixture(t, Config{ProxyURL: addr}, "")
			c := f.dial(t)
			readUntil(t, c, "idle")
			start := time.Now()
			send(t, c, "utterance", "选择目标")
			if !tc.recover {
				if ev := readUntil(t, c, "error"); ev.Code != contract.ErrCodeRateLimited {
					t.Fatalf("expected rate_limited, got %+v", ev)
				}
			}
			readUntil(t, c, "idle")
			if tc.wantCalls == 2 && time.Since(start) < time.Second {
				t.Fatal("retried before Retry-After elapsed")
			}
			m := lastTurn(t)
			if int(calls.Load()) != tc.wantCalls || m.VisionCalls != tc.wantCalls || m.FallbackCount != 0 ||
				len(f.issued) != 1 || tc.recover && m.DoneReason != "done" {
				t.Fatalf("calls=%d leases=%d metrics=%+v", calls.Load(), len(f.issued), m)
			}
		})
	}
}

func TestVisionInterruptDuringRetryAfter(t *testing.T) {
	limited := make(chan struct{})
	var calls atomic.Int64
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusTooManyRequests)
		w.(http.Flusher).Flush()
		if calls.Add(1) == 1 {
			close(limited)
		}
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	send(t, c, "utterance", "选择目标")
	receive(t, limited)
	send(t, c, "interrupt", "barge_in")
	readUntil(t, c, "paused")
	// The lease must be released before the five-second retry timer expires.
	if receive(t, f.revoked) != receive(t, f.issued).TurnID || calls.Load() != 1 {
		t.Fatal("interrupted retry made another request or leaked its lease")
	}
}

func TestVisionSingleClickVerification(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wantCalls int
	}{
		{"changed", 1},
		{"unchanged then changed", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
				prompt, _ := modelInput(t, r)
				switch calls.Add(1) {
				case 1:
					tool(w, `{"actions":[{"action":"click","x":110,"y":80}],"label":"设置","done":true}`)
				case 2:
					if !strings.Contains(prompt, `"screenChanged":false`) {
						t.Errorf("retry missing unchanged observation: %s", prompt)
					}
					tool(w, `{"actions":[{"action":"click","x":120,"y":80}],"label":"设置","done":true}`)
				default:
					t.Error("unexpected verification call")
					tool(w, `{"action":"done"}`)
				}
			})
			f := newFixture(t, Config{ProxyURL: addr}, "")
			f.hash = func(int64) string {
				if len(f.actions) < tc.wantCalls {
					return "home"
				}
				return "settings"
			}
			c := f.dial(t)
			readUntil(t, c, "idle")
			send(t, c, "utterance", "点击「设置」")
			readUntil(t, c, "idle")
			m := lastTurn(t)
			if int(calls.Load()) != tc.wantCalls || m.VisionCalls != tc.wantCalls || m.DoneReason != "verified_final" ||
				m.AppliedActions != tc.wantCalls || m.UnchangedBatches != tc.wantCalls-1 {
				t.Fatalf("calls=%d, metrics=%+v", calls.Load(), m)
			}
			for range tc.wantCalls {
				if a := receive(t, f.actions); a.Kind != contract.DesktopClick {
					t.Fatalf("expected click, got %+v", a)
				}
			}
		})
	}
}

func TestVisionFinalLaunchUsesVerifiedFocus(t *testing.T) {
	s, desktop, _, err := runVisionDecision(t, "帮我把浏览器打开吧", `{"actions":[{"action":"open_app","app":"browser"}],"done":true}`)
	if err != nil || len(desktop.actions) != 1 || desktop.captures.Load() != 1 {
		t.Fatalf("actions=%d captures=%d err=%v", len(desktop.actions), desktop.captures.Load(), err)
	}
	if a := <-desktop.actions; a.Kind != contract.DesktopOpenApp || a.App != "browser" {
		t.Fatal(a)
	}
	done := 0
	for ev := range s.out {
		if ev.Type == "notice" && ev.Done {
			done++
		}
	}
	if done != 1 {
		t.Fatalf("got %d completion notices", done)
	}
}

func TestVisionCaptureWidth(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int64
	}{
		{"", 960}, {"invalid", 960}, {"320", 640}, {" 1088 ", 1088}, {"1920", 1600},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("LIVE_CAPTURE_WIDTH", tc.value)
			_, desktop, _, err := runVisionDecision(t, "查看桌面", `{"action":"done"}`)
			if err != nil || desktop.width.Load() != tc.want {
				t.Fatalf("capture width=%d, want %d, err=%v", desktop.width.Load(), tc.want, err)
			}
		})
	}
}

func TestVisionPreflightRequiresStableObservation(t *testing.T) {
	before := contract.DesktopFrame{ScreenEpoch: 9, FrameHash: "same", Width: 960, Height: 540}
	for _, tc := range []struct {
		name   string
		change func(*contract.DesktopFrame)
	}{
		{"intervening input", func(f *contract.DesktopFrame) { f.ScreenEpoch++ }},
		{"new pixels", func(f *contract.DesktopFrame) { f.FrameHash = "changed" }},
		{"resized", func(f *contract.DesktopFrame) { f.Height++ }},
	} {
		after := before
		tc.change(&after)
		if sameObservation(before, after) {
			t.Errorf("accepted stale plan after %s", tc.name)
		}
	}
}
