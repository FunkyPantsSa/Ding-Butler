package store

import (
	"context"
	"database/sql"
)

const detectionEventColumns = `event_id, session_id, stream_id, type, confidence, COALESCE(bbox_json,''), COALESCE(track_id,''), pts, wall_time_ms, calibration_version, COALESCE(model_version,''), COALESCE(payload_json,'{}'), created_at`

func scanDetectionEvent(rows *sql.Rows) (DetectionEventRow, error) {
	var d DetectionEventRow
	err := rows.Scan(
		&d.EventID, &d.SessionID, &d.StreamID, &d.Type, &d.Confidence, &d.BBoxJSON,
		&d.TrackID, &d.PTS, &d.WallTimeMS, &d.CalibrationVersion, &d.ModelVersion, &d.PayloadJSON, &d.CreatedAt,
	)
	return d, err
}

func collectDetectionEvents(rows *sql.Rows, out []DetectionEventRow) ([]DetectionEventRow, error) {
	defer rows.Close()
	for rows.Next() {
		event, err := scanDetectionEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, event)
	}
	return out, rows.Err()
}

func (s *Store) ListDetectionsBetween(ctx context.Context, fromMS, toMS int64) ([]DetectionEventRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+detectionEventColumns+`
		 FROM detection_events WHERE wall_time_ms >= ? AND wall_time_ms <= ? ORDER BY wall_time_ms ASC LIMIT 10000`,
		fromMS, toMS,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DetectionEventRow
	for rows.Next() {
		if d, err := scanDetectionEvent(rows); err == nil {
			out = append(out, d)
		}
	}
	return out, nil
}

// ListRecentDetections returns the most recent detection events for a stream,
// optionally filtered by detection type, with wall_time_ms >= sinceMS.
func (s *Store) ListRecentDetections(ctx context.Context, streamID, detType string, sinceMS int64, limit int, minConfidence ...float64) ([]DetectionEventRow, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > 20 {
		limit = 20
	}
	q := `SELECT ` + detectionEventColumns + `
		 FROM detection_events WHERE stream_id = ?`
	args := []any{streamID}
	if detType != "" {
		q += " AND type = ?"
		args = append(args, detType)
	}
	if len(minConfidence) > 0 {
		q += " AND confidence >= ? AND confidence <= 1"
		args = append(args, minConfidence[0])
	}
	q += " AND wall_time_ms >= ? ORDER BY wall_time_ms DESC LIMIT ?"
	args = append(args, sinceMS, limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return collectDetectionEvents(rows, nil)
}
