package events

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/rules"
)

func TestTwoRulesOnOneObservationRetainIndependentAlertsAndEvidence(t *testing.T) {
	c, st, _ := setupConsumer(t)
	ctx := context.Background()
	ch := c.sse.Subscribe()
	defer c.sse.Unsubscribe(ch)
	for _, id := range []string{"ar_cat", "ar_pet"} {
		candidate := &rules.Candidate{EventType: "zone_enter", Severity: "medium", Summary: "进入阳台", DedupKey: "match_" + id,
			RuleID: id, RuleName: "阳台进入", RuleVersion: 2,
			Evidence: map[string]any{"zone_id": "balcony", "species": "cat", "detection_event_ids": []string{"entry-1", "entry-2"}},
		}
		for range 2 {
			if err := c.MaterializeBusinessEvent(ctx, "cam1", candidate, "entry-2", 1000, 2000); err != nil {
				t.Fatal(err)
			}
		}
	}
	assertAlertCount(t, st, 2)
	alerts, _ := st.ListBusinessEvents(ctx, "cam1", "", 0, 0, 10)
	for _, alert := range alerts {
		if alert.RuleID == "" || alert.RuleVersion != 2 || alert.TriggerEvidence["zone_id"] != "balcony" || len(alert.DetectionEventIDs) != 2 {
			t.Fatalf("missing evidence: %+v", alert)
		}
	}
	items, _ := st.ListOutbox(ctx, 10)
	for _, item := range items {
		var payload map[string]any
		if err := json.Unmarshal([]byte(item.PayloadJSON), &payload); err != nil || payload["rule_id"] == "" || payload["rule_version"] != float64(2) {
			t.Fatalf("notification lost evidence: %s %v", item.PayloadJSON, err)
		}
	}
	for range 2 {
		select {
		case message := <-ch:
			var payload map[string]any
			if err := json.Unmarshal(message.Raw, &payload); err != nil || payload["rule_version"] != float64(2) || payload["trigger_evidence"] == nil {
				t.Fatalf("SSE lost evidence: %s %v", message.Raw, err)
			}
		default:
			t.Fatal("missing SSE event")
		}
	}
}

func TestCatZonePipelineRecoversConfirmedMatchAndArchivesOnce(t *testing.T) {
	c, st, rdb := setupDurableConsumer(t)
	ctx := context.Background()
	settings := rules.DefaultAlertSettings()
	for key, option := range settings.Rules {
		option.Enabled = false
		settings.Rules[key] = option
	}
	if err := rules.SaveAlertSettings(ctx, st, settings, "test"); err != nil {
		t.Fatal(err)
	}
	cal, err := st.SaveCalibration(ctx, "cam1", 0, 640, 480, map[string]any{"custom": []any{map[string]any{
		"id": "balcony", "name": "阳台", "points": []any{[]float64{.3, .3}, []float64{.8, .3}, []float64{.8, .8}, []float64{.3, .8}},
	}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, trigger := range []string{"zone.entered", "zone.dwell_threshold", "zone.exited"} {
		def := rules.Definition{SchemaVersion: 1, Name: trigger, Enabled: true,
			Scope: rules.RuleScope{StreamIDs: []string{"cam1"}},
			When:  rules.RuleTrigger{Event: trigger, Entity: rules.RuleEntity{Capability: "PET", Attributes: map[string]string{"species": "cat"}}, ZoneID: "balcony", Confirmation: rules.DefaultConfirmation(), DurationMS: 1000},
			Then:  rules.RuleAction{EventType: trigger, Severity: "medium", Channels: "inherit", Deduplication: "once_per_visit"},
		}
		if _, err := rules.CreateRule(ctx, st, def, "test"); err != nil {
			t.Fatal(err)
		}
	}
	c.mediaClient = &archiveMediaClient{}
	start := time.Now().Add(-time.Minute).UnixMilli()
	observation := func(id string, offset int64, inside bool, species string) string {
		x := .05
		if inside {
			x = .4
		}
		raw, _ := json.Marshal(map[string]any{"event_id": id, "stream_id": "cam1", "session_id": "cat-session", "track_id": "cat-1", "type": "PET", "confidence": .95,
			"bbox": rules.BBox{X: x, Y: .4, W: .1, H: .1}, "wall_time_ms": start + offset, "calibration_version": cal.Version, "payload": map[string]any{"species": species}, "pts": map[string]any{"value": offset, "timebase": "1/1000"}})
		return string(raw)
	}
	for i, raw := range []string{observation("outside", 0, false, "cat"), observation("enter-1", 100, true, "cat")} {
		if err := c.HandleRawDetection(ctx, raw); err != nil {
			t.Fatalf("baseline %d: %v", i, err)
		}
	}
	if _, err := st.DB().Exec(`CREATE TRIGGER fail_rule_outbox BEFORE INSERT ON notification_outbox BEGIN SELECT RAISE(ABORT,'temporary outbox failure'); END`); err != nil {
		t.Fatal(err)
	}
	confirm := observation("enter-2", 200, true, "cat")
	if err := c.HandleRawDetection(ctx, confirm); err == nil {
		t.Fatal("expected materialization failure")
	}
	assertAlertCount(t, st, 0)
	if pending, err := st.ListPendingRuleMatches(ctx, 10); err != nil || len(pending) != 1 {
		t.Fatalf("confirmed enter was lost: %+v %v", pending, err)
	}
	if _, err := st.DB().Exec(`DROP TRIGGER fail_rule_outbox`); err != nil {
		t.Fatal(err)
	}
	// Recover the handoff with a fresh consumer before replaying any observation.
	restarted := NewConsumer(st, rdb, rules.NewDefaultEngine(rdb, st), c.mediaClient, c.sse)
	if err := restarted.ProcessPendingRuleMatches(ctx); err != nil {
		t.Fatal(err)
	}
	assertAlertCount(t, st, 1)
	for i, raw := range []string{confirm, observation("dwell", 1500, true, "cat"), observation("dwell-again", 1550, true, "cat"), observation("exit-1", 1700, false, "cat"), observation("exit-2", 1800, false, "cat"), observation("dog-out", 1900, false, "dog"), observation("dog-in-1", 2000, true, "dog"), observation("dog-in-2", 2100, true, "dog")} {
		if err := restarted.HandleRawDetection(ctx, raw); err != nil {
			t.Fatalf("sequence %d: %v", i, err)
		}
	}
	assertAlertCount(t, st, 3)
	alerts, _ := st.ListBusinessEvents(ctx, "cam1", "", 0, 0, 10)
	for _, alert := range alerts {
		if alert.RuleVersion != 1 || alert.SnapshotURL == "" || alert.ClipStatus != "pending" || alert.TriggerEvidence["species"] != "cat" {
			t.Fatalf("alert escaped existing pipeline: %+v", alert)
		}
		if alert.EventType == "zone.exited" && alert.TriggerEvidence["observed_duration_ms"] != float64(1700) {
			t.Fatalf("incorrect observed visit duration: %+v", alert.TriggerEvidence)
		}
	}
	for _, table := range []string{"event_clip_jobs", "media_refs"} {
		var n int
		if err := st.DB().QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM %s", table)).Scan(&n); err != nil || n != 3 {
			t.Fatalf("%s count=%d err=%v", table, n, err)
		}
	}
	if pending, err := st.ListPendingRuleMatches(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending after materialization: %+v %v", pending, err)
	}
}
