package store

import (
	"database/sql"
	"encoding/json"
)

type NetworkSettings struct {
	OutboundProxy string   `json:"outbound_proxy"`
	AllowedHosts  []string `json:"allowed_hosts"`
}

// Seal the entire setting because a proxy URL may include credentials.
func (s *Store) PutNetwork(v NetworkSettings) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	enc := s.box.Seal(nil, nil, data, []byte("gateway network"))
	_, err = s.db.Exec(`INSERT INTO gateway_settings VALUES('network',?)
 ON CONFLICT(name) DO UPDATE SET value=excluded.value`, enc)
	return err
}

func (s *Store) Network() (NetworkSettings, error) {
	v := NetworkSettings{AllowedHosts: []string{}}
	var enc []byte
	err := s.db.QueryRow("SELECT value FROM gateway_settings WHERE name='network'").Scan(&enc)
	if err == sql.ErrNoRows {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	data, err := s.box.Open(nil, nil, enc, []byte("gateway network"))
	if err != nil || json.Unmarshal(data, &v) != nil {
		return NetworkSettings{}, ErrInvalid
	}
	return v, nil
}
