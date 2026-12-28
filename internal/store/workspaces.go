package store

import (
	"context"
	"database/sql"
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

const deviceColumns = "id,user_id,name,platform,created_at,last_seen_at"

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
