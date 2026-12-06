package recorder

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecordingCachePolicyPersistsAndEvictsOnlyArchivedCopies(t *testing.T) {
	ctx := context.Background()
	r, _ := newTestRecorder(t)
	root := r.dataRoot()
	if _, err := r.SetRecordingCacheMinutes(ctx, 30); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := New(filepath.Join(root, "media.db"), filepath.Join(root, "segments"), filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 120, false, "")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	st := newArchiveMemoryStore()
	r.SetStorage(st)
	status, err := r.RecordingStorageStatus(ctx)
	if err != nil || status.LocalCacheMinutes != 30 || status.ManagedByUnified {
		t.Fatalf("saved cache policy = %+v, err = %v", status.RecordingCachePolicy, err)
	}
	older := time.Now().Add(-45 * time.Minute).UnixMilli()
	archived := cleanupSegment(t, r, "archived", "cam1", older)
	if result, err := r.ArchivePendingRecordings(ctx, 100); err != nil || result.UploadedCount != 1 {
		t.Fatal(result, err)
	}
	pending := cleanupSegment(t, r, "pending", "cam1", older)
	r.cleanOldSegments()
	if _, err := os.Stat(filepath.Join(root, archived)); !os.IsNotExist(err) {
		t.Fatalf("archived cache copy still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, pending)); err != nil {
		t.Fatalf("pending copy was lost: %v", err)
	}
	if link, _, recording, err := r.RecordingURL(ctx, archived, 300); err != nil || !recording || link == "" {
		t.Fatalf("archived recording no longer playable: %q %v %v", link, recording, err)
	}
}

func TestUnifiedRetentionTakesPrecedenceOverLocalOverride(t *testing.T) {
	ctx := context.Background()
	r, _ := newTestRecorder(t)
	if _, err := r.SetRetentionPolicy(ctx, true, 3); err != nil {
		t.Fatal(err)
	}
	policy, err := r.SetRecordingCacheMinutes(ctx, 15)
	if err != nil || !policy.ManagedByUnified || policy.LocalCacheMinutes != 15 {
		t.Fatalf("saved cache policy = %+v, err = %v", policy, err)
	}
	key := cleanupSegment(t, r, "offline", "cam1", time.Now().Add(-time.Hour).UnixMilli())
	r.cleanOldSegments()
	if _, err := os.Stat(filepath.Join(r.dataRoot(), key)); err != nil {
		t.Fatalf("legacy cleanup ran while unified retention was enabled: %v", err)
	}
	if _, err := r.SetRetentionPolicy(ctx, false, 3); err != nil {
		t.Fatal(err)
	}
	r.cleanOldSegments()
	if _, err := os.Stat(filepath.Join(r.dataRoot(), key)); !os.IsNotExist(err) {
		t.Fatalf("saved override did not take effect: %v", err)
	}
}
