package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/storage"
)

func TestStorageRoutesRequireManagementAuthentication(t *testing.T) {
	handler := New(config.Config{ServiceToken: "test-management-secret"}, nil, nil, nil, nil, nil)
	for _, path := range []string{"/storage", "/storage/objects", "/storage/cleanup/preview", "/storage/cleanup"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("%s unauthenticated=%d", path, response.Code)
		}
		req = httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer test-management-secret")
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code == http.StatusNotFound || response.Code == http.StatusUnauthorized {
			t.Fatalf("%s authenticated route=%d", path, response.Code)
		}
	}
}

func TestStorageCleanupHTTPPreviewConfirmationAndRedaction(t *testing.T) {
	root := t.TempDir()
	key := "images/events/cam/snap_old.jpg"
	name := filepath.Join(root, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-40 * 24 * time.Hour)
	if err := os.Chtimes(name, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	s := &Server{storageAdmin: storage.NewAdmin(storage.NewLocal(root, "test-signing-secret"), func(context.Context, string) (bool, error) { return false, nil })}
	request := func(method, path, body string, handler http.HandlerFunc) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	for _, body := range []string{`{"retain_days":0}`, `{"retain_days":30,"key":"../private"}`, `{"retain_days":30} {}`} {
		w := request(http.MethodPost, "/storage/cleanup/preview", body, s.handleStorageCleanupPreview)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid preview=%d %s", w.Code, w.Body)
		}
	}
	w := request(http.MethodPost, "/storage/cleanup/preview", `{"retain_days":30}`, s.handleStorageCleanupPreview)
	var preview storage.CleanupPreview
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil || w.Code != http.StatusOK || preview.CandidatesCount != 1 {
		t.Fatalf("preview=%d %s %v", w.Code, w.Body, err)
	}
	cleanupBody, _ := json.Marshal(map[string]any{"preview_token": preview.PreviewToken})
	w = request(http.MethodPost, "/storage/cleanup", string(cleanupBody), s.handleStorageCleanup)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing confirm=%d", w.Code)
	}
	confirmedBody, _ := json.Marshal(map[string]any{"preview_token": preview.PreviewToken, "confirm": true})
	w = request(http.MethodPost, "/storage/cleanup", string(confirmedBody), s.handleStorageCleanup)
	var result storage.CleanupResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusOK || result.DeletedCount != 1 {
		t.Fatalf("cleanup=%d %s %v", w.Code, w.Body, err)
	}
	w = request(http.MethodPost, "/storage/cleanup", string(confirmedBody), s.handleStorageCleanup)
	if w.Code != http.StatusConflict {
		t.Fatalf("replay=%d", w.Code)
	}
	w = request(http.MethodGet, "/storage/objects?cursor=../private", "", s.handleStorageObjects)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unsafe cursor=%d", w.Code)
	}
	w = request(http.MethodGet, "/storage", "", s.handleStorageOverview)
	if strings.Contains(w.Body.String(), root) || strings.Contains(w.Body.String(), "test-signing-secret") {
		t.Fatal("configuration leaked")
	}
}

func TestStorageObjectsHTTPDirectoryBrowsingAndValidation(t *testing.T) {
	root := t.TempDir()
	name := filepath.Join(root, "images", "events", "cam", "snap_1.jpg")
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Server{storageAdmin: storage.NewAdmin(storage.NewLocal(root, "test-secret"), func(context.Context, string) (bool, error) { return false, nil })}
	w := httptest.NewRecorder()
	s.handleStorageObjects(w, httptest.NewRequest(http.MethodGet, "/storage/objects?directory=", nil))
	var page storage.DirectoryPage
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != http.StatusOK || page.Directory != "" || len(page.Directories) != 1 || page.Directories[0].Key != "images/" || page.Directories[0].SizeBytes != 5 || len(page.Objects) != 0 {
		t.Fatalf("root browse=%d %s err=%v", w.Code, w.Body, err)
	}
	for _, path := range []string{"/storage/objects?directory=../images/", "/storage/objects?directory=private/", "/storage/objects?directory=images/&cursor=videos/", "/storage/objects?directory=images/&limit=201"} {
		w = httptest.NewRecorder()
		s.handleStorageObjects(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid path %s returned %d %s", path, w.Code, w.Body)
		}
	}
}
