package events

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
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
	if err := c.HandleRawDetection(ctx, confirm); err != nil {
		t.Fatal(err)
	}
	if err := c.ProcessPendingRuleMatches(ctx); err == nil {
		t.Fatal("expected materialization failure")
	}
	assertAlertCount(t, st, 0)
	if pending, err := st.ListPendingRuleMatches(ctx, 10); err != nil || len(pending) != 1 {
		t.Fatalf("confirmed enter was lost: %+v %v", pending, err)
	}
	if _, err := st.DB().Exec(`DROP TRIGGER fail_rule_outbox`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE rule_match_failures SET next_attempt_at=0`); err != nil {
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
	if err := restarted.ProcessPendingRuleMatches(ctx); err != nil {
		t.Fatal(err)
	}
	assertAlertCount(t, st, 3)
	alerts, _ := st.ListBusinessEvents(ctx, "cam1", "", 0, 0, 10)
	for _, alert := range alerts {
		if alert.RuleVersion != 1 || alert.SnapshotURL == "" || alert.ClipStatus != "" || alert.TriggerEvidence["species"] != "cat" {
			t.Fatalf("alert escaped existing pipeline: %+v", alert)
		}
		if alert.EventType == "zone.exited" && alert.TriggerEvidence["observed_duration_ms"] != float64(1600) {
			t.Fatalf("incorrect observed visit duration: %+v", alert.TriggerEvidence)
		}
	}
	for table, want := range map[string]int{"event_clip_jobs": 0, "media_refs": 3} {
		var n int
		if err := st.DB().QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM %s", table)).Scan(&n); err != nil || n != want {
			t.Fatalf("%s count=%d err=%v", table, n, err)
		}
	}
	if pending, err := st.ListPendingRuleMatches(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending after materialization: %+v %v", pending, err)
	}
}

func TestCustomDeliveryFailureDoesNotBlockBuiltinOrDetectionAck(t *testing.T) {
	c, st, rdb := setupConsumer(t)
	ctx := context.Background()
	def := rules.Definition{SchemaVersion: 1, Name: "custom cry", Enabled: true,
		Scope: rules.RuleScope{StreamIDs: []string{"cam1"}},
		When:  rules.RuleTrigger{Event: "detection.match", Entity: rules.RuleEntity{Capability: "CRY"}},
		Then:  rules.RuleAction{EventType: "custom_cry", Severity: "medium", Channels: "inherit", Deduplication: "rule_camera"},
	}
	if _, err := rules.CreateRule(ctx, st, def, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`CREATE TRIGGER fail_custom_delivery BEFORE INSERT ON notification_outbox
		WHEN json_extract(NEW.payload_json, '$.event_type') = 'custom_cry'
		BEGIN SELECT RAISE(ABORT,'temporary custom delivery failure'); END`); err != nil {
		t.Fatal(err)
	}
	raw, err := BuildSimulatedDetectionJSON("cam1", "cry", 1)
	if err != nil {
		t.Fatal(err)
	}
	c.handleMessage(ctx, enqueuePending(t, rdb, raw))
	if pending(t, rdb) != 0 {
		t.Fatal("detection was not acknowledged after durable handoff")
	}
	if err := c.ProcessPendingRuleMatches(ctx); err == nil {
		t.Fatal("expected custom delivery to fail")
	}
	assertAlertCount(t, st, 1)
	matches, err := st.ListPendingRuleMatches(ctx, 10)
	if err != nil || len(matches) != 1 {
		t.Fatalf("pending custom matches=%+v err=%v", matches, err)
	}
	var retryAt int64
	if err := st.DB().QueryRow(`SELECT next_attempt_at FROM rule_match_failures WHERE match_id=?`, matches[0].ID).Scan(&retryAt); err != nil || retryAt <= 0 {
		t.Fatalf("missing retry time: %d err=%v", retryAt, err)
	}
	if due, err := st.ListDeliverableRuleMatches(ctx, retryAt-1); err != nil || len(due) != 0 {
		t.Fatalf("failed match should be in backoff: %+v err=%v", due, err)
	}
	if _, err := st.DB().Exec(`DROP TRIGGER fail_custom_delivery`); err != nil {
		t.Fatal(err)
	}
	if err := st.RetryRuleMatch(ctx, matches[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := c.ProcessPendingRuleMatches(ctx); err != nil {
		t.Fatal(err)
	}
	assertAlertCount(t, st, 2)
}

func TestInvalidRuleMatchIsIsolatedAndCanBeRequeued(t *testing.T) {
	c, st, _ := setupConsumer(t)
	ctx := context.Background()
	valid := `{"EventType":"zone_enter","Severity":"medium","DedupKey":"good"}`
	for i, payload := range []string{"{", valid} {
		id := fmt.Sprintf("match_%d", i)
		if err := st.AdvanceRuleRuntime(ctx, id, "", time.Now().Add(time.Hour).UnixMilli(), func(string, int64) (string, *store.RuleMatchRow, error) {
			return "{}", &store.RuleMatchRow{ID: id, RuleID: "test", StreamID: "cam1", DetectionEventID: id, CandidateJSON: payload, CreatedAt: int64(i + 1)}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.ProcessPendingRuleMatches(ctx); err != nil {
		t.Fatal(err)
	}
	assertAlertCount(t, st, 1)
	if due, err := st.ListDeliverableRuleMatches(ctx, time.Now().Add(time.Hour).UnixMilli()); err != nil || len(due) != 0 {
		t.Fatalf("corrupt row must remain isolated: %+v err=%v", due, err)
	}
	if _, err := st.DB().Exec(`UPDATE rule_matches SET candidate_json=? WHERE id='match_0'`, `{"EventType":"zone_enter","Severity":"medium","DedupKey":"repaired"}`); err != nil {
		t.Fatal(err)
	}
	if err := st.RetryRuleMatch(ctx, "match_0"); err != nil {
		t.Fatal(err)
	}
	if err := c.ProcessPendingRuleMatches(ctx); err != nil {
		t.Fatal(err)
	}
	assertAlertCount(t, st, 2)
}

func TestFrameVisitsAndEmptyExitUseDurableHandoff(t *testing.T) {
	consumer, st, _ := setupConsumer(t)
	ctx := context.Background()
	cal, err := st.SaveCalibration(ctx, "cam1", 0, 640, 480, map[string]any{"custom": []any{map[string]any{
		"id": "sofa", "name": "沙发区", "points": [][]float64{{.4, .3}, {.8, .3}, {.8, .75}, {.4, .75}},
	}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	var start int64
	submit := func(id, offset int64, targets ...rules.FrameTarget) {
		t.Helper()
		raw, err := json.Marshal(rules.AnalysisFrame{
			Kind: rules.AnalysisFrameKind, Version: 1, FrameID: id, WallTimeMS: start + offset,
			StreamID: "cam1", SessionID: "real-session", CalibrationVersion: cal.Version,
			Capabilities: map[string]string{"PET": "complete", "PERSON": "not_run"},
			Targets:      append([]rules.FrameTarget{}, targets...), PTS: rules.FramePTS{Value: offset, Timebase: "1/1000"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := consumer.HandleRawDetection(ctx, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	create := func(trigger string, action rules.RuleAction) *rules.Rule {
		t.Helper()
		rule, err := rules.CreateRule(ctx, st, rules.Definition{
			SchemaVersion: 2, Name: trigger, Enabled: true,
			Scope: rules.RuleScope{StreamIDs: []string{"cam1"}},
			When:  rules.RuleTrigger{Event: trigger, Entity: rules.RuleEntity{Capability: "PET"}, ZoneID: "sofa"},
			Then:  action,
		}, "test")
		if err != nil {
			t.Fatal(err)
		}
		return rule
	}
	record := create("zone.visit_recorded", rules.RuleAction{})
	start = time.Now().UnixMilli()
	cat := rules.FrameTarget{Capability: "PET", TrackID: "p1", RawSpecies: "cat", StableSpecies: "cat",
		Confidence: .95, BBox: &rules.BBox{X: .32, Y: .4, W: .2, H: .2}}
	dog := cat
	dog.TrackID, dog.RawSpecies, dog.StableSpecies = "p2", "dog", "dog"
	submit(1, 0)
	submit(2, 500)
	submit(3, 1000, cat)
	submit(4, 1500, cat)
	submit(5, 2000, cat, dog)
	submit(5, 2000, dog, cat)
	submit(6, 2500)
	submit(7, 3000)
	assertAlertCount(t, st, 0)
	for _, table := range []string{"notification_outbox", "event_clip_jobs", "rule_matches"} {
		var count int
		if err := st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("record-only changed %s: %d %v", table, count, err)
		}
	}
	page, err := st.ListBusinessEventPage(ctx, store.BusinessEventFilter{StreamID: "cam1", ZoneID: "sofa",
		EventType: store.RuleVisitEventType, FromMS: start + 2000, ToMS: start + 3000}, 1, 10)
	if err != nil || len(page.Events) != 1 {
		t.Fatalf("timeline: %+v %v", page, err)
	}
	detail, err := st.GetTimelineEvent(ctx, page.Events[0].ID)
	if err != nil || detail.RuleID != record.ID || detail.TriggerEvidence["observed_duration_ms"] != int64(1500) {
		t.Fatalf("visit: %+v %v", detail, err)
	}
	if counts := detail.TriggerEvidence["counts"].(map[string]any); counts["frames"] != float64(3) || counts["dog"] != float64(1) {
		t.Fatal(counts)
	}

	exit := create("zone.exited", rules.RuleAction{EventType: "frame_exit"})
	submit(8, 3500, cat)
	submit(9, 4000)
	submit(10, 4500)
	consumer = NewConsumer(st, nil, nil, nil, nil)
	submit(10, 4500)
	matches, err := st.ListPendingRuleMatches(ctx, 10)
	if err != nil || len(matches) != 1 || matches[0].DetectionEventID != "" || matches[0].PTS != 4500 {
		t.Fatalf("handoff: %+v %v", matches, err)
	}
	if _, err := st.DB().Exec(`CREATE TRIGGER fail_frame_outbox BEFORE INSERT ON notification_outbox BEGIN SELECT RAISE(ABORT,'temporary failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := consumer.ProcessPendingRuleMatches(ctx); err == nil {
		t.Fatal("expected outbox error")
	}
	assertAlertCount(t, st, 0)
	if _, err := st.DB().Exec(`DROP TRIGGER fail_frame_outbox`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE rule_match_failures SET next_attempt_at=0`); err != nil {
		t.Fatal(err)
	}
	changed := exit.Definition
	changed.Name = "renamed after confirmation"
	if _, err := rules.UpdateRule(ctx, st, exit.ID, exit.Revision, changed, "test"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := consumer.ProcessPendingRuleMatches(ctx); err != nil {
			t.Fatal(err)
		}
	}
	assertAlertCount(t, st, 1)
	alerts, err := st.ListBusinessEvents(ctx, "cam1", "frame_exit", 0, 0, 10)
	if err != nil || len(alerts) != 1 || len(alerts[0].DetectionEventIDs) != 0 ||
		alerts[0].RuleVersion != 1 || alerts[0].RuleName != exit.Definition.Name {
		t.Fatalf("history: %+v %v", alerts, err)
	}
}

// At the five-Hz sample interval, measure SQL evaluation and the growth of the
// live rolling window for a single continuously occupied camera.
func BenchmarkCumulativeFrameRule(b *testing.B) {
	st, err := store.Open(filepath.Join(b.TempDir(), "frames.db"), migrations.Schema)
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	d := rules.Definition{SchemaVersion: 2, Name: "cumulative bench", Enabled: true,
		Scope: rules.RuleScope{StreamIDs: []string{"cam1"}},
		When: rules.RuleTrigger{Event: "presence.accumulated_dwell", Entity: rules.RuleEntity{Capability: "PET"},
			DurationMS: 600000, AccumulationWindowMS: 3600000},
		Then: rules.RuleAction{EventType: "cumulative_pet"}}
	if _, err := rules.CreateRule(ctx, st, d, "benchmark"); err != nil {
		b.Fatal(err)
	}
	start := time.Now().UnixMilli()
	frame := rules.FrameInput{Mode: "home", AnalysisFrame: rules.AnalysisFrame{
		StreamID: "cam1", SessionID: "benchmark", Capabilities: map[string]string{"PERSON": "not_run", "PET": "complete"},
		Targets: []rules.FrameTarget{{Capability: "PET", TrackID: "p1", RawSpecies: "cat", Confidence: .95}},
	}}
	evaluator := rules.NewCustomEvaluator(st)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		frame.FrameID, frame.WallTimeMS = int64(i+1), start+int64(i)*200
		if err := evaluator.EvaluateFrame(ctx, frame); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	var size int64
	if err := st.DB().QueryRowContext(ctx, `SELECT COALESCE(SUM(LENGTH(state_json)),0) FROM rule_runtime_state`).Scan(&size); err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(size), "state_bytes")
}
