package httpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/recorder"
	"github.com/ding-butler/mi-butler/media/internal/storage"
)

func recordingCleanupJobHTTPFixture(t *testing.T) (*recorder.Recorder, http.Handler, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	dbPath := filepath.Join(root, "cleanup.sqlite")
	rec, err := recorder.New(dbPath, filepath.Join(root, "segments"), filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 10, false, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rec.Close() })
	return rec, New(config.Config{ServiceToken: "test-recording-cleanup-service-token"}, nil, nil, nil, rec, nil), dbPath
}

func recordingCleanupJobHTTPRequest(handler http.Handler, method, path, body, auth string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if auth != "" {
		r.Header.Set("Authorization", "Bearer "+auth)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestRecordingCleanupJobHTTPAuthenticationAndContract(t *testing.T) {
	_, handler, _ := recordingCleanupJobHTTPFixture(t)
	const id = "00000000-0000-4000-8000-000000000001"
	for _, endpoint := range []struct{ method, path string }{
		{http.MethodPost, "/recordings/cleanup/jobs"},
		{http.MethodGet, "/recordings/cleanup/jobs"},
		{http.MethodGet, "/recordings/cleanup/jobs/" + id},
		{http.MethodPost, "/recordings/cleanup/jobs/" + id + "/cancel"},
	} {
		for _, auth := range []string{"", "wrong-secret"} {
			w := recordingCleanupJobHTTPRequest(handler, endpoint.method, endpoint.path, `{}`, auth)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("unauthenticated %s %s: %d", endpoint.method, endpoint.path, w.Code)
			}
		}
	}
	request := func(method, path, body string) *httptest.ResponseRecorder {
		return recordingCleanupJobHTTPRequest(handler, method, path, body, "test-recording-cleanup-service-token")
	}
	w := request(http.MethodGet, "/recordings/cleanup/jobs", "")
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"items":[]}` || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("empty history contract: %d %s", w.Code, w.Body)
	}
	w = request(http.MethodPost, "/recordings/cleanup/preview", `{"retain_hours":25,"stream_id":"cam1","all_batches":true}`)
	var preview recorder.RecordingCleanupPreview
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &preview) != nil {
		t.Fatalf("preview: %d %s", w.Code, w.Body)
	}
	for _, body := range []string{
		`{}`, `{"preview_token":"` + preview.PreviewToken + `"}`, `{"preview_token":"` + preview.PreviewToken + `","confirm":false}`,
		`{"preview_token":"` + preview.PreviewToken + `","confirm":"true"}`, `{"preview_token":"` + preview.PreviewToken + `","confirm":true,"path":"/arbitrary"}`,
		`{"preview_token":"` + preview.PreviewToken + `","confirm":true} {}`,
	} {
		w = request(http.MethodPost, "/recordings/cleanup/jobs", body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid confirmation accepted: %s: %d %s", body, w.Code, w.Body)
		}
	}
	body := `{"preview_token":"` + preview.PreviewToken + `","confirm":true}`
	w = request(http.MethodPost, "/recordings/cleanup/jobs", body)
	var job recorder.RecordingCleanupJob
	if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &job) != nil || !recorder.ValidRecordingCleanupJobID(job.ID) || job.RetainHours != 25 || job.StreamID != "cam1" || job.BeforeMS != preview.BeforeMS {
		t.Fatalf("job admission: %d %s", w.Code, w.Body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	fields := []string{"id", "state", "stream_id", "retain_hours", "before_ms", "created_at", "updated_at", "finished_at", "total_count", "processed_count", "remaining_count", "deleted_count", "deleted_refs", "skipped_count", "failed_count", "freed_bytes", "error"}
	if len(raw) != len(fields) {
		t.Fatalf("job JSON has unexpected fields: %s", w.Body)
	}
	for _, field := range fields {
		if _, ok := raw[field]; !ok {
			t.Fatalf("missing required job field %q: %s", field, w.Body)
		}
	}
	w = request(http.MethodPost, "/recordings/cleanup/jobs", body)
	var retry recorder.RecordingCleanupJob
	if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &retry) != nil || retry.ID != job.ID {
		t.Fatalf("idempotent POST changed job/status: %d %s", w.Code, w.Body)
	}
	w = request(http.MethodPost, "/recordings/cleanup/jobs", `{"preview_token":"`+preview.PreviewToken+`","confirm":false}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("false confirmation for consumed token: %d %s", w.Code, w.Body)
	}
	w = request(http.MethodGet, "/recordings/cleanup/jobs/"+job.ID, "")
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &retry) != nil || retry.ID != job.ID {
		t.Fatalf("job detail: %d %s", w.Code, w.Body)
	}
	w = request(http.MethodGet, "/recordings/cleanup/jobs", "")
	var history struct {
		Items []recorder.RecordingCleanupJob `json:"items"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &history) != nil || len(history.Items) != 1 || history.Items[0].ID != job.ID {
		t.Fatalf("history contract: %d %s", w.Code, w.Body)
	}
	for _, body := range []string{"", `{}`} {
		w = request(http.MethodPost, "/recordings/cleanup/jobs/"+job.ID+"/cancel", body)
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &retry) != nil || retry.ID != job.ID {
			t.Fatalf("optional cancel body %q: %d %s", body, w.Code, w.Body)
		}
	}
	for _, body := range []string{`{"confirm":false}`, `{} {}`, `not-json`} {
		w = request(http.MethodPost, "/recordings/cleanup/jobs/"+job.ID+"/cancel", body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid cancellation body accepted: %d %s", w.Code, w.Body)
		}
	}
	for _, endpoint := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/recordings/cleanup/jobs/" + id, http.StatusNotFound},
		{http.MethodPost, "/recordings/cleanup/jobs/" + id + "/cancel", http.StatusNotFound},
		{http.MethodGet, "/recordings/cleanup/jobs/not-an-id", http.StatusBadRequest},
		{http.MethodGet, "/recordings/cleanup/jobs/" + strings.ToUpper(job.ID), http.StatusBadRequest},
		{http.MethodGet, "/recordings/cleanup/jobs/%30" + id[1:], http.StatusBadRequest},
		{http.MethodGet, "/recordings/cleanup/jobs/" + job.ID + "/arbitrary", http.StatusNotFound},
		{http.MethodPost, "/recordings/cleanup/jobs/" + job.ID, http.StatusMethodNotAllowed},
		{http.MethodGet, "/recordings/cleanup/jobs/" + job.ID + "/cancel", http.StatusMethodNotAllowed},
		{http.MethodDelete, "/recordings/cleanup/jobs", http.StatusMethodNotAllowed},
	} {
		w = request(endpoint.method, endpoint.path, "")
		if w.Code != endpoint.status {
			t.Fatalf("%s %s: got %d want %d: %s", endpoint.method, endpoint.path, w.Code, endpoint.status, w.Body)
		}
	}
	w = request(http.MethodPost, "/recordings/cleanup/jobs", `{"preview_token":"test-unknown-preview","confirm":true}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("unknown preview status: %d %s", w.Code, w.Body)
	}
}

type blockingHTTPCleanupJobStorage struct {
	*httpRecordingCleanupStorage
	entered chan struct{}
	release chan struct{}
}

func (s *blockingHTTPCleanupJobStorage) RemoveRecording(ctx context.Context, object storage.RecordingObject) error {
	close(s.entered)
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestRecordingCleanupJobHTTPConflictStatusAndRequestContextIndependence(t *testing.T) {
	rec, handler, dbPath := recordingCleanupJobHTTPFixture(t)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	key := "videos/recordings/" + time.UnixMilli(old-5000).In(time.FixedZone("Asia/Shanghai", 8*60*60)).Format("2006/01/02/15") + "/cam1/background.mp4"
	remote := &blockingHTTPCleanupJobStorage{
		httpRecordingCleanupStorage: &httpRecordingCleanupStorage{object: storage.RecordingObject{Key: key, Size: 700, ETag: "expected", VersionID: "v1"}},
		entered:                     make(chan struct{}),
		release:                     make(chan struct{}),
	}
	rec.SetStorage(remote)
	released := false
	defer func() {
		if !released {
			close(remote.release)
		}
	}()
	if _, err := db.Exec(`INSERT INTO segments(segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,codec,created_at) VALUES('background','cam1','segments/cam1/background.mp4',0,5000,?,?,'h264',?)`, old-5000, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO segment_archives(segment_id,storage_id,object_key,size_bytes,etag,version_id,archived_at) VALUES('background',?,?,700,'expected','v1',?)`, remote.RecordingStorageID(), key, old); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string) *httptest.ResponseRecorder {
		return recordingCleanupJobHTTPRequest(handler, method, path, body, "test-recording-cleanup-service-token")
	}
	var previews [2]recorder.RecordingCleanupPreview
	for i := range previews {
		w := request(http.MethodPost, "/recordings/cleanup/preview", `{"retain_hours":1,"all_batches":true}`)
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &previews[i]) != nil {
			t.Fatalf("preview: %d %s", w.Code, w.Body)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	const confirmBody = `{"preview_token":%q,"confirm":true}`
	req := httptest.NewRequest(http.MethodPost, "/recordings/cleanup/jobs", strings.NewReader(fmt.Sprintf(confirmBody, previews[0].PreviewToken))).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer test-recording-cleanup-service-token")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	cancel()
	var job recorder.RecordingCleanupJob
	if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &job) != nil {
		t.Fatalf("submit: %d %s", w.Code, w.Body)
	}
	select {
	case <-remote.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("HTTP context cancellation stopped the background job")
	}
	pendingBody := fmt.Sprintf(confirmBody, previews[1].PreviewToken)
	for _, path := range []string{"/recordings/cleanup/jobs", "/recordings/cleanup"} {
		w = request(http.MethodPost, path, pendingBody)
		if w.Code != http.StatusConflict {
			t.Fatalf("active job conflict %s: %d %s", path, w.Code, w.Body)
		}
	}
	w = request(http.MethodGet, "/recordings/cleanup/jobs/"+job.ID, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"state":"running"`) {
		t.Fatalf("in-flight state unavailable: %d %s", w.Code, w.Body)
	}
	close(remote.release)
	released = true
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		current, err := rec.GetRecordingCleanupJob(context.Background(), job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.State == "completed" {
			break
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatalf("background job did not complete: %+v", current)
		}
	}
	// The conflicting token remains usable and keeps its original one-object
	// snapshot; its now-missing row is skipped, not replaced by a fresh query.
	w = request(http.MethodPost, "/recordings/cleanup/jobs", pendingBody)
	if w.Code != http.StatusAccepted || strings.Contains(w.Body.String(), previews[1].PreviewToken) {
		t.Fatalf("conflict consumed the token or exposed it: %d %s", w.Code, w.Body)
	}
}
