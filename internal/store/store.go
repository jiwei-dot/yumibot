// Package store owns the control plane's SQLite database.
package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei-dot/yumibot/internal/contract"
	_ "modernc.org/sqlite"
)

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS users (
 id TEXT PRIMARY KEY, email TEXT NOT NULL COLLATE NOCASE UNIQUE,
 username TEXT NOT NULL COLLATE NOCASE UNIQUE, password_hash BLOB NOT NULL,
 role TEXT NOT NULL CHECK(role IN ('admin','user')), created_at DATETIME NOT NULL
);
CREATE TABLE IF NOT EXISTS user_quotas (
 user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 daily_api_micros INTEGER NOT NULL, root_turn_api_micros INTEGER NOT NULL,
 requests_per_minute INTEGER NOT NULL, policy_json TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS invites (
 id TEXT PRIMARY KEY,
 code_hash BLOB NOT NULL UNIQUE,
 code_prefix TEXT NOT NULL,
 label TEXT NOT NULL DEFAULT '',
 max_uses INTEGER NOT NULL DEFAULT 1 CHECK(max_uses>=1),
 used_count INTEGER NOT NULL DEFAULT 0 CHECK(used_count>=0 AND used_count<=max_uses),
 created_by TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 created_at DATETIME NOT NULL,
 expires_at DATETIME,
 revoked_at DATETIME
);
CREATE INDEX IF NOT EXISTS invite_created ON invites(created_at);
CREATE TABLE IF NOT EXISTS sessions (
 token_hash BLOB PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users ON DELETE CASCADE,
 expires_at DATETIME NOT NULL, created_at DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS session_expiry ON sessions(expires_at);
CREATE TABLE IF NOT EXISTS cloud_workspaces (
 id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users ON DELETE CASCADE,
 name TEXT NOT NULL, dir_name TEXT NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS cloud_owner ON cloud_workspaces(user_id,updated_at);
CREATE TABLE IF NOT EXISTS pairing_tokens (
 token_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users ON DELETE CASCADE,
 device_name TEXT NOT NULL DEFAULT '', expires_at INTEGER NOT NULL, consumed_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS threads (
 id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users ON DELETE CASCADE,
 title TEXT NOT NULL, created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL,
 UNIQUE(user_id,id)
);
CREATE INDEX IF NOT EXISTS thread_activity ON threads(user_id,updated_at);
CREATE TABLE IF NOT EXISTS turns (
 id TEXT PRIMARY KEY, thread_id TEXT NOT NULL, user_id TEXT NOT NULL, sandbox_id TEXT NOT NULL,
 parent_turn_id TEXT, root_turn_id TEXT NOT NULL, engine TEXT NOT NULL, model TEXT NOT NULL, effort TEXT NOT NULL DEFAULT '',
 title TEXT NOT NULL DEFAULT '', role TEXT NOT NULL DEFAULT '',
 requested_mode TEXT NOT NULL, prompt TEXT NOT NULL, status TEXT NOT NULL,
 created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL,
 FOREIGN KEY(user_id,thread_id) REFERENCES threads(user_id,id) ON DELETE CASCADE,
 CHECK ((parent_turn_id IS NULL AND id=root_turn_id) OR
        (parent_turn_id IS NOT NULL AND id<>root_turn_id AND id<>parent_turn_id)),
 UNIQUE(id,thread_id,sandbox_id,root_turn_id),
 FOREIGN KEY(parent_turn_id,thread_id,sandbox_id,root_turn_id)
   REFERENCES turns(id,thread_id,sandbox_id,root_turn_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS turn_history ON turns(thread_id,created_at);
CREATE INDEX IF NOT EXISTS turn_parent ON turns(parent_turn_id);
CREATE TABLE IF NOT EXISTS turn_events (
 id INTEGER PRIMARY KEY AUTOINCREMENT, turn_id TEXT NOT NULL REFERENCES turns ON DELETE CASCADE,
 sequence INTEGER NOT NULL, time DATETIME NOT NULL, kind TEXT NOT NULL,
 status TEXT NOT NULL, text TEXT NOT NULL, provider_thread_id TEXT NOT NULL,
 file_json TEXT, work_json TEXT, UNIQUE(turn_id,sequence)
);
CREATE INDEX IF NOT EXISTS turn_status ON turn_events(turn_id,sequence) WHERE kind='status';
CREATE TABLE IF NOT EXISTS attachments (
 id TEXT PRIMARY KEY, user_id TEXT NOT NULL, thread_id TEXT NOT NULL, name TEXT NOT NULL,
 workspace_path TEXT NOT NULL, size_bytes INTEGER NOT NULL CHECK(size_bytes>=0),
 created_at DATETIME NOT NULL,
 FOREIGN KEY(user_id,thread_id) REFERENCES threads(user_id,id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS attachment_owner ON attachments(user_id,thread_id);
CREATE TABLE IF NOT EXISTS turn_attachments (
 turn_id TEXT NOT NULL REFERENCES turns ON DELETE CASCADE,
 attachment_id TEXT NOT NULL REFERENCES attachments ON DELETE CASCADE,
 position INTEGER NOT NULL, PRIMARY KEY(turn_id,attachment_id)
);
CREATE TABLE IF NOT EXISTS thread_engine_sessions (
 thread_id TEXT NOT NULL REFERENCES threads ON DELETE CASCADE, engine TEXT NOT NULL,
 account_fingerprint TEXT NOT NULL DEFAULT '', provider_thread_id TEXT NOT NULL,
 last_synced_event_id INTEGER NOT NULL, updated_at DATETIME NOT NULL, PRIMARY KEY(thread_id,engine)
);
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value_json TEXT NOT NULL);
`

// Browser devices share the empty hash. SQLite requires rebuilding the old
// table to replace its inline UNIQUE constraint with a partial index.
func migrateLocalDevices(tx *sql.Tx) error {
	const table = `CREATE TABLE IF NOT EXISTS local_devices (
 id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users ON DELETE CASCADE,
 name TEXT NOT NULL, platform TEXT NOT NULL DEFAULT '', token_hash TEXT NOT NULL,
 last_seen_at INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL, revoked_at INTEGER NOT NULL DEFAULT 0
);`
	var legacy bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_index_list('local_devices') AS i
 JOIN pragma_index_info(i.name) AS c WHERE i.origin='u' AND c.name='token_hash')`).Scan(&legacy); err != nil {
		return err
	}
	ddl := table
	if legacy {
		ddl = `ALTER TABLE local_devices RENAME TO old_local_devices;` + table + `
 INSERT INTO local_devices SELECT * FROM old_local_devices;
 DROP TABLE old_local_devices;`
	}
	_, err := tx.Exec(ddl + `
 CREATE INDEX IF NOT EXISTS device_owner ON local_devices(user_id,revoked_at);
 CREATE UNIQUE INDEX IF NOT EXISTS device_token ON local_devices(token_hash) WHERE token_hash<>'';`)
	return err
}

func Open(filename string) (*Store, error) {
	if filename != ":memory:" {
		abs, err := filepath.Abs(filename)
		if err != nil {
			return nil, err
		}
		f, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		if err = errors.Join(f.Chmod(0o600), f.Close()); err != nil {
			return nil, err
		}
		filename = (&url.URL{Scheme: "file", Path: abs}).String()
	}
	db, err := sql.Open("sqlite", filename+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	// One writer also serializes first registration. Keep connection-local pragmas
	// on every connection, including replacements after a canceled query.
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db}
	// Serialize schema checks and upgrades with other writers.
	if err := s.write(context.Background(), func(tx *sql.Tx) error {
		if err := migrateLocalDevices(tx); err != nil {
			return err
		}
		for _, migration := range []struct{ table, column, sql string }{
			{"users", "status", "ALTER TABLE users ADD COLUMN status TEXT NOT NULL DEFAULT 'active'"},
			{"user_quotas", "policy_json", "ALTER TABLE user_quotas ADD COLUMN policy_json TEXT NOT NULL DEFAULT ''"},
			{"turns", "effort", "ALTER TABLE turns ADD COLUMN effort TEXT NOT NULL DEFAULT ''"},
			{"turns", "title", "ALTER TABLE turns ADD COLUMN title TEXT NOT NULL DEFAULT ''"},
			{"turns", "role", "ALTER TABLE turns ADD COLUMN role TEXT NOT NULL DEFAULT ''"},
			{"turn_events", "work_json", "ALTER TABLE turn_events ADD COLUMN work_json TEXT"},
			{"turns", "review_of_turn_id", "ALTER TABLE turns ADD COLUMN review_of_turn_id TEXT"},
			{"turns", "resume_of_turn_id", "ALTER TABLE turns ADD COLUMN resume_of_turn_id TEXT"},
			{"turn_events", "handoff_json", "ALTER TABLE turn_events ADD COLUMN handoff_json TEXT"},
			{"turn_events", "deliverables_json", "ALTER TABLE turn_events ADD COLUMN deliverables_json TEXT"},
			{"turn_events", "thread_status", "ALTER TABLE turn_events ADD COLUMN thread_status TEXT"},
			{"turn_events", "thread_revision", "ALTER TABLE turn_events ADD COLUMN thread_revision INTEGER"},
			{"threads", "workspace_kind", "ALTER TABLE threads ADD COLUMN workspace_kind TEXT NOT NULL DEFAULT ''"},
			{"threads", "workspace_id", "ALTER TABLE threads ADD COLUMN workspace_id TEXT NOT NULL DEFAULT ''"},
			{"threads", "device_id", "ALTER TABLE threads ADD COLUMN device_id TEXT NOT NULL DEFAULT ''"},
			{"threads", "root_id", "ALTER TABLE threads ADD COLUMN root_id TEXT NOT NULL DEFAULT ''"},
			{"threads", "auto_title_pending", "ALTER TABLE threads ADD COLUMN auto_title_pending INTEGER NOT NULL DEFAULT 0"},
			{"threads", "thread_status", "ALTER TABLE threads ADD COLUMN thread_status TEXT"},
			{"threads", "thread_revision", "ALTER TABLE threads ADD COLUMN thread_revision INTEGER NOT NULL DEFAULT 0"},
		} {
			var exists bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name=?)`, migration.table, migration.column).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				if _, err := tx.Exec(migration.sql); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS turn_resume ON turns(resume_of_turn_id) WHERE resume_of_turn_id IS NOT NULL;
 UPDATE threads SET thread_status=` + rootStatusSQL + `, thread_revision=1
 WHERE thread_revision=0 AND EXISTS(SELECT 1 FROM turns WHERE thread_id=threads.id AND parent_turn_id IS NULL)`); err != nil {
			return err
		}
		// Older control stores kept JSON overrides under quota/<user ID>.
		// Remove migrated keys in this transaction so a reset survives reopening.
		_, err := tx.Exec(`
 INSERT INTO user_quotas(user_id,daily_api_micros,root_turn_api_micros,requests_per_minute,policy_json)
 SELECT u.id,COALESCE(json_extract(s.value_json,'$.daily_api_micros'),0),
 COALESCE(json_extract(s.value_json,'$.root_turn_api_micros'),0),
 COALESCE(json_extract(s.value_json,'$.requests_per_minute'),0),s.value_json
 FROM users u JOIN settings s ON s.key='quota/'||u.id WHERE true ON CONFLICT(user_id) DO NOTHING;
 DELETE FROM settings WHERE key IN (SELECT 'quota/'||user_id FROM user_quotas);
 UPDATE user_quotas SET policy_json=json_object('daily_api_micros',daily_api_micros,
 'root_turn_api_micros',root_turn_api_micros,'requests_per_minute',requests_per_minute) WHERE policy_json='';`)
		return err
	}); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) write(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}

type Thread struct {
	Workspace *contract.WorkspaceRef `json:"workspace,omitempty"`
	Status    contract.TurnStatus    `json:"status,omitempty"`
	Revision  int64                  `json:"revision,omitempty"`
	ID        string                 `json:"id"`
	Title     string                 `json:"title"`
	UpdatedAt time.Time              `json:"updated_at"`
}

func (s *Store) CreateThread(ctx context.Context, userID, title string, workspace ...*contract.WorkspaceRef) (Thread, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		title = "New thread"
	}
	var ref contract.WorkspaceRef
	if len(workspace) > 1 {
		return Thread{}, ErrInvalidWorkspace
	}
	if len(workspace) == 1 && workspace[0] != nil {
		ref = *workspace[0]
		if !validWorkspace(ref) {
			return Thread{}, ErrInvalidWorkspace
		}
	}
	id, now := uuid.NewString(), time.Now().UTC()
	var thread Thread
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := checkWorkspace(ctx, tx, userID, ref); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO threads(id,user_id,title,created_at,updated_at,auto_title_pending,
 workspace_kind,workspace_id,device_id,root_id) VALUES(?,?,?,?,?,?,?,?,?,?)`, id, userID, title, now, now, title == "New thread", ref.Kind, ref.ID, ref.DeviceID, ref.RootID)
		if err != nil {
			return err
		}
		thread, err = scanThread(tx.QueryRowContext(ctx, threadSQL+" AND t.id=?", userID, id))
		return err
	})
	return thread, err
}

// Keep dangling bindings visible after deletion or revocation. A missing
// resource must never turn an existing thread into a legacy workspace.
const threadSQL = `SELECT t.id,t.title,t.updated_at,COALESCE(t.thread_status,''),t.thread_revision,
 t.workspace_kind,t.workspace_id,t.device_id,t.root_id,COALESCE(w.name,''),COALESCE(d.name,'')
 FROM threads t LEFT JOIN cloud_workspaces w ON t.user_id=w.user_id AND t.workspace_id=w.id
 LEFT JOIN local_devices d ON t.user_id=d.user_id AND t.device_id=d.id AND d.revoked_at=0 WHERE t.user_id=?`

type rowScanner interface{ Scan(...any) error }

func scanThread(row rowScanner) (Thread, error) {
	var t Thread
	var ref contract.WorkspaceRef
	err := row.Scan(&t.ID, &t.Title, &t.UpdatedAt, &t.Status, &t.Revision, &ref.Kind, &ref.ID, &ref.DeviceID, &ref.RootID, &ref.Name, &ref.DeviceName)
	if ref.Kind != "" {
		t.Workspace = &ref
	}
	return t, err
}

func (s *Store) Threads(ctx context.Context, userID string) ([]Thread, error) {
	return s.ListThreads(ctx, userID)
}

func (s *Store) ListThreads(ctx context.Context, userID string) ([]Thread, error) {
	rows, err := s.db.QueryContext(ctx, threadSQL+" ORDER BY t.updated_at DESC,t.rowid DESC", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	threads := []Thread{}
	for rows.Next() {
		t, err := scanThread(rows)
		if err != nil {
			return nil, err
		}
		threads = append(threads, t)
	}
	return threads, rows.Err()
}

func (s *Store) Thread(ctx context.Context, userID, id string) (Thread, error) {
	return scanThread(s.db.QueryRowContext(ctx, threadSQL+" AND t.id=?", userID, id))
}

func (s *Store) ThreadWorkspace(ctx context.Context, userID, threadID string) (*contract.WorkspaceRef, error) {
	t, err := s.Thread(ctx, userID, threadID)
	return t.Workspace, err
}

func (s *Store) RenameThread(ctx context.Context, userID, id, title string) error {
	return changed(s.db.ExecContext(ctx, "UPDATE threads SET title=?,auto_title_pending=0,updated_at=? WHERE user_id=? AND id=?", title, time.Now().UTC(), userID, id))
}

func (s *Store) DeleteThread(ctx context.Context, userID, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM turns WHERE user_id=? AND thread_id=? AND parent_turn_id IS NULL AND status IN ('pending','running'))`, userID, id).Scan(&active); err != nil {
			return err
		}
		if active {
			return ErrConflict
		}
		return changed(tx.ExecContext(ctx, "DELETE FROM threads WHERE user_id=? AND id=?", userID, id))
	})
}

func (s *Store) CreateAttachment(ctx context.Context, a contract.AttachmentRef) error {
	if a.ID == "" || a.WorkspacePath == "" {
		return errors.New("invalid attachment")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO attachments(id,user_id,thread_id,name,workspace_path,size_bytes,created_at)
 VALUES(?,?,?,?,?,?,?)`, a.ID, a.UserID, a.ThreadID, a.Name, a.WorkspacePath, a.SizeBytes, time.Now().UTC())
	return err
}

func (s *Store) Attachment(ctx context.Context, userID, threadID, id string) (contract.AttachmentRef, error) {
	var a contract.AttachmentRef
	err := s.db.QueryRowContext(ctx, `SELECT id,user_id,thread_id,name,workspace_path,size_bytes FROM attachments
 WHERE user_id=? AND thread_id=? AND id=?`, userID, threadID, id).Scan(&a.ID, &a.UserID, &a.ThreadID, &a.Name, &a.WorkspacePath, &a.SizeBytes)
	return a, err
}

func (s *Store) DeleteAttachment(ctx context.Context, userID, threadID, id string) error {
	return changed(s.db.ExecContext(ctx, "DELETE FROM attachments WHERE user_id=? AND thread_id=? AND id=?", userID, threadID, id))
}

// RenameAttachment changes the display name without changing its workspace path.
func (s *Store) RenameAttachment(ctx context.Context, userID, threadID, id, name string) error {
	return changed(s.db.ExecContext(ctx, `UPDATE attachments SET name=? WHERE user_id=? AND thread_id=? AND id=?`, name, userID, threadID, id))
}
