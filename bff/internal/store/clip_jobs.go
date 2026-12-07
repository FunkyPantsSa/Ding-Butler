package store

import (
	"context"
	"database/sql"
	"strings"
)

// ClipJob refers to wall-clock milliseconds, not a detector's stream PTS.
type ClipJob struct {
	BusinessEventID string
	StreamID        string
	OccurredAt      int64
	Attempts        int
}

// InsertEventSnapshotRef guards the in-flight snapshot against an event clear
// or camera deletion while the media service was capturing the frame.
func (s *Store) InsertEventSnapshotRef(ctx context.Context, ref MediaRef) (bool, error) {
	kind := "snapshot"
	if ref.Kind == "annotated_snapshot" || ref.Kind == MatchedSnapshotKind {
		kind = ref.Kind
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO media_refs (ref_id, business_event_id, stream_id, kind, path, start_pts, end_pts, created_at)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?
		WHERE EXISTS (SELECT 1 FROM business_events WHERE id = ?)
		AND EXISTS (SELECT 1 FROM streams WHERE id = ?)
		ON CONFLICT(ref_id) DO NOTHING`,
		ref.RefID, ref.BusinessEventID, ref.StreamID, kind, ref.Path, ref.StartPTS, ref.EndPTS, ref.CreatedAt,
		ref.BusinessEventID, ref.StreamID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ClaimClipJob atomically leases work, so multiple workers cannot export the
// same event. An interrupted process leaves a lease that can later be retried.
func (s *Store) ClaimClipJob(ctx context.Context, nowMS, leaseUntilMS int64) (*ClipJob, error) {
	var job ClipJob
	query := `UPDATE event_clip_jobs
		SET attempts = attempts + 1, next_attempt_at = ?
		WHERE business_event_id = (
			SELECT j.business_event_id FROM event_clip_jobs j
			JOIN business_events b ON b.id = j.business_event_id
			JOIN streams s ON s.id = j.stream_id
			WHERE j.status = 'pending' AND j.next_attempt_at <= ?
			ORDER BY j.next_attempt_at LIMIT 1
		)
		RETURNING business_event_id, stream_id, occurred_at, attempts`
	if s.Driver() == "postgres" {
		query = strings.Replace(query, "ORDER BY j.next_attempt_at LIMIT 1", "ORDER BY j.next_attempt_at LIMIT 1 FOR UPDATE OF j SKIP LOCKED", 1)
	}
	err := s.db.QueryRowContext(ctx, query, leaseUntilMS, nowMS).
		Scan(&job.BusinessEventID, &job.StreamID, &job.OccurredAt, &job.Attempts)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &job, err
}

func (s *Store) RetryClipJob(ctx context.Context, job *ClipJob, nextMS int64, cause string) error {
	status := "pending"
	if job.Attempts >= 5 {
		status = "failed"
	}
	_, err := s.db.ExecContext(ctx, `UPDATE event_clip_jobs SET status = ?, next_attempt_at = ?, last_error = ? WHERE business_event_id = ?`,
		status, nextMS, cause, job.BusinessEventID)
	return err
}

// FailClipJob stops retries when the required recording cannot be recovered.
// Keep the actual attempt count for diagnostics rather than exhausting it.
func (s *Store) FailClipJob(ctx context.Context, job *ClipJob, cause string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE event_clip_jobs SET status = 'failed', last_error = ? WHERE business_event_id = ?`,
		cause, job.BusinessEventID)
	return err
}

// CompleteClipJob only attaches the archive while both its event and camera
// still exist. Clearing events or deleting a camera cannot resurrect references.
func (s *Store) CompleteClipJob(ctx context.Context, job *ClipJob, ref MediaRef) (bool, error) {
	startWallMS, endWallMS := mediaRefWallTimes(ref)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO media_refs (ref_id, business_event_id, stream_id, kind, path, start_pts, end_pts, start_wall_ms, end_wall_ms, created_at)
		SELECT ?, ?, ?, 'clip', ?, ?, ?, ?, ?, ?
		WHERE EXISTS (SELECT 1 FROM business_events WHERE id = ?)
		AND EXISTS (SELECT 1 FROM streams WHERE id = ?)
		AND EXISTS (SELECT 1 FROM event_clip_jobs WHERE business_event_id = ?)
		ON CONFLICT(ref_id) DO UPDATE SET path = excluded.path, start_pts = excluded.start_pts, end_pts = excluded.end_pts,
		start_wall_ms = excluded.start_wall_ms, end_wall_ms = excluded.end_wall_ms`,
		ref.RefID, job.BusinessEventID, job.StreamID, ref.Path, ref.StartPTS, ref.EndPTS, startWallMS, endWallMS, ref.CreatedAt,
		job.BusinessEventID, job.StreamID, job.BusinessEventID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, `DELETE FROM event_clip_jobs WHERE business_event_id = ?`, job.BusinessEventID); err != nil {
		return false, err
	}
	return n > 0, tx.Commit()
}
