package recorder

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestRecordingManifestRecoversClosedFileAfterIndexFailure(t *testing.T) {
	ctx := context.Background()
	r, _ := newTestRecorder(t)
	dir := filepath.Join(r.recordDir, "cam1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifestDir := filepath.Join(r.recordDir, recordingManifestDir, "cam1")
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := newRecordingManifest(manifestDir, uuid.NewString(), time.Now(), "hevc")
	closed := "seg_" + manifest.session + "_000000.mp4"
	unfinished := "seg_" + manifest.session + "_000001.mp4"
	for _, file := range []string{closed, unfinished} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte("media"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(manifest.path, []byte(fmt.Sprintf("%s,0,5\n%s,5,", closed, unfinished)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`CREATE TRIGGER fail_index BEFORE INSERT ON segments BEGIN SELECT RAISE(FAIL,'simulated index outage'); END`); err != nil {
		t.Fatal(err)
	}
	if err := r.recoverRecordingManifests(ctx); err == nil {
		t.Fatal("index failure was hidden")
	}
	if _, err := os.Stat(manifest.path); err != nil {
		t.Fatalf("journal was removed before SQL commit: %v", err)
	}
	if _, err := r.db.Exec(`DROP TRIGGER fail_index`); err != nil {
		t.Fatal(err)
	}
	if err := r.recoverRecordingManifests(ctx); err != nil {
		t.Fatal(err)
	}
	segments, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segments) != 1 || segments[0].Codec != "hevc" || filepath.Base(segments[0].Path) != closed || segments[0].EndWallMS-manifest.started.UnixMilli() != 5000 {
		t.Fatalf("recovered segments = %+v, err = %v", segments, err)
	}
	if _, err := os.Stat(manifest.path); !os.IsNotExist(err) {
		t.Fatalf("finished journal was not cleared: %v", err)
	}
}
