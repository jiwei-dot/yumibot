package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jiwei-dot/yumibot/internal/contract"
)

var (
	ErrInvalidInvite        = errors.New("invalid or expired invite code")
	ErrInvalidInviteOptions = errors.New("invalid invite options")
)

type Invite struct {
	QuotaPreset contract.QuotaPreset `json:"quota_preset"`
	ID          string               `json:"id"`
	CodePrefix  string               `json:"code_prefix"`
	Label       string               `json:"label"`
	MaxUses     int                  `json:"max_uses"`
	UsedCount   int                  `json:"used_count"`
	CreatedAt   time.Time            `json:"created_at"`
	ExpiresAt   *time.Time           `json:"expires_at,omitempty"`
	RevokedAt   *time.Time           `json:"revoked_at,omitempty"`
	Active      bool                 `json:"active"`
}

func (i Invite) activeAt(now time.Time) bool {
	return i.RevokedAt == nil && i.UsedCount < i.MaxUses && (i.ExpiresAt == nil || i.ExpiresAt.After(now))
}

type CreateInviteOptions struct {
	Label       string
	MaxUses     int
	ExpiresAt   *time.Time
	QuotaPreset contract.QuotaPreset `json:"quota_preset"`
}

// CreateInvite returns the plaintext code only to the caller that minted it.
func (s *Store) CreateInvite(ctx context.Context, createdBy, label string, maxUses int, expiresAt *time.Time) (Invite, string, error) {
	return s.CreateInviteWithOptions(ctx, createdBy, CreateInviteOptions{Label: label, MaxUses: maxUses, ExpiresAt: expiresAt})
}

func (s *Store) CreateInviteWithOptions(ctx context.Context, createdBy string, opts CreateInviteOptions) (Invite, string, error) {
	label, maxUses, expiresAt := opts.Label, opts.MaxUses, opts.ExpiresAt
	if opts.QuotaPreset == "" {
		opts.QuotaPreset = contract.PresetInvited
	}
	if _, ok := contract.PresetQuota(opts.QuotaPreset); !ok {
		return Invite{}, "", ErrInvalidInviteOptions
	}
	if maxUses < 1 || maxUses > 1000 || len(strings.TrimSpace(label)) > 80 || strings.IndexFunc(label, unicode.IsControl) >= 0 {
		return Invite{}, "", ErrInvalidInviteOptions
	}
	var token [18]byte
	rand.Read(token[:])
	code := "ym-" + base64.RawURLEncoding.EncodeToString(token[:])
	hash := sha256.Sum256([]byte(code))
	invite := Invite{
		ID: uuid.NewString(), CodePrefix: code[:7], Label: strings.TrimSpace(label),
		QuotaPreset: opts.QuotaPreset, MaxUses: maxUses, CreatedAt: time.Now().UTC(),
	}
	if expiresAt != nil {
		expiry := expiresAt.UTC()
		invite.ExpiresAt = &expiry
	}
	invite.Active = invite.activeAt(invite.CreatedAt)
	err := changed(s.db.ExecContext(ctx, `INSERT INTO invites(id,code_hash,code_prefix,label,max_uses,created_by,created_at,expires_at,quota_preset)
 SELECT ?,?,?,?,?,id,?,?,? FROM users WHERE id=? AND role='admin'`,
		invite.ID, hash[:], invite.CodePrefix, invite.Label, maxUses, invite.CreatedAt, invite.ExpiresAt, invite.QuotaPreset, createdBy))
	if err != nil {
		return Invite{}, "", err
	}
	return invite, code, nil
}

func (s *Store) ListInvites(ctx context.Context) ([]Invite, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,code_prefix,label,max_uses,used_count,created_at,expires_at,revoked_at,quota_preset
 FROM invites ORDER BY created_at DESC,rowid DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	invites := []Invite{}
	now := time.Now().UTC()
	for rows.Next() {
		var i Invite
		if err := rows.Scan(&i.ID, &i.CodePrefix, &i.Label, &i.MaxUses, &i.UsedCount, &i.CreatedAt, &i.ExpiresAt, &i.RevokedAt, &i.QuotaPreset); err != nil {
			return nil, err
		}
		i.Active = i.activeAt(now)
		invites = append(invites, i)
	}
	return invites, rows.Err()
}

func (s *Store) RevokeInvite(ctx context.Context, id string) error {
	return changed(s.db.ExecContext(ctx, "UPDATE invites SET revoked_at=COALESCE(revoked_at,?) WHERE id=?", time.Now().UTC(), id))
}
