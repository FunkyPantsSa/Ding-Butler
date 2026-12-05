package store

import "context"

// ListStreamDetectionsBetween returns a chronological page for a recording
// window. afterTimeMS/afterEventID form an exclusive keyset cursor; an empty
// event ID requests the first page. The caller can request one extra row to
// determine whether another page is available.
func (s *Store) ListStreamDetectionsBetween(ctx context.Context, streamID, detType string, fromMS, toMS, afterTimeMS int64, afterEventID string, limit int, minConfidence float64) ([]DetectionEventRow, error) {
	limit = max(1, min(limit, 10001))
	query := `SELECT event_id, session_id, stream_id, type, confidence, COALESCE(bbox_json,''), COALESCE(track_id,''), pts, wall_time_ms, calibration_version, COALESCE(model_version,''), COALESCE(payload_json,'{}'), created_at
		FROM detection_events WHERE stream_id = ? AND wall_time_ms >= ? AND wall_time_ms <= ? AND confidence >= ? AND confidence <= 1`
	args := []any{streamID, fromMS, toMS, minConfidence}
	if detType != "" {
		query += " AND type = ?"
		args = append(args, detType)
	}
	if afterEventID != "" {
		query += " AND (wall_time_ms > ? OR (wall_time_ms = ? AND event_id > ?))"
		args = append(args, afterTimeMS, afterTimeMS, afterEventID)
	}
	query += " ORDER BY wall_time_ms ASC, event_id ASC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DetectionEventRow
	for rows.Next() {
		var row DetectionEventRow
		if err := rows.Scan(&row.EventID, &row.SessionID, &row.StreamID, &row.Type, &row.Confidence, &row.BBoxJSON, &row.TrackID, &row.PTS, &row.WallTimeMS, &row.CalibrationVersion, &row.ModelVersion, &row.PayloadJSON, &row.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
