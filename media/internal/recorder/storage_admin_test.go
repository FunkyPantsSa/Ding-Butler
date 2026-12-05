package recorder

import (
	"context"
	"path/filepath"
	"testing"
)

func TestMediaReferenceProtectionCoversReferencesAndLegacyCalibrationPaths(t *testing.T) {
	root := t.TempDir()
	r, err := New(filepath.Join(root, "media.db"), filepath.Join(root, "segments"), filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 10, true, "")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx := context.Background()
	if _, err := r.MediaReferenced(ctx, "images/events/cam/snap_old.jpg"); err == nil {
		t.Fatal("missing shared tables must fail closed")
	}
	if _, err := r.db.Exec(`CREATE TABLE media_refs (ref_id TEXT PRIMARY KEY, path TEXT);CREATE TABLE calibrations (snapshot_ref TEXT);INSERT INTO media_refs VALUES ('ref1','images/events/cam/snap_old.jpg');INSERT INTO calibrations VALUES ('snapshots/cam/snap_legacy.jpg');INSERT INTO calibrations VALUES ('/api/media/ref1')`); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]bool{"images/events/cam/snap_old.jpg": true, "snapshots/cam/snap_legacy.jpg": true, "images/events/cam/snap_orphan.jpg": false} {
		got, err := r.MediaReferenced(ctx, key)
		if err != nil || got != want {
			t.Fatalf("%s referenced=%v err=%v", key, got, err)
		}
	}
}
