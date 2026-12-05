package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/events"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
)

func securityFixture(t *testing.T) (*store.Store, http.Handler, *auth.Manager, *http.Cookie) {
	t.Helper()
	st, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	hash, _ := auth.HashPassword("test-account-password")
	if err := st.EnsureAdminCredential(context.Background(), "admin", hash); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ChangeAdminPassword(context.Background(), "admin", hash, hash); err != nil {
		t.Fatal(err)
	}
	m := auth.New("test-session-secret", "test-live-secret", "admin", "", false)
	h := NewRouter(config.Config{}, st, nil, m, nil, nil, events.NewSSEHub(), nil, nil, nil)
	w := securityRequest(h, http.MethodPost, "/api/auth/login", `{"username":"admin","password":"test-account-password"}`, nil)
	if w.Code != 200 {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}
	return st, h, m, w.Result().Cookies()[0]
}

func securityRequest(h http.Handler, method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestSecurityTimeoutPersistenceRenewalAndRevocation(t *testing.T) {
	st, h, _, original := securityFixture(t)
	get := securityRequest(h, http.MethodGet, "/api/settings/security", "", original)
	if get.Code != 200 || !bytes.Contains(get.Body.Bytes(), []byte(`"session_timeout_minutes":30`)) {
		t.Fatalf("default settings: %d %s", get.Code, get.Body.String())
	}
	for _, body := range []string{`{}`, `{"session_timeout_minutes":0}`, `{"session_timeout_minutes":1441}`, `{"session_timeout_minutes":1.5}`, `{"session_timeout_minutes":"30"}`, `{"session_timeout_minutes":30,"unknown":true}`, `{"session_timeout_minutes":30} {}`} {
		if w := securityRequest(h, http.MethodPut, "/api/settings/security", body, original); w.Code != 400 {
			t.Fatalf("invalid input %s: %d", body, w.Code)
		}
	}
	if w := securityRequest(h, http.MethodPut, "/api/settings/security", `{"session_timeout_minutes":60}`, nil); w.Code != 401 {
		t.Fatalf("unauthenticated settings write: %d", w.Code)
	}
	w := securityRequest(h, http.MethodPut, "/api/settings/security", `{"session_timeout_minutes":1440}`, original)
	if w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	var body struct {
		ExpiresAt int64 `json:"expires_at"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if delta := body.ExpiresAt - time.Now().UnixMilli(); delta < (24*time.Hour-time.Second).Milliseconds() || delta > 24*time.Hour.Milliseconds() {
		t.Fatal("setting was not enforced on session expiry")
	}
	cookie := w.Result().Cookies()[0]
	if old := securityRequest(h, http.MethodGet, "/api/settings/security", "", original); old.Code != 401 {
		t.Fatal("renewed session did not revoke old token")
	}
	// A new manager/router must consult the persistent session and settings.
	restarted := NewRouter(config.Config{}, st, nil, auth.New("test-session-secret", "test-live-secret", "admin", "", false), nil, nil, nil, nil, nil, nil)
	if w := securityRequest(restarted, http.MethodGet, "/api/settings/security", "", cookie); w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(`1440`)) {
		t.Fatalf("restart lost settings/session: %d", w.Code)
	}
	if w := securityRequest(restarted, http.MethodPost, "/api/auth/logout", `{}`, cookie); w.Code != 200 {
		t.Fatalf("logout: %d", w.Code)
	}
	if w := securityRequest(h, http.MethodGet, "/api/settings/security", "", cookie); w.Code != 401 {
		t.Fatal("copied cookie survived logout across managers")
	}
}

func TestShorterPolicyCannotReviveExpiredSessions(t *testing.T) {
	st, h, _, cookie := securityFixture(t)
	if _, err := st.DB().Exec(`UPDATE auth_sessions SET created_at = ?, expires_at = ?`, time.Now().Add(-2*time.Minute).UnixMilli(), time.Now().Add(time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSecuritySettings(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSecuritySettings(context.Background(), 1440); err != nil {
		t.Fatal(err)
	}
	if w := securityRequest(h, http.MethodGet, "/api/settings/security", "", cookie); w.Code != 401 {
		t.Fatal("lengthening policy revived an expired session")
	}
}

func TestOpenSSEStopsAfterLogout(t *testing.T) {
	_, h, _, cookie := securityFixture(t)
	server := httptest.NewServer(h)
	defer server.Close()
	request, _ := http.NewRequest("GET", server.URL+"/api/events/stream", nil)
	request.AddCookie(cookie)
	client := &http.Client{Timeout: 4 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("SSE: %d", response.StatusCode)
	}
	if w := securityRequest(h, http.MethodPost, "/api/auth/logout", "", cookie); w.Code != 200 {
		t.Fatalf("logout: %d", w.Code)
	}
	started := time.Now()
	if _, err := io.ReadAll(response.Body); err != nil {
		t.Fatalf("SSE failed to close after revocation: %v", err)
	}
	if time.Since(started) > 2500*time.Millisecond {
		t.Fatal("SSE revocation was not timely")
	}
}

func TestOptionalAuthDoesNotForceInitialPasswordChange(t *testing.T) {
	st, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	hash, _ := auth.HashPassword("test-initial-password")
	if err := st.EnsureAdminCredential(context.Background(), "admin", hash); err != nil {
		t.Fatal(err)
	}
	m := auth.New("test-session", "test-live", "admin", "", true)
	m.SetDatabaseCredential("admin", hash, 1, true)
	h := NewRouter(config.Config{AuthOptional: true}, st, nil, m, nil, nil, nil, nil, nil, nil)
	if w := securityRequest(h, http.MethodGet, "/api/settings/security", "", nil); w.Code != 200 {
		t.Fatalf("demo blocked by forced password change: %d", w.Code)
	}
	if w := securityRequest(h, http.MethodPut, "/api/auth/password", `{"current_password":"test-initial-password","new_password":"test-replacement-password"}`, nil); w.Code != 200 {
		t.Fatalf("demo password update required a session parent: %d %s", w.Code, w.Body.String())
	}
}

func TestPersistentIssuanceUsesCurrentPolicyDespiteStaleManager(t *testing.T) {
	st, _, manager, _ := securityFixture(t)
	if err := st.PutSecuritySettings(context.Background(), 1440); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetSessionTimeout(1); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	session, err := manager.IssueSession(w, httptest.NewRequest("POST", "/api/auth/login", nil), "admin")
	if err != nil || session.ExpiresAt-session.CreatedAt != 24*time.Hour.Milliseconds() {
		t.Fatalf("stale manager overrode persistent policy: %+v %v", session, err)
	}
}
