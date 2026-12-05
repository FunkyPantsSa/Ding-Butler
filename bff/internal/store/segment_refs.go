package store

import (
	"context"
	"time"
)

// EnsureSegmentMediaRef never turns a stale media-service query into an orphan
// playback reference. The segment identity and media metadata come from the
// shared index in the same statement that creates/reuses its reference.
//
// PostgreSQL holds a key-share lock on the source segment until this statement
// commits. Recording cleanup must lock that segment before deleting its refs,
// so it either removes this new reference or wins first and leaves no source
// row to insert. SQLite's single-statement writer lock provides that ordering.
func (s *Store) EnsureSegmentMediaRef(ctx context.Context, segmentID string, expected MediaRef) (bool, error) {
	if segmentID == "" || expected.RefID == "" || expected.StreamID == "" || expected.Path == "" {
		return false, nil
	}
	createdAt := expected.CreatedAt
	if createdAt <= 0 {
		createdAt = time.Now().UnixMilli()
	}
	source := `SELECT stream_id, path, start_pts, end_pts, start_wall_ms, end_wall_ms
		FROM segments WHERE segment_id = ? AND stream_id = ? AND path = ?
		AND start_wall_ms = ? AND end_wall_ms = ?`
	if s.Driver() == "postgres" {
		source += ` FOR KEY SHARE`
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO media_refs
		(ref_id, business_event_id, stream_id, kind, path, start_pts, end_pts, start_wall_ms, end_wall_ms, created_at)
		SELECT ?, '', g.stream_id, 'segment', g.path, g.start_pts, g.end_pts, g.start_wall_ms, g.end_wall_ms, ?
		FROM (`+source+`) g WHERE 1 = 1
		ON CONFLICT(ref_id) DO UPDATE SET
			start_pts = excluded.start_pts, end_pts = excluded.end_pts,
			start_wall_ms = excluded.start_wall_ms, end_wall_ms = excluded.end_wall_ms
		WHERE media_refs.kind = 'segment' AND COALESCE(media_refs.business_event_id, '') = ''
			AND media_refs.stream_id = excluded.stream_id AND media_refs.path = excluded.path`,
		expected.RefID, createdAt, segmentID, expected.StreamID, expected.Path, expected.StartWallMS, expected.EndWallMS)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}
