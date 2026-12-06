package recorder

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrRecordingCacheMinutes = errors.New("local_cache_minutes must be an integer between 10 and 525600")

type RecordingCachePolicy struct {
	LocalCacheMinutes int  `json:"local_cache_minutes"`
	ManagedByUnified  bool `json:"local_cache_managed_by_unified"`
}

func (r *Recorder) recordingCacheMinutes(ctx context.Context, db retentionQueryer) (int, error) {
	var minutes int
	err := db.QueryRowContext(ctx, `SELECT retain_minutes FROM recording_cache_policy WHERE id=1`).Scan(&minutes)
	if errors.Is(err, sql.ErrNoRows) {
		return r.retainMinutes, nil
	}
	return minutes, err
}

func (r *Recorder) SetRecordingCacheMinutes(ctx context.Context, minutes int) (RecordingCachePolicy, error) {
	if minutes < 10 || minutes > 525600 {
		return RecordingCachePolicy{}, ErrRecordingCacheMinutes
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordingCachePolicy{}, err
	}
	defer tx.Rollback()
	if err := r.lockRecordingCleanupClaim(ctx, tx); err != nil {
		return RecordingCachePolicy{}, err
	}
	policy, err := readRetentionPolicy(ctx, tx)
	if err != nil {
		return RecordingCachePolicy{}, err
	}
	if _, err := tx.ExecContext(ctx, r.bind(`INSERT INTO recording_cache_policy(id,retain_minutes) VALUES(1,?)
ON CONFLICT(id) DO UPDATE SET retain_minutes=excluded.retain_minutes`), minutes); err != nil {
		return RecordingCachePolicy{}, err
	}
	return RecordingCachePolicy{LocalCacheMinutes: minutes, ManagedByUnified: policy.Enabled}, tx.Commit()
}

func cacheCutoff(now time.Time, minutes int) int64 {
	return now.Add(-time.Duration(minutes) * time.Minute).UnixMilli()
}
