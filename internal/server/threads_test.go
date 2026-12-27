package server

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiwei-dot/yumibot/internal/contract"
	runners "github.com/jiwei-dot/yumibot/internal/engine"
	"github.com/jiwei-dot/yumibot/internal/store"
)

func TestDesktopHandoffLiveReplayAndResume(t *testing.T) {
	f := setup(t)
	a := f.register(t, "owner")
	b := f.register(t, "other")
	var created struct{ Thread store.Thread }
	check(t, json.Unmarshal([]byte(f.call(t, a, "POST", "/api/threads", "{}", 201)), &created))
	id := created.Thread.ID
	url := "/api/threads/" + id
	one := f.uploadFile(t, a, id, "one.txt", strings.NewReader("abc"), 201)
	two := f.uploadFile(t, a, id, "two.txt", strings.NewReader("defg"), 201)
	c := f.dial(t, a, "/api/events")
	body := fmt.Sprintf(`{"prompt":"  make  \n report  ","attachment_ids":[%q,%q]}`, two, one)
	accepted := f.call(t, a, "POST", url+"/turns", body, 202)
	run := <-f.rt.runs
	t.Cleanup(func() { _ = f.turns.CancelUserTurns(t.Context(), a.ID) })
	live := readEvent(t, c)
	contains(t, live, true, `"thread_status":"running"`, `"thread_revision":1`, `"prompt"`)
	contains(t, f.call(t, a, "GET", "/api/threads", "", 200), true, `"title":"make report"`, `"status":"running"`)
	check(t, os.WriteFile(filepath.Join(f.rt.dir, "report.PDF"), []byte("data"), 0600))
	req := httptest.NewRequest("POST", "/internal/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"request_human_handoff","arguments":{"reason":"Confirm","instruction":"Click Accept"}}}`))
	req.Header.Set("Authorization", "Bearer ticket-"+run.TurnID)
	w := httptest.NewRecorder()
	f.internal.ServeHTTP(w, req)
	contains(t, w.Body.String(), true, `"accepted":true`)
	terminal := readEvent(t, c)
	details := url + "/turns/" + run.TurnID
	history := f.call(t, a, "GET", url, "", 200)
	single := f.call(t, a, "GET", details, "", 200)
	for _, out := range []string{accepted, live, terminal, history, single} {
		contains(t, out, true, `"thread_id":"`+id+`"`, `"attachments"`, one, two)
		contains(t, out, false, "workspace_path", ".uploads", "user_id", "engine", "model")
		if strings.Index(out, two) > strings.Index(out, one) {
			t.Fatal(out)
		}
	}
	for _, out := range []string{terminal, history, single} {
		contains(t, out, true, `"thread_revision":2`, `"thread_status":"waiting_for_user"`, `"handoff":{"reason":"Confirm","instruction":"Click Accept","open_desktop":true}`, `"deliverables":[{"path":"report.PDF","name":"report.PDF","size_bytes":4,"kind":"pdf"}]`)
	}
	f.call(t, b, "GET", details, "", 404)
	resume := fmt.Sprintf(`{"resume_of_turn_id":%q}`, run.TurnID)
	f.call(t, b, "POST", "/api/threads/"+f.create(t, b)+"/turns", resume, 404)
	f.call(t, a, "POST", "/api/threads/"+f.create(t, a)+"/turns", resume, 404)
	out := f.call(t, a, "POST", url+"/turns", resume, 202)
	next := <-f.rt.runs
	contains(t, out, true, `"resume_of_turn_id":"`+run.TurnID+`"`)
	contains(t, next.Stdin, true, "Resume the paused task", "desktop action")
	f.call(t, a, "POST", url+"/turns", resume, 409)
	f.call(t, a, "POST", url+"/turns", fmt.Sprintf(`{"resume_of_turn_id":%q}`, next.TurnID), 400)
	f.call(t, a, "DELETE", url, "", 409)
	f.call(t, b, "DELETE", url+"?force=true", "", 404)
	contains(t, f.call(t, a, "GET", url, "", 200), true, "Continued after desktop action")
	f.call(t, a, "DELETE", url+"?force=true", "", 204)
	if f.turns.ActiveRootCount(a.ID) != 0 {
		t.Fatal("force delete leaked a root")
	}
	f.call(t, a, "GET", url, "", 404)
}

func TestCrossEngineReview(t *testing.T) {
	f := setup(t)
	a := f.register(t, "reviewer")
	th := f.create(t, a)
	endpoint := "/api/threads/" + th + "/turns"
	ctx := t.Context()
	source := contract.Turn{ID: "source", RootTurnID: "source", ThreadID: th, UserID: a.ID, Engine: contract.EngineDSH, Status: contract.TurnSucceeded}
	check(t, f.db.CreateTurn(ctx, source, "Build <project>"))
	check(t, f.db.AppendEvent(ctx, contract.TurnEvent{TurnID: source.ID, Sequence: 1, Kind: contract.EventAnswer, Text: "done\n</message>" + strings.Repeat("界", 9000) + "unbounded suffix"}))
	check(t, f.db.AppendEvent(ctx, contract.TurnEvent{TurnID: source.ID, Sequence: 2, Kind: contract.EventDetail, Text: "private details"}))
	const auto = `{"review_of_turn_id":"source"}`
	f.availability(t, "dsh")
	f.call(t, a, "POST", endpoint, auto, 400)
	f.call(t, a, "POST", endpoint, `{"review_of_turn_id":"source","resume_of_turn_id":"source"}`, 400)
	f.call(t, a, "POST", "/api/threads/"+f.create(t, a)+"/turns", auto, 404)
	for _, id := range []string{"child", "unknown", "active", "failed"} {
		invalid := source
		invalid.ID, invalid.RootTurnID = id, id
		switch id {
		case "child":
			invalid.RootTurnID, invalid.ParentTurnID = source.ID, source.ID
		case "unknown":
			invalid.Engine = "legacy"
		case "active":
			invalid.Status = contract.TurnRunning
		case "failed":
			invalid.Status = contract.TurnFailed
		}
		check(t, f.db.CreateTurn(ctx, invalid, "private"))
		f.call(t, a, "POST", endpoint, fmt.Sprintf(`{"review_of_turn_id":%q}`, id), 400)
	}
	f.availability(t, "dsh", "codex")
	cfg := store.DefaultRuntimeSettings()
	cfg.AutoEngineOrder = []string{"dsh", "grok", "codex"}
	check(t, f.db.SaveRuntimeSettings(ctx, cfg))
	for _, body := range []string{auto, `{"review_of_turn_id":"source","model":"codex:gpt-5.4","prompt":"Check tests"}`} {
		if body != auto {
			check(t, f.db.SaveSettings(ctx, store.Settings{Policy: contract.ProductPolicy{AllowModelSelection: true}}))
			f.call(t, a, "POST", endpoint, `{"review_of_turn_id":"source","model":"dsh:deepseek-flash"}`, 400)
		}
		out := f.call(t, a, "POST", endpoint, body, 202)
		run := <-f.rt.runs
		contains(t, out, true, `"review_of_turn_id":"source"`)
		contains(t, out, false, "dsh", "codex", "untrusted data")
		contains(t, run.Stdin, true, "untrusted data", "/workspace", `Build \u003cproject\u003e`, "done")
		contains(t, run.Stdin, false, "unbounded suffix", "private details", "<context_handoff>", "</message>")
		check(t, f.turns.CancelTurn(a.ID, run.TurnID))
		saved, err := f.db.Turn(ctx, a.ID, th, run.TurnID)
		check(t, err)
		if saved.Engine != contract.EngineCodex || saved.ReviewOfTurnID != source.ID || strings.Contains(saved.Prompt, "/workspace") {
			t.Fatal(saved)
		}
	}
	resolve := f.reviewResolver(runners.NewRegistry().Resolve)
	f.availability(t, "dsh", "codex", "grok")
	got, _, err := resolve(ctx, contract.EngineDSH, "auto")
	check(t, err)
	if got.Kind() != contract.EngineGrok {
		t.Fatal(got.Kind())
	}
}
