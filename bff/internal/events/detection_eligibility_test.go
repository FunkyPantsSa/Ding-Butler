package events

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/rules"
)

func TestDetectionEligibilityCurrentConfigurationAndSession(t *testing.T) {
	c, st, rdb := setupConsumer(t)
	ctx := context.Background()
	stream, err := st.GetStream(ctx, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	p := rawDetectionPayload{StreamID: "cam1", SessionID: "active", Type: "PET"}
	cases := []struct {
		settings string
		want     bool
		bad      bool
	}{
		{`{}`, true, false}, {`{"enabled_detectors":["person"]}`, false, false}, {`{"enabled_detectors":[]}`, false, false}, {`{"enabled_detectors":["pet"]}`, true, false},
		{`{"enabled_detectors":null}`, false, true}, {`{"enabled_detectors":"pet"}`, false, true}, {`{"enabled_detectors":["unknown"]}`, false, true}, {`[]`, false, true},
	}
	for _, tc := range cases {
		if err := st.PutSetting(ctx, "notifications", tc.settings); err != nil {
			t.Fatal(err)
		}
		got, _, err := c.detectionEligible(ctx, p, stream)
		if got != tc.want || (err != nil) != tc.bad {
			t.Fatalf("%s eligible=%v err=%v", tc.settings, got, err)
		}
	}
	if err := st.PutSetting(ctx, "notifications", `{}`); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(ctx, "stream:session:cam1", "new-session", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if got, _, err := c.detectionEligible(ctx, p, stream); err != nil || got {
		t.Fatal("old session eligible", got, err)
	}
	p.SessionID = "new-session"
	if got, _, err := c.detectionEligible(ctx, p, stream); err != nil || !got {
		t.Fatal("active session rejected", got, err)
	}
	if err := rdb.Set(ctx, "stream:analysis:off:cam1", "1", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if got, _, err := c.detectionEligible(ctx, p, stream); err != nil || got {
		t.Fatal("analysis off eligible", got, err)
	}
	_ = rdb.Del(ctx, "stream:analysis:off:cam1").Err()
	stream.Enabled = false
	if got, _, err := c.detectionEligible(ctx, p, stream); err != nil || got {
		t.Fatal("disabled stream eligible", got, err)
	}
	stream.Enabled = true
	p.Type = "SCREAM"
	_ = rdb.Close()
	if got, _, err := c.detectionEligible(ctx, p, stream); err != nil || !got {
		t.Fatal("metadata failure blocked independent audio", got, err)
	}
}

func TestDisabledDetectorAndOldSessionDoNotSeedRuleState(t *testing.T) {
	c, st, rdb := setupConsumer(t)
	ctx := context.Background()
	cal, err := st.SaveCalibration(ctx, "cam1", 0, 640, 480, map[string]any{"cat_zones": []any{map[string]any{"id": "balcony", "name": "阳台", "points": []any{[]float64{.3, .3}, []float64{.8, .3}, []float64{.8, .8}, []float64{.3, .8}}}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	def := rules.Definition{SchemaVersion: 1, Name: "custom pet enter", Enabled: true, Scope: rules.RuleScope{StreamIDs: []string{"cam1"}}, When: rules.RuleTrigger{Event: "zone.entered", Entity: rules.RuleEntity{Capability: "PET"}, ZoneID: "balcony", Confirmation: rules.DefaultConfirmation()}, Then: rules.RuleAction{EventType: "zone_enter", Severity: "low", Channels: "inherit", Deduplication: "once_per_visit"}}
	if _, err := rules.CreateRule(ctx, st, def, "test"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	send := func(id, session string, inside bool, offset int64) {
		t.Helper()
		x := .05
		if inside {
			x = .4
		}
		raw, _ := json.Marshal(map[string]any{"event_id": id, "stream_id": "cam1", "session_id": session, "track_id": "t1", "type": "PET", "confidence": .95, "bbox": rules.BBox{X: x, Y: .4, W: .1, H: .1}, "wall_time_ms": now + offset, "calibration_version": cal.Version, "payload": map[string]any{"species": "cat"}})
		if err := c.HandleRawDetection(ctx, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutSetting(ctx, "notifications", `{"enabled_detectors":["person"]}`); err != nil {
		t.Fatal(err)
	}
	send("disabled-out", "old", false, 0)
	send("disabled-in-1", "old", true, 100)
	send("disabled-in-2", "old", true, 200)
	assertAlertCount(t, st, 0)
	var states int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM rule_runtime_state`).Scan(&states); err != nil || states != 0 {
		t.Fatal("disabled detector seeded state", states, err)
	}
	if err := st.PutSetting(ctx, "notifications", `{"enabled_detectors":["pet"]}`); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(ctx, "stream:session:cam1", "current", 0).Err(); err != nil {
		t.Fatal(err)
	}
	send("superseded-out", "old", false, 300)
	send("superseded-in-1", "old", true, 400)
	send("superseded-in-2", "old", true, 500)
	assertAlertCount(t, st, 0)
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM rule_runtime_state`).Scan(&states); err != nil || states != 0 {
		t.Fatal("old session seeded state", states, err)
	}
	// Disable the legacy builtin only now to isolate custom entry baseline: the
	// first currently eligible inside observation must initialize without enter.
	settings := rules.CurrentAlertSettings(ctx, st)
	o := settings.Rules["cat_zone"]
	o.Enabled = false
	settings.Rules["cat_zone"] = o
	if err := rules.SaveAlertSettings(ctx, st, settings, "test"); err != nil {
		t.Fatal(err)
	}
	send("current-baseline", "current", true, 600)
	send("current-inside", "current", true, 700)
	if err := c.ProcessPendingRuleMatches(ctx); err != nil {
		t.Fatal(err)
	}
	assertAlertCount(t, st, 0)
}

func TestQuietHoursUseObservationTimeBeforeCreatingAlerts(t *testing.T) {
	c, st, _ := setupConsumer(t)
	ctx := context.Background()
	const when = "2026-01-02T01:00:00+08:00"
	at, _ := time.Parse(time.RFC3339, when)
	stream, _ := st.GetStream(ctx, "cam1")
	p := rawDetectionPayload{StreamID: "cam1", Type: "PET", WallTimeMS: at.UnixMilli()}
	for _, tc := range []struct {
		mode            string
		eligible, muted bool
	}{{"off", true, false}, {"pause_analysis", false, false}, {"mute_alerts", true, true}} {
		if err := st.PutSetting(ctx, "notifications", `{"quiet_hours":{"mode":"`+tc.mode+`","start":"23:00","end":"07:00"}}`); err != nil {
			t.Fatal(err)
		}
		eligible, muted, err := c.detectionEligible(ctx, p, stream)
		if err != nil || eligible != tc.eligible || muted != tc.muted {
			t.Fatalf("%s got %v %v %v", tc.mode, eligible, muted, err)
		}
	}
}
