package store

import (
	"context"
	"strings"
)

const visitGroupPrefix = "vg_"

type TimelineVisitGroup struct {
	Count      int                 `json:"count"`
	DurationMS int64               `json:"duration_ms"`
	StartMS    int64               `json:"start_ms"`
	EndMS      int64               `json:"end_ms"`
	Visits     []TimelineVisitLink `json:"visits,omitempty"`
}

func compactVisits(f BusinessEventFilter) bool {
	return f.CompactVisits && f.IncludeVisits && f.EventType == "" && f.Severity == "" && f.ZoneID == ""
}

// These windows group rows for display only. The rule's rolling window, and its
// decision about whether these visits trigger an alert, belong to the evaluator.
func (s *Store) compactVisitCTE(filter BusinessEventFilter) (string, []any) {
	alertWhere, args := businessEventWhere(filter)
	visitsWhere, visitArgs := visitWhere(filter)
	evidence := "CASE WHEN json_valid(trigger_evidence_json) THEN trigger_evidence_json ELSE '{}' END"
	linked := `SELECT json_extract(evidence,'$.visit_id') AS visit_id FROM visible_alerts
		UNION SELECT json_extract(p.value,'$.visit_id') FROM visible_alerts, json_each(evidence,'$.segments') p
		WHERE p.type='object'`
	window := "CAST(json_extract(r.definition_json,'$.when.accumulation_window_ms') AS BIGINT)"
	if s.Driver() == "postgres" {
		evidence = "COALESCE(NULLIF(trigger_evidence_json,''),'{}')::jsonb"
		linked = `SELECT evidence->>'visit_id' AS visit_id FROM visible_alerts
			UNION SELECT p->>'visit_id' FROM visible_alerts, jsonb_array_elements(
				CASE WHEN jsonb_typeof(evidence->'segments')='array' THEN evidence->'segments' ELSE '[]'::jsonb END
			) p`
		window = "CAST(r.definition_json::jsonb#>>'{when,accumulation_window_ms}' AS BIGINT)"
	}
	return `WITH visible_alerts AS (
		SELECT ` + timelineAlertColumns + `, ` + evidence + ` AS evidence FROM business_events` + alertWhere + `
	), linked_visits AS (` + linked + `), compact_visits AS (
		SELECT v.id, v.stream_id, v.zone_name, v.rule_id, v.rule_name, v.revision, v.scope_key,
			v.start_ms, CASE WHEN v.end_ms>0 THEN v.end_ms ELSE v.last_ms END AS visit_end,
			CASE WHEN v.end_reason='' THEN 1 ELSE 0 END AS active,
			CASE WHEN ` + window + ` BETWEEN 100 AND 3600000 THEN ` + window + ` ELSE 300000 END AS window_ms
		FROM rule_visits v LEFT JOIN alert_rule_revisions r ON v.rule_id=r.rule_id AND v.revision=r.revision
		` + visitsWhere + ` AND NOT EXISTS (SELECT 1 FROM linked_visits WHERE visit_id=v.id)
	), grouped_visits AS (
		SELECT v.*, ROW_NUMBER() OVER (group_window ORDER BY start_ms,id) AS position,
			COUNT(*) OVER group_window AS visit_count,
			SUM(visit_end-start_ms) OVER group_window AS duration_ms,
			MAX(start_ms) OVER group_window AS latest_start,
			MAX(visit_end) OVER group_window AS latest_end,
			MAX(active) OVER group_window AS any_active
		FROM compact_visits v WINDOW group_window AS (PARTITION BY scope_key, start_ms / window_ms)
	) `, append(args, visitArgs...)
}

// timelineVisitGroup uses the first visible visit as the group identity. Links
// remain usable after a new alert incorporates that visit or the list is filtered.
func (s *Store) timelineVisitGroup(ctx context.Context, id string, from, to int64) (*BusinessEvent, error) {
	anchor, err := s.GetRuleVisit(ctx, strings.TrimPrefix(id, visitGroupPrefix))
	if err != nil {
		return nil, err
	}
	cte, args := s.compactVisitCTE(BusinessEventFilter{IncludeVisits: true, StreamID: anchor.StreamID, FromMS: from, ToMS: to})
	args = append(args, anchor.ScopeKey, anchor.StartMS)
	rows, err := s.db.QueryContext(ctx, cte+`
		SELECT id, start_ms, visit_end, active, visit_count, duration_ms, latest_start, latest_end, any_active
		FROM grouped_visits WHERE scope_key=? AND start_ms / window_ms = CAST(? AS BIGINT) / window_ms
		ORDER BY start_ms,id LIMIT 100`, args...)
	if err != nil {
		return nil, err
	}
	group := &TimelineVisitGroup{}
	var latest int64
	var active int
	for rows.Next() {
		var item TimelineVisitLink
		var itemActive int
		if err := rows.Scan(&item.ID, &item.StartMS, &item.EndMS, &itemActive, &group.Count, &group.DurationMS, &latest, &group.EndMS, &active); err != nil {
			rows.Close()
			return nil, err
		}
		item.Active = itemActive != 0
		group.Visits = append(group.Visits, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if group.Count == 0 {
		event, err := s.ruleVisitEvent(ctx, anchor)
		if err == nil {
			event.ID = id
		}
		return event, err
	}
	group.StartMS = group.Visits[0].StartMS
	status := "ended"
	if active != 0 {
		status = "observing"
	}
	return &BusinessEvent{
		ID: id, StreamID: anchor.StreamID, EventType: RuleVisitEventType, RecordType: "visit",
		RuleID: anchor.RuleID, RuleName: anchor.RuleName, RuleVersion: anchor.Revision,
		OccurredAt: latest, CreatedAt: group.StartMS, Status: status, Summary: anchor.ZoneName,
		DetectionEventIDs: []string{}, VisitGroup: group, SnapshotURL: visitSnapshotURL(group.Visits[0].ID),
	}, nil
}

// GetFilteredTimelineEvent retains the time range of an opened group so its
// details match the visible list. Direct links to individual records are stable.
func (s *Store) GetFilteredTimelineEvent(ctx context.Context, id string, from, to int64) (*BusinessEvent, error) {
	if strings.HasPrefix(id, visitGroupPrefix) {
		return s.timelineVisitGroup(ctx, id, from, to)
	}
	return s.GetTimelineEvent(ctx, id)
}

func visitSnapshotURL(id string) string { return "/api/events/" + id + "/snapshot" }

func (s *Store) compactTimelineCount(ctx context.Context, filter BusinessEventFilter) (*int64, error) {
	cte, args := s.compactVisitCTE(filter)
	var count int64
	err := s.db.QueryRowContext(ctx, cte+`SELECT (SELECT COUNT(*) FROM visible_alerts)
		+ (SELECT COUNT(*) FROM grouped_visits WHERE position=1)`, args...).Scan(&count)
	return &count, err
}
