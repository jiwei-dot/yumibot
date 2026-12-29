package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/control"
)

var _ control.TurnStore = (*Store)(nil)

// Active roots take precedence. Otherwise use the newest root in history
// order, even when an older root was the last one to finish.
const rootStatusSQL = `(SELECT status FROM turns WHERE thread_id=threads.id AND parent_turn_id IS NULL
 ORDER BY (status='running') DESC,(status='pending') DESC,rowid DESC LIMIT 1)`

func promptTitle(prompt string) string {
	title := strings.Join(strings.Fields(prompt), " ")
	n := 0
	for i := range title {
		if n == 60 {
			return strings.TrimSpace(title[:i])
		}
		n++
	}
	return title
}

func (s *Store) CreateTurn(ctx context.Context, t contract.Turn, prompt string, attachments ...string) error {
	now := time.Now().UTC()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	if t.ParentTurnID != "" && (len(attachments) > 0 || t.ResumeOfTurnID != "" || t.ReviewOfTurnID != "") {
		return control.ErrInvalidRequest
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if t.ResumeOfTurnID != "" || t.ReviewOfTurnID != "" {
			// Recheck the source under the writer lock after provisioning.
			var valid bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM turns WHERE user_id=? AND thread_id=? AND parent_turn_id IS NULL AND
 ((id=? AND status='waiting_for_user' AND ?='') OR
 (id=? AND status IN ('waiting_for_user','succeeded') AND engine<>? AND ?='')))`,
				t.UserID, t.ThreadID, t.ResumeOfTurnID, t.ReviewOfTurnID, t.ReviewOfTurnID, t.Engine, t.ResumeOfTurnID).Scan(&valid); err != nil {
				return err
			}
			if !valid {
				return control.ErrInvalidRequest
			}
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO turns(id,thread_id,user_id,sandbox_id,parent_turn_id,root_turn_id,
 title,role,engine,model,effort,requested_mode,prompt,status,created_at,updated_at,review_of_turn_id,resume_of_turn_id)
 VALUES(?,?,?,?,NULLIF(?,''),?,?,?,?,?,?,?,?,?,?,?,NULLIF(?,''),NULLIF(?,''))
 ON CONFLICT(resume_of_turn_id) WHERE resume_of_turn_id IS NOT NULL DO NOTHING`, t.ID, t.ThreadID, t.UserID, t.SandboxID, t.ParentTurnID, t.RootTurnID,
			t.Title, t.Role, t.Engine, t.Model, t.Effort, t.RequestedMode, prompt, t.Status, t.CreatedAt.UTC(), now, t.ReviewOfTurnID, t.ResumeOfTurnID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrConflict
		}
		for i, id := range attachments {
			if err := changed(tx.ExecContext(ctx, `INSERT INTO turn_attachments(turn_id,attachment_id,position)
 SELECT ?,id,? FROM attachments WHERE user_id=? AND thread_id=? AND id=?`, t.ID, i, t.UserID, t.ThreadID, id)); err != nil {
				return err
			}
		}
		if t.ParentTurnID != "" {
			return nil
		}
		return changed(tx.ExecContext(ctx, `UPDATE threads SET updated_at=?, thread_status=`+rootStatusSQL+`,
 thread_revision=thread_revision+1, title=CASE WHEN auto_title_pending THEN ? ELSE title END,
 auto_title_pending=0 WHERE user_id=? AND id=?`, now, promptTitle(prompt), t.UserID, t.ThreadID))
	})
}

type eventData struct{ file, work, handoff, deliverables []byte }

func (d eventData) decode(e *contract.TurnEvent) error {
	for _, field := range []struct {
		data []byte
		dst  any
	}{
		{d.file, &e.File}, {d.work, &e.Work}, {d.handoff, &e.Handoff}, {d.deliverables, &e.Deliverables},
	} {
		if field.data != nil {
			if err := json.Unmarshal(field.data, field.dst); err != nil {
				return err
			}
		}
	}
	return nil
}

func encodeEvent(e *contract.TurnEvent) (eventData, error) {
	var d eventData
	for _, field := range []struct {
		present bool
		value   any
		dst     *[]byte
	}{
		{e.File != nil, e.File, &d.file}, {e.Work != nil, e.Work, &d.work}, {e.Handoff != nil, e.Handoff, &d.handoff}, {len(e.Deliverables) > 0, e.Deliverables, &d.deliverables},
	} {
		if field.present {
			b, err := json.Marshal(field.value)
			if err != nil {
				return d, err
			}
			*field.dst = b
		}
	}
	return d, nil
}

func (s *Store) AppendEvent(ctx context.Context, e contract.TurnEvent) error {
	return s.CommitEvent(ctx, &e)
}

// CommitEvent returns the aggregate committed with this exact event for live delivery.
func (s *Store) CommitEvent(ctx context.Context, e *contract.TurnEvent) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return commitEventTx(ctx, tx, e)
	})
}

func commitEventTx(ctx context.Context, tx *sql.Tx, e *contract.TurnEvent) error {
	now := time.Now().UTC()
	if e.Time.IsZero() {
		e.Time = now
	}
	d, err := encodeEvent(e)
	if err != nil {
		return err
	}
	e.ThreadStatus, e.ThreadRevision = "", 0
	var thread string
	var engine contract.EngineKind
	var root, review bool
	var previous contract.TurnStatus
	err = tx.QueryRowContext(ctx, `SELECT thread_id,engine,parent_turn_id IS NULL,review_of_turn_id IS NOT NULL,status FROM turns WHERE id=?`, e.TurnID).Scan(&thread, &engine, &root, &review, &previous)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE turns SET updated_at=?,status=CASE WHEN ?='status' THEN ? ELSE status END WHERE id=?`, now, e.Kind, e.Status, e.TurnID)
	if err != nil {
		return err
	}
	if root && e.Kind == contract.EventStatus {
		// Provider checkpoints repeat the running state.
		err = tx.QueryRowContext(ctx, `UPDATE threads SET updated_at=?,thread_status=`+rootStatusSQL+`,
 thread_revision=thread_revision+? WHERE id=? RETURNING thread_status,thread_revision`,
			now, e.Status != previous, thread).Scan(&e.ThreadStatus, &e.ThreadRevision)
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE threads SET updated_at=? WHERE id=?", now, thread)
	}
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO turn_events(turn_id,sequence,time,kind,status,text,provider_thread_id,file_json,work_json,
 handoff_json,deliverables_json,thread_status,thread_revision)
 VALUES(?,?,?,?,?,?,?,CAST(? AS TEXT),CAST(? AS TEXT),CAST(? AS TEXT),CAST(? AS TEXT),NULLIF(?,''),NULLIF(?,0))`,
		e.TurnID, e.Sequence, e.Time.UTC(), e.Kind, e.Status, e.Text, e.ProviderThreadID, d.file, d.work, d.handoff, d.deliverables, e.ThreadStatus, e.ThreadRevision)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	// Delegated and independent review sessions do not contain the full thread.
	if !root || review {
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
}

// ReconcileOrphanedTurns runs before sandboxd admits any workers. A turn
// waiting for user input has no worker and remains available for resume.
func (s *Store) ReconcileOrphanedTurns(ctx context.Context) (int, error) {
	var recovered int
	err := s.write(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id,
 COALESCE((SELECT MAX(sequence) FROM turn_events WHERE turn_id=turns.id),0)
 FROM turns WHERE status IN ('pending','running') ORDER BY rowid`)
		if err != nil {
			return err
		}
		defer rows.Close()
		// Finish the scan before changing the rows selected by it.
		type orphan struct {
			id       string
			sequence int64
		}
		var turns []orphan
		for rows.Next() {
			var turn orphan
			if err := rows.Scan(&turn.id, &turn.sequence); err != nil {
				return err
			}
			turns = append(turns, turn)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, turn := range turns {
			failure := contract.TurnEvent{
				TurnID: turn.id, Sequence: turn.sequence + 1, Kind: contract.EventError,
				Text: "Turn interrupted by server restart. Please try again.",
			}
			if err := commitEventTx(ctx, tx, &failure); err != nil {
				return err
			}
			terminal := contract.TurnEvent{
				TurnID: turn.id, Sequence: turn.sequence + 2, Kind: contract.EventStatus, Status: contract.TurnFailed,
			}
			if err := commitEventTx(ctx, tx, &terminal); err != nil {
				return err
			}
		}
		recovered = len(turns)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return recovered, nil
}

type TurnRecord struct {
	contract.Turn
	Prompt      string
	Events      []contract.TurnEvent
	Attachments []contract.AttachmentRef
}

// Resolve files once per turn, in input order. Joining attachments directly
// to the event stream would duplicate answer chunks.
const attachmentSQL = `(SELECT json_group_array(json_object('attachment_id',a.id,'name',a.name,
 'user_id',a.user_id,'thread_id',a.thread_id,'size_bytes',a.size_bytes,'workspace_path',a.workspace_path) ORDER BY x.position)
 FROM turn_attachments x JOIN attachments a ON a.id=x.attachment_id
 WHERE x.turn_id=t.id AND a.user_id=t.user_id AND a.thread_id=t.thread_id)`

const eventFields = `e.file_json,e.work_json,e.handoff_json,e.deliverables_json,
 COALESCE(e.thread_status,''),COALESCE(e.thread_revision,0),
 COALESCE(t.review_of_turn_id,''),COALESCE(t.resume_of_turn_id,'')`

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
// The first running event supplies the display prompt to other tabs.
func (s *Store) Event(ctx context.Context, userID, threadID, id string, seq int64) (contract.ProjectionInput, error) {
	t := contract.Turn{ID: id, UserID: userID, ThreadID: threadID}
	e := contract.TurnEvent{TurnID: id, Sequence: seq}
	var prompt string
	var data eventData
	var files []byte
	err := s.db.QueryRowContext(ctx, `SELECT t.sandbox_id,COALESCE(t.parent_turn_id,''),t.root_turn_id,
 t.title,t.role,t.engine,t.model,t.effort,t.requested_mode,t.created_at,
 COALESCE((SELECT status FROM turn_events WHERE turn_id=t.id AND kind='status' AND sequence<=e.sequence ORDER BY sequence DESC LIMIT 1),t.status),
 CASE WHEN e.sequence=1 AND (t.parent_turn_id IS NOT NULL OR (e.kind='status' AND e.provider_thread_id='')) THEN t.prompt ELSE '' END,
 e.time,e.kind,e.status,e.text,e.provider_thread_id,`+eventFields+`,CASE WHEN e.kind='status' THEN `+attachmentSQL+` END
 FROM turns t JOIN turn_events e ON t.id=e.turn_id
 WHERE t.user_id=? AND t.thread_id=? AND t.id=? AND e.sequence=?`, userID, threadID, id, seq).
		Scan(&t.SandboxID, &t.ParentTurnID, &t.RootTurnID, &t.Title, &t.Role, &t.Engine, &t.Model, &t.Effort, &t.RequestedMode, &t.CreatedAt, &t.Status,
			&prompt, &e.Time, &e.Kind, &e.Status, &e.Text, &e.ProviderThreadID, &data.file, &data.work, &data.handoff, &data.deliverables, &e.ThreadStatus, &e.ThreadRevision, &t.ReviewOfTurnID, &t.ResumeOfTurnID, &files)
	if err != nil {
		return contract.ProjectionInput{}, err
	}
	if err = data.decode(&e); err != nil {
		return contract.ProjectionInput{}, err
	}
	in := contract.ProjectionInput{Turn: &t, Prompt: prompt, Events: []contract.TurnEvent{e}}
	if files != nil {
		err = json.Unmarshal(files, &in.Attachments)
	}
	return in, err
}

func (s *Store) history(ctx context.Context, userID, threadID string, id *string) ([]TurnRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id,t.sandbox_id,COALESCE(t.parent_turn_id,''),t.root_turn_id,
 t.title,t.role,t.engine,t.model,t.effort,t.requested_mode,t.status,t.prompt,t.created_at,
 e.sequence,e.time,COALESCE(e.kind,''),COALESCE(e.status,''),COALESCE(e.text,''),COALESCE(e.provider_thread_id,''),`+eventFields+`,CASE WHEN e.sequence IS NULL OR e.sequence=(SELECT min(sequence) FROM turn_events WHERE turn_id=t.id) THEN `+attachmentSQL+` END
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
		var data eventData
		var files []byte
		err = rows.Scan(&t.ID, &t.SandboxID, &t.ParentTurnID, &t.RootTurnID, &t.Title, &t.Role, &t.Engine, &t.Model, &t.Effort, &t.RequestedMode, &t.Status, &t.Prompt, &t.CreatedAt,
			&seq, &at, &e.Kind, &e.Status, &e.Text, &e.ProviderThreadID, &data.file, &data.work, &data.handoff, &data.deliverables, &e.ThreadStatus, &e.ThreadRevision, &t.ReviewOfTurnID, &t.ResumeOfTurnID, &files)
		if err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != t.ID {
			t.UserID, t.ThreadID = userID, threadID
			if err = json.Unmarshal(files, &t.Attachments); err != nil {
				return nil, err
			}
			out = append(out, t)
		}
		if seq.Valid {
			e.TurnID, e.Sequence, e.Time = t.ID, seq.Int64, at.Time
			if err = data.decode(&e); err != nil {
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
		if _, err := tx.ExecContext(ctx, `UPDATE threads SET thread_status=`+rootStatusSQL+`,thread_revision=thread_revision+1 WHERE id=?`, threadID); err != nil {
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

// Resumed allows a duplicate to fail before quota admission or provisioning.
// The unique index remains authoritative for concurrent requests.
func (s *Store) Resumed(ctx context.Context, userID, threadID, source string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM turns WHERE user_id=? AND thread_id=? AND resume_of_turn_id=?)`, userID, threadID, source).Scan(&found)
	return found, err
}
