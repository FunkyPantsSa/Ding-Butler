package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
)

func TestDatabaseManagementRequiresAuthenticationAndExactPreview(t *testing.T) {
	s, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	manager := auth.New("test-session", "test-live", "admin", "test-password", false)
	h := NewRouter(config.Config{}, s, nil, manager, nil, nil, nil, nil, nil, nil)
	cookieResponse := httptest.NewRecorder()
	manager.IssueSessionCookie(cookieResponse, "admin")
	cookie := cookieResponse.Result().Cookies()[0]
	request := func(method, path string, body any, authenticated bool) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(raw))
		if authenticated {
			r.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		h.ServeHTTP(response, r)
		return response
	}
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/api/database"}, {http.MethodGet, "/api/database/tables/settings"},
		{http.MethodPost, "/api/database/cleanup/preview"}, {http.MethodPost, "/api/database/cleanup"},
	} {
		if response := request(route.method, route.path, nil, false); response.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s is unprotected: %d", route.method, route.path, response.Code)
		}
	}
	for _, path := range []string{"/api/database", "/api/database/tables/settings?page=1&page_size=25"} {
		if response := request(http.MethodGet, path, nil, true); response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, response.Code, response.Body.String())
		}
	}
	for _, path := range []string{"/api/database/tables/settings?page=0", "/api/database/tables/settings?page=oops", "/api/database/tables/settings?page_size=1000"} {
		if response := request(http.MethodGet, path, nil, true); response.Code != http.StatusBadRequest {
			t.Fatalf("invalid page accepted: %s = %d", path, response.Code)
		}
	}
	for _, table := range []string{"sqlite_master", "mi_account_credentials"} {
		if response := request(http.MethodGet, "/api/database/tables/"+table, nil, true); response.Code != http.StatusNotFound {
			t.Fatalf("private table %s accepted", table)
		}
	}
	old := time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	if err := s.InsertDetectionEvent(context.Background(), store.DetectionEventRow{EventID: "old", SessionID: "s", StreamID: "cam1", Type: "PERSON", WallTimeMS: old, CreatedAt: old}); err != nil {
		t.Fatal(err)
	}
	unissued := store.CleanupRequest{Scope: "detections", RetainHours: 168, Confirm: true, BeforeMS: time.Now().Add(-168 * time.Hour).UnixMilli()}
	if response := request(http.MethodPost, "/api/database/cleanup", unissued, true); response.Code != http.StatusBadRequest {
		t.Fatal("cleanup accepted a cutoff not issued by preview")
	}
	response := request(http.MethodPost, "/api/database/cleanup/preview", store.CleanupRequest{Scope: "detections", RetainHours: 168}, true)
	if response.Code != http.StatusOK {
		t.Fatal(response.Body.String())
	}
	var preview store.CleanupPreview
	if err := json.Unmarshal(response.Body.Bytes(), &preview); err != nil || preview.Counts["detection_events"] != 1 {
		t.Fatalf("preview: %s %v", response.Body.String(), err)
	}
	if preview.RetainHours != 168 {
		t.Fatalf("preview retained %d hours, want 168", preview.RetainHours)
	}
	for _, hours := range []int{0, 87601} {
		invalid := store.CleanupRequest{Scope: "detections", RetainHours: hours}
		if response := request(http.MethodPost, "/api/database/cleanup/preview", invalid, true); response.Code != http.StatusBadRequest {
			t.Fatalf("invalid retention %d hours accepted: %d", hours, response.Code)
		}
	}
	confirm := store.CleanupRequest{Scope: preview.Scope, RetainHours: preview.RetainHours, BeforeMS: preview.BeforeMS, Confirm: true}
	changedScope := confirm
	changedScope.Scope = "history"
	if response := request(http.MethodPost, "/api/database/cleanup", changedScope, true); response.Code != http.StatusBadRequest {
		t.Fatal("preview could be reused for a broader cleanup scope")
	}
	if response := request(http.MethodPost, "/api/database/cleanup", confirm, true); response.Code != http.StatusOK {
		t.Fatalf("confirmed cleanup failed: %s", response.Body.String())
	}
	if response := request(http.MethodPost, "/api/database/cleanup", confirm, true); response.Code != http.StatusBadRequest {
		t.Fatal("a cleanup preview was replayed")
	}
	var count int64
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM detection_events`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("confirmed cleanup did not delete: count=%d err=%v", count, err)
	}
}

func TestNotificationRetentionRejectsInvalidDays(t *testing.T) {
	h, _, s, _, cleanup := setupTestRouter(t)
	defer cleanup()
	before, err := s.GetSetting(context.Background(), "notifications")
	if err != nil {
		t.Fatal(err)
	}
	for _, days := range []any{0, -1, 3651, 1.5, "7", nil} {
		raw, _ := json.Marshal(map[string]any{"retain_days": days})
		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/api/settings/notifications", bytes.NewReader(raw)))
		if response.Code != http.StatusBadRequest {
			t.Fatalf("invalid retain_days %v accepted: %d", days, response.Code)
		}
	}
	after, err := s.GetSetting(context.Background(), "notifications")
	if err != nil || before != after {
		t.Fatal("invalid retention request modified settings")
	}
}
