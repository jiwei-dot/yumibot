package live

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

type desktopRPCResponse struct {
	JSONRPC string
	ID      int
	Error   *struct{ Code int }
	Result  struct {
		ProtocolVersion string
		Tools           []struct {
			Name        string
			InputSchema object
		}
		IsError           bool
		StructuredContent object
		Content           []struct {
			Type, Text, MimeType string
			Data                 []byte
		}
	}
}

func desktopRPC(t *testing.T, s *session, method, name string, args object) desktopRPCResponse {
	t.Helper()
	data, err := json.Marshal(object{"jsonrpc": "2.0", "id": 42, "method": method, "params": object{"name": name, "arguments": args}})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.serveDesktopMCP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/internal/live/mcp", bytes.NewReader(data)))
	var resp desktopRPCResponse
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.JSONRPC != "2.0" || resp.ID != 42 {
		t.Fatalf("invalid RPC response %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "private-") {
		t.Fatal("MCP leaked private text")
	}
	return resp
}

func inspectID(t *testing.T, s *session) string {
	t.Helper()
	resp := desktopRPC(t, s, "tools/call", "desktop_inspect", object{})
	id, _ := resp.Result.StructuredContent["snapshot_id"].(string)
	if id == "" {
		t.Fatal("missing snapshot")
	}
	return id
}

func actRPC(t *testing.T, s *session, id string, action object) desktopRPCResponse {
	t.Helper()
	return desktopRPC(t, s, "tools/call", "desktop_act", object{"snapshot_id": id, "action": action})
}

func TestDesktopMCPProtocol(t *testing.T) {
	s, d := captureFixture(t)
	if got := desktopRPC(t, s, "initialize", "", nil); got.Result.ProtocolVersion == "" {
		t.Fatal("no protocol version")
	}
	if got := desktopRPC(t, s, "ping", "", nil); got.Error != nil {
		t.Fatal(got.Error)
	}
	tools := desktopRPC(t, s, "tools/list", "", nil).Result.Tools
	if len(tools) != 3 {
		t.Fatal("wrong number of tools")
	}
	for i, name := range []string{"desktop_inspect", "desktop_act", "desktop_annotate"} {
		if tools[i].Name != name || tools[i].InputSchema["additionalProperties"] != false {
			t.Fatal(tools[i])
		}
	}
	inspect := tools[0].InputSchema
	flag := inspect["properties"].(object)["include_screenshot"].(object)
	if flag["type"] != "boolean" || flag["default"] != false || inspect["required"] != nil {
		t.Fatal(inspect)
	}
	if required := tools[1].InputSchema["required"].([]any); len(required) != 1 || required[0] != "action" {
		t.Fatal(required)
	}
	for _, tc := range []struct {
		method, body string
		status       int
	}{
		{"GET", "", 405},
		{"POST", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, 202},
		{"POST", `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"desktop_inspect"}}`, 202},
		{"POST", strings.Repeat("a", 65537), 413},
	} {
		w := httptest.NewRecorder()
		s.serveDesktopMCP(w, httptest.NewRequest(tc.method, "/", strings.NewReader(tc.body)))
		if w.Code != tc.status {
			t.Fatal(w.Code)
		}
	}
	for _, args := range []object{{"user_id": "user"}, {"sandbox_id": "sandbox"}, {"control_epoch": 42}, {"include_screenshot": "true"}} {
		if got := desktopRPC(t, s, "tools/call", "desktop_inspect", args); got.Error == nil || got.Error.Code != -32602 {
			t.Fatal("accepted untrusted fields")
		}
	}
	if d.captures.Load() != 0 {
		t.Fatal("unexpected capture")
	}
}

func TestDesktopMCPInspect(t *testing.T) {
	s, d := captureFixture(t)
	for _, args := range []object{{}, {"include_screenshot": false}} {
		res := desktopRPC(t, s, "tools/call", "desktop_inspect", args).Result
		var info object
		if len(res.Content) != 1 || res.Content[0].Type != "text" || json.Unmarshal([]byte(res.Content[0].Text), &info) != nil {
			t.Fatal("expected only accessibility JSON")
		}
		id, _ := info["snapshot_id"].(string)
		if id == "" || id != res.StructuredContent["snapshot_id"] || s.snapshot(id, false) == nil || info["available"] != true {
			t.Fatal("missing accessible snapshot")
		}
		items := info["elements"].([]any)
		if len(items) != 3 || items[0].(object)["name"] != "Search" || items[0].(object)["x"] != float64(250) || items[1].(object)["name"] != "" {
			t.Fatal("missing normalized or scrubbed controls")
		}
	}
	d.tree.Elements = nil
	if res := desktopRPC(t, s, "tools/call", "desktop_inspect", object{}).Result; len(res.Content) != 1 || res.Content[0].Type != "text" {
		t.Fatal("empty tree triggered an automatic screenshot")
	}
}

func TestDesktopMCPInspectScreenshot(t *testing.T) {
	s, d := captureFixture(t)
	for range 100 {
		d.tree.Elements = append(d.tree.Elements, contract.DesktopA11yElement{Name: strings.Repeat("x", 1000)})
	}
	res := desktopRPC(t, s, "tools/call", "desktop_inspect", object{"include_screenshot": true}).Result
	info := res.StructuredContent
	if len(res.Content) != 2 || res.Content[0].Type != "text" || res.Content[1].Type != "image" || res.Content[1].MimeType != "image/jpeg" || !json.Valid([]byte(res.Content[0].Text)) {
		t.Fatal("missing text or image")
	}
	checkMaskedJPEG(t, res.Content[1].Data)
	if info["snapshot_id"] == "" || info["snapshot_id"] != s.snapshots.id || info["screen_epoch"] != float64(9) || info["truncated"] != true || info["window"].(object)["title"] != "Example" || d.width.Load() != int64(captureWidth()) {
		t.Fatal("missing inspection metadata")
	}
	items := info["elements"].([]any)
	first := items[0].(object)
	if len(items) != 64 || first["x"] != float64(250) || first["y"] != float64(250) || items[1].(object)["name"] != "" || len(items[3].(object)["name"].(string)) != 80 {
		t.Fatal("unbounded or unnormalized controls")
	}
}

func TestDesktopMCPInspectSensitiveFocus(t *testing.T) {
	for i, args := range []object{{}, {"include_screenshot": true}} {
		s, d := captureFixture(t)
		inspectID(t, s)
		before := d.captures.Load()
		d.tree.Elements[i+1].Focused = true // Password role or explicit sensitive flag.
		blocked := desktopRPC(t, s, "tools/call", "desktop_inspect", args).Result
		if !blocked.IsError || len(blocked.Content) != 1 || blocked.Content[0].Type != "text" || !strings.Contains(blocked.Content[0].Text, "manually") || blocked.StructuredContent != nil || s.snapshots != nil || d.captures.Load() != before {
			t.Fatal("blocked inspect captured pixels or left the prior snapshot usable")
		}
	}
}

func TestDesktopMCPActEpochAndCoordinates(t *testing.T) {
	s, d := captureFixture(t)
	id := inspectID(t, s)
	click := object{"kind": "click", "x": 250, "y": 250}
	got := actRPC(t, s, id, click).Result.StructuredContent
	if got["applied"] != true || len(d.actions) != 1 {
		t.Fatal(got)
	}
	a := <-d.actions
	// This is the exact normalized C2 wire action. The runner's pixel()
	// conversion is also exercised against fake X11 in TestDesktopActions.
	if a.Kind != contract.DesktopClick || a.ControlEpoch != 42 || a.ScreenEpoch != 9 ||
		(a.X*1200+500)/1000 != 300 || (a.Y*600+500)/1000 != 150 {
		t.Fatal(a)
	}
	checkStale := func(id string) {
		t.Helper()
		got := actRPC(t, s, id, click).Result.StructuredContent
		if got["applied"] != false || got["stale"] != true || got["reason"] != "human_input_or_stale_snapshot" || len(d.actions) != 0 {
			t.Fatal(got)
		}
	}
	checkStale(id)
	other, _ := captureFixture(t)
	checkStale(inspectID(t, other))
	id = inspectID(t, s)
	s.epoch.Add(1)
	checkStale(id)
	id = inspectID(t, s)
	s.snapshots.expires = time.Now().Add(-time.Second)
	checkStale(id)
	id = inspectID(t, s)
	inspectID(t, s)
	checkStale(id)
}

func TestDesktopMCPActionGuards(t *testing.T) {
	s, d := captureFixture(t)
	d.tree.Elements = append(d.tree.Elements, contract.DesktopA11yElement{Name: "Submit order", Bounds: [4]int{90, 30, 60, 60}})
	for _, action := range []object{
		{"kind": "click", "x": 550, "y": 550},        // Password field.
		{"kind": "double_click", "x": 100, "y": 100}, // Submit order.
		{"kind": "type_text", "text": "rm -rf /tmp/test"},
		{"kind": "type_text", "text": "确认支付"},
		{"kind": "type_text", "text": "line one\nline two"},
		{"kind": "press_key", "keys": []string{"ctrl+Return"}},
		{"kind": "press_key", "keys": []string{"Delete"}},
	} {
		got := actRPC(t, s, inspectID(t, s), action).Result.StructuredContent
		if got["applied"] != false || got["needs_confirmation"] != true {
			t.Fatal("missing user confirmation", got)
		}
	}
	for _, action := range []object{
		{"kind": "click", "x": 1001, "y": 0}, {"kind": "drag", "x": 1, "y": 2, "to_x": 3, "to_y": 4},
		{"kind": "scroll", "delta_y": 2, "x": -1, "y": 0},
		{"kind": "open_app", "app": "terminal -e sh"}, {"kind": "open_app", "app": "files", "path": "relative"},
		{"kind": "open_app", "app": "browser", "url": "javascript:alert(1)"},
		{"kind": "open_app", "app": "browser", "url": "https://user@example.org"},
		{"kind": "open_app", "app": "terminal", "path": "/tmp"},
		{"kind": "wait", "wait_ms": 500, "control_epoch": 42}, {"kind": "wait", "wait_ms": 500, "screen_epoch": 9},
		{"kind": "wait", "wait_ms": 500, "approved": true}, {"kind": "wait", "wait_ms": 500, "sandbox_id": "sandbox"},
	} {
		got := actRPC(t, s, inspectID(t, s), action)
		if got.Error == nil || got.Error.Code != -32602 {
			t.Fatal("accepted invalid action", action)
		}
	}
	if len(d.actions) != 0 || len(s.out) != 0 {
		t.Fatal("blocked actions had side effects")
	}
}

func TestDesktopMCPActWithoutSnapshot(t *testing.T) {
	s, d := captureFixture(t)
	call := func(action object) desktopRPCResponse {
		return desktopRPC(t, s, "tools/call", "desktop_act", object{"action": action})
	}
	for _, action := range []object{
		{"kind": "click", "x": 250, "y": 250}, {"kind": "double_click", "x": 0, "y": 0},
		{"kind": "right_click", "x": 0, "y": 0}, {"kind": "scroll", "delta_y": 1},
		{"kind": "press_key", "keys": []string{"ctrl+l"}}, {"kind": "type_text", "text": "hello"},
	} {
		if got := call(action).Result.StructuredContent; got["stale"] != true || got["applied"] != false {
			t.Fatal("input without snapshot", action, got)
		}
	}
	for _, action := range []object{
		{"kind": "open_app", "app": "unknown"}, {"kind": "open_app", "app": "browser", "url": "file:///tmp"},
		{"kind": "open_app", "app": "files", "path": "relative"}, {"kind": "open_app", "app": "terminal", "url": "https://example.org"},
		{"kind": "wait", "wait_ms": 99}, {"kind": "wait", "wait_ms": 5001},
	} {
		if got := call(action); got.Error == nil || got.Error.Code != -32602 {
			t.Fatal("invalid direct action", action)
		}
	}
	for _, action := range []object{
		{"kind": "open_app", "app": "browser", "url": "https://example.org/submit"},
		{"kind": "open_app", "app": "files", "path": "/tmp/delete"},
	} {
		if got := call(action).Result.StructuredContent; got["needs_confirmation"] != true || got["applied"] != false {
			t.Fatal("unsafe direct navigation", got)
		}
	}
	open := object{"kind": "open_app", "app": "browser"}
	if got := actRPC(t, s, "stale", open).Result.StructuredContent; got["stale"] != true || len(d.actions) != 0 {
		t.Fatal("blocked action reached runner or stale ID ignored")
	}
	for _, app := range []string{"browser", "terminal", "files", "file_manager"} {
		got := call(object{"kind": "open_app", "app": app}).Result.StructuredContent
		if got["applied"] != true || len(d.actions) != 1 {
			t.Fatal(app, got)
		}
		if app == "files" {
			app = "file_manager"
		}
		if a := <-d.actions; a.Kind != contract.DesktopOpenApp || a.App != app || a.ControlEpoch != 42 || a.ScreenEpoch != 0 {
			t.Fatal(a)
		}
	}
	for _, ms := range []int{100, 2001, 5000} {
		got := call(object{"kind": "wait", "wait_ms": ms}).Result.StructuredContent
		total := 0
		for len(d.actions) > 0 {
			a := <-d.actions
			if a.Kind != contract.DesktopWait || a.ControlEpoch != 42 || a.WaitMS < 100 || a.WaitMS > 2000 {
				t.Fatal(a)
			}
			total += a.WaitMS
		}
		if got["applied"] != true || total != ms {
			t.Fatal(ms, total, got)
		}
	}
	if n := d.captures.Load(); n != 0 {
		t.Fatalf("unexpected desktop captures: %d", n)
	}
}

func TestDesktopMCPDirectNavigation(t *testing.T) {
	s, d := captureFixture(t)
	previous := inspectID(t, s)
	before := d.captures.Load()
	open := object{"kind": "open_app", "app": "browser", "url": "https://example.org"}
	got := desktopRPC(t, s, "tools/call", "desktop_act", object{"action": open}).Result.StructuredContent
	if got["applied"] != true || len(d.actions) != 4 || d.captures.Load() != before || s.snapshot(previous, false) != nil {
		t.Fatal("unexpected navigation or prior snapshot still usable", got)
	}
	for i, kind := range []contract.DesktopActionKind{contract.DesktopOpenApp, contract.DesktopPressKey, contract.DesktopTypeText, contract.DesktopPressKey} {
		a := <-d.actions
		if a.Kind != kind || a.ControlEpoch != 42 || a.ScreenEpoch != int64(i) {
			t.Fatal("navigation lost epoch", a)
		}
		if kind == contract.DesktopTypeText && a.Text != open["url"] {
			t.Fatal("wrong browser destination")
		}
	}
}

func TestDesktopMCPDirectActionTakeover(t *testing.T) {
	for _, action := range []object{
		{"kind": "open_app", "app": "browser", "url": "https://example.org"},
		{"kind": "wait", "wait_ms": 5000},
	} {
		for _, stale := range []bool{true, false} {
			s, d := captureFixture(t)
			d.apply = func(context.Context, contract.DesktopAction) (contract.DesktopActionResult, error) {
				if !stale {
					s.epoch.Add(1)
				}
				return contract.DesktopActionResult{Applied: !stale, Stale: stale, ScreenEpoch: 10}, nil
			}
			got := desktopRPC(t, s, "tools/call", "desktop_act", object{"action": action}).Result.StructuredContent
			if got["stale"] != true || got["applied"] != false || len(d.actions) != 1 || d.captures.Load() != 0 {
				t.Fatal("did not stop on takeover", action, got)
			}
		}
	}
}

func TestDesktopMCPActionExecution(t *testing.T) {
	s, d := captureFixture(t)
	for _, action := range []object{
		{"kind": "right_click", "x": 1000, "y": 0}, {"kind": "double_click", "x": 0, "y": 0},
		{"kind": "scroll", "x": 250, "y": 750, "delta_y": 2},
		{"kind": "wait", "wait_ms": 200}, {"kind": "press_key", "keys": []string{"ctrl+l"}},
		{"kind": "type_text", "text": "private-typed"}, {"kind": "open_app", "app": "terminal"},
		{"kind": "open_app", "app": "files", "path": "/tmp"}, {"kind": "open_app", "app": "browser", "url": "https://example.org"},
	} {
		got := actRPC(t, s, inspectID(t, s), action).Result.StructuredContent
		if got["applied"] != true || len(d.actions) == 0 {
			t.Fatal(got)
		}
		a := <-d.actions
		if string(a.Kind) != action["kind"] || a.ScreenEpoch != 9 || a.ControlEpoch != 42 {
			t.Fatal("incorrect runner request")
		}
		if a.Kind == contract.DesktopTypeText && a.Text != "private-typed" {
			t.Fatal("wrong clipboard contents")
		}
		if a.Kind == contract.DesktopScroll && (a.X != 250 || a.Y != 750 || a.DeltaY != 2) {
			t.Fatal(a)
		}
		if action["app"] == "files" && a.App != "file_manager" {
			t.Fatal(a.App)
		}
		if action["url"] != nil || action["path"] != nil {
			if len(d.actions) != 3 {
				t.Fatal("missing navigation actions")
			}
			for i, kind := range []contract.DesktopActionKind{contract.DesktopPressKey, contract.DesktopTypeText, contract.DesktopPressKey} {
				next := <-d.actions
				if next.Kind != kind || next.ControlEpoch != 42 || next.ScreenEpoch != int64(10+i) {
					t.Fatal("navigation lost epoch")
				}
			}
		}
	}
	mem, _ := json.Marshal(s.memory)
	if bytes.Contains(mem, []byte("private-typed")) || bytes.Contains(mem, []byte("example.org")) {
		t.Fatal("working memory retained typed text")
	}
	d.apply = func(_ context.Context, a contract.DesktopAction) (contract.DesktopActionResult, error) {
		s.epoch.Add(1)
		return contract.DesktopActionResult{Applied: true, ScreenEpoch: a.ScreenEpoch + 1}, nil
	}
	got := actRPC(t, s, inspectID(t, s), object{"kind": "open_app", "app": "browser", "url": "https://example.org"}).Result.StructuredContent
	if got["stale"] != true || len(d.actions) != 1 {
		t.Fatal("navigation continued across reset")
	}
}

func TestDesktopMCPAnnotate(t *testing.T) {
	s, _ := captureFixture(t)
	id := inspectID(t, s)
	call := func(args object) desktopRPCResponse {
		args["snapshot_id"] = id
		return desktopRPC(t, s, "tools/call", "desktop_annotate", args)
	}
	items := []object{{"kind": "box", "box": []int{0, 1, 900, 1000}, "text": "Bearer private-credential"}}
	for _, args := range []object{
		{"items": items, "reply": "card", "anchor": []int{1, 1001}},
		{"items": []object{{"kind": "box", "box": []int{-1, 2, 3, 4}}}, "reply": "card"},
		{"items": items, "reply": strings.Repeat("x", 801)},
		{"items": items, "reply": "card", "title": strings.Repeat("x", 41)},
		{"items": []object{{"kind": "callout", "anchor": []int{0, 1}, "text": " "}}},
	} {
		if got := call(args); got.Error == nil || len(s.out) != 0 {
			t.Fatal("invalid input produced an event")
		}
	}
	args := object{"items": items, "spotlight": true, "reply": "Bearer private-value", "title": "Hint", "anchor": []int{250, 300}}
	if got := call(args); got.Result.StructuredContent["accepted"] != true || len(s.out) != 2 {
		t.Fatal("missing presentation")
	}
	canvas, card := <-s.out, <-s.out
	if canvas.Type != "canvas" || canvas.Mode != "replace" || canvas.ControlEpoch != 42 || !canvas.Spotlight || len(canvas.Items) != 1 || canvas.Items[0].Text != "[redacted]" || !slices.Equal(canvas.Items[0].Box, []int{0, 1, 900, 1000}) {
		t.Fatal("bad canvas")
	}
	if card.Type != "reply" || card.Title != "Hint" || card.Text != "[redacted]" || card.ControlEpoch != 42 || card.ReplyID == "" || !slices.Equal(card.Anchor, []int{250, 300}) {
		t.Fatal("bad card")
	}
	s.epoch.Add(1)
	if got := call(args); got.Result.StructuredContent["stale"] != true || len(s.out) != 0 {
		t.Fatal("stale annotation delivered")
	}
}
