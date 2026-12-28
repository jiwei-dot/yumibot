package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

var ErrInvalidWorkspace = errors.New("invalid workspace")

func validWorkspace(w contract.WorkspaceRef) bool {
	switch w.Kind {
	case contract.WorkspaceNone:
		return w.ID == "" && w.DeviceID == "" && w.RootID == ""
	case contract.WorkspaceCloud:
		return w.ID != "" && w.DeviceID == "" && w.RootID == ""
	case contract.WorkspaceLocal:
		return w.ID == "" && w.DeviceID != "" && strings.TrimSpace(w.RootID) != ""
	}
	return false
}

func checkWorkspace(ctx context.Context, tx *sql.Tx, user string, w contract.WorkspaceRef) error {
	var exists int
	switch w.Kind {
	case contract.WorkspaceCloud:
		return tx.QueryRowContext(ctx, "SELECT 1 FROM cloud_workspaces WHERE user_id=? AND id=?", user, w.ID).Scan(&exists)
	case contract.WorkspaceLocal:
		return tx.QueryRowContext(ctx, "SELECT 1 FROM local_devices WHERE user_id=? AND id=? AND revoked_at=0", user, w.DeviceID).Scan(&exists)
	}
	return nil
}

const cloudColumns = "id,user_id,name,dir_name,created_at,updated_at"

func scanCloud(row rowScanner) (contract.CloudWorkspace, error) {
	var w contract.CloudWorkspace
	var created, updated int64
	err := row.Scan(&w.ID, &w.UserID, &w.Name, &w.DirName, &created, &updated)
	if err != nil {
		return contract.CloudWorkspace{}, err
	}
	w.CreatedAt, w.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
	return w, nil
}

func (s *Store) ListCloudWorkspaces(ctx context.Context, user string) ([]contract.CloudWorkspace, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+cloudColumns+" FROM cloud_workspaces WHERE user_id=? ORDER BY updated_at DESC,rowid DESC", user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.CloudWorkspace{}
	for rows.Next() {
		w, err := scanCloud(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) CreateCloudWorkspace(ctx context.Context, user, name string) (contract.CloudWorkspace, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return contract.CloudWorkspace{}, ErrInvalidWorkspace
	}
	id, now := uuid.NewString(), time.Now().UnixMilli()
	return scanCloud(s.db.QueryRowContext(ctx, "INSERT INTO cloud_workspaces("+cloudColumns+") VALUES(?,?,?,?,?,?) RETURNING "+cloudColumns, id, user, name, id, now, now))
}

func (s *Store) GetCloudWorkspace(ctx context.Context, user, id string) (contract.CloudWorkspace, error) {
	return scanCloud(s.db.QueryRowContext(ctx, "SELECT "+cloudColumns+" FROM cloud_workspaces WHERE user_id=? AND id=?", user, id))
}

func (s *Store) RenameCloudWorkspace(ctx context.Context, user, id, name string) (contract.CloudWorkspace, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return contract.CloudWorkspace{}, ErrInvalidWorkspace
	}
	return scanCloud(s.db.QueryRowContext(ctx, "UPDATE cloud_workspaces SET name=?,updated_at=? WHERE user_id=? AND id=? RETURNING "+cloudColumns, name, time.Now().UnixMilli(), user, id))
}

func (s *Store) DeleteCloudWorkspace(ctx context.Context, user, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM threads t JOIN turns r ON r.thread_id=t.id
 WHERE t.user_id=? AND t.workspace_kind='cloud' AND t.workspace_id=? AND r.status IN ('pending','running'))`, user, id).Scan(&active); err != nil {
			return err
		}
		if active {
			return ErrConflict
		}
		return changed(tx.ExecContext(ctx, "DELETE FROM cloud_workspaces WHERE user_id=? AND id=?", user, id))
	})
}

func newToken() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func tokenHash(raw string) string {
	hash := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(hash[:])
}

func (s *Store) CreatePairingToken(ctx context.Context, user, name string, ttl time.Duration) (string, error) {
	raw := newToken()
	_, err := s.db.ExecContext(ctx, "INSERT INTO pairing_tokens(token_hash,user_id,device_name,expires_at) VALUES(?,?,?,?)", tokenHash(raw), user, strings.TrimSpace(name), time.Now().Add(ttl).UnixMilli())
	if err != nil {
		return "", err
	}
	return raw, nil
}

func (s *Store) ConsumePairingToken(ctx context.Context, raw, name, platform string) (contract.LocalDevice, string, error) {
	var d contract.LocalDevice
	var secret string
	err := s.write(ctx, func(tx *sql.Tx) error {
		now := time.Now().UnixMilli()
		var suggested string
		err := tx.QueryRowContext(ctx, `UPDATE pairing_tokens SET consumed_at=? WHERE token_hash=? AND consumed_at=0 AND expires_at>?
 AND user_id IN (SELECT id FROM users WHERE status='active') RETURNING user_id,device_name`, now, tokenHash(raw), now).Scan(&d.UserID, &suggested)
		if err != nil {
			return err
		}
		secret = newToken()
		d.ID, d.Name, d.Platform = uuid.NewString(), cmp.Or(strings.TrimSpace(name), suggested, "Local device"), strings.TrimSpace(platform)
		d.CreatedAt = time.UnixMilli(now).UTC()
		_, err = tx.ExecContext(ctx, "INSERT INTO local_devices(id,user_id,name,platform,token_hash,created_at) VALUES(?,?,?,?,?,?)", d.ID, d.UserID, d.Name, d.Platform, tokenHash(secret), now)
		return err
	})
	if err != nil {
		return contract.LocalDevice{}, "", err
	}
	return d, secret, nil
}

// Paired clients supply their own platform. Reserve the browser label for
// tokenless devices so a paired device stays visible when offline.
const deviceColumns = `id,user_id,name,
 CASE WHEN platform='browser' AND token_hash<>'' THEN 'cli' ELSE platform END,
 created_at,last_seen_at`

func scanDevice(row rowScanner) (contract.LocalDevice, error) {
	var d contract.LocalDevice
	var created, seen int64
	err := row.Scan(&d.ID, &d.UserID, &d.Name, &d.Platform, &created, &seen)
	if err != nil {
		return contract.LocalDevice{}, err
	}
	d.CreatedAt = time.UnixMilli(created).UTC()
	if seen != 0 {
		d.LastSeenAt = time.UnixMilli(seen).UTC()
	}
	return d, nil
}

var browserDeviceID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// EnsureBrowserDevice only permits reconnecting an active, tokenless browser
// owned by this user. A conflicting ID returns sql.ErrNoRows.
func (s *Store) EnsureBrowserDevice(ctx context.Context, userID, deviceID, name string) (contract.LocalDevice, error) {
	if !browserDeviceID.MatchString(deviceID) {
		return contract.LocalDevice{}, ErrInvalidWorkspace
	}
	now := time.Now().UnixMilli()
	return scanDevice(s.db.QueryRowContext(ctx, `INSERT INTO local_devices(id,user_id,name,platform,token_hash,created_at,last_seen_at)
 VALUES(?,?,?,'browser','',?,?)
 ON CONFLICT(id) DO UPDATE SET name=excluded.name,last_seen_at=excluded.last_seen_at
 WHERE user_id=excluded.user_id AND revoked_at=0 AND platform='browser' AND token_hash=''
 RETURNING `+deviceColumns, deviceID, userID, name, now, now))
}

func (s *Store) AuthenticateDevice(ctx context.Context, raw string) (contract.LocalDevice, User, error) {
	var d contract.LocalDevice
	var u User
	hash := tokenHash(raw)
	err := s.write(ctx, func(tx *sql.Tx) error {
		var stored string
		err := tx.QueryRowContext(ctx, "SELECT "+userColumns+",d.token_hash"+usersWithQuota+`
 JOIN local_devices d ON d.user_id=u.id WHERE d.token_hash<>'' AND d.token_hash=? AND d.revoked_at=0 AND u.status='active'`, hash).
			Scan(&u.ID, &u.Email, &u.Username, &u.Role, &u.CreatedAt, &u.Status, &u.HasQuotaOverride, &stored)
		if err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(hash), []byte(stored)) != 1 {
			return sql.ErrNoRows
		}
		d, err = scanDevice(tx.QueryRowContext(ctx, "UPDATE local_devices SET last_seen_at=? WHERE token_hash<>'' AND token_hash=? RETURNING "+deviceColumns, time.Now().UnixMilli(), hash))
		return err
	})
	if err != nil {
		return contract.LocalDevice{}, User{}, err
	}
	return d, u, nil
}

func (s *Store) ListLocalDevices(ctx context.Context, user string) ([]contract.LocalDevice, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+deviceColumns+" FROM local_devices WHERE user_id=? AND revoked_at=0 ORDER BY created_at DESC,rowid DESC", user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.LocalDevice{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) GetLocalDevice(ctx context.Context, user, id string) (contract.LocalDevice, error) {
	return scanDevice(s.db.QueryRowContext(ctx, "SELECT "+deviceColumns+" FROM local_devices WHERE user_id=? AND id=? AND revoked_at=0", user, id))
}

func (s *Store) TouchLocalDevice(ctx context.Context, user, id string) error {
	return changed(s.db.ExecContext(ctx, "UPDATE local_devices SET last_seen_at=? WHERE user_id=? AND id=? AND revoked_at=0", time.Now().UnixMilli(), user, id))
}

func (s *Store) RevokeLocalDevice(ctx context.Context, user, id string) error {
	return changed(s.db.ExecContext(ctx, "UPDATE local_devices SET revoked_at=? WHERE user_id=? AND id=? AND revoked_at=0", time.Now().UnixMilli(), user, id))
}
