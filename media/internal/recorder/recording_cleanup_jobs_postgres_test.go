package recorder

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Enable only with an explicitly provisioned disposable PostgreSQL instance.
// Normal test runs never connect to an application database. Every enabled test
// additionally gets its own schema and temporary media directory.
func cleanupJobPostgresFactory(t *testing.T) func() *Recorder {
	t.Helper()
	dsn := os.Getenv("TEST_CLEANUP_POSTGRES_URL")
	if dsn == "" {
		t.Skip("TEST_CLEANUP_POSTGRES_URL is not configured for a disposable PostgreSQL instance")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid cleanup test PostgreSQL URL")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal("open cleanup test PostgreSQL")
	}
	schema := "cleanup_jobs_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := db.Exec(`CREATE SCHEMA ` + schema); err != nil {
		db.Close()
		t.Fatal("create disposable cleanup test schema")
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
		_ = db.Close()
	})
	params := u.Query()
	params.Set("search_path", schema)
	u.RawQuery = params.Encode()
	root := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	return func() *Recorder {
		r, err := NewWithDatabase(DatabaseOptions{Driver: "postgres", DatabaseURL: u.String()}, filepath.Join(root, "segments"), filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 10, false, "")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.Close() })
		return r
	}
}

func TestRecordingCleanupJobPostgresClaimCancellationHistoryAndRecovery(t *testing.T) {
	factory := cleanupJobPostgresFactory(t)
	owner := factory()
	remote := newControlledCleanupJobStorage(t, owner)
	for _, id := range []string{"pg-first", "pg-second"} {
		cleanupArchivedSegment(t, owner, remote.cleanupObjectStorage, id, "cam1")
	}
	other := factory()
	other.SetStorage(remote)
	ctx := context.Background()
	firstPreview, err := owner.PreviewAllRecordingCleanupHours(ctx, 25, "cam1")
	if err != nil || firstPreview.CandidatesCount != 2 {
		t.Fatalf("PostgreSQL preview=%+v err=%v", firstPreview, err)
	}
	secondPreview, err := other.PreviewAllRecordingCleanupHours(ctx, 25, "cam1")
	if err != nil || secondPreview.CandidatesCount != 2 {
		t.Fatalf("PostgreSQL second preview=%+v err=%v", secondPreview, err)
	}
	owner.segmentFilesMu.RLock()
	locked := true
	defer func() {
		if locked {
			owner.segmentFilesMu.RUnlock()
		}
	}()
	job, err := owner.StartRecordingCleanupJob(ctx, firstPreview.PreviewToken, true)
	if err != nil {
		t.Fatal(err)
	}
	waitRecordingCleanupJob(t, owner, job.ID, func(j RecordingCleanupJob) bool { return j.State == "running" })
	reader := factory() // Startup must preserve another live PostgreSQL owner.
	live, err := reader.GetRecordingCleanupJob(ctx, job.ID)
	if err != nil || live.State != "running" {
		t.Fatalf("PostgreSQL live owner was interrupted: %+v %v", live, err)
	}
	if _, err := other.StartRecordingCleanupJob(ctx, secondPreview.PreviewToken, true); !errors.Is(err, ErrRecordingCleanupConflict) {
		t.Fatalf("PostgreSQL active claim was bypassed: %v", err)
	}
	if _, err := other.CleanupRecordings(ctx, secondPreview.PreviewToken, true); !errors.Is(err, ErrRecordingCleanupConflict) {
		t.Fatalf("PostgreSQL legacy cleanup bypassed the claim: %v", err)
	}
	retry, err := other.StartRecordingCleanupJob(ctx, firstPreview.PreviewToken, true)
	if err != nil || retry.ID != job.ID {
		t.Fatalf("PostgreSQL persistent idempotency=%+v err=%v", retry, err)
	}
	owner.segmentFilesMu.RUnlock()
	locked = false
	nextCleanupJobObject(t, remote)
	cancelDone := make(chan error, 1)
	go func() {
		_, err := other.CancelRecordingCleanupJob(ctx, job.ID)
		cancelDone <- err
	}()
	select {
	case err := <-cancelDone:
		t.Fatalf("PostgreSQL cancellation passed an in-flight object's row lock: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	current, err := reader.GetRecordingCleanupJob(ctx, job.ID)
	if err != nil || current.ProcessedCount != 0 {
		t.Fatalf("PostgreSQL status blocked during remote deletion: %+v %v", current, err)
	}
	remote.replies <- nil
	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("PostgreSQL cancellation did not persist after current object")
	}
	cancelled := waitRecordingCleanupJob(t, reader, job.ID, recordingCleanupJobTerminal)
	if cancelled.State != "cancelled" || cancelled.DeletedCount != 1 || cancelled.ProcessedCount != 1 || cancelled.RemainingCount != 1 || remote.calls.Load() != 1 {
		t.Fatalf("PostgreSQL cancellation advanced the next object: %+v calls=%d", cancelled, remote.calls.Load())
	}
	// The token rejected by both admission paths is still intact. Its frozen
	// snapshot skips the already-deleted row and attempts only its other object.
	secondJob, err := other.StartRecordingCleanupJob(ctx, secondPreview.PreviewToken, true)
	if err != nil {
		t.Fatal("PostgreSQL conflict consumed the preview token", err)
	}
	nextCleanupJobObject(t, remote)
	remote.replies <- nil
	completed := waitRecordingCleanupJob(t, reader, secondJob.ID, recordingCleanupJobTerminal)
	if completed.State != "completed" || completed.ProcessedCount != 2 || completed.SkippedCount != 1 || completed.DeletedCount != 1 || completed.RemainingCount != 0 {
		t.Fatalf("PostgreSQL snapshot/progress result=%+v", completed)
	}
	items, err := reader.ListRecordingCleanupJobs(ctx)
	if err != nil || len(items) != 2 {
		t.Fatalf("PostgreSQL shared history=%+v err=%v", items, err)
	}
	if _, err := reader.exec(`UPDATE recording_cleanup_jobs SET state='queued',owner='crashed-process',lease_until=0 WHERE id=?`, secondJob.ID); err != nil {
		t.Fatal(err)
	}
	restarted := factory()
	interrupted, err := restarted.GetRecordingCleanupJob(ctx, secondJob.ID)
	if err != nil || interrupted.State != "interrupted" || !strings.Contains(interrupted.Error, "preview again") || remote.calls.Load() != 2 {
		t.Fatalf("PostgreSQL restart resumed deletion or lost history: %+v %v calls=%d", interrupted, err, remote.calls.Load())
	}
}

func TestRecordingCleanupJobPostgresExpiredOwnerCannotRenewOrDelete(t *testing.T) {
	factory := cleanupJobPostgresFactory(t)
	owner := factory()
	key := cleanupSegment(t, owner, "pg-owner-fenced", "cam1", time.Now().Add(-48*time.Hour).UnixMilli())
	preview, err := owner.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	owner.segmentFilesMu.RLock()
	locked := true
	defer func() {
		if locked {
			owner.segmentFilesMu.RUnlock()
		}
	}()
	job, err := owner.StartRecordingCleanupJob(context.Background(), preview.PreviewToken, true)
	if err != nil {
		t.Fatal(err)
	}
	waitRecordingCleanupJob(t, owner, job.ID, func(j RecordingCleanupJob) bool { return j.State == "running" })
	other := factory()
	if _, err := other.exec(`UPDATE recording_cleanup_jobs SET lease_until=0 WHERE id=?`, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.refreshRecordingCleanupJob(context.Background(), job.ID); !errors.Is(err, errRecordingCleanupJobLost) {
		t.Fatalf("expired PostgreSQL owner renewed its lease: %v", err)
	}
	if err := other.maintainRecordingCleanupJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	owner.segmentFilesMu.RUnlock()
	locked = false
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	final := waitRecordingCleanupJob(t, other, job.ID, recordingCleanupJobTerminal)
	if final.State != "interrupted" || final.ProcessedCount != 0 || final.RemainingCount != 1 {
		t.Fatalf("expired PostgreSQL owner progressed: %+v", final)
	}
	if _, err := os.Stat(filepath.Join(other.dataRoot(), key)); err != nil {
		t.Fatal("expired PostgreSQL owner removed its frozen candidate", err)
	}
}

func TestRecordingCleanupJobPostgresClaimSerializesWithSynchronousObject(t *testing.T) {
	factory := cleanupJobPostgresFactory(t)
	legacy, submitter := factory(), factory()
	cleanupSegment(t, legacy, "pg-claim-serialization", "cam1", time.Now().Add(-48*time.Hour).UnixMilli())
	preview, err := submitter.PreviewAllRecordingCleanupHours(context.Background(), 1, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	submitter.segmentFilesMu.RLock()
	defer submitter.segmentFilesMu.RUnlock()
	tx, err := legacy.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := legacy.lockRecordingCleanupClaim(context.Background(), tx); err != nil {
		t.Fatal(err)
	}
	type submission struct {
		job RecordingCleanupJob
		err error
	}
	admitted := make(chan submission, 1)
	go func() {
		job, err := submitter.StartRecordingCleanupJob(context.Background(), preview.PreviewToken, true)
		admitted <- submission{job: job, err: err}
	}()
	select {
	case result := <-admitted:
		t.Fatalf("PostgreSQL admission passed the synchronous object's claim lock: %+v", result)
	case <-time.After(50 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-admitted:
		if result.err != nil {
			t.Fatal(result.err)
		}
		if _, err := submitter.CancelRecordingCleanupJob(context.Background(), result.job.ID); err != nil {
			t.Fatal(err)
		}
		final := waitRecordingCleanupJob(t, submitter, result.job.ID, recordingCleanupJobTerminal)
		if final.State != "cancelled" || final.ProcessedCount != 0 {
			t.Fatalf("PostgreSQL claim serialization result=%+v", final)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("PostgreSQL admission did not proceed after synchronous claim committed")
	}
}
