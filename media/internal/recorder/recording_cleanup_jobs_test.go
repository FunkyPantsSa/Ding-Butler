package recorder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/storage"
	"github.com/google/uuid"
)

func waitRecordingCleanupJob(t *testing.T, r *Recorder, id string, ready func(RecordingCleanupJob) bool) RecordingCleanupJob {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	var last RecordingCleanupJob
	for {
		job, err := r.GetRecordingCleanupJob(ctx, id)
		if err != nil {
			t.Fatalf("read cleanup job: %v (last=%+v)", err, last)
		}
		last = job
		if ready(job) {
			return job
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("cleanup job did not reach expected state: %+v", last)
		}
	}
}

func recordingCleanupJobTerminal(j RecordingCleanupJob) bool {
	return j.State != "queued" && j.State != "running" && j.State != "cancelling"
}

type controlledCleanupJobStorage struct {
	*cleanupObjectStorage
	entered chan storage.RecordingObject
	replies chan error
	calls   atomic.Int32
}

func newControlledCleanupJobStorage(t *testing.T, r *Recorder) *controlledCleanupJobStorage {
	t.Helper()
	s := &controlledCleanupJobStorage{
		cleanupObjectStorage: &cleanupObjectStorage{id: "s3:cleanup-job-test", objects: map[string]storage.RecordingObject{}},
		entered:              make(chan storage.RecordingObject, 16),
		replies:              make(chan error, 16),
	}
	r.SetStorage(s)
	// Release a blocked object even if an assertion fails, before Recorder.Close.
	t.Cleanup(func() { close(s.replies) })
	return s
}

func (s *controlledCleanupJobStorage) RemoveRecording(ctx context.Context, object storage.RecordingObject) error {
	s.calls.Add(1)
	s.entered <- object
	select {
	case err := <-s.replies:
		if err != nil {
			return err
		}
		return s.cleanupObjectStorage.RemoveRecording(ctx, object)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func nextCleanupJobObject(t *testing.T, s *controlledCleanupJobStorage) storage.RecordingObject {
	t.Helper()
	select {
	case object := <-s.entered:
		return object
	case <-time.After(3 * time.Second):
		t.Fatal("background cleanup did not attempt the expected object")
		return storage.RecordingObject{}
	}
}

func TestRecordingCleanupJobRunsWithoutHTTPContextAndSubmissionIsIdempotent(t *testing.T) {
	r, _ := newTestRecorder(t)
	cleanupSegment(t, r, "background", "cam1", time.Now().Add(-48*time.Hour).UnixMilli())
	preview, err := r.PreviewAllRecordingCleanupHours(context.Background(), 25, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	r.segmentFilesMu.RLock()
	locked := true
	defer func() {
		if locked {
			r.segmentFilesMu.RUnlock()
		}
	}()
	requestCtx, cancelRequest := context.WithCancel(context.Background())
	job, err := r.StartRecordingCleanupJob(requestCtx, preview.PreviewToken, true)
	if err != nil {
		t.Fatal(err)
	}
	cancelRequest()
	if job.State != "queued" || job.TotalCount != 1 || job.RetainHours != 25 || job.BeforeMS != preview.BeforeMS || job.StreamID != "cam1" {
		t.Fatalf("unexpected admitted job: %+v", job)
	}
	const attempts = 12
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			retried, err := r.StartRecordingCleanupJob(context.Background(), preview.PreviewToken, true)
			if err != nil || retried.ID != job.ID {
				t.Errorf("idempotent retry=%+v err=%v", retried, err)
			}
		}()
	}
	wg.Wait()
	if _, err := r.StartRecordingCleanupJob(context.Background(), preview.PreviewToken, false); !errors.Is(err, ErrRecordingCleanupRequest) {
		t.Fatalf("false confirmation accepted for an already submitted token: %v", err)
	}
	r.segmentFilesMu.RUnlock()
	locked = false
	final := waitRecordingCleanupJob(t, r, job.ID, recordingCleanupJobTerminal)
	if final.State != "completed" || final.ProcessedCount != 1 || final.DeletedCount != 1 || final.RemainingCount != 0 || final.FailedCount != 0 || final.FinishedAt == 0 || final.FreedBytes != 14 {
		t.Fatalf("request cancellation affected background execution: %+v", final)
	}
	items, err := r.ListRecordingCleanupJobs(context.Background())
	if err != nil || len(items) != 1 || items[0].ID != job.ID {
		t.Fatalf("duplicate jobs or missing history: %+v %v", items, err)
	}
}

func TestRecordingCleanupJobConcurrentDatabaseClaimAndLegacyConflictKeepTokens(t *testing.T) {
	root := t.TempDir()
	r1, _ := newTestRecorderAt(t, root)
	r2, _ := newTestRecorderAt(t, root)
	cleanupSegment(t, r1, "claim", "cam1", time.Now().Add(-48*time.Hour).UnixMilli())
	ctx := context.Background()
	p1, err := r1.PreviewAllRecordingCleanupHours(ctx, 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	p2, err := r2.PreviewAllRecordingCleanupHours(ctx, 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	r1.segmentFilesMu.RLock()
	r2.segmentFilesMu.RLock()
	defer r1.segmentFilesMu.RUnlock()
	defer r2.segmentFilesMu.RUnlock()
	type submitted struct {
		r     *Recorder
		token string
		job   RecordingCleanupJob
		err   error
	}
	start := make(chan struct{})
	replies := make(chan submitted, 2)
	for _, item := range []submitted{{r: r1, token: p1.PreviewToken}, {r: r2, token: p2.PreviewToken}} {
		go func(item submitted) {
			<-start
			item.job, item.err = item.r.StartRecordingCleanupJob(ctx, item.token, true)
			replies <- item
		}(item)
	}
	close(start)
	one, two := <-replies, <-replies
	winner, loser := one, two
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || !errors.Is(loser.err, ErrRecordingCleanupConflict) {
		t.Fatalf("database did not enforce a single active job: one=%+v two=%+v", one, two)
	}
	if _, err := loser.r.CleanupRecordings(ctx, loser.token, true); !errors.Is(err, ErrRecordingCleanupConflict) {
		t.Fatalf("legacy synchronous cleanup bypassed the job claim: %v", err)
	}
	loser.r.recordingCleanupMu.Lock()
	_, pending := loser.r.recordingCleanupPlans[loser.token]
	loser.r.recordingCleanupMu.Unlock()
	if !pending {
		t.Fatal("job or synchronous conflict consumed the other preview token")
	}
	// Even a process with no in-memory copy of the consumed token returns its job.
	retried, err := loser.r.StartRecordingCleanupJob(ctx, winner.token, true)
	if err != nil || retried.ID != winner.job.ID {
		t.Fatalf("cross-process idempotency failed: %+v %v", retried, err)
	}
	if _, err := winner.r.CancelRecordingCleanupJob(ctx, winner.job.ID); err != nil {
		t.Fatal(err)
	}
	final := waitRecordingCleanupJob(t, winner.r, winner.job.ID, recordingCleanupJobTerminal)
	if final.State != "cancelled" || final.ProcessedCount != 0 || final.RemainingCount != 1 {
		t.Fatalf("queued/lock-wait cancellation=%+v", final)
	}
	// A conflict did not consume the snapshot: it can now be confirmed once.
	job, err := loser.r.StartRecordingCleanupJob(ctx, loser.token, true)
	if err != nil {
		t.Fatalf("conflicted token cannot be used after cancellation: %v", err)
	}
	if _, err := loser.r.CancelRecordingCleanupJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	waitRecordingCleanupJob(t, loser.r, job.ID, recordingCleanupJobTerminal)
}

func TestRecordingCleanupJobAdmissionRacingLegacyLockWaitRestoresUnattemptedToken(t *testing.T) {
	root := t.TempDir()
	legacy, _ := newTestRecorderAt(t, root)
	background, _ := newTestRecorderAt(t, root)
	cleanupSegment(t, legacy, "legacy-admission-race", "cam1", time.Now().Add(-48*time.Hour).UnixMilli())
	ctx := context.Background()
	preview, err := legacy.PreviewAllRecordingCleanupHours(ctx, 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	jobPreview, err := background.PreviewAllRecordingCleanupHours(ctx, 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	legacy.segmentFilesMu.RLock()
	legacyLocked := true
	defer func() {
		if legacyLocked {
			legacy.segmentFilesMu.RUnlock()
		}
	}()
	background.segmentFilesMu.RLock()
	defer background.segmentFilesMu.RUnlock()
	result := make(chan error, 1)
	go func() {
		_, err := legacy.CleanupRecordings(ctx, preview.PreviewToken, true)
		result <- err
	}()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		legacy.recordingCleanupMu.Lock()
		_, pending := legacy.recordingCleanupPlans[preview.PreviewToken]
		legacy.recordingCleanupMu.Unlock()
		if !pending {
			break
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatal("synchronous cleanup did not reach its file-lock wait")
		}
	}
	job, err := background.StartRecordingCleanupJob(ctx, jobPreview.PreviewToken, true)
	if err != nil {
		t.Fatal(err)
	}
	legacy.segmentFilesMu.RUnlock()
	legacyLocked = false
	select {
	case err := <-result:
		if !errors.Is(err, ErrRecordingCleanupConflict) {
			t.Fatalf("legacy cleanup crossed the new SQL job claim: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("legacy cleanup did not observe the SQL job claim")
	}
	legacy.recordingCleanupMu.Lock()
	_, pending := legacy.recordingCleanupPlans[preview.PreviewToken]
	legacy.recordingCleanupMu.Unlock()
	if !pending {
		t.Fatal("racing job admission consumed an unattempted synchronous token")
	}
	if _, err := background.CancelRecordingCleanupJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	waitRecordingCleanupJob(t, background, job.ID, recordingCleanupJobTerminal)
	cleanup, err := legacy.CleanupRecordings(ctx, preview.PreviewToken, true)
	if err != nil || cleanup.DeletedCount != 1 {
		t.Fatalf("restored legacy token was not usable: %+v %v", cleanup, err)
	}
}

func TestRecordingCleanupJobCancelWaitsForCurrentObjectIncludingLastObject(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run(fmt.Sprintf("objects_%d", count), func(t *testing.T) {
			r, _ := newTestRecorder(t)
			remote := newControlledCleanupJobStorage(t, r)
			for i := 0; i < count; i++ {
				cleanupArchivedSegment(t, r, remote.cleanupObjectStorage, fmt.Sprintf("cancel-%d", i), "cam1")
			}
			preview, err := r.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1")
			if err != nil {
				t.Fatal(err)
			}
			job, err := r.StartRecordingCleanupJob(context.Background(), preview.PreviewToken, true)
			if err != nil {
				t.Fatal(err)
			}
			nextCleanupJobObject(t, remote)
			// Reads must remain usable while the current SQLite write transaction
			// is waiting on remote I/O.
			queryCtx, cancelQuery := context.WithTimeout(context.Background(), 300*time.Millisecond)
			current, err := r.GetRecordingCleanupJob(queryCtx, job.ID)
			cancelQuery()
			if err != nil || current.State != "running" || current.ProcessedCount != 0 {
				t.Fatalf("status blocked behind deletion: %+v %v", current, err)
			}
			cancelled := make(chan error, 1)
			go func() {
				_, err := r.CancelRecordingCleanupJob(context.Background(), job.ID)
				cancelled <- err
			}()
			deadline := time.NewTimer(2 * time.Second)
			defer deadline.Stop()
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			for !r.recordingCleanupLocallyCancelled(job.ID) {
				select {
				case <-ticker.C:
				case <-deadline.C:
					t.Fatal("cancel did not signal the worker before waiting for SQLite")
				}
			}
			if remote.calls.Load() != 1 {
				t.Fatal("cleanup advanced past the blocked current object")
			}
			remote.replies <- nil
			select {
			case err := <-cancelled:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("cancel did not persist after current object completed")
			}
			final := waitRecordingCleanupJob(t, r, job.ID, recordingCleanupJobTerminal)
			if final.State != "cancelled" || final.ProcessedCount != 1 || final.DeletedCount != 1 || final.RemainingCount != count-1 || remote.calls.Load() != 1 {
				t.Fatalf("cancel raced last-object completion or advanced past boundary: %+v calls=%d", final, remote.calls.Load())
			}
		})
	}
}

func TestRecordingCleanupJobCrossInstanceCancelRetriesSQLiteBusyAndStopsNextObject(t *testing.T) {
	root := t.TempDir()
	owner, _ := newTestRecorderAt(t, root)
	remote := newControlledCleanupJobStorage(t, owner)
	for i := 0; i < 2; i++ {
		cleanupArchivedSegment(t, owner, remote.cleanupObjectStorage, fmt.Sprintf("foreign-cancel-%d", i), "cam1")
	}
	other, _ := newTestRecorderAt(t, root)
	other.db.SetMaxOpenConns(1)
	if _, err := other.db.Exec(`PRAGMA busy_timeout=15`); err != nil {
		t.Fatal(err)
	}
	preview, err := owner.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	job, err := owner.StartRecordingCleanupJob(context.Background(), preview.PreviewToken, true)
	if err != nil {
		t.Fatal(err)
	}
	nextCleanupJobObject(t, remote)
	requestCtx, cancelRequest := context.WithCancel(context.Background())
	defer cancelRequest()
	cancelDone := make(chan error, 1)
	started := make(chan struct{})
	go func() {
		close(started)
		_, err := other.CancelRecordingCleanupJob(requestCtx, job.ID)
		cancelDone <- err
	}()
	<-started
	// Force many BUSY responses; a browser disconnect after dispatch must not
	// abandon the already-authorized cancellation while its writer is queued.
	disconnect := time.AfterFunc(50*time.Millisecond, cancelRequest)
	defer disconnect.Stop()
	select {
	case err := <-cancelDone:
		t.Fatalf("cancel returned before the current object's writer released: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	remote.replies <- nil
	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatalf("cross-instance cancel did not retry BUSY: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cross-instance cancel did not finish after the current object")
	}
	final := waitRecordingCleanupJob(t, owner, job.ID, recordingCleanupJobTerminal)
	if final.State != "cancelled" || final.ProcessedCount != 1 || final.DeletedCount != 1 || final.RemainingCount != 1 || remote.calls.Load() != 1 {
		t.Fatalf("foreign cancel advanced beyond the current object: %+v calls=%d", final, remote.calls.Load())
	}
	var timeout int
	if err := other.db.QueryRow(`PRAGMA busy_timeout`).Scan(&timeout); err != nil || timeout != 15 {
		t.Fatalf("cancel changed the pooled connection busy timeout: %d %v", timeout, err)
	}
}

func TestRecordingCleanupJobFailuresAdvanceAndProgressAndHistoryStayReadable(t *testing.T) {
	r, _ := newTestRecorder(t)
	cleanupBusinessTables(t, r)
	remote := newControlledCleanupJobStorage(t, r)
	failedLocal, _ := cleanupArchivedSegment(t, r, remote.cleanupObjectStorage, "failure-first", "cam1")
	cleanupArchivedSegment(t, r, remote.cleanupObjectStorage, "success-second", "cam1")
	if _, err := r.exec(`INSERT INTO media_refs VALUES ('temp',?,'segment','')`, failedLocal); err != nil {
		t.Fatal(err)
	}
	preview, err := r.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	job, err := r.StartRecordingCleanupJob(context.Background(), preview.PreviewToken, true)
	if err != nil {
		t.Fatal(err)
	}
	nextCleanupJobObject(t, remote)
	remote.replies <- errors.New("private credential and object-service failure")
	nextCleanupJobObject(t, remote)
	current, err := r.GetRecordingCleanupJob(context.Background(), job.ID)
	if err != nil || current.ProcessedCount != 1 || current.FailedCount != 1 || current.DeletedCount != 0 || current.RemainingCount != 1 {
		t.Fatalf("failure did not advance the frozen snapshot: %+v %v", current, err)
	}
	items, err := r.ListRecordingCleanupJobs(context.Background())
	if err != nil || len(items) != 1 || items[0].ProcessedCount != 1 {
		t.Fatalf("active history unavailable: %+v %v", items, err)
	}
	remote.replies <- nil
	final := waitRecordingCleanupJob(t, r, job.ID, recordingCleanupJobTerminal)
	if final.State != "completed_with_errors" || final.ProcessedCount != 2 || final.FailedCount != 1 || final.DeletedCount != 1 || final.RemainingCount != 0 || final.FreedBytes != 2048 || final.Error == "" || strings.Contains(final.Error, "private") || remote.calls.Load() != 2 {
		t.Fatalf("failure was retried, lost or leaked: %+v calls=%d", final, remote.calls.Load())
	}
	var refs, segments int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM media_refs`).Scan(&refs); err != nil {
		t.Fatal(err)
	}
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM segments`).Scan(&segments); err != nil || refs != 1 || segments != 1 {
		t.Fatalf("failed deletion did not preserve refs/index: refs=%d segments=%d err=%v", refs, segments, err)
	}
	if _, err := os.Stat(filepath.Join(r.dataRoot(), failedLocal)); err != nil {
		t.Fatal("failed deletion removed local cache", err)
	}
}

func TestRecordingCleanupJobSnapshotNeverExpandsAndRechecksAllIdentities(t *testing.T) {
	r, _ := newTestRecorder(t)
	cleanupBusinessTables(t, r)
	remote := cleanupRemoteStore(r)
	for _, id := range []string{"delete", "file-changed", "new-reference", "object-changed"} {
		cleanupArchivedSegment(t, r, remote, id, "cam1")
	}
	protected, _ := cleanupArchivedSegment(t, r, remote, "initially-protected", "cam1")
	other, _ := cleanupArchivedSegment(t, r, remote, "other-camera", "cam2")
	if _, err := r.exec(`INSERT INTO media_refs VALUES ('original',?,'clip','event')`, protected); err != nil {
		t.Fatal(err)
	}
	preview, err := r.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1")
	if err != nil || preview.CandidatesCount != 4 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	r.segmentFilesMu.RLock()
	locked := true
	defer func() {
		if locked {
			r.segmentFilesMu.RUnlock()
		}
	}()
	job, err := r.StartRecordingCleanupJob(context.Background(), preview.PreviewToken, true)
	if err != nil {
		t.Fatal(err)
	}
	waitRecordingCleanupJob(t, r, job.ID, func(j RecordingCleanupJob) bool { return j.State == "running" })
	late, _ := cleanupArchivedSegment(t, r, remote, "added-after-confirmation", "cam1")
	if _, err := r.exec(`DELETE FROM media_refs WHERE ref_id='original'`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.exec(`INSERT INTO media_refs VALUES ('new','segments/cam1/new-reference.mp4','clip','event')`); err != nil {
		t.Fatal(err)
	}
	changedFile := filepath.Join(r.dataRoot(), "segments/cam1/file-changed.mp4")
	if err := os.WriteFile(changedFile, []byte("different local identity"), 0o600); err != nil {
		t.Fatal(err)
	}
	remote.mu.Lock()
	for key, object := range remote.objects {
		if strings.HasSuffix(key, "/object-changed.mp4") {
			object.VersionID = "new-version"
			remote.objects[key] = object
		}
	}
	remote.mu.Unlock()
	r.segmentFilesMu.RUnlock()
	locked = false
	final := waitRecordingCleanupJob(t, r, job.ID, recordingCleanupJobTerminal)
	if final.State != "completed" || final.TotalCount != 4 || final.ProcessedCount != 4 || final.DeletedCount != 1 || final.SkippedCount != 3 || final.FailedCount != 0 {
		t.Fatalf("snapshot expanded or identity/protection was bypassed: %+v", final)
	}
	for _, key := range []string{protected, other, late, "segments/cam1/file-changed.mp4", "segments/cam1/new-reference.mp4", "segments/cam1/object-changed.mp4"} {
		if _, err := os.Stat(filepath.Join(r.dataRoot(), key)); err != nil {
			t.Fatalf("unconfirmed or protected recording removed: %s: %v", key, err)
		}
	}
}

func TestRecordingCleanupJobCloseWaitsForObjectAndRestartNeverResumes(t *testing.T) {
	root := t.TempDir()
	r, _ := newTestRecorderAt(t, root)
	remote := newControlledCleanupJobStorage(t, r)
	for i := 0; i < 2; i++ {
		cleanupArchivedSegment(t, r, remote.cleanupObjectStorage, fmt.Sprintf("shutdown-%d", i), "cam1")
	}
	preview, err := r.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	job, err := r.StartRecordingCleanupJob(context.Background(), preview.PreviewToken, true)
	if err != nil {
		t.Fatal(err)
	}
	nextCleanupJobObject(t, remote)
	closed := make(chan error, 1)
	go func() { closed <- r.Close() }()
	select {
	case <-r.shutdownCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("Close did not signal shutdown")
	}
	select {
	case err := <-closed:
		t.Fatalf("Close returned before the current object completed: %v", err)
	default:
	}
	remote.replies <- nil
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not wait for and finish its cleanup worker")
	}
	r2, _ := newTestRecorderAt(t, root)
	final, err := r2.GetRecordingCleanupJob(context.Background(), job.ID)
	if err != nil || final.State != "interrupted" || final.ProcessedCount != 1 || final.DeletedCount != 1 || final.RemainingCount != 1 || !strings.Contains(final.Error, "preview again") || remote.calls.Load() != 1 {
		t.Fatalf("shutdown history=%+v err=%v calls=%d", final, err, remote.calls.Load())
	}
	retried, err := r2.StartRecordingCleanupJob(context.Background(), preview.PreviewToken, true)
	if err != nil || retried.ID != job.ID || retried.State != "interrupted" {
		t.Fatalf("restarting or POST retry resumed deletion: %+v %v", retried, err)
	}
	var remaining int
	if err := r2.db.QueryRow(`SELECT COUNT(*) FROM segments`).Scan(&remaining); err != nil || remaining != 1 {
		t.Fatalf("restart removed unattempted recordings: %d %v", remaining, err)
	}
}

func TestRecordingCleanupJobStartupPreservesLiveOwnerAndExpiredOwnerCannotContinue(t *testing.T) {
	root := t.TempDir()
	r, _ := newTestRecorderAt(t, root)
	key := cleanupSegment(t, r, "owner-fenced", "cam1", time.Now().Add(-48*time.Hour).UnixMilli())
	preview, err := r.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	r.segmentFilesMu.RLock()
	locked := true
	defer func() {
		if locked {
			r.segmentFilesMu.RUnlock()
		}
	}()
	job, err := r.StartRecordingCleanupJob(context.Background(), preview.PreviewToken, true)
	if err != nil {
		t.Fatal(err)
	}
	waitRecordingCleanupJob(t, r, job.ID, func(j RecordingCleanupJob) bool { return j.State == "running" })
	r2, _ := newTestRecorderAt(t, root)
	live, err := r2.GetRecordingCleanupJob(context.Background(), job.ID)
	if err != nil || live.State != "running" {
		t.Fatalf("second instance interrupted live owner: %+v %v", live, err)
	}
	if _, err := r2.exec(`UPDATE recording_cleanup_jobs SET lease_until=0 WHERE id=?`, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.refreshRecordingCleanupJob(context.Background(), job.ID); !errors.Is(err, errRecordingCleanupJobLost) {
		t.Fatalf("expired owner renewed its lease: %v", err)
	}
	if err := r2.maintainRecordingCleanupJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.segmentFilesMu.RUnlock()
	locked = false
	final := waitRecordingCleanupJob(t, r2, job.ID, recordingCleanupJobTerminal)
	if final.State != "interrupted" || final.ProcessedCount != 0 || final.RemainingCount != 1 {
		t.Fatalf("expired job was resumed or reclassified: %+v", final)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r2.dataRoot(), key)); err != nil {
		t.Fatal("expired owner deleted its old snapshot", err)
	}
	// Startup itself recovers an already-expired foreign row and never loads
	// candidates. A new preview, not recovery, is required for further work.
	if _, err := r2.exec(`UPDATE recording_cleanup_jobs SET state='queued', owner='crashed-process', lease_until=0 WHERE id=?`, job.ID); err != nil {
		t.Fatal(err)
	}
	r3, _ := newTestRecorderAt(t, root)
	recovered, err := r3.GetRecordingCleanupJob(context.Background(), job.ID)
	if err != nil || recovered.State != "interrupted" || recovered.FinishedAt == 0 {
		t.Fatalf("startup did not interrupt expired foreign job: %+v %v", recovered, err)
	}
}

func TestRecordingCleanupJobTaskFailureDoesNotCountUnattemptedCandidates(t *testing.T) {
	r, _ := newTestRecorder(t)
	for i := 0; i < 3; i++ {
		cleanupSegment(t, r, fmt.Sprintf("database-failure-%d", i), "cam1", time.Now().Add(-48*time.Hour).UnixMilli())
	}
	preview, err := r.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.exec(`CREATE TABLE media_refs (wrong_column TEXT)`); err != nil {
		t.Fatal(err)
	}
	job, err := r.StartRecordingCleanupJob(context.Background(), preview.PreviewToken, true)
	if err != nil {
		t.Fatal(err)
	}
	final := waitRecordingCleanupJob(t, r, job.ID, recordingCleanupJobTerminal)
	if final.State != "failed" || final.ProcessedCount != 0 || final.DeletedCount != 0 || final.FailedCount != 0 || final.RemainingCount != 3 || final.Error == "" || strings.Contains(final.Error, "wrong_column") {
		t.Fatalf("task-level error counted unattempted items or exposed SQL: %+v", final)
	}
	var remaining int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM segments`).Scan(&remaining); err != nil || remaining != 3 {
		t.Fatalf("reference query failed open: %d %v", remaining, err)
	}
}

func TestRecordingCleanupJobEmptySnapshotAndBoundedPersistentHistory(t *testing.T) {
	root := t.TempDir()
	r, _ := newTestRecorderAt(t, root)
	preview, err := r.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	key := cleanupSegment(t, r, "after-empty-preview", "cam1", time.Now().Add(-48*time.Hour).UnixMilli())
	job, err := r.StartRecordingCleanupJob(context.Background(), preview.PreviewToken, true)
	if err != nil {
		t.Fatal(err)
	}
	final := waitRecordingCleanupJob(t, r, job.ID, recordingCleanupJobTerminal)
	if final.State != "completed" || final.TotalCount != 0 || final.DeletedCount != 0 {
		t.Fatalf("empty frozen snapshot was queried again: %+v", final)
	}
	if _, err := os.Stat(filepath.Join(r.dataRoot(), key)); err != nil {
		t.Fatal(err)
	}
	tx, err := r.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	now := time.Now()
	for i := 0; i < 125; i++ {
		id := uuid.NewString()
		created := now.Add(-time.Duration(i+1) * time.Second).UnixMilli()
		if i == 124 {
			created = now.Add(-31 * 24 * time.Hour).UnixMilli()
		}
		if _, err := tx.Exec(`INSERT INTO recording_cleanup_jobs (id,token_hash,state,owner,lease_until,stream_id,retain_hours,before_ms,created_at,updated_at,finished_at,total_count,remaining_count) VALUES (?,?,'completed','old-owner',0,'cam1',1,0,?,?,?,0,0)`, id, id, created, created, created); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := r.maintainRecordingCleanupJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM recording_cleanup_jobs`).Scan(&count); err != nil || count != recordingCleanupJobHistory {
		t.Fatalf("unbounded persistent history: count=%d err=%v", count, err)
	}
	items, err := r.ListRecordingCleanupJobs(context.Background())
	if err != nil || len(items) != 20 || items[0].ID != job.ID {
		t.Fatalf("recent history=%+v err=%v", items, err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r2, _ := newTestRecorderAt(t, root)
	persisted, err := r2.GetRecordingCleanupJob(context.Background(), job.ID)
	if err != nil || persisted.State != "completed" {
		t.Fatalf("completed history lost after restart: %+v %v", persisted, err)
	}
	if _, err := r2.GetRecordingCleanupJob(context.Background(), uuid.NewString()); !errors.Is(err, ErrRecordingCleanupJob) {
		t.Fatalf("unknown ID error=%v", err)
	}
	if _, err := r2.GetRecordingCleanupJob(context.Background(), "../segments"); !errors.Is(err, ErrRecordingCleanupRequest) {
		t.Fatalf("unsafe ID accepted: %v", err)
	}
}
