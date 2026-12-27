package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type RuntimeSettings struct {
	SkillsDir        string   `json:"skills_dir"`
	MemoryMB         int      `json:"memory_mb"`
	CPUs             float64  `json:"cpus"`
	IdlePauseMinutes int      `json:"idle_pause_minutes"`
	IdleStopMinutes  int      `json:"idle_stop_minutes"`
	AutoEngineOrder  []string `json:"auto_engine_order"`
}

func DefaultRuntimeSettings() RuntimeSettings {
	return RuntimeSettings{
		MemoryMB: 4096, CPUs: 2, IdlePauseMinutes: 10, IdleStopMinutes: 60,
		AutoEngineOrder: []string{"claude", "codex", "grok", "gemini"},
	}
}

func (s *Store) RuntimeSettings(ctx context.Context) (RuntimeSettings, error) {
	out := DefaultRuntimeSettings()
	var data string
	err := s.db.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE key='runtime'").Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(data), &out)
	}
	return out, err
}

// SeedRuntimeSettings preserves an explicit empty skills directory across restarts.
func (s *Store) SeedRuntimeSettings(ctx context.Context, skillsDir string) error {
	cfg := DefaultRuntimeSettings()
	cfg.SkillsDir = skillsDir
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO settings(key,value_json) VALUES('runtime',?) ON CONFLICT DO NOTHING", string(data))
	return err
}

func (s *Store) SaveRuntimeSettings(ctx context.Context, cfg RuntimeSettings) error {
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO settings(key,value_json) VALUES('runtime',?)
 ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json`, string(data))
	return err
}
