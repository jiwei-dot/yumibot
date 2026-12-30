package live

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

// Exercise the same required fields with sparse arguments and fully populated
// Responses arguments. A default in one field must never validate another.
func TestInvariantProviderZeroValueTolerance(t *testing.T) {
	size := screenshotSize{1280, 720}
	zero := object{
		"x": 0, "y": 0, "to_x": 0, "to_y": 0, "delta_y": 0, "keys": []string{""},
		"box": []int{0, 0, 0, 0}, "anchor": []int{0, 0, 0, 0}, "label": "", "text": "",
		"wait_ms": 0, "app": "", "items": []object{}, "spotlight": false, "title": "", "status": "", "ask_kind": "",
	}
	point := object{"x": 1100, "y": 700}
	badPoint := []object{{"x": -1}, {"y": 721}, {"x": nil}, {"y": nil}}
	cases := []struct {
		action  string
		valid   object
		invalid []object // changes to the valid arguments
	}{
		{"click", point, badPoint}, {"double_click", point, badPoint},
		{"right_click", point, badPoint}, {"move", point, badPoint},
		{"drag", object{"x": 0, "y": 10, "to_x": 1280, "to_y": 720},
			[]object{{"to_x": 1281}, {"to_y": nil}, {"x": nil}, {"y": -1}}},
		{"scroll", object{"delta_y": -1}, []object{{"delta_y": 0}, {"delta_y": 11}}},
		{"type_text", object{"text": "hello"}, []object{{"text": ""}, {"text": "\x00"}}},
		{"press_key", object{"keys": []string{"Return"}}, []object{{"keys": []string{""}}, {"keys": []string{}}, {"keys": []string{"-a"}}}},
		{"open_app", object{"app": "browser"}, []object{{"app": ""}, {"app": "other"}}},
		{"open_app", object{"app": "terminal"}, nil},
		{"open_app", object{"app": "file_manager"}, nil},
		{"wait", object{"wait_ms": 100}, []object{{"wait_ms": 0}, {"wait_ms": 99}, {"wait_ms": 2001}}},
		{"wait", object{"wait_ms": 2000}, nil},
		{"highlight", point, badPoint},
		{"reply", object{"text": strings.Repeat("答", 800), "title": strings.Repeat("题", 40)},
			[]object{{"text": " "}, {"text": strings.Repeat("答", 801)}, {"title": strings.Repeat("题", 41)},
				{"anchor": []int{0, 1, 2}}, {"anchor": []int{1, 721}}, {"status": "unknown"}}},
		{"ask_user", object{"text": "确认吗？"}, []object{{"text": ""}, {"text": strings.Repeat("问", 201)}, {"ask_kind": "other"}}},
		{"ask_user", object{"text": "确认发送吗？", "ask_kind": "confirm"}, nil},
		{"ask_user", object{"text": "搜索什么？", "ask_kind": "clarify"}, nil},
		{"clear_annotations", nil, nil}, {"done", nil, nil}, {"ignore", nil, nil},
	}
	check := func(action string, valid object, invalid []object) {
		t.Helper()
		for _, defaults := range []object{nil, zero} {
			args := object{"action": action}
			maps.Copy(args, defaults)
			maps.Copy(args, valid)
			for i, changes := range append([]object{nil}, invalid...) {
				test := maps.Clone(args)
				maps.Copy(test, changes)
				raw, err := json.Marshal(object{"actions": []object{test}, "label": "", "say": "", "done": false})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := decodeStep(raw, size); (err == nil) != (i == 0) {
					t.Errorf("expected valid=%t for %s, got %v", i == 0, raw, err)
				}
			}
		}
	}
	for _, tc := range cases {
		check(tc.action, tc.valid, tc.invalid)
	}
	for _, kind := range []string{"box", "circle", "arrow", "line", "callout"} {
		item := object{"kind": kind, "color": "", "box": zero["box"], "from": []int{0, 0},
			"to": []int{0, 0}, "anchor": zero["anchor"], "text": ""}
		bad := maps.Clone(item)
		switch kind {
		case "box", "circle":
			item["box"] = []int{1, 2, 1279, 720}
		case "arrow", "line":
			item["to"] = []int{1234, 700}
		case "callout":
			item["anchor"], item["text"] = []int{0, 0}, strings.Repeat("框", 80)
		}
		items := func(it object, n int) object { return object{"items": slices.Repeat([]object{it}, n)} }
		color, long := maps.Clone(item), maps.Clone(item)
		color["color"], long["text"] = "pink", strings.Repeat("框", 81)
		check("annotate", items(item, 8), []object{items(item, 0), items(item, 9), items(bad, 1),
			items(color, 1), items(long, 1), items(object{"kind": "other"}, 1)})
	}
	for _, raw := range []string{
		`{"action":""}`, `{"actions":[{"action":"done"},{"action":"clear_annotations"}]}`,
		`{"actions":[{"action":"click","x":1,"y":1},{"action":"ignore"}]}`,
		`{"actions":[{"action":"ask_user","text":"发送吗？","ask_kind":"confirm"},{"action":"press_key","keys":["Return"]}]}`,
	} {
		if _, err := decodeStep([]byte(raw), size); err == nil {
			t.Errorf("accepted invalid control %s", raw)
		}
	}
}

func TestInvariantMultiResolutionCoordinateConservation(t *testing.T) {
	for _, size := range []image.Point{{1280, 720}, {1600, 900}, {1920, 1080}, {1440, 900}, {720, 1280}} {
		t.Run(size.String(), func(t *testing.T) {
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, image.NewGray(image.Rectangle{Max: size}), nil); err != nil {
				t.Fatal(err)
			}
			plans := make(chan string, 1)
			addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
				select {
				case plan := <-plans:
					tool(w, plan)
				default:
					t.Error("unexpected extra model turn")
					tool(w, `{"action":"done"}`)
				}
			})
			f := newFixture(t, Config{ProxyURL: addr}, "")
			f.imageJPEG = buf.Bytes() // Width/Height metadata deliberately differs.
			c := f.dial(t)
			readUntil(t, c, "idle")
			check := func(name string, normalized, pixels []int) {
				t.Helper()
				if len(normalized) != len(pixels) {
					t.Fatalf("%s: got %v for %v", name, normalized, pixels)
				}
				for i, n := range normalized {
					extent := []int{size.X, size.Y}[i%2]
					// Same nearest-pixel conversion and edge clamp as the desktop.
					got := min((n*extent+500)/1000, extent-1)
					if d := got - pixels[i]; n < 0 || n > 1000 || d < -1 || d > 1 {
						t.Errorf("%s: %v -> %v, coordinate %d returned %d", name, pixels, normalized, i, got)
					}
				}
			}
			rng := rand.New(rand.NewPCG(42, 7))
			for i := range 6 {
				p := []int{rng.IntN(size.X / 2), rng.IntN(size.Y / 2)}
				q := []int{size.X - rng.IntN(size.X/2), size.Y - rng.IntN(size.Y/2)}
				if i == 0 {
					p, q = []int{0, 0}, []int{size.X, size.Y}
				}
				box := slices.Concat(p, q)
				raw, err := json.Marshal(object{"actions": []object{
					{"action": "click", "x": p[0], "y": p[1]},
					{"action": "drag", "x": q[0], "y": q[1], "to_x": p[0], "to_y": p[1]},
					{"action": "annotate", "items": []object{
						{"kind": "box", "box": box}, {"kind": "arrow", "from": p, "to": q},
						{"kind": "callout", "anchor": q, "text": "target"},
					}},
					{"action": "reply", "text": "answer", "anchor": box},
				}, "done": true})
				if err != nil {
					t.Fatal(err)
				}
				plans <- string(raw)
				send(t, c, "utterance", "locate targets")
				click, drag := receive(t, f.actions), receive(t, f.actions)
				check("click", []int{click.X, click.Y}, p)
				check("drag start", []int{drag.X, drag.Y}, q)
				check("drag end", []int{drag.ToX, drag.ToY}, p)
				canvas := readUntil(t, c, "canvas")
				if canvas.Mode == "clear" {
					canvas = readUntil(t, c, "canvas")
				}
				if len(canvas.Items) != 3 {
					t.Fatal(canvas)
				}
				check("box", canvas.Items[0].Box, box)
				check("from", canvas.Items[1].From, p)
				check("to", canvas.Items[1].To, q)
				check("point anchor", canvas.Items[2].Anchor, q)
				check("rectangle anchor", readUntil(t, c, "reply").Anchor, box)
				readUntil(t, c, "idle")
			}
		})
	}
}

// The model can only act on the frame it received. The launcher's taskbar
// changes after 100 ms, before a focusable window exists. A wait advances
// the simulated desktop clock without relying on wall-clock scheduling.
func TestInvariantSlowAppLaunchNeverPrematurelyFinishes(t *testing.T) {
	for _, tc := range []struct {
		key, launch string
	}{
		{"Return", `{"actions":[{"action":"open_app","app":"browser"}],"done":false}`},
		// An unsafe plan must be discarded after launch even if marked final.
		{"F5", `{"actions":[{"action":"open_app","app":"browser"},{"action":"press_key","keys":["ctrl+l"]},{"action":"type_text","text":"too early"}],"done":true}`},
	} {
		t.Run(tc.key, func(t *testing.T) {
			var windowSeen, destinationSeen atomic.Bool
			addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
				_, image := modelInput(t, r)
				frame, err := base64.StdEncoding.DecodeString(image)
				if err != nil {
					t.Error(err)
				}
				switch string(frame) {
				case "desktop":
					tool(w, tc.launch)
				case "taskbar":
					tool(w, `{"action":"wait","wait_ms":600,"done":true}`)
				case "window":
					windowSeen.Store(true)
					tool(w, fmt.Sprintf(`{"actions":[{"action":"type_text","text":"destination"},{"action":"press_key","keys":[%q]}],"done":true}`, tc.key))
				case "destination":
					destinationSeen.Store(true)
					tool(w, `{"action":"done"}`)
				default:
					t.Errorf("unexpected observation %q", frame)
					tool(w, `{"action":"done"}`)
				}
			})
			f := newFixture(t, Config{ProxyURL: addr}, "")
			var elapsed time.Duration
			var launched, navigated bool
			f.frame = func(n int64) contract.DesktopFrame {
				scene := "desktop"
				if launched {
					elapsed += 100 * time.Millisecond
					scene = "taskbar"
					if elapsed >= 700*time.Millisecond {
						scene = "window"
					}
				}
				if navigated {
					scene = "destination"
				}
				return contract.DesktopFrame{ScreenEpoch: n, FrameHash: scene, ImageJPEG: []byte(scene)}
			}
			f.apply = func(_ context.Context, a contract.DesktopAction) (contract.DesktopActionResult, error) {
				switch a.Kind {
				case contract.DesktopOpenApp:
					if launched || a.App != "browser" {
						t.Errorf("bad launch %+v", a)
					}
					launched = true
				case contract.DesktopWait:
					if !launched || a.WaitMS != 600 {
						t.Errorf("bad wait %+v", a)
					}
					elapsed += time.Duration(a.WaitMS) * time.Millisecond
				case contract.DesktopTypeText, contract.DesktopPressKey:
					if !windowSeen.Load() || a.Text == "too early" {
						t.Errorf("acted before observing foreground window %+v", a)
					}
					navigated = a.Kind == contract.DesktopPressKey
				default:
					t.Errorf("unexpected action %+v", a)
				}
				return contract.DesktopActionResult{Applied: true}, nil
			}
			c := f.dial(t)
			readUntil(t, c, "idle")
			send(t, c, "utterance", "打开浏览器并访问目标网页")
			done := 0
			for {
				var ev contract.LiveServerEvent
				if err := c.ReadJSON(&ev); err != nil {
					t.Fatal(err)
				}
				if ev.Type == "error" || ev.Done && !destinationSeen.Load() {
					t.Fatalf("premature termination %+v", ev)
				}
				if ev.Done {
					done++
				}
				if ev.State == contract.LiveIdle {
					break
				}
			}
			if done != 1 || !destinationSeen.Load() || len(f.actions) != 4 {
				t.Fatalf("completion count %d, destination seen %t, actions %d", done, destinationSeen.Load(), len(f.actions))
			}
		})
	}
}

func TestInvariantSilentAndCleanOutputContract(t *testing.T) {
	const prompt = "private-instruction"
	const reply = "private-reply"
	plans := make(chan string, 1)
	addr := proxy(t, func(w http.ResponseWriter, r *http.Request) {
		input, _ := modelInput(t, r)
		if strings.Contains(input, "Latest user instruction: 解释第二个") {
			for _, want := range []string{"a2", "callout", "private-caption", reply} {
				if !strings.Contains(input, want) {
					t.Errorf("missing context for follow-up: %s", want)
				}
			}
		}
		select {
		case plan := <-plans:
			tool(w, plan)
		default:
			t.Error("unexpected extra model request")
			tool(w, `{"action":"done"}`)
		}
	})
	f := newFixture(t, Config{ProxyURL: addr}, "")
	c := f.dial(t)
	readUntil(t, c, "idle")
	run := func(text, plan string) []contract.LiveServerEvent {
		t.Helper()
		plans <- plan
		send(t, c, "utterance", text)
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		var events []contract.LiveServerEvent
		for {
			var ev contract.LiveServerEvent
			if err := c.ReadJSON(&ev); err != nil {
				t.Fatal(err)
			}
			switch ev.Type {
			case "say", "error":
				t.Fatalf("unexpected output %+v", ev)
			case "reply", "canvas", "ask":
				events = append(events, ev)
			}
			if ev.State == contract.LiveIdle || ev.Type == "ask" {
				return events
			}
		}
	}
	checkMetrics := func(m TurnMetrics) {
		t.Helper()
		raw, err := json.Marshal(m)
		if err != nil || m.RoutineSayCount != 0 {
			t.Fatal(err, m)
		}
		for _, private := range []string{prompt, reply, "private-", "ticket-", "Bearer ", "解释第二个", "alice"} {
			if bytes.Contains(raw, []byte(private)) {
				t.Error("private data in metrics")
			}
		}
	}
	for _, voice := range []bool{true, false} {
		writeEvent(t, c, contract.LiveClientEvent{Type: "set_mode", VoiceOut: &voice})
		for _, op := range []string{`"action":"click","x":4,"y":6`, `"action":"type_text","text":"private-input"`, `"action":"scroll","delta_y":1`} {
			events := run(prompt, `{`+op+`,"done":true,"say":"private-chatter"}`)
			m := lastTurn(t)
			checkMetrics(m)
			if len(events) != 0 || m.AppliedActions != 1 || m.DoneReason != "verified_final" {
				t.Fatal(events, m)
			}
		}
	}
	before, actions := f.captures.Load(), len(f.actions)
	events := run(prompt, `{"actions":[
		{"action":"annotate","spotlight":true,"items":[
			{"kind":"circle","box":[20,30,700,800],"color":"green","id":"untrusted","anchor":[0,0,0,0]},
			{"kind":"callout","anchor":[2,4],"text":"private-caption","color":"red","box":[0,0,0,0]}]},
		{"action":"reply","text":"private-reply","title":"private-title","status":"summary","anchor":[0,0,0,0]}],
		"done":true,"say":"private-chatter"}`)
	if len(events) != 2 || events[0].Type != "canvas" || events[1].Type != "reply" {
		t.Fatal(events)
	}
	canvas, card := events[0], events[1]
	if canvas.Mode != "replace" || canvas.Revision <= 0 || !canvas.Spotlight || len(canvas.Items) != 2 ||
		canvas.Items[0].ID != "a1" || canvas.Items[1].ID != "a2" || canvas.Items[0].Color != "green" ||
		len(canvas.Items[0].Anchor) != 0 || len(canvas.Items[1].Box) != 0 || card.Text != reply ||
		card.ReplyID == "" || card.Status != "summary" || len(card.Anchor) != 0 {
		t.Fatal(canvas, card)
	}
	m := lastTurn(t)
	checkMetrics(m)
	if m.AnnotationCount != 2 || m.ReplyCount != 1 || m.AppliedActions != 0 || m.SettleMS != 0 ||
		m.VisionCalls != 1 || f.captures.Load() != before+1 || len(f.actions) != actions {
		t.Fatal("presentation required desktop work or extra verification", m)
	}
	events = run("解释第二个", `{"action":"ask_user","text":"private-question","say":"private-voice"}`)
	if len(events) != 3 || events[0].Type != "canvas" || events[0].Mode != "clear" ||
		events[0].Revision <= canvas.Revision || events[1].Type != "reply" || events[1].Mode != "clear" ||
		events[2].Type != "ask" || events[2].ActionID == "" || events[2].Text != "private-question" {
		t.Fatal(events)
	}
}

func TestInvariantRealPythonASRContract(t *testing.T) {
	// Connect directly so the Go bridge cannot synthesize a missing final.
	addr := startPythonASR(t)
	c, _, err := websocket.DefaultDialer.Dial("ws://"+addr+"/ws/asr", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	command := func(kind, id string) {
		writeEvent(t, c, contract.LiveClientEvent{Type: kind, UtteranceID: id, SampleRate: 16000})
	}
	pcm := func() {
		t.Helper()
		if err := c.WriteMessage(websocket.BinaryMessage, []byte{0, 64}); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(id, text string, final bool) {
		t.Helper()
		var ev contract.LiveServerEvent
		if err := c.ReadJSON(&ev); err != nil {
			t.Fatal(err)
		}
		if ev.Type != "transcript" || ev.UtteranceID != id || ev.Text != text || ev.Final != final || ev.Empty != (final && text == "") {
			t.Fatalf("expected %s %q final=%t, received %+v", id, text, final, ev)
		}
	}
	command("start", "speech")
	pcm()
	expect("speech", "hello", false)
	command("commit", "speech")
	expect("speech", "hello!", true)
	command("commit", "speech")
	pcm() // In-flight PCM after a terminal must not start another utterance.
	command("start", "silence")
	command("commit", "silence")
	expect("silence", "", true)
	command("commit", "silence")
	command("start", "interrupted")
	pcm()
	expect("interrupted", "hello", false)
	command("reset", "interrupted")
	command("commit", "interrupted")
	// Ordered messages make the next terminal a barrier for duplicate or
	// stale transcripts, without a timing-dependent silence assertion.
	command("start", "fresh")
	command("reset", "interrupted")
	command("commit", "fresh")
	expect("fresh", "", true)
}
