package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
)

func TestLoginRequiresDatabaseBackedInitialPasswordChange(t *testing.T) {
	st, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	initialHash, err := auth.HashPassword("test-initial-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureAdminCredential(context.Background(), "admin", initialHash); err != nil {
		t.Fatal(err)
	}
	credential, err := st.AdminCredential(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	manager := auth.New("test-session-secret", "test-live-secret", credential.Username, "", false)
	manager.SetDatabaseCredential(credential.Username, credential.PasswordHash, credential.Version, credential.MustChangePassword)
	h := NewRouter(config.Config{}, st, nil, manager, nil, nil, nil, nil, nil, nil)

	login := httptest.NewRecorder()
	h.ServeHTTP(login, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(
		`{"username":"admin","password":"test-initial-password"}`)))
	if login.Code != http.StatusOK || !bytes.Contains(login.Body.Bytes(), []byte(`"must_change_password":true`)) {
		t.Fatalf("initial login failed or skipped forced password change: %d %s", login.Code, login.Body.String())
	}
	oldCookie := login.Result().Cookies()[0]
	blocked := httptest.NewRecorder()
	protectedReq := httptest.NewRequest(http.MethodGet, "/api/streams", nil)
	protectedReq.AddCookie(oldCookie)
	h.ServeHTTP(blocked, protectedReq)
	if blocked.Code != http.StatusForbidden {
		t.Fatalf("initial session reached protected app route: %d", blocked.Code)
	}
	wrong := httptest.NewRecorder()
	wrongReq := httptest.NewRequest(http.MethodPut, "/api/auth/password", bytes.NewBufferString(
		`{"current_password":"test-wrong","new_password":"test-better-password-123"}`))
	wrongReq.AddCookie(oldCookie)
	h.ServeHTTP(wrong, wrongReq)
	if wrong.Code != http.StatusUnauthorized {
		t.Fatalf("wrong current password accepted: %d", wrong.Code)
	}
	changed := httptest.NewRecorder()
	changeReq := httptest.NewRequest(http.MethodPut, "/api/auth/password", bytes.NewBufferString(
		`{"current_password":"test-initial-password","new_password":"test-better-password-123"}`))
	changeReq.AddCookie(oldCookie)
	h.ServeHTTP(changed, changeReq)
	if changed.Code != http.StatusOK || !bytes.Contains(changed.Body.Bytes(), []byte(`"must_change_password":false`)) {
		t.Fatalf("password change failed: %d %s", changed.Code, changed.Body.String())
	}
	newCookie := changed.Result().Cookies()[0]
	credential, err = st.AdminCredential(context.Background())
	if err != nil || auth.VerifyPassword(credential.PasswordHash, "test-better-password-123") == false || credential.MustChangePassword {
		t.Fatalf("updated password was not stored as the active database credential: %+v, %v", credential, err)
	}
	oldSession := httptest.NewRecorder()
	oldReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	oldReq.AddCookie(oldCookie)
	h.ServeHTTP(oldSession, oldReq)
	if bytes.Contains(oldSession.Body.Bytes(), []byte(`"authenticated":true`)) {
		t.Fatal("password change did not invalidate the previous session")
	}
	newSession := httptest.NewRecorder()
	newReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	newReq.AddCookie(newCookie)
	h.ServeHTTP(newSession, newReq)
	if newSession.Code != http.StatusOK || !bytes.Contains(newSession.Body.Bytes(), []byte(`"authenticated":true`)) {
		t.Fatalf("new session was not preserved: %d %s", newSession.Code, newSession.Body.String())
	}
	oldPassword := httptest.NewRecorder()
	h.ServeHTTP(oldPassword, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(
		`{"username":"admin","password":"test-initial-password"}`)))
	if oldPassword.Code != http.StatusUnauthorized {
		t.Fatalf("old password remained valid: %d", oldPassword.Code)
	}
	newPassword := httptest.NewRecorder()
	h.ServeHTTP(newPassword, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(
		`{"username":"admin","password":"test-better-password-123"}`)))
	if newPassword.Code != http.StatusOK || bytes.Contains(newPassword.Body.Bytes(), []byte(`"must_change_password":true`)) {
		t.Fatalf("new password login failed: %d %s", newPassword.Code, newPassword.Body.String())
	}
}
