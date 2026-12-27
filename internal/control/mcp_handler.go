package control

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/policy"
)

// MCPHandler exposes the stateless JSON response mode of Streamable HTTP.
func (o *Orchestrator) MCPHandler() http.Handler {
	return http.HandlerFunc(o.serveMCP)
}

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
 {"name":"cancel_task","description":"Cancel a delegated subagent and all its descendant child agents, including cross-model work.","inputSchema":{"type":"object","required":["task_id"],"properties":{"task_id":{"type":"string"}}}}
]`)

type object = map[string]any

func (o *Orchestrator) serveMCP(w http.ResponseWriter, r *http.Request) {
	if !o.cfg.Policy().AllowMultiAgent {
		w.WriteHeader(http.StatusForbidden)
		return
	}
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
	parent, err := o.authorize(ctx, token)
	if err != nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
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
	if req.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch req.Method {
	case "initialize":
		reply("result", object{"instructions": instructions, "protocolVersion": "2025-03-26", "capabilities": object{"tools": object{}}, "serverInfo": object{"name": "delegation", "version": "1"}})
	case "ping":
		reply("result", object{})
	case "tools/list":
		reply("result", object{"tools": tools})
	case "tools/call":
		var result any
		args := req.Params.Arguments
		switch req.Params.Name {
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
