package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

func TestWorkspaceBindingsAndReopen(t *testing.T) {
	ctx := t.Context()
	filename := filepath.Join(t.TempDir(), "store.db")
	s, err := Open(filename)
	must(t, err)
	a, b := user(t, s, "admin"), user(t, s, "owner")
	legacy, err := s.CreateThread(ctx, b.ID, "legacy")
	must(t, err)
	none, err := s.CreateThread(ctx, b.ID, "none", &contract.WorkspaceRef{Kind: contract.WorkspaceNone})
	must(t, err)
	w, err := s.CreateCloudWorkspace(ctx, b.ID, "../unsafe")
	must(t, err)
	must(t, uuid.Validate(w.ID))
	must(t, uuid.Validate(w.DirName))
	ref := &contract.WorkspaceRef{Kind: contract.WorkspaceCloud, ID: w.ID}
	if _, err := s.CreateThread(ctx, a.ID, "other", ref); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	th, err := s.CreateThread(ctx, b.ID, "cloud", ref)
	must(t, err)
	renamed, err := s.RenameCloudWorkspace(ctx, b.ID, w.ID, "Project")
	must(t, err)
	if renamed.DirName != w.DirName || renamed.ID != w.ID {
		t.Fatal(renamed)
	}
	must(t, s.Close())
	s, err = Open(filename)
	must(t, err)
	defer s.Close()
	threads, err := s.ListThreads(ctx, b.ID)
	must(t, err)
	if len(threads) != 3 {
		t.Fatal(threads)
	}
	for _, row := range threads {
		switch row.ID {
		case legacy.ID:
			if row.Workspace != nil {
				t.Fatal(row)
			}
		case none.ID:
			if row.Workspace.Kind != contract.WorkspaceNone {
				t.Fatal(row)
			}
		case th.ID:
			if row.Workspace.Name != "Project" || row.Workspace.ID != w.ID {
				t.Fatal(row)
			}
		default:
			t.Fatal(row)
		}
	}
	turn := contract.Turn{ID: "root", RootTurnID: "root", ThreadID: th.ID, UserID: b.ID, Status: contract.TurnRunning, Workspace: ref}
	must(t, s.CreateTurn(ctx, turn, "hello"))
	if err := s.DeleteCloudWorkspace(ctx, b.ID, w.ID); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	must(t, s.AppendEvent(ctx, contract.TurnEvent{TurnID: turn.ID, Sequence: 1, Kind: contract.EventStatus, Status: contract.TurnSucceeded}))
	must(t, s.DeleteCloudWorkspace(ctx, b.ID, w.ID))
	stale, err := s.Thread(ctx, b.ID, th.ID)
	must(t, err)
	if stale.Workspace == nil || stale.Workspace.ID != w.ID {
		t.Fatal(stale)
	}
	turn.ID, turn.RootTurnID = "late", "late"
	if err := s.CreateTurn(ctx, turn, "late"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestOneTimePairingAndDeviceAuthentication(t *testing.T) {
	ctx, s := t.Context(), database(t)
	admin, u := user(t, s, "admin"), user(t, s, "owner")
	expired, err := s.CreatePairingToken(ctx, u.ID, "", -time.Second)
	must(t, err)
	if _, _, err = s.ConsumePairingToken(ctx, expired, "", ""); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	raw, err := s.CreatePairingToken(ctx, u.ID, "laptop", time.Minute)
	must(t, err)
	var stored string
	must(t, s.db.QueryRow("SELECT token_hash FROM pairing_tokens WHERE device_name='laptop'").Scan(&stored))
	if len(raw) < 40 || stored != tokenHash(raw) {
		t.Fatal("pairing secret storage")
	}
	var wg sync.WaitGroup
	tokens := make(chan string, 8)
	for range 8 {
		wg.Go(func() {
			d, secret, err := s.ConsumePairingToken(ctx, raw, "", "linux")
			if err == nil {
				if d.UserID != u.ID || d.Name != "laptop" {
					t.Error(d)
				}
				tokens <- secret
			} else if !errors.Is(err, sql.ErrNoRows) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(tokens) != 1 {
		t.Fatal(len(tokens))
	}
	secret := <-tokens
	must(t, s.db.QueryRow("SELECT token_hash FROM local_devices").Scan(&stored))
	if len(secret) < 40 || secret == raw || stored != tokenHash(secret) {
		t.Fatal("device secret storage")
	}
	if _, _, err = s.AuthenticateDevice(ctx, raw); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	d, owner, err := s.AuthenticateDevice(ctx, secret)
	must(t, err)
	if owner.ID != u.ID || d.UserID != u.ID || d.LastSeenAt.IsZero() {
		t.Fatal(d, owner)
	}
	if err = s.RevokeLocalDevice(ctx, admin.ID, d.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	must(t, s.TouchLocalDevice(ctx, u.ID, d.ID))
	must(t, s.SetUserStatus(ctx, u.ID, contract.UserDisabled))
	if _, _, err = s.AuthenticateDevice(ctx, secret); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	must(t, s.SetUserStatus(ctx, u.ID, contract.UserActive))
	must(t, s.RevokeLocalDevice(ctx, u.ID, d.ID))
	if _, _, err = s.AuthenticateDevice(ctx, secret); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	devices, err := s.ListLocalDevices(ctx, u.ID)
	must(t, err)
	if len(devices) != 0 {
		t.Fatal(devices)
	}
}

func TestEnsureBrowserDevice(t *testing.T) {
	ctx, s := t.Context(), database(t)
	a, b := user(t, s, "alice"), user(t, s, "bob")
	for _, id := range []string{"", ".", "a b", "a/b", "中文", strings.Repeat("a", 65)} {
		if _, err := s.EnsureBrowserDevice(ctx, a.ID, id, "Tab"); !errors.Is(err, ErrInvalidWorkspace) {
			t.Fatalf("device ID %q: %v", id, err)
		}
	}
	d, err := s.EnsureBrowserDevice(ctx, a.ID, "Tab_1-a", "Chrome")
	must(t, err)
	if d.ID != "Tab_1-a" || d.UserID != a.ID || d.Platform != "browser" || d.Name != "Chrome" || d.LastSeenAt.IsZero() {
		t.Fatal(d)
	}
	var hash string
	must(t, s.db.QueryRow("SELECT token_hash FROM local_devices WHERE id=?", d.ID).Scan(&hash))
	if hash != "" {
		t.Fatal("browser received a bearer credential")
	}
	for _, raw := range []string{"", d.ID, newToken()} {
		if _, _, err := s.AuthenticateDevice(ctx, raw); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("browser bearer authentication: %v", err)
		}
	}
	_, err = s.db.Exec("UPDATE local_devices SET last_seen_at=1 WHERE id=?", d.ID)
	must(t, err)
	again, err := s.EnsureBrowserDevice(ctx, a.ID, d.ID, "Edge")
	must(t, err)
	if again.Name != "Edge" || again.CreatedAt != d.CreatedAt || again.LastSeenAt.Before(d.LastSeenAt) {
		t.Fatal(again)
	}
	if _, err := s.EnsureBrowserDevice(ctx, b.ID, d.ID, "Other"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	owned, err := s.GetLocalDevice(ctx, a.ID, d.ID)
	must(t, err)
	if owned.Name != "Edge" {
		t.Fatal(owned)
	}
	must(t, s.RevokeLocalDevice(ctx, a.ID, d.ID))
	if _, err := s.EnsureBrowserDevice(ctx, a.ID, d.ID, "Reopen"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestBrowserDeviceMigration(t *testing.T) {
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "legacy.db")
	s, err := Open(file)
	must(t, err)
	u := user(t, s, "owner")
	// Recreate the pre-browser schema with a paired device.
	_, err = s.db.Exec(`DROP TABLE local_devices;
 CREATE TABLE local_devices (
 id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users ON DELETE CASCADE,
 name TEXT NOT NULL, platform TEXT NOT NULL DEFAULT '', token_hash TEXT NOT NULL UNIQUE,
 last_seen_at INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, revoked_at INTEGER NOT NULL DEFAULT 0);
 CREATE INDEX device_owner ON local_devices(user_id,revoked_at);`)
	must(t, err)
	_, err = s.db.Exec("INSERT INTO local_devices VALUES('cli',?,'Laptop','linux',?,1,2,0)", u.ID, tokenHash("secret"))
	must(t, err)
	must(t, s.Close())

	s, err = Open(file)
	must(t, err)
	defer s.Close()
	for _, id := range []string{"a", strings.Repeat("b", 64)} {
		_, err = s.EnsureBrowserDevice(ctx, u.ID, id, "Tab")
		must(t, err)
	}
	if _, err := s.EnsureBrowserDevice(ctx, u.ID, "cli", "Imposter"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	d, _, err := s.AuthenticateDevice(ctx, "secret")
	must(t, err)
	if d.ID != "cli" || d.Name != "Laptop" || d.CreatedAt.UnixMilli() != 2 {
		t.Fatal(d)
	}
	if _, err := s.db.Exec("INSERT INTO local_devices VALUES('dup',?,'Other','linux',?,1,2,0)", u.ID, tokenHash("secret")); err == nil {
		t.Fatal("accepted duplicate CLI token")
	}
	devices, err := s.ListLocalDevices(ctx, u.ID)
	must(t, err)
	if len(devices) != 3 {
		t.Fatal(devices)
	}
}
