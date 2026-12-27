package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

type User struct {
	Status           contract.UserStatus `json:"status"`
	ID               string              `json:"id"`
	Email            string              `json:"email"`
	Username         string              `json:"username"`
	Role             string              `json:"role"`
	CreatedAt        time.Time           `json:"created_at"`
	HasQuotaOverride bool                `json:"has_quota_override"`
}

var ErrDuplicateUser = errors.New("email or username already registered")

const hasUsersSQL = "SELECT EXISTS(SELECT 1 FROM users)"

func (s *Store) HasUsers(ctx context.Context) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, hasUsersSQL).Scan(&exists)
	return exists, err
}

func (s *Store) CreateUser(ctx context.Context, email, username string, passwordHash []byte) (User, error) {
	return s.CreateUserWithInvite(ctx, email, username, passwordHash, "")
}

// Serialize bootstrap with invite redemption and roll back the claim on duplicate identities.
func (s *Store) CreateUserWithInvite(ctx context.Context, email, username string, passwordHash []byte, inviteCode string) (User, error) {
	u := User{Status: contract.UserActive, ID: uuid.NewString(), Email: email, Username: username}
	err := s.write(ctx, func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, hasUsersSQL).Scan(&exists); err != nil {
			return err
		}
		u.CreatedAt = time.Now().UTC()
		var preset contract.QuotaPreset
		role := "admin"
		if exists {
			role = "user"
			code := strings.TrimSpace(inviteCode)
			if code == "" {
				return ErrInvalidInvite
			}
			hash := sha256.Sum256([]byte(code))
			err := tx.QueryRowContext(ctx, `UPDATE invites SET used_count=used_count+1
 WHERE code_hash=? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>?) AND used_count<max_uses RETURNING quota_preset`, hash[:], u.CreatedAt).Scan(&preset)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrInvalidInvite
			}
			if err != nil {
				return err
			}
		}
		err := tx.QueryRowContext(ctx, `INSERT INTO users(id,email,username,password_hash,role,created_at)
 VALUES(?,?,?,?,?,?) ON CONFLICT DO NOTHING RETURNING role`, u.ID, email, username, passwordHash, role, u.CreatedAt).Scan(&u.Role)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDuplicateUser
		}
		if err != nil || preset == "" {
			return err
		}
		q, ok := contract.PresetQuota(preset)
		if !ok {
			return ErrInvalidInvite
		}
		u.HasQuotaOverride = true
		return saveQuota(ctx, tx, u.ID, q)
	})
	if err != nil {
		return User{}, err
	}
	return u, nil
}

func (s *Store) SetUserStatus(ctx context.Context, id string, status contract.UserStatus) error {
	if status != contract.UserActive && status != contract.UserDisabled {
		return contract.ErrInvalidQuota
	}
	return changed(s.db.ExecContext(ctx, "UPDATE users SET status=? WHERE id=?", status, id))
}

func (s *Store) DeleteUserSessions(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE user_id=?", id)
	return err
}

// An explicit all-zero quota still has an override row.
const userColumns = "u.id,u.email,u.username,u.role,u.created_at,u.status,q.user_id IS NOT NULL"
const usersWithQuota = " FROM users u LEFT JOIN user_quotas q ON q.user_id=u.id"

func (s *Store) User(ctx context.Context, id string) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx, "SELECT "+userColumns+usersWithQuota+" WHERE u.id=?", id).
		Scan(&u.ID, &u.Email, &u.Username, &u.Role, &u.CreatedAt, &u.Status, &u.HasQuotaOverride)
	return u, err
}

func (s *Store) Credentials(ctx context.Context, email string) (User, []byte, error) {
	var u User
	var hash []byte
	err := s.db.QueryRowContext(ctx, "SELECT "+userColumns+",u.password_hash"+usersWithQuota+" WHERE u.email=?", email).
		Scan(&u.ID, &u.Email, &u.Username, &u.Role, &u.CreatedAt, &u.Status, &u.HasQuotaOverride, &hash)
	return u, hash, err
}

func (s *Store) ChangePassword(ctx context.Context, userID string, hash []byte) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := changed(tx.ExecContext(ctx, "UPDATE users SET password_hash=? WHERE id=?", hash, userID)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id=?", userID)
		return err
	})
}

func (s *Store) DeleteUser(ctx context.Context, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := changed(tx.ExecContext(ctx, "DELETE FROM users WHERE id=?", id)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM user_quotas WHERE user_id=?", id)
		return err
	})
}

func (s *Store) CreateSession(ctx context.Context, userID, token string, expires time.Time) error {
	if token == "" {
		return errors.New("empty session token")
	}
	hash := sha256.Sum256([]byte(token))
	now := time.Now().UTC()
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at<=?", now); err != nil {
			return err
		}
		return changed(tx.ExecContext(ctx, `INSERT INTO sessions(token_hash,user_id,expires_at,created_at)
 SELECT ?,id,?,? FROM users WHERE id=? AND status='active'`, hash[:], expires.UTC(), now, userID))
	})
}

func (s *Store) SessionUser(ctx context.Context, token string) (User, error) {
	hash := sha256.Sum256([]byte(token))
	var u User
	err := s.db.QueryRowContext(ctx, "SELECT "+userColumns+usersWithQuota+`
 JOIN sessions s ON s.user_id=u.id WHERE s.token_hash=? AND s.expires_at>?`, hash[:], time.Now().UTC()).
		Scan(&u.ID, &u.Email, &u.Username, &u.Role, &u.CreatedAt, &u.Status, &u.HasQuotaOverride)
	return u, err
}

func (s *Store) DeleteSession(ctx context.Context, token string) error {
	hash := sha256.Sum256([]byte(token))
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash=?", hash[:])
	return err
}

type Settings struct {
	Policy        contract.ProductPolicy `json:"policy"`
	AllowedModels []string               `json:"allowed_models"`
}

func (s *Store) Settings(ctx context.Context) (Settings, error) {
	var p, m string
	var out Settings
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT value_json FROM settings WHERE key='policy'),'{}'),
 COALESCE((SELECT value_json FROM settings WHERE key='allowed_models'),'[]')`).Scan(&p, &m)
	if err == nil {
		err = json.Unmarshal([]byte(p), &out.Policy)
	}
	if err == nil {
		err = json.Unmarshal([]byte(m), &out.AllowedModels)
	}
	return out, err
}

func (s *Store) SaveSettings(ctx context.Context, in Settings) error {
	p, err := json.Marshal(in.Policy)
	if err != nil {
		return err
	}
	// Policy-only updates leave the compatibility list untouched.
	if in.AllowedModels == nil {
		_, err = s.db.ExecContext(ctx, `INSERT INTO settings(key,value_json) VALUES('policy',?)
 ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json`, string(p))
		return err
	}
	m, err := json.Marshal(in.AllowedModels)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO settings(key,value_json) VALUES('policy',?),('allowed_models',?)
 ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json`, string(p), string(m))
	return err
}

func (s *Store) SaveQuota(ctx context.Context, id string, q contract.UserQuota) error {
	return s.write(ctx, func(tx *sql.Tx) error { return saveQuota(ctx, tx, id, q) })
}

func saveQuota(ctx context.Context, tx *sql.Tx, id string, q contract.UserQuota) error {
	if err := contract.ValidateQuota(q); err != nil {
		return err
	}
	b, err := json.Marshal(q)
	if err != nil {
		return err
	}
	return changed(tx.ExecContext(ctx, `INSERT INTO user_quotas(user_id,daily_api_micros,root_turn_api_micros,requests_per_minute,policy_json)
 SELECT id,?,?,?,? FROM users WHERE id=? ON CONFLICT(user_id) DO UPDATE SET
 daily_api_micros=excluded.daily_api_micros,root_turn_api_micros=excluded.root_turn_api_micros,
 requests_per_minute=excluded.requests_per_minute,policy_json=excluded.policy_json`,
		q.DailyAPIMicros, q.RootTurnAPIMicros, q.RequestsPerMinute, string(b), id))
}

func (s *Store) SaveDefaultQuota(ctx context.Context, q contract.UserQuota) error {
	if err := contract.ValidateQuota(q); err != nil {
		return err
	}
	b, err := json.Marshal(q)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO settings(key,value_json) VALUES('default_quota',?)
 ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json`, string(b))
	return err
}

func (s *Store) DefaultQuota(ctx context.Context) (contract.UserQuota, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key='default_quota'`).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		q, _ := contract.PresetQuota(contract.PresetInvited)
		return q, nil
	}
	var q contract.UserQuota
	if err == nil {
		err = json.Unmarshal([]byte(data), &q)
	}
	return q, err
}

func (s *Store) ResetQuota(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM user_quotas WHERE user_id=?", id)
	return err
}

type UserQuota struct {
	User
	Quota contract.UserQuota `json:"quota"`
}

func (s *Store) Users(ctx context.Context) ([]UserQuota, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+userColumns+",COALESCE(q.policy_json,'{}')"+usersWithQuota+" ORDER BY u.rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UserQuota{}
	for rows.Next() {
		var u UserQuota
		var quota string
		if err = rows.Scan(&u.ID, &u.Email, &u.Username, &u.Role, &u.CreatedAt, &u.Status, &u.HasQuotaOverride, &quota); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(quota), &u.Quota); err != nil {
			return nil, err
		}
		if u.HasQuotaOverride && (u.Quota.Status != "" || u.Status == contract.UserDisabled) {
			u.Quota.Status = u.Status
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// RenewSession extends only a still-valid session belonging to this user.
func (s *Store) RenewSession(ctx context.Context, userID, token string, expires time.Time) error {
	hash := sha256.Sum256([]byte(token))
	return changed(s.db.ExecContext(ctx, `UPDATE sessions SET expires_at=? WHERE user_id=? AND token_hash=? AND expires_at>?`,
		expires.UTC(), userID, hash[:], time.Now().UTC()))
}

func (s *Store) Quota(ctx context.Context, userID string) (contract.UserQuota, error) {
	var q contract.UserQuota
	var data string
	err := s.db.QueryRowContext(ctx, "SELECT COALESCE(q.policy_json,'{}')"+usersWithQuota+" WHERE u.id=?", userID).Scan(&data)
	if err == nil {
		err = json.Unmarshal([]byte(data), &q)
	}
	return q, err
}

// InheritedQuota is the policy that applies after deleting an override.
func (s *Store) InheritedQuota(ctx context.Context, u User) (contract.UserQuota, error) {
	var q contract.UserQuota
	var err error
	if u.Role == "admin" {
		q, _ = contract.PresetQuota(contract.PresetAdmin)
	} else {
		q, err = s.DefaultQuota(ctx)
	}
	q.Status = u.Status
	return q, err
}

func (s *Store) EffectiveQuota(ctx context.Context, id string) (contract.UserQuota, error) {
	var u User
	var data sql.NullString
	err := s.db.QueryRowContext(ctx, "SELECT u.role,u.status,q.policy_json"+usersWithQuota+" WHERE u.id=?", id).Scan(&u.Role, &u.Status, &data)
	if err != nil {
		return contract.UserQuota{}, err
	}
	if !data.Valid {
		return s.InheritedQuota(ctx, u)
	}
	var q contract.UserQuota
	err = json.Unmarshal([]byte(data.String), &q)
	q.Status = u.Status
	return q, err
}
