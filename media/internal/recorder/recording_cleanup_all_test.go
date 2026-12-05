package recorder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecordingCleanupAllRemoteContinuesPastFailuresWithSingleUseTokens(t *testing.T) {
	r, _ := newTestRecorder(t)
	remote := cleanupRemoteStore(r)
	const count = 1003
	for i := 0; i < count; i++ {
		cleanupArchivedSegment(t, r, remote, fmt.Sprintf("all-%04d", i), "cam1")
	}
	ctx := context.Background()
	preview, err := r.PreviewAllRecordingCleanupHours(ctx, 24, "cam1")
	if err != nil || !preview.AllBatches || preview.Partial || preview.CandidatesCount != count || preview.SizeBytes != count*2048 {
		t.Fatalf("full preview=%+v err=%v", preview, err)
	}
	plan := r.recordingCleanupPlans[preview.PreviewToken]
	plan.expires = time.Now().Add(time.Second)
	r.recordingCleanupPlans[preview.PreviewToken] = plan
	remote.removeErr = errors.New("temporary remote failure")
	token, remaining := preview.PreviewToken, count
	seen := map[string]bool{token: true}
	var deleted, failed, batches int
	var freed int64
	for token != "" {
		if _, err := r.CleanupRecordings(ctx, token, false); !errors.Is(err, ErrRecordingCleanupRequest) {
			t.Fatalf("missing confirmation accepted: %v", err)
		}
		result, err := r.CleanupRecordings(ctx, token, true)
		if err != nil {
			t.Fatal(err)
		}
		batches++
		processed := result.DeletedCount + result.SkippedCount + result.FailedCount
		if processed < 1 || processed > recordingRemoteCleanupLimit || result.RemainingCount != remaining-processed {
			t.Fatalf("invalid progress: remaining=%d result=%+v", remaining, result)
		}
		if _, err := r.CleanupRecordings(ctx, token, true); !errors.Is(err, ErrRecordingCleanupPreview) {
			t.Fatalf("consumed token accepted: %v", err)
		}
		deleted += result.DeletedCount
		failed += result.FailedCount
		freed += result.FreedBytes
		remaining = result.RemainingCount
		if result.NextPreviewToken != "" {
			if seen[result.NextPreviewToken] || !result.Partial || remaining == 0 {
				t.Fatalf("invalid continuation: %+v", result)
			}
			seen[result.NextPreviewToken] = true
			next := r.recordingCleanupPlans[result.NextPreviewToken]
			if next.cutoff != preview.BeforeMS || next.streamID != "cam1" || time.Until(next.expires) < 4*time.Minute {
				t.Fatalf("continuation changed scope or did not renew expiry: %+v", next)
			}
		} else if remaining != 0 || result.Partial {
			t.Fatalf("unfinished cleanup lacks continuation: %+v", result)
		}
		remote.removeErr = nil
		token = result.NextPreviewToken
	}
	if batches != 3 || deleted != count-recordingRemoteCleanupLimit || failed != recordingRemoteCleanupLimit || freed != int64(deleted*2048) {
		t.Fatalf("batches=%d deleted=%d failed=%d freed=%d", batches, deleted, failed, freed)
	}
	var retained int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM segments`).Scan(&retained); err != nil || retained != failed || len(remote.objects) != failed {
		t.Fatalf("failed items must remain retryable: rows=%d objects=%d err=%v", retained, len(remote.objects), err)
	}
}

func TestRecordingCleanupAllSnapshotNeverExpandsAndRechecksProtectionAndIdentity(t *testing.T) {
	r, _ := newTestRecorder(t)
	cleanupBusinessTables(t, r)
	remote := cleanupRemoteStore(r)
	for i := 0; i < 3; i++ {
		cleanupArchivedSegment(t, r, remote, fmt.Sprintf("frozen-%d", i), "cam1")
	}
	initiallyProtected, _ := cleanupArchivedSegment(t, r, remote, "initially-protected", "cam1")
	if _, err := r.exec(`INSERT INTO media_refs VALUES('initial-protection',?,'clip','event')`, initiallyProtected); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	preview, err := r.PreviewAllRecordingCleanupHours(ctx, 24, "cam1")
	if err != nil || preview.CandidatesCount != 3 || preview.ProtectedCount != 1 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	plan := r.recordingCleanupPlans[preview.PreviewToken]
	plan.batchLimit = 1
	protected := plan.candidates[1]
	changed := plan.candidates[2]
	r.recordingCleanupPlans[preview.PreviewToken] = plan
	first, err := r.CleanupRecordings(ctx, preview.PreviewToken, true)
	if err != nil || first.DeletedCount != 1 || first.RemainingCount != 2 || first.NextPreviewToken == "" {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	late, _ := cleanupArchivedSegment(t, r, remote, "late-old-recording", "cam1")
	if _, err := r.exec(`DELETE FROM media_refs WHERE ref_id = 'initial-protection'`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.exec(`INSERT INTO media_refs VALUES('new-protection',?,'clip','event')`, protected.Path); err != nil {
		t.Fatal(err)
	}
	object := remote.objects[changed.archive.ObjectKey]
	object.ETag = "replacement"
	remote.objects[object.Key] = object
	token := first.NextPreviewToken
	var skipped int
	for token != "" {
		result, err := r.CleanupRecordings(ctx, token, true)
		if err != nil || result.DeletedCount != 0 || result.FailedCount != 0 {
			t.Fatalf("changed snapshot cleanup=%+v err=%v", result, err)
		}
		skipped += result.SkippedCount
		token = result.NextPreviewToken
	}
	if skipped != 2 {
		t.Fatalf("skipped=%d", skipped)
	}
	for _, key := range []string{initiallyProtected, protected.Path, changed.Path, late} {
		if _, err := os.Stat(filepath.Join(r.dataRoot(), key)); err != nil {
			t.Fatalf("unconfirmed, referenced or changed file removed: %s: %v", key, err)
		}
	}
	var retained int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM segments`).Scan(&retained); err != nil || retained != 4 {
		t.Fatalf("retained=%d err=%v", retained, err)
	}
}

func TestRecordingCleanupAllLocalScopeAndEmptySnapshot(t *testing.T) {
	r, _ := newTestRecorder(t)
	ctx := context.Background()
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	empty, err := r.PreviewAllRecordingCleanupHours(ctx, 1, "cam1")
	if err != nil || empty.CandidatesCount != 0 || !empty.AllBatches {
		t.Fatalf("empty=%+v err=%v", empty, err)
	}
	cleanupSegment(t, r, "created-after-empty-preview", "cam1", old)
	result, err := r.CleanupRecordings(ctx, empty.PreviewToken, true)
	if err != nil || result.DeletedCount != 0 || result.RemainingCount != 0 || result.NextPreviewToken != "" {
		t.Fatalf("empty snapshot rescanned: %+v err=%v", result, err)
	}
	other := cleanupSegment(t, r, "other-camera", "cam2", old)
	recent := cleanupSegment(t, r, "recent", "cam1", time.Now().UnixMilli())
	preview, err := r.PreviewAllRecordingCleanupHours(ctx, 1, "cam1")
	if err != nil || preview.CandidatesCount != 1 || preview.Partial {
		t.Fatalf("scoped preview=%+v err=%v", preview, err)
	}
	result, err = r.CleanupRecordings(ctx, preview.PreviewToken, true)
	if err != nil || result.DeletedCount != 1 || result.Partial || result.NextPreviewToken != "" {
		t.Fatalf("scoped cleanup=%+v err=%v", result, err)
	}
	for _, key := range []string{other, recent} {
		if _, err := os.Stat(filepath.Join(r.dataRoot(), key)); err != nil {
			t.Fatalf("out-of-scope recording removed: %s: %v", key, err)
		}
	}
}

func TestRecordingCleanupAllExpiredContinuationDoesNotDeleteRemainder(t *testing.T) {
	r, _ := newTestRecorder(t)
	ctx := context.Background()
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	cleanupSegment(t, r, "expiry-first", "cam1", old)
	cleanupSegment(t, r, "expiry-second", "cam1", old)
	preview, err := r.PreviewAllRecordingCleanupHours(ctx, 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	plan := r.recordingCleanupPlans[preview.PreviewToken]
	plan.batchLimit = 1
	r.recordingCleanupPlans[preview.PreviewToken] = plan
	result, err := r.CleanupRecordings(ctx, preview.PreviewToken, true)
	if err != nil || result.RemainingCount != 1 || result.NextPreviewToken == "" {
		t.Fatalf("first=%+v err=%v", result, err)
	}
	next := r.recordingCleanupPlans[result.NextPreviewToken]
	next.expires = time.Now().Add(-time.Second)
	r.recordingCleanupPlans[result.NextPreviewToken] = next
	if _, err := r.CleanupRecordings(ctx, result.NextPreviewToken, true); !errors.Is(err, ErrRecordingCleanupPreview) {
		t.Fatalf("expired continuation accepted: %v", err)
	}
	var retained int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM segments`).Scan(&retained); err != nil || retained != 1 {
		t.Fatalf("retained=%d err=%v", retained, err)
	}
}

func TestRecordingCleanupAllTimeBudgetLeavesUnattemptedItemsUncounted(t *testing.T) {
	r, _ := newTestRecorder(t)
	ctx := context.Background()
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	for i := 0; i < 3; i++ {
		cleanupSegment(t, r, fmt.Sprintf("yield-%d", i), "cam1", old)
	}
	preview, err := r.PreviewAllRecordingCleanupHours(ctx, 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	plan := r.recordingCleanupPlans[preview.PreviewToken]
	result, err := r.cleanupRecordingBatchUntil(ctx, plan.streamID, plan.cutoff, plan.candidates, time.Now().Add(-time.Second))
	if err != nil || result.DeletedCount != 1 || result.processedCount != 1 || result.FailedCount != 0 || result.SkippedCount != 0 {
		t.Fatalf("budget result=%+v err=%v", result, err)
	}
	var retained int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM segments`).Scan(&retained); err != nil || retained != 2 {
		t.Fatalf("budget discarded remainder: retained=%d err=%v", retained, err)
	}
}

func TestRecordingCleanupAllSkipsInvalidPrefixAndReachesLaterValidCandidates(t *testing.T) {
	r, _ := newTestRecorder(t)
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	tx, err := r.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < recordingCleanupLimit+1; i++ {
		if _, err := tx.Exec(`INSERT INTO segments(segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,codec,created_at) VALUES(?,'cam1','../unsafe.mp4',0,5000,?,?,'h264',?)`, fmt.Sprintf("invalid-%04d", i), old-5000, old, old); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	cleanupSegment(t, r, "valid-after-invalid-prefix", "cam1", old+1)
	preview, err := r.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1")
	if err != nil || preview.CandidatesCount != 1 || preview.ProtectedCount != recordingCleanupLimit+1 || preview.Partial {
		t.Fatalf("invalid prefix blocked later candidates: %+v err=%v", preview, err)
	}
	result, err := r.CleanupRecordings(context.Background(), preview.PreviewToken, true)
	if err != nil || result.DeletedCount != 1 || result.Partial {
		t.Fatalf("cleanup=%+v err=%v", result, err)
	}
}

func TestRecordingCleanupAllLockWaitsHonorRequestCancellation(t *testing.T) {
	t.Run("preview blocked by writer", func(t *testing.T) {
		r, _ := newTestRecorder(t)
		r.segmentFilesMu.Lock()
		defer r.segmentFilesMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := r.PreviewAllRecordingCleanupHours(ctx, 1, "cam1")
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("blocked preview error=%v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("preview waited beyond request deadline for recorder lock")
		}
		r.recordingCleanupMu.Lock()
		inFlight := r.recordingCleanupInFlight
		r.recordingCleanupMu.Unlock()
		if inFlight != 0 {
			t.Fatalf("cancelled preview leaked capacity: %d", inFlight)
		}
	})
	t.Run("cleanup blocked by reader", func(t *testing.T) {
		r, _ := newTestRecorder(t)
		cleanupSegment(t, r, "blocked-cleanup", "cam1", time.Now().Add(-48*time.Hour).UnixMilli())
		preview, err := r.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1")
		if err != nil {
			t.Fatal(err)
		}
		r.segmentFilesMu.RLock()
		defer r.segmentFilesMu.RUnlock()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := r.CleanupRecordings(ctx, preview.PreviewToken, true)
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("blocked cleanup error=%v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("cleanup waited beyond request deadline for recorder lock")
		}
		r.recordingCleanupMu.Lock()
		inFlight := r.recordingCleanupInFlight
		r.recordingCleanupMu.Unlock()
		if inFlight != 0 {
			t.Fatalf("cancelled cleanup leaked capacity: %d", inFlight)
		}
		var retained int
		if err := r.db.QueryRow(`SELECT COUNT(*) FROM segments`).Scan(&retained); err != nil || retained != 1 {
			t.Fatalf("cancelled blocked cleanup changed data: rows=%d err=%v", retained, err)
		}
	})
}

func TestRecordingCleanupAllInFlightExecutionRetainsQuotaUntilCancellation(t *testing.T) {
	r, _ := newTestRecorder(t)
	cleanupSegment(t, r, "quota-blocked-cleanup", "cam1", time.Now().Add(-48*time.Hour).UnixMilli())
	preview, err := r.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	r.recordingCleanupMu.Lock()
	for i := 0; i < 63; i++ {
		r.recordingCleanupPlans[fmt.Sprintf("quota-reserved-%02d", i)] = recordingCleanupPlan{expires: time.Now().Add(5 * time.Minute)}
	}
	r.recordingCleanupMu.Unlock()
	r.segmentFilesMu.RLock()
	defer r.segmentFilesMu.RUnlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := r.CleanupRecordings(ctx, preview.PreviewToken, true)
		done <- err
	}()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	waiting := true
	for waiting {
		r.recordingCleanupMu.Lock()
		inFlight := r.recordingCleanupInFlight
		_, stillPending := r.recordingCleanupPlans[preview.PreviewToken]
		plans := len(r.recordingCleanupPlans)
		r.recordingCleanupMu.Unlock()
		if inFlight == 1 && !stillPending && plans == 63 {
			break
		}
		select {
		case <-ticker.C:
		case err := <-done:
			t.Fatalf("cleanup unexpectedly escaped held read lock: %v", err)
		case <-deadline.C:
			t.Fatal("cleanup did not reserve quota while waiting for recorder lock")
		}
	}
	if _, err := r.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1"); err == nil || !strings.Contains(err.Error(), "too many pending") {
		t.Fatalf("in-flight cleanup released its quota prematurely: %v", err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled execution error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled cleanup did not return its quota")
	}
	r.recordingCleanupMu.Lock()
	inFlight, plans := r.recordingCleanupInFlight, len(r.recordingCleanupPlans)
	r.recordingCleanupMu.Unlock()
	if inFlight != 0 || plans != 63 {
		t.Fatalf("quota after cancellation: inFlight=%d plans=%d", inFlight, plans)
	}
	if _, err := r.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1"); err != nil {
		t.Fatalf("cancelled execution did not make preview capacity available: %v", err)
	}
}

func TestRecordingCleanupAllExpiresAbandonedSnapshotsAndKeepsActiveContinuation(t *testing.T) {
	r, _ := newTestRecorder(t)
	now := time.Now()
	r.recordingCleanupMu.Lock()
	r.recordingCleanupPlans = map[string]recordingCleanupPlan{
		"expired-initial": {expires: now.Add(-time.Second), candidates: make([]recordingCandidate, 1001), allBatches: true},
		"expired-next":    {expires: now, candidates: make([]recordingCandidate, 501), allBatches: true},
		"active-next":     {expires: now.Add(5 * time.Minute), candidates: make([]recordingCandidate, 1), allBatches: true},
	}
	r.expireRecordingCleanupPlansLocked(now)
	_, expiredInitial := r.recordingCleanupPlans["expired-initial"]
	_, expiredNext := r.recordingCleanupPlans["expired-next"]
	active, activeNext := r.recordingCleanupPlans["active-next"]
	plans := len(r.recordingCleanupPlans)
	r.recordingCleanupMu.Unlock()
	if expiredInitial || expiredNext || !activeNext || plans != 1 || len(active.candidates) != 1 {
		t.Fatalf("expiry removed active continuation or retained abandoned snapshots: initial=%v next=%v active=%v plans=%d", expiredInitial, expiredNext, activeNext, plans)
	}
}
