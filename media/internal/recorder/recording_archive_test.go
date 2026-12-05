package recorder

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/storage"
)

type archiveMemoryStore struct {
	mu       sync.Mutex
	objects  map[string][]byte
	metadata map[string]storage.RecordingObject
	fail     bool
	statErr  error
	puts     int
}

func newArchiveMemoryStore() *archiveMemoryStore {
	return &archiveMemoryStore{objects: map[string][]byte{}, metadata: map[string]storage.RecordingObject{}}
}
func (s *archiveMemoryStore) RecordingStorageID() string { return "archive-test-bucket" }
func (s *archiveMemoryStore) Put(key string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[key] = bytes.Clone(data)
	return nil
}
func (s *archiveMemoryStore) SignURL(key string, ttl int64) (string, int64, bool) {
	return "https://objects.invalid/" + key, time.Now().Add(time.Minute).UnixMilli(), true
}
func (s *archiveMemoryStore) PutRecording(ctx context.Context, key string, reader io.Reader, size int64) (storage.RecordingObject, error) {
	if ctx.Err() != nil {
		return storage.RecordingObject{}, ctx.Err()
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return storage.RecordingObject{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return storage.RecordingObject{}, fmt.Errorf("offline")
	}
	if int64(len(data)) != size {
		return storage.RecordingObject{}, fmt.Errorf("wrong size")
	}
	s.puts++
	s.objects[key] = bytes.Clone(data)
	object := storage.RecordingObject{Key: key, Size: size, ETag: fmt.Sprintf("immutable-%s-%d", key, size), LastModified: time.Now()}
	s.metadata[key] = object
	return object, nil
}
func (s *archiveMemoryStore) StatRecording(ctx context.Context, key string) (storage.RecordingObject, error) {
	if ctx.Err() != nil {
		return storage.RecordingObject{}, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.statErr != nil {
		return storage.RecordingObject{}, s.statErr
	}
	object, ok := s.metadata[key]
	if !ok {
		return object, os.ErrNotExist
	}
	return object, nil
}
func (s *archiveMemoryStore) OpenRecording(ctx context.Context, key string) (io.ReadCloser, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.objects[key]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(bytes.Clone(data))), nil
}
func (s *archiveMemoryStore) RemoveRecording(ctx context.Context, object storage.RecordingObject) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.metadata[object.Key]
	if !ok {
		return os.ErrNotExist
	}
	if current.ETag != object.ETag || current.Size != object.Size {
		return storage.ErrObjectChanged
	}
	delete(s.objects, object.Key)
	delete(s.metadata, object.Key)
	return nil
}

func TestRecordingArchiveBackfillsLegacyFilesAndRetriesWithoutOverwritingConfirmedObject(t *testing.T) {
	r, _ := newTestRecorder(t)
	st := newArchiveMemoryStore()
	r.SetStorage(st)
	key := cleanupSegment(t, r, "legacy", "cam1", time.Now().Add(-time.Hour).UnixMilli())
	if _, err := r.db.Exec(`CREATE TRIGGER reject_archive BEFORE INSERT ON segment_archives BEGIN SELECT RAISE(ABORT,'ledger unavailable');END`); err != nil {
		t.Fatal(err)
	}
	result, err := r.ArchivePendingRecordings(context.Background(), 100)
	if err != nil || result.FailedCount != 1 || result.PendingCount != 1 {
		t.Fatalf("failed ledger=%+v %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(r.dataRoot(), key)); err != nil {
		t.Fatal("upload failure lost local spool", err)
	}
	if _, err := r.db.Exec(`DROP TRIGGER reject_archive`); err != nil {
		t.Fatal(err)
	}
	result, err = r.ArchivePendingRecordings(context.Background(), 100)
	if err != nil || result.UploadedCount != 1 || result.PendingCount != 0 {
		t.Fatalf("retry=%+v %v", result, err)
	}
	if st.puts != 1 {
		t.Fatalf("retry overwrote the uploaded object: %d PUTs", st.puts)
	}
	archive, err := r.recordingArchive(context.Background(), "legacy")
	if err != nil || archive == nil {
		t.Fatal(archive, err)
	}
	if archive.StorageID != st.RecordingStorageID() || archive.SizeBytes != 14 || archive.ETag == "" {
		t.Fatalf("bad archive ledger: %+v", archive)
	}
	status, err := r.RecordingStorageStatus(context.Background())
	if err != nil || status.ArchivedCount != 1 || status.ArchivedBytes != 14 || status.LastUploadError != "" {
		t.Fatalf("status=%+v %v", status, err)
	}
	if result, err = r.ArchivePendingRecordings(context.Background(), 100); err != nil || result.UploadedCount != 0 || st.puts != 1 {
		t.Fatalf("duplicate batch=%+v %v", result, err)
	}
}

func TestRecordingArchiveFailureRetainsSpoolAndDoesNotStarveOtherPendingFiles(t *testing.T) {
	r, _ := newTestRecorder(t)
	st := newArchiveMemoryStore()
	r.SetStorage(st)
	old := time.Now().Add(-time.Hour).UnixMilli()
	missing := cleanupSegment(t, r, "missing", "cam1", old)
	os.Remove(filepath.Join(r.dataRoot(), missing))
	cleanupSegment(t, r, "good", "cam1", old+1000)
	result, err := r.ArchivePendingRecordings(context.Background(), 1)
	if err != nil || result.FailedCount != 1 || !result.Partial {
		t.Fatalf("first=%+v %v", result, err)
	}
	result, err = r.ArchivePendingRecordings(context.Background(), 1)
	if err != nil || result.UploadedCount != 1 || result.PendingCount != 1 {
		t.Fatalf("bad row starved next recording: %+v %v", result, err)
	}
	failedKey := cleanupSegment(t, r, "offline", "cam1", old+2000)
	st.fail = true
	result, err = r.ArchivePendingRecordings(context.Background(), 1)
	if err != nil || result.FailedCount != 1 {
		t.Fatal(result, err)
	}
	if _, err := os.Stat(filepath.Join(r.dataRoot(), failedKey)); err != nil {
		t.Fatal(err)
	}
	status, err := r.RecordingStorageStatus(context.Background())
	if err != nil || status.LastUploadError == "" {
		t.Fatal(status, err)
	}
	r.cleanOldSegments()
	if _, err := os.Stat(filepath.Join(r.dataRoot(), failedKey)); err != nil {
		t.Fatal("retention deleted an unuploaded recording", err)
	}
}

func TestRecordingArchiveCacheRetentionAndRemoteExportUseSeparateLifetimes(t *testing.T) {
	r, _ := newTestRecorder(t)
	st := newArchiveMemoryStore()
	r.SetStorage(st)
	anchor := time.Now().Add(-2 * time.Hour).UnixMilli()
	key := cleanupSegment(t, r, "exportable", "cam1", anchor+30000)
	if _, err := r.exec(`UPDATE segments SET start_pts=?,end_pts=?,start_wall_ms=? WHERE segment_id='exportable'`, anchor-30000, anchor+30000, anchor-30000); err != nil {
		t.Fatal(err)
	}
	if result, err := r.ArchivePendingRecordings(context.Background(), 100); err != nil || result.UploadedCount != 1 {
		t.Fatal(result, err)
	}
	archive, err := r.recordingArchive(context.Background(), "exportable")
	if err != nil {
		t.Fatal(err)
	}
	r.cleanOldSegments()
	if _, err := os.Stat(filepath.Join(r.dataRoot(), key)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("uploaded local cache not evicted: %v", err)
	}
	if _, err := st.StatRecording(context.Background(), archive.ObjectKey); err != nil {
		t.Fatal("two-hour cache TTL removed cloud archive", err)
	}
	segments, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segments) != 1 {
		t.Fatal(segments, err)
	}
	clip, err := r.ExportClipWithTiming(context.Background(), "cam1", anchor, anchor, 25000, 25000)
	if err != nil {
		t.Fatalf("export from object storage failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(r.dataRoot(), clip.Path))
	if err != nil || string(data) != "recorded video" {
		t.Fatalf("export is not the archived recording: %q %v", data, err)
	}
	if files, _ := filepath.Glob(filepath.Join(r.dataRoot(), "recording-export-*")); len(files) > 0 {
		t.Fatalf("temporary downloads leaked: %v", files)
	}
	if _, err := os.Stat(filepath.Join(r.dataRoot(), key)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("export permanently repopulated cache", err)
	}
}

func TestRecordingArchiveEvictionRetainsLocalCopyWhenRemoteCannotBeVerified(t *testing.T) {
	for _, mode := range []string{"missing", "changed", "offline"} {
		t.Run(mode, func(t *testing.T) {
			r, _ := newTestRecorder(t)
			st := newArchiveMemoryStore()
			r.SetStorage(st)
			key := cleanupSegment(t, r, "retained", "cam1", time.Now().Add(-time.Hour).UnixMilli())
			if result, err := r.ArchivePendingRecordings(context.Background(), 100); err != nil || result.UploadedCount != 1 {
				t.Fatal(result, err)
			}
			a, _ := r.recordingArchive(context.Background(), "retained")
			switch mode {
			case "missing":
				delete(st.metadata, a.ObjectKey)
			case "changed":
				object := st.metadata[a.ObjectKey]
				object.ETag = "new"
				st.metadata[a.ObjectKey] = object
			case "offline":
				st.statErr = fmt.Errorf("offline")
			}
			if err := r.evictArchivedRecordingCache(context.Background(), time.Now().UnixMilli()); err == nil {
				t.Fatal("unverifiable archive accepted")
			}
			if _, err := os.Stat(filepath.Join(r.dataRoot(), key)); err != nil {
				t.Fatal("only usable local copy was deleted", err)
			}
		})
	}
}

func TestRecordingArchiveAutomaticCloudRetentionRemovesExpiredObjectsAndIndexes(t *testing.T) {
	r, _ := newTestRecorder(t)
	st := newArchiveMemoryStore()
	r.SetStorage(st)
	r.SetArchiveRetainDays(7)
	cleanupSegment(t, r, "expired", "cam1", time.Now().Add(-8*24*time.Hour).UnixMilli())
	if result, err := r.ArchivePendingRecordings(context.Background(), 100); err != nil || result.UploadedCount != 1 {
		t.Fatal(result, err)
	}
	a, _ := r.recordingArchive(context.Background(), "expired")
	r.cleanOldSegments()
	if _, err := st.StatRecording(context.Background(), a.ObjectKey); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expired cloud object retained", err)
	}
	var count int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM segments`).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if a, err := r.recordingArchive(context.Background(), "expired"); err != nil || a != nil {
		t.Fatal(a, err)
	}
}

func TestRecordingArchiveWorkerUploadsCompletedSegmentsAndStopsOnClose(t *testing.T) {
	r, _ := newTestRecorder(t)
	st := newArchiveMemoryStore()
	r.SetStorage(st)
	r.StartRecordingArchiver(context.Background())
	dir := filepath.Join(r.recordDir, "cam1")
	os.MkdirAll(dir, 0755)
	r.writeSyntheticSegment("cam1", dir)
	deadline := time.Now().Add(3 * time.Second)
	for {
		status, err := r.RecordingStorageStatus(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if status.ArchivedCount == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("completed recording was not automatically uploaded")
		}
		time.Sleep(10 * time.Millisecond)
	}
	done := make(chan error, 1)
	go func() { done <- r.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("archive worker blocked Close")
	}
}
