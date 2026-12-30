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
CREATE TABLE IF NOT EXISTS user_voiceprints (
 user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 embedding_json TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1, updated_at TEXT NOT NULL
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
	Status    contract.TurnStatus `json:"status,omitempty"`
	Revision  int64               `json:"revision,omitempty"`
	ID        string              `json:"id"`
	Title     string              `json:"title"`
	UpdatedAt time.Time           `json:"updated_at"`
}

func (s *Store) CreateThread(ctx context.Context, userID, title string) (Thread, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		title = "New thread"
	}
	t := Thread{ID: uuid.NewString(), Title: title, UpdatedAt: time.Now().UTC()}
	_, err := s.db.ExecContext(ctx, "INSERT INTO threads(id,user_id,title,created_at,updated_at,auto_title_pending) VALUES(?,?,?,?,?,?)", t.ID, userID, title, t.UpdatedAt, t.UpdatedAt, title == "New thread")
	return t, err
}

func (s *Store) Threads(ctx context.Context, userID string) ([]Thread, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id,title,updated_at,COALESCE(thread_status,''),thread_revision FROM threads WHERE user_id=? ORDER BY updated_at DESC,rowid DESC", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	threads := []Thread{}
	for rows.Next() {
		var t Thread
		if err = rows.Scan(&t.ID, &t.Title, &t.UpdatedAt, &t.Status, &t.Revision); err != nil {
			return nil, err
		}
		threads = append(threads, t)
	}
	return threads, rows.Err()
}

func (s *Store) Thread(ctx context.Context, userID, id string) (Thread, error) {
	var t Thread
	err := s.db.QueryRowContext(ctx, "SELECT id,title,updated_at,COALESCE(thread_status,''),thread_revision FROM threads WHERE user_id=? AND id=?", userID, id).Scan(&t.ID, &t.Title, &t.UpdatedAt, &t.Status, &t.Revision)
	return t, err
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
