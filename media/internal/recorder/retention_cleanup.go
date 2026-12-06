package recorder

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
)

const retentionCleanupSchema = `CREATE TABLE IF NOT EXISTS retention_cleanup_jobs (
 id TEXT PRIMARY KEY,
 state TEXT NOT NULL,
 owner TEXT NOT NULL DEFAULT '',
 storage_id TEXT NOT NULL,
 before_ms INTEGER NOT NULL,
 retain_hours INTEGER NOT NULL,
 created_at INTEGER NOT NULL,
 started_at INTEGER NOT NULL DEFAULT 0,
 expires_at INTEGER NOT NULL,
 lease_until INTEGER NOT NULL DEFAULT 0,
 preview TEXT NOT NULL DEFAULT '{}'
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_retention_cleanup_active ON retention_cleanup_jobs ((1)) WHERE state='running';
CREATE INDEX IF NOT EXISTS idx_retention_cleanup_created ON retention_cleanup_jobs(created_at, id);
CREATE TABLE IF NOT EXISTS retention_cleanup_items (
 job_id TEXT NOT NULL,
 kind TEXT NOT NULL,
 item_key TEXT NOT NULL,
 payload TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL DEFAULT 'pending',
 reason TEXT NOT NULL DEFAULT '',
 local_deleted INTEGER NOT NULL DEFAULT 0,
 remote_deleted INTEGER NOT NULL DEFAULT 0,
 local_bytes INTEGER NOT NULL DEFAULT 0,
 remote_bytes INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(job_id, kind, item_key)
);
CREATE INDEX IF NOT EXISTS idx_retention_cleanup_pending ON retention_cleanup_items(job_id,kind,status,item_key);`

const retentionPreviewTTL = 5 * time.Minute

var (
	ErrRetentionRequest  = errors.New("retain_hours must be an integer between 1 and 87600; execution requires confirmation")
	ErrRetentionPreview  = errors.New("cleanup preview expired or storage changed; preview again")
	ErrRetentionJob      = errors.New("cleanup job not found")
	ErrRetentionConflict = errors.New("another cleanup is running or this job cannot be resumed")
	errRetentionLease    = errors.New("cleanup job ownership expired or changed")
)

type RetentionTotals struct {
	Candidates int64 `json:"candidates"`
	Bytes      int64 `json:"bytes"`
	Protected  int64 `json:"protected"`
	Deleted    int64 `json:"deleted"`
	FreedBytes int64 `json:"freed_bytes"`
}

type RetentionIssue struct {
	Area   string `json:"area"`
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

type RetentionJob struct {
	ID               string           `json:"id"`
	State            string           `json:"state"`
	Trigger          string           `json:"trigger"`
	RetainHours      int              `json:"retain_hours"`
	BeforeMS         int64            `json:"before_ms"`
	ExpiresAt        int64            `json:"expires_at"`
	CreatedAt        int64            `json:"created_at"`
	Database         RetentionTotals  `json:"database"`
	Local            RetentionTotals  `json:"local"`
	RustFS           RetentionTotals  `json:"rustfs"`
	RustFSActive     bool             `json:"rustfs_active"`
	Remaining        int64            `json:"remaining"`
	Skipped          int64            `json:"skipped"`
	Failed           int64            `json:"failed"`
	Issues           []RetentionIssue `json:"issues"`
	owner, storageID string
}

func (r *Recorder) retentionActiveSQL() string {
	return `SELECT EXISTS (SELECT 1 FROM retention_cleanup_jobs WHERE state='running' AND lease_until>` + r.recordingCleanupClockSQL() + `)`
}

func (r *Recorder) recordingOrRetentionActiveSQL() string {
	return `SELECT EXISTS (SELECT 1 FROM recording_cleanup_jobs WHERE ` + recordingCleanupActiveSQL + ` AND lease_until>` + r.recordingCleanupClockSQL() + `) OR (` + r.retentionActiveSQL() + `)`
}

func (r *Recorder) expireRetentionJobs(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `UPDATE retention_cleanup_jobs SET state='interrupted', lease_until=0 WHERE state='running' AND lease_until<=`+r.recordingCleanupClockSQL())
	return err
}

func (r *Recorder) pruneRetentionJobs(ctx context.Context) error {
	if err := r.expireRetentionJobs(ctx); err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	oldest := now - (30 * 24 * time.Hour).Milliseconds()
	scheduledOldest := now - (24 * time.Hour).Milliseconds()
	source := `json_extract(preview, '$.trigger')`
	if r.dbDriver == "postgres" {
		source = `preview::jsonb ->> 'trigger'`
	}
	condition := `(state IN ('planning','preview') AND expires_at<=?) OR
 (state NOT IN ('planning','preview','running') AND (created_at<? OR (created_at<? AND (` + source + `)='scheduled')))`
	args := []any{now, oldest, scheduledOldest}
	var expired bool
	err := r.db.QueryRowContext(ctx, r.bind(`SELECT EXISTS (SELECT 1 FROM retention_cleanup_jobs WHERE `+condition+`)`), args...).Scan(&expired)
	if err != nil || !expired {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := r.lockRecordingCleanupClaim(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, r.bind(`DELETE FROM retention_cleanup_items WHERE job_id IN (SELECT id FROM retention_cleanup_jobs WHERE `+condition+`)`), args...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, r.bind(`DELETE FROM retention_cleanup_jobs WHERE `+condition), args...); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Recorder) PreviewRetention(ctx context.Context, retainHours int) (RetentionJob, error) {
	return r.previewRetentionAt(ctx, retainHours, time.Now(), "manual")
}

func (r *Recorder) previewRetentionAt(ctx context.Context, retainHours int, now time.Time, trigger string) (RetentionJob, error) {
	if retainHours < 1 || retainHours > 87600 {
		return RetentionJob{}, ErrRetentionRequest
	}
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return RetentionJob{}, err
	}
	defer finish()
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	storageID, remote, err := r.retentionStorage()
	if err != nil {
		return RetentionJob{}, err
	}
	job := RetentionJob{
		ID: uuid.NewString(), State: "preview", Trigger: trigger, RetainHours: retainHours, RustFSActive: remote != nil,
		BeforeMS: now.Add(-time.Duration(retainHours) * time.Hour).UnixMilli(), CreatedAt: now.UnixMilli(), storageID: storageID,
		ExpiresAt: now.Add(retentionPreviewTTL).UnixMilli(),
	}
	if err := r.planRetentionDatabase(ctx, &job); err != nil {
		return RetentionJob{}, err
	}
	if err := r.planRetentionMedia(ctx, &job, remote); err != nil {
		return RetentionJob{}, err
	}
	job.ExpiresAt = time.Now().Add(retentionPreviewTTL).UnixMilli()
	preview, err := json.Marshal(job)
	if err != nil {
		return RetentionJob{}, err
	}
	_, err = r.db.ExecContext(ctx, r.bind(`UPDATE retention_cleanup_jobs SET state='preview', preview=?, expires_at=? WHERE id=? AND state='planning'`), string(preview), job.ExpiresAt, job.ID)
	return job, err
}

func (r *Recorder) planRetentionDatabase(ctx context.Context, job *RetentionJob) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, r.bind(`INSERT INTO retention_cleanup_jobs(id,state,storage_id,before_ms,retain_hours,created_at,expires_at)
 VALUES (?,'planning',?,?,?,?,?)`), job.ID, job.storageID, job.BeforeMS, job.RetainHours, job.CreatedAt, job.ExpiresAt)
	if err != nil {
		return err
	}
	if err := r.previewRetentionDB(ctx, tx, job); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Recorder) readRetentionJob(ctx context.Context, db retentionQueryer, filter string, args ...any) (RetentionJob, error) {
	var job RetentionJob
	var preview, state, owner, scope string
	var cutoff, expiry int64
	var hours int
	err := db.QueryRowContext(ctx, r.bind(`SELECT preview,state,owner,storage_id,before_ms,expires_at,retain_hours FROM retention_cleanup_jobs WHERE `+filter), args...).
		Scan(&preview, &state, &owner, &scope, &cutoff, &expiry, &hours)
	if errors.Is(err, sql.ErrNoRows) {
		return job, ErrRetentionJob
	}
	if err != nil {
		return job, err
	}
	if err := json.Unmarshal([]byte(preview), &job); err != nil {
		return job, err
	}
	job.State, job.owner, job.storageID = state, owner, scope
	if job.Trigger == "" {
		job.Trigger = "manual"
	}
	job.BeforeMS, job.ExpiresAt, job.RetainHours = cutoff, expiry, hours
	return job, nil
}

// LatestRetention returns the active job first so reloading the page can
// recover an accepted confirmation even when its HTTP response was lost.
func (r *Recorder) LatestRetention(ctx context.Context) (*RetentionJob, error) {
	job, err := r.readRetentionJob(ctx, r.db, `state NOT IN ('planning','preview') ORDER BY CASE WHEN state='running' THEN 0 ELSE 1 END, started_at DESC, id DESC LIMIT 1`)
	if errors.Is(err, ErrRetentionJob) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	err = r.retentionProgress(ctx, &job)
	return &job, err
}

func (r *Recorder) GetRetention(ctx context.Context, id string) (RetentionJob, error) {
	if !ValidRecordingCleanupJobID(id) {
		return RetentionJob{}, ErrRetentionJob
	}
	job, err := r.readRetentionJob(ctx, r.db, `id=? AND state NOT IN ('planning','preview')`, id)
	if err != nil {
		return job, err
	}
	err = r.retentionProgress(ctx, &job)
	return job, err
}

func (r *Recorder) retentionProgress(ctx context.Context, job *RetentionJob) error {
	rows, err := r.db.QueryContext(ctx, r.bind(`SELECT kind,status,COUNT(*),SUM(local_deleted),SUM(remote_deleted),SUM(local_bytes),SUM(remote_bytes)
 FROM retention_cleanup_items WHERE job_id=? GROUP BY kind,status`), job.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, status string
		var count, local, remote, localBytes, remoteBytes int64
		if err := rows.Scan(&kind, &status, &count, &local, &remote, &localBytes, &remoteBytes); err != nil {
			return err
		}
		job.Local.Deleted += local
		job.Local.FreedBytes += localBytes
		job.RustFS.Deleted += remote
		job.RustFS.FreedBytes += remoteBytes
		switch status {
		case "deleted":
			if kind != "local" && kind != "rustfs" {
				job.Database.Deleted += count
			}
		case "skipped":
			job.Skipped += count
		case "failed":
			job.Failed += count
		case "pending":
			job.Remaining += count
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	issues, err := r.db.QueryContext(ctx, r.bind(`SELECT kind,item_key,reason FROM retention_cleanup_items
 WHERE job_id=? AND status IN ('skipped','failed') AND reason<>'' ORDER BY CASE status WHEN 'failed' THEN 0 ELSE 1 END,kind,item_key LIMIT 20`), job.ID)
	if err != nil {
		return err
	}
	defer issues.Close()
	for issues.Next() {
		var issue RetentionIssue
		if err := issues.Scan(&issue.Area, &issue.Key, &issue.Reason); err != nil {
			return err
		}
		job.Issues = append(job.Issues, issue)
	}
	return issues.Err()
}

func (r *Recorder) StartRetention(ctx context.Context, id string, confirm, resume bool) (RetentionJob, error) {
	if !confirm || !ValidRecordingCleanupJobID(id) {
		return RetentionJob{}, ErrRetentionRequest
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	return r.startRetention(ctx, id, resume, "")
}

func (r *Recorder) startRetention(ctx context.Context, id string, resume bool, runToken string) (RetentionJob, error) {
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return RetentionJob{}, err
	}
	defer finish()
	storageID, _, err := r.retentionStorage()
	if err != nil {
		return RetentionJob{}, err
	}
	job, launch, err := r.claimRetention(ctx, id, storageID, resume, runToken)
	if err != nil || !launch {
		return job, err
	}
	r.mu.Lock()
	// beginOperation keeps Close waiting through this Add and worker launch.
	r.workers.Add(1)
	r.mu.Unlock()
	go r.runRetention(job)
	return job, nil
}

func (r *Recorder) claimRetention(ctx context.Context, id, storageID string, resume bool, runToken string) (RetentionJob, bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return RetentionJob{}, false, err
	}
	defer tx.Rollback()
	if err := r.lockRecordingCleanupClaim(ctx, tx); err != nil {
		return RetentionJob{}, false, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE retention_cleanup_jobs SET state='interrupted', lease_until=0 WHERE state='running' AND lease_until<=`+r.recordingCleanupClockSQL())
	if err != nil {
		return RetentionJob{}, false, err
	}
	job, err := r.readRetentionJob(ctx, tx, `id=? AND state<>'planning'`, id)
	if err != nil {
		return RetentionJob{}, false, err
	}
	if job.State == "running" || !resume && job.State != "preview" {
		return job, false, tx.Commit() // same confirmation is idempotent
	}
	if job.storageID != storageID || job.State == "preview" && time.Now().UnixMilli() >= job.ExpiresAt {
		return RetentionJob{}, false, ErrRetentionPreview
	}
	if job.Trigger == "scheduled" && job.State == "preview" {
		var authorized bool
		if runToken == "" {
			return RetentionJob{}, false, ErrRetentionPreview
		}
		err := tx.QueryRowContext(ctx, r.bind(`SELECT EXISTS (SELECT 1 FROM retention_cleanup_policy
 WHERE id=1 AND enabled=1 AND retain_hours=? AND run_token=?)`), job.RetainHours, runToken).Scan(&authorized)
		if err != nil {
			return RetentionJob{}, false, err
		}
		if !authorized {
			return RetentionJob{}, false, errRetentionPolicyChanged
		}
	}
	if resume && job.State != "failed" && job.State != "interrupted" && job.State != "completed_with_errors" {
		return RetentionJob{}, false, ErrRetentionConflict
	}
	var active bool
	if err := tx.QueryRowContext(ctx, r.recordingOrRetentionActiveSQL()).Scan(&active); err != nil {
		return RetentionJob{}, false, err
	}
	if active {
		return RetentionJob{}, false, ErrRetentionConflict
	}
	job.State, job.owner = "running", uuid.NewString()
	if _, err := tx.ExecContext(ctx, r.bind(`UPDATE retention_cleanup_jobs SET state='running',owner=?,started_at=?,lease_until=`+r.recordingCleanupClockSQL()+`+? WHERE id=?`), job.owner, time.Now().UnixMilli(), recordingCleanupJobLease.Milliseconds(), id); err != nil {
		return RetentionJob{}, false, err
	}
	if runToken != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE retention_cleanup_policy SET run_token='' WHERE id=1`); err != nil {
			return RetentionJob{}, false, err
		}
	}
	if resume {
		if _, err := tx.ExecContext(ctx, r.bind(`UPDATE retention_cleanup_items SET status='pending', reason='' WHERE job_id=? AND status='failed'`), id); err != nil {
			return RetentionJob{}, false, err
		}
	}
	return job, true, tx.Commit()
}

func (r *Recorder) beginRetentionBatch(ctx context.Context, id, owner string) (*sql.Tx, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err := r.lockRetentionJob(ctx, tx, &recordingCleanupJobExecution{id: id, owner: owner, retention: true}); err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (r *Recorder) lockRetentionJob(ctx context.Context, tx *sql.Tx, execution *recordingCleanupJobExecution) error {
	result, err := tx.ExecContext(ctx, r.bind(`UPDATE retention_cleanup_jobs SET lease_until=`+r.recordingCleanupClockSQL()+`+?
 WHERE id=? AND state='running' AND owner=? AND lease_until>`+r.recordingCleanupClockSQL()), recordingCleanupJobLease.Milliseconds(), execution.id, execution.owner)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		err = errRetentionLease
	}
	return err
}

func (r *Recorder) runRetention(job RetentionJob) {
	defer r.workers.Done()
	err := r.runRetentionDB(r.shutdownCtx, job)
	if err == nil {
		err = r.runRetentionMedia(r.shutdownCtx, job)
	}
	state := "completed"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err != nil {
		log.Printf("[recorder] retention job id=%s stopped: %T", job.ID, err)
		state = "failed"
		if r.shutdownCtx.Err() != nil || errors.Is(err, errRetentionLease) {
			state = "interrupted"
		}
	} else {
		var failed bool
		if err := r.db.QueryRowContext(ctx, r.bind(`SELECT EXISTS (SELECT 1 FROM retention_cleanup_items WHERE job_id=? AND status='failed')`), job.ID).Scan(&failed); err != nil {
			state = "failed"
		} else if failed {
			state = "completed_with_errors"
		}
	}
	_, err = r.db.ExecContext(ctx, r.bind(`UPDATE retention_cleanup_jobs SET state=?,lease_until=0 WHERE id=? AND state='running' AND owner=?`), state, job.ID, job.owner)
	if err != nil {
		log.Printf("[recorder] could not persist retention job result id=%s: %T", job.ID, err)
	}
}

func (r *Recorder) addRetentionItem(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, id, kind, key string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, r.bind(`INSERT INTO retention_cleanup_items(job_id,kind,item_key,payload) VALUES (?,?,?,?)`), id, kind, key, string(data))
	if err != nil {
		return fmt.Errorf("plan retention item: %w", err)
	}
	return nil
}
