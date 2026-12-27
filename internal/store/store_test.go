package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/control"
	"github.com/jiwei/agent-sandbox/internal/modelcatalog"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func database(t *testing.T) *Store {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "zeno.db"))
	must(t, err)
	t.Cleanup(func() { must(t, db.Close()) })
	return db
}
func user(t *testing.T, s *Store, name string) User {
	t.Helper()
	u, err := s.CreateUser(t.Context(), name+"@example.org", name, []byte("hash"))
	must(t, err)
	return u
}
func TestRegistrationAndSessions(t *testing.T) {
	s := database(t)
	ctx := t.Context()
	var journal string
	must(t, s.db.QueryRow("PRAGMA journal_mode").Scan(&journal))
	if journal != "wal" {
		t.Fatal(journal)
	}
	var admins atomic.Int32
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			name := fmt.Sprintf("user%d", i)
			u, err := s.CreateUser(ctx, name+"@example.org", name, []byte("hash"))
			if err != nil {
				t.Error(err)
			}
			if u.Role == "admin" {
				admins.Add(1)
			}
		})
	}
	wg.Wait()
	if admins.Load() != 1 {
		t.Fatal(admins.Load())
	}
	for _, v := range [][2]string{{"USER0@example.org", "x"}, {"x@example.org", "USER0"}} {
		if _, err := s.CreateUser(ctx, v[0], v[1], []byte("hash")); !errors.Is(err, ErrDuplicateUser) {
			t.Fatal(err)
		}
	}
	u, _, err := s.Credentials(ctx, "user0@example.org")
	must(t, err)
	must(t, s.CreateSession(ctx, u.ID, "expired", time.Now().Add(-time.Minute)))
	if _, err = s.SessionUser(ctx, "expired"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	must(t, s.CreateSession(ctx, u.ID, "opaque", time.Now().Add(time.Hour)))
	hash := sha256.Sum256([]byte("opaque"))
	var saved []byte
	must(t, s.db.QueryRow("SELECT token_hash FROM sessions").Scan(&saved))
	if string(hash[:]) != string(saved) {
		t.Fatal("raw or incorrect token")
	}
	got, err := s.SessionUser(ctx, "opaque")
	must(t, err)
	if got != u {
		t.Fatalf("got %v want %v", got, u)
	}
	if err = s.RenewSession(ctx, "foreign", "opaque", time.Now().Add(time.Hour)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	must(t, s.RenewSession(ctx, u.ID, "opaque", time.Now().Add(time.Hour)))
	must(t, s.ChangePassword(ctx, u.ID, []byte("new hash")))
	if _, err = s.SessionUser(ctx, "opaque"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestSettingsAndQuotas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "zeno.db")
	s, err := Open(path)
	must(t, err)
	ctx := t.Context()
	got, err := s.Settings(ctx)
	must(t, err)
	if got.Policy != (contract.ProductPolicy{}) || got.AllowedModels == nil {
		t.Fatalf("%+v", got)
	}
	a, b := user(t, s, "a"), user(t, s, "b")
	want := Settings{contract.ProductPolicy{AllowMultiAgent: true}, []string{"a", "b"}}
	must(t, s.SaveSettings(ctx, want))
	q := contract.UserQuota{RequestsPerMinute: 50}
	must(t, s.SaveQuota(ctx, a.ID, q))
	if err = s.SaveQuota(ctx, "absent", q); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if err = s.SaveQuota(ctx, b.ID, contract.UserQuota{DailyAPIMicros: -1}); err == nil {
		t.Fatal("negative quota")
	}
	must(t, s.Close())
	s, err = Open(path)
	must(t, err)
	defer s.Close()
	got, err = s.Settings(ctx)
	must(t, err)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	quota, err := s.Quota(ctx, a.ID)
	must(t, err)
	if quota != q {
		t.Fatal(quota)
	}
	users, err := s.Users(ctx)
	must(t, err)
	a.HasQuotaOverride = true
	if !reflect.DeepEqual(users, []UserQuota{{a, q}, {b, contract.UserQuota{}}}) {
		t.Fatalf("%+v", users)
	}
	must(t, s.DeleteUser(ctx, a.ID))
	if _, err = s.User(ctx, a.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestZeroQuotaOverrideAndReset(t *testing.T) {
	s := database(t)
	ctx := t.Context()
	u := user(t, s, "alice")
	must(t, s.CreateSession(ctx, u.ID, "token", time.Now().Add(time.Hour)))
	assertOverride := func(want bool) {
		t.Helper()
		users, err := s.Users(ctx)
		must(t, err)
		got, err := s.User(ctx, u.ID)
		must(t, err)
		login, _, err := s.Credentials(ctx, u.Email)
		must(t, err)
		session, err := s.SessionUser(ctx, "token")
		must(t, err)
		expected := u
		expected.HasQuotaOverride = want
		if len(users) != 1 || users[0] != (UserQuota{User: expected}) || got != expected || login != expected || session != expected {
			t.Fatalf("want override %v, got list=%+v user=%+v login=%+v session=%+v", want, users, got, login, session)
		}
	}
	assertOverride(false)
	must(t, s.SaveQuota(ctx, u.ID, contract.UserQuota{}))
	assertOverride(true)
	must(t, s.ResetQuota(ctx, u.ID))
	assertOverride(false)
	must(t, s.ResetQuota(ctx, u.ID))
}

func TestThreadAndAttachmentIsolation(t *testing.T) {
	s := database(t)
	ctx := t.Context()
	a, b := user(t, s, "alice"), user(t, s, "bob")
	th, err := s.CreateThread(ctx, a.ID, "first")
	must(t, err)
	th2, err := s.CreateThread(ctx, a.ID, "second")
	must(t, err)
	must(t, s.RenameThread(ctx, a.ID, th.ID, "edited"))
	list, err := s.Threads(ctx, a.ID)
	must(t, err)
	if len(list) != 2 || list[0].Title != "edited" {
		t.Fatal(list)
	}
	att := contract.AttachmentRef{ID: "f", UserID: b.ID, ThreadID: th.ID, Name: "report", WorkspacePath: "/workspace/report", SizeBytes: 3}
	if s.CreateAttachment(ctx, att) == nil {
		t.Fatal("foreign owner")
	}
	att.UserID = a.ID
	must(t, s.CreateAttachment(ctx, att))
	if _, err = s.Thread(ctx, b.ID, th.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if err = s.DeleteThread(ctx, b.ID, th.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{b.ID, th.ID}, {a.ID, th2.ID}} {
		if _, err = s.Attachment(ctx, pair[0], pair[1], "f"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		if err = s.DeleteAttachment(ctx, pair[0], pair[1], "f"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
	}
	att.Name = "updated"
	must(t, s.RenameAttachment(ctx, a.ID, th.ID, "f", att.Name))
	got, err := s.Attachment(ctx, a.ID, th.ID, "f")
	must(t, err)
	if got != att {
		t.Fatal(got)
	}
	must(t, s.DeleteThread(ctx, a.ID, th.ID))
	if _, err = s.Attachment(ctx, a.ID, th.ID, "f"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestTurnTreeAndHandoff(t *testing.T) {
	s := database(t)
	ctx := t.Context()
	a, b := user(t, s, "alice"), user(t, s, "bob")
	th, err := s.CreateThread(ctx, a.ID, "hi")
	must(t, err)
	root := contract.Turn{ID: "r", RootTurnID: "r", UserID: a.ID, ThreadID: th.ID, SandboxID: "box", Engine: contract.EngineCodex, Effort: "xhigh", Status: contract.TurnRunning}
	must(t, s.CreateTurn(ctx, root, "hello"))
	child := root
	child.ID, child.ParentTurnID = "c", "r"
	for _, field := range []string{"RootTurnID", "UserID", "SandboxID", "ThreadID", "ParentTurnID"} {
		bad := child
		reflect.ValueOf(&bad).Elem().FieldByName(field).SetString("wrong")
		if s.CreateTurn(ctx, bad, "bad") == nil {
			t.Fatal(field)
		}
	}
	must(t, s.CreateTurn(ctx, child, "private"))
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: "r", Sequence: 1, Kind: contract.EventStatus, Status: contract.TurnRunning, ProviderThreadID: "session"}))
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: "c", Sequence: 1, Kind: contract.EventStatus, Status: contract.TurnRunning}))
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: "c", Sequence: 2, Kind: contract.EventAnswer, Text: "private", ProviderThreadID: "other"}))
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: "r", Sequence: 2, Kind: contract.EventAnswer, Text: "world"}))
	f := &contract.AttachmentRef{ID: "f", UserID: a.ID, ThreadID: th.ID, Name: "file"}
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: "r", Sequence: 3, Kind: contract.EventFile, File: f}))
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: "r", Sequence: 4, Kind: contract.EventStatus, Status: contract.TurnSucceeded}))
	if s.AppendEvent(ctx, contract.TurnEvent{TurnID: "r", Sequence: 4, Kind: contract.EventStatus, Status: contract.TurnFailed, ProviderThreadID: "bad"}) == nil {
		t.Fatal("duplicate sequence")
	}
	record, err := s.Turn(ctx, a.ID, th.ID, "r")
	must(t, err)
	if record.Effort != "xhigh" || record.Status != contract.TurnSucceeded || len(record.Events) != 4 || *record.Events[2].File != *f || record.Events[0].Time.IsZero() {
		t.Fatal(record)
	}
	input, err := s.Event(ctx, a.ID, th.ID, "r", 3)
	must(t, err)
	if input.Turn.Effort != "xhigh" || input.Turn.Status != contract.TurnRunning || *input.Events[0].File != *f {
		t.Fatal(input)
	}
	if _, err = s.Event(ctx, b.ID, th.ID, "r", 1); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if _, err = s.Event(ctx, b.ID, th.ID, "c", 1); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id   string
		seq  int64
		want string
	}{{"r", 1, ""}, {"c", 1, "private"}, {"c", 2, ""}} {
		in, err := s.Event(ctx, a.ID, th.ID, tc.id, tc.seq)
		must(t, err)
		if in.Prompt != tc.want {
			t.Fatalf("turn %s sequence %d got prompt %q, want %q", tc.id, tc.seq, in.Prompt, tc.want)
		}
	}
	next := root
	next.ID, next.RootTurnID = "next", "next"
	h, err := s.LoadHandoff(ctx, next)
	must(t, err)
	if h.SessionID != "session" || h.LastSyncedID == 0 || len(h.Messages) != 0 {
		t.Fatalf("%+v", h)
	}
	next.Engine = contract.EngineClaude
	h, err = s.LoadHandoff(ctx, next)
	must(t, err)
	session, prompt := control.BuildHandoff(h, "next")
	if session != "" || len(h.Messages) != 2 || !strings.Contains(prompt, "hello") || !strings.Contains(prompt, "world") || strings.Contains(prompt, "private") {
		t.Fatal(prompt)
	}
	must(t, s.CreateTurn(ctx, next, "second"))
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: "next", Sequence: 1, Kind: contract.EventAnswer, Text: "ok"}))
	next.Engine, next.ID = contract.EngineCodex, "third"
	h, err = s.LoadHandoff(ctx, next)
	must(t, err)
	if len(h.Messages) != 2 || h.Messages[0].Text != "second" || h.Messages[1].Text != "ok" {
		t.Fatal(h)
	}
	must(t, s.InvalidateSession(ctx, a.ID, th.ID, next.Engine, "new"))
	h, err = s.LoadHandoff(ctx, next)
	must(t, err)
	if len(h.Messages) != 4 || h.SessionID != "" {
		t.Fatal(h)
	}
	next.UserID = b.ID
	if _, err = s.LoadHandoff(ctx, next); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	must(t, s.DeleteTurn(ctx, a.ID, th.ID, "r"))
	turns, err := s.Turns(ctx, a.ID, th.ID)
	must(t, err)
	if len(turns) != 1 || turns[0].ID != "next" {
		t.Fatal(turns)
	}
	must(t, s.DeleteThread(ctx, a.ID, th.ID))
}

func TestEventRollback(t *testing.T) {
	s := database(t)
	ctx := context.Background()
	a := user(t, s, "a")
	th, err := s.CreateThread(ctx, a.ID, "t")
	must(t, err)
	root := contract.Turn{ID: "r", RootTurnID: "r", UserID: a.ID, ThreadID: th.ID, Status: contract.TurnRunning}
	must(t, s.CreateTurn(ctx, root, "hello"))
	_, err = s.db.Exec("CREATE TRIGGER fail BEFORE INSERT ON thread_engine_sessions BEGIN SELECT RAISE(ABORT,'checkpoint failed'); END")
	must(t, err)
	if s.AppendEvent(ctx, contract.TurnEvent{TurnID: "r", Sequence: 1, Kind: contract.EventStatus, Status: contract.TurnSucceeded, ProviderThreadID: "x"}) == nil {
		t.Fatal("missing failure")
	}
	got, err := s.Turn(ctx, a.ID, th.ID, "r")
	must(t, err)
	if got.Status != contract.TurnRunning || len(got.Events) != 0 {
		t.Fatal(got)
	}
}

func TestRuntimePersistence(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "zeno.db")
	s, err := Open(path)
	must(t, err)
	got, err := s.RuntimeSettings(ctx)
	must(t, err)
	if !reflect.DeepEqual(got, DefaultRuntimeSettings()) {
		t.Fatal(got)
	}
	must(t, s.SeedRuntimeSettings(ctx, "/initial"))
	got, err = s.RuntimeSettings(ctx)
	must(t, err)
	if got.SkillsDir != "/initial" {
		t.Fatal(got)
	}
	want := RuntimeSettings{MemoryMB: 8192, CPUs: 2.5, IdlePauseMinutes: 4, IdleStopMinutes: 45, AutoEngineOrder: []string{"grok", "claude"}}
	must(t, s.SaveRuntimeSettings(ctx, want))
	must(t, s.SaveSettings(ctx, Settings{AllowedModels: []string{"grok"}}))
	must(t, s.Close())
	s, err = Open(path)
	must(t, err)
	defer s.Close()
	must(t, s.SeedRuntimeSettings(ctx, "/initial"))
	got, err = s.RuntimeSettings(ctx)
	must(t, err)
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestProviderModelRevisions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.db")
	first, err := Open(path)
	must(t, err)
	defer first.Close()
	second, err := Open(path)
	must(t, err)
	defer second.Close()
	ctx := t.Context()
	cfg, err := first.ProviderModels(ctx, contract.EngineCodex)
	must(t, err)
	if cfg.Revision != 0 || cfg.CustomModels == nil || cfg.HiddenModels == nil {
		t.Fatal(cfg)
	}
	cfg.Revision = 7
	if _, err := first.SaveProviderModels(ctx, contract.EngineCodex, cfg); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	cfg.HiddenModels = []string{"gpt-5.4"}
	cfg.CustomModels = []modelcatalog.CustomModel{{ID: "my-model", Name: "Mine"}}
	for rev := int64(0); rev < 3; rev++ {
		cfg.Revision = rev
		var wg sync.WaitGroup
		var successes atomic.Int32
		for _, s := range []*Store{first, second} {
			wg.Go(func() {
				got, err := s.SaveProviderModels(ctx, contract.EngineCodex, cfg)
				if err == nil && got.Revision == rev+1 {
					successes.Add(1)
				} else if !errors.Is(err, ErrConflict) {
					t.Error(got, err)
				}
			})
		}
		wg.Wait()
		if successes.Load() != 1 {
			t.Fatalf("revision %d accepted %d writers", rev, successes.Load())
		}
	}
	cfg.Revision = 3
	got, err := second.ProviderModels(ctx, contract.EngineCodex)
	must(t, err)
	if !reflect.DeepEqual(got, cfg) {
		t.Fatal(got)
	}
	other, err := second.ProviderModels(ctx, contract.EngineClaude)
	must(t, err)
	if other.Revision != 0 || len(other.CustomModels) != 0 {
		t.Fatal(other)
	}
}

func TestUpgradeTurnsWithoutEffort(t *testing.T) {
	path := filepath.Join(t.TempDir(), "previous.db")
	s, err := Open(path)
	must(t, err)
	u := user(t, s, "old")
	th, err := s.CreateThread(t.Context(), u.ID, "before upgrade")
	must(t, err)
	turn := contract.Turn{ID: "root", RootTurnID: "root", UserID: u.ID, ThreadID: th.ID, Engine: contract.EngineCodex, Model: "gpt-5.4", CreatedAt: time.Now().UTC()}
	must(t, s.CreateTurn(t.Context(), turn, "hello"))
	_, err = s.db.Exec("ALTER TABLE turns DROP COLUMN effort")
	must(t, err)
	must(t, s.Close())
	s, err = Open(path)
	must(t, err)
	defer s.Close()
	got, err := s.Turn(t.Context(), u.ID, th.ID, turn.ID)
	must(t, err)
	if got.Turn != turn || got.Prompt != "hello" {
		t.Fatal(got)
	}
}

func TestUpgradeWorkAndReplay(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "zeno.db")
	s, err := Open(path)
	must(t, err)
	u := user(t, s, "alice")
	th, err := s.CreateThread(ctx, u.ID, "legacy")
	must(t, err)
	root := contract.Turn{ID: "root", RootTurnID: "root", UserID: u.ID, ThreadID: th.ID, Status: contract.TurnRunning,
		Engine: contract.EngineCodex, Model: "gpt-5.4", Effort: "high", CreatedAt: time.Now().UTC()}
	must(t, s.CreateTurn(ctx, root, "question"))
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: root.ID, Sequence: 1, Kind: contract.EventStatus, Status: contract.TurnRunning, ProviderThreadID: "session"}))
	_, err = s.db.Exec(`ALTER TABLE turn_events DROP COLUMN work_json;
		ALTER TABLE turns DROP COLUMN title;
		ALTER TABLE turns DROP COLUMN role;`)
	must(t, err)
	must(t, s.Close())

	s, err = Open(path)
	must(t, err)
	child := root
	child.ID, child.ParentTurnID, child.CreatedAt = "child", root.ID, time.Now().UTC()
	child.Title, child.Role = "Check changes", "reviewer"
	must(t, s.CreateTurn(ctx, child, "private"))
	event := contract.TurnEvent{TurnID: child.ID, Sequence: 1, Time: child.CreatedAt.Add(123 * time.Millisecond), Kind: contract.EventDetail,
		Work: &contract.WorkDetail{ID: "one", Kind: "file", Phase: "succeeded", Name: "Edited", Target: "文档.md"}}
	must(t, s.AppendEvent(ctx, event))
	must(t, s.Close())

	s, err = Open(path)
	must(t, err)
	defer s.Close()
	rows, err := s.Turns(ctx, u.ID, th.ID)
	must(t, err)
	if len(rows) != 2 || rows[0].Turn != root || len(rows[0].Events) != 1 || rows[0].Events[0].Work != nil || rows[0].Events[0].ProviderThreadID != "session" {
		t.Fatal(rows)
	}
	live, err := s.Event(ctx, u.ID, th.ID, child.ID, event.Sequence)
	must(t, err)
	if rows[1].Turn != child || *live.Turn != child || !reflect.DeepEqual(rows[1].Events, []contract.TurnEvent{event}) || !reflect.DeepEqual(live.Events, rows[1].Events) {
		t.Fatal(rows[1], live)
	}
}
