package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jiwei-dot/yumibot/internal/contract"
	"github.com/jiwei-dot/yumibot/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func service(t *testing.T) *Service {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db, true)
}

func TestSessionLifecycle(t *testing.T) {
	s := service(t)
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	w := httptest.NewRecorder()
	const password = "long enough passphrase"
	u, err := s.Register(w, r, " Alice@Example.org ", " Alice ", password, "")
	if err != nil || u.Role != "admin" || u.Email != "alice@example.org" || u.Username != "Alice" {
		t.Fatal(u, err)
	}
	_, hash, err := s.db.Credentials(t.Context(), u.Email)
	if err != nil || bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil {
		t.Fatal("bcrypt", err)
	}
	c := w.Result().Cookies()[0]
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge <= 0 || len(c.Value) < 20 || strings.Contains(c.Value, "alice") {
		t.Fatal("invalid session cookie")
	}
	if _, err = s.Authenticate(r); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	r.AddCookie(c)
	if got, err := s.Authenticate(r); err != nil || got != u {
		t.Fatal(got, err)
	}
	w = httptest.NewRecorder()
	if err = s.Logout(w, r); err != nil || w.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("logout", err)
	}
	if _, err = s.Authenticate(r); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("reused revoked cookie", err)
	}
	w = httptest.NewRecorder()
	if got, err := s.Login(w, r, "ALICE@example.org", password); err != nil || got != u || w.Result().Cookies()[0].Value == c.Value {
		t.Fatal(got, err)
	}
	for _, email := range []string{u.Email, "missing@example.org"} {
		w = httptest.NewRecorder()
		if _, err = s.Login(w, r, email, "wrong"); !errors.Is(err, ErrUnauthorized) || len(w.Result().Cookies()) > 0 {
			t.Fatal(err)
		}
	}
}

func TestInviteRegistration(t *testing.T) {
	s := service(t)
	ctx := t.Context()
	register := func(email, username, code string, want error) store.User {
		t.Helper()
		w := httptest.NewRecorder()
		u, err := s.Register(w, httptest.NewRequest("POST", "/", nil), email, username, "longpassword", code)
		if !errors.Is(err, want) || (err != nil && len(w.Result().Cookies()) != 0) {
			t.Fatalf("register %s: got %v, want %v", username, err, want)
		}
		return u
	}
	admin := register("admin@example.org", "admin", "", nil)
	if admin.Role != "admin" {
		t.Fatal(admin)
	}
	mint := func(expires *time.Time) (store.Invite, string) {
		t.Helper()
		invite, code, err := s.db.CreateInvite(ctx, admin.ID, "", 1, expires)
		if err != nil {
			t.Fatal(err)
		}
		return invite, code
	}
	past := time.Now().Add(-time.Hour)
	_, expired := mint(&past)
	invite, revoked := mint(nil)
	if err := s.db.RevokeInvite(ctx, invite.ID); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"", "   ", "wrong", expired, revoked} {
		register("bob@example.org", "bob", code, ErrInvalidInvite)
	}
	_, valid := mint(nil)
	register(admin.Email, "bob", valid, store.ErrDuplicateUser)
	register("bob@example.org", admin.Username, valid, store.ErrDuplicateUser)
	if u := register("bob@example.org", "bob", valid, nil); u.Role != "user" {
		t.Fatal(u)
	}
	register("eve@example.org", "eve", valid, ErrInvalidInvite)
}

func TestInvalidRegistration(t *testing.T) {
	s := service(t)
	cases := []struct {
		email, username, password string
		want                      error
	}{
		{"bad", "a", "longpassword", ErrInvalidEmail},
		{"a@example.org", " ", "longpassword", ErrInvalidUsername},
		{"a@example.org", "a", "short", ErrInvalidPassword},
		{"a@example.org", "a", strings.Repeat("x", 73), ErrInvalidPassword},
		{"a@example.org", "a", strings.Repeat("界", 25), ErrInvalidPassword},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		_, err := s.Register(w, httptest.NewRequest("POST", "/", nil), tc.email, tc.username, tc.password, "")
		if !errors.Is(err, ErrInvalidRegistration) || !errors.Is(err, tc.want) || len(w.Result().Cookies()) != 0 {
			t.Fatalf("got %v, want %v", err, tc.want)
		}
	}
}

func TestDisabledLoginAndExistingSession(t *testing.T) {
	s := service(t)
	r := httptest.NewRequest("POST", "/", nil)
	w := httptest.NewRecorder()
	u, err := s.Register(w, r, "user@example.org", "user", "password", "")
	if err != nil {
		t.Fatal(err)
	}
	r.AddCookie(w.Result().Cookies()[0])
	if err = s.db.SetUserStatus(t.Context(), u.ID, contract.UserDisabled); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Authenticate(r); !errors.Is(err, ErrUserDisabled) {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	if _, err = s.Login(w, r, u.Email, "password"); !errors.Is(err, ErrUserDisabled) || len(w.Result().Cookies()) != 0 {
		t.Fatal(err)
	}
	if err = s.db.DeleteUserSessions(t.Context(), u.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.db.SetUserStatus(t.Context(), u.ID, contract.UserActive); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Authenticate(r); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
}
