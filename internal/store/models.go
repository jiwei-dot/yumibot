package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/jiwei/agent-sandbox/internal/contract"
	"github.com/jiwei/agent-sandbox/internal/modelcatalog"
)

var ErrConflict = errors.New("settings revision conflict")

func (s *Store) ProviderModels(ctx context.Context, engine contract.EngineKind) (modelcatalog.ProviderModelSettings, error) {
	cfg := modelcatalog.ProviderModelSettings{HiddenModels: []string{}, CustomModels: []modelcatalog.CustomModel{}}
	var data string
	err := s.db.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE key=?", "provider_models:"+string(engine)).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(data), &cfg)
	}
	return cfg, err
}

// SaveProviderModels compares and swaps in one SQLite statement. Only a
// revision-zero request can create the row, even across database connections.
func (s *Store) SaveProviderModels(ctx context.Context, engine contract.EngineKind, cfg modelcatalog.ProviderModelSettings) (modelcatalog.ProviderCatalog, error) {
	p, err := modelcatalog.Compose(engine, nil, cfg)
	if err != nil {
		return p, err
	}
	cfg.Revision++
	p.Revision = cfg.Revision
	if cfg.HiddenModels == nil {
		cfg.HiddenModels = []string{}
	}
	if cfg.CustomModels == nil {
		cfg.CustomModels = []modelcatalog.CustomModel{}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return modelcatalog.ProviderCatalog{}, err
	}
	key := "provider_models:" + string(engine)
	if cfg.Revision == 1 {
		err = changed(s.db.ExecContext(ctx, "INSERT INTO settings(key,value_json) VALUES(?,?) ON CONFLICT(key) DO NOTHING", key, string(data)))
	} else {
		err = changed(s.db.ExecContext(ctx, `UPDATE settings SET value_json=? WHERE key=? AND json_extract(value_json,'$.revision')=?`, string(data), key, cfg.Revision-1))
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrConflict
	}
	if err != nil {
		return modelcatalog.ProviderCatalog{}, err
	}
	return p, nil
}
