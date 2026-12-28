package control

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/policy"
)

// MCPHandler exposes the stateless JSON response mode of Streamable HTTP.
func (o *Orchestrator) MCPHandler() http.Handler {
	return http.HandlerFunc(o.serveMCP)
}

const handoffInstructions = "Call request_human_handoff when the user must take an action on the cloud desktop or confirm a step. Then conclude this turn immediately."

const instructions = "YumiBot supports managed cross-model subagents. Call orchestrator_capabilities to discover live connected providers, models, and reasoning efforts (such as Codex, Claude, Grok, Antigravity/Gemini, and DeepSeek). Use delegate_task to run delegated subagent work, and task_status / wait_task / cancel_task to track or cancel async subagents. Never probe local CLI binaries, login state, or credential files in the shell to determine provider availability. If MCP tools are deferred, search the YumiBot MCP namespace."

var tools = json.RawMessage(`[
 {"name":"orchestrator_capabilities","description":"Discover connected providers, models, reasoning efforts and limits for cross-model subagents (child agents) including Codex, Claude, Grok, Antigravity/Gemini and DeepSeek. Call before delegate_task.","inputSchema":{"type":"object","properties":{}}},
 {"name":"delegate_task","description":"Run a managed child agent or cross-model subagent on Codex, Claude, Grok, Antigravity/Gemini or DeepSeek. Choose a provider engine, model and effort from orchestrator_capabilities, or omit for auto. Returns the answer by default or a task_id in async mode.","inputSchema":{"type":"object","properties":{
   "task":{"type":"string","description":"Required instructions for the child agent unless prompt is supplied."},"prompt":{"type":"string","description":"Legacy alias for task."},
   "engine":{"type":"string","enum":["auto","codex","claude","grok","antigravity","dsh"]},"engine_hint":{"type":"string","description":"Legacy alias for engine."},
   "model":{"type":"string","description":"Visible model ID for this engine."},"effort":{"type":"string","description":"Reasoning effort supported by the selected model."},
   "title":{"type":"string"},"role":{"type":"string"},"mode":{"type":"string","enum":["wait","async"],"default":"wait"}}}},
 {"name":"task_status","description":"Check a delegated subagent without waiting. Returns child agent status, engine, model, effort and finished summary or error.","inputSchema":{"type":"object","required":["task_id"],"properties":{"task_id":{"type":"string"}}}},
 {"name":"wait_task","description":"Wait for all selected async subagents and return each child agent answer or error.","inputSchema":{"type":"object","required":["task_ids"],"properties":{"task_ids":{"type":"array","items":{"type":"string"},"minItems":1}}}},
 {"name":"cancel_task","description":"Cancel a delegated subagent and all its descendant child agents, including cross-model work.","inputSchema":{"type":"object","required":["task_id"],"properties":{"task_id":{"type":"string"}}}},
 {"name":"request_human_handoff","description":"Ask the user to perform a desktop action or confirm a step. Conclude the turn immediately after acknowledgement.","inputSchema":{"type":"object","required":["reason","instruction"],"properties":{"reason":{"type":"string","minLength":1,"maxLength":160},"instruction":{"type":"string","minLength":1,"maxLength":800},"open_desktop":{"type":"boolean","default":true}}}},
 {"name":"local_list","description":"List entries relative to the mounted local root.","inputSchema":{"type":"object","properties":{"path":{"type":"string"}},"additionalProperties":false}},
 {"name":"local_read","description":"Read local text and its SHA-256 digest.","inputSchema":{"type":"object","properties":{"path":{"type":"string"},"max_bytes":{"type":"integer"}},"additionalProperties":false,"required":["path"]}},
 {"name":"local_search","description":"Find matching lines in local files.","inputSchema":{"type":"object","properties":{"query":{"type":"string"},"path":{"type":"string"},"max_results":{"type":"integer"}},"additionalProperties":false,"required":["query"]}},
 {"name":"local_write","description":"Create or replace local text. Supply expected_sha256 to guard against concurrent changes.","inputSchema":{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"},"expected_sha256":{"type":"string"},"create_dirs":{"type":"boolean"}},"additionalProperties":false,"required":["path","content"]}},
 {"name":"local_patch","description":"Replace matching local text. Supply expected_sha256 to guard against concurrent changes.","inputSchema":{"type":"object","properties":{"path":{"type":"string"},"old_text":{"type":"string"},"new_text":{"type":"string"},"expected_sha256":{"type":"string"}},"additionalProperties":false,"required":["path","old_text","new_text"]}},
 {"name":"local_mkdir","description":"Create a directory in the local root.","inputSchema":{"type":"object","properties":{"path":{"type":"string"}},"additionalProperties":false,"required":["path"]}}
]`)

type object = map[string]any

func (o *Orchestrator) serveMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	var req struct {
		JSONRPC string
		ID      json.RawMessage
		Method  string
		Params  struct {
			Name      string
			Arguments json.RawMessage
		}
	}
	w.Header().Set("Content-Type", "application/json")
	reply := func(key string, value any) {
		_ = json.NewEncoder(w).Encode(object{"jsonrpc": "2.0", "id": req.ID, key: value})
	}
	fail := func(code int, msg string) { reply("error", object{"code": code, "message": msg}) }
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	if json.Unmarshal(data, &req) != nil {
		req.ID = nil
		fail(-32700, "Parse error")
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		fail(-32600, "Invalid request")
		return
	}
	// Every run has proxy scope. Calls additionally require the exact tool
	// scope at C1, and discovery uses only the authenticated claims.
	scope := contract.ScopeGatewayProxy
	if req.Method == "tools/call" {
		scope = contract.ScopeDelegateTask
		if req.Params.Name == "request_human_handoff" {
			scope = contract.ScopeHumanHandoff
		} else if strings.HasPrefix(req.Params.Name, "local_") {
			scope = contract.ScopeLocalWorkspace
		}
	}
	parent, claims, err := o.liveLease(ctx, token, scope)
	if err != nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	delegate := o.cfg.Policy().AllowMultiAgent && slices.Contains(claims.Scopes, contract.ScopeDelegateTask)
	handoff := parent.parent == nil && slices.Contains(claims.Scopes, contract.ScopeHumanHandoff)
	var local contract.WorkspaceAccessMode
	if (req.Method == "tools/list" || scope == contract.ScopeLocalWorkspace) && parent.parent == nil && parent.workspaceKind() == contract.WorkspaceLocal && slices.Contains(claims.Scopes, contract.ScopeLocalWorkspace) {
		local = o.localAccess(ctx, claims.UserID, parent.turn.Workspace)
	}
	allowed := func(name string) bool {
		switch name {
		case "request_human_handoff":
			return handoff
		case "local_list", "local_read", "local_search":
			return local != ""
		case "local_write", "local_patch", "local_mkdir":
			return local == contract.WorkspaceReadWrite
		default:
			return delegate && !strings.HasPrefix(name, "local_")
		}
	}
	if (!handoff && !delegate && local == "") || (req.Method == "tools/call" && !allowed(req.Params.Name)) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if req.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch req.Method {
	case "initialize":
		var hints []string
		if delegate {
			hints = append(hints, instructions)
		}
		if handoff {
			hints = append(hints, handoffInstructions)
		}
		reply("result", object{"instructions": strings.Join(hints, " "), "protocolVersion": "2025-03-26", "capabilities": object{"tools": object{}}, "serverInfo": object{"name": "delegation", "version": "1"}})
	case "ping":
		reply("result", object{})
	case "tools/list":
		var all []json.RawMessage
		if err := json.Unmarshal(tools, &all); err != nil {
			fail(-32603, "Invalid tool definitions")
			return
		}
		var visible []json.RawMessage
		for _, raw := range all {
			var tool struct{ Name string }
			if json.Unmarshal(raw, &tool) != nil {
				continue
			}
			if allowed(tool.Name) {
				visible = append(visible, raw)
			}
		}
		reply("result", object{"tools": visible})
	case "tools/call":
		var result any
		args := req.Params.Arguments
		switch req.Params.Name {
		case "local_list", "local_read", "local_search", "local_write", "local_patch", "local_mkdir":
			result, err = o.callLocal(ctx, parent, claims.UserID, req.Params.Name, args)
		case "request_human_handoff":
			err = o.requestHandoff(parent, args)
			result = object{"accepted": true, "message": "Handoff accepted. Conclude this turn immediately and wait for the user."}
		case "orchestrator_capabilities":
			result, err = o.capabilities(ctx, parent)
		case "task_status":
			var in contract.TaskStatusRequest
			if err = json.Unmarshal(args, &in); err == nil {
				result, err = o.taskStatus(ctx, parent, in)
			}
		case "delegate_task":
			var in contract.DelegateRequest
			if err = json.Unmarshal(args, &in); err == nil {
				result, err = o.delegate(ctx, parent, in)
			}
		case "wait_task":
			var in contract.WaitTasksRequest
			if err = json.Unmarshal(args, &in); err == nil {
				result, err = o.waitTasks(ctx, parent, in)
			}
		case "cancel_task":
			var in contract.CancelTaskRequest
			if err = json.Unmarshal(args, &in); err == nil {
				err = o.cancelTask(parent, in)
				result = object{"task_id": in.TaskID}
			}
		default:
			fail(-32602, "Unknown tool")
			return
		}
		if errors.Is(err, ErrForbidden) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if err != nil {
			var typeErr *json.UnmarshalTypeError
			if errors.Is(err, ErrWorkspaceEngine) {
				fail(-32602, ErrWorkspaceEngine.Error())
				return
			}
			if errors.Is(err, policy.ErrModelNotAllowed) {
				fail(-32602, policy.ErrModelNotAllowed.Error())
				return
			}
			if errors.Is(err, ErrChildLimit) {
				fail(-32602, ErrChildLimit.Error())
				return
			}
			if errors.Is(err, ErrInvalidRequest) || errors.As(err, &typeErr) || !json.Valid(args) {
				fail(-32602, "Invalid parameters")
				return
			}
			fail(-32603, "Task operation failed")
			return
		}
		text, _ := json.Marshal(result)
		reply("result", object{"content": []object{{"type": "text", "text": string(text)}}, "structuredContent": result})
	default:
		fail(-32601, "Method not found")
	}
}

func (o *Orchestrator) requestHandoff(t *task, args json.RawMessage) error {
	var in struct {
		Reason      string          `json:"reason"`
		Instruction string          `json:"instruction"`
		OpenDesktop json.RawMessage `json:"open_desktop"`
	}
	if json.Unmarshal(args, &in) != nil || strings.TrimSpace(in.Reason) == "" || strings.TrimSpace(in.Instruction) == "" ||
		utf8.RuneCountInString(in.Reason) > 160 || utf8.RuneCountInString(in.Instruction) > 800 {
		return ErrInvalidRequest
	}
	open := true
	if in.OpenDesktop != nil && (string(in.OpenDesktop) == "null" || json.Unmarshal(in.OpenDesktop, &open) != nil) {
		return ErrInvalidRequest
	}
	t.tree.mu.Lock()
	defer t.tree.mu.Unlock()
	if t.parent != nil || t.stopping || t.ctx.Err() != nil || t.tree.handoff != nil || t.leaseToken == "" {
		return ErrForbidden
	}
	redact := func(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), t.leaseToken, "[redacted]") }
	t.tree.handoff = &contract.HumanHandoffRequest{Reason: redact(in.Reason), Instruction: redact(in.Instruction), OpenDesktop: open}
	// The stream consumer remains the sole terminal event writer.
	t.grace = time.AfterFunc(2*time.Second, func() { o.stop(t, contract.TurnWaitingForUser) })
	return nil
}
