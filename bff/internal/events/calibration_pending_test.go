package events

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func TestDurableCalibrationPendingBlocksSpatialBaselineWithoutRedisMarker(t *testing.T) {
	c, st, rdb := setupConsumer(t)
	ctx := context.Background()
	settings := rules.DefaultAlertSettings()
	for key, option := range settings.Rules {
		option.Enabled = false
		settings.Rules[key] = option
	}
	if err := rules.SaveAlertSettings(ctx, st, settings, "test"); err != nil {
		t.Fatal(err)
	}
	cal, err := st.SaveCalibrationForApply(ctx, "cam1", 0, 640, 480, map[string]any{"custom": []any{map[string]any{
		"id": "balcony", "name": "balcony", "points": []any{[]float64{.3, .3}, []float64{.8, .3}, []float64{.8, .8}, []float64{.3, .8}},
	}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	def := rules.Definition{SchemaVersion: 1, Name: "enter", Enabled: true,
		Scope: rules.RuleScope{StreamIDs: []string{"cam1"}},
		When:  rules.RuleTrigger{Event: "zone.entered", Entity: rules.RuleEntity{Capability: "PET"}, ZoneID: "balcony", Confirmation: rules.DefaultConfirmation()},
		Then:  rules.RuleAction{EventType: "zone_enter", Severity: "low", Channels: "inherit", Deduplication: "once_per_visit"},
	}
	if _, err := rules.CreateRule(ctx, st, def, "test"); err != nil {
		t.Fatal(err)
	}
	// No volatile stale marker exists, as after Redis state loss.
	if exists, err := rdb.Exists(ctx, "stream:calibration:stale:cam1").Result(); err != nil || exists != 0 {
		t.Fatal("unexpected cache marker", exists, err)
	}
	now := time.Now().UnixMilli()
	send := func(id string, offset int64, inside bool) {
		t.Helper()
		x := .05
		if inside {
			x = .4
		}
		raw, _ := json.Marshal(map[string]any{"event_id": id, "stream_id": "cam1", "session_id": "active", "track_id": "t1", "type": "PET", "confidence": .95,
			"bbox": rules.BBox{X: x, Y: .4, W: .1, H: .1}, "wall_time_ms": now + offset, "calibration_version": cal.Version})
		if err := c.HandleRawDetection(ctx, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	send("pending-out", 0, false)
	send("pending-in-1", 100, true)
	send("pending-in-2", 200, true)
	if err := c.ProcessPendingRuleMatches(ctx); err != nil {
		t.Fatal(err)
	}
	assertAlertCount(t, st, 0)
	if deleted, err := st.DeleteSettingIfValue(ctx, store.CalibrationPendingKey("cam1"), strconv.Itoa(cal.Version)); err != nil || !deleted {
		t.Fatal("could not simulate successful apply", deleted, err)
	}
	send("fresh-out", 300, false)
	send("fresh-in-1", 400, true)
	send("fresh-in-2", 500, true)
	if err := c.ProcessPendingRuleMatches(ctx); err != nil {
		t.Fatal(err)
	}
	assertAlertCount(t, st, 1)
}

func TestDurableAnalysisStopBlocksDetectionsAfterRedisLoss(t *testing.T) {
	c, st, _ := setupConsumer(t)
	ctx := context.Background()
	stream, err := st.GetStream(ctx, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "stream:analysis:off:cam1", "1"); err != nil {
		t.Fatal(err)
	}
	eligible, _, err := c.detectionEligible(ctx, rawDetectionPayload{StreamID: "cam1", SessionID: "active", Type: "PET"}, stream)
	if err != nil || eligible {
		t.Fatalf("durably stopped stream accepted observations: eligible=%v err=%v", eligible, err)
	}
}
