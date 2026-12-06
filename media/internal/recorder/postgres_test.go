package recorder

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPostgresSegmentIndexAndRetention(t *testing.T) {
	dsn := os.Getenv("TEST_POSTGRES_URL")
	if dsn == "" {
		t.Skip("TEST_POSTGRES_URL is not configured")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid test PostgreSQL URL")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal("open test PostgreSQL")
	}
	schema := fmt.Sprintf("butler_media_test_%d", time.Now().UnixNano())
	if _, err := db.Exec(`CREATE SCHEMA ` + schema); err != nil {
		db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); db.Close() })
	params := u.Query()
	params.Set("search_path", schema)
	u.RawQuery = params.Encode()
	root := t.TempDir()
	r, err := NewWithDatabase(DatabaseOptions{Driver: "postgresql", DatabaseURL: u.String()}, filepath.Join(root, "segments"), filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 10, true, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	if policy, err := r.SetRecordingCacheMinutes(context.Background(), 30); err != nil || policy.LocalCacheMinutes != 30 {
		t.Fatalf("save PostgreSQL cache policy: %+v %v", policy, err)
	}
	if status, err := r.RecordingStorageStatus(context.Background()); err != nil || status.LocalCacheMinutes != 30 {
		t.Fatalf("read PostgreSQL cache policy: %+v %v", status, err)
	}
	streamDir := filepath.Join(root, "segments", "cam1")
	if err := os.MkdirAll(streamDir, 0o755); err != nil {
		t.Fatal(err)
	}
	segmentPath := filepath.Join(streamDir, "test.mp4")
	if err := os.WriteFile(segmentPath, []byte("test recording"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-time.Minute)
	entry := []string{"test.mp4", "0", "5"}
	if err := r.indexFFmpegSegment(context.Background(), "cam1", streamDir, start, entry, "h264"); err != nil {
		t.Fatal(err)
	}
	if err := r.indexFFmpegSegment(context.Background(), "cam1", streamDir, start, entry, "h264"); err != nil {
		t.Fatalf("duplicate index: %v", err)
	}
	rows, err := r.QuerySegments("cam1", start.UnixMilli(), time.Now().UnixMilli())
	if err != nil || len(rows) != 1 || rows[0].StartWallMS != start.UnixMilli() {
		t.Fatalf("segments: %+v %v", rows, err)
	}
	if _, err := r.exec(`UPDATE segments SET end_wall_ms = ?`, time.Now().Add(-31*time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	r.cleanOldSegments()
	rows, err = r.QuerySegments("cam1", 0, 0)
	if err != nil || len(rows) != 0 {
		t.Fatalf("retained old index: %+v %v", rows, err)
	}
	if _, err := os.Stat(segmentPath); !os.IsNotExist(err) {
		t.Fatalf("old recording was not deleted: %v", err)
	}
}
