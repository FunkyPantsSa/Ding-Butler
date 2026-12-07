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

func archiveRouteRequest(router http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-archive-management-secret")
	reply := httptest.NewRecorder()
	router.ServeHTTP(reply, req)
	return reply
}

func archiveRouteRecorder(t *testing.T) (*recorder.Recorder, *sql.DB, string) {
	return archiveRouteRecorderWithFFmpeg(t, "")
}

func archiveRouteRecorderWithFFmpeg(t *testing.T, ffmpeg string) (*recorder.Recorder, *sql.DB, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	dbPath := filepath.Join(root, "archive.sqlite")
	rec, err := recorder.New(dbPath, filepath.Join(root, "segments"), filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 120, false, ffmpeg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rec.Close() })
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return rec, db, root
}

func TestRecordingArchiveAndStatusRequireMediaManagementAuthentication(t *testing.T) {
	for _, secret := range []string{"test-archive-management-secret", ""} {
		router := New(config.Config{ServiceToken: secret}, nil, nil, nil, nil, nil)
		for _, endpoint := range []struct{ method, path string }{{http.MethodGet, "/recordings/storage"}, {http.MethodPost, "/recordings/storage/cache"}, {http.MethodGet, "/recordings/processing"}, {http.MethodPost, "/recordings/processing"}, {http.MethodPost, "/recordings/archive"}, {http.MethodPost, "/recordings/exports"}} {
			for _, auth := range []string{"", "Bearer wrong"} {
				req := httptest.NewRequest(endpoint.method, endpoint.path, strings.NewReader(`{}`))
				req.Header.Set("Authorization", auth)
				reply := httptest.NewRecorder()
				router.ServeHTTP(reply, req)
				if reply.Code != http.StatusUnauthorized {
					t.Fatalf("%s secretConfigured=%v auth=%q returned %d", endpoint.path, secret != "", auth, reply.Code)
				}
			}
		}
	}
}

func TestRecordingProcessingRouteSavesSettingsAndReportsDiagnostics(t *testing.T) {
	rec, _, _ := archiveRouteRecorder(t)
	router := New(config.Config{ServiceToken: "test-archive-management-secret"}, nil, nil, nil, rec, nil)
	path := "/recordings/processing"
	bad := archiveRouteRequest(router, http.MethodPost, path, `{"segment_seconds":0,"video_mode":"original"}`)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid processing settings accepted: %d", bad.Code)
	}
	saved := archiveRouteRequest(router, http.MethodPost, path, `{"segment_seconds":60,"video_mode":"h264"}`)
	if saved.Code != http.StatusOK {
		t.Fatalf("save processing settings: %d %s", saved.Code, saved.Body.String())
	}
	reply := archiveRouteRequest(router, http.MethodGet, path, "")
	var status struct {
		Settings      recorder.RecordingProcessing     `json:"settings"`
		Workers       []recorder.RecordingWorkerStatus `json:"workers"`
		PreviewFrames map[string]uint64                `json:"preview_frames"`
	}
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &status) != nil ||
		status.Settings.VideoMode != "h264" || status.Settings.SegmentSeconds != 60 || status.Workers == nil || len(status.PreviewFrames) != 4 {
		t.Fatalf("processing status: %d %s", reply.Code, reply.Body.String())
	}
}

func TestRecordingCacheSettingsValidateAndUpdateStorageStatus(t *testing.T) {
	rec, _, _ := archiveRouteRecorder(t)
	router := New(config.Config{ServiceToken: "test-archive-management-secret"}, nil, nil, nil, rec, nil)
	path := "/recordings/storage/cache"
	for _, body := range []string{`{}`, `null`, `{"local_cache_minutes":9}`, `{"local_cache_minutes":525601}`, `{"local_cache_minutes":30.5}`, `{"local_cache_minutes":"30"}`, `{"local_cache_minutes":30,"unknown":0}`} {
		reply := archiveRouteRequest(router, http.MethodPost, path, body)
		if reply.Code != http.StatusBadRequest {
			t.Fatalf("accepted invalid setting %s: %d", body, reply.Code)
		}
	}
	reply := archiveRouteRequest(router, http.MethodPost, path, `{"local_cache_minutes":30}`)
	var policy recorder.RecordingCachePolicy
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &policy) != nil || policy.LocalCacheMinutes != 30 || policy.ManagedByUnified {
		t.Fatalf("cache save response %d %s", reply.Code, reply.Body.String())
	}
	reply = archiveRouteRequest(router, http.MethodGet, "/recordings/storage", "")
	var status recorder.RecordingStorageStatus
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &status) != nil || status.LocalCacheMinutes != 30 {
		t.Fatalf("storage status did not use saved minutes: %d %s", reply.Code, reply.Body.String())
	}
}

func TestRecordingArchiveAndStatusValidateMethodBodyAndLocalMode(t *testing.T) {
	rec, db, root := archiveRouteRecorder(t)
	name := seedArchiveRouteRecording(t, db, root)
	router := New(config.Config{ServiceToken: "test-archive-management-secret"}, nil, nil, nil, rec, nil)
	for _, endpoint := range []struct{ method, path, allow string }{{http.MethodPost, "/recordings/storage", http.MethodGet}, {http.MethodGet, "/recordings/archive", http.MethodPost}, {http.MethodDelete, "/recordings/archive", http.MethodPost}, {http.MethodGet, "/recordings/exports", http.MethodPost}} {
		reply := archiveRouteRequest(router, endpoint.method, endpoint.path, `{}`)
		if reply.Code != http.StatusMethodNotAllowed || reply.Header().Get("Allow") != endpoint.allow {
			t.Fatalf("wrong method: %s %s=%d allow=%q", endpoint.method, endpoint.path, reply.Code, reply.Header().Get("Allow"))
		}
	}
	for _, body := range []string{"", `null`, `[]`, `false`, `"object"`, `{`, `{} {}`, `{"unexpected":true}`, `{"padding":"` + strings.Repeat("x", 4096) + `"}`} {
		reply := archiveRouteRequest(router, http.MethodPost, "/recordings/archive", body)
		if reply.Code != http.StatusBadRequest {
			t.Fatalf("invalid archive body %q returned %d: %s", body[:min(len(body), 60)], reply.Code, reply.Body.String())
		}
	}
	reply := archiveRouteRequest(router, http.MethodPost, "/recordings/archive", `{}`)
	if reply.Code != http.StatusConflict {
		t.Fatalf("unconfigured object archive must be 409: %d %s", reply.Code, reply.Body.String())
	}
	reply = archiveRouteRequest(router, http.MethodGet, "/recordings/storage", "")
	var status recorder.RecordingStorageStatus
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &status) != nil || status.StorageMode != "local" || status.LocalCacheMinutes != 120 || status.ArchivedCount != 0 || status.PendingCount != 1 || status.ArchivedBytes != 0 {
		t.Fatalf("local status must remain local: %d %s", reply.Code, reply.Body.String())
	}
	if _, err := os.Stat(name); err != nil {
		t.Fatalf("local-only archive request changed a legacy recording: %v", err)
	}
	if reply.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("recording storage status can be cached")
	}
}

type archiveRouteStorage struct {
	entered chan struct{}
	release chan struct{}
	fail    bool
}

func (s *archiveRouteStorage) Put(string, []byte) error { return errors.New("unexpected media write") }
func (s *archiveRouteStorage) SignURL(key string, _ int64) (string, int64, bool) {
	return "https://objects.invalid/" + key, time.Now().Add(time.Hour).UnixMilli(), true
}
func (s *archiveRouteStorage) RecordingStorageID() string { return "s3:archive-route-test" }
func (s *archiveRouteStorage) PutRecording(ctx context.Context, key string, source io.Reader, size int64) (storage.RecordingObject, error) {
	if s.entered != nil {
		close(s.entered)
		select {
		case <-s.release:
		case <-ctx.Done():
			return storage.RecordingObject{}, ctx.Err()
		}
	}
	if s.fail {
		return storage.RecordingObject{}, errors.New("private-storage-token/private-endpoint")
	}
	read, err := io.Copy(io.Discard, source)
	if err != nil || read != size {
		return storage.RecordingObject{}, errors.New("incomplete recording")
	}
	return storage.RecordingObject{Key: key, Size: size, ETag: "test-etag", LastModified: time.Now()}, nil
}
func (s *archiveRouteStorage) StatRecording(context.Context, string) (storage.RecordingObject, error) {
	return storage.RecordingObject{}, os.ErrNotExist
}
func (s *archiveRouteStorage) OpenRecording(context.Context, string) (io.ReadCloser, error) {
	return nil, os.ErrNotExist
}
func (s *archiveRouteStorage) RemoveRecording(context.Context, storage.RecordingObject) error {
	return errors.New("unexpected object deletion")
}

func seedArchiveRouteRecording(t *testing.T, db *sql.DB, root string) string {
	t.Helper()
	name := filepath.Join(root, "segments", "cam1", "recording.mp4")
	if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("closed-recording"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO segments(segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,codec,created_at)
		VALUES ('video','cam1','segments/cam1/recording.mp4',0,5000,1000,6000,'h264',6000)`); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestRecordingExportHTTPUploadsAndReturnsDownloadMetadata(t *testing.T) {
	ffmpeg := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(ffmpeg, []byte("#!/bin/sh\nif [ \"$1\" = \"-hide_banner\" ] && [ \"$2\" = \"-encoders\" ]; then exit 0; fi\nfor arg in \"$@\"; do output=\"$arg\"; done\nprintf 'export video' > \"$output\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rec, db, root := archiveRouteRecorderWithFFmpeg(t, ffmpeg)
	seedArchiveRouteRecording(t, db, root)
	rec.SetStorage(&archiveRouteStorage{})
	router := New(config.Config{ServiceToken: "test-archive-management-secret"}, nil, nil, nil, rec, nil)
	reply := archiveRouteRequest(router, http.MethodPost, "/recordings/exports", `{"stream_id":"cam1","start_wall_ms":1000,"end_wall_ms":6000}`)
	var result recorder.RecordingExport
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &result) != nil || result.StreamID != "cam1" || result.SizeBytes != int64(len("export video")) || !strings.HasPrefix(result.DownloadURL, "https://objects.invalid/videos/exports/") {
		t.Fatalf("export failed: %d %s", reply.Code, reply.Body.String())
	}
}

func TestRecordingExportHTTPRejectsUnavailableAndInvalidRanges(t *testing.T) {
	rec, _, _ := archiveRouteRecorder(t)
	router := New(config.Config{ServiceToken: "test-archive-management-secret"}, nil, nil, nil, rec, nil)
	bad := archiveRouteRequest(router, http.MethodPost, "/recordings/exports", `{"stream_id":"../private","start_wall_ms":1000,"end_wall_ms":6000}`)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid camera accepted: %d %s", bad.Code, bad.Body.String())
	}
	unavailable := archiveRouteRequest(router, http.MethodPost, "/recordings/exports", `{"stream_id":"cam1","start_wall_ms":1000,"end_wall_ms":6000}`)
	if unavailable.Code != http.StatusConflict {
		t.Fatalf("local-only mode should explain required services: %d %s", unavailable.Code, unavailable.Body.String())
	}
	invalidJSON := archiveRouteRequest(router, http.MethodPost, "/recordings/exports", `{"stream_id":"cam1","start_wall_ms":1000,"end_wall_ms":6000,"key":"secrets"}`)
	if invalidJSON.Code != http.StatusBadRequest {
		t.Fatalf("unknown request property accepted: %d", invalidJSON.Code)
	}
}

func TestRecordingArchiveHTTPReportsSuccessAndConcurrentBatchConflict(t *testing.T) {
	rec, db, root := archiveRouteRecorder(t)
	seedArchiveRouteRecording(t, db, root)
	remote := &archiveRouteStorage{entered: make(chan struct{}), release: make(chan struct{})}
	rec.SetStorage(remote)
	router := New(config.Config{ServiceToken: "test-archive-management-secret"}, nil, nil, nil, rec, nil)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- archiveRouteRequest(router, http.MethodPost, "/recordings/archive", `{}`) }()
	select {
	case <-remote.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("upload did not start")
	}
	reply := archiveRouteRequest(router, http.MethodPost, "/recordings/archive", `{}`)
	if reply.Code != http.StatusConflict {
		close(remote.release)
		t.Fatalf("duplicate archive=%d %s", reply.Code, reply.Body.String())
	}
	close(remote.release)
	select {
	case reply = <-done:
		var result recorder.RecordingArchiveResult
		if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &result) != nil || result.UploadedCount != 1 || result.FailedCount != 0 || result.PendingCount != 0 {
			t.Fatalf("batch result=%d %s", reply.Code, reply.Body.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("archive did not finish")
	}
	reply = archiveRouteRequest(router, http.MethodGet, "/recordings/storage", "")
	var status recorder.RecordingStorageStatus
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &status) != nil || status.StorageMode != "s3" || status.ArchivedCount != 1 || status.PendingCount != 0 || status.ArchivedBytes != int64(len("closed-recording")) {
		t.Fatalf("archived status=%d %s", reply.Code, reply.Body.String())
	}
}

func TestRecordingArchiveHTTPReportsUploadFailureWithoutLeakingStorageErrorsOrRemovingLocalFile(t *testing.T) {
	rec, db, root := archiveRouteRecorder(t)
	name := seedArchiveRouteRecording(t, db, root)
	rec.SetStorage(&archiveRouteStorage{fail: true})
	router := New(config.Config{ServiceToken: "test-archive-management-secret"}, nil, nil, nil, rec, nil)
	reply := archiveRouteRequest(router, http.MethodPost, "/recordings/archive", `{}`)
	var result recorder.RecordingArchiveResult
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &result) != nil || result.UploadedCount != 0 || result.FailedCount != 1 || result.PendingCount != 1 || !result.Partial {
		t.Fatalf("failed batch=%d %s", reply.Code, reply.Body.String())
	}
	if _, err := os.Stat(name); err != nil {
		t.Fatalf("failed upload removed local recording: %v", err)
	}
	reply = archiveRouteRequest(router, http.MethodGet, "/recordings/storage", "")
	var status recorder.RecordingStorageStatus
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &status) != nil || status.PendingCount != 1 || status.LastUploadError == "" || strings.Contains(reply.Body.String(), "private-") || strings.Contains(reply.Body.String(), root) {
		t.Fatalf("failed storage status=%d %s", reply.Code, reply.Body.String())
	}
}

func TestRecordingArchiveAndStatusReturnUnavailableForMissingOrClosedRecorder(t *testing.T) {
	rec, _, _ := archiveRouteRecorder(t)
	rec.SetStorage(&archiveRouteStorage{})
	rec.Close()
	for _, current := range []*recorder.Recorder{nil, rec} {
		router := New(config.Config{ServiceToken: "test-archive-management-secret"}, nil, nil, nil, current, nil)
		for _, endpoint := range []struct{ method, path, body string }{{http.MethodGet, "/recordings/storage", ""}, {http.MethodPost, "/recordings/archive", `{}`}} {
			reply := archiveRouteRequest(router, endpoint.method, endpoint.path, endpoint.body)
			if reply.Code != http.StatusServiceUnavailable || strings.Contains(reply.Body.String(), "sql:") {
				t.Fatalf("unavailable %s=%d %s", endpoint.path, reply.Code, reply.Body.String())
			}
		}
	}
}
