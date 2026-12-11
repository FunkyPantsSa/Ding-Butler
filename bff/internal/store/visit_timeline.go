package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

const RuleVisitEventType = "rule_visit"

func visitWhere(f BusinessEventFilter) (string, []any) {
	conditions := []string{"1=1"}
	var args []any
	for _, filter := range []struct {
		column string
		value  string
	}{{"stream_id", f.StreamID}, {"zone_id", f.ZoneID}} {
		if filter.value != "" {
			conditions = append(conditions, "v."+filter.column+"=?")
			args = append(args, filter.value)
		}
	}
	if f.FromMS > 0 {
		conditions = append(conditions, "(CASE WHEN v.end_ms>0 THEN v.end_ms ELSE v.last_ms END)>=?")
		args = append(args, f.FromMS)
	}
	if f.ToMS > 0 {
		conditions = append(conditions, "v.start_ms<=?")
		args = append(args, f.ToMS)
	}
	return " WHERE " + strings.Join(conditions, " AND "), args
}

func (s *Store) ruleVisitEvent(ctx context.Context, visit RuleVisit) (*BusinessEvent, error) {
	var evidence map[string]any
	if err := json.Unmarshal([]byte(visit.JSON), &evidence); err != nil {
		return nil, err
	}
	delete(evidence, "samples")
	evidence["visit_id"] = visit.ID
	evidence["zone_id"] = visit.ZoneID
	evidence["zone_name"] = visit.ZoneName
	evidence["entry_wall_ms"] = visit.StartMS
	evidence["last_observed_wall_ms"] = visit.LastMS
	evidence["entry_confirmed_wall_ms"] = visit.ConfirmedMS
	evidence["exit_wall_ms"] = visit.EndMS
	evidence["end_reason"] = visit.EndReason
	duration := visit.LastMS - visit.StartMS
	status := "observing"
	if visit.EndReason != "" {
		duration = visit.EndMS - visit.StartMS
		status = "ended"
	}
	evidence["observed_duration_ms"] = duration
	var definition string
	err := s.db.QueryRowContext(ctx, `SELECT definition_json FROM alert_rule_revisions WHERE rule_id=? AND revision=?`,
		visit.RuleID, visit.Revision).Scan(&definition)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var config struct {
		When struct {
			StatisticsScope string `json:"statistics_scope"`
			Entity          struct {
				Capability string `json:"capability"`
			} `json:"entity"`
		} `json:"when"`
	}
	if definition != "" {
		if err := json.Unmarshal([]byte(definition), &config); err != nil {
			return nil, err
		}
		evidence["definition"] = json.RawMessage(definition)
		evidence["capability"] = config.When.Entity.Capability
		evidence["statistics_scope"] = config.When.StatisticsScope
	}
	return &BusinessEvent{
		ID: visit.ID, EventType: RuleVisitEventType, RecordType: "visit", StreamID: visit.StreamID,
		OccurredAt: visit.StartMS, CreatedAt: visit.StartMS, Status: status, RuleName: visit.RuleName,
		RuleID: visit.RuleID, RuleVersion: visit.Revision, TriggerEvidence: evidence,
		DetectionEventIDs: []string{}, SnapshotURL: visitSnapshotURL(visit.ID),
	}, nil
}

func (s *Store) GetTimelineEvent(ctx context.Context, id string) (*BusinessEvent, error) {
	if strings.HasPrefix(id, "rv_") {
		visit, err := s.GetRuleVisit(ctx, id)
		if err != nil {
			return nil, err
		}
		return s.ruleVisitEvent(ctx, visit)
	}
	event, err := s.GetBusinessEvent(ctx, id)
	if err != nil {
		return nil, err
	}
	if visitID, ok := event.TriggerEvidence["visit_id"].(string); ok && strings.HasPrefix(visitID, "rv_") {
		visit, err := s.GetRuleVisit(ctx, visitID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil {
			record, err := s.ruleVisitEvent(ctx, visit)
			if err != nil {
				return nil, err
			}
			event.Visit = record.TriggerEvidence
		}
	}
	if matchID, ok := event.TriggerEvidence["match_id"].(string); ok && strings.HasPrefix(matchID, "rm_") {
		visits, err := s.ListRuleVisitsSuppressedBy(ctx, matchID, 100)
		if err != nil {
			return nil, err
		}
		for _, visit := range visits {
			event.SuppressedVisits = append(event.SuppressedVisits, TimelineVisitLink{ID: visit.ID, StartMS: visit.StartMS})
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT channel,status FROM notification_outbox WHERE business_event_id=? ORDER BY channel,id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var delivery NotificationDelivery
		if err := rows.Scan(&delivery.Channel, &delivery.Status); err != nil {
			return nil, err
		}
		event.NotificationDelivery = append(event.NotificationDelivery, delivery)
	}
	return event, rows.Err()
}

type TimelineVisitLink struct {
	EndMS   int64  `json:"end_ms,omitempty"`
	Active  bool   `json:"active,omitempty"`
	ID      string `json:"id"`
	StartMS int64  `json:"start_ms"`
}

type NotificationDelivery struct {
	Channel string `json:"channel"`
	Status  string `json:"status"`
}
