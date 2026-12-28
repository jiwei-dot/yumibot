// Package auth authenticates browser requests with revocable opaque sessions.
package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/policy"
	"github.com/jiwei-dot/yumibot/internal/store"
	"golang.org/x/crypto/bcrypt"
)

const (
	cookieName = "yumibot_session"
	lifetime   = 30 * 24 * time.Hour
)

var (
	ErrUserDisabled        = policy.ErrUserDisabled
	ErrInvalidInvite       = store.ErrInvalidInvite
	ErrInvalidRegistration = errors.New("invalid registration")
	ErrInvalidEmail        = fmt.Errorf("%w: email", ErrInvalidRegistration)
	ErrInvalidUsername     = fmt.Errorf("%w: username", ErrInvalidRegistration)
	ErrInvalidPassword     = fmt.Errorf("%w: password", ErrInvalidRegistration)
	ErrUnauthorized        = errors.New("invalid credentials or session")
)

type Service struct {
	db     *store.Store
	secure bool
}

// Use secureCookies behind the HTTPS terminator even on a plaintext local hop.
func New(db *store.Store, secureCookies bool) *Service {
	return &Service{db: db, secure: secureCookies}
}

func (s *Service) HasUsers(ctx context.Context) (bool, error) {
	return s.db.HasUsers(ctx)
}

func (s *Service) Register(w http.ResponseWriter, r *http.Request, email, username, password, inviteCode string) (store.User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	username = strings.TrimSpace(username)
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || len(email) > 254 {
		return store.User{}, ErrInvalidEmail
	}
	if username == "" || len(username) > 128 || strings.IndexFunc(username, unicode.IsControl) >= 0 {
		return store.User{}, ErrInvalidUsername
	}
	if len(password) < 8 || len(password) > 72 {
		return store.User{}, ErrInvalidPassword
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return store.User{}, err
	}
	u, err := s.db.CreateUserWithInvite(r.Context(), email, username, hash, inviteCode)
	if err != nil {
		return store.User{}, err
	}
	return u, s.issue(w, r, u.ID)
}

func (s *Service) Login(w http.ResponseWriter, r *http.Request, email, password string) (store.User, error) {
	u, hash, err := s.db.Credentials(r.Context(), strings.ToLower(strings.TrimSpace(email)))
	if errors.Is(err, sql.ErrNoRows) {
		// Also perform the expensive operation for unknown identities.
		_, _ = bcrypt.GenerateFromPassword([]byte("missing user"), bcrypt.DefaultCost)
		return store.User{}, ErrUnauthorized
	}
	if err != nil {
		return store.User{}, err
	}
	if u.Status == contract.UserDisabled {
		return store.User{}, ErrUserDisabled
	}
	if len(password) > 72 || bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil {
		return store.User{}, ErrUnauthorized
	}
	return u, s.issue(w, r, u.ID)
}

func (s *Service) cookie(r *http.Request) *http.Cookie {
	return &http.Cookie{Name: cookieName, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secure || r.TLS != nil}
}

func (s *Service) issue(w http.ResponseWriter, r *http.Request, id string) error {
	c := s.cookie(r)
	c.Value = rand.Text()
	c.MaxAge = int(lifetime.Seconds())
	c.Expires = time.Now().UTC().Add(lifetime)
	if err := s.db.CreateSession(r.Context(), id, c.Value, c.Expires); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserDisabled
		}
		return err
	}
	http.SetCookie(w, c)
	return nil
}

func (s *Service) Logout(w http.ResponseWriter, r *http.Request) error {
	if old, err := r.Cookie(cookieName); err == nil {
		if err = s.db.DeleteSession(r.Context(), old.Value); err != nil {
			return err
		}
	}
	c := s.cookie(r)
	c.MaxAge = -1
	c.Expires = time.Unix(1, 0)
	http.SetCookie(w, c)
	return nil
}

func (s *Service) Authenticate(r *http.Request) (store.User, error) {
	c, err := r.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return store.User{}, ErrUnauthorized
	}
	u, err := s.db.SessionUser(r.Context(), c.Value)
	if errors.Is(err, sql.ErrNoRows) {
		return store.User{}, ErrUnauthorized
	}
	if u.Status == contract.UserDisabled {
		return store.User{}, ErrUserDisabled
	}
	return u, err
}
