package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

var ErrEventPagination = errors.New("page must be positive and page_size must be between 1 and 100")

type BusinessEventPage struct {
	Events   []BusinessEvent `json:"events"`
	Page     int             `json:"page"`
	PageSize int             `json:"page_size"`
	HasMore  bool            `json:"has_more"`
}

type BusinessEventStats struct {
	Total         int64 `json:"total"`
	Pending       int64 `json:"pending"`
	Acked         int64 `json:"acked"`
	FalsePositive int64 `json:"false_positive"`
	High          int64 `json:"high"`
}

// businessEventWhere is shared by the list and aggregate queries so statistics
// describe the same filtered timeline, rather than just the visible page.
func businessEventWhere(streamID, eventType string, fromMS, toMS int64) (string, []any) {
	var conds []string
	var args []any
	if streamID != "" {
		conds = append(conds, "stream_id = ?")
		args = append(args, streamID)
	}
	if eventType != "" {
		conds = append(conds, "event_type = ?")
		args = append(args, eventType)
	}
	if fromMS > 0 {
		conds = append(conds, "occurred_at >= ?")
		args = append(args, fromMS)
	}
	if toMS > 0 {
		conds = append(conds, "occurred_at <= ?")
		args = append(args, toMS)
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

func (s *Store) ListBusinessEventPage(ctx context.Context, streamID, eventType string, fromMS, toMS int64, page, pageSize int) (*BusinessEventPage, error) {
	maxInt := int(^uint(0) >> 1)
	if page < 1 || pageSize < 1 || pageSize > 100 || page-1 > maxInt/pageSize {
		return nil, ErrEventPagination
	}
	list, err := s.queryBusinessEvents(ctx, streamID, eventType, fromMS, toMS, pageSize+1, (page-1)*pageSize)
	if err != nil {
		return nil, err
	}
	more := len(list) > pageSize
	if more {
		list = list[:pageSize]
	}
	// The lookahead row only determines whether another page exists. Resolve
	// media and detection data for the page the user actually requested.
	s.enrichBusinessEvents(ctx, list)
	return &BusinessEventPage{Events: list, Page: page, PageSize: pageSize, HasMore: more}, nil
}

func (s *Store) BusinessEventStatistics(ctx context.Context, streamID, eventType string, fromMS, toMS int64) (*BusinessEventStats, error) {
	where, args := businessEventWhere(streamID, eventType, fromMS, toMS)
	var stats BusinessEventStats
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN status NOT IN ('acked', 'confirmed', 'false_positive') THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status IN ('acked', 'confirmed') THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status = 'false_positive' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN severity = 'high' THEN 1 ELSE 0 END),0)
		FROM business_events`+where, args...).Scan(&stats.Total, &stats.Pending, &stats.Acked, &stats.FalsePositive, &stats.High)
	if err != nil {
		return nil, err
	}
	return &stats, nil
}

func (s *Store) queryBusinessEvents(ctx context.Context, streamID, eventType string, fromMS, toMS int64, limit, offset int) ([]BusinessEvent, error) {
	where, args := businessEventWhere(streamID, eventType, fromMS, toMS)
	q := `SELECT id, stream_id, event_type, severity, dedup_key, detection_event_ids_json, COALESCE(summary,''), status, occurred_at, created_at, COALESCE(rule_id,''), COALESCE(rule_name,''), COALESCE(rule_version,0), COALESCE(trigger_evidence_json,'{}') FROM business_events` + where + ` ORDER BY occurred_at DESC, id DESC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []BusinessEvent{}
	for rows.Next() {
		var be BusinessEvent
		var idsRaw, evidenceRaw string
		if err := rows.Scan(&be.ID, &be.StreamID, &be.EventType, &be.Severity, &be.DedupKey, &idsRaw, &be.Summary, &be.Status, &be.OccurredAt, &be.CreatedAt, &be.RuleID, &be.RuleName, &be.RuleVersion, &evidenceRaw); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(idsRaw), &be.DetectionEventIDs)
		_ = json.Unmarshal([]byte(evidenceRaw), &be.TriggerEvidence)
		list = append(list, be)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return list, nil
}

func (s *Store) enrichBusinessEvents(ctx context.Context, list []BusinessEvent) {
	for i := range list {
		s.attachMediaURLs(ctx, &list[i])
		s.attachDetectionBBox(ctx, &list[i])
	}
}
