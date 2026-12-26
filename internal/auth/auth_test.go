package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/store"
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
	u, err := s.Register(w, r, " Alice@Example.org ", " Alice ", password)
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
	if got, err := s.Register(httptest.NewRecorder(), r, "b@example.org", "Bob", password); err != nil || got.Role != "user" {
		t.Fatal(got, err)
	}
	if _, err = s.Register(httptest.NewRecorder(), r, u.Email, "different", password); !errors.Is(err, store.ErrDuplicateUser) {
		t.Fatal(err)
	}
}

func TestInvalidRegistration(t *testing.T) {
	s := service(t)
	for _, in := range [][3]string{{"bad", "a", "longpassword"}, {"a@example.org", " ", "longpassword"}, {"a@example.org", "a", "short"}, {"a@example.org", "a", strings.Repeat("x", 73)}} {
		w := httptest.NewRecorder()
		_, err := s.Register(w, httptest.NewRequest("POST", "/", nil), in[0], in[1], in[2])
		if !errors.Is(err, ErrInvalidRegistration) || len(w.Result().Cookies()) != 0 {
			t.Fatal(err)
		}
	}
}
