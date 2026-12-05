package httpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/recorder"
	"github.com/ding-butler/mi-butler/media/internal/storage"
)

func TestRecordingCleanupRoutesRequireInternalAuthentication(t *testing.T) {
	router := New(config.Config{ServiceToken: "test-internal-secret"}, nil, nil, nil, nil, nil)
	for _, path := range []string{"/recordings/cleanup/preview", "/recordings/cleanup"} {
		for _, auth := range []string{"", "Bearer wrong"} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
			req.Header.Set("Authorization", auth)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("%s auth=%q: %d", path, auth, w.Code)
			}
		}
	}
}
func TestRecordingCleanupHTTPPreviewConfirmationAndSingleUse(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	rec, err := recorder.New(filepath.Join(root, "db.sqlite"), filepath.Join(root, "segments"), filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 10, false, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	s := &Server{rec: rec}
	request := func(path, body string, handler http.HandlerFunc) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return w
	}
	for _, body := range []string{
		`{}`, `{"retain_hours":0}`, `{"retain_hours":-1}`, `{"retain_hours":87601}`, `{"retain_hours":1.5}`, `{"retain_hours":"1"}`, `{"retain_hours":null}`,
		`{"retain_hours":1,"retain_days":1}`, `{"retain_hours":1,"retain_days":null}`, `{"retain_hours":null,"retain_days":1}`,
		`{"retain_hours":1,"stream_id":"../unsafe"}`, `{"retain_hours":1,"extra":true}`, `{"retain_hours":1} {}`,
		`{"retain_days":0}`, `{"retain_days":3651}`, `{"retain_days":1.5}`, `{"retain_days":null}`, `{"retain_days":1,"stream_id":"../unsafe"}`, `{"retain_days":1,"extra":true}`, `{"retain_days":1} {}`,
	} {
		w := request("/recordings/cleanup/preview", body, s.handleRecordingCleanupPreview)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid %s: %d %s", body, w.Code, w.Body)
		}
	}
	started := time.Now()
	w := request("/recordings/cleanup/preview", `{"retain_hours":1,"stream_id":"cam1"}`, s.handleRecordingCleanupPreview)
	var preview recorder.RecordingCleanupPreview
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &preview) != nil || preview.PreviewToken == "" || preview.ExpiresAt <= time.Now().UnixMilli() || preview.RetainHours != 1 || preview.RetainDays != 0 || preview.BeforeMS < started.Add(-time.Hour).UnixMilli() || preview.BeforeMS > time.Now().Add(-time.Hour).UnixMilli() {
		t.Fatalf("preview=%d %s", w.Code, w.Body)
	}
	w = request("/recordings/cleanup", `{"preview_token":"`+preview.PreviewToken+`"}`, s.handleRecordingCleanup)
	if w.Code != http.StatusBadRequest {
		t.Fatal(w.Code, w.Body)
	}
	body := `{"preview_token":"` + preview.PreviewToken + `","confirm":true}`
	w = request("/recordings/cleanup", body, s.handleRecordingCleanup)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body)
	}
	w = request("/recordings/cleanup", body, s.handleRecordingCleanup)
	if w.Code != http.StatusConflict {
		t.Fatal(w.Code, w.Body)
	}
	if _, err := os.Stat(filepath.Join(root, "segments")); err != nil {
		t.Fatal(err)
	}
	started = time.Now()
	w = request("/recordings/cleanup/preview", `{"retain_days":1,"stream_id":"cam1"}`, s.handleRecordingCleanupPreview)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &preview) != nil || preview.RetainHours != 24 || preview.RetainDays != 1 || preview.BeforeMS < started.Add(-24*time.Hour).UnixMilli() || preview.BeforeMS > time.Now().Add(-24*time.Hour).UnixMilli() {
		t.Fatalf("legacy preview=%d %s", w.Code, w.Body)
	}
	w = request("/recordings/cleanup/preview", `{"retain_hours":87600}`, s.handleRecordingCleanupPreview)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &preview) != nil || preview.RetainHours != 87600 {
		t.Fatalf("maximum hourly preview=%d %s", w.Code, w.Body)
	}
}

type httpRecordingCleanupStorage struct {
	object    storage.RecordingObject
	removeErr error
	statErr   error
}

func (s *httpRecordingCleanupStorage) Put(string, []byte) error { return nil }
func (s *httpRecordingCleanupStorage) SignURL(string, int64) (string, int64, bool) {
	return "", 0, false
}
func (s *httpRecordingCleanupStorage) RecordingStorageID() string { return "s3:http-cleanup-test" }
func (s *httpRecordingCleanupStorage) PutRecording(context.Context, string, io.Reader, int64) (storage.RecordingObject, error) {
	return storage.RecordingObject{}, errors.New("unexpected upload")
}
func (s *httpRecordingCleanupStorage) OpenRecording(context.Context, string) (io.ReadCloser, error) {
	return nil, os.ErrNotExist
}
func (s *httpRecordingCleanupStorage) StatRecording(ctx context.Context, key string) (storage.RecordingObject, error) {
	if s.statErr != nil {
		return storage.RecordingObject{}, s.statErr
	}
	if key != s.object.Key {
		return storage.RecordingObject{}, os.ErrNotExist
	}
	return s.object, nil
}
func (s *httpRecordingCleanupStorage) RemoveRecording(ctx context.Context, expected storage.RecordingObject) error {
	if s.statErr != nil {
		return s.statErr
	}
	return s.removeErr
}
func TestRecordingCleanupHTTPRemoteFailureReportsFailureAndKeepsDatabaseAndCache(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	dbPath := filepath.Join(root, "db.sqlite")
	rec, err := recorder.New(dbPath, filepath.Join(root, "segments"), filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 10, false, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	key := "videos/recordings/" + time.UnixMilli(old-5000).In(time.FixedZone("Asia/Shanghai", 8*60*60)).Format("2006/01/02/15") + "/cam1/archived.mp4"
	remote := &httpRecordingCleanupStorage{object: storage.RecordingObject{Key: key, Size: 700, ETag: "expected", VersionID: "v1", LastModified: time.UnixMilli(old)}}
	rec.SetStorage(remote)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO segments(segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,codec,created_at) VALUES('archived','cam1','segments/cam1/archived.mp4',0,5000,?,?,'h264',?)`, old-5000, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO segment_archives(segment_id,storage_id,object_key,size_bytes,etag,version_id,archived_at) VALUES('archived',?,?,700,'expected','v1',?)`, remote.RecordingStorageID(), key, old); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(root, "segments", "cam1", "archived.mp4")
	if err := os.MkdirAll(filepath.Dir(local), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte("cache"), 0644); err != nil {
		t.Fatal(err)
	}
	router := New(config.Config{ServiceToken: "test-internal-secret"}, nil, nil, nil, rec, nil)
	request := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer test-internal-secret")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	w := request("/recordings/cleanup/preview", `{"retain_days":1,"stream_id":"cam1"}`)
	var plan recorder.RecordingCleanupPreview
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &plan) != nil || plan.CandidatesCount != 1 || plan.SizeBytes != 700 {
		t.Fatalf("preview=%d %s", w.Code, w.Body)
	}
	remote.removeErr = errors.New("private object-service credential denial")
	w = request("/recordings/cleanup", `{"preview_token":"`+plan.PreviewToken+`","confirm":true}`)
	var result recorder.RecordingCleanupResult
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.FailedCount != 1 || result.DeletedCount != 0 || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("cleanup=%d %s", w.Code, w.Body)
	}
	for _, table := range []string{"segments", "segment_archives"} {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s rows=%d %v", table, count, err)
		}
	}
	if _, err := os.Stat(local); err != nil {
		t.Fatal("failed remote cleanup removed cache", err)
	}
	remote.statErr = errors.New("private upstream failure")
	w = request("/recordings/cleanup/preview", `{"retain_days":1,"stream_id":"cam1"}`)
	var ledgerPlan recorder.RecordingCleanupPreview
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &ledgerPlan) != nil || ledgerPlan.CandidatesCount != 1 {
		t.Fatalf("ledger-only preview=%d %s", w.Code, w.Body)
	}
	remote.removeErr = nil
	w = request("/recordings/cleanup", `{"preview_token":"`+ledgerPlan.PreviewToken+`","confirm":true}`)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "private") || !strings.Contains(w.Body.String(), `"failed_count":1`) {
		t.Fatalf("execution metadata failure=%d %s", w.Code, w.Body)
	}
}
