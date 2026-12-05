package httpserver

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/recorder"
)

func TestRecordingCleanupAllHTTPFreezesCompleteScopeAndRotatesTokens(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	dbPath := filepath.Join(root, "db.sqlite")
	rec, err := recorder.New(dbPath, filepath.Join(root, "segments"), filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 10, false, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	for i := 0; i < 1001; i++ {
		id := fmt.Sprintf("http-all-%04d", i)
		if _, err := tx.Exec(`INSERT INTO segments(segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,codec,created_at) VALUES(?,'cam1',?,0,5000,?,?,'h264',?)`, id, "segments/cam1/"+id+".mp4", old-5000, old, old); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	s := &Server{rec: rec}
	request := func(path, body string, handler http.HandlerFunc) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return w
	}
	for _, body := range []string{
		`{"retain_days":3651,"all_batches":true}`, `{"retain_hours":0,"all_batches":true}`,
		`{"retain_hours":1,"retain_days":1,"all_batches":true}`, `{"retain_hours":1,"all_batches":"true"}`,
	} {
		w := request("/recordings/cleanup/preview", body, s.handleRecordingCleanupPreview)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid preview %s accepted: %d %s", body, w.Code, w.Body)
		}
	}
	w := request("/recordings/cleanup/preview", `{"retain_days":1,"stream_id":"cam1","all_batches":true}`, s.handleRecordingCleanupPreview)
	var preview recorder.RecordingCleanupPreview
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &preview) != nil || !preview.AllBatches || preview.Partial || preview.CandidatesCount != 1001 || preview.RetainDays != 1 || preview.RetainHours != 24 {
		t.Fatalf("all preview=%d %s", w.Code, w.Body)
	}
	confirmation := `{"preview_token":"` + preview.PreviewToken + `","confirm":true}`
	w = request("/recordings/cleanup", confirmation, s.handleRecordingCleanup)
	var first recorder.RecordingCleanupResult
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &first) != nil || first.DeletedCount != 1000 || first.RemainingCount != 1 || first.NextPreviewToken == "" || !first.Partial {
		t.Fatalf("first=%d %s", w.Code, w.Body)
	}
	w = request("/recordings/cleanup", confirmation, s.handleRecordingCleanup)
	if w.Code != http.StatusConflict {
		t.Fatalf("first token reused: %d %s", w.Code, w.Body)
	}
	w = request("/recordings/cleanup", `{"preview_token":"`+first.NextPreviewToken+`"}`, s.handleRecordingCleanup)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("continuation without confirmation accepted: %d %s", w.Code, w.Body)
	}
	w = request("/recordings/cleanup", `{"preview_token":"`+first.NextPreviewToken+`","confirm":true}`, s.handleRecordingCleanup)
	var last recorder.RecordingCleanupResult
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &last) != nil || last.DeletedCount != 1 || last.RemainingCount != 0 || last.NextPreviewToken != "" || last.Partial || !strings.Contains(w.Body.String(), `"remaining_count":0`) {
		t.Fatalf("last=%d %s", w.Code, w.Body)
	}
}
