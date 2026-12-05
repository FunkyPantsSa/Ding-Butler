package auth

import (
	"net/http/httptest"
	"testing"
)

func TestSessionUsernameWithDots(t *testing.T) {
	m := New("secret", "live", "first.last@example.com", "password", false)
	w := httptest.NewRecorder()
	m.IssueSessionCookie(w, "first.last@example.com")
	r := httptest.NewRequest("GET", "/api/streams", nil)
	r.AddCookie(w.Result().Cookies()[0])
	if user, ok := m.VerifyRequest(r); !ok || user != "first.last@example.com" {
		t.Fatalf("valid session rejected: user=%q ok=%v", user, ok)
	}
}

func TestDatabasePasswordHashAndSessionVersion(t *testing.T) {
	hash, err := HashPassword("long-enough-password")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword(hash, "long-enough-password") || VerifyPassword(hash, "wrong-password") {
		t.Fatal("database password hash verification failed")
	}
	m := New("session", "live", "admin", "", false)
	m.SetDatabaseCredential("admin", hash, 1, true)
	w := httptest.NewRecorder()
	m.IssueSessionCookie(w, "admin")
	cookie := w.Result().Cookies()[0]
	r := httptest.NewRequest("GET", "/api/streams", nil)
	r.AddCookie(cookie)
	if _, ok := m.VerifyRequest(r); !ok || !m.MustChangePassword() {
		t.Fatal("initial credential session should be accepted and marked for password change")
	}
	m.SetDatabaseCredential("admin", hash, 2, false)
	if _, ok := m.VerifyRequest(r); ok {
		t.Fatal("credential version change did not invalidate the previous session")
	}
}
