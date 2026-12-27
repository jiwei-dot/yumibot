package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/control"
	"github.com/jiwei/agent-sandbox/internal/engine"
	"github.com/jiwei/agent-sandbox/internal/gateway/ledger"
	"github.com/jiwei/agent-sandbox/internal/gateway/netguard"
	"github.com/jiwei/agent-sandbox/internal/gateway/oauth"
	"github.com/jiwei/agent-sandbox/internal/gateway/pool"
	"github.com/jiwei/agent-sandbox/internal/gateway/proxy"
	gwstore "github.com/jiwei/agent-sandbox/internal/gateway/store"
	"github.com/jiwei/agent-sandbox/internal/sandbox"
	"github.com/jiwei/agent-sandbox/internal/server"
	"github.com/jiwei/agent-sandbox/internal/store"
)

const (
	secret      = "test-control-secret-visible-only-on-C1"
	access      = "oauth-access-canary"
	refresh     = "oauth-refresh-canary"
	key         = "api-key-canary"
	subID       = "private-subscription"
	apiID       = "private-api"
	grokID      = "private-grok"
	grokKey     = "grok-key-canary"
	childAnswer = "private child verification"
	rootAnswer  = "Created sales.csv and report.md"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func listen(t *testing.T, h http.Handler) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

// Only the test transport dials loopback. Keep production DNS/IP restrictions
// intact, including when provisioning the fake provider's HTTPS URL.
type testProvider struct {
	*netguard.Guard
	client *http.Client
}

func (p testProvider) Client() *http.Client { return p.client }

func gateway(t *testing.T) (c1, c3 string) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, api := r.Header.Get("Authorization"), r.Header.Get("X-Api-Key")
		if r.Method == "GET" && r.URL.Path == "/v1/models" && auth == "Bearer "+access && api == "" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"claude-sonnet-4-6"},{"id":"claude-opus-4-6"}]}`)
			return
		}
		if auth == "Bearer "+grokKey && api == "" {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/models":
				fmt.Fprint(w, `{"data":[{"id":"grok-4"}]}`)
			case "/v1/responses":
				fmt.Fprint(w, `{"text":"verify","usage":{"input_tokens":5,"output_tokens":6,"cost_micros":17}}`)
			default:
				t.Error("unexpected Grok route", r.URL.Path)
				w.WriteHeader(400)
			}
			return
		}
		var in struct{ Task string }
		if r.URL.Path != "/v1/messages" || json.NewDecoder(r.Body).Decode(&in) != nil {
			t.Error("unexpected upstream request")
			w.WriteHeader(400)
			return
		}
		switch {
		case auth == "Bearer "+access && api == "" && in.Task == "root":
			// Echo secrets deliberately to exercise gateway response scrubbing.
			w.Header().Set("Set-Cookie", access)
			fmt.Fprintf(w, `{"text":"generate","echo":"%s %s %s","usage":{"input_tokens":3,"output_tokens":4}}`, access, refresh, subID)
		case auth == "Bearer "+access && api == "" && in.Task == "child":
			http.Error(w, access, 429)
		case auth == "" && api == key && in.Task == "child":
			fmt.Fprintf(w, `{"text":"verify","echo":"%s %s","usage":{"input_tokens":5,"output_tokens":6,"cost_micros":17}}`, key, apiID)
		default:
			t.Error("incorrect provider credentials or task")
			w.WriteHeader(400)
		}
	}))
	t.Cleanup(up.Close)
	client := up.Client()
	client.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "example.com:443" {
			return nil, errors.New("unexpected destination")
		}
		return (&net.Dialer{}).DialContext(ctx, network, up.Listener.Addr().String())
	}
	db, err := gwstore.Open(filepath.Join(t.TempDir(), "gateway.db"), make([]byte, 32))
	check(t, err)
	t.Cleanup(func() { db.Close() })
	check(t, db.PutPool(gwstore.Pool{ID: "slots", Name: "ACP"}))
	slot := gwstore.Account{ID: "private-slot", PoolID: "slots", Engine: contract.EngineAntigravity, Auth: contract.AuthOAuthSubscription, BaseURL: oauth.CodeAssistURL}
	check(t, db.PutAccount(slot, &gwstore.Credential{AntigravitySlot: slot.ID}))
	g := proxy.New(db, ledger.New(db), pool.New(db), oauth.New(db, nil), testProvider{netguard.New("example.com"), client})
	return listen(t, g.Control(secret)), listen(t, g)
}

func privateData(b []byte) bool {
	for _, v := range []string{secret, access, refresh, key, subID, apiID, grokID, grokKey} {
		if bytes.Contains(b, []byte(v)) {
			return true
		}
	}
	return false
}

// Simulate only Docker's status probe. The real manager prepares persistent
// directories and the real C2 client talks to an HTTP mock of the CLI runner.
type stoppedDocker struct{}

func (stoppedDocker) Run(_ context.Context, args ...string) ([]byte, error) {
	if args[0] != "ps" {
		return nil, errors.New("unexpected Docker command")
	}
	return nil, nil
}

type runner struct {
	dir        string
	crossModel bool
	runs       sync.Map
}

func runToken(spec contract.RunSpec) string {
	if spec.Command == "grok" {
		return spec.Env["XAI_API_KEY"]
	}
	return spec.Env["ANTHROPIC_API_KEY"]
}

func (s *runner) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /runs", func(w http.ResponseWriter, r *http.Request) {
		var spec contract.RunSpec
		b, err := io.ReadAll(r.Body)
		if err != nil || privateData(b) || json.Unmarshal(b, &spec) != nil || (spec.Command != "claude" && spec.Command != "grok") || runToken(spec) == "" || strings.Contains(strings.Join(spec.Args, " "), runToken(spec)) {
			t.Error("invalid run or credential leaked to C2")
			w.WriteHeader(400)
			return
		}
		s.runs.Store(spec.TurnID, spec)
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(contract.RunHandle{TurnID: spec.TurnID})
	})
	mux.HandleFunc("GET /runs/{id}/stream", func(w http.ResponseWriter, r *http.Request) {
		v, ok := s.runs.Load(r.PathValue("id"))
		if !ok {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		http.NewResponseController(w).Flush()
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		answer, err := s.cli(ctx, v.(contract.RunSpec))
		if err != nil {
			t.Errorf("mock CLI: %v", err)
			return
		}
		data := fmt.Sprintf("{\"type\":\"tool_use\",\"tool_name\":\"delegate_task\"}\n{\"type\":\"result\",\"result\":%q}\n", answer)
		chunk, _ := json.Marshal(contract.RunChunk{Stream: "stdout", Data: []byte(data)})
		fmt.Fprintf(w, "data: %s\n\ndata: {\"exit_code\":0}\n\n", chunk)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer runner-ticket" {
			w.WriteHeader(401)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func post(ctx context.Context, url, header, token, body string, result any) error {
	req, err := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(header, token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 || privateData(b) || privateData([]byte(fmt.Sprint(resp.Header))) {
		return fmt.Errorf("unsafe or failed sandbox response on %s (%d)", req.URL.Path, resp.StatusCode)
	}
	return json.Unmarshal(b, result)
}

func (s *runner) cli(ctx context.Context, spec contract.RunSpec) (string, error) {
	task := "root"
	if spec.ParentTurnID != "" {
		task = "child"
	}
	token := runToken(spec)
	endpoint, header, value, prompt := spec.Env["ANTHROPIC_BASE_URL"]+"/v1/messages", "X-Api-Key", token, spec.Stdin
	if spec.Command == "grok" {
		endpoint, header, value, prompt = spec.Env["GROK_XAI_API_BASE_URL"]+"/responses", "Authorization", "Bearer "+token, spec.Args[1]
	}
	var out struct{ Text string }
	if err := post(ctx, endpoint, header, value, fmt.Sprintf(`{"task":%q}`, task), &out); err != nil {
		return "", err
	}
	if task == "child" {
		if prompt != "Verify sales.csv" || out.Text != "verify" {
			return "", errors.New("missing child instructions")
		}
		cmd := exec.CommandContext(ctx, "sh", "-ec", `test "$(tail -1 sales.csv)" = "May,42"; printf '# Verified sales\n' > report.md; tail -1 sales.csv >> report.md`)
		cmd.Dir, cmd.Env = s.dir, []string{"PATH=/usr/bin:/bin"}
		return childAnswer, cmd.Run()
	}
	_, attachment, ok := strings.Cut(spec.Stdin, "Attachment: /workspace/")
	if !ok || !filepath.IsLocal(attachment) || !strings.HasPrefix(attachment, ".uploads/") || out.Text != "generate" {
		return "", errors.New("missing root instructions or attachment")
	}
	cmd := exec.CommandContext(ctx, "sh", "-ec", `printf 'month,total\n' > sales.csv; cat "$1" >> sales.csv`, "generate", attachment)
	cmd.Dir, cmd.Env = s.dir, []string{"PATH=/usr/bin:/bin"}
	if err := cmd.Run(); err != nil {
		return "", err
	}
	// Consume the actual engine-generated MCP configuration and parent lease.
	var config struct {
		MCPServers struct {
			Yumibot struct {
				URL           string
				HeadersHelper string
			}
		}
	}
	i := slices.Index(spec.Args, "--mcp-config")
	if i < 0 || i+1 >= len(spec.Args) || json.Unmarshal([]byte(spec.Args[i+1]), &config) != nil {
		return "", errors.New("missing MCP config")
	}
	mcp := config.MCPServers.Yumibot
	helper := exec.CommandContext(ctx, "sh", "-c", mcp.HeadersHelper)
	helper.Env = []string{"PATH=" + os.Getenv("PATH"), "CLAUDE_MCP_TOKEN=" + spec.Env["CLAUDE_MCP_TOKEN"]}
	data, err := helper.Output()
	var headers map[string]string
	if err != nil || json.Unmarshal(data, &headers) != nil || headers["Authorization"] != "Bearer "+token {
		return "", errors.New("invalid Claude MCP header helper")
	}
	call := func(name, args string, out any) error {
		rpc := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
		var reply struct {
			Result struct{ StructuredContent json.RawMessage }
		}
		if err := post(ctx, mcp.URL, "Authorization", headers["Authorization"], rpc, &reply); err != nil {
			return err
		}
		return json.Unmarshal(reply.Result.StructuredContent, out)
	}
	var caps struct {
		Selection bool `json:"allow_model_selection"`
		Providers []struct {
			Engine string
			Models []struct {
				ID      string
				Efforts []string
			}
		}
	}
	if err := call("orchestrator_capabilities", "{}", &caps); err != nil {
		return "", err
	}
	if caps.Selection != s.crossModel || len(caps.Providers) == 0 {
		return "", errors.New("unexpected delegation policy")
	}
	target := ""
	if s.crossModel {
		for _, p := range caps.Providers {
			for _, model := range p.Models {
				if p.Engine == "grok" && model.ID == "grok-4" && slices.Contains(model.Efforts, "high") {
					target = `,"engine":"grok","model":"grok-4","effort":"high"`
				}
			}
		}
		if target == "" {
			return "", errors.New("missing live cross-model target")
		}
	}
	var child contract.DelegateResult
	if err := call("delegate_task", `{"task":"Verify sales.csv","mode":"async","role":"reviewer"`+target+`}`, &child); err != nil {
		return "", err
	}
	if child.TaskID == "" || child.Status != contract.TurnRunning {
		return "", errors.New("missing async task")
	}
	var status contract.TaskStatusResult
	if err := call("task_status", fmt.Sprintf(`{"task_id":%q}`, child.TaskID), &status); err != nil {
		return "", err
	}
	if status.TaskID != child.TaskID || status.Role != "reviewer" || (s.crossModel && (status.Engine != contract.EngineGrok || status.Model != "grok-4" || status.Effort != "high")) {
		return "", errors.New("incorrect child status")
	}
	var waited contract.WaitTasksResult
	if err := call("wait_task", fmt.Sprintf(`{"task_ids":[%q]}`, child.TaskID), &waited); err != nil {
		return "", err
	}
	if len(waited.Tasks) != 1 || waited.Tasks[0].TaskID != child.TaskID || waited.Tasks[0].Status != contract.TurnSucceeded || waited.Tasks[0].Answer != childAnswer {
		return "", errors.New("delegation did not return the child result")
	}
	return rootAnswer, nil
}

// Each browser has an independent session cookie jar.
type browser struct {
	*http.Client
	t    *testing.T
	base string
	user store.User
}

func (b browser) request(method, path, contentType string, body io.Reader, status int) []byte {
	b.t.Helper()
	req, err := http.NewRequestWithContext(b.t.Context(), method, b.base+path, body)
	check(b.t, err)
	req.Header.Set("Content-Type", contentType)
	resp, err := b.Do(req)
	check(b.t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	check(b.t, err)
	if resp.StatusCode != status {
		b.t.Fatalf("%s %s: got %d, want %d", method, path, resp.StatusCode, status)
	}
	if strings.HasPrefix(path, "/api/sandbox/download") && resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		b.t.Fatal("download missing nosniff")
	}
	if !strings.HasPrefix(path, "/api/admin/") && privateData(data) {
		b.t.Fatal("credential or account ID leaked to browser")
	}
	return data
}

func (b browser) json(method, path, body string, status int, result any) []byte {
	b.t.Helper()
	data := b.request(method, path, "application/json", strings.NewReader(body), status)
	if result != nil {
		check(b.t, json.Unmarshal(data, result))
	}
	return data
}

func register(t *testing.T, base, name, role string) browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	check(t, err)
	b := browser{Client: &http.Client{Jar: jar, Timeout: 10 * time.Second}, base: base, t: t}
	var reply struct{ User store.User }
	b.json("POST", "/api/auth/register", fmt.Sprintf(`{"email":"%s@example.com","username":%q,"password":"test-only-password"}`, name, name), 201, &reply)
	b.user = reply.User
	if b.user.Role != role || b.user.ID == "" {
		t.Fatal("unexpected user or role")
	}
	return b
}

func (b browser) upload(path string) string {
	b.t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("file", "input.txt")
	check(b.t, err)
	_, err = io.WriteString(part, "May,42\n")
	check(b.t, err)
	check(b.t, w.Close())
	data := b.request("POST", path+"/attachments", w.FormDataContentType(), &buf, 201)
	var reply struct{ Attachment contract.ProjectedFile }
	check(b.t, json.Unmarshal(data, &reply))
	if reply.Attachment.ID == "" || bytes.Contains(data, []byte("/workspace")) {
		b.t.Fatal("expected an opaque attachment ID")
	}
	return reply.Attachment.ID
}

func TestDelegatedSalesReport(t *testing.T) {
	t.Run("auto", func(t *testing.T) { salesReport(t, false) })
	t.Run("explicit effort", func(t *testing.T) { salesReport(t, true) })
}

func salesReport(t *testing.T, explicit bool) {
	c1, c3 := gateway(t)
	gw := control.NewGatewayClient(c1, secret)
	data := t.TempDir()
	db, err := store.Open(filepath.Join(data, "zeno.db"))
	check(t, err)
	t.Cleanup(func() { db.Close() })
	manager := sandbox.NewManager(sandbox.Config{DataDir: data, DockerBin: stoppedDocker{}})
	started := make(chan *runner, 1)
	acquire := func(ctx context.Context, user, sandboxID string) (contract.TurnRunnerClient, func(), error) {
		mock := &runner{dir: manager.WorkspaceDir(user), crossModel: explicit}
		select {
		case started <- mock:
		default:
			return nil, nil, errors.New("delegated task acquired a second sandbox")
		}
		return control.NewRunnerClient(listen(t, mock.handler(t)), "runner-ticket"), func() {}, nil
	}
	c4 := httptest.NewUnstartedServer(nil)
	srv := server.New(server.Config{
		Store: db, Sandbox: sandbox.Runtime{Manager: manager}, GatewayEndpoint: c1, GatewaySecret: secret,
		Control: control.Config{Gateway: gw, Acquire: acquire, Resolve: engine.NewRegistry().Resolve,
			GatewayURL: c3, DelegateURL: "http://" + c4.Listener.Addr().String() + "/internal/mcp"},
	})
	c4.Config.Handler = srv.DelegateHandler()
	c4.Start()
	t.Cleanup(c4.Close)
	base := listen(t, srv.Handler())
	admin := register(t, base, "admin", "admin")
	friend := register(t, base, "friend", "user")
	admin.json("PUT", "/api/admin/policy", `{"policy":{"allow_multi_agent":true,"show_execution_details":false}}`, 200, nil)
	admin.json("PUT", "/api/admin/quotas/"+friend.user.ID, `{"daily_api_micros":500,"root_turn_api_micros":200,"requests_per_minute":10}`, 200, nil)
	// Auto must skip the ACP-only engine and the disconnected engine.
	admin.json("PUT", "/api/admin/runtime", `{"memory_mb":4096,"cpus":2,"idle_pause_minutes":10,"idle_stop_minutes":60,"auto_engine_order":["antigravity","codex","claude","grok"]}`, 200, nil)
	admin.json("PUT", "/api/admin/pools/main", `{"name":"Main"}`, 204, nil)
	const account = `{"pool_id":"main","engine_family":"claude","base_url":"https://example.com",`
	admin.json("PUT", "/api/admin/accounts/"+subID, account+`"auth_kind":"oauth_subscription","credential":{"access_token":"`+access+`","refresh_token":"`+refresh+`"}}`, 204, nil)
	admin.json("PUT", "/api/admin/accounts/"+apiID, account+`"auth_kind":"api_key","priority":100,"metadata":{"reserve_micros":100},"credential":{"api_key":"`+key+`"}}`, 204, nil)

	var th struct{ Thread store.Thread }
	friend.json("POST", "/api/threads", `{"title":"Sales"}`, 201, &th)
	path := "/api/threads/" + th.Thread.ID
	var selection string
	if explicit {
		admin.json("PUT", "/api/admin/accounts/"+grokID, `{"pool_id":"main","engine_family":"grok","base_url":"https://example.com","auth_kind":"api_key","metadata":{"reserve_micros":100},"credential":{"api_key":"`+grokKey+`"}}`, 204, nil)
		admin.json("PUT", "/api/admin/policy", `{"policy":{"allow_model_selection":true,"allow_multi_agent":true}}`, 200, nil)
		admin.json("PUT", "/api/admin/providers/claude/models", `{"revision":0,"hidden_models":["claude-opus-4-6"],"custom_models":[{"id":"custom"}]}`, 200, nil)
		bootstrap := string(friend.json("GET", "/api/bootstrap", "", 200, nil))
		if !strings.Contains(bootstrap, "claude:custom") || !strings.Contains(bootstrap, "claude:claude-sonnet-4-6") || strings.Contains(bootstrap, "claude-opus-4-6") || strings.Contains(bootstrap, "antigravity") || strings.Contains(bootstrap, "https://example.com") || strings.Contains(bootstrap, "private-slot") {
			t.Fatal(bootstrap)
		}
		friend.json("POST", path+"/turns", `{"prompt":"test","model":"antigravity:gemini-2.5-pro"}`, 400, nil)
		selection = `,"model":"claude:claude-sonnet-4-6","effort":"high"`
	}
	id := friend.upload(path)
	friend.json("POST", "/internal/mcp", "{}", 404, nil)
	ws, _, err := (&websocket.Dialer{Jar: friend.Jar}).DialContext(t.Context(), "ws"+strings.TrimPrefix(base, "http")+"/api/events", nil)
	check(t, err)
	defer ws.Close()
	check(t, ws.SetReadDeadline(time.Now().Add(15*time.Second)))
	var start struct{ Turn contract.ProjectedResponse }
	var projection bytes.Buffer
	projection.Write(friend.json("POST", path+"/turns", fmt.Sprintf(`{"prompt":"Generate sales and delegate verification","attachment_ids":[%q]%s}`, id, selection), 202, &start))
	root := start.Turn.TurnID
	if root == "" {
		t.Fatal("missing root ID")
	}
	var liveAnswer bool
	for {
		_, frame, err := ws.ReadMessage()
		check(t, err)
		projection.Write(frame)
		var update contract.ProjectedResponse
		check(t, json.Unmarshal(frame, &update))
		if update.TurnID != root || update.Error != nil {
			t.Fatal("unexpected live turn or error")
		}
		for _, e := range update.Events {
			if e.TurnID != root {
				t.Fatal("child event visible")
			}
			if e.Kind == contract.EventAnswer && e.Text == rootAnswer {
				liveAnswer = true
			}
		}
		if update.Status == contract.TurnSucceeded {
			break
		}
	}
	if !liveAnswer {
		t.Fatal("missing live root answer")
	}
	var history struct{ Turns []contract.ProjectedResponse }
	replay := friend.json("GET", path, "", 200, &history)
	projection.Write(replay)
	if len(history.Turns) != 1 || history.Turns[0].TurnID != root || history.Turns[0].Status != contract.TurnSucceeded || !bytes.Contains(replay, []byte(rootAnswer)) {
		t.Fatal("invalid projected history")
	}
	rows, err := db.Turns(t.Context(), friend.user.ID, th.Thread.ID)
	check(t, err)
	if len(rows) != 2 || rows[1].ParentTurnID != root || rows[1].RootTurnID != root || rows[1].Status != contract.TurnSucceeded || rows[1].SandboxID != rows[0].SandboxID {
		t.Fatal("missing delegated turn or incorrect ancestry")
	}
	child := rows[1].ID
	if privateData(projection.Bytes()) {
		t.Fatal("credential or account ID in projection")
	}
	for _, hidden := range []string{child, childAnswer, "delegate_task", "account_id", `"engine"`, `"model"`, `"effort"`, "claude-sonnet-4-6"} {
		if strings.Contains(projection.String(), hidden) {
			t.Fatal("execution details visible to friend")
		}
	}

	mock := <-started
	var rootLease string
	for _, turn := range []string{root, child} {
		v, ok := mock.runs.Load(turn)
		if !ok {
			t.Fatal("turn missing from shared runner")
		}
		args := v.(contract.RunSpec).Args
		if turn == root && explicit {
			if !slices.Contains(args, "claude-sonnet-4-6") || !slices.Contains(args, "--effort") || !slices.Contains(args, "high") || rows[0].Effort != "high" {
				t.Fatal("lost requested effort or model")
			}
		} else if explicit {
			if rows[1].Engine != contract.EngineGrok || !slices.Contains(args, "grok-4") || !slices.Contains(args, "--reasoning-effort") || !slices.Contains(args, "high") {
				t.Fatal("lost cross-model selection")
			}
		} else if slices.Contains(args, "--effort") {
			t.Fatal("unexpected effort override")
		}
		token := runToken(v.(contract.RunSpec))
		if turn == root {
			rootLease = token
		} else if rootLease == token {
			t.Fatal("child reused parent lease")
		}
		if _, err := gw.VerifyLease(t.Context(), token, contract.ScopeGatewayProxy); err == nil || strings.Contains(projection.String(), token) {
			t.Fatal("lease still valid after completion or visible to friend")
		}
	}
	const download = "/api/sandbox/download?path="
	for name, want := range map[string]string{"sales.csv": "month,total\nMay,42\n", "report.md": "# Verified sales\nMay,42\n"} {
		if got := friend.request("GET", download+name, "", nil, 200); string(got) != want {
			t.Fatalf("unexpected %s", name)
		}
	}
	check(t, os.Symlink("sales.csv", filepath.Join(mock.dir, "alias.csv")))
	friend.request("GET", download+"alias.csv", "", nil, 404)

	usagePath := "/api/admin/usage?user_id=" + friend.user.ID + "&root_turn_id=" + root
	friend.json("GET", usagePath, "", 403, nil)
	var result struct{ Usage contract.UsageSummary }
	wire := admin.json("GET", usagePath, "", 200, &result)
	for _, value := range []string{key, access, refresh, secret} {
		if bytes.Contains(wire, []byte(value)) {
			t.Fatal("usage exposed a credential")
		}
	}
	u := result.Usage
	wantAttempts := 3
	if explicit {
		wantAttempts = 2
	}
	if len(u.Attempts) != wantAttempts || u.CostMicros != 17 || u.InputTokens != 8 || u.OutputTokens != 10 {
		t.Fatalf("incorrect usage: %+v", u)
	}
	a, b, c := u.Attempts[0], u.Attempts[1], u.Attempts[len(u.Attempts)-1]
	childAccount := apiID
	if explicit {
		childAccount = grokID
	} else if b.TurnID != child || b.AccountID != subID || b.AuthKind != contract.AuthOAuthSubscription || b.Status != "rate_limited" || b.RequestID != c.RequestID {
		t.Fatalf("incorrect retry attribution: %+v", b)
	}
	if a.TurnID != root || a.AccountID != subID || a.AuthKind != contract.AuthOAuthSubscription || a.Status != "succeeded" || a.CostMicros != 0 ||
		c.TurnID != child || c.AccountID != childAccount || c.AuthKind != contract.AuthAPIKey || c.Status != "succeeded" || c.CostMicros != 17 ||
		a.RequestID == b.RequestID || b.RequestID == "" {
		t.Fatalf("incorrect root/child retry attribution: %+v", u.Attempts)
	}
}
