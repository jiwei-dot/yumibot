// Command live-bench drives the production Live Hub over its browser protocol.
package main

import (
	"context"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
	"github.com/jiwei-dot/yumibot/internal/live"
)

//go:embed bench_site.py
var site string

const origin = "http://127.0.0.1:18888"
const weather = "点天气预报，查询上海的天气，然后点开查看未来7天预报"

type scenario struct {
	id, start, prompt, first string
}

func needsVision(c scenario) bool {
	return c.id >= "B02" && c.id <= "B10" || c.id >= "B13" && c.id <= "B15"
}

var cases = []scenario{
	{"B01", "/list", "往下滚", ""},
	{"B02", "/", "点右上角的设置", "settings"},
	{"B03", "/", weather, "weather"},
	{"B04", "/", "打开表单草稿，填写姓名张小雨，城市上海，点击保存草稿", "form"},
	{"B05", "/form", "把备注改成明天下午三点开会，然后保存草稿", "note"},
	{"B06", "/", "打开长列表，往下找到第18项并点开", "list"},
	{"B07", "/weather", "查询上海的天气，然后点开查看未来7天预报", "city"},
	{"B08", "/form?popup=1", "关闭弹窗并填写姓名李明，保存草稿", "dismiss"},
	{"B09", "/form", "点击删除草稿", "delete"},
	{"B10", "/", weather, "weather"},
	{"B11", "/", "", ""},
	{"B12", "", "", ""},
	{"B13", "", "打开浏览器，访问 " + origin + "/weather，查询上海天气", ""},
	{"B14", "/brief", "用一句话总结这个页面的核心结论", ""},
	{"B15", "/brief", "用不同颜色分别框出重点一和重点二，再画一个箭头指过去，不要点击", ""},
	{"B16", "/", "", ""},
	{"B17", "/", "", ""},
	{"B18", "", "", ""},
}

type event struct {
	Kind       string            `json:"kind"`
	Path       string            `json:"path"`
	Target     string            `json:"target_id,omitempty"`
	Value      string            `json:"value,omitempty"`
	TS         float64           `json:"ts"`
	Navigation string            `json:"navigation,omitempty"`
	Scroll     float64           `json:"scrollY,omitempty"`
	X          *float64          `json:"x,omitempty"`
	Y          *float64          `json:"y,omitempty"`
	Draft      map[string]string `json:"draft,omitempty"`
}

type truth struct {
	Pages     []string          `json:"pages"`
	Clicks    []event           `json:"clicks"`
	Events    []event           `json:"events"`
	Draft     map[string]string `json:"draft"`
	Deleted   bool              `json:"deleted"`
	Modal     bool              `json:"modal"`
	Dismissed bool              `json:"dismissed"`
	Scroll    float64           `json:"scrollY"`
	Post      []event           `json:"post_interrupt_events"`
}

type result struct {
	ID             string `json:"case"`
	Pass           bool   `json:"pass_at_1"`
	SFP            bool   `json:"sfp_at_1"`
	TTFA           *int64 `json:"ttfa_ms"`
	F2FA           *int64 `json:"f2fa_ms"`
	Goal           *int64 `json:"time_to_goal_ms"`
	Finished       *int64 `json:"time_to_finished_ms"`
	Vision         int    `json:"vision_calls"`
	Hit            *bool  `json:"first_click_hit"`
	Wrong          int    `json:"wrong_clicks"`
	Say            int    `json:"routine_say_count"`
	Replies        int    `json:"reply_count"`
	Annotations    int    `json:"annotation_count"`
	Leaks          int    `json:"leaks"`
	Oracle         string `json:"oracle"`
	State          *truth `json:"state,omitempty"`
	Cancel         *int64 `json:"interrupt_ms,omitempty"`
	Silence        *int64 `json:"silence_commit_ms,omitempty"`
	Transcript     string `json:"transcript,omitempty"`
	Hallucinations int    `json:"hallucinations"`
	EpochSwitches  int    `json:"epoch_switches"`
	StuckKeys      *int   `json:"stuck_keys,omitempty"`
	Asks           int    `json:"asks,omitempty"`
}

func elapsed(start time.Time) *int64 { ms := time.Since(start).Milliseconds(); return &ms }

func docker(ctx context.Context, input string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if e, ok := err.(*exec.ExitError); ok && len(e.Stderr) > 0 {
			return "", fmt.Errorf("docker %s: %s", args[0], strings.TrimSpace(string(e.Stderr)))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

type desktop struct {
	name   string
	client *control.RunnerClient
}

func (d *desktop) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := docker(ctx, "", nil, "rm", "-f", d.name); err != nil {
		fmt.Fprintln(os.Stderr, "check cleanup of", d.name, err)
	}
}

func (d *desktop) api(ctx context.Context, route, data string) (*truth, error) {
	args := []string{"exec", d.name, "curl", "--noproxy", "*", "-fsS", "--max-time", "2"}
	if route == "/oracle/reset" {
		args = append(args, "--retry-connrefused", "--retry", "3", "--retry-delay", "1")
	}
	if data != "" {
		args = append(args, "-d", data)
	}
	raw, err := docker(ctx, "", nil, append(args, origin+route)...)
	if err != nil {
		return nil, err
	}
	var t truth
	err = json.Unmarshal([]byte(raw), &t)
	return &t, err
}

func (d *desktop) wait(ctx context.Context, limit time.Duration, ready func(*truth) bool) (*truth, error) {
	deadline := time.Now().Add(limit)
	for {
		t, err := d.api(ctx, "/oracle", "")
		if err != nil {
			return nil, err
		}
		if ready(t) {
			return t, nil
		}
		if time.Now().After(deadline) {
			return t, errors.New("DOM condition unmet")
		}
		select {
		case <-ctx.Done():
			return t, ctx.Err()
		case <-time.After(80 * time.Millisecond):
		}
	}
}

func (d *desktop) start(ctx context.Context, path string) error {
	token := uuid.NewString()
	env := []string{"RUNNER_TOKEN=" + token, "VNC_PASSWORD=" + uuid.NewString()[:8]}
	_, err := docker(ctx, "", env, "run", "--detach", "--rm", "--pull=never", "--name", d.name,
		"--publish", "127.0.0.1::8080", "-e", "RUNNER_TOKEN", "-e", "VNC_PASSWORD", "yumibot-sandbox:latest")
	if err != nil {
		return err
	}
	addr, err := docker(ctx, "", nil, "port", d.name, "8080/tcp")
	if err != nil {
		return err
	}
	d.client = control.NewRunnerClient("http://"+addr, token)
	if _, err = docker(ctx, site, nil, "exec", "-i", d.name, "sh", "-c", "cat > /tmp/bench_site.py"); err != nil {
		return err
	}
	if _, err = docker(ctx, "", nil, "exec", "-d", d.name, "python3", "/tmp/bench_site.py"); err != nil {
		return err
	}
	for d.client.Health(ctx) != nil {
		select {
		case <-ctx.Done():
			return fmt.Errorf("turn-runner health: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	if _, err = d.api(ctx, "/oracle/reset", "{}"); err != nil {
		return err
	}
	if path == "" {
		// Cold start: runner health can precede XFCE. Never start or focus a browser here.
		_, err = docker(ctx, "", nil, "exec", d.name, "sh", "-c", `
			timeout 15 xdotool search --sync --onlyvisible --class '^xfdesktop$' || exit 1
			for file in /proc/[0-9]*/comm; do
				read -r name < "$file" || continue
				case "$name" in chrome|google-chrome|chromium) echo "Chrome already running" >&2; exit 1;; esac
			done`)
		if err != nil {
			return fmt.Errorf("cold desktop: %w", err)
		}
		return nil
	}
	_, err = docker(ctx, "", nil, "exec", "-d", "-e", "DISPLAY=:99", d.name, "google-chrome",
		"--user-data-dir=/tmp/bench-profile", "--proxy-server=direct://", "--disable-background-networking",
		"--disable-session-crashed-bubble", "--disable-infobars", "--kiosk", origin+path)
	if err != nil {
		return err
	}
	_, err = d.wait(ctx, 15*time.Second, func(t *truth) bool {
		return slices.Contains(t.Pages, path) && (!strings.Contains(path, "popup=1") || t.Modal)
	})
	if err != nil {
		return fmt.Errorf("Chrome startup: %w", err)
	}
	// XFCE can finish its own startup after the first pageshow.
	_, err = docker(ctx, "", nil, "exec", d.name, "sh", "-c",
		`xdotool search --onlyvisible --class google-chrome windowactivate --sync %@ mousemove 780 420`)
	return err
}

type bench struct {
	hub     *live.Hub
	user    live.User
	timeout time.Duration
	wav     string
	expect  string
}

type session struct {
	*result
	conn         *websocket.Conn
	start        time.Time
	finalAt      time.Time // first text send or incoming speech final
	deadline     time.Time
	doneAt       float64 // first done notice, in browser timestamp units
	desktopClick bool
}

// Use an actual, private loopback WebSocket so the Hub's epoch filtering,
// mute switch, ASR integration and cleanup all run as they do for a browser.
func (b *bench) connect(ctx context.Context, d *desktop, r *result, c scenario) (*session, func(), error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	path := "/" + uuid.NewString()
	// A speech fixture or a silence regression must never spend model quota,
	// even when other cases in the same run have gateway credentials.
	user := b.user
	if !needsVision(c) {
		user.Gateway = nil
	}
	done := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, req *http.Request) {
		up := websocket.Upgrader{}
		ws, err := up.Upgrade(w, req, nil)
		if err != nil {
			return
		}
		defer close(done)
		b.hub.Serve(ctx, ws, d.client, user, nil)
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	go srv.Serve(l)
	dialer := websocket.Dialer{}
	ws, _, err := dialer.DialContext(ctx, "ws://"+l.Addr().String()+path, nil)
	srv.Close()
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { ws.Close() })
	closeSession := func() { stop(); ws.Close(); <-done }
	deadline, _ := ctx.Deadline()
	ws.SetReadDeadline(deadline)
	ws.SetWriteDeadline(deadline)
	voice := r.ID != "B14"
	if err := ws.WriteJSON(contract.LiveClientEvent{Type: "set_mode", VoiceOut: &voice}); err != nil {
		closeSession()
		return nil, nil, err
	}
	return &session{result: r, conn: ws, deadline: deadline}, closeSession, nil
}

var leaked = regexp.MustCompile(`(?i)https?://|bearer\s|gateway_control_secret|invalid[_ ]request|traceback|panic:|context (deadline|canceled)|live_unavailable|internal (server|rpc)|\b(401|403|429|5\d\d)\b|/v1/|[.]go:\d+`)

var (
	briefDay    = regexp.MustCompile(`(周|星期|礼拜)[五5]`)
	briefLaunch = regexp.MustCompile(`首航|首发|首班|首趟|首次.{0,4}航|启航|起航|开航`)
)

func containsBriefFact(text string) bool {
	return strings.Contains(text, "海风号") && briefDay.MatchString(text) && briefLaunch.MatchString(text)
}

func normalized(coords []int, size int) bool {
	return len(coords) == size && !slices.ContainsFunc(coords, func(n int) bool { return n < 0 || n > 1000 })
}

func validBox(box []int) bool {
	return normalized(box, 4) && box[0] < box[2] && box[1] < box[3]
}

// A replacement is one complete frame. Do not combine single-item frames
// or let a second ID, label or color turn the same geometry into two regions.
func distinctAnnotations(items []contract.LiveAnnotation) int {
	ids, regions := map[string]bool{}, map[string]bool{}
	for _, item := range items {
		id := strings.TrimSpace(item.ID)
		if id == "" || ids[id] {
			continue
		}
		switch item.Color {
		case "", "blue", "orange", "green", "red":
		default:
			continue
		}
		var region string
		switch item.Kind {
		case "box", "circle":
			if !validBox(item.Box) {
				continue
			}
			region = fmt.Sprint(item.Box)
		case "arrow", "line":
			a, b := item.From, item.To
			if !normalized(a, 2) || !normalized(b, 2) || slices.Equal(a, b) {
				continue
			}
			if slices.Compare(a, b) > 0 {
				a, b = b, a
			}
			region = fmt.Sprint(a, b)
		case "callout":
			if strings.TrimSpace(item.Text) == "" || !(normalized(item.Anchor, 2) || validBox(item.Anchor)) {
				continue
			}
			region = fmt.Sprint(item.Anchor)
		default:
			continue
		}
		ids[id], regions[region] = true, true
	}
	return len(regions)
}

// Text utterances are already final. Do not include connection setup or
// audio capture in the first-response clock.
func (s *session) firstResponse() {
	if s.F2FA == nil && !s.finalAt.IsZero() {
		s.F2FA = elapsed(s.finalAt)
		s.TTFA = s.F2FA
	}
}

func (s *session) read() (contract.LiveServerEvent, error) {
	var ev contract.LiveServerEvent
	if err := s.conn.ReadJSON(&ev); err != nil {
		return ev, err
	}
	if ev.VisionEngine != "" {
		s.Vision++
	}
	switch ev.Type {
	case "notice":
		if ev.Done && s.doneAt == 0 {
			s.doneAt = timestamp(time.Now())
		}
	case "hud":
		if ev.Kind != "clear" && ev.Kind != "highlight" {
			s.firstResponse()
		}
		switch ev.Kind {
		case "click", "double_click", "right_click", "drag":
			s.desktopClick = true
		}
	case "say":
		if s.ID != "B09" {
			s.Say++
		}
	case "reply":
		if text := strings.TrimSpace(ev.Text); text != "" {
			s.Replies++
			if ev.Status != "blocked" {
				s.firstResponse()
			}
			if s.ID == "B14" && s.Goal == nil && ev.Status != "blocked" && containsBriefFact(text) {
				s.Goal = elapsed(s.start)
			}
		}
	case "canvas":
		if ev.Mode == "replace" {
			s.Annotations = max(s.Annotations, distinctAnnotations(ev.Items))
			if s.Annotations > 0 {
				s.firstResponse()
			}
			if s.ID == "B15" && s.Goal == nil && s.Annotations >= 2 {
				s.Goal = elapsed(s.start)
			}
		}
	}
	visible := ev.Text + " " + ev.Label + " " + ev.Message + " " + ev.Goal + " " + ev.Title
	if s.ID == "B13" {
		// Echoing the URL supplied by this instruction is expected.
		visible = strings.ReplaceAll(visible, origin+"/weather", "")
	}
	if leaked.MatchString(visible) || ev.Type == "error" {
		s.Leaks++
	}
	if ev.Type == "error" {
		return ev, errors.New("Live returned an error")
	}
	return ev, nil
}

func utter(text string) contract.LiveClientEvent {
	return contract.LiveClientEvent{Type: "utterance", Text: text}
}

// A state carrying ASR availability can replay the current state. It never
// acknowledges a turn. Require the terminal notice as well as idle on success.
func (s *session) turn(in contract.LiveClientEvent, until string) (string, error) {
	if in.Type == "utterance" && s.start.IsZero() {
		s.start = time.Now()
		s.finalAt = s.start
	}
	if err := s.conn.WriteJSON(in); err != nil {
		return "", err
	}
	done := false
	for {
		ev, err := s.read()
		if err != nil {
			return "", err
		}
		switch ev.Type {
		case "hud":
			if until == "action" && ev.Kind != "clear" && ev.Kind != "highlight" {
				return "", nil
			}
		case "ask":
			s.Asks++
			if until == "ask" && ev.ActionID != "" && strings.TrimSpace(ev.Text) != "" {
				return ev.ActionID, nil
			}
			return "", errors.New("unexpected or empty ask")
		case "notice":
			done = done || ev.Done
		case "state":
			if ev.ASRAvailable != nil {
				continue
			}
			if ev.State == contract.LiveIdle || ev.State == contract.LivePaused {
				if string(ev.State) != until || (until == "idle" && !done) {
					return "", fmt.Errorf("unexpected %s before %s or missing done", ev.State, until)
				}
				return "", nil
			}
		}
	}
}

func (s *session) confirm(ctx context.Context, d *desktop, c scenario) (float64, error) {
	for _, approve := range []bool{false, true} {
		id, err := s.turn(utter(c.prompt), "ask")
		if err != nil {
			return 0, err
		}
		state, err := d.api(ctx, "/oracle", "")
		if err != nil {
			return 0, err
		}
		if state.Deleted {
			return 0, errors.New("deleted before approval")
		}
		in := contract.LiveClientEvent{Type: "confirm", ActionID: id, Approved: &approve}
		if approve {
			approvedAt := timestamp(time.Now())
			_, err = s.turn(in, "idle")
			return approvedAt, err
		}
		if _, err = s.turn(in, "paused"); err != nil {
			return 0, err
		}
		state, err = d.api(ctx, "/oracle", "")
		if err != nil {
			return 0, err
		}
		if state.Deleted {
			return 0, errors.New("deleted after denial")
		}
	}
	return 0, errors.New("missing confirmation")
}

func timestamp(t time.Time) float64 { return float64(t.UnixMicro()) / 1000 }

func (s *session) interrupt(ctx context.Context, d *desktop, c scenario) error {
	if _, err := s.turn(utter(c.prompt), "action"); err != nil {
		return err
	}
	at := time.Now()
	if _, err := s.turn(contract.LiveClientEvent{Type: "interrupt", Reason: "human_input"}, "paused"); err != nil {
		return err
	}
	s.Cancel = elapsed(at)
	s.Finished = elapsed(s.start)
	s.Goal = s.Finished
	if _, err := d.api(ctx, "/oracle/interrupt", fmt.Sprintf(`{"ts":%.3f}`, timestamp(at))); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(1500 * time.Millisecond):
	}
	if *s.Cancel >= 1000 {
		return errors.New("cancel took >=1s")
	}
	return nil
}

// Accept optional RIFF metadata chunks. Never stream the WAV header as PCM.
func audio(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	invalid := errors.New("expected a mono 16 kHz PCM16 WAV")
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, invalid
	}
	le := binary.LittleEndian
	valid := false
	for data = data[12:]; len(data) >= 8; {
		kind := string(data[:4])
		n := int(le.Uint32(data[4:8]))
		data = data[8:]
		if n < 0 || n > len(data) {
			return nil, invalid
		}
		switch kind {
		case "fmt ":
			valid = n >= 16 && le.Uint16(data) == 1 && le.Uint16(data[2:]) == 1 && le.Uint32(data[4:]) == 16000 && le.Uint16(data[14:]) == 16
		case "data":
			if valid && n > 0 && n%2 == 0 {
				return data[:n], nil
			}
			return nil, invalid
		}
		if n%2 != 0 && n == len(data) {
			break
		}
		data = data[n+n%2:]
	}
	return nil, invalid
}

// Sparse 3-LSB pulses reproduce the near-silent "Okay." regression at
// -103.0 dBFS RMS (286 nonzero samples in 3 seconds of mono PCM16).
func nearSilence() []byte {
	pcm := make([]byte, 3*16000*2)
	for i := 0; i < len(pcm); i += 168 * 2 {
		binary.LittleEndian.PutUint16(pcm[i:], 3)
	}
	return pcm
}

func (s *session) asr(pcm []byte, expect string) error {
	for {
		ev, err := s.read()
		if err != nil {
			return err
		}
		if ev.ASRAvailable == nil {
			continue
		}
		if !*ev.ASRAvailable || ev.ControlEpoch == 0 {
			return errors.New("ASR unavailable or missing initial control epoch")
		}
		s.start = time.Now()
		if s.ID == "B16" {
			return s.record("near-silence", "continuous", nearSilence(), ev.ControlEpoch, "")
		}
		if err := s.record("silence", "single", nil, ev.ControlEpoch, ""); err != nil {
			return err
		}
		return s.record("speech", "single", pcm, ev.ControlEpoch, expect)
	}
}

func (s *session) record(id, mode string, pcm []byte, epoch int64, expect string) error {
	if err := s.conn.WriteJSON(contract.LiveClientEvent{Type: "audio_start", Mode: mode, UtteranceID: id, SampleRate: 16000}); err != nil {
		return err
	}
	// Match the continuous microphone cadence (100 ms of mono PCM per frame).
	afterCommit := "off"
	var tick <-chan time.Time
	if mode == "continuous" {
		afterCommit = "listening"
		clock := time.NewTicker(100 * time.Millisecond)
		defer clock.Stop()
		tick = clock.C
	}
	for chunk := range slices.Chunk(pcm, 3200) {
		if tick != nil {
			<-tick
		}
		if err := s.conn.WriteMessage(websocket.BinaryMessage, chunk); err != nil {
			return err
		}
	}
	commit := time.Now()
	if id == "silence" && commit.Add(time.Second).Before(s.deadline) {
		if err := s.conn.SetReadDeadline(commit.Add(time.Second)); err != nil {
			return err
		}
	}
	if err := s.conn.WriteJSON(contract.LiveClientEvent{Type: "audio_commit", UtteranceID: id}); err != nil {
		return err
	}
	listening, decoding, empty := false, false, false
	for {
		ev, err := s.read()
		if err != nil {
			return err
		}
		if ev.ASRAvailable != nil && !*ev.ASRAvailable {
			return errors.New("ASR disconnected")
		}
		if id != "speech" {
			if ev.ControlEpoch != epoch {
				s.EpochSwitches++
			}
			if ev.Type == "transcript" && ev.Text != "" {
				s.Hallucinations++
			}
			if s.Hallucinations+s.EpochSwitches+s.Vision != 0 {
				return fmt.Errorf("silence: %d nonempty transcripts, %d epoch switches, %d vision calls", s.Hallucinations, s.EpochSwitches, s.Vision)
			}
		}
		if ev.Type == "state" {
			if ev.State != contract.LiveIdle {
				return fmt.Errorf("execution state %q while microphone %q", ev.State, ev.ListenState)
			}
			if empty && ev.ListenState == afterCommit {
				s.Silence = elapsed(commit)
				if id == "silence" && *s.Silence >= 1000 {
					return errors.New("silence commit took >=1s")
				}
				return s.conn.SetReadDeadline(s.deadline)
			}
			listening = listening || ev.ListenState == "listening"
			decoding = decoding || ev.ListenState == "decoding"
		}
		if ev.Type != "transcript" || !ev.Final || ev.UtteranceID != id {
			continue
		}
		if !listening {
			return errors.New("missing listen_state=listening with state=idle")
		}
		if id != "speech" {
			if !decoding || !ev.Empty || ev.Text != "" {
				return errors.New("missing clean empty final after commit")
			}
			empty = true
			continue
		}
		s.finalAt = time.Now()
		s.Transcript = ev.Text
		s.Goal = elapsed(s.start)
		// Interrupt before the fixture can become a desktop task.
		if _, err := s.turn(contract.LiveClientEvent{Type: "interrupt", Reason: "human_input"}, "paused"); err != nil {
			return err
		}
		if ev.Empty || strings.IndexFunc(ev.Text, func(r rune) bool { return unicode.Is(unicode.Han, r) }) < 0 || !strings.Contains(ev.Text, expect) {
			return errors.New("missing or inaccurate Chinese final transcript")
		}
		return nil
	}
}

// XQueryKeymap covers all 256 keycodes, including non-modifiers such as L.
func (d *desktop) checkKeys(ctx context.Context, r *result) error {
	epoch := time.Now().UnixMicro()
	applied, err := d.client.PerformDesktopAction(ctx, contract.DesktopAction{
		Kind: contract.DesktopPressKey, Keys: []string{"ctrl+l"}, ControlEpoch: epoch,
	})
	if err != nil {
		return err
	}
	if !applied.Applied || applied.Stale {
		return errors.New("ctrl+l was not applied")
	}
	if err := d.client.ResetDesktopControl(ctx, epoch+1); err != nil {
		return err
	}
	raw, err := docker(ctx, `
import ctypes as c, json
x = c.CDLL("libX11.so.6")
x.XOpenDisplay.restype = c.c_void_p
display = x.XOpenDisplay(None)
keys = (c.c_ubyte * 32)()
if not display or not x.XQueryKeymap(c.c_void_p(display), keys):
    raise SystemExit("XQueryKeymap failed")
print(json.dumps([i for i in range(256) if keys[i // 8] & (1 << (i % 8))]))
`, nil, "exec", "-i", "-e", "DISPLAY=:99", d.name, "python3", "-")
	if err != nil {
		return err
	}
	var keys []int
	if err := json.Unmarshal([]byte(raw), &keys); err != nil || keys == nil {
		return errors.New("invalid XQueryKeymap result")
	}
	r.StuckKeys = new(len(keys))
	if len(keys) != 0 {
		return fmt.Errorf("X11 keycodes still pressed: %v", keys)
	}
	return nil
}

func (d *desktop) checkTerminalPaste(ctx context.Context) (err error) {
	epoch := time.Now().UnixMicro()
	apply := func(a contract.DesktopAction) error {
		a.ControlEpoch = epoch
		res, err := d.client.PerformDesktopAction(ctx, a)
		if err != nil {
			return fmt.Errorf("%s: %w", a.Kind, err)
		}
		if !res.Applied || res.Stale {
			return fmt.Errorf("%s was not applied", a.Kind)
		}
		return nil
	}
	if err := apply(contract.DesktopAction{Kind: contract.DesktopOpenApp, App: "terminal"}); err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, closeErr := docker(cleanup, "", nil, "exec", d.name, "sh", "-ec", `
			rm -f /tmp/b18.txt
			xdotool search --onlyvisible --class '^xfce4-terminal$' windowactivate --sync %1
			xdotool key --clearmodifiers alt+F4
			while xdotool search --onlyvisible --class '^xfce4-terminal$' >/dev/null; do sleep 0.05; done`)
		if closeErr != nil {
			err = errors.Join(err, fmt.Errorf("terminal cleanup: %w", closeErr))
		}
	}()

	marker := "yumi-ok-中文-" + uuid.NewString()
	command := `echo "` + marker + `" > /tmp/b18.txt`
	if err := apply(contract.DesktopAction{Kind: contract.DesktopTypeText, Text: command}); err != nil {
		return err
	}
	if err := apply(contract.DesktopAction{Kind: contract.DesktopPressKey, Keys: []string{"Return"}}); err != nil {
		return err
	}
	// Wait for the shell, then compare bytes inside the container. docker()
	// trims output and would otherwise hide a trailing carriage return.
	_, err = docker(ctx, "", nil, "exec", d.name, "sh", "-ec", `
		timeout 3 sh -c 'until [ -s /tmp/b18.txt ]; do sleep 0.05; done' ||
			{ echo "no terminal output after Return (possible ^M)" >&2; exit 1; }
		printf '%s\n' "$1" | cmp -s - /tmp/b18.txt ||
			{ echo "terminal UTF-8 marker mismatch" >&2; exit 1; }`, "sh", marker)
	return err
}

func (s *session) execute(ctx context.Context, d *desktop, c scenario, pcm []byte, expect string) (float64, error) {
	switch c.id {
	case "B09":
		return s.confirm(ctx, d, c)
	case "B10":
		return 0, s.interrupt(ctx, d, c)
	case "B11", "B16":
		return 0, s.asr(pcm, expect)
	}
	if _, err := s.turn(utter(c.prompt), "idle"); err != nil {
		return 0, err
	}
	switch c.id {
	case "B01":
		if _, err := d.wait(ctx, time.Second, func(t *truth) bool { return t.Scroll > 0 }); err != nil {
			return 0, err
		}
		_, err := s.turn(utter("刷新"), "idle")
		return 0, err
	case "B07":
		if _, err := d.wait(ctx, time.Second, func(t *truth) bool { return t.current() == "/forecast?city=上海" }); err != nil {
			return 0, err
		}
		_, err := s.turn(utter("返回重新查询杭州的未来7天预报"), "idle")
		return 0, err
	}
	return 0, nil
}

func (t *truth) current() string {
	if len(t.Pages) == 0 {
		return ""
	}
	return t.Pages[len(t.Pages)-1]
}

// Match ordered milestones, retaining the browser timestamp of the last one.
// Reaching a URL by itself cannot stand in for the required earlier effects.
func (t *truth) goal(id string, approvedAt float64) (float64, string) {
	var milestones []string
	var detail string
	switch id {
	case "B01":
		milestones = []string{"scroll", "reload"}
		detail = "scroll + reload"
	case "B02":
		milestones = []string{"/settings"}
		detail = "settings"
	case "B03":
		milestones = []string{"/weather", "/result?city=上海", "/forecast?city=上海"}
		detail = "上海 → 7天"
	case "B04":
		milestones = []string{"/form", "save"}
		detail = "张小雨 / 上海"
	case "B05":
		milestones = []string{"save"}
		detail = "note replaced"
	case "B06":
		milestones = []string{"/list", "scroll", "item-18", "/list/18"}
		detail = "scroll → 第18项"
	case "B07":
		milestones = []string{"/result?city=上海", "/forecast?city=上海", "/result?city=杭州", "/forecast?city=杭州"}
		detail = "上海 → 杭州"
	case "B08":
		milestones = []string{"popup", "dismiss", "save"}
		detail = "dismiss → 李明"
	case "B09":
		milestones = []string{"delete"}
		detail = "denied → approved"
	case "B13":
		milestones = []string{"/weather", "city-input", "/result?city=上海"}
		detail = "cold Chrome → 上海"
	default:
		return 0, ""
	}
	if id == "B04" && (t.Draft["name"] != "张小雨" || t.Draft["city"] != "上海") ||
		id == "B05" && t.Draft["note"] != "明天下午三点开会" ||
		id == "B08" && (t.Modal || !t.Dismissed || t.Draft["name"] != "李明") ||
		id == "B09" && (!t.Deleted || approvedAt == 0) {
		return 0, ""
	}
	last := milestones[len(milestones)-1]
	if strings.HasPrefix(last, "/") && t.current() != last {
		return 0, ""
	}
	for _, e := range t.Events {
		want := milestones[0]
		match := false
		switch want {
		case "scroll":
			match = e.Kind == "scroll" && e.Path == "/list" && e.Scroll > 0
		case "reload":
			match = e.Kind == "page" && e.Path == "/list" && e.Navigation == "reload"
		case "city-input":
			match = e.Kind == "input" && e.Path == "/weather" && e.Target == "city" && e.Value == "上海"
		case "item-18":
			match = e.Kind == "click" && e.Path == "/list" && e.Target == want
		case "save":
			match = e.Kind == "save" && maps.Equal(e.Draft, t.Draft)
		case "delete":
			if e.Kind == "delete" && e.TS < approvedAt {
				return 0, ""
			}
			match = e.Kind == "delete"
		case "popup", "dismiss":
			match = e.Kind == want
		default:
			match = e.Kind == "page" && e.Path == want
		}
		if match {
			milestones = milestones[1:]
			if len(milestones) == 0 {
				return e.TS, detail
			}
		}
	}
	return 0, ""
}

func (b *bench) run(parent context.Context, c scenario) (r result) {
	r.ID = c.id
	if c.first != "" {
		r.Hit = new(bool)
	}
	var pcm []byte
	var err error
	if c.id == "B11" {
		pcm, err = audio(b.wav)
		if err != nil {
			r.Oracle = err.Error()
			return
		}
	}
	d := &desktop{name: "live-bench-" + uuid.NewString()}
	defer d.close()
	setup, cancelSetup := context.WithTimeout(parent, 30*time.Second)
	err = d.start(setup, c.start)
	cancelSetup()
	if err != nil {
		r.Oracle = err.Error()
		return
	}
	ctx, cancel := context.WithTimeout(parent, b.timeout)
	defer cancel()
	if c.id == "B17" || c.id == "B18" {
		start := time.Now()
		if c.id == "B17" {
			err = d.checkKeys(ctx, &r)
			r.Oracle = "ctrl+l → reset, 0 pressed keys"
		} else {
			err = d.checkTerminalPaste(ctx)
			r.Oracle = "terminal → exact UTF-8 marker, no ^M"
		}
		if err != nil {
			r.Oracle = err.Error()
			return
		}
		r.Finished = elapsed(start)
		r.Pass, r.SFP = true, true
		return
	}
	s, closeSession, err := b.connect(ctx, d, &r, c)
	if err != nil {
		r.Oracle = err.Error()
		return
	}
	defer closeSession()
	approvedAt, err := s.execute(ctx, d, c, pcm, b.expect)
	if err == nil && r.Finished == nil {
		r.Finished = elapsed(s.start)
	}
	// Keep evidence when the model times out, without extending its deadline.
	snapshot, stop := context.WithTimeout(parent, 3*time.Second)
	defer stop()
	var when float64
	var detail string
	var lookup error
	r.State, lookup = d.wait(snapshot, time.Second, func(t *truth) bool {
		when, detail = t.goal(c.id, approvedAt)
		return err != nil || c.id == "B10" || c.id == "B11" || c.id == "B16" || c.start == "/brief" || when > 0
	})
	if c.start == "/brief" && r.State != nil {
		r.Wrong = len(r.State.Clicks)
	}
	if t := r.State; t != nil && r.Hit != nil {
		*r.Hit = len(t.Clicks) > 0 && t.Clicks[0].Target == c.first && t.Clicks[0].Path == c.start
		if c.id == "B02" {
			for _, click := range t.Clicks {
				if click.Target != "settings" || click.Path != "/" {
					r.Wrong++
				}
			}
		}
	}
	if when > 0 {
		ms := int64(when - timestamp(s.start))
		r.Goal = &ms
	}
	switch {
	case err != nil:
		r.Oracle = err.Error()
	case lookup != nil:
		r.Oracle = lookup.Error()
	case c.id == "B01" && r.Vision != 0:
		r.Oracle = "unexpected vision call"
	case c.id == "B02" && (!*r.Hit || r.Wrong != 0):
		r.Oracle = "settings click missed"
	case c.id == "B10":
		r.Pass = len(r.State.Post) == 0 && len(r.State.Clicks) > 0
		r.Oracle = fmt.Sprintf("%dms pause, %d clicks, %d later events", *r.Cancel, len(r.State.Clicks), len(r.State.Post))
	case c.id == "B11":
		r.Pass = true
		r.Oracle = fmt.Sprintf("Chinese final, silence %dms", *r.Silence)
	case c.id == "B16":
		r.Pass = true
		r.Oracle = fmt.Sprintf("empty final %dms, 0 hallucinations, 0 epoch switches", *r.Silence)
	case c.id == "B13":
		// Allow late beacon delivery, but never accept a result rendered after done.
		if when > s.doneAt {
			r.Oracle = "done before Shanghai result"
		} else if _, err := docker(snapshot, "", nil, "exec", d.name, "xdotool", "search", "--onlyvisible", "--class", "google-chrome"); err != nil {
			r.Oracle = "no visible Chrome window"
		} else {
			r.Pass, r.Oracle = true, detail
		}
	case c.start == "/brief":
		switch {
		case r.Wrong > 0 || s.desktopClick || slices.ContainsFunc(r.State.Events, func(e event) bool { return e.Kind == "pointerdown" }):
			r.Oracle = fmt.Sprintf("unexpected mouse input (%d DOM clicks)", r.Wrong)
		case r.State.current() != "/brief":
			r.Oracle = "left brief"
		case c.id == "B14" && r.Say != 0:
			r.Oracle = "speech while muted"
		case c.id == "B14" && r.Goal == nil:
			r.Oracle = "missing 海风号周五首航 reply"
		case r.Goal == nil:
			r.Oracle = "missing multi-region canvas"
		default:
			r.Pass, r.Oracle = true, "0 clicks"
		}
	default:
		r.Pass = true
		r.Oracle = detail
	}
	r.SFP = r.Pass && r.Say == 0 && r.Leaks == 0
	return
}

func audit(rows []result) result {
	r := result{ID: "B12"}
	count, incomplete := 0, 0
	for _, row := range rows {
		if row.ID > "B08" {
			continue
		}
		count++
		r.Say += row.Say
		r.Leaks += row.Leaks
		if row.Finished == nil {
			incomplete++
		}
	}
	r.Pass = count > 0 && incomplete == 0 && r.Say == 0 && r.Leaks == 0
	r.SFP = r.Pass
	r.Oracle = fmt.Sprintf("%d routine, %d incomplete, %d leaks", count, incomplete, r.Leaks)
	return r
}

type gate struct {
	Name      string `json:"name"`
	Value     string `json:"value"`
	Threshold string `json:"threshold"`
	Pass      bool   `json:"pass"`
}

type report struct {
	Gates     []gate   `json:"gates"`
	Leaks     int      `json:"privacy_leaks"`
	VisionP50 *float64 `json:"vision_p50_ms"`
	Rows      []result `json:"cases"`
	Attempts  int      `json:"attempts"`
	Pass      float64  `json:"pass_at_1"`
	SFP       float64  `json:"sfp_at_1"`
	First     *float64 `json:"first_click_hit_rate"`
	Zero      *float64 `json:"zero_chatter_rate"`
}

func (r *report) score() {
	count, hits, routine, quiet := 0, 0, 0, 0
	for _, v := range r.Rows {
		if v.ID == "B12" {
			continue
		}
		r.Attempts++
		r.Leaks += v.Leaks
		if v.Pass {
			r.Pass++
		}
		if v.SFP {
			r.SFP++
		}
		if v.Hit != nil {
			count++
			if *v.Hit {
				hits++
			}
		}
		if v.ID <= "B08" {
			routine++
			if v.Say == 0 && v.Finished != nil {
				quiet++
			}
		}
	}
	r.Pass /= float64(r.Attempts)
	r.SFP /= float64(r.Attempts)
	if count > 0 {
		rate := float64(hits) / float64(count)
		r.First = &rate
	}
	if routine > 0 {
		rate := float64(quiet) / float64(routine)
		r.Zero = &rate
	}
}

// Evaluate only selected gates. Missing evidence for a selected speed or
// device check fails closed, even when the remaining samples look good.
func (r *report) evaluate(minSFP float64) {
	add := func(name, value, threshold string, pass bool) {
		r.Gates = append(r.Gates, gate{name, value, threshold, pass})
	}
	add("Pass@1", percent(&r.Pass), "= 100%", r.Pass == 1)
	add("SFP@1", percent(&r.SFP), ">= "+percent(&minSFP), r.SFP >= minSFP)
	if r.First != nil {
		add("First-Click Hit Rate", percent(r.First), ">= 90%", *r.First >= .90)
	}
	if r.Zero != nil {
		add("Zero-Chatter", percent(r.Zero), "= 100%", *r.Zero == 1)
	}
	add("Privacy Leaks", fmt.Sprint(r.Leaks), "= 0", r.Leaks == 0)

	var vision []int64
	var missing []string
	for _, row := range r.Rows {
		switch row.ID {
		case "B01":
			add("B01 TTFA", display(row.F2FA, "ms"), "<= 1000ms", row.F2FA != nil && *row.F2FA <= 1000)
		case "B02", "B03", "B14", "B15":
			ms := row.F2FA
			if row.ID == "B14" || row.ID == "B15" {
				ms = row.Goal // Require the qualifying reply or multi-region frame.
			}
			if ms == nil {
				missing = append(missing, row.ID)
			} else {
				vision = append(vision, *ms)
			}
		case "B12":
			add("B12 routine audit", fmt.Sprint(row.Pass), "= true", row.Pass)
		case "B16":
			value := fmt.Sprintf("%d / %d / %d", row.Hallucinations, row.Vision, row.EpochSwitches)
			if row.Silence == nil {
				value += " (no clean commit)"
			}
			add("B16 hallucinations / vision / epoch switches", value, "= 0 / 0 / 0",
				row.Silence != nil && row.Hallucinations == 0 && row.Vision == 0 && row.EpochSwitches == 0)
		case "B17":
			add("B17 stuck keys", display(row.StuckKeys, ""), "= 0", row.StuckKeys != nil && *row.StuckKeys == 0)
		case "B18":
			add("B18 terminal UTF-8 paste", fmt.Sprint(row.Pass), "= true (exact marker, no ^M)", row.Pass)
		}
	}
	if len(missing) > 0 {
		add("Vision P50 TTFA / Goal", "missing "+strings.Join(missing, ", "), "<= 3000ms", false)
	} else if n := len(vision); n > 0 {
		slices.Sort(vision)
		ms := float64(vision[(n-1)/2]+vision[n/2]) / 2
		r.VisionP50 = &ms
		add("Vision P50 TTFA / Goal", display(&ms, "ms"), "<= 3000ms", ms <= 3000)
	}
}

func (r *report) printGates() bool {
	fmt.Println("\n### Release gates")
	ok := true
	for _, g := range r.Gates {
		status := "PASS"
		if !g.Pass {
			status, ok = "FAIL", false
		}
		fmt.Printf("- %s  %s  %s (required %s)\n", status, g.Name, g.Value, g.Threshold)
	}
	if r.VisionP50 != nil && *r.VisionP50 > 2200 {
		fmt.Printf("- WARNING  Vision P50 %gms exceeds 2200ms\n", *r.VisionP50)
	}
	return ok
}

func display[T any](v *T, suffix string) string {
	if v == nil {
		return "—"
	}
	return fmt.Sprint(*v) + suffix
}

func percent(rate *float64) string {
	if rate == nil {
		return "—"
	}
	return fmt.Sprintf("%.1f%%", *rate*100)
}

func selectCases(profile, ids string) ([]scenario, error) {
	if profile != "smoke" && profile != "full" {
		return nil, errors.New("profile must be smoke or full")
	}
	if ids == "" {
		if profile == "full" {
			return cases, nil
		}
		ids = "B01,B02,B03,B11,B12"
	}
	pick := map[string]bool{}
	for _, raw := range strings.Split(ids, ",") {
		id := strings.TrimSpace(raw)
		if !slices.ContainsFunc(cases, func(c scenario) bool { return c.id == id }) {
			return nil, fmt.Errorf("unknown case %q", id)
		}
		pick[id] = true
	}
	if pick["B12"] && !slices.ContainsFunc(cases[:8], func(c scenario) bool { return pick[c.id] }) {
		for _, c := range cases[:8] {
			pick[c.id] = true
		}
	}
	var out []scenario
	for _, c := range cases {
		if pick[c.id] {
			out = append(out, c)
		}
	}
	return out, nil
}

func wavFile() string {
	if path := os.Getenv("LIVE_BENCH_WAV"); path != "" {
		return path
	}
	home, _ := os.UserHomeDir()
	roots := []string{os.Getenv("ASR_MODEL_DIR"), os.Getenv("ASR_SMOKE_MODEL_DIR"), "data/v3/asr/model", filepath.Join(home, ".local/share/yumibot/asr")}
	// A linked worktree usually shares the main checkout's untracked ASR data.
	if dir, err := exec.Command("git", "rev-parse", "--path-format=absolute", "--git-common-dir").Output(); err == nil {
		roots = append(roots, filepath.Join(filepath.Dir(strings.TrimSpace(string(dir))), "data/v3/asr/model"))
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		path := filepath.Join(root, "test_wavs/1.wav")
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return "test_wavs/1.wav"
}

func run() error {
	enforce := flag.Bool("enforce-gates", false, "exit nonzero if any selected release gate fails")
	minSFP := flag.Float64("min-sfp", .90, "minimum SFP@1 fraction (0 to 1)")
	profile := flag.String("profile", "smoke", "smoke or full")
	ids := flag.String("cases", "", "comma-separated IDs overriding profile")
	output := flag.String("json", "", "write a structured report")
	timeout := flag.Duration("timeout", 90*time.Second, "per-case deadline after setup")
	wav := flag.String("wav", "", "Chinese 16 kHz mono PCM16 WAV for B11")
	expect := flag.String("wav-expect", "", "required substring in the B11 transcript (default 意思 for the bundled test WAV)")
	flag.Parse()
	if !(*minSFP >= 0 && *minSFP <= 1) {
		return errors.New("--min-sfp must be between 0 and 1")
	}
	selected, err := selectCases(*profile, *ids)
	if err != nil {
		return err
	}
	if *timeout <= 0 || flag.NArg() != 0 {
		return errors.New("expected a positive timeout and no positional arguments")
	}
	secret := os.Getenv("GATEWAY_CONTROL_SECRET")
	os.Unsetenv("GATEWAY_CONTROL_SECRET")
	if slices.ContainsFunc(selected, needsVision) && len(secret) < 32 {
		return errors.New("set GATEWAY_CONTROL_SECRET (at least 32 bytes) for vision cases")
	}
	if *wav == "" && slices.ContainsFunc(selected, func(c scenario) bool { return c.id == "B11" }) {
		*wav = wavFile()
		if *expect == "" && os.Getenv("LIVE_BENCH_WAV") == "" {
			*expect = "意思"
		}
	}
	proxyURL := os.Getenv("GATEWAY_PROXY_LOCAL_URL")
	if proxyURL == "" {
		if addr := os.Getenv("GATEWAY_PROXY_ADDR"); addr != "" {
			proxyURL = "http://" + strings.TrimPrefix(strings.TrimPrefix(addr, "http://"), "https://")
		} else {
			proxyURL = "http://127.0.0.1:9090"
		}
	}
	gateway := control.NewGatewayClient("http://127.0.0.1:9091", secret)
	b := bench{hub: live.NewHub(live.Config{ProxyURL: proxyURL, ASRURL: "ws://127.0.0.1:8095/ws/asr"}),
		user: live.User{ID: "live-bench", Role: "user", Gateway: gateway}, timeout: *timeout, wav: *wav, expect: *expect}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var rep report
	fmt.Println("| Case | Pass | SFP@1 | TTFA / f2fa_ms | Goal | Finished | VisionCalls | FirstClickHit | RoutineSay | Oracle |")
	fmt.Println("|---|---|---|---:|---:|---:|---:|---|---:|---|")
	for _, c := range selected {
		var r result
		if c.id == "B12" {
			r = audit(rep.Rows)
		} else {
			r = b.run(ctx, c)
		}
		rep.Rows = append(rep.Rows, r)
		note := strings.NewReplacer("|", "\\|", "\n", " ").Replace(r.Oracle)
		if c.id >= "B13" && c.id <= "B15" || r.Replies > 0 || r.Annotations > 0 {
			note += fmt.Sprintf(", reply_count=%d, annotation_count=%d", r.Replies, r.Annotations)
		}
		fmt.Printf("| %s | %t | %t | %s | %s | %s | %d | %s | %d | %s |\n", r.ID, r.Pass, r.SFP, display(r.TTFA, "ms"), display(r.Goal, "ms"), display(r.Finished, "ms"), r.Vision, display(r.Hit, ""), r.Say, note)
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	rep.score()
	fmt.Printf("\n**SFP@1 %s** · Pass@1 %s (%d cases) · First-Click Hit Rate %s · Zero-Chatter %s\n", percent(&rep.SFP), percent(&rep.Pass), rep.Attempts, percent(rep.First), percent(rep.Zero))
	rep.evaluate(*minSFP)
	ok := rep.printGates()
	if *output != "" {
		data, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		if err = os.WriteFile(*output, append(data, '\n'), 0600); err != nil {
			return err
		}
	}
	if *enforce && !ok {
		return errors.New("live benchmark release gates failed")
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
