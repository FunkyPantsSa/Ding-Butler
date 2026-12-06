package recorder

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/observability"
	"github.com/google/uuid"
)

const retentionScheduleSchema = `CREATE TABLE IF NOT EXISTS retention_cleanup_policy (
 id INTEGER PRIMARY KEY CHECK(id=1),
 enabled INTEGER NOT NULL CHECK(enabled IN (0,1)),
 retain_hours INTEGER NOT NULL CHECK(retain_hours BETWEEN 1 AND 87600),
 next_run_at INTEGER NOT NULL,
 run_token TEXT NOT NULL DEFAULT '',
 last_issue TEXT NOT NULL DEFAULT ''
);
INSERT INTO retention_cleanup_policy(id,enabled,retain_hours,next_run_at) VALUES (1,0,3,0) ON CONFLICT(id) DO NOTHING;`

const retentionScheduleInterval = 5 * time.Minute
const retentionSchedulePoll = 5 * time.Second

var errRetentionPolicyChanged = errors.New("automatic cleanup policy changed before the job started")

type RetentionPolicy struct {
	Enabled     bool   `json:"enabled"`
	RetainHours int    `json:"retain_hours"`
	NextRunAt   int64  `json:"next_run_at"`
	LastIssue   string `json:"last_issue"`
}

func readRetentionPolicy(ctx context.Context, db retentionQueryer) (RetentionPolicy, error) {
	var policy RetentionPolicy
	var enabled int
	err := db.QueryRowContext(ctx, `SELECT enabled,retain_hours,next_run_at,last_issue FROM retention_cleanup_policy WHERE id=1`).
		Scan(&enabled, &policy.RetainHours, &policy.NextRunAt, &policy.LastIssue)
	policy.Enabled = enabled == 1
	return policy, err
}

func (r *Recorder) RetentionPolicy(ctx context.Context) (RetentionPolicy, error) {
	return readRetentionPolicy(ctx, r.db)
}

func (r *Recorder) SetRetentionPolicy(ctx context.Context, enabled bool, retainHours int) (RetentionPolicy, error) {
	if retainHours < 1 || retainHours > 87600 {
		return RetentionPolicy{}, ErrRetentionRequest
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return RetentionPolicy{}, err
	}
	defer tx.Rollback()
	if err := r.lockRecordingCleanupClaim(ctx, tx); err != nil {
		return RetentionPolicy{}, err
	}
	policy, err := readRetentionPolicy(ctx, tx)
	if err != nil {
		return RetentionPolicy{}, err
	}
	if policy.Enabled == enabled && policy.RetainHours == retainHours {
		return policy, tx.Commit()
	}
	policy = RetentionPolicy{Enabled: enabled, RetainHours: retainHours}
	flag := 0
	if enabled {
		flag = 1
		if err := tx.QueryRowContext(ctx, r.bind(`SELECT `+r.recordingCleanupClockSQL()+`+?`), retentionScheduleInterval.Milliseconds()).Scan(&policy.NextRunAt); err != nil {
			return RetentionPolicy{}, err
		}
	}
	_, err = tx.ExecContext(ctx, r.bind(`UPDATE retention_cleanup_policy SET enabled=?,retain_hours=?,next_run_at=?,run_token='',last_issue='' WHERE id=1`), flag, retainHours, policy.NextRunAt)
	if err != nil {
		return RetentionPolicy{}, err
	}
	return policy, tx.Commit()
}

type dueRetentionRun struct {
	token string
	hours int
	now   time.Time
}

func (r *Recorder) reserveRetentionRun(ctx context.Context) (dueRetentionRun, error) {
	var due bool
	query := `SELECT EXISTS (SELECT 1 FROM retention_cleanup_policy WHERE id=1 AND enabled=1 AND next_run_at<=` + r.recordingCleanupClockSQL() + `)`
	if err := r.db.QueryRowContext(ctx, query).Scan(&due); err != nil || !due {
		return dueRetentionRun{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return dueRetentionRun{}, err
	}
	defer tx.Rollback()
	if err := r.lockRecordingCleanupClaim(ctx, tx); err != nil {
		return dueRetentionRun{}, err
	}
	policy, err := readRetentionPolicy(ctx, tx)
	if err != nil || !policy.Enabled {
		return dueRetentionRun{}, err
	}
	var now int64
	if err := tx.QueryRowContext(ctx, `SELECT `+r.recordingCleanupClockSQL()).Scan(&now); err != nil || now < policy.NextRunAt {
		return dueRetentionRun{}, err
	}
	var active bool
	if err := tx.QueryRowContext(ctx, r.recordingOrRetentionActiveSQL()).Scan(&active); err != nil {
		return dueRetentionRun{}, err
	}
	var run dueRetentionRun
	lastIssue := "busy"
	if !active {
		run = dueRetentionRun{token: uuid.NewString(), hours: policy.RetainHours, now: time.UnixMilli(now)}
		lastIssue = ""
	}
	// Advance from the reserved slot to preserve cadence. After downtime or
	// a long task, coalesce missed slots into one tick rather than queueing them.
	interval := retentionScheduleInterval.Milliseconds()
	next := policy.NextRunAt + ((now-policy.NextRunAt)/interval+1)*interval
	if _, err := tx.ExecContext(ctx, r.bind(`UPDATE retention_cleanup_policy SET next_run_at=?,run_token=?,last_issue=? WHERE id=1`), next, run.token, lastIssue); err != nil {
		return dueRetentionRun{}, err
	}
	return run, tx.Commit()
}

func (r *Recorder) runScheduledRetention(ctx context.Context) {
	pollCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	run, err := r.reserveRetentionRun(pollCtx)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("[recorder] automatic retention schedule check failed reason=%s", observability.ErrorKind(err))
		}
		return
	}
	if run.token == "" {
		return
	}
	job, err := r.previewRetentionAt(ctx, run.hours, run.now, "scheduled")
	if err != nil {
		r.recordRetentionScheduleIssue(ctx, run.token, "planning_failed", err)
		return
	}
	startCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_, err = r.startRetention(startCtx, job.ID, false, run.token)
	if err != nil && !errors.Is(err, errRetentionPolicyChanged) {
		issue := "start_failed"
		if errors.Is(err, ErrRetentionConflict) {
			issue = "busy"
		}
		r.recordRetentionScheduleIssue(ctx, run.token, issue, err)
	}
}

func (r *Recorder) recordRetentionScheduleIssue(ctx context.Context, token, issue string, cause error) {
	if ctx.Err() != nil {
		return
	}
	log.Printf("[recorder] automatic retention did not start issue=%s reason=%s", issue, observability.ErrorKind(cause))
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := r.db.ExecContext(ctx, r.bind(`UPDATE retention_cleanup_policy SET last_issue=? WHERE id=1 AND run_token=?`), issue, token); err != nil {
		log.Printf("[recorder] automatic retention status update failed reason=%s", observability.ErrorKind(err))
	}
}

// Policy changes and legacy deletions share the recording cleanup claim lock.
func (r *Recorder) legacyRetentionAllowed(ctx context.Context, tx *sql.Tx) (bool, error) {
	if err := r.lockRecordingCleanupClaim(ctx, tx); err != nil {
		return false, err
	}
	policy, err := readRetentionPolicy(ctx, tx)
	return !policy.Enabled && err == nil, err
}
