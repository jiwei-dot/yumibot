package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
)

var _ control.TurnStore = (*Store)(nil)

func (s *Store) CreateTurn(ctx context.Context, t contract.Turn, prompt string) error {
	now := time.Now().UTC()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := changed(tx.ExecContext(ctx, "UPDATE threads SET updated_at=? WHERE user_id=? AND id=?", now, t.UserID, t.ThreadID)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO turns(id,thread_id,user_id,sandbox_id,parent_turn_id,root_turn_id,
  title,role,engine,model,effort,requested_mode,prompt,status,created_at,updated_at)
  VALUES(?,?,?,?,NULLIF(?,''),?,?,?,?,?,?,?,?,?,?,?)`, t.ID, t.ThreadID, t.UserID, t.SandboxID, t.ParentTurnID, t.RootTurnID,
			t.Title, t.Role, t.Engine, t.Model, t.Effort, t.RequestedMode, prompt, t.Status, t.CreatedAt.UTC(), now)
		return err
	})
}

func eventJSON[T any](value *T) (any, error) {
	if value == nil {
		return nil, nil
	}
	data, err := json.Marshal(value)
	return string(data), err
}

func decodeEventJSON(e *contract.TurnEvent, file, work []byte) error {
	if file != nil {
		if err := json.Unmarshal(file, &e.File); err != nil {
			return err
		}
	}
	if work != nil {
		return json.Unmarshal(work, &e.Work)
	}
	return nil
}

func (s *Store) AppendEvent(ctx context.Context, e contract.TurnEvent) error {
	now := time.Now().UTC()
	if e.Time.IsZero() {
		e.Time = now
	}
	file, err := eventJSON(e.File)
	if err != nil {
		return err
	}
	work, err := eventJSON(e.Work)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO turn_events(turn_id,sequence,time,kind,status,text,provider_thread_id,file_json,work_json)
  VALUES(?,?,?,?,?,?,?,?,?)`, e.TurnID, e.Sequence, e.Time.UTC(), e.Kind, e.Status, e.Text, e.ProviderThreadID, file, work)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		var thread string
		var engine contract.EngineKind
		var root bool
		err = tx.QueryRowContext(ctx, `UPDATE turns SET updated_at=?,status=CASE WHEN ?='status' THEN ? ELSE status END
   WHERE id=? RETURNING thread_id,engine,parent_turn_id IS NULL`, now, e.Kind, e.Status, e.TurnID).Scan(&thread, &engine, &root)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE threads SET updated_at=? WHERE id=?", now, thread); err != nil {
			return err
		}
		// A delegated CLI session must never replace the user's conversation.
		if !root {
			return nil
		}
		if e.ProviderThreadID != "" {
			_, err = tx.ExecContext(ctx, `INSERT INTO thread_engine_sessions(thread_id,engine,provider_thread_id,last_synced_event_id,updated_at)
    VALUES(?,?,?,?,?) ON CONFLICT(thread_id,engine) DO UPDATE SET provider_thread_id=excluded.provider_thread_id,
    last_synced_event_id=excluded.last_synced_event_id,updated_at=excluded.updated_at`, thread, engine, e.ProviderThreadID, id, now)
		} else if e.Kind == contract.EventStatus && e.Status == contract.TurnSucceeded {
			// CLIs often report the provider ID before streaming the answer.
			_, err = tx.ExecContext(ctx, `UPDATE thread_engine_sessions SET last_synced_event_id=?,updated_at=?
    WHERE thread_id=? AND engine=? AND last_synced_event_id IN (SELECT id FROM turn_events WHERE turn_id=?)`, id, now, thread, engine, e.TurnID)
		}
		return err
	})
}

type TurnRecord struct {
	contract.Turn
	Prompt string
	Events []contract.TurnEvent
}

// A single SELECT gives history and live delivery a consistent status/event snapshot.
func (s *Store) Turns(ctx context.Context, userID, threadID string) ([]TurnRecord, error) {
	return s.history(ctx, userID, threadID, nil)
}

func (s *Store) Turn(ctx context.Context, userID, threadID, id string) (TurnRecord, error) {
	rows, err := s.history(ctx, userID, threadID, &id)
	if err != nil {
		return TurnRecord{}, err
	}
	if len(rows) == 0 {
		return TurnRecord{}, sql.ErrNoRows
	}
	return rows[0], nil
}

// Event reads just the emitted sequence. A queued update must not announce
// a later terminal state before the intervening answers have been sent.
// Only a child's first event carries its prompt. REST restores it on reconnect.
func (s *Store) Event(ctx context.Context, userID, threadID, id string, seq int64) (contract.ProjectionInput, error) {
	t := contract.Turn{ID: id, UserID: userID, ThreadID: threadID}
	e := contract.TurnEvent{TurnID: id, Sequence: seq}
	var prompt string
	var file, work []byte
	err := s.db.QueryRowContext(ctx, `SELECT t.sandbox_id,COALESCE(t.parent_turn_id,''),t.root_turn_id,
 t.title,t.role,t.engine,t.model,t.effort,t.requested_mode,t.created_at,
 COALESCE((SELECT status FROM turn_events WHERE turn_id=t.id AND kind='status' AND sequence<=e.sequence ORDER BY sequence DESC LIMIT 1),t.status),
 CASE WHEN t.parent_turn_id IS NOT NULL AND e.sequence=1 THEN t.prompt ELSE '' END,
 e.time,e.kind,e.status,e.text,e.provider_thread_id,e.file_json,e.work_json
 FROM turns t JOIN turn_events e ON t.id=e.turn_id
 WHERE t.user_id=? AND t.thread_id=? AND t.id=? AND e.sequence=?`, userID, threadID, id, seq).
		Scan(&t.SandboxID, &t.ParentTurnID, &t.RootTurnID, &t.Title, &t.Role, &t.Engine, &t.Model, &t.Effort, &t.RequestedMode, &t.CreatedAt, &t.Status,
			&prompt, &e.Time, &e.Kind, &e.Status, &e.Text, &e.ProviderThreadID, &file, &work)
	if err != nil {
		return contract.ProjectionInput{}, err
	}
	if err = decodeEventJSON(&e, file, work); err != nil {
		return contract.ProjectionInput{}, err
	}
	return contract.ProjectionInput{Turn: &t, Prompt: prompt, Events: []contract.TurnEvent{e}}, nil
}

func (s *Store) history(ctx context.Context, userID, threadID string, id *string) ([]TurnRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id,t.sandbox_id,COALESCE(t.parent_turn_id,''),t.root_turn_id,
 t.title,t.role,t.engine,t.model,t.effort,t.requested_mode,t.status,t.prompt,t.created_at,
 e.sequence,e.time,COALESCE(e.kind,''),COALESCE(e.status,''),COALESCE(e.text,''),COALESCE(e.provider_thread_id,''),e.file_json,e.work_json
 FROM turns t LEFT JOIN turn_events e ON t.id=e.turn_id
 WHERE t.user_id=? AND t.thread_id=? AND (? IS NULL OR t.id=?) ORDER BY t.rowid,e.sequence`, userID, threadID, id, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TurnRecord{}
	for rows.Next() {
		var t TurnRecord
		var e contract.TurnEvent
		var seq sql.NullInt64
		var at sql.NullTime
		var file, work []byte
		err = rows.Scan(&t.ID, &t.SandboxID, &t.ParentTurnID, &t.RootTurnID, &t.Title, &t.Role, &t.Engine, &t.Model, &t.Effort, &t.RequestedMode, &t.Status, &t.Prompt, &t.CreatedAt,
			&seq, &at, &e.Kind, &e.Status, &e.Text, &e.ProviderThreadID, &file, &work)
		if err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != t.ID {
			t.UserID, t.ThreadID = userID, threadID
			out = append(out, t)
		}
		if seq.Valid {
			e.TurnID, e.Sequence, e.Time = t.ID, seq.Int64, at.Time
			if err = decodeEventJSON(&e, file, work); err != nil {
				return nil, err
			}
			last := &out[len(out)-1]
			last.Events = append(last.Events, e)
		}
	}
	return out, rows.Err()
}

func (s *Store) DeleteTurn(ctx context.Context, userID, threadID, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := changed(tx.ExecContext(ctx, `DELETE FROM turns WHERE user_id=? AND thread_id=? AND id=?`, userID, threadID, id)); err != nil {
			return err
		}
		// No resumed session may reintroduce the deleted conversation.
		_, err := tx.ExecContext(ctx, "DELETE FROM thread_engine_sessions WHERE thread_id=?", threadID)
		return err
	})
}

// LoadHandoff replays root prompts (at their first event) and answer chunks.
// Detail, delegated prompts and provider diagnostics never enter the next CLI.
func (s *Store) LoadHandoff(ctx context.Context, t contract.Turn) (control.Handoff, error) {
	var h control.Handoff
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(s.provider_thread_id,''),COALESCE(s.last_synced_event_id,0)
 FROM threads th LEFT JOIN thread_engine_sessions s ON s.thread_id=th.id AND s.engine=?
 WHERE th.user_id=? AND th.id=?`, t.Engine, t.UserID, t.ThreadID).Scan(&h.SessionID, &h.LastSyncedID)
	if err != nil {
		return h, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT e.id,CASE WHEN e.id=(SELECT MIN(id) FROM turn_events WHERE turn_id=t.id) THEN t.prompt END,
 CASE WHEN e.kind='answer' THEN e.text END FROM turns t JOIN turn_events e ON t.id=e.turn_id
 WHERE t.user_id=? AND t.thread_id=? AND t.parent_turn_id IS NULL AND t.id<>? AND e.id>?
 AND (e.kind='answer' OR e.id=(SELECT MIN(id) FROM turn_events WHERE turn_id=t.id)) ORDER BY e.id`, t.UserID, t.ThreadID, t.ID, h.LastSyncedID)
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var prompt, answer sql.NullString
		if err = rows.Scan(&id, &prompt, &answer); err != nil {
			return h, err
		}
		if prompt.Valid {
			h.Messages = append(h.Messages, control.Message{ID: id, Role: "user", Text: prompt.String})
		}
		if answer.Valid {
			h.Messages = append(h.Messages, control.Message{ID: id, Role: "assistant", Text: answer.String})
		}
	}
	return h, rows.Err()
}

// InvalidateSession clears the checkpoint on account rotation so the next
// handoff includes full history, even if the new CLI has no provider ID yet.
func (s *Store) InvalidateSession(ctx context.Context, userID, threadID string, engine contract.EngineKind, fingerprint string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO thread_engine_sessions(thread_id,engine,account_fingerprint,provider_thread_id,last_synced_event_id,updated_at)
 SELECT id,?,?,'',0,? FROM threads WHERE user_id=? AND id=?
 ON CONFLICT(thread_id,engine) DO UPDATE SET account_fingerprint=excluded.account_fingerprint,provider_thread_id='',last_synced_event_id=0,updated_at=excluded.updated_at
 WHERE account_fingerprint<>excluded.account_fingerprint`, engine, fingerprint, time.Now().UTC(), userID, threadID)
	return err
}

// CheckRootTurn rejects foreign turns and descendants without loading history.
func (s *Store) CheckRootTurn(ctx context.Context, userID, rootID string) error {
	var id string
	return s.db.QueryRowContext(ctx, `SELECT id FROM turns WHERE user_id=? AND id=? AND root_turn_id=id AND parent_turn_id IS NULL`, userID, rootID).Scan(&id)
}
