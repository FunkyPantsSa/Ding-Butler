package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSessionExpiryRevocationAndTampering(t *testing.T) {
	m := New("test-session-secret", "test-live-secret", "admin", "test-password", false)
	w := httptest.NewRecorder()
	session, err := m.IssueSession(w, nil, "admin")
	if err != nil || session.ExpiresAt-session.CreatedAt != 30*time.Minute.Milliseconds() {
		t.Fatalf("default timeout = %+v, %v", session, err)
	}
	cookie := w.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatal("session cookie must be HttpOnly and SameSite=Lax")
	}
	r := httptest.NewRequest("GET", "/api/streams", nil)
	r.AddCookie(cookie)
	if _, ok := m.VerifyRequest(r); !ok {
		t.Fatal("issued session rejected")
	}
	tampered := httptest.NewRequest("GET", "/", nil)
	copyCookie := *cookie
	copyCookie.Value = strings.Replace(cookie.Value, "v2.", "v2.0", 1)
	tampered.AddCookie(&copyCookie)
	if _, ok := m.VerifyRequest(tampered); ok {
		t.Fatal("tampered cookie accepted")
	}
	if err := m.RevokeSession(r); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.VerifyRequest(r); ok {
		t.Fatal("copied cookie survived logout")
	}

	w = httptest.NewRecorder()
	_, _ = m.IssueSession(w, nil, "admin")
	r = httptest.NewRequest("GET", "/", nil)
	r.AddCookie(w.Result().Cookies()[0])
	key := m.requestSessionKey(r)
	expired := m.sessions[key]
	expired.ExpiresAt = time.Now().Add(-time.Second).UnixMilli()
	m.sessions[key] = expired
	if _, ok := m.VerifyRequest(r); ok {
		t.Fatal("expired server session accepted")
	}
}

func TestSessionTimeoutBoundAndSecureCookies(t *testing.T) {
	m := New("test-session", "test-live", "admin", "test-password", false)
	for _, minutes := range []int{-1, 0, 1441, 1 << 30} {
		if m.SetSessionTimeout(minutes) == nil {
			t.Fatalf("accepted invalid timeout %d", minutes)
		}
	}
	if err := m.SetSessionTimeout(1440); err != nil {
		t.Fatal(err)
	}
	for _, explicit := range []bool{false, true} {
		m.ConfigureCookieSecurity(explicit)
		r := httptest.NewRequest("POST", "https://example.test/api/auth/login", nil)
		w := httptest.NewRecorder()
		s, err := m.IssueSession(w, r, "admin")
		if err != nil || s.ExpiresAt-s.CreatedAt != 24*time.Hour.Milliseconds() {
			t.Fatalf("maximum timeout: %+v %v", s, err)
		}
		if !w.Result().Cookies()[0].Secure {
			t.Fatal("HTTPS cookie is not Secure")
		}
		w = httptest.NewRecorder()
		m.ClearSessionCookieForRequest(w, r)
		if !w.Result().Cookies()[0].Secure {
			t.Fatal("HTTPS deletion cookie is not Secure")
		}
	}
	legacy := httptest.NewRequest("GET", "/", nil)
	legacy.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "admin.9999999999.1.test-signature"})
	if _, ok := m.VerifyRequest(legacy); ok {
		t.Fatal("legacy unrevocable session accepted")
	}
}
