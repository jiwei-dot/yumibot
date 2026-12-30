package store

import (
	"database/sql"
	"encoding/json"

	"github.com/jiwei-dot/yumibot/internal/contract"
)

func (s *Store) PutRealtime(v contract.RealtimeSettings) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	enc := s.box.Seal(nil, nil, data, []byte("gateway realtime"))
	_, err = s.db.Exec(`INSERT INTO gateway_settings VALUES('realtime',?)
 ON CONFLICT(name) DO UPDATE SET value=excluded.value`, enc)
	return err
}

func (s *Store) Realtime() (contract.RealtimeSettings, error) {
	v := contract.RealtimeSettings{RealtimeConfig: contract.DefaultRealtimeConfig()}
	var enc []byte
	err := s.db.QueryRow("SELECT value FROM gateway_settings WHERE name='realtime'").Scan(&enc)
	if err == sql.ErrNoRows {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	data, err := s.box.Open(nil, nil, enc, []byte("gateway realtime"))
	if err != nil || json.Unmarshal(data, &v) != nil {
		return contract.RealtimeSettings{}, ErrInvalid
	}
	return v, nil
}
