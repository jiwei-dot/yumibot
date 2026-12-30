package live

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

// Exercise the real browser and ASR sockets. Tests supply decoder results
// independently of PCM so that the arrival order is deterministic.
type speechPeer struct {
	*websocket.Conn
	id string
}

func (p speechPeer) result(t *testing.T, text string, final bool) {
	t.Helper()
	write := contract.LiveServerEvent{Type: "transcript", UtteranceID: p.id, Text: text, Final: final, Empty: final && text == ""}
	if err := p.WriteJSON(write); err != nil {
		t.Fatal(err)
	}
}

type speechServer struct {
	addr     string
	starts   chan speechPeer
	controls chan contract.LiveClientEvent
	samples  atomic.Int64
	offline  atomic.Bool
}

func serveSpeech(t *testing.T) *speechServer {
	t.Helper()
	a := &speechServer{starts: make(chan speechPeer, 8), controls: make(chan contract.LiveClientEvent, 16)}
	a.addr = proxy(t, func(w http.ResponseWriter, r *http.Request) {
		if a.offline.Load() {
			http.Error(w, "ASR offline", http.StatusServiceUnavailable)
			return
		}
		up := websocket.Upgrader{}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		for {
			kind, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			if kind == websocket.BinaryMessage {
				a.samples.Add(int64(len(data) / 2))
				continue
			}
			var ev contract.LiveClientEvent
			if err := json.Unmarshal(data, &ev); err != nil {
				t.Error(err)
				return
			}
			if ev.Type == "start" {
				a.starts <- speechPeer{c, ev.UtteranceID}
			}
			a.controls <- ev
		}
	})
	return a
}

func (a *speechServer) start(t *testing.T, c *websocket.Conn, mode, id string) speechPeer {
	t.Helper()
	writeEvent(t, c, contract.LiveClientEvent{Type: "audio_start", Mode: mode, UtteranceID: id})
	if mode == "" {
		mode = "continuous"
	}
	ev := receive(t, a.controls)
	if ev.Type != "start" || ev.Mode != mode || ev.UtteranceID == "" || id != "" && ev.UtteranceID != id {
		t.Fatal(ev)
	}
	return receive(t, a.starts)
}

func TestHandsFreeNoiseDoesNotCancelVision(t *testing.T) {
	a := serveSpeech(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls, cancellations atomic.Int64
	model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		modelInput(t, r)
		switch calls.Add(1) {
		case 1:
			tool(w, `{"actions":[{"action":"reply","text":"第一步"},{"action":"click","x":2,"y":3}]}`)
		case 2:
			close(entered)
			select {
			case <-release:
				tool(w, `{"action":"click","x":4,"y":5,"done":true,"label":"完成"}`)
			case <-r.Context().Done():
				cancellations.Add(1)
			}
		default:
			t.Error("unexpected decision")
		}
	})
	f := newFixture(t, Config{ASRURL: a.addr, ProxyURL: model}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	send(t, c, "utterance", "查看两个位置")
	receive(t, entered)
	first := receive(t, f.actions)
	if receive(t, f.resets) != first.ControlEpoch {
		t.Fatal("wrong initial epoch")
	}
	readUntil(t, c, "click")
	readUntil(t, c, "thinking")
	peer := a.start(t, c, "continuous", "stream")
	// 60 seconds of 16 kHz PCM delivered faster than real time.
	noise := bytes.Repeat([]byte{1, 0, 255, 255}, 8000)
	for i := 0; i < 60; i++ {
		if err := c.WriteMessage(websocket.BinaryMessage, noise); err != nil {
			t.Fatal(err)
		}
	}
	send(t, c, "audio_commit", "")
	if ctl := receive(t, a.controls); ctl.Type != "commit" || a.samples.Load() != 60*16000 {
		t.Fatal(ctl, a.samples.Load())
	}
	peer.result(t, "停", false)
	peer.result(t, "", true)
	partial, empty := false, false
listen:
	for {
		var ev contract.LiveServerEvent
		if err := c.ReadJSON(&ev); err != nil {
			t.Fatal(err)
		}
		if ev.ControlEpoch != first.ControlEpoch {
			t.Fatal(ev)
		}
		switch ev.Type {
		case "state":
			if ev.State != contract.LiveThinking {
				t.Fatal(ev)
			}
			if empty && ev.ListenState == "off" {
				break listen
			}
		case "transcript":
			if !ev.Final {
				partial = ev.Text == "停"
				continue
			}
			if !ev.Empty || !partial {
				t.Fatal(ev)
			}
			empty = true
			send(t, c, "audio_stop", "")
		case "hud", "canvas", "reply", "error", "notice":
			t.Fatal("listening changed the presentation", ev)
		}
	}
	if ctl := receive(t, a.controls); ctl.Type != "reset" || ctl.UtteranceID != peer.id {
		t.Fatal(ctl)
	}
	if len(f.resets) != 0 || cancellations.Load() != 0 {
		t.Fatal("noise canceled the task")
	}
	close(release)
	if second := receive(t, f.actions); second.ControlEpoch != first.ControlEpoch {
		t.Fatal(second)
	}
	readUntil(t, c, "idle")
	if m := lastTurn(t); m.AppliedActions != 2 || m.DoneReason != "verified_final" || calls.Load() != 2 || cancellations.Load() != 0 {
		t.Fatal(m)
	}
}

func TestHandsFreeIgnoredFinalKeepsActiveVision(t *testing.T) {
	a := serveSpeech(t)
	entered, release := make(chan struct{}), make(chan struct{})
	model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		prompt, _ := modelInput(t, r)
		if strings.HasSuffix(prompt, "背景音") {
			tool(w, `{"action":"ignore"}`)
			return
		}
		close(entered)
		select {
		case <-release:
			tool(w, `{"action":"click","x":5,"y":6,"done":true}`)
		case <-r.Context().Done():
			t.Error("ambient speech canceled the original task")
		}
	})
	f := newFixture(t, Config{ASRURL: a.addr, ProxyURL: model}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	peer := a.start(t, c, "continuous", "active")
	send(t, c, "utterance", "打开文件")
	receive(t, entered)
	epoch := receive(t, f.resets)
	peer.result(t, "背景音", true)
	if ev := readUntil(t, c, "transcript"); !ev.Final || ev.ControlEpoch != epoch || len(f.resets) != 0 {
		t.Fatal(ev)
	}
	close(release)
	if act := receive(t, f.actions); act.ControlEpoch != epoch {
		t.Fatal(act)
	}
	readUntil(t, c, "idle")
}

func TestHandsFreeReusesSteeringDecision(t *testing.T) {
	for _, tc := range []struct {
		name, plan, event string
		captures          int64
	}{
		{"desktop", `{"action":"click","x":7,"y":8,"done":true}`, "click", 4},
		{"presentation", `{"action":"reply","text":"杭州"}`, "reply", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := serveSpeech(t)
			entered, canceled := make(chan struct{}), make(chan struct{})
			var steering atomic.Int64
			model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
				prompt, _ := modelInput(t, r)
				if strings.HasSuffix(prompt, "搜索上海天气") {
					close(entered)
					<-r.Context().Done()
					close(canceled)
					return
				}
				if !strings.HasSuffix(prompt, "换成杭州") || steering.Add(1) != 1 {
					t.Error("unexpected steering request")
					tool(w, `{"action":"done"}`)
					return
				}
				time.Sleep(10 * time.Millisecond)
				tool(w, tc.plan)
			})
			f := newFixture(t, Config{ASRURL: a.addr, ProxyURL: model}, "")
			var clicked atomic.Bool
			f.frame = func(int64) contract.DesktopFrame {
				if clicked.Load() {
					return contract.DesktopFrame{ScreenEpoch: 8, FrameHash: "result", ImageJPEG: []byte{2}}
				}
				return contract.DesktopFrame{ScreenEpoch: 7, FrameHash: "stable", ImageJPEG: []byte{1}}
			}
			f.apply = func(_ context.Context, act contract.DesktopAction) (contract.DesktopActionResult, error) {
				clicked.Store(true)
				return contract.DesktopActionResult{Applied: true, ScreenEpoch: 8}, nil
			}
			c := f.dial(t)
			readUntil(t, c, "idle")
			peer := a.start(t, c, "continuous", "steer")
			send(t, c, "utterance", "搜索上海天气")
			receive(t, entered)
			epoch := receive(t, f.resets)
			peer.result(t, "换成杭州", true)
			receive(t, canceled)
			if ev := readUntil(t, c, tc.event); ev.ControlEpoch != epoch+1 {
				t.Fatal(ev)
			}
			readUntil(t, c, "idle")
			if tc.event == "click" {
				if act := receive(t, f.actions); act.ScreenEpoch != 7 || act.ControlEpoch != epoch+1 || act.X != 7 || act.Y != 8 {
					t.Fatal(act)
				}
			}
			if steering.Load() != 1 || f.captures.Load() != tc.captures || len(f.actions) != 0 || len(f.issued) != 2 {
				t.Fatalf("steering=%d captures=%d extra actions=%d leases=%d", steering.Load(), f.captures.Load(), len(f.actions), len(f.issued))
			}
			m, u := lastSpeechMetrics(t)
			if m.VisionCalls != 1 || !m.ReusedPreflight || !u.ReusedPreflight || m.FinalToFirstActionMS < 10 || u.FinalToFirstActionMS != m.FinalToFirstActionMS {
				t.Fatal(m, u)
			}
		})
	}
}

// An interrupted worker may publish its own metrics after its replacement.
func lastSpeechMetrics(t *testing.T) (TurnMetrics, UtteranceMetrics) {
	t.Helper()
	history := recentUtterances.snapshot()
	for i := len(history) - 1; i >= 0; i-- {
		u := history[i]
		if u.Source == "asr" {
			for _, m := range recentTurns.snapshot() {
				if m.TraceID == u.TraceID {
					return m, u
				}
			}
			break
		}
	}
	t.Fatal("missing speech turn")
	return TurnMetrics{}, UtteranceMetrics{}
}

func TestHandsFreeSteeringRechecksDesktopAfterBargeIn(t *testing.T) {
	a := serveSpeech(t)
	entered, deciding, mutated := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var steering, scene atomic.Int64
	model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		prompt, image := modelInput(t, r)
		if strings.HasSuffix(prompt, "搜索上海天气") {
			close(entered)
			select {
			case <-deciding:
				tool(w, `{"action":"click","x":1,"y":2,"done":true}`)
			case <-r.Context().Done():
				t.Error("canceled before decision")
			}
			return
		}
		switch steering.Add(1) {
		case 1:
			if image != "AQ==" {
				t.Error("expected original screen")
			}
			close(deciding)
			select {
			case <-mutated:
				tool(w, `{"action":"click","x":7,"y":8,"done":true}`)
			case <-r.Context().Done():
				t.Error("no concurrent mutation")
			}
		case 2:
			if image != "Ag==" || !strings.Contains(prompt, `"steeringHistory":["换成杭州"]`) {
				t.Error("missing fresh observation or duplicated steering")
			}
			tool(w, `{"action":"scroll","delta_y":4,"done":true}`)
		default:
			t.Error("unexpected decision")
			tool(w, `{"action":"done"}`)
		}
	})
	f := newFixture(t, Config{ASRURL: a.addr, ProxyURL: model}, "")
	f.frame = func(int64) contract.DesktopFrame {
		n := scene.Load() + 1
		return contract.DesktopFrame{ScreenEpoch: n, FrameHash: string(rune('A' + n)), ImageJPEG: []byte{byte(n)}}
	}
	f.apply = func(_ context.Context, act contract.DesktopAction) (contract.DesktopActionResult, error) {
		n := scene.Add(1)
		if n == 1 {
			close(mutated)
		}
		return contract.DesktopActionResult{Applied: true, ScreenEpoch: n + 1}, nil
	}
	c := f.dial(t)
	readUntil(t, c, "idle")
	peer := a.start(t, c, "continuous", "active")
	send(t, c, "utterance", "搜索上海天气")
	receive(t, entered)
	epoch := receive(t, f.resets)
	peer.result(t, "换成杭州", true)
	if ev := readUntil(t, c, "transcript"); !ev.Final || ev.Text != "换成杭州" || ev.ControlEpoch != epoch+1 {
		t.Fatal(ev)
	}
	if act := receive(t, f.actions); act.X != 1 || act.ControlEpoch != epoch {
		t.Fatal(act)
	}
	if act := receive(t, f.actions); act.DeltaY != 4 || act.ControlEpoch != epoch+1 || act.ScreenEpoch != 2 {
		t.Fatal(act)
	}
	readUntil(t, c, "idle")
	m, u := lastSpeechMetrics(t)
	if m.ReusedPreflight || u.ReusedPreflight || m.VisionCalls != 2 || steering.Load() != 2 || len(f.actions) != 0 || len(f.issued) != 2 {
		t.Fatal(m, u)
	}
}

func TestHandsFreeMultipleFinalsAndBargeIn(t *testing.T) {
	a := serveSpeech(t)
	entered, canceled := make(chan struct{}), make(chan struct{})
	model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		modelInput(t, r)
		close(entered)
		<-r.Context().Done()
		close(canceled)
	})
	f := newFixture(t, Config{ASRURL: a.addr, ProxyURL: model}, "")
	c := f.dial(t)
	initial := readUntil(t, c, "idle")
	peer := a.start(t, c, "", "")
	peer.result(t, "往下滚", true)
	if act := receive(t, f.actions); act.DeltaY != 5 || act.ControlEpoch != initial.ControlEpoch+1 {
		t.Fatal(act)
	}
	readUntil(t, c, "transcript")
	readUntil(t, c, "idle")
	for range 3 {
		if err := c.WriteMessage(websocket.BinaryMessage, make([]byte, 32000)); err != nil {
			t.Fatal(err)
		}
		peer.result(t, "", true)
		if ev := readUntil(t, c, "transcript"); !ev.Empty || ev.ControlEpoch != initial.ControlEpoch+1 {
			t.Fatal(ev)
		}
	}
	peer.result(t, "往上滚", true)
	if act := receive(t, f.actions); act.DeltaY != -5 || act.ControlEpoch != initial.ControlEpoch+2 {
		t.Fatal(act)
	}
	readUntil(t, c, "transcript")
	readUntil(t, c, "idle")
	send(t, c, "utterance", "打开文件")
	receive(t, entered)
	peer.result(t, "停", true)
	receive(t, canceled)
	if ev := readUntil(t, c, "notice"); ev.Text != "已暂停" || ev.Done {
		t.Fatal(ev)
	}
	if ev := readUntil(t, c, "paused"); ev.ListenState != "listening" || ev.ControlEpoch != initial.ControlEpoch+4 {
		t.Fatal(ev)
	}
	peer.result(t, "刷新", true)
	if act := receive(t, f.actions); act.Kind != contract.DesktopPressKey || act.Keys[0] != "F5" || act.ControlEpoch != initial.ControlEpoch+5 {
		t.Fatal(act)
	}
	if len(a.controls) != 0 {
		t.Fatal("stream was restarted")
	}
}

func TestHandsFreeConfirmationOnceAndCancel(t *testing.T) {
	a := serveSpeech(t)
	var calls atomic.Int64
	model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		prompt, _ := modelInput(t, r)
		n := calls.Add(1)
		if strings.Contains(prompt, `"approvedQuestion":"确认发送吗？"`) != (n == 2) {
			t.Error("authorization missing or replayed")
		}
		switch n {
		case 1, 3:
			tool(w, `{"action":"ask_user","text":"确认发送吗？"}`)
		case 2:
			tool(w, `{"action":"click","x":5,"y":6,"done":true}`)
		default:
			t.Error("unexpected model call")
		}
	})
	f := newFixture(t, Config{ASRURL: a.addr, ProxyURL: model}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	send(t, c, "utterance", "发送草稿")
	q := readUntil(t, c, "ask")
	if q.AskKind != "confirm" {
		t.Fatal(q)
	}
	peer := a.start(t, c, "continuous", "confirm")
	peer.result(t, "", true)
	if ev := readUntil(t, c, "transcript"); !ev.Empty || ev.ControlEpoch != q.ControlEpoch {
		t.Fatal(ev)
	}
	peer.result(t, "确认", true)
	if ev := readUntil(t, c, "transcript"); ev.Text != "确认" {
		t.Fatal(ev)
	}
	if act := receive(t, f.actions); act.Kind != contract.DesktopClick {
		t.Fatal(act)
	}
	readUntil(t, c, "idle")
	writeEvent(t, c, contract.LiveClientEvent{Type: "confirm", ActionID: q.ActionID, Approved: new(true)})
	send(t, c, "utterance", "再发一份")
	q = readUntil(t, c, "ask")
	peer.result(t, "取消", true)
	if ev := readUntil(t, c, "notice"); ev.Done || ev.Text != "已取消" {
		t.Fatal(ev)
	}
	if ev := readUntil(t, c, "idle"); ev.ControlEpoch != q.ControlEpoch || ev.ListenState != "listening" {
		t.Fatal(ev)
	}
	if calls.Load() != 3 || len(f.actions) != 0 {
		t.Fatal("approval replayed or Escape applied")
	}
}

func TestHandsFreeRecoverySurvivesAudioStop(t *testing.T) {
	a := serveSpeech(t)
	a.offline.Store(true)
	f := newFixture(t, Config{ASRURL: a.addr}, "")
	c := f.dial(t)
	check := func(available bool, listen string) contract.LiveServerEvent {
		t.Helper()
		ev := readUntil(t, c, "state")
		if ev.ASRAvailable == nil || *ev.ASRAvailable != available || ev.ListenState != listen {
			t.Fatal(ev)
		}
		return ev
	}
	epoch := check(false, "unavailable").ControlEpoch
	a.offline.Store(false)
	check(true, "off")
	peer := a.start(t, c, "continuous", "original")
	if ev := readUntil(t, c, "state"); ev.ListenState != "listening" {
		t.Fatal(ev)
	}
	a.offline.Store(true)
	peer.Close()
	check(false, "unavailable")
	send(t, c, "audio_stop", "")
	if ev := readUntil(t, c, "state"); ev.ListenState != "off" || ev.ControlEpoch != epoch {
		t.Fatal(ev)
	}
	a.offline.Store(false)
	check(true, "off")
	peer = a.start(t, c, "continuous", "resumed")
	if err := c.WriteMessage(websocket.BinaryMessage, make([]byte, 1280)); err != nil {
		t.Fatal(err)
	}
	send(t, c, "audio_commit", "")
	if ev := receive(t, a.controls); ev.Type != "commit" || ev.UtteranceID != peer.id || a.samples.Load() != 640 {
		t.Fatal(ev, a.samples.Load())
	}
	peer.result(t, "往下滚", true)
	if act := receive(t, f.actions); act.DeltaY != 5 || act.ControlEpoch != epoch+1 {
		t.Fatal(act)
	}
}

func TestHandsFreeRetryBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mic := listener{session: &session{out: make(chan contract.LiveServerEvent, 8)}}
		for _, seconds := range []time.Duration{1, 2, 4, 8, 10, 10} {
			start := time.Now()
			mic.disconnected()
			mic.reset()
			if elapsed := (<-mic.retry).Sub(start); elapsed != seconds*time.Second {
				t.Fatal(elapsed)
			}
		}
	})
}

func TestHandsFreeSingleTimeoutAndReconnect(t *testing.T) {
	a := serveSpeech(t)
	f := newFixture(t, Config{ASRURL: a.addr}, "")
	c := f.dial(t)
	epoch := readUntil(t, c, "idle").ControlEpoch
	peer := a.start(t, c, "single", "slow")
	send(t, c, "audio_commit", "")
	if ctl := receive(t, a.controls); ctl.Type != "commit" {
		t.Fatal(ctl)
	}
	if ev := readUntil(t, c, "transcript"); !ev.Final || !ev.Empty || ev.ControlEpoch != epoch {
		t.Fatal(ev)
	}
	if ctl := receive(t, a.controls); ctl.Type != "reset" {
		t.Fatal(ctl)
	}
	peer.result(t, "刷新", true) // Late response from the timed-out stream.
	peer = a.start(t, c, "continuous", "resume")
	peer.Close()
	if ctl := receive(t, a.controls); ctl.Type != "start" || ctl.UtteranceID != "resume" {
		t.Fatal(ctl)
	}
	peer = receive(t, a.starts)
	peer.result(t, "往下滚", true)
	if act := receive(t, f.actions); act.DeltaY != 5 || act.ControlEpoch != epoch+1 {
		t.Fatal(act)
	}
	if len(f.resets) != 1 {
		t.Fatal("ASR recovery reset the desktop")
	}
}

// Seed pending question variants independently of the model's ask schema.
func pendingSession(t *testing.T, q question, model string) *session {
	t.Helper()
	d := &desktopStub{actions: make(chan contract.DesktopAction, 4), resets: make(chan int64, 4)}
	g := &gatewayStub{issued: make(chan contract.LeaseRequest, 4), revoked: make(chan string, 4)}
	s := &session{desktop: d, user: User{ID: "test", Gateway: g}, cfg: Config{ProxyURL: model}, pending: q,
		out: make(chan contract.LiveServerEvent, 64), memory: workingMemory{ActiveGoal: "填写表单", LastQuestion: q.text}}
	s.epoch.Store(42)
	return s
}

func TestHandsFreeClarifyAndExpiredApproval(t *testing.T) {
	for _, tc := range []struct {
		kind, text string
		expired    bool
	}{
		{"clarify", "返回", false}, // A command word is also a possible answer.
		{"confirm", "确认", true},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			q := question{id: "one", kind: tc.kind, text: "填写什么？", epoch: 42, expiresAt: time.Now().Add(time.Minute)}
			if tc.expired {
				q.expiresAt = time.Now().Add(-time.Minute)
			}
			var calls atomic.Int64
			model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
				prompt, _ := modelInput(t, r)
				calls.Add(1)
				if strings.Contains(prompt, "approvedQuestion") || strings.Contains(prompt, "explicitly approved") ||
					!strings.Contains(prompt, "填写表单") || !strings.Contains(prompt, tc.text) {
					t.Error("wrong continuation context")
				}
				tool(w, `{"action":"done"}`)
			})
			s := pendingSession(t, q, model)
			s.begin(t.Context(), func() { t.Fatal("invalid approval interrupted turn") }, contract.LiveClientEvent{Type: "confirm", ActionID: q.id, Approved: new(true)})
			if s.epoch.Load() != 42 || s.pending != q {
				t.Fatal("invalid button accepted")
			}
			s.begin(t.Context(), func() {}, contract.LiveClientEvent{Type: "transcript", Text: tc.text})
			s.workers.Wait()
			if calls.Load() != 1 || s.pending.id != "" || s.memory.ApprovedQuestion != "" ||
				!reflect.DeepEqual(s.memory.SteeringHistory, []string{tc.text}) || len(s.desktop.(*desktopStub).actions) != 0 {
				t.Fatal("answer was applied as command or approval")
			}
		})
	}
}

func TestHandsFreeIgnoreRestoresMemoryAndPresentation(t *testing.T) {
	model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		tool(w, `{"action":"ignore"}`)
	})
	q := question{id: "q", kind: "confirm", text: "发送吗？", epoch: 42}
	s := pendingSession(t, q, model)
	s.hasCanvas, s.canvasRevision, s.replyID = true, 7, "card"
	s.memory.lastFrame = &contract.DesktopFrame{ScreenEpoch: 9}
	s.memory.Steps = []executedStep{{Step: 1, Action: "click", Outcome: "applied"}}
	s.memory.SteeringHistory = []string{"草稿"}
	before := s.memory
	before.Steps = append([]executedStep(nil), before.Steps...)
	before.SteeringHistory = append([]string(nil), before.SteeringHistory...)
	s.begin(t.Context(), func() {}, contract.LiveClientEvent{Type: "transcript", Text: "天气预报背景音"})
	s.workers.Wait()
	if !reflect.DeepEqual(s.memory, before) || s.pending != q || !s.hasCanvas || s.canvasRevision != 7 || s.replyID != "card" {
		t.Fatal("ignore changed session state")
	}
	var state contract.LiveState
	var restored bool
	close(s.out)
	for ev := range s.out {
		switch ev.Type {
		case "state":
			state = ev.State
		case "ask":
			if restored || ev.ActionID != q.id || ev.AskKind != q.kind || ev.Text != q.text || ev.ControlEpoch != s.epoch.Load() {
				t.Fatal(ev)
			}
			restored = true
		case "transcript":
		default:
			t.Fatal("ignore leaked presentation or completion", ev)
		}
	}
	if !restored || state != contract.LiveWaiting || lastTurn(t).DoneReason != "ignored" {
		t.Fatal(state)
	}
	history := recentUtterances.snapshot()
	if history[len(history)-1].Outcome != "ignored" {
		t.Fatal(history[len(history)-1])
	}
}

func TestHandsFreeIgnoredSpeechDuringAsk(t *testing.T) {
	model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		prompt, _ := modelInput(t, r)
		if strings.Contains(prompt, "approvedQuestion") {
			t.Error("carried approval into speech check")
		}
		tool(w, `{"action":"ignore"}`)
	})
	q := question{id: "ask", text: "继续吗？", kind: "confirm", epoch: 42}
	s := pendingSession(t, q, model)
	active := &execution{epoch: 42}
	s.active, s.hasCanvas, s.replyID = active, true, "card"
	s.memory.ApprovedQuestion = "old approval"
	before := s.memory
	s.begin(t.Context(), func() { t.Fatal("interrupted active worker") }, contract.LiveClientEvent{Type: "transcript", Text: "背景音"})
	if decision := receive(t, s.checked); decision.turn != nil {
		t.Fatal("accepted chatter")
	}
	s.cancelSpeechCheck()
	s.workers.Wait()
	d := s.desktop.(*desktopStub)
	if s.epoch.Load() != 42 || s.active != active || active.cancelSource != "" || !reflect.DeepEqual(s.memory, before) || s.pending != q ||
		!s.hasCanvas || s.replyID != "card" || len(s.out) != 0 || len(d.resets) != 0 || len(d.actions) != 0 {
		t.Fatal("speech check disturbed pending question or desktop")
	}
	m, u := lastSpeechMetrics(t)
	if m.VisionCalls != 1 || m.DoneReason != "ignored" || u.SwitchedEpoch || u.ReusedPreflight {
		t.Fatal(m, u)
	}
}

func TestHandsFreeIgnoreKeepsConfirmationUsable(t *testing.T) {
	a := serveSpeech(t)
	var calls atomic.Int64
	model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		prompt, _ := modelInput(t, r)
		switch calls.Add(1) {
		case 1:
			tool(w, `{"action":"ask_user","text":"确认发送吗？","ask_kind":"confirm"}`)
		case 2:
			tool(w, `{"action":"ignore"}`)
		case 3:
			if !strings.Contains(prompt, `"approvedQuestion":"确认发送吗？"`) || strings.Contains(prompt, "背景音") {
				t.Error("confirmation context changed")
			}
			tool(w, `{"action":"click","x":5,"y":6,"done":true}`)
		default:
			t.Error("unexpected decision")
		}
	})
	f := newFixture(t, Config{ASRURL: a.addr, ProxyURL: model}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	peer := a.start(t, c, "continuous", "confirm")
	send(t, c, "utterance", "发送草稿")
	q := readUntil(t, c, "ask")
	peer.result(t, "天气预报背景音", true)
	if final := readUntil(t, c, "transcript"); final.Empty {
		// The question worker was still active when the check started.
		if final.ControlEpoch != q.ControlEpoch {
			t.Fatal(final)
		}
	} else {
		readUntil(t, c, "waiting")
		restored := readUntil(t, c, "ask")
		if restored.ActionID != q.ActionID || restored.AskKind != "confirm" || restored.Text != q.Text {
			t.Fatal(restored)
		}
	}
	writeEvent(t, c, contract.LiveClientEvent{Type: "confirm", ActionID: q.ActionID, Approved: new(true)})
	if act := receive(t, f.actions); act.Kind != contract.DesktopClick {
		t.Fatal(act)
	}
}

func TestHandsFreeDiagnosticsPrivacy(t *testing.T) {
	const secret = "SECRET-机密-live-687f988"
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	path := filepath.Join(t.TempDir(), "live.jsonl")
	t.Setenv("LIVE_METRICS_LOG", path)
	model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		tool(w, `{"actions":[{"action":"reply","status":"blocked","text":"`+secret+`"}],"done":true}`)
	})
	s := pendingSession(t, question{}, model)
	s.audioFrames = 7
	s.begin(t.Context(), func() {}, contract.LiveClientEvent{Type: "transcript", Text: secret, UtteranceID: secret})
	s.workers.Wait()
	turns, utterances := recentTurns.snapshot(), recentUtterances.snapshot()
	u := utterances[len(utterances)-1]
	if u.TraceID != turns[len(turns)-1].TraceID || u.Source != "asr" || u.Outcome != "blocked" || u.Chars != len([]rune(secret)) || u.AudioFrames != 7 || !u.SwitchedEpoch {
		t.Fatal(u)
	}
	var data []byte
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		data, _ = os.ReadFile(path)
		if bytes.Count(data, []byte("\n")) == 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if bytes.Count(data, []byte("\n")) != 2 || !strings.Contains(logs.String(), u.TraceID) {
		t.Fatal("missing diagnostics")
	}
	for _, field := range []string{"final_to_first_action_ms", "final_to_finish_ms", "reused_preflight"} {
		if bytes.Count(data, []byte(`"`+field+`":`)) != 2 {
			t.Fatalf("missing %s on turn or utterance", field)
		}
	}
	for _, field := range []string{"f2fa_ms=", "f2fin_ms=", "reused_preflight="} {
		if !strings.Contains(logs.String(), field) {
			t.Fatalf("missing %s summary", field)
		}
	}
	raw, err := json.Marshal([]any{turns, utterances})
	if err != nil || bytes.Contains(raw, []byte(secret)) || bytes.Contains(data, []byte(secret)) || strings.Contains(logs.String(), secret) {
		t.Fatal("private text in diagnostics")
	}
}

// End-to-end protocol check with the Python listener and its deterministic
// recognizer. A single stream carries two languages and idle endpoints.
func TestHandsFreePythonStream(t *testing.T) {
	var calls atomic.Int64
	model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		prompt, _ := modelInput(t, r)
		n := calls.Add(1)
		want := "hello"
		if n == 2 {
			want = "你好"
		}
		if !strings.HasSuffix(prompt, "Latest user instruction: "+want) {
			t.Error("unexpected final")
		}
		tool(w, `{"action":"click","x":5,"y":6,"done":true}`)
	})
	f := newFixture(t, Config{ASRURL: startPythonASR(t), ProxyURL: model}, "")
	c := f.dial(t)
	epoch := readUntil(t, c, "idle").ControlEpoch
	writeEvent(t, c, contract.LiveClientEvent{Type: "audio_start", Mode: "continuous", UtteranceID: "bilingual"})
	pcm := func(data []byte) {
		t.Helper()
		if err := c.WriteMessage(websocket.BinaryMessage, data); err != nil {
			t.Fatal(err)
		}
	}
	endpoint := []byte{255, 127}
	for i, marker := range [][]byte{{0, 64}, {0, 128}} {
		pcm(marker)
		pcm(endpoint)
		if act := receive(t, f.actions); act.ControlEpoch != epoch+int64(i+1) {
			t.Fatal(act)
		}
		if partial := readUntil(t, c, "transcript"); partial.Final || partial.Text == "" {
			t.Fatal(partial)
		}
		if final := readUntil(t, c, "transcript"); !final.Final || final.Empty {
			t.Fatal(final)
		}
		if ev := readUntil(t, c, "idle"); ev.ListenState != "listening" || ev.ControlEpoch != epoch+int64(i+1) {
			t.Fatal(ev)
		}
		if i == 0 {
			for range 4 {
				pcm(make([]byte, 32000))
				pcm(endpoint)
			}
		}
	}
	if calls.Load() != 2 || len(f.resets) != 2 {
		t.Fatal("expected two independent executions")
	}
}

func TestHandsFreePartialWarmsOnlyIdleVision(t *testing.T) {
	a := serveSpeech(t)
	model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		_, image := modelInput(t, r)
		if image != "AQ==" {
			t.Error("did not use speculative frame")
		}
		tool(w, `{"action":"reply","text":"ready","done":true}`)
	})
	f := newFixture(t, Config{ASRURL: a.addr, ProxyURL: model}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	peer := a.start(t, c, "continuous", "warm")
	peer.result(t, "  ", false)
	readUntil(t, c, "transcript")
	if f.captures.Load() != 0 {
		t.Fatal("captured for whitespace")
	}
	peer.result(t, "描述", false)
	readUntil(t, c, "transcript")
	for deadline := time.Now().Add(300 * time.Millisecond); f.captures.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if f.captures.Load() != 1 || len(f.resets) != 0 || len(f.issued) != 0 {
		t.Fatal("expected only a speculative capture")
	}
	peer.result(t, "描述屏幕", false)
	readUntil(t, c, "transcript")
	peer.result(t, "描述屏幕", true)
	readUntil(t, c, "reply")
	readUntil(t, c, "idle")
	if f.captures.Load() != 1 || len(f.issued) != 1 || lastTurn(t).ReusedPreflight {
		t.Fatal("partial was not debounced, or final captured again")
	}
}

func TestHandsFreeDiscardsStaleWarmFrame(t *testing.T) {
	for _, change := range []string{"expired", "epoch"} {
		t.Run(change, func(t *testing.T) {
			model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
				_, image := modelInput(t, r)
				if image != "Ag==" {
					t.Error("used stale capture")
				}
				tool(w, `{"action":"done"}`)
			})
			s := pendingSession(t, question{}, model)
			s.preCapture(t.Context())
			s.workers.Wait()
			if change == "expired" {
				s.warmStart = time.Now().Add(-750 * time.Millisecond)
			} else {
				s.epoch.Add(1)
			}
			s.begin(t.Context(), func() {}, contract.LiveClientEvent{Type: "transcript", Text: "描述桌面"})
			s.workers.Wait()
			if s.desktop.(*desktopStub).captures.Load() != 2 || lastTurn(t).DoneReason != "done" {
				t.Fatal("expected fresh capture")
			}
		})
	}
}

func TestHandsFreePostFinalTiming(t *testing.T) {
	for _, tc := range []struct{ name, plan string }{
		{"click", `{"action":"click","x":2,"y":3,"done":true}`},
		{"reply", `{"action":"reply","text":"answer","done":true}`},
		{"annotate", `{"action":"annotate","items":[{"kind":"box","box":[1,2,3,4]}],"done":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := proxy(t, func(w http.ResponseWriter, r *http.Request) {
				time.Sleep(10 * time.Millisecond)
				tool(w, tc.plan)
			})
			s := pendingSession(t, question{}, model)
			s.audioStart = time.Now().Add(-2 * time.Second)
			s.begin(t.Context(), func() {}, contract.LiveClientEvent{Type: "transcript", Text: "查看屏幕"})
			s.workers.Wait()
			m, u := lastSpeechMetrics(t)
			if m.FinalToFirstActionMS < 10 || m.FinalToFirstActionMS != m.TTFA_MS || m.FinalToFinishMS < m.FinalToFirstActionMS ||
				m.FinalToFinishMS != m.FinishedMS || m.FinalToFinishMS >= 2000 || u.DurationMS >= 2000 ||
				u.FinalToFirstActionMS != m.FinalToFirstActionMS || u.FinalToFinishMS != m.FinalToFinishMS || m.ReusedPreflight || u.ReusedPreflight {
				t.Fatal(m, u)
			}
			if (tc.name == "click") != (m.AppliedActions == 1) || (tc.name == "reply") != (m.ReplyCount == 1) || (tc.name == "annotate") != (m.AnnotationCount == 1) {
				t.Fatal(m)
			}
		})
	}
}
