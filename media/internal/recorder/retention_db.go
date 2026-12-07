package recorder

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

const retentionRefTime = `COALESCE(NULLIF(m.end_wall_ms,0), NULLIF(m.start_wall_ms,0), m.created_at)`
const retentionCalibrationRef = `(m.kind = 'calibration' OR EXISTS (
 SELECT 1 FROM calibrations c WHERE c.snapshot_ref = m.ref_id OR c.snapshot_ref = '/api/media/' || m.ref_id OR c.snapshot_ref = m.path))`
const retentionStagedMediaRef = `EXISTS (SELECT 1 FROM media_archive_jobs j WHERE j.path=m.path)`

// Finished notification failures are no longer retried. Pending notifications
// and clips may be leased by another worker, so leave the parent intact until
// that work finishes. Unprocessed alerts remain available to the operator.
const retentionEligibleEvent = `b.occurred_at < ? AND b.status IN ('notified','acked','confirmed','false_positive')
 AND NOT EXISTS (SELECT 1 FROM notification_outbox n WHERE n.business_event_id=b.id AND n.status='pending')
 AND NOT EXISTS (SELECT 1 FROM event_clip_jobs j WHERE j.business_event_id=b.id AND j.status='pending')
 AND NOT EXISTS (SELECT 1 FROM media_refs m WHERE m.business_event_id=b.id AND (` + retentionCalibrationRef + ` OR ` + retentionStagedMediaRef + ` OR ` + retentionRefTime + ` >= ?))`

const retentionEligibleRef = `COALESCE(m.business_event_id,'') = '' AND m.kind IN ('snapshot','clip','patrol')
 AND ` + retentionRefTime + ` < ? AND NOT ` + retentionCalibrationRef + `
 AND NOT ` + retentionStagedMediaRef + `
 AND NOT EXISTS (SELECT 1 FROM segments g WHERE g.path=m.path)
 AND NOT EXISTS (SELECT 1 FROM segment_archives a WHERE a.object_key=m.path)`

const retentionEligibleDetection = `d.wall_time_ms < ? AND NOT EXISTS (
 SELECT 1 FROM rule_matches rm WHERE rm.completed_at=0 AND rm.detection_event_id=d.event_id)`

const retentionEligibleOutbox = `n.created_at < ? AND n.status IN ('sent','failed')
 AND NOT EXISTS (SELECT 1 FROM business_events b WHERE b.id=n.business_event_id)`

type retentionDBSelection struct {
	kind, table, alias, key, predicate string
}

var retentionDBSelections = []retentionDBSelection{
	{"detection", "detection_events", "d", "event_id", retentionEligibleDetection},
	{"event", "business_events", "b", "id", retentionEligibleEvent},
	{"reference", "media_refs", "m", "ref_id", retentionEligibleRef},
	{"notification", "notification_outbox", "n", "id", retentionEligibleOutbox},
	{"match", "rule_matches", "rm", "id", `rm.occurred_at < ? AND rm.completed_at > 0`},
	{"feedback", "false_positive_feedback", "f", "id", `f.created_at < ? AND NOT EXISTS (SELECT 1 FROM business_events b WHERE b.id=f.business_event_id)`},
}

func cutoffArgs(kind string, cutoff int64) []any {
	if kind == "event" {
		return []any{cutoff, cutoff}
	}
	return []any{cutoff}
}

func (r *Recorder) previewRetentionDB(ctx context.Context, tx *sql.Tx, job *RetentionJob) error {
	for _, s := range retentionDBSelections {
		// Snapshot primary keys in the database without loading detection history
		// into application memory. No business row is changed during preview.
		query := `INSERT INTO retention_cleanup_items(job_id,kind,item_key)
 SELECT ?,?,CAST(` + s.alias + `.` + s.key + ` AS TEXT) FROM ` + s.table + ` ` + s.alias + ` WHERE ` + s.predicate
		result, err := tx.ExecContext(ctx, r.bind(query), append([]any{job.ID, s.kind}, cutoffArgs(s.kind, job.BeforeMS)...)...)
		if err != nil {
			return fmt.Errorf("plan %s: %w", s.table, err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		job.Database.Candidates += count
	}
	_, err := tx.ExecContext(ctx, r.bind(`INSERT INTO retention_cleanup_items(job_id,kind,item_key,status)
 SELECT ?, 'event_reference', m.ref_id, 'detail' FROM media_refs m JOIN retention_cleanup_items i
 ON i.job_id=? AND i.kind='event' AND i.item_key=m.business_event_id`), job.ID, job.ID)
	if err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, r.bind(`SELECT COUNT(*) FROM business_events b WHERE b.occurred_at < ? AND NOT EXISTS (
 SELECT 1 FROM retention_cleanup_items i WHERE i.job_id=? AND i.kind='event' AND i.item_key=b.id)`), job.BeforeMS, job.ID).Scan(&job.Database.Protected)
}

func (r *Recorder) runRetentionDB(ctx context.Context, job RetentionJob) error {
	for _, selection := range retentionDBSelections {
		for {
			more, err := r.executeRetentionDBBatch(ctx, job, selection)
			if err != nil {
				return fmt.Errorf("delete %s: %w", selection.table, err)
			}
			if !more {
				break
			}
		}
	}
	return nil
}

func (r *Recorder) executeRetentionDBBatch(ctx context.Context, job RetentionJob, selection retentionDBSelection) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	tx, err := r.beginRetentionBatch(ctx, job.ID, job.owner)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	more, err := r.retentionDBBatch(ctx, tx, job, selection)
	if err != nil {
		return false, err
	}
	return more, tx.Commit()
}

func retentionPlaceholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func (r *Recorder) retentionDBBatch(ctx context.Context, tx *sql.Tx, job RetentionJob, sel retentionDBSelection) (bool, error) {
	batchKeys, err := r.retentionDBKeys(ctx, tx, job.ID, sel.kind)
	if err != nil || len(batchKeys) == 0 {
		return false, err
	}
	key := sel.alias + "." + sel.key
	if sel.kind == "feedback" {
		key = `CAST(` + key + ` AS TEXT)`
	}
	filter := sel.predicate + ` AND ` + key + ` IN (` + retentionPlaceholders(len(batchKeys)) + `)`
	args := append(cutoffArgs(sel.kind, job.BeforeMS), batchKeys...)
	var rows *sql.Rows
	if sel.kind == "event" {
		lock := ""
		if r.dbDriver == "postgres" {
			lock = " FOR UPDATE"
		}
		filter += ` AND NOT EXISTS (SELECT 1 FROM media_refs m WHERE m.business_event_id=b.id AND ` + retentionProjectedRefs + `)`
		rows, err = tx.QueryContext(ctx, r.bind(`SELECT b.id FROM business_events b WHERE `+filter+lock), append(args, job.ID)...)
	} else {
		rows, err = tx.QueryContext(ctx, r.bind(`DELETE FROM `+sel.table+` AS `+sel.alias+` WHERE `+filter+` RETURNING CAST(`+sel.key+` AS TEXT)`), args...)
	}
	if err != nil {
		return false, err
	}
	removed, err := retentionScanKeys(rows)
	if err != nil {
		return false, err
	}
	if sel.kind == "event" && len(removed) > 0 {
		if err := r.deleteRetentionEvents(ctx, tx, removed); err != nil {
			return false, err
		}
	}
	if err := r.retentionDBMark(ctx, tx, job.ID, sel.kind, "deleted", removed); err != nil {
		return false, err
	}
	return true, r.retentionDBMark(ctx, tx, job.ID, sel.kind, "skipped", batchKeys)
}

func (r *Recorder) retentionDBKeys(ctx context.Context, tx *sql.Tx, jobID, kind string) ([]any, error) {
	rows, err := tx.QueryContext(ctx, r.bind(`SELECT item_key FROM retention_cleanup_items
 WHERE job_id=? AND kind=? AND status='pending' ORDER BY item_key LIMIT 250`), jobID, kind)
	if err != nil {
		return nil, err
	}
	return retentionScanKeys(rows)
}

func retentionScanKeys(rows *sql.Rows) ([]any, error) {
	defer rows.Close()
	var ids []any
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *Recorder) retentionDBMark(ctx context.Context, tx *sql.Tx, id, kind, status string, keys []any) error {
	if len(keys) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, r.bind(`UPDATE retention_cleanup_items SET status=? WHERE job_id=? AND kind=? AND status='pending' AND item_key IN (`+retentionPlaceholders(len(keys))+`)`), append([]any{status, id, kind}, keys...)...)
	return err
}

func (r *Recorder) deleteRetentionEvents(ctx context.Context, tx *sql.Tx, ids []any) error {
	for _, table := range []string{"media_refs", "false_positive_feedback", "event_clip_jobs", "notification_outbox", "business_events"} {
		key := "business_event_id"
		if table == "business_events" {
			key = "id"
		}
		if _, err := tx.ExecContext(ctx, r.bind(`DELETE FROM `+table+` WHERE `+key+` IN (`+retentionPlaceholders(len(ids))+`)`), ids...); err != nil {
			return err
		}
	}
	return nil
}

// A preview may project only the references this specific job intends to
// remove. Runtime checks always query the actual surviving references.
const retentionProjectedRefs = `NOT EXISTS (SELECT 1 FROM retention_cleanup_items i WHERE i.job_id=? AND (
 i.kind IN ('reference','event_reference') AND i.item_key=m.ref_id))`

func (r *Recorder) retentionPathFacts(ctx context.Context, db retentionQueryer, key, jobID string, cutoff int64) (protected bool, mediaTime int64, err error) {
	query := `SELECT
 EXISTS (SELECT 1 FROM media_refs m WHERE m.path=? AND ` + retentionProjectedRefs + `) OR
 EXISTS (SELECT 1 FROM segments g WHERE g.path=?) OR
 EXISTS (SELECT 1 FROM segment_archives a WHERE a.object_key=?) OR
 EXISTS (SELECT 1 FROM media_archive_jobs j WHERE j.path=?) OR
 EXISTS (SELECT 1 FROM calibrations c LEFT JOIN media_refs m
 ON c.snapshot_ref=m.ref_id OR c.snapshot_ref='/api/media/' || m.ref_id WHERE c.snapshot_ref=? OR m.path=?),
 COALESCE((SELECT MAX(` + retentionRefTime + `) FROM media_refs m WHERE m.path=?),0)`
	// An empty job ID projects no removals and therefore checks all references.
	err = db.QueryRowContext(ctx, r.bind(query), key, jobID, key, key, key, key, key, key).Scan(&protected, &mediaTime)
	return protected || mediaTime >= cutoff, mediaTime, err
}

type retentionQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}
