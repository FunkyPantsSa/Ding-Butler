package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

var ErrEventPagination = errors.New("page must be positive and page_size must be between 1 and 100")

type BusinessEventFilter struct {
	CompactVisits bool
	IncludeVisits bool
	ZoneID        string
	StreamID      string
	EventType     string
	Severity      string
	FromMS        int64
	ToMS          int64
}

type BusinessEventPage struct {
	Events   []BusinessEvent `json:"events"`
	Page     int             `json:"page"`
	PageSize int             `json:"page_size"`
	HasMore  bool            `json:"has_more"`
	Severity string          `json:"severity,omitempty"`
}

type BusinessEventStats struct {
	TimelineCount *int64 `json:"timeline_count,omitempty"`
	VisitCount    int64  `json:"visit_count,omitempty"`
	Total         int64  `json:"total"`
	Pending       int64  `json:"pending"`
	Acked         int64  `json:"acked"`
	FalsePositive int64  `json:"false_positive"`
	High          int64  `json:"high"`
	Severity      string `json:"severity,omitempty"`
}

// businessEventWhere is shared by the list and aggregate queries so statistics
// describe the same filtered timeline, rather than just the visible page.
func businessEventWhere(filter BusinessEventFilter) (string, []any) {
	var conds []string
	var args []any
	if filter.StreamID != "" {
		conds = append(conds, "stream_id = ?")
		args = append(args, filter.StreamID)
	}
	if filter.EventType != "" {
		conds = append(conds, "event_type = ?")
		args = append(args, filter.EventType)
	}
	if filter.Severity != "" {
		conds = append(conds, "severity = ?")
		args = append(args, filter.Severity)
	}
	if filter.FromMS > 0 {
		conds = append(conds, "occurred_at >= ?")
		args = append(args, filter.FromMS)
	}
	if filter.ToMS > 0 {
		conds = append(conds, "occurred_at <= ?")
		args = append(args, filter.ToMS)
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

func (s *Store) ListBusinessEventPage(ctx context.Context, filter BusinessEventFilter, page, pageSize int) (*BusinessEventPage, error) {
	maxInt := int(^uint(0) >> 1)
	if page < 1 || pageSize < 1 || pageSize > 100 || page-1 > maxInt/pageSize {
		return nil, ErrEventPagination
	}
	list, err := s.queryBusinessEvents(ctx, filter, pageSize+1, (page-1)*pageSize)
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
	return &BusinessEventPage{Events: list, Page: page, PageSize: pageSize, HasMore: more, Severity: filter.Severity}, nil
}

func (s *Store) BusinessEventStatistics(ctx context.Context, filter BusinessEventFilter) (*BusinessEventStats, error) {
	where, args := businessEventWhere(filter)
	stats := BusinessEventStats{Severity: filter.Severity}
	if filter.EventType != RuleVisitEventType && filter.ZoneID == "" {
		err := s.db.QueryRowContext(ctx, `SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN status NOT IN ('acked', 'confirmed', 'false_positive') THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status IN ('acked', 'confirmed') THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status = 'false_positive' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN severity = 'high' THEN 1 ELSE 0 END),0)
		FROM business_events`+where, args...).Scan(&stats.Total, &stats.Pending, &stats.Acked, &stats.FalsePositive, &stats.High)
		if err != nil {
			return nil, err
		}
	}
	if includesRuleVisits(filter) {
		cond, vars := visitWhere(filter)
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM rule_visits v`+cond, vars...).Scan(&stats.VisitCount); err != nil {
			return nil, err
		}
		stats.Total += stats.VisitCount
	}
	if compactVisits(filter) {
		count, err := s.compactTimelineCount(ctx, filter)
		if err != nil {
			return nil, err
		}
		stats.TimelineCount = count
	}
	return &stats, nil
}

func includesRuleVisits(f BusinessEventFilter) bool {
	return f.Severity == "" && (f.EventType == RuleVisitEventType || f.IncludeVisits && f.EventType == "")
}

const timelineAlertColumns = `id, stream_id, event_type, severity, dedup_key, detection_event_ids_json,
	COALESCE(summary,'') AS summary, status, occurred_at, created_at, COALESCE(rule_id,'') AS rule_id, COALESCE(rule_name,'') AS rule_name,
	COALESCE(rule_version,0) AS rule_version, COALESCE(trigger_evidence_json,'{}') AS trigger_evidence_json, '' AS record_type`

// The grouped path paginates the actual display rows, keeping a group on one
// page and using the same query for its count in the pagination controls.
func (s *Store) queryBusinessEvents(ctx context.Context, filter BusinessEventFilter, limit, offset int) ([]BusinessEvent, error) {
	var prefix, q string
	var args []any
	if compactVisits(filter) {
		prefix, args = s.compactVisitCTE(filter)
		q = `SELECT ` + timelineAlertColumns + `,0,0,0,0,'' FROM visible_alerts
			UNION ALL SELECT CASE WHEN visit_count>1 THEN 'vg_' || id ELSE id END,
			stream_id,'rule_visit','','','[]',zone_name,CASE WHEN any_active=1 THEN 'observing' ELSE 'ended' END,
			latest_start,start_ms,rule_id,rule_name,revision,'{}','visit',
			visit_count,duration_ms,start_ms,latest_end,id FROM grouped_visits WHERE position=1`
	} else {
		var where string
		where, args = businessEventWhere(filter)
		q = `SELECT ` + timelineAlertColumns + `,0,0,0,0,'' FROM business_events` + where
		if filter.ZoneID != "" {
			q = "SELECT * FROM (" + q + ") AS alert_rows WHERE 1=0"
		}
		if includesRuleVisits(filter) {
			cond, vars := visitWhere(filter)
			q += ` UNION ALL SELECT v.id, v.stream_id, 'rule_visit', '', '', '[]', v.zone_name,
				CASE WHEN v.end_reason='' THEN 'observing' ELSE 'ended' END, v.start_ms, v.start_ms,
				v.rule_id, v.rule_name, v.revision, '{}', 'visit',0,0,0,0,v.id
				FROM rule_visits v` + cond
			args = append(args, vars...)
		}
	}
	q = prefix + "SELECT * FROM (" + q + ") AS timeline ORDER BY occurred_at DESC, id DESC LIMIT ? OFFSET ?"
	args = append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []BusinessEvent{}
	for rows.Next() {
		var be BusinessEvent
		var idsRaw, evidenceRaw, previewID string
		var group TimelineVisitGroup
		if err := rows.Scan(&be.ID, &be.StreamID, &be.EventType, &be.Severity, &be.DedupKey, &idsRaw, &be.Summary, &be.Status, &be.OccurredAt, &be.CreatedAt, &be.RuleID, &be.RuleName, &be.RuleVersion, &evidenceRaw, &be.RecordType, &group.Count, &group.DurationMS, &group.StartMS, &group.EndMS, &previewID); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(idsRaw), &be.DetectionEventIDs)
		_ = json.Unmarshal([]byte(evidenceRaw), &be.TriggerEvidence)
		if previewID != "" {
			be.SnapshotURL = visitSnapshotURL(previewID)
			if group.Count > 0 {
				be.VisitGroup = &group
			}
		}
		list = append(list, be)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return list, nil
}

func (s *Store) enrichBusinessEvents(ctx context.Context, list []BusinessEvent) {
	for i := range list {
		if list[i].RecordType == "visit" {
			continue
		}
		s.attachMediaURLs(ctx, &list[i])
		s.attachDetectionBBox(ctx, &list[i])
	}
}
