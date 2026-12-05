package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// The first read happens after both the router middleware and handler checked
// the session. Holding it makes the logout-before-renew ordering deterministic.
type blockedSessionRequestBody struct {
	reader  io.Reader
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockedSessionRequestBody) Read(p []byte) (int, error) {
	b.once.Do(func() {
		close(b.started)
		<-b.release
	})
	return b.reader.Read(p)
}

func (*blockedSessionRequestBody) Close() error { return nil }

func TestSessionRotationCannotRenewAfterLogoutWhileReadingBody(t *testing.T) {
	st, router, _, original := securityFixture(t)
	body := &blockedSessionRequestBody{
		reader:  strings.NewReader(`{"session_timeout_minutes":1440}`),
		started: make(chan struct{}), release: make(chan struct{}),
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(body.release) }) }
	defer release()
	request := httptest.NewRequest(http.MethodPut, "/api/settings/security", nil)
	request.Body = body
	request.AddCookie(original)
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		router.ServeHTTP(response, request)
	}()
	select {
	case <-body.started:
	case <-done:
		t.Fatalf("settings request ended before reading its body: %d", response.Code)
	case <-time.After(5 * time.Second):
		t.Fatal("settings request did not reach its body reader")
	}
	logout := securityRequest(router, http.MethodPost, "/api/auth/logout", "", original)
	if logout.Code != http.StatusOK {
		t.Fatalf("concurrent logout: %d %s", logout.Code, logout.Body.String())
	}
	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("settings request did not finish after its body was released")
	}
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("logged-out request renewed its session: %d %s", response.Code, response.Body.String())
	}
	if len(response.Result().Cookies()) != 0 {
		t.Fatal("failed renewal emitted a replacement session cookie")
	}
	if _, err := st.GetSetting(context.Background(), "security"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed renewal committed the requested timeout: %v", err)
	}
	var sessions int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM auth_sessions WHERE active = 1`).Scan(&sessions); err != nil || sessions != 0 {
		t.Fatalf("logout left an active replacement session: count=%d err=%v", sessions, err)
	}
	if replay := securityRequest(router, http.MethodGet, "/api/settings/security", "", original); replay.Code != http.StatusUnauthorized {
		t.Fatalf("old cookie survived the failed renewal: %d", replay.Code)
	}
}

func TestLogoutUsingRotatedCookieRevokesReplacement(t *testing.T) {
	for _, test := range []struct {
		name, path, body string
	}{
		{"settings", "/api/settings/security", `{"session_timeout_minutes":60}`},
		{"password", "/api/auth/password", `{"current_password":"test-account-password","new_password":"test-new-account-password"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, router, _, original := securityFixture(t)
			rotated := securityRequest(router, http.MethodPut, test.path, test.body, original)
			if rotated.Code != http.StatusOK {
				t.Fatalf("rotation: %d %s", rotated.Code, rotated.Body.String())
			}
			cookies := rotated.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Value == original.Value {
				t.Fatal("rotation did not issue a distinct replacement cookie")
			}
			replacement := cookies[0]
			if current := securityRequest(router, http.MethodGet, "/api/settings/security", "", replacement); current.Code != http.StatusOK {
				t.Fatalf("replacement was not active before logout: %d", current.Code)
			}
			if old := securityRequest(router, http.MethodGet, "/api/settings/security", "", original); old.Code != http.StatusUnauthorized {
				t.Fatal("rotated parent cookie remained authenticated")
			}
			// The browser may send logout with the old cookie while the rotation's
			// Set-Cookie response is still in flight.
			if logout := securityRequest(router, http.MethodPost, "/api/auth/logout", "", original); logout.Code != http.StatusOK {
				t.Fatalf("logout with rotated cookie: %d", logout.Code)
			}
			if replay := securityRequest(router, http.MethodGet, "/api/settings/security", "", replacement); replay.Code != http.StatusUnauthorized {
				t.Fatalf("replacement survived logout with its parent cookie: %d", replay.Code)
			}
		})
	}
}

func TestLogoutUsingAncestorCookieRevokesOnlyItsSessionFamily(t *testing.T) {
	_, router, _, original := securityFixture(t)
	independentLogin := securityRequest(router, http.MethodPost, "/api/auth/login", `{"username":"admin","password":"test-account-password"}`, nil)
	if independentLogin.Code != http.StatusOK {
		t.Fatalf("independent login: %d", independentLogin.Code)
	}
	independent := independentLogin.Result().Cookies()[0]
	current := original
	for i := 0; i < 2; i++ {
		rotated := securityRequest(router, http.MethodPut, "/api/settings/security", `{"session_timeout_minutes":60}`, current)
		if rotated.Code != http.StatusOK {
			t.Fatalf("rotation %d: %d %s", i, rotated.Code, rotated.Body.String())
		}
		current = rotated.Result().Cookies()[0]
	}
	if logout := securityRequest(router, http.MethodPost, "/api/auth/logout", "", original); logout.Code != http.StatusOK {
		t.Fatalf("logout with ancestor cookie: %d", logout.Code)
	}
	if descendant := securityRequest(router, http.MethodGet, "/api/settings/security", "", current); descendant.Code != http.StatusUnauthorized {
		t.Fatal("ancestor logout did not revoke its active descendant")
	}
	if other := securityRequest(router, http.MethodGet, "/api/settings/security", "", independent); other.Code != http.StatusOK {
		t.Fatal("family logout revoked an independent login")
	}
}
