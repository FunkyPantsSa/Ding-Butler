package recorder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/storage"
)

func cleanupSegment(t *testing.T, r *Recorder, id, streamID string, end int64) string {
	t.Helper()
	key := "segments/" + streamID + "/" + id + ".mp4"
	abs := filepath.Join(r.dataRoot(), key)
	if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("recorded video"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.exec(`INSERT INTO segments(segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,codec,created_at) VALUES(?,?,?,0,5000,?,?,'h264',?)`, id, streamID, key, end-5000, end, end); err != nil {
		t.Fatal(err)
	}
	return key
}
func cleanupBusinessTables(t *testing.T, r *Recorder) {
	t.Helper()
	_, err := r.db.Exec(`CREATE TABLE media_refs(ref_id TEXT PRIMARY KEY,path TEXT,kind TEXT,business_event_id TEXT);CREATE TABLE calibrations(snapshot_ref TEXT);CREATE TABLE event_clip_jobs(stream_id TEXT,occurred_at INTEGER,status TEXT)`)
	if err != nil {
		t.Fatal(err)
	}
}
func TestRecordingCleanupDeletesFilesIndexAndTemporaryRefsOnly(t *testing.T) {
	r, _ := newTestRecorder(t)
	cleanupBusinessTables(t, r)
	ctx := context.Background()
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	key := cleanupSegment(t, r, "old", "cam1", old)
	cleanupSegment(t, r, "other", "cam2", old)
	cleanupSegment(t, r, "recent", "cam1", time.Now().UnixMilli())
	if _, err := r.db.Exec(`INSERT INTO media_refs VALUES('temporary',?,'segment','')`, key); err != nil {
		t.Fatal(err)
	}
	preview, err := r.PreviewRecordingCleanup(ctx, 1, "cam1")
	if err != nil || preview.CandidatesCount != 1 || preview.SizeBytes != 14 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	if _, err := r.CleanupRecordings(ctx, preview.PreviewToken, false); !errors.Is(err, ErrRecordingCleanupRequest) {
		t.Fatal(err)
	}
	result, err := r.CleanupRecordings(ctx, preview.PreviewToken, true)
	if err != nil || result.DeletedCount != 1 || result.DeletedRefs != 1 || result.FreedBytes != 14 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if _, err := os.Stat(filepath.Join(r.dataRoot(), key)); !os.IsNotExist(err) {
		t.Fatalf("old file remains: %v", err)
	}
	var count int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM segments`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("remaining=%d %v", count, err)
	}
	if _, err := r.CleanupRecordings(ctx, preview.PreviewToken, true); !errors.Is(err, ErrRecordingCleanupPreview) {
		t.Fatalf("token reused: %v", err)
	}
}
func TestRecordingCleanupProtectsClipJobsEventsAndCalibration(t *testing.T) {
	r, _ := newTestRecorder(t)
	cleanupBusinessTables(t, r)
	ctx := context.Background()
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	cleanupSegment(t, r, "pending", "cam1", old)
	event := cleanupSegment(t, r, "event", "cam2", old)
	cal := cleanupSegment(t, r, "cal", "cam3", old)
	for _, stmt := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO event_clip_jobs VALUES('cam1',?,'pending')`, []any{old}},
		{`INSERT INTO media_refs VALUES('event',?,'segment','event1')`, []any{event}},
		{`INSERT INTO media_refs VALUES('cal',?,'segment','')`, []any{cal}},
		{`INSERT INTO calibrations VALUES('/api/media/cal')`, nil},
	} {
		if _, err := r.db.Exec(stmt.query, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}

	preview, err := r.PreviewRecordingCleanup(ctx, 1, "")
	if err != nil || preview.CandidatesCount != 0 || preview.ProtectedCount != 3 {
		t.Fatalf("preview=%+v %v", preview, err)
	}
	// The automatic cleaner must apply exactly the same business protections.
	r.cleanOldSegments()
	var count int
	r.db.QueryRow(`SELECT COUNT(*) FROM segments`).Scan(&count)
	if count != 3 {
		t.Fatal("automatic retention removed protected recordings")
	}
}
func TestRecordingCleanupRechecksChangedFilesReferencesAndExpiredTokens(t *testing.T) {
	r, _ := newTestRecorder(t)
	cleanupBusinessTables(t, r)
	ctx := context.Background()
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	first := cleanupSegment(t, r, "changed", "cam1", old)
	second := cleanupSegment(t, r, "protected", "cam1", old)
	preview, err := r.PreviewRecordingCleanup(ctx, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dataRoot(), first), []byte("replacement file"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`INSERT INTO media_refs VALUES('new-event',?,'clip','event1')`, second); err != nil {
		t.Fatal(err)
	}
	result, err := r.CleanupRecordings(ctx, preview.PreviewToken, true)
	if err != nil || result.DeletedCount != 0 || result.SkippedCount != 2 {
		t.Fatalf("result=%+v %v", result, err)
	}
	preview, err = r.PreviewRecordingCleanup(ctx, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	plan := r.recordingCleanupPlans[preview.PreviewToken]
	plan.expires = time.Now().Add(-time.Second)
	r.recordingCleanupPlans[preview.PreviewToken] = plan
	if _, err := r.CleanupRecordings(ctx, preview.PreviewToken, true); !errors.Is(err, ErrRecordingCleanupPreview) {
		t.Fatalf("expired token accepted: %v", err)
	}
}
func TestRecordingCleanupMissingFileRemovesStaleRowsAndUnsafePathsAreProtected(t *testing.T) {
	r, _ := newTestRecorder(t)
	ctx := context.Background()
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	key := cleanupSegment(t, r, "missing", "cam1", old)
	os.Remove(filepath.Join(r.dataRoot(), key))
	unsafe := cleanupSegment(t, r, "unsafe", "cam1", old)
	_, err := r.exec(`UPDATE segments SET path = ? WHERE segment_id = 'unsafe'`, "../outside.mp4")
	if err != nil {
		t.Fatal(err)
	}
	preview, err := r.PreviewRecordingCleanup(ctx, 1, "")
	if err != nil || preview.CandidatesCount != 1 || preview.ProtectedCount != 1 {
		t.Fatalf("preview=%+v %v", preview, err)
	}
	result, err := r.CleanupRecordings(ctx, preview.PreviewToken, true)
	if err != nil || result.DeletedCount != 1 || result.FreedBytes != 0 {
		t.Fatalf("result=%+v %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(r.dataRoot(), unsafe)); err != nil {
		t.Fatal("unsafe row removed another file", err)
	}
}
func TestRecordingCleanupFailsClosedOnReferenceQueryFailure(t *testing.T) {
	r, _ := newTestRecorder(t)
	ctx := context.Background()
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	key := cleanupSegment(t, r, "protected", "cam1", old)
	if _, err := r.db.Exec(`CREATE TABLE media_refs(wrong_column TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.PreviewRecordingCleanup(ctx, 1, ""); err == nil {
		t.Fatal("broken references did not fail closed")
	}
	r.cleanOldSegments()
	if _, err := os.Stat(filepath.Join(r.dataRoot(), key)); err != nil {
		t.Fatal("cleanup deleted file after reference failure", err)
	}
}
func TestRecordingCleanupRejectsInvalidRetentionAndCamera(t *testing.T) {
	r, _ := newTestRecorder(t)
	for _, days := range []int{0, -1, 3651} {
		if _, err := r.PreviewRecordingCleanup(context.Background(), days, ""); !errors.Is(err, ErrRecordingCleanupRequest) {
			t.Fatal(days, err)
		}
	}
	if _, err := r.PreviewRecordingCleanup(context.Background(), 1, "../camera"); !errors.Is(err, ErrRecordingCleanupRequest) {
		t.Fatal(err)
	}
	for _, hours := range []int{0, -1, 87601} {
		if _, err := r.PreviewRecordingCleanupHours(context.Background(), hours, ""); !errors.Is(err, ErrRecordingCleanupRequest) {
			t.Fatal(hours, err)
		}
	}
	if _, err := r.PreviewRecordingCleanupHours(context.Background(), 1, "../camera"); !errors.Is(err, ErrRecordingCleanupRequest) {
		t.Fatal(err)
	}
}

func TestRecordingCleanupHourlyRetentionKeepsRecentRecordings(t *testing.T) {
	r, _ := newTestRecorder(t)
	ctx := context.Background()
	old := cleanupSegment(t, r, "two-hours-old", "cam1", time.Now().Add(-2*time.Hour).UnixMilli())
	recent := cleanupSegment(t, r, "half-hour-old", "cam1", time.Now().Add(-30*time.Minute).UnixMilli())
	other := cleanupSegment(t, r, "other-camera", "cam2", time.Now().Add(-2*time.Hour).UnixMilli())
	started := time.Now()
	preview, err := r.PreviewRecordingCleanupHours(ctx, 1, "cam1")
	if err != nil || preview.RetainHours != 1 || preview.RetainDays != 0 || preview.CandidatesCount != 1 || preview.BeforeMS < started.Add(-time.Hour).UnixMilli() || preview.BeforeMS > time.Now().Add(-time.Hour).UnixMilli() {
		t.Fatalf("hourly preview=%+v err=%v", preview, err)
	}
	// The saved cutoff remains fixed for confirmation and uses strict <.
	cleanupSegment(t, r, "at-cutoff", "cam1", preview.BeforeMS)
	cleanupSegment(t, r, "before-cutoff", "cam1", preview.BeforeMS-1)
	candidates, _, _, err := r.recordingCandidates(ctx, "cam1", preview.BeforeMS)
	if err != nil || len(candidates) != 2 {
		t.Fatalf("boundary candidates=%+v err=%v", candidates, err)
	}
	for _, candidate := range candidates {
		if candidate.EndWallMS >= preview.BeforeMS {
			t.Fatalf("retained boundary selected: %+v", candidate)
		}
	}
	result, err := r.CleanupRecordings(ctx, preview.PreviewToken, true)
	if err != nil || result.DeletedCount != 1 {
		t.Fatalf("hourly cleanup=%+v err=%v", result, err)
	}
	if _, err := os.Stat(filepath.Join(r.dataRoot(), old)); !os.IsNotExist(err) {
		t.Fatalf("old recording remains: %v", err)
	}
	for _, key := range []string{recent, other, "segments/cam1/at-cutoff.mp4", "segments/cam1/before-cutoff.mp4"} {
		if _, err := os.Stat(filepath.Join(r.dataRoot(), key)); err != nil {
			t.Fatalf("confirmation removed recording outside saved candidates %s: %v", key, err)
		}
	}
}

func TestRecordingCleanupHoursAllowsNonDayRetentionAndLegacyDays(t *testing.T) {
	r, _ := newTestRecorder(t)
	ctx := context.Background()
	for _, hours := range []int{25, 87600} {
		started := time.Now()
		preview, err := r.PreviewRecordingCleanupHours(ctx, hours, "")
		duration := time.Duration(hours) * time.Hour
		if err != nil || preview.RetainHours != hours || preview.BeforeMS < started.Add(-duration).UnixMilli() || preview.BeforeMS > time.Now().Add(-duration).UnixMilli() {
			t.Fatalf("hours=%d preview=%+v err=%v", hours, preview, err)
		}
	}
	started := time.Now()
	preview, err := r.PreviewRecordingCleanup(ctx, 7, "")
	if err != nil || preview.RetainDays != 7 || preview.RetainHours != 168 || preview.BeforeMS < started.Add(-168*time.Hour).UnixMilli() || preview.BeforeMS > time.Now().Add(-168*time.Hour).UnixMilli() {
		t.Fatalf("legacy preview=%+v err=%v", preview, err)
	}
}

func TestRecordingCleanupFileDeletionFailureKeepsIndexAndReferences(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	r, _ := newTestRecorder(t)
	cleanupBusinessTables(t, r)
	ctx := context.Background()
	key := cleanupSegment(t, r, "denied", "cam1", time.Now().Add(-48*time.Hour).UnixMilli())
	if _, err := r.db.Exec(`INSERT INTO media_refs VALUES('temporary',?,'segment','')`, key); err != nil {
		t.Fatal(err)
	}
	preview, err := r.PreviewRecordingCleanup(ctx, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(filepath.Join(r.dataRoot(), key))
	if err := os.Chmod(dir, 0555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0755)
	result, err := r.CleanupRecordings(ctx, preview.PreviewToken, true)
	if err != nil || result.FailedCount != 1 || result.DeletedCount != 0 {
		t.Fatalf("result=%+v %v", result, err)
	}
	for _, table := range []string{"segments", "media_refs"} {
		var count int
		if err := r.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s rows=%d %v", table, count, err)
		}
	}
	if _, err := os.Stat(filepath.Join(r.dataRoot(), key)); err != nil {
		t.Fatal(err)
	}
}

func TestRecordingCleanupBoundsBatchesAndContinuesAfterConfirmation(t *testing.T) {
	r, _ := newTestRecorder(t)
	ctx := context.Background()
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	tx, err := r.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO segments(segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,codec,created_at) VALUES(?,'cam1',?,0,5000,?,?,'h264',?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < recordingCleanupLimit+1; i++ {
		id := fmt.Sprintf("old-%04d", i)
		if _, err := stmt.Exec(id, "segments/cam1/"+id+".mp4", old-5000, old, old); err != nil {
			t.Fatal(err)
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	plan, err := r.PreviewRecordingCleanup(ctx, 1, "")
	if err != nil || plan.CandidatesCount != 1000 || !plan.Partial {
		t.Fatalf("preview=%+v %v", plan, err)
	}
	result, err := r.CleanupRecordings(ctx, plan.PreviewToken, true)
	if err != nil || result.DeletedCount != 1000 || !result.Partial {
		t.Fatalf("result=%+v %v", result, err)
	}
	plan, err = r.PreviewRecordingCleanup(ctx, 1, "")
	if err != nil || plan.CandidatesCount != 1 || plan.Partial {
		t.Fatalf("remaining=%+v %v", plan, err)
	}
}
func TestRecordingCleanupWaitsForPlaybackReferencePublisherBeforeDeleting(t *testing.T) {
	r, _ := newTestRecorder(t)
	cleanupBusinessTables(t, r)
	ctx := context.Background()
	key := cleanupSegment(t, r, "concurrent", "cam1", time.Now().Add(-48*time.Hour).UnixMilli())
	plan, err := r.PreviewRecordingCleanup(ctx, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO media_refs VALUES('concurrent-playback',?,'segment','')`, key); err != nil {
		t.Fatal(err)
	}
	type cleanupReply struct {
		result RecordingCleanupResult
		err    error
	}
	done := make(chan cleanupReply, 1)
	go func() {
		result, err := r.CleanupRecordings(ctx, plan.PreviewToken, true)
		done <- cleanupReply{result, err}
	}()
	// A committed playback query may be in flight when the user confirms cleanup.
	// Its reference must be included after cleanup acquires the SQLite writer lock.
	time.Sleep(30 * time.Millisecond)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case reply := <-done:
		if reply.err != nil || reply.result.DeletedCount != 1 || reply.result.DeletedRefs != 1 {
			t.Fatalf("cleanup=%+v %v", reply.result, reply.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup did not finish after reference publisher committed")
	}
	var count int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM media_refs`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("orphaned playback references=%d %v", count, err)
	}
}

type cleanupObjectStorage struct {
	mu             sync.Mutex
	id             string
	objects        map[string]storage.RecordingObject
	statErr        error
	removeErr      error
	changeOnRemove bool
	removed        []storage.RecordingObject
}

func (s *cleanupObjectStorage) Put(string, []byte) error                    { return nil }
func (s *cleanupObjectStorage) SignURL(string, int64) (string, int64, bool) { return "", 0, false }
func (s *cleanupObjectStorage) RecordingStorageID() string                  { return s.id }
func (s *cleanupObjectStorage) PutRecording(ctx context.Context, key string, source io.Reader, size int64) (storage.RecordingObject, error) {
	return storage.RecordingObject{}, errors.New("unexpected recording upload in cleanup test")
}
func (s *cleanupObjectStorage) OpenRecording(context.Context, string) (io.ReadCloser, error) {
	return nil, os.ErrNotExist
}
func (s *cleanupObjectStorage) StatRecording(ctx context.Context, key string) (storage.RecordingObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return storage.RecordingObject{}, err
	}
	if s.statErr != nil {
		return storage.RecordingObject{}, s.statErr
	}
	obj, ok := s.objects[key]
	if !ok {
		return storage.RecordingObject{}, os.ErrNotExist
	}
	return obj, nil
}
func (s *cleanupObjectStorage) RemoveRecording(ctx context.Context, expected storage.RecordingObject) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.statErr != nil {
		return s.statErr
	}
	if s.removeErr != nil {
		return s.removeErr
	}
	if s.changeOnRemove {
		return storage.ErrObjectChanged
	}
	current, ok := s.objects[expected.Key]
	if !ok {
		return os.ErrNotExist
	}
	if !sameCleanupObject(current, expected) {
		return storage.ErrObjectChanged
	}
	delete(s.objects, expected.Key)
	s.removed = append(s.removed, expected)
	return nil
}
func cleanupRemoteStore(r *Recorder) *cleanupObjectStorage {
	remote := &cleanupObjectStorage{id: "s3:test-store", objects: map[string]storage.RecordingObject{}}
	r.SetStorage(remote)
	return remote
}
func cleanupArchivedSegment(t *testing.T, r *Recorder, remote *cleanupObjectStorage, id, streamID string) (string, string) {
	t.Helper()
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	local := cleanupSegment(t, r, id, streamID, old)
	key := archivedMediaPath("videos/recordings", streamID, id+".mp4", time.UnixMilli(old-5000))
	obj := storage.RecordingObject{Key: key, Size: 2048, ETag: "etag-" + id, VersionID: "version-" + id, LastModified: time.UnixMilli(old)}
	remote.objects[key] = obj
	if _, err := r.exec(`INSERT INTO segment_archives(segment_id,storage_id,object_key,size_bytes,etag,version_id,archived_at) VALUES(?,?,?,?,?,?,?)`, id, remote.id, key, obj.Size, obj.ETag, obj.VersionID, old); err != nil {
		t.Fatal(err)
	}
	if _, err := r.exec(`INSERT INTO segment_archive_attempts(segment_id,attempted_at,last_error) VALUES(?,?,'')`, id, old); err != nil {
		t.Fatal(err)
	}
	return local, key
}
func assertCleanupRows(t *testing.T, r *Recorder, want int) {
	t.Helper()
	for _, table := range []string{"segments", "segment_archives", "segment_archive_attempts", "media_refs"} {
		var count int
		if err := r.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count); err != nil || count != want {
			t.Fatalf("%s rows=%d want=%d err=%v", table, count, want, err)
		}
	}
}
func TestRecordingCleanupRemoteSuccessDeletesObjectLedgerIndexRefsAndCache(t *testing.T) {
	r, _ := newTestRecorder(t)
	cleanupBusinessTables(t, r)
	remote := cleanupRemoteStore(r)
	local, key := cleanupArchivedSegment(t, r, remote, "archived", "cam1")
	if _, err := r.db.Exec(`INSERT INTO media_refs VALUES('temporary',?,'segment','')`, local); err != nil {
		t.Fatal(err)
	}
	preview, err := r.PreviewRecordingCleanup(context.Background(), 1, "")
	if err != nil || preview.CandidatesCount != 1 || preview.SizeBytes != 2048 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	result, err := r.CleanupRecordings(context.Background(), preview.PreviewToken, true)
	if err != nil || result.DeletedCount != 1 || result.DeletedRefs != 1 || result.FreedBytes != 2048 {
		t.Fatalf("cleanup=%+v %v", result, err)
	}
	assertCleanupRows(t, r, 0)
	if len(remote.removed) != 1 || remote.removed[0].Key != key {
		t.Fatalf("deleted objects=%+v", remote.removed)
	}
	if _, err := os.Stat(filepath.Join(r.dataRoot(), local)); !os.IsNotExist(err) {
		t.Fatalf("cache remains: %v", err)
	}
}
func TestRecordingCleanupRemoteDeleteFailureKeepsAllRowsAndCacheForRetry(t *testing.T) {
	r, _ := newTestRecorder(t)
	cleanupBusinessTables(t, r)
	remote := cleanupRemoteStore(r)
	local, _ := cleanupArchivedSegment(t, r, remote, "retry", "cam1")
	if _, err := r.db.Exec(`INSERT INTO media_refs VALUES('temporary',?,'segment','')`, local); err != nil {
		t.Fatal(err)
	}
	preview, err := r.PreviewRecordingCleanup(context.Background(), 1, "")
	if err != nil {
		t.Fatal(err)
	}
	remote.removeErr = errors.New("object delete denied")
	result, err := r.CleanupRecordings(context.Background(), preview.PreviewToken, true)
	if err != nil || result.FailedCount != 1 || result.DeletedCount != 0 || result.FreedBytes != 0 {
		t.Fatalf("cleanup=%+v %v", result, err)
	}
	assertCleanupRows(t, r, 1)
	if _, err := os.Stat(filepath.Join(r.dataRoot(), local)); err != nil {
		t.Fatalf("local fallback lost: %v", err)
	}
	remote.removeErr = nil
	preview, err = r.PreviewRecordingCleanup(context.Background(), 1, "")
	if err != nil {
		t.Fatal(err)
	}
	result, err = r.CleanupRecordings(context.Background(), preview.PreviewToken, true)
	if err != nil || result.DeletedCount != 1 {
		t.Fatalf("retry=%+v %v", result, err)
	}
	assertCleanupRows(t, r, 0)
}
func TestRecordingCleanupRemoteObjectIdentityIsRecheckedAfterLedgerPreview(t *testing.T) {
	for _, change := range []string{"etag", "version", "size", "last_modified", "delete_recheck", "ledger"} {
		t.Run(change, func(t *testing.T) {
			r, _ := newTestRecorder(t)
			cleanupBusinessTables(t, r)
			remote := cleanupRemoteStore(r)
			local, key := cleanupArchivedSegment(t, r, remote, "changed", "cam1")
			preview, err := r.PreviewRecordingCleanup(context.Background(), 1, "")
			if err != nil {
				t.Fatal(err)
			}
			obj := remote.objects[key]
			switch change {
			case "etag":
				obj.ETag = "replaced"
			case "version":
				obj.VersionID = "new-version"
			case "size":
				obj.Size++
			case "last_modified":
				obj.LastModified = obj.LastModified.Add(time.Second)
			case "delete_recheck":
				remote.changeOnRemove = true
			case "ledger":
				if _, err := r.exec(`UPDATE segment_archives SET etag='different-ledger' WHERE segment_id='changed'`); err != nil {
					t.Fatal(err)
				}
			}
			remote.objects[key] = obj
			result, err := r.CleanupRecordings(context.Background(), preview.PreviewToken, true)
			if change == "last_modified" {
				// Ledger-only previews bind key, size, ETag and version. A
				// timestamp-only metadata change preserves that object identity.
				if err != nil || result.DeletedCount != 1 || result.SkippedCount != 0 || result.FailedCount != 0 {
					t.Fatalf("unchanged object identity cleanup=%+v %v", result, err)
				}
				var count int
				if err := r.db.QueryRow(`SELECT COUNT(*) FROM segments`).Scan(&count); err != nil || count != 0 || len(remote.removed) != 1 {
					t.Fatalf("confirmed recording retained: count=%d err=%v", count, err)
				}
				if _, err := os.Stat(filepath.Join(r.dataRoot(), local)); !os.IsNotExist(err) {
					t.Fatalf("confirmed cache file retained: %v", err)
				}
				return
			}
			if err != nil || result.SkippedCount != 1 || result.DeletedCount != 0 || result.FailedCount != 0 {
				t.Fatalf("cleanup=%+v %v", result, err)
			}
			var count int
			r.db.QueryRow(`SELECT COUNT(*) FROM segments`).Scan(&count)
			if count != 1 || len(remote.removed) != 0 {
				t.Fatal("replaced object or index deleted")
			}
			if _, err := os.Stat(filepath.Join(r.dataRoot(), local)); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestRecordingCleanupRemoteMissingObjectReclaimsIndexAndLocalCache(t *testing.T) {
	for _, missingBeforePreview := range []bool{true, false} {
		t.Run(fmt.Sprintf("missing_before_preview_%v", missingBeforePreview), func(t *testing.T) {
			r, _ := newTestRecorder(t)
			remote := cleanupRemoteStore(r)
			local, key := cleanupArchivedSegment(t, r, remote, "missing-object", "cam1")
			if missingBeforePreview {
				delete(remote.objects, key)
			}
			preview, err := r.PreviewRecordingCleanup(context.Background(), 1, "")
			if err != nil || preview.CandidatesCount != 1 {
				t.Fatalf("preview=%+v %v", preview, err)
			}
			if preview.SizeBytes != 2048 || preview.TotalSizeBytes != 2048 {
				t.Fatalf("preview should report uploaded-ledger estimate: %+v", preview)
			}
			delete(remote.objects, key)
			result, err := r.CleanupRecordings(context.Background(), preview.PreviewToken, true)
			if err != nil || result.DeletedCount != 1 || result.FreedBytes != 0 {
				t.Fatalf("cleanup=%+v %v", result, err)
			}
			if _, err := os.Stat(filepath.Join(r.dataRoot(), local)); !os.IsNotExist(err) {
				t.Fatal("stale local cache remains", err)
			}
			for _, table := range []string{"segments", "segment_archives", "segment_archive_attempts"} {
				var count int
				r.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count)
				if count != 0 {
					t.Fatal(table, "stale rows remain")
				}
			}
		})
	}
}
func TestRecordingCleanupRemoteProtectsUnuploadedAndDifferentStorageArchives(t *testing.T) {
	r, _ := newTestRecorder(t)
	remote := cleanupRemoteStore(r)
	cleanupSegment(t, r, "not-uploaded", "cam1", time.Now().Add(-48*time.Hour).UnixMilli())
	_, key := cleanupArchivedSegment(t, r, remote, "old-bucket", "cam2")
	if _, err := r.exec(`UPDATE segment_archives SET storage_id='s3:previous-config'`); err != nil {
		t.Fatal(err)
	}
	preview, err := r.PreviewRecordingCleanup(context.Background(), 1, "")
	if err != nil || preview.CandidatesCount != 0 || preview.ProtectedCount != 2 || preview.TotalCandidatesCount != 0 || preview.TotalSizeBytes != 0 {
		t.Fatalf("preview=%+v %v", preview, err)
	}
	if len(remote.removed) != 0 {
		t.Fatal("deleted object belonging to a different store")
	}
	if _, ok := remote.objects[key]; !ok {
		t.Fatal("lost remote object")
	}
	// Reverting configuration to local must never silently discard remote ledgers.
	r.SetStorage(&recordingStorage{objects: map[string][]byte{}})
	preview, err = r.PreviewRecordingCleanup(context.Background(), 1, "cam2")
	if err != nil || preview.CandidatesCount != 0 || preview.ProtectedCount != 1 {
		t.Fatalf("local preview=%+v %v", preview, err)
	}
}
func TestRecordingCleanupRemoteDeleteStatFailureFailsClosed(t *testing.T) {
	r, _ := newTestRecorder(t)
	remote := cleanupRemoteStore(r)
	local, _ := cleanupArchivedSegment(t, r, remote, "stat-error", "cam1")
	remote.statErr = errors.New("object metadata unavailable")
	preview, err := r.PreviewRecordingCleanup(context.Background(), 1, "")
	if err != nil || preview.CandidatesCount != 1 {
		t.Fatalf("ledger-only preview=%+v err=%v", preview, err)
	}
	result, err := r.CleanupRecordings(context.Background(), preview.PreviewToken, true)
	if err != nil || result.FailedCount != 1 || result.DeletedCount != 0 {
		t.Fatalf("cleanup=%+v %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(r.dataRoot(), local)); err != nil {
		t.Fatal(err)
	}
	var count int
	r.db.QueryRow(`SELECT COUNT(*) FROM segment_archives`).Scan(&count)
	if count != 1 {
		t.Fatal("archive ledger lost")
	}
}
func TestRecordingCleanupRemoteRechecksStoreAndNewArchiveAfterPreview(t *testing.T) {
	for _, change := range []string{"storage", "upload"} {
		t.Run(change, func(t *testing.T) {
			r, _ := newTestRecorder(t)
			var preview RecordingCleanupPreview
			var err error
			if change == "storage" {
				remote := cleanupRemoteStore(r)
				cleanupArchivedSegment(t, r, remote, "changed-store", "cam1")
				preview, err = r.PreviewRecordingCleanup(context.Background(), 1, "")
				r.SetStorage(&cleanupObjectStorage{id: "s3:different-store", objects: map[string]storage.RecordingObject{}})
			} else {
				cleanupSegment(t, r, "new-upload", "cam1", time.Now().Add(-48*time.Hour).UnixMilli())
				preview, err = r.PreviewRecordingCleanup(context.Background(), 1, "")
				if _, e := r.exec(`INSERT INTO segment_archives(segment_id,storage_id,object_key,size_bytes,etag,version_id,archived_at) VALUES('new-upload','s3:new','videos/recordings/2026/12/01/00/cam1/new-upload.mp4',14,'new','',1)`); e != nil {
					t.Fatal(e)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			result, err := r.CleanupRecordings(context.Background(), preview.PreviewToken, true)
			if err != nil || result.SkippedCount != 1 || result.DeletedCount != 0 {
				t.Fatalf("cleanup=%+v %v", result, err)
			}
		})
	}
}

func TestRecordingCleanupRemoteBoundedBatchesContinue(t *testing.T) {
	r, _ := newTestRecorder(t)
	remote := cleanupRemoteStore(r)
	for i := 0; i < recordingRemoteCleanupLimit+1; i++ {
		cleanupArchivedSegment(t, r, remote, fmt.Sprintf("batch-%03d", i), "cam1")
	}
	preview, err := r.PreviewRecordingCleanup(context.Background(), 1, "")
	if err != nil || preview.CandidatesCount != recordingRemoteCleanupLimit || !preview.Partial || preview.TotalCandidatesCount != recordingRemoteCleanupLimit+1 || preview.TotalSizeBytes != int64((recordingRemoteCleanupLimit+1)*2048) {
		t.Fatalf("preview=%+v %v", preview, err)
	}
	result, err := r.CleanupRecordings(context.Background(), preview.PreviewToken, true)
	if err != nil || result.DeletedCount != recordingRemoteCleanupLimit || !result.Partial {
		t.Fatalf("cleanup=%+v %v", result, err)
	}
	preview, err = r.PreviewRecordingCleanup(context.Background(), 1, "")
	if err != nil || preview.CandidatesCount != 1 || preview.Partial || preview.TotalCandidatesCount != 1 || preview.TotalSizeBytes != 2048 {
		t.Fatalf("remaining=%+v %v", preview, err)
	}
}
func TestRecordingCleanupRemoteProtectsDirectArchivedObjectReferences(t *testing.T) {
	r, _ := newTestRecorder(t)
	cleanupBusinessTables(t, r)
	remote := cleanupRemoteStore(r)
	_, eventKey := cleanupArchivedSegment(t, r, remote, "event-reference", "cam1")
	_, calKey := cleanupArchivedSegment(t, r, remote, "cal-reference", "cam2")
	if _, err := r.exec(`INSERT INTO media_refs VALUES('event',?,'clip','event-id')`, eventKey); err != nil {
		t.Fatal(err)
	}
	if _, err := r.exec(`INSERT INTO calibrations VALUES(?)`, calKey); err != nil {
		t.Fatal(err)
	}
	preview, err := r.PreviewRecordingCleanup(context.Background(), 1, "")
	if err != nil || preview.CandidatesCount != 0 || preview.ProtectedCount != 2 || preview.TotalCandidatesCount != 0 || preview.TotalSizeBytes != 0 {
		t.Fatalf("preview=%+v %v", preview, err)
	}
	if len(remote.removed) != 0 {
		t.Fatal("deleted a referenced recording archive")
	}
}

func TestRecordingCleanupProtectionReferenceSetsKeepPathAndNullSemantics(t *testing.T) {
	for _, tc := range []struct {
		name, reference, calibration string
		protected                    bool
	}{
		{"unrelated and null references", "", "", false},
		{"event logical path", "logical", "", true},
		{"event current archive key", "archive", "", true},
		{"event historical archive key", "historical", "", true},
		{"calibration logical path", "logical", "direct", true},
		{"calibration current archive key", "archive", "direct", true},
		{"calibration historical archive key", "historical", "direct", true},
		{"calibration ref id", "archive", "ref_id", true},
		{"calibration media URL", "archive", "media_url", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := newTestRecorder(t)
			cleanupBusinessTables(t, r)
			remote := cleanupRemoteStore(r)
			logical, archive := cleanupArchivedSegment(t, r, remote, "referenced", "cam1")
			if _, err := r.exec(`INSERT INTO media_refs VALUES ('unrelated','other.mp4','clip','other'), ('null',NULL,'clip','other'); INSERT INTO calibrations VALUES (NULL), ('missing-ref')`); err != nil {
				t.Fatal(err)
			}
			reference := logical
			if tc.reference == "archive" {
				reference = archive
			} else if tc.reference == "historical" {
				reference = "segments/cam1/legacy-layout.mp4"
				if _, err := r.exec(`UPDATE segment_archives SET object_key = ? WHERE segment_id = 'referenced'`, reference); err != nil {
					t.Fatal(err)
				}
			}
			if tc.reference != "" {
				if tc.calibration == "direct" {
					if _, err := r.exec(`INSERT INTO calibrations VALUES (?)`, reference); err != nil {
						t.Fatal(err)
					}
				} else {
					kind, businessID := "clip", "event-id"
					if tc.calibration != "" {
						kind, businessID = "segment", ""
					}
					if _, err := r.exec(`INSERT INTO media_refs VALUES ('selected', ?, ?, ?)`, reference, kind, businessID); err != nil {
						t.Fatal(err)
					}
					if tc.calibration != "" {
						ref := "selected"
						if tc.calibration == "media_url" {
							ref = "/api/media/selected"
						}
						if _, err := r.exec(`INSERT INTO calibrations VALUES (?)`, ref); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			var protected bool
			predicate := (recordingProtection{refs: true, calibrations: true, jobs: true}).predicate()
			if err := r.db.QueryRow(`SELECT ` + predicate + ` FROM segments g WHERE g.segment_id = 'referenced'`).Scan(&protected); err != nil || protected != tc.protected {
				t.Fatalf("protected=%t, want=%t, err=%v", protected, tc.protected, err)
			}
		})
	}
}

func TestRecordingCleanupRemoteRejectsLedgerPointingToAnotherRecording(t *testing.T) {
	r, _ := newTestRecorder(t)
	remote := cleanupRemoteStore(r)
	_, key := cleanupArchivedSegment(t, r, remote, "wrong-key", "cam1")
	otherKey := strings.Replace(key, "/cam1/", "/cam2/", 1)
	object := remote.objects[key]
	object.Key = otherKey
	remote.objects[otherKey] = object
	if _, err := r.exec(`UPDATE segment_archives SET object_key=? WHERE segment_id='wrong-key'`, otherKey); err != nil {
		t.Fatal(err)
	}
	preview, err := r.PreviewRecordingCleanup(context.Background(), 1, "")
	if err != nil || preview.CandidatesCount != 0 || preview.ProtectedCount != 1 {
		t.Fatalf("preview=%+v %v", preview, err)
	}
}
