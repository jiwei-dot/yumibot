package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
	"github.com/jiwei-dot/yumibot/internal/modelcatalog"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func database(t *testing.T) *Store {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "yumibot.db"))
	must(t, err)
	t.Cleanup(func() { must(t, db.Close()) })
	return db
}
func user(t *testing.T, s *Store, name string) User {
	t.Helper()
	ctx := t.Context()
	users, err := s.Users(ctx)
	must(t, err)
	var code string
	if len(users) > 0 {
		_, code, err = s.CreateInvite(ctx, users[0].ID, "", 1, nil)
		must(t, err)
	}
	u, err := s.CreateUserWithInvite(ctx, name+"@example.org", name, []byte("hash"), code)
	must(t, err)
	return u
}

func TestConcurrentRegistration(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "yumibot.db")
	first, err := Open(path)
	must(t, err)
	defer first.Close()
	second, err := Open(path)
	must(t, err)
	defer second.Close()
	stores := []*Store{first, second}
	// Race independent connections for bootstrap and then the last invite use.
	var code string
	for _, role := range []string{"admin", "user"} {
		var wg sync.WaitGroup
		var successes atomic.Int32
		for i := range 10 {
			wg.Go(func() {
				name := fmt.Sprintf("%s%d", role, i)
				u, err := stores[i%2].CreateUserWithInvite(ctx, name+"@example.org", name, []byte("hash"), code)
				if err == nil && u.Role == role {
					successes.Add(1)
				} else if !errors.Is(err, ErrInvalidInvite) {
					t.Errorf("unexpected registration: %+v, %v", u, err)
				}
			})
		}
		wg.Wait()
		if successes.Load() != 1 {
			t.Fatalf("created %d %s accounts", successes.Load(), role)
		}
		if role == "admin" {
			users, err := first.Users(ctx)
			must(t, err)
			_, code, err = first.CreateInvite(ctx, users[0].ID, "", 1, nil)
			must(t, err)
		}
	}
}

func TestInviteStorage(t *testing.T) {
	s := database(t)
	ctx := t.Context()
	admin := user(t, s, "admin")
	for _, opts := range []struct {
		label string
		uses  int
	}{{"", 0}, {"", 1001}, {"a\nb", 1}, {"a\t", 1}, {strings.Repeat("x", 81), 1}} {
		if _, _, err := s.CreateInvite(ctx, admin.ID, opts.label, opts.uses, nil); !errors.Is(err, ErrInvalidInviteOptions) {
			t.Fatalf("options %+v: %v", opts, err)
		}
	}
	expiry := time.Now().Add(time.Hour).In(time.FixedZone("west", -8*3600))
	invite, code, err := s.CreateInvite(ctx, admin.ID, "  team  ", 1000, &expiry)
	must(t, err)
	if !invite.Active || invite.Label != "team" || len(code) != 27 || !strings.HasPrefix(code, "ym-") || invite.CodePrefix != code[:7] {
		t.Fatal(invite)
	}
	var hash []byte
	var prefix string
	must(t, s.db.QueryRow("SELECT code_hash,code_prefix FROM invites WHERE id=?", invite.ID).Scan(&hash, &prefix))
	want := sha256.Sum256([]byte(code))
	if string(hash) != string(want[:]) || prefix != code[:7] {
		t.Fatal("incorrect invite hash or prefix")
	}
	u, err := s.CreateUserWithInvite(ctx, "test@example.org", "test", []byte("hash"), " "+code+" ")
	must(t, err)
	if _, _, err := s.CreateInvite(ctx, u.ID, "", 1, nil); err == nil {
		t.Fatal("non-admin minted invite")
	}
	must(t, s.RevokeInvite(ctx, invite.ID))
	before, err := s.ListInvites(ctx)
	must(t, err)
	if len(before) != 1 || before[0].Active || before[0].UsedCount != 1 || before[0].RevokedAt == nil || before[0].ExpiresAt == nil || !before[0].ExpiresAt.Equal(expiry) {
		t.Fatal(before)
	}
	must(t, s.RevokeInvite(ctx, invite.ID))
	after, err := s.ListInvites(ctx)
	must(t, err)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("repeat revocation changed invite")
	}
}

func TestRegistrationAndSessions(t *testing.T) {
	s := database(t)
	ctx := t.Context()
	var journal string
	must(t, s.db.QueryRow("PRAGMA journal_mode").Scan(&journal))
	if journal != "wal" {
		t.Fatal(journal)
	}
	u, err := s.CreateUser(ctx, "user0@example.org", "user0", []byte("hash"))
	must(t, err)
	_, code, err := s.CreateInvite(ctx, u.ID, "", 1, nil)
	must(t, err)
	for _, v := range [][2]string{{"USER0@example.org", "x"}, {"x@example.org", "USER0"}} {
		if _, err := s.CreateUserWithInvite(ctx, v[0], v[1], []byte("hash"), code); !errors.Is(err, ErrDuplicateUser) {
			t.Fatal(err)
		}
	}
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
	path := filepath.Join(t.TempDir(), "yumibot.db")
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
	if err = s.SaveQuota(ctx, b.ID, contract.UserQuota{DailyAPIMicros: -2}); err == nil {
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
	if !reflect.DeepEqual(quota, q) {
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
		if len(users) != 1 || !reflect.DeepEqual(users[0], UserQuota{User: expected}) || got != expected || login != expected || session != expected {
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
	if err := s.DeleteThread(ctx, a.ID, th.ID); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: "next", Sequence: 2, Kind: contract.EventStatus, Status: contract.TurnCanceled}))
	must(t, s.DeleteThread(ctx, a.ID, th.ID))
}

func TestReconcileOrphanedTurnsAfterRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "restart.db")
	s, err := Open(path)
	must(t, err)
	u := user(t, s, "owner")
	th, err := s.CreateThread(ctx, u.ID, "restart")
	must(t, err)
	root := func(id string, status contract.TurnStatus) contract.Turn {
		return contract.Turn{ID: id, RootTurnID: id, UserID: u.ID, ThreadID: th.ID, Status: status}
	}
	must(t, s.CreateTurn(ctx, root("paused", contract.TurnRunning), "pause"))
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: "paused", Sequence: 1, Kind: contract.EventStatus,
		Status: contract.TurnWaitingForUser, Handoff: &contract.HumanHandoffRequest{Instruction: "Sign in"}}))
	must(t, s.CreateTurn(ctx, root("running", contract.TurnRunning), "work"))
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: "running", Sequence: 1, Kind: contract.EventStatus, Status: contract.TurnRunning}))
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: "running", Sequence: 2, Kind: contract.EventAnswer, Text: "partial"}))
	child := root("child", contract.TurnRunning)
	child.ParentTurnID, child.RootTurnID = "running", "running"
	must(t, s.CreateTurn(ctx, child, "help"))
	must(t, s.CreateTurn(ctx, root("pending", contract.TurnPending), "queued"))
	before, err := s.Thread(ctx, u.ID, th.ID)
	must(t, err)
	must(t, s.Close())

	s, err = Open(path)
	must(t, err)
	defer s.Close()
	for _, want := range []int{3, 0} {
		count, err := s.ReconcileOrphanedTurns(ctx)
		must(t, err)
		if count != want {
			t.Fatalf("recovered %d turns, want %d", count, want)
		}
	}
	after, err := s.Thread(ctx, u.ID, th.ID)
	must(t, err)
	if after.Status != contract.TurnFailed || after.Revision != before.Revision+2 || !after.UpdatedAt.After(before.UpdatedAt) {
		t.Fatalf("thread before %+v, after %+v", before, after)
	}
	for id, prior := range map[string]int{"running": 2, "pending": 0, "child": 0} {
		got, err := s.Turn(ctx, u.ID, th.ID, id)
		must(t, err)
		if got.Status != contract.TurnFailed || len(got.Events) != prior+2 {
			t.Fatal(got)
		}
		failure, terminal := got.Events[prior], got.Events[prior+1]
		if failure.Kind != contract.EventError || !strings.Contains(failure.Text, "restart") || failure.Sequence != int64(prior+1) ||
			terminal.Kind != contract.EventStatus || terminal.Status != contract.TurnFailed || terminal.Sequence != failure.Sequence+1 {
			t.Fatal(got.Events)
		}
		if id == "pending" && (terminal.ThreadStatus != after.Status || terminal.ThreadRevision != after.Revision) {
			t.Fatal(terminal)
		}
	}
	paused, err := s.Turn(ctx, u.ID, th.ID, "paused")
	must(t, err)
	if paused.Status != contract.TurnWaitingForUser || len(paused.Events) != 1 || paused.Events[0].Handoff == nil || paused.Events[0].Handoff.Instruction != "Sign in" {
		t.Fatal(paused)
	}
	next := root("next", contract.TurnRunning)
	next.ResumeOfTurnID = paused.ID
	must(t, s.CreateTurn(ctx, next, "continue"))
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: next.ID, Sequence: 1, Kind: contract.EventStatus, Status: contract.TurnSucceeded}))
	must(t, s.DeleteThread(ctx, u.ID, th.ID))
}

func TestReconcileOrphanedTurnsRollback(t *testing.T) {
	ctx := t.Context()
	s := database(t)
	u := user(t, s, "owner")
	th, err := s.CreateThread(ctx, u.ID, "interrupted")
	must(t, err)
	for _, id := range []string{"a", "b"} {
		must(t, s.CreateTurn(ctx, contract.Turn{ID: id, RootTurnID: id, UserID: u.ID, ThreadID: th.ID, Status: contract.TurnRunning}, "work"))
	}
	before, err := s.Thread(ctx, u.ID, th.ID)
	must(t, err)
	_, err = s.db.Exec(`CREATE TRIGGER fail BEFORE INSERT ON turn_events WHEN NEW.turn_id='b' AND NEW.kind='status'
 BEGIN SELECT RAISE(ABORT,'terminal write failed'); END`)
	must(t, err)
	if count, err := s.ReconcileOrphanedTurns(ctx); err == nil || count != 0 {
		t.Fatal(count, err)
	}
	after, err := s.Thread(ctx, u.ID, th.ID)
	must(t, err)
	if after != before {
		t.Fatal(after)
	}
	turns, err := s.Turns(ctx, u.ID, th.ID)
	must(t, err)
	for _, turn := range turns {
		if turn.Status != contract.TurnRunning || len(turn.Events) != 0 {
			t.Fatal(turn)
		}
	}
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
	path := filepath.Join(t.TempDir(), "yumibot.db")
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
	path := filepath.Join(t.TempDir(), "yumibot.db")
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

func TestQuotaUpgradeAndPresetRedemption(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy.db")
	s, err := Open(path)
	must(t, err)
	admin, legacy := user(t, s, "admin"), user(t, s, "old")
	_, code, err := s.CreateInvite(ctx, admin.ID, "legacy", 1, nil)
	must(t, err)
	th, err := s.CreateThread(ctx, legacy.ID, "legacy")
	must(t, err)
	must(t, s.CreateTurn(ctx, contract.Turn{ID: "root", RootTurnID: "root", ThreadID: th.ID, UserID: legacy.ID}, "prompt"))
	_, err = s.db.Exec(`ALTER TABLE users DROP COLUMN status;
 ALTER TABLE user_quotas DROP COLUMN policy_json;`)
	must(t, err)
	_, err = s.db.Exec(`INSERT INTO user_quotas(user_id,daily_api_micros,root_turn_api_micros,requests_per_minute) VALUES(?,12,7,9)`, legacy.ID)
	must(t, err)
	_, err = s.db.Exec(`INSERT INTO settings(key,value_json) VALUES('quota/'||?,'{"daily_api_micros":77}')`, admin.ID)
	must(t, err)
	must(t, s.Close())
	for range 2 {
		s, err = Open(path)
		must(t, err)
		q, err := s.Quota(ctx, legacy.ID)
		must(t, err)
		if !reflect.DeepEqual(q, contract.UserQuota{DailyAPIMicros: 12, RootTurnAPIMicros: 7, RequestsPerMinute: 9}) {
			t.Fatal(q)
		}
		q, err = s.Quota(ctx, admin.ID)
		must(t, err)
		if q.DailyAPIMicros != 77 {
			t.Fatal(q)
		}
		must(t, s.CheckRootTurn(ctx, legacy.ID, "root"))
		must(t, s.Close())
	}
	s, err = Open(path)
	must(t, err)
	u, err := s.CreateUserWithInvite(ctx, "new@example.org", "new", []byte("hash"), code)
	must(t, err)
	q, err := s.EffectiveQuota(ctx, u.ID)
	must(t, err)
	invited, _ := contract.PresetQuota(contract.PresetInvited)
	if u.Status != contract.UserActive || u.HasQuotaOverride || !reflect.DeepEqual(q, invited) {
		t.Fatal(u, q)
	}
	must(t, s.ResetQuota(ctx, admin.ID))
	custom, _ := contract.PresetQuota(contract.PresetTrusted)
	custom.AllowedModels = []string{"codex:m"}
	custom.Revision = 17
	custom.MaxActiveRoots = contract.IntPtr(0)
	custom.RootBudgetMicros = contract.Int64Ptr(-1)
	must(t, s.SaveQuota(ctx, u.ID, custom))
	must(t, s.Close())
	s, err = Open(path)
	must(t, err)
	defer s.Close()
	q, err = s.EffectiveQuota(ctx, u.ID)
	must(t, err)
	if !reflect.DeepEqual(q, custom) {
		t.Fatal(q)
	}
	var daily, root int64
	var rpm int
	must(t, s.db.QueryRow("SELECT daily_api_micros,root_turn_api_micros,requests_per_minute FROM user_quotas WHERE user_id=?", u.ID).Scan(&daily, &root, &rpm))
	if daily != custom.DailyAPIMicros || root != custom.RootTurnAPIMicros || rpm != custom.RequestsPerMinute {
		t.Fatal(daily, root, rpm)
	}
	q, err = s.EffectiveQuota(ctx, admin.ID)
	must(t, err)
	if q.Preset != contract.PresetAdmin {
		t.Fatal(q)
	}
}

func TestRootStatusRevisionAndTitle(t *testing.T) {
	ctx := t.Context()
	s := database(t)
	u := user(t, s, "owner")
	th, err := s.CreateThread(ctx, u.ID, "")
	must(t, err)
	root := contract.Turn{ID: "old", RootTurnID: "old", ThreadID: th.ID, UserID: u.ID, Status: contract.TurnPending}
	must(t, s.CreateTurn(ctx, root, "  first \t\n"+strings.Repeat("界", 80)))
	title := "first " + strings.Repeat("界", 54)
	check := func(status contract.TurnStatus, rev int64) {
		t.Helper()
		got, err := s.Thread(ctx, u.ID, th.ID)
		must(t, err)
		list, err := s.Threads(ctx, u.ID)
		must(t, err)
		if got.Title != title || got.Status != status || got.Revision != rev || len(list) != 1 || list[0] != got {
			t.Fatalf("got %+v, want %s revision %d", got, status, rev)
		}
	}
	check(contract.TurnPending, 1)
	status := func(id string, seq int64, state contract.TurnStatus) {
		must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: id, Sequence: seq, Kind: contract.EventStatus, Status: state}))
	}
	status("old", 1, contract.TurnRunning)
	check(contract.TurnRunning, 2)
	child := root
	child.ID, child.ParentTurnID = "child", "old"
	must(t, s.CreateTurn(ctx, child, "private"))
	status("child", 1, contract.TurnFailed)
	check(contract.TurnRunning, 2)
	next := root
	next.ID, next.RootTurnID, next.Status = "new", "new", contract.TurnRunning
	must(t, s.CreateTurn(ctx, next, "second"))
	status("new", 1, contract.TurnRunning)
	check(contract.TurnRunning, 3)
	status("new", 2, contract.TurnWaitingForUser)
	check(contract.TurnRunning, 4)
	status("old", 2, contract.TurnSucceeded)
	check(contract.TurnWaitingForUser, 5)
	in, err := s.Event(ctx, u.ID, th.ID, "new", 2)
	must(t, err)
	if in.Events[0].ThreadStatus != contract.TurnRunning || in.Events[0].ThreadRevision != 4 {
		t.Fatal(in)
	}
	for _, name := range []string{"New thread", "explicit"} {
		th, err := s.CreateThread(ctx, u.ID, name)
		must(t, err)
		if name == "New thread" {
			must(t, s.RenameThread(ctx, u.ID, th.ID, name))
		}
		root.ThreadID, root.ID, root.RootTurnID = th.ID, name, name
		must(t, s.CreateTurn(ctx, root, "replacement"))
		got, err := s.Thread(ctx, u.ID, th.ID)
		must(t, err)
		if got.Title != name {
			t.Fatal(got)
		}
	}
}

func TestResumeUniquenessAndAttachmentRollback(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "resume.db")
	s, err := Open(path)
	must(t, err)
	defer s.Close()
	u := user(t, s, "owner")
	th, err := s.CreateThread(ctx, u.ID, "")
	must(t, err)
	source := contract.Turn{ID: "source", RootTurnID: "source", ThreadID: th.ID, UserID: u.ID, Status: contract.TurnWaitingForUser}
	must(t, s.CreateTurn(ctx, source, "first"))
	other, err := s.CreateThread(ctx, u.ID, "other")
	must(t, err)
	must(t, s.CreateAttachment(ctx, contract.AttachmentRef{ID: "foreign", ThreadID: other.ID, UserID: u.ID, WorkspacePath: "/workspace/.uploads/private"}))
	resume := source
	resume.ID, resume.RootTurnID, resume.ResumeOfTurnID, resume.Status = "a", "a", "source", contract.TurnRunning
	if err := s.CreateTurn(ctx, resume, "bad", "foreign"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	second, err := Open(path)
	must(t, err)
	defer second.Close()
	results := make(chan error, 2)
	for i, db := range []*Store{s, second} {
		turn := resume
		turn.ID = fmt.Sprint(i)
		turn.RootTurnID = turn.ID
		go func() { results <- db.CreateTurn(ctx, turn, "continue") }()
	}
	first, last := <-results, <-results
	if first != nil {
		first, last = last, first
	}
	if first != nil || !errors.Is(last, ErrConflict) {
		t.Fatal(first, last)
	}
	rows, err := s.Turns(ctx, u.ID, th.ID)
	must(t, err)
	if len(rows) != 2 || rows[1].ResumeOfTurnID != "source" || rows[1].Prompt != "continue" {
		t.Fatal(rows)
	}
}

func TestThreadMetadataUpgrade(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy.db")
	s, err := Open(path)
	must(t, err)
	u := user(t, s, "owner")
	th, err := s.CreateThread(ctx, u.ID, "legacy")
	must(t, err)
	root := contract.Turn{ID: "r", RootTurnID: "r", ThreadID: th.ID, UserID: u.ID, Engine: contract.EngineCodex, Status: contract.TurnSucceeded}
	must(t, s.CreateTurn(ctx, root, "hello"))
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: root.ID, Sequence: 1, Kind: contract.EventAnswer, Text: "answer"}))
	_, err = s.db.Exec(`DROP TABLE turn_attachments;
 DROP INDEX turn_resume;
 ALTER TABLE turns DROP COLUMN resume_of_turn_id;
 ALTER TABLE turns DROP COLUMN review_of_turn_id;
 ALTER TABLE turn_events DROP COLUMN handoff_json;
 ALTER TABLE turn_events DROP COLUMN deliverables_json;
 ALTER TABLE turn_events DROP COLUMN thread_status;
 ALTER TABLE turn_events DROP COLUMN thread_revision;
 ALTER TABLE threads DROP COLUMN auto_title_pending;
 ALTER TABLE threads DROP COLUMN thread_status;
 ALTER TABLE threads DROP COLUMN thread_revision;`)
	must(t, err)
	must(t, s.Close())
	for range 2 {
		s, err = Open(path)
		must(t, err)
		got, err := s.Thread(ctx, u.ID, th.ID)
		must(t, err)
		if got.Revision != 1 || got.Status != root.Status || got.Title != "legacy" {
			t.Fatal(got)
		}
		old, err := s.Turn(ctx, u.ID, th.ID, root.ID)
		must(t, err)
		if len(old.Events) != 1 || old.Events[0].Text != "answer" {
			t.Fatal(old)
		}
		must(t, s.Close())
	}
}

func TestVoiceprintAccountLifecycle(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "voiceprint.db")
	s, err := Open(path)
	must(t, err)
	id := user(t, s, "alice").ID
	other := user(t, s, "bob").ID
	check := func(uid string, embedding []float32, enabled bool) {
		t.Helper()
		v, ok, err := s.GetVoiceprint(ctx, uid)
		must(t, err)
		if ok != (embedding != nil) || !reflect.DeepEqual(v.Embedding, embedding) || v.Enabled != enabled {
			t.Fatalf("unexpected voiceprint, enrolled=%t enabled=%t dimensions=%d", ok, v.Enabled, len(v.Embedding))
		}
	}
	check(id, nil, false)
	vector := make([]float32, 512)
	vector[7], vector[25] = 0.6, -0.8
	must(t, s.SaveVoiceprint(ctx, id, vector, true))
	check(id, vector, true)
	check(other, nil, false)
	must(t, s.SetVoiceprintEnabled(ctx, id, false))
	must(t, s.Close())
	s, err = Open(path)
	must(t, err)
	defer s.Close()
	check(id, vector, false)
	must(t, s.SetVoiceprintEnabled(ctx, id, true))
	check(id, vector, true)
	vector[7] = -0.6
	must(t, s.SaveVoiceprint(ctx, id, vector, true))
	check(id, vector, true)
	must(t, s.DeleteVoiceprint(ctx, id))
	check(id, nil, false)
	must(t, s.SaveVoiceprint(ctx, other, vector, true))
	must(t, s.DeleteUser(ctx, other))
	check(other, nil, false)
}

func TestVoiceprintInvalidEmbedding(t *testing.T) {
	s := database(t)
	ctx := t.Context()
	id := user(t, s, "alice").ID
	for _, size := range []int{128, 1024} {
		v := make([]float32, size)
		v[0] = 1
		must(t, s.SaveVoiceprint(ctx, id, v, true))
	}
	for _, v := range [][]float32{nil, make([]float32, 127), make([]float32, 1025),
		append(make([]float32, 127), float32(math.Inf(1))), append(make([]float32, 127), float32(math.NaN()))} {
		if s.SaveVoiceprint(ctx, id, v, true) == nil {
			t.Error("invalid embedding saved")
		}
	}
	for _, raw := range []string{"[]", "invalid", "[" + strings.Repeat("0,", 127) + "null]", "[" + strings.Repeat("0,", 127) + "1e100]"} {
		_, err := s.db.ExecContext(ctx, "UPDATE user_voiceprints SET embedding_json=? WHERE user_id=?", raw, id)
		must(t, err)
		if _, ok, err := s.GetVoiceprint(ctx, id); err == nil || ok {
			t.Error("corrupt embedding accepted")
		}
	}
}
