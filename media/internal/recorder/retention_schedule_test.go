package recorder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/storage"
	"github.com/google/uuid"
)

func setScheduledRetentionDue(t *testing.T, r *Recorder) int64 {
	t.Helper()
	// Make one tick due without waiting five real minutes. The scheduler and
	// the configured interval still use the same production code and DB clock.
	due := time.Now().Add(-time.Second).UnixMilli()
	retentionExec(t, r, `UPDATE retention_cleanup_policy SET next_run_at=? WHERE id=1`, due)
	return due
}

func TestScheduledRetentionPolicyAndRevocation(t *testing.T) {
	r := sqliteRetentionRecorder(t)
	ctx := context.Background()
	policy, err := r.RetentionPolicy(ctx)
	if err != nil || policy.Enabled || policy.RetainHours != 3 || policy.NextRunAt != 0 {
		t.Fatalf("default policy=%+v err=%v", policy, err)
	}
	if _, err := r.SetRetentionPolicy(ctx, true, 0); !errors.Is(err, ErrRetentionRequest) {
		t.Fatalf("invalid hours accepted: %v", err)
	}
	old := time.Now().Add(-4 * time.Hour)
	retentionTestDetection(t, r, "old", old.UnixMilli())
	r.runScheduledRetention(ctx)
	retentionWantRow(t, r, "detection_events", "event_id", "old", true)
	began := time.Now()
	policy, err = r.SetRetentionPolicy(ctx, true, 3)
	if err != nil || !policy.Enabled || policy.NextRunAt < began.Add(5*time.Minute-time.Second).UnixMilli() || policy.NextRunAt > time.Now().Add(5*time.Minute+time.Second).UnixMilli() {
		t.Fatalf("enabled policy=%+v err=%v", policy, err)
	}
	saved, err := r.SetRetentionPolicy(ctx, true, 3)
	if err != nil || saved != policy {
		t.Fatalf("same save shifted schedule: %+v %v", saved, err)
	}
	if run, err := r.reserveRetentionRun(ctx); err != nil || run.token != "" {
		t.Fatalf("early reservation=%+v err=%v", run, err)
	}

	firstDue := setScheduledRetentionDue(t, r)
	run, err := r.reserveRetentionRun(ctx)
	if err != nil || run.token == "" || run.hours != 3 {
		t.Fatalf("run=%+v err=%v", run, err)
	}
	policy, err = r.RetentionPolicy(ctx)
	if err != nil || policy.NextRunAt != firstDue+300_000 {
		t.Fatalf("next tick=%+v err=%v", policy, err)
	}
	preview, err := r.previewRetentionAt(ctx, run.hours, run.now, "scheduled")
	if err != nil || preview.Database.Candidates != 1 || preview.BeforeMS != run.now.Add(-3*time.Hour).UnixMilli() {
		t.Fatalf("plan=%+v err=%v", preview, err)
	}
	// A policy change during scanning invalidates the destructive submission.
	updated, err := r.SetRetentionPolicy(ctx, true, 5)
	if err != nil || updated.RetainHours != 5 {
		t.Fatalf("update=%+v err=%v", updated, err)
	}
	if _, err := r.startRetention(ctx, preview.ID, false, run.token); !errors.Is(err, errRetentionPolicyChanged) {
		t.Fatalf("obsolete automatic plan was accepted: %v", err)
	}
	retentionWantRow(t, r, "detection_events", "event_id", "old", true)
	setScheduledRetentionDue(t, r)
	r.runScheduledRetention(ctx)
	job, err := r.LatestRetention(ctx)
	if err != nil || job == nil || job.RetainHours != 5 {
		t.Fatalf("new policy job=%+v err=%v", job, err)
	}
	jobResult := waitRetentionJob(t, r, job.ID)
	if jobResult.State != "completed" || jobResult.Database.Deleted != 0 {
		t.Fatalf("extended retention result=%+v", jobResult)
	}
	if _, err := r.SetRetentionPolicy(ctx, false, 5); err != nil {
		t.Fatal(err)
	}
	setScheduledRetentionDue(t, r)
	if run, err := r.reserveRetentionRun(ctx); err != nil || run.token != "" {
		t.Fatalf("disabled policy reserved a run: %+v %v", run, err)
	}
}

func TestScheduledRetentionSkipsActiveManualJob(t *testing.T) {
	r := sqliteRetentionRecorder(t)
	ctx := context.Background()
	if _, err := r.SetRetentionPolicy(ctx, true, 3); err != nil {
		t.Fatal(err)
	}
	retentionTestFile(t, r, "tmp/clip-concat/clip_pending_concat.txt", time.Now().Add(-4*time.Hour))
	preview, err := r.PreviewRetention(ctx, 3)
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
	job, err := r.StartRetention(ctx, preview.ID, true, false)
	if err != nil {
		t.Fatal(err)
	}
	due := setScheduledRetentionDue(t, r)
	r.runScheduledRetention(ctx)
	policy, err := r.RetentionPolicy(ctx)
	if err != nil || policy.LastIssue != "busy" || policy.NextRunAt != due+300_000 {
		t.Fatalf("overlap policy=%+v err=%v", policy, err)
	}
	latest, err := r.LatestRetention(ctx)
	if err != nil || latest == nil || latest.ID != job.ID || latest.Trigger != "manual" {
		t.Fatalf("manual job replaced: %+v %v", latest, err)
	}
	r.segmentFilesMu.RUnlock()
	locked = false
	waitRetentionJob(t, r, job.ID)
}

func TestScheduledRetentionPostgresRustFS(t *testing.T) {
	endpoint := os.Getenv("TEST_RETENTION_RUSTFS_URL")
	if endpoint == "" {
		t.Skip("TEST_RETENTION_RUSTFS_URL is not configured for a disposable RustFS instance")
	}
	factory := cleanupJobPostgresFactory(t)
	r := factory()
	installRetentionTestSchema(t, r)
	ctx := context.Background()
	st, err := storage.NewS3(storage.S3Config{
		Endpoint: endpoint, AccessKey: "test-retention-access-key", SecretKey: "test-retention-secret-key",
		Region: "us-east-1", Bucket: "auto-retention-" + uuid.NewString(), Prefix: "fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	r.SetStorage(st)
	now := time.Now()
	old, recent := now.Add(-4*time.Hour), now.Add(-150*time.Minute)
	retentionTestDetection(t, r, "expired", old.UnixMilli())
	retentionTestDetection(t, r, "retained", recent.UnixMilli())
	oldFile, recentFile := "tmp/clip-concat/clip_old_concat.txt", "tmp/clip-concat/clip_recent_concat.txt"
	retentionTestFile(t, r, oldFile, old)
	retentionTestFile(t, r, recentFile, recent)
	expiredKey := fmt.Sprintf("images/snapshots/cam1/snap_%d_old.jpg", old.UnixMilli())
	retainedKey := fmt.Sprintf("images/snapshots/cam1/snap_%d_recent.jpg", recent.UnixMilli())
	for _, key := range []string{expiredKey, retainedKey} {
		if err := st.Put(key, []byte("scheduled retention fixture")); err != nil {
			t.Fatal(err)
		}
	}
	keep := retentionTestSegment(t, r, "recent-archive-cache", recent.Add(-time.Minute), recent)
	if err := r.archiveRecording(ctx, st, keep); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SetRetentionPolicy(ctx, true, 3); err != nil {
		t.Fatal(err)
	}
	// The former two-hour disk cache policy would evict this 2.5-hour segment.
	r.cleanOldSegments()
	retentionWantFile(t, r, keep.Path, true)
	r.runScheduledRetention(ctx)
	retentionWantRow(t, r, "detection_events", "event_id", "expired", true)
	other := factory()
	other.SetStorage(st)
	policy, err := other.RetentionPolicy(ctx)
	if err != nil || !policy.Enabled || policy.RetainHours != 3 {
		t.Fatalf("policy was not durable/shared: %+v %v", policy, err)
	}
	due := setScheduledRetentionDue(t, r)
	// The production worker polls the due policy. Race a second process against
	// it at the same tick to check the database slot claim.
	workerCtx, stop := context.WithCancel(ctx)
	defer stop()
	r.StartRetentionCleaner(workerCtx)
	other.StartRetentionCleaner(workerCtx)
	var scheduled *RetentionJob
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		scheduled, err = r.LatestRetention(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if scheduled != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if scheduled == nil || scheduled.Trigger != "scheduled" || scheduled.BeforeMS != scheduled.CreatedAt-(3*time.Hour).Milliseconds() {
		t.Fatalf("scheduled job=%+v", scheduled)
	}
	job := waitRetentionJob(t, r, scheduled.ID)
	if job.State != "completed" || job.Database.Deleted != 1 || job.Local.Deleted != 1 || job.RustFS.Deleted != 1 {
		t.Fatalf("scheduled result=%+v", job)
	}
	policy, err = r.RetentionPolicy(ctx)
	if err != nil || policy.NextRunAt != due+300_000 {
		t.Fatalf("replicas did not advance the slot exactly once: %+v %v", policy, err)
	}
	var attempts int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM retention_cleanup_jobs`).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("scheduled %d manifests, err=%v", attempts, err)
	}
	retentionWantRow(t, r, "detection_events", "event_id", "expired", false)
	retentionWantRow(t, r, "detection_events", "event_id", "retained", true)
	retentionWantFile(t, r, oldFile, false)
	retentionWantFile(t, r, recentFile, true)
	retentionWantFile(t, r, keep.Path, true)
	if _, err := st.RetentionObject(ctx, expiredKey); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired RustFS file still available: %v", err)
	}
	if _, err := st.RetentionObject(ctx, retainedKey); err != nil {
		t.Fatalf("retained RustFS file unavailable: %v", err)
	}
}

func TestScheduledRetentionReservesOneDueSlot(t *testing.T) {
	r := sqliteRetentionRecorder(t)
	ctx := context.Background()
	if _, err := r.SetRetentionPolicy(ctx, true, 3); err != nil {
		t.Fatal(err)
	}
	setScheduledRetentionDue(t, r)
	type attempt struct {
		run dueRetentionRun
		err error
	}
	results := make(chan attempt, 4)
	var workers sync.WaitGroup
	for range cap(results) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			run, err := r.reserveRetentionRun(ctx)
			results <- attempt{run, err}
		}()
	}
	workers.Wait()
	close(results)
	winners := 0
	for result := range results {
		if result.err != nil {
			t.Fatal(result.err)
		}
		if result.run.token != "" {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("reserved %d times", winners)
	}
}
