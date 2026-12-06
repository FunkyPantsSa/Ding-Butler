package recorder

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/observability"
	"github.com/google/uuid"
)

const recordingCleanupJobSchema = `CREATE TABLE IF NOT EXISTS recording_cleanup_jobs (
 id TEXT PRIMARY KEY,
 token_hash TEXT NOT NULL UNIQUE,
 state TEXT NOT NULL,
 owner TEXT NOT NULL,
 lease_until INTEGER NOT NULL,
 stream_id TEXT NOT NULL,
 retain_hours INTEGER NOT NULL,
 before_ms INTEGER NOT NULL,
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL,
 finished_at INTEGER NOT NULL DEFAULT 0,
 total_count INTEGER NOT NULL,
 processed_count INTEGER NOT NULL DEFAULT 0,
 remaining_count INTEGER NOT NULL,
 deleted_count INTEGER NOT NULL DEFAULT 0,
 deleted_refs INTEGER NOT NULL DEFAULT 0,
 skipped_count INTEGER NOT NULL DEFAULT 0,
 failed_count INTEGER NOT NULL DEFAULT 0,
 freed_bytes INTEGER NOT NULL DEFAULT 0,
 error TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_recording_cleanup_active ON recording_cleanup_jobs ((1)) WHERE state IN ('queued','running','cancelling');
CREATE INDEX IF NOT EXISTS idx_recording_cleanup_history ON recording_cleanup_jobs(created_at, id);`

const (
	recordingCleanupJobLease      = time.Minute
	recordingCleanupJobHeartbeat  = 10 * time.Second
	recordingCleanupJobObjectTime = 30 * time.Second
	recordingCleanupJobHistory    = 100
	recordingCleanupJobHistoryAge = 30 * 24 * time.Hour
	recordingCleanupInterrupted   = "Recording cleanup was interrupted; preview again before starting a new job."
	recordingCleanupFailed        = "Recording cleanup could not continue; check media storage and the shared database, then preview again."
	recordingCleanupItemErrors    = "Some recordings could not be cleaned; preview again to review remaining recordings."
)

var (
	ErrRecordingCleanupConflict = errors.New("another recording cleanup job is active; wait or cancel it first")
	ErrRecordingCleanupJob      = errors.New("recording cleanup job not found")
	errRecordingCleanupJobLost  = errors.New("recording cleanup job ownership expired or changed")
	errRecordingCleanupJobStop  = errors.New("recording cleanup job cancellation requested")
	errRecordingCleanupShutdown = errors.New("recording cleanup stopped for recorder shutdown")
)

// RecordingCleanupJob is a persistent status record. Candidates and credentials
// are deliberately absent: restarting the service never resumes deletion.
type RecordingCleanupJob struct {
	ID             string `json:"id"`
	State          string `json:"state"`
	StreamID       string `json:"stream_id"`
	RetainHours    int    `json:"retain_hours"`
	BeforeMS       int64  `json:"before_ms"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
	FinishedAt     int64  `json:"finished_at"`
	TotalCount     int    `json:"total_count"`
	ProcessedCount int    `json:"processed_count"`
	RemainingCount int    `json:"remaining_count"`
	DeletedCount   int    `json:"deleted_count"`
	DeletedRefs    int64  `json:"deleted_refs"`
	SkippedCount   int    `json:"skipped_count"`
	FailedCount    int    `json:"failed_count"`
	FreedBytes     int64  `json:"freed_bytes"`
	Error          string `json:"error"`
}

const recordingCleanupJobColumns = `id, state, stream_id, retain_hours, before_ms, created_at, updated_at, finished_at, total_count, processed_count, remaining_count, deleted_count, deleted_refs, skipped_count, failed_count, freed_bytes, error`
const recordingCleanupActiveSQL = `state IN ('queued','running','cancelling')`

type recordingCleanupJobExecution struct {
	id, owner string
	retention bool
}

// ValidRecordingCleanupJobID accepts only the canonical IDs generated here.
// In particular it excludes path separators, escapes, queries and dot segments.
func ValidRecordingCleanupJobID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

func recordingCleanupTokenHash(token string) string {
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}

// Use the database clock for leases so different media hosts cannot fence each
// other merely because their application clocks differ. Expired owners cannot
// renew a lease, including after a process pause.
func (r *Recorder) recordingCleanupClockSQL() string {
	if r.dbDriver == "postgres" {
		return `CAST(EXTRACT(EPOCH FROM clock_timestamp()) * 1000 AS BIGINT)`
	}
	return `CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER)`
}

func (r *Recorder) initRecordingCleanupJobs() error {
	r.recordingCleanupOwner = uuid.NewString()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := r.maintainRecordingCleanupJobs(ctx); err != nil {
		return err
	}
	if err := r.pruneRetentionJobs(ctx); err != nil {
		return err
	}
	// This maintenance worker never owns candidates and never deletes media.
	// It also releases expired foreign jobs without requiring browser polling.
	r.workers.Add(1)
	go func() {
		defer r.workers.Done()
		ticker := time.NewTicker(recordingCleanupJobHeartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-r.shutdownCtx.Done():
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(r.shutdownCtx, 5*time.Second)
				if err := r.maintainRecordingCleanupJobs(ctx); err != nil && r.shutdownCtx.Err() == nil {
					log.Printf("[recorder] recording cleanup maintenance failed reason=%s", observability.ErrorKind(err))
				}
				if err := r.pruneRetentionJobs(ctx); err != nil && r.shutdownCtx.Err() == nil {
					log.Printf("[recorder] retention cleanup maintenance failed reason=%s", observability.ErrorKind(err))
				}
				cancel()
			}
		}
	}()
	return nil
}

func (r *Recorder) maintainRecordingCleanupJobs(ctx context.Context) error {
	now := time.Now().UnixMilli()
	// The UPDATE takes the same row lock as an object's deletion transaction.
	// Recovery therefore cannot revoke ownership halfway through an object.
	_, err := r.db.ExecContext(ctx, r.bind(`UPDATE recording_cleanup_jobs SET state='interrupted', updated_at=?, finished_at=?, lease_until=0, error=? WHERE `+recordingCleanupActiveSQL+` AND lease_until <= `+r.recordingCleanupClockSQL()), now, now, recordingCleanupInterrupted)
	if err != nil {
		return err
	}
	return r.pruneRecordingCleanupJobs(ctx)
}

func (r *Recorder) pruneRecordingCleanupJobs(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, r.bind(`DELETE FROM recording_cleanup_jobs WHERE NOT (`+recordingCleanupActiveSQL+`) AND (created_at < ? OR id NOT IN (SELECT id FROM recording_cleanup_jobs ORDER BY created_at DESC, id DESC LIMIT ?))`), time.Now().Add(-recordingCleanupJobHistoryAge).UnixMilli(), recordingCleanupJobHistory)
	return err
}

type recordingCleanupJobScanner interface{ Scan(...any) error }

func scanRecordingCleanupJob(row recordingCleanupJobScanner) (RecordingCleanupJob, error) {
	var j RecordingCleanupJob
	err := row.Scan(&j.ID, &j.State, &j.StreamID, &j.RetainHours, &j.BeforeMS, &j.CreatedAt, &j.UpdatedAt, &j.FinishedAt, &j.TotalCount, &j.ProcessedCount, &j.RemainingCount, &j.DeletedCount, &j.DeletedRefs, &j.SkippedCount, &j.FailedCount, &j.FreedBytes, &j.Error)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrRecordingCleanupJob
	}
	return j, err
}

func (r *Recorder) recordingCleanupLocallyCancelled(id string) bool {
	r.recordingCleanupMu.Lock()
	defer r.recordingCleanupMu.Unlock()
	return r.recordingCleanupJobID == id && r.recordingCleanupCancel
}

func (r *Recorder) recordingCleanupJob(ctx context.Context, column, value string) (RecordingCleanupJob, error) {
	// column is exclusively an internal literal, never an HTTP input.
	return scanRecordingCleanupJob(r.db.QueryRowContext(ctx, r.bind(`SELECT `+recordingCleanupJobColumns+` FROM recording_cleanup_jobs WHERE `+column+`=?`), value))
}

func (r *Recorder) recordingCleanupJobActive(ctx context.Context) (bool, error) {
	var active bool
	err := r.db.QueryRowContext(ctx, r.recordingOrRetentionActiveSQL()).Scan(&active)
	return active, err
}

// Coordinate job admission with each legacy/automatic cleanup transaction too.
// SQLite's writer lock is already database-wide; PostgreSQL uses one matching
// transaction advisory lock, released after this single object or job admission.
func (r *Recorder) lockRecordingCleanupClaim(ctx context.Context, tx *sql.Tx) error {
	query := `UPDATE recording_cleanup_jobs SET lease_until=lease_until WHERE id=''`
	if r.dbDriver == "postgres" {
		query = `SELECT pg_advisory_xact_lock(196322552)`
	}
	_, err := tx.ExecContext(ctx, query)
	return err
}

// StartRecordingCleanupJob consumes exactly one frozen preview. The SQL token
// hash is the idempotency key, so a lost POST response and even a service restart
// cannot turn a retry into another deletion. Conflicts leave the preview intact.
func (r *Recorder) StartRecordingCleanupJob(ctx context.Context, token string, confirm bool) (RecordingCleanupJob, error) {
	if !confirm || token == "" || len(token) > 128 {
		return RecordingCleanupJob{}, ErrRecordingCleanupRequest
	}
	if err := ctx.Err(); err != nil {
		return RecordingCleanupJob{}, err
	}
	// Once a valid confirmation begins, a browser disconnect must not strand
	// a committed queued row before its worker is scheduled. Close still
	// cancels this bounded submission through beginOperation.
	submitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	ctx, finish, err := r.beginOperation(submitCtx)
	if err != nil {
		return RecordingCleanupJob{}, err
	}
	defer finish()
	r.recordingCleanupMu.Lock()
	defer r.recordingCleanupMu.Unlock()
	hash := recordingCleanupTokenHash(token)
	if job, err := r.recordingCleanupJob(ctx, "token_hash", hash); err == nil {
		return job, nil
	} else if !errors.Is(err, ErrRecordingCleanupJob) {
		return RecordingCleanupJob{}, err
	}
	plan, ok := r.recordingCleanupPlans[token]
	if !ok || !time.Now().Before(plan.expires) {
		delete(r.recordingCleanupPlans, token)
		return RecordingCleanupJob{}, ErrRecordingCleanupPreview
	}
	active, err := r.recordingCleanupJobActive(ctx)
	if err != nil {
		return RecordingCleanupJob{}, err
	}
	if active {
		return RecordingCleanupJob{}, ErrRecordingCleanupConflict
	}
	if err := r.maintainRecordingCleanupJobs(ctx); err != nil {
		return RecordingCleanupJob{}, err
	}
	now := time.Now().UnixMilli()
	job := RecordingCleanupJob{ID: uuid.NewString(), State: "queued", StreamID: plan.streamID, RetainHours: plan.retainHours, BeforeMS: plan.cutoff, CreatedAt: now, UpdatedAt: now, TotalCount: len(plan.candidates), RemainingCount: len(plan.candidates)}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordingCleanupJob{}, err
	}
	defer tx.Rollback()
	if err := r.lockRecordingCleanupClaim(ctx, tx); err != nil {
		return RecordingCleanupJob{}, err
	}
	var retentionActive bool
	if err := tx.QueryRowContext(ctx, r.retentionActiveSQL()).Scan(&retentionActive); err != nil {
		return RecordingCleanupJob{}, err
	}
	if retentionActive {
		return RecordingCleanupJob{}, ErrRecordingCleanupConflict
	}
	inserted, err := tx.ExecContext(ctx, r.bind(`INSERT INTO recording_cleanup_jobs (id, token_hash, state, owner, lease_until, stream_id, retain_hours, before_ms, created_at, updated_at, total_count, remaining_count) VALUES (?,?,'queued',?,`+r.recordingCleanupClockSQL()+`+?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`), job.ID, hash, r.recordingCleanupOwner, recordingCleanupJobLease.Milliseconds(), job.StreamID, job.RetainHours, job.BeforeMS, now, now, job.TotalCount, job.RemainingCount)
	if err != nil {
		return RecordingCleanupJob{}, err
	}
	count, err := inserted.RowsAffected()
	if err != nil {
		return RecordingCleanupJob{}, err
	}
	if count == 0 {
		_ = tx.Rollback()
		if existing, err := r.recordingCleanupJob(ctx, "token_hash", hash); err == nil {
			return existing, nil
		} else if !errors.Is(err, ErrRecordingCleanupJob) {
			return RecordingCleanupJob{}, err
		}
		return RecordingCleanupJob{}, ErrRecordingCleanupConflict
	}
	if err := tx.Commit(); err != nil {
		return RecordingCleanupJob{}, err
	}
	logRecordingCleanupJob(job, "queued", "admitted", nil)
	delete(r.recordingCleanupPlans, token)
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		// The submission is already durable. Preserve idempotency and report
		// that it was interrupted rather than leaving an unscheduled active row.
		r.finishRecordingCleanupJob(job, "interrupted", recordingCleanupInterrupted)
		job.State, job.Error = "interrupted", recordingCleanupInterrupted
		job.UpdatedAt = time.Now().UnixMilli()
		job.FinishedAt = job.UpdatedAt
		return job, nil
	}
	r.workers.Add(1)
	r.mu.Unlock()
	r.recordingCleanupInFlight++
	r.recordingCleanupJobID, r.recordingCleanupCancel = job.ID, false
	go r.runRecordingCleanupJob(job, plan)
	return job, nil
}

func (r *Recorder) ListRecordingCleanupJobs(ctx context.Context) ([]RecordingCleanupJob, error) {
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	// Reads stay read-only even while SQLite holds its writer lock for an
	// object. The maintenance worker handles expired leases and history.
	rows, err := r.db.QueryContext(ctx, `SELECT `+recordingCleanupJobColumns+` FROM recording_cleanup_jobs ORDER BY CASE WHEN `+recordingCleanupActiveSQL+` THEN 0 ELSE 1 END, created_at DESC, id DESC LIMIT 20`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]RecordingCleanupJob, 0, 20)
	for rows.Next() {
		j, err := scanRecordingCleanupJob(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, j)
	}
	return items, rows.Err()
}

func (r *Recorder) GetRecordingCleanupJob(ctx context.Context, id string) (RecordingCleanupJob, error) {
	if !ValidRecordingCleanupJobID(id) {
		return RecordingCleanupJob{}, ErrRecordingCleanupRequest
	}
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return RecordingCleanupJob{}, err
	}
	defer finish()
	return r.recordingCleanupJob(ctx, "id", id)
}

func (r *Recorder) CancelRecordingCleanupJob(ctx context.Context, id string) (RecordingCleanupJob, error) {
	if !ValidRecordingCleanupJobID(id) {
		return RecordingCleanupJob{}, ErrRecordingCleanupRequest
	}
	if err := ctx.Err(); err != nil {
		return RecordingCleanupJob{}, err
	}
	submitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	ctx, finish, err := r.beginOperation(submitCtx)
	if err != nil {
		return RecordingCleanupJob{}, err
	}
	defer finish()
	// Signal a local worker before waiting for SQLite's current writer. This
	// prevents the next object from racing a cancel UPDATE queued behind the
	// current object. The response still waits for durable SQL state.
	r.recordingCleanupMu.Lock()
	if r.recordingCleanupJobID == id {
		r.recordingCleanupCancel = true
	}
	r.recordingCleanupMu.Unlock()
	// Never cancel an object's context: cancellation takes effect at its next
	// boundary, preserving the existing remote/file/SQL transaction ordering.
	err = r.cancelRecordingCleanupJobSQL(ctx, id)
	if err != nil {
		return RecordingCleanupJob{}, err
	}
	return r.recordingCleanupJob(ctx, "id", id)
}

func recordingCleanupSQLiteBusy(err error) bool {
	var coded interface{ Code() int }
	return errors.As(err, &coded) && (coded.Code()&255 == 5 || coded.Code()&255 == 6)
}

func (r *Recorder) cancelRecordingCleanupJobSQL(ctx context.Context, id string) error {
	conn, err := r.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if r.dbDriver != "postgres" {
		// Keep one cancel writer responsive while an object's transaction owns
		// SQLite's writer lock. Restore the connection setting before pooling it.
		var previous int
		if err := conn.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&previous); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `PRAGMA busy_timeout=10`); err != nil {
			return err
		}
		defer func() {
			restoreCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_, _ = conn.ExecContext(restoreCtx, `PRAGMA busy_timeout=`+strconv.Itoa(previous))
		}()
	}
	for {
		_, err := conn.ExecContext(ctx, r.bind(`UPDATE recording_cleanup_jobs SET state='cancelling', updated_at=? WHERE id=? AND state IN ('queued','running')`), time.Now().UnixMilli(), id)
		if err == nil || r.dbDriver == "postgres" || !recordingCleanupSQLiteBusy(err) {
			return err
		}
		retry := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			retry.Stop()
			return ctx.Err()
		case <-retry.C:
		}
	}
}

func (r *Recorder) refreshRecordingCleanupJob(ctx context.Context, id string) (RecordingCleanupJob, error) {
	updated, err := r.db.ExecContext(ctx, r.bind(`UPDATE recording_cleanup_jobs SET state=CASE WHEN state='queued' THEN 'running' ELSE state END, updated_at=?, lease_until=`+r.recordingCleanupClockSQL()+`+? WHERE id=? AND owner=? AND `+recordingCleanupActiveSQL+` AND lease_until>`+r.recordingCleanupClockSQL()), time.Now().UnixMilli(), recordingCleanupJobLease.Milliseconds(), id, r.recordingCleanupOwner)
	if err != nil {
		return RecordingCleanupJob{}, err
	}
	if count, err := updated.RowsAffected(); err != nil {
		return RecordingCleanupJob{}, err
	} else if count != 1 {
		return RecordingCleanupJob{}, errRecordingCleanupJobLost
	}
	return r.recordingCleanupJob(ctx, "id", id)
}

// Fence every object inside its existing SQL transaction, before touching the
// segment, references, ledger or file. Recovery and new submissions cannot pass
// this row lock until the current object commits or rolls back.
func (r *Recorder) lockRecordingCleanupJobObject(ctx context.Context, tx *sql.Tx, execution *recordingCleanupJobExecution) error {
	if r.recordingCleanupLocallyCancelled(execution.id) {
		return errRecordingCleanupJobStop
	}
	if r.shutdownCtx.Err() != nil {
		return errRecordingCleanupShutdown
	}
	updated, err := tx.ExecContext(ctx, r.bind(`UPDATE recording_cleanup_jobs SET lease_until=`+r.recordingCleanupClockSQL()+`+? WHERE id=? AND owner=? AND state='running' AND lease_until>`+r.recordingCleanupClockSQL()), recordingCleanupJobLease.Milliseconds(), execution.id, execution.owner)
	if err != nil {
		return err
	}
	count, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if count == 1 {
		return nil
	}
	var state, owner string
	if err := tx.QueryRowContext(ctx, r.bind(`SELECT state, owner FROM recording_cleanup_jobs WHERE id=?`), execution.id).Scan(&state, &owner); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if state == "cancelling" && owner == execution.owner {
		return errRecordingCleanupJobStop
	}
	return errRecordingCleanupJobLost
}

func (r *Recorder) lockRecordingCleanupJobFiles(ctx context.Context, execution *recordingCleanupJobExecution) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if r.shutdownCtx.Err() != nil {
			return errRecordingCleanupShutdown
		}
		if r.recordingCleanupLocallyCancelled(execution.id) {
			return errRecordingCleanupJobStop
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.segmentFilesMu.TryLock() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.shutdownCtx.Done():
			return errRecordingCleanupShutdown
		case <-ticker.C:
			var state, owner string
			var live bool
			err := r.db.QueryRowContext(ctx, r.bind(`SELECT state, owner, lease_until>`+r.recordingCleanupClockSQL()+` FROM recording_cleanup_jobs WHERE id=?`), execution.id).Scan(&state, &owner, &live)
			if err != nil {
				return err
			}
			if owner != execution.owner || !live || state != "running" && state != "cancelling" {
				return errRecordingCleanupJobLost
			}
			if state == "cancelling" {
				return errRecordingCleanupJobStop
			}
		}
	}
}

func (r *Recorder) recordingCleanupHeartbeat(ctx context.Context, id string) {
	ticker := time.NewTicker(recordingCleanupJobHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.shutdownCtx.Done():
			return
		case <-ticker.C:
			beatCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err := r.db.ExecContext(beatCtx, r.bind(`UPDATE recording_cleanup_jobs SET updated_at=?, lease_until=`+r.recordingCleanupClockSQL()+`+? WHERE id=? AND owner=? AND `+recordingCleanupActiveSQL+` AND lease_until>`+r.recordingCleanupClockSQL()), time.Now().UnixMilli(), recordingCleanupJobLease.Milliseconds(), id, r.recordingCleanupOwner)
			if err != nil && ctx.Err() == nil && r.shutdownCtx.Err() == nil {
				log.Printf("[recorder] recording cleanup heartbeat failed job_id=%q reason=%s", id, observability.ErrorKind(err))
			}
			cancel()
		}
	}
}

func (r *Recorder) saveRecordingCleanupJobProgress(job RecordingCleanupJob) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	updated, err := r.db.ExecContext(ctx, r.bind(`UPDATE recording_cleanup_jobs SET updated_at=?, lease_until=`+r.recordingCleanupClockSQL()+`+?, processed_count=?, remaining_count=?, deleted_count=?, deleted_refs=?, skipped_count=?, failed_count=?, freed_bytes=? WHERE id=? AND owner=? AND `+recordingCleanupActiveSQL+` AND lease_until>`+r.recordingCleanupClockSQL()), time.Now().UnixMilli(), recordingCleanupJobLease.Milliseconds(), job.ProcessedCount, job.RemainingCount, job.DeletedCount, job.DeletedRefs, job.SkippedCount, job.FailedCount, job.FreedBytes, job.ID, r.recordingCleanupOwner)
	if err != nil {
		return err
	}
	if count, err := updated.RowsAffected(); err != nil {
		return err
	} else if count != 1 {
		return errRecordingCleanupJobLost
	}
	return nil
}

func logRecordingCleanupJob(job RecordingCleanupJob, state, phase string, err error) {
	log.Printf("[recorder] recording cleanup job job_id=%q state=%s phase=%s total=%d processed=%d remaining=%d deleted=%d deleted_refs=%d skipped=%d failed=%d freed_bytes=%d reason=%s", job.ID, state, phase, job.TotalCount, job.ProcessedCount, job.RemainingCount, job.DeletedCount, job.DeletedRefs, job.SkippedCount, job.FailedCount, job.FreedBytes, observability.ErrorKind(err))
}

func (r *Recorder) finishRecordingCleanupJob(job RecordingCleanupJob, state, message string) {
	if (state == "completed" || state == "completed_with_errors") && r.recordingCleanupLocallyCancelled(job.ID) {
		state, message = "cancelled", ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	now := time.Now().UnixMilli()
	// Cancel racing the last object still wins over successful completion.
	var finalState string
	err := r.db.QueryRowContext(ctx, r.bind(`UPDATE recording_cleanup_jobs SET state=CASE WHEN state='cancelling' AND ? IN ('completed','completed_with_errors') THEN 'cancelled' ELSE ? END, updated_at=?, finished_at=?, lease_until=0, processed_count=?, remaining_count=?, deleted_count=?, deleted_refs=?, skipped_count=?, failed_count=?, freed_bytes=?, error=? WHERE id=? AND owner=? AND `+recordingCleanupActiveSQL+` AND lease_until>`+r.recordingCleanupClockSQL()+` RETURNING state`), state, state, now, now, job.ProcessedCount, job.RemainingCount, job.DeletedCount, job.DeletedRefs, job.SkippedCount, job.FailedCount, job.FreedBytes, message, job.ID, r.recordingCleanupOwner).Scan(&finalState)
	if err != nil {
		logRecordingCleanupJob(job, state, "finish_persistence_failed", err)
	} else {
		logRecordingCleanupJob(job, finalState, "finished", nil)
	}
	if err := r.pruneRecordingCleanupJobs(ctx); err != nil {
		logRecordingCleanupJob(job, state, "history_prune_failed", err)
	}
}

func (r *Recorder) runRecordingCleanupJob(job RecordingCleanupJob, plan recordingCleanupPlan) {
	defer r.workers.Done()
	defer func() {
		clear(plan.candidates)
		r.recordingCleanupMu.Lock()
		r.recordingCleanupInFlight--
		if r.recordingCleanupJobID == job.ID {
			r.recordingCleanupJobID, r.recordingCleanupCancel = "", false
		}
		r.recordingCleanupMu.Unlock()
	}()
	heartbeatCtx, stopHeartbeat := context.WithCancel(context.Background())
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		r.recordingCleanupHeartbeat(heartbeatCtx, job.ID)
	}()
	defer func() { stopHeartbeat(); <-heartbeatDone }()
	execution := &recordingCleanupJobExecution{id: job.ID, owner: r.recordingCleanupOwner}
	for _, candidate := range plan.candidates {
		if r.recordingCleanupLocallyCancelled(job.ID) {
			r.finishRecordingCleanupJob(job, "cancelled", "")
			return
		}
		if r.shutdownCtx.Err() != nil {
			r.finishRecordingCleanupJob(job, "interrupted", recordingCleanupInterrupted)
			return
		}
		checkCtx, cancel := context.WithTimeout(r.shutdownCtx, 10*time.Second)
		current, err := r.refreshRecordingCleanupJob(checkCtx, job.ID)
		cancel()
		if err != nil {
			state, message := "failed", recordingCleanupFailed
			if r.shutdownCtx.Err() != nil || errors.Is(err, errRecordingCleanupJobLost) {
				state, message = "interrupted", recordingCleanupInterrupted
			}
			logRecordingCleanupJob(job, state, "preflight_failed", err)
			r.finishRecordingCleanupJob(job, state, message)
			return
		}
		if job.State == "queued" {
			job.State = current.State
			logRecordingCleanupJob(job, job.State, "started", nil)
		}
		if current.State == "cancelling" {
			r.finishRecordingCleanupJob(job, "cancelled", "")
			return
		}
		// No request context or cancellation signal is passed to the current
		// object. Only its own bounded deadline can interrupt its safe attempt.
		objectCtx, cancel := context.WithTimeout(context.Background(), recordingCleanupJobObjectTime)
		result, err := r.cleanupRecordingBatchForJob(objectCtx, plan.streamID, plan.cutoff, []recordingCandidate{candidate}, time.Time{}, execution)
		cancel()
		if errors.Is(err, errRecordingCleanupJobStop) {
			r.finishRecordingCleanupJob(job, "cancelled", "")
			return
		}
		if errors.Is(err, errRecordingCleanupJobLost) || errors.Is(err, errRecordingCleanupShutdown) {
			r.finishRecordingCleanupJob(job, "interrupted", recordingCleanupInterrupted)
			return
		}
		if err != nil {
			// Unclassified errors come from task-level setup, reference/SQL
			// checks or transaction setup. Stop closed rather than repeating
			// a broken database query for every unattempted candidate.
			logRecordingCleanupJob(job, "failed", "object_setup_failed", err)
			r.finishRecordingCleanupJob(job, "failed", recordingCleanupFailed)
			return
		}
		// The legacy helper's processedCount is not reliable on early errors.
		// One frozen candidate is passed at a time; use only classified item
		// outcomes. Unattempted candidates are never counted as successes.
		if result.DeletedCount+result.SkippedCount+result.FailedCount == 0 {
			result.FailedCount = 1
		}
		job.ProcessedCount++
		job.RemainingCount = job.TotalCount - job.ProcessedCount
		job.DeletedCount += result.DeletedCount
		job.DeletedRefs += result.DeletedRefs
		job.SkippedCount += result.SkippedCount
		job.FailedCount += result.FailedCount
		job.FreedBytes += result.FreedBytes
		if err := r.saveRecordingCleanupJobProgress(job); err != nil {
			logRecordingCleanupJob(job, "failed", "progress_failed", err)
			r.finishRecordingCleanupJob(job, "failed", recordingCleanupFailed)
			return
		}
		if r.dbDriver != "postgres" && job.RemainingCount > 0 {
			// Give queued SQLite cancellation writers (and playback publishers)
			// a scheduling turn between objects rather than immediately taking
			// the single writer lock again. No recorder file lock is held here.
			yield := time.NewTimer(25 * time.Millisecond)
			select {
			case <-r.shutdownCtx.Done():
				yield.Stop()
			case <-yield.C:
			}
		}
	}
	state, message := "completed", ""
	if job.FailedCount > 0 {
		state, message = "completed_with_errors", recordingCleanupItemErrors
	}
	if r.shutdownCtx.Err() != nil {
		state, message = "interrupted", recordingCleanupInterrupted
	}
	r.finishRecordingCleanupJob(job, state, message)
}
