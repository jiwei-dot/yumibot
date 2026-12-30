package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type Voiceprint struct {
	Embedding []float32 `json:"-"`
	Enabled   bool
}

var errInvalidVoiceprint = errors.New("invalid voiceprint embedding")

func (s *Store) GetVoiceprint(ctx context.Context, userID string) (Voiceprint, bool, error) {
	var v Voiceprint
	var raw string
	err := s.db.QueryRowContext(ctx, "SELECT embedding_json,enabled FROM user_voiceprints WHERE user_id=?", userID).Scan(&raw, &v.Enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return Voiceprint{}, false, nil
	}
	if err != nil {
		return Voiceprint{}, false, err
	}
	// encoding/json rejects non-finite floats, but silently turns null into zero.
	if strings.Contains(raw, "null") || json.Unmarshal([]byte(raw), &v.Embedding) != nil ||
		len(v.Embedding) < 128 || len(v.Embedding) > 1024 {
		return Voiceprint{}, false, errInvalidVoiceprint
	}
	return v, true, nil
}

func (s *Store) SaveVoiceprint(ctx context.Context, userID string, embedding []float32, enabled bool) error {
	if len(embedding) < 128 || len(embedding) > 1024 {
		return errInvalidVoiceprint
	}
	raw, err := json.Marshal(embedding)
	if err != nil { // NaN or infinity. Never propagate an error containing the value.
		return errInvalidVoiceprint
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO user_voiceprints(user_id,embedding_json,enabled,updated_at)
 VALUES(?,?,?,?) ON CONFLICT(user_id) DO UPDATE SET embedding_json=excluded.embedding_json,
 enabled=excluded.enabled,updated_at=excluded.updated_at`, userID, string(raw), enabled, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (s *Store) SetVoiceprintEnabled(ctx context.Context, userID string, enabled bool) error {
	return changed(s.db.ExecContext(ctx, "UPDATE user_voiceprints SET enabled=?,updated_at=? WHERE user_id=?",
		enabled, time.Now().UTC().Format(time.RFC3339Nano), userID))
}

func (s *Store) DeleteVoiceprint(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM user_voiceprints WHERE user_id=?", userID)
	return err
}
