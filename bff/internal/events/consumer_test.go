package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ding-butler/mi-butler/bff/internal/miniredis"
	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/redis/go-redis/v9"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func setupConsumer(t *testing.T) (*Consumer, *store.Store, *redis.Client) {
	t.Helper()
	return setupConsumerAt(t, ":memory:")
}

// Cancellation can cause database/sql to replace an interrupted SQLite
// connection. Lifecycle tests need a file-backed database so a replacement
// connection observes the same durable state, as it does in production.
func setupDurableConsumer(t *testing.T) (*Consumer, *store.Store, *redis.Client) {
	t.Helper()
	return setupConsumerAt(t, filepath.Join(t.TempDir(), "events.db"))
}

func setupConsumerAt(t *testing.T, dbPath string) (*Consumer, *store.Store, *redis.Client) {
	t.Helper()
	mini, err := miniredis.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	migration, err := os.ReadFile("../../migrations/001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dbPath, string(migration))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close(); rdb.Close(); mini.Close() })
	if err := rdb.XGroupCreateMkStream(context.Background(), "detection.events", "bff", "0").Err(); err != nil {
		t.Fatal(err)
	}
	return NewConsumer(st, rdb, rules.NewDefaultEngine(rdb, st), nil, NewSSEHub()), st, rdb
}

func enqueuePending(t *testing.T, rdb *redis.Client, raw string) redis.XMessage {
	t.Helper()
	ctx := context.Background()
	if err := rdb.XAdd(ctx, &redis.XAddArgs{Stream: "detection.events", Values: map[string]any{"data": raw}}).Err(); err != nil {
		t.Fatal(err)
	}
	batch, err := rdb.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "bff", Consumer: "bff-1", Streams: []string{"detection.events", ">"}, Block: -1}).Result()
	if err != nil {
		t.Fatal(err)
	}
	return batch[0].Messages[0]
}

func pending(t *testing.T, rdb *redis.Client) int {
	t.Helper()
	batch, err := rdb.XReadGroup(context.Background(), &redis.XReadGroupArgs{Group: "bff", Consumer: "bff-1", Streams: []string{"detection.events", "0"}, Block: -1}).Result()
	if err == redis.Nil {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(batch[0].Messages)
}

func assertAlertCount(t *testing.T, st *store.Store, want int) {
	t.Helper()
	alerts, err := st.ListBusinessEvents(context.Background(), "cam1", "", 0, 0, 100)
	if err != nil || len(alerts) != want {
		t.Fatalf("alerts=%d want=%d err=%v", len(alerts), want, err)
	}
	outbox, err := st.ListOutbox(context.Background(), 100)
	if err != nil || len(outbox) != want {
		t.Fatalf("outbox=%d want=%d err=%v", len(outbox), want, err)
	}
}

func TestDatabaseFailureRemainsPendingAndRetriesWithoutCooldownLoss(t *testing.T) {
	c, st, rdb := setupConsumer(t)
	ctx := context.Background()
	raw, _ := BuildSimulatedDetectionJSON("cam1", "cry", 1)
	msg := enqueuePending(t, rdb, raw)
	if _, err := st.DB().Exec(`CREATE TRIGGER fail_outbox BEFORE INSERT ON notification_outbox BEGIN SELECT RAISE(ABORT,'temporary write failure'); END`); err != nil {
		t.Fatal(err)
	}
	c.handleMessage(ctx, msg)
	if pending(t, rdb) != 1 {
		t.Fatal("failed transaction was acknowledged")
	}
	assertAlertCount(t, st, 0)
	if _, err := st.DB().Exec(`DROP TRIGGER fail_outbox`); err != nil {
		t.Fatal(err)
	}
	c.handleMessage(ctx, msg)
	if pending(t, rdb) != 0 {
		t.Fatal("successful retry was not acknowledged")
	}
	assertAlertCount(t, st, 1)
	c.handleMessage(ctx, msg)
	assertAlertCount(t, st, 1)
}

func TestDetectionPersistenceFailureIsNotIgnored(t *testing.T) {
	c, st, rdb := setupConsumer(t)
	raw, _ := BuildSimulatedDetectionJSON("cam1", "cry", 1)
	msg := enqueuePending(t, rdb, raw)
	if _, err := st.DB().Exec(`CREATE TRIGGER fail_detection BEFORE INSERT ON detection_events BEGIN SELECT RAISE(ABORT,'temporary write failure'); END`); err != nil {
		t.Fatal(err)
	}
	c.handleMessage(context.Background(), msg)
	if pending(t, rdb) != 1 {
		t.Fatal("failed detection insert was acknowledged")
	}
	assertAlertCount(t, st, 0)
	if _, err := st.DB().Exec(`DROP TRIGGER fail_detection`); err != nil {
		t.Fatal(err)
	}
	c.handleMessage(context.Background(), msg)
	assertAlertCount(t, st, 1)
}

func TestInvalidAndDeletedStreamMessagesAreAcknowledged(t *testing.T) {
	c, _, rdb := setupConsumer(t)
	for _, raw := range []string{"not-json", `{}`, `{"stream_id":"deleted","type":"CRY","confidence":0.9}`} {
		msg := enqueuePending(t, rdb, raw)
		c.handleMessage(context.Background(), msg)
		if pending(t, rdb) != 0 {
			t.Fatalf("unrecoverable message pending: %s", raw)
		}
	}
}

func TestCanceledContextDoesNotAcknowledge(t *testing.T) {
	c, _, rdb := setupConsumer(t)
	raw, _ := BuildSimulatedDetectionJSON("cam1", "cry", 1)
	msg := enqueuePending(t, rdb, raw)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.handleMessage(ctx, msg)
	if pending(t, rdb) != 1 {
		t.Fatal("canceled work was acknowledged")
	}
}

type cancelingEngine struct{ cancel context.CancelFunc }

func (e cancelingEngine) Evaluate(context.Context, rules.DetectionInput, string, *store.Calibration) (*rules.Candidate, error) {
	e.cancel()
	return nil, errors.New("interrupted detection")
}

func TestCancellationDuringDetectionStaysPendingWithoutDatabaseFailureLog(t *testing.T) {
	c, _, rdb := setupDurableConsumer(t)
	raw, _ := BuildSimulatedDetectionJSON("cam1", "cry", 1)
	msg := enqueuePending(t, rdb, raw)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.engine = cancelingEngine{cancel: cancel}
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	c.handleMessage(ctx, msg)
	if pending(t, rdb) != 1 {
		t.Fatal("interrupted work was acknowledged")
	}
	if output.Len() != 0 {
		t.Fatalf("shutdown was logged as a detection failure: %s", output.String())
	}
}

func TestRunRecoversPendingMessageAfterConsumerRestart(t *testing.T) {
	c, st, rdb := setupDurableConsumer(t)
	raw, _ := BuildSimulatedDetectionJSON("cam1", "cry", 1)
	enqueuePending(t, rdb, raw)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	deadline := time.After(3 * time.Second)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for pending(t, rdb) > 0 {
		select {
		case <-deadline:
			t.Fatal("startup did not recover pending")
		case <-ticker.C:
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("consumer did not stop")
	}
	assertAlertCount(t, st, 1)
}

func TestMissingEventIDIsStableAcrossRedelivery(t *testing.T) {
	c, st, _ := setupConsumer(t)
	raw, _ := BuildSimulatedDetectionJSON("cam1", "cry", 1)
	var fields map[string]any
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "event_id")
	encoded, _ := json.Marshal(fields)
	for i := 0; i < 2; i++ {
		if err := c.HandleRawDetection(context.Background(), string(encoded)); err != nil {
			t.Fatal(err)
		}
	}
	detections, err := st.ListDetectionsBetween(context.Background(), 0, time.Now().Add(time.Second).UnixMilli())
	if err != nil || len(detections) != 1 {
		t.Fatalf("detections=%d err=%v", len(detections), err)
	}
	assertAlertCount(t, st, 1)
}

func TestMissingTimestampRedeliveryCannotCreateAnotherBusinessEvent(t *testing.T) {
	c, st, rdb := setupConsumer(t)
	raw := `{"stream_id":"cam1","type":"CRY","confidence":0.9}`
	if err := c.HandleRawDetection(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	// The original message lacked both a stable event id and timestamp. Force a
	// retry past its old cooldown/bucket; the business identity must stay stable.
	cooldown := rules.CurrentAlertSettings(context.Background(), st).Rules["cry"].CooldownSeconds
	if err := rdb.Del(context.Background(), fmt.Sprintf("rules:cooldown:cry:cam1:%d", cooldown)).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE business_events SET dedup_key='previous_bucket'`); err != nil {
		t.Fatal(err)
	}
	if err := c.HandleRawDetection(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	assertAlertCount(t, st, 1)
}

func TestSimulatedDetectionsHaveUniqueIDsWithinSameMillisecond(t *testing.T) {
	ids := map[string]bool{}
	for i := 0; i < 100; i++ {
		raw, err := BuildSimulatedDetectionJSON("cam1", "fire", 1)
		if err != nil {
			t.Fatal(err)
		}
		var event rawDetectionPayload
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			t.Fatal(err)
		}
		if ids[event.EventID] {
			t.Fatalf("duplicate simulated event id: %s", event.EventID)
		}
		ids[event.EventID] = true
	}
}

func TestSettingsReadFailureDoesNotDropDetectionUsingLowerThreshold(t *testing.T) {
	c, st, rdb := setupConsumer(t)
	ctx := context.Background()
	if err := st.PutSetting(ctx, "notifications", `{"confidence_threshold":0.3,"channels":["console"]}`); err != nil {
		t.Fatal(err)
	}
	msg := enqueuePending(t, rdb, `{"event_id":"low_confidence_retry","stream_id":"cam1","type":"CRY","confidence":0.4}`)
	if _, err := st.DB().Exec(`ALTER TABLE settings RENAME TO settings_unavailable`); err != nil {
		t.Fatal(err)
	}
	c.handleMessage(ctx, msg)
	if pending(t, rdb) != 1 {
		t.Fatal("settings read failure caused detection to be dropped")
	}
	if _, err := st.DB().Exec(`ALTER TABLE settings_unavailable RENAME TO settings`); err != nil {
		t.Fatal(err)
	}
	c.handleMessage(ctx, msg)
	if pending(t, rdb) != 0 {
		t.Fatal("successful settings retry was not acknowledged")
	}
	assertAlertCount(t, st, 1)
}

func TestDetectionRetryPreservesCameraOrderAcrossPendingPages(t *testing.T) {
	c, st, rdb := setupConsumer(t)
	ctx := context.Background()
	if err := st.UpsertStream(ctx, store.Stream{ID: "cam2", Name: "Other camera", InternalRTSPURL: "rtsp://example.invalid/live", Mode: "home", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	cal, err := st.SaveCalibration(ctx, "cam1", 0, 640, 480, map[string]any{"custom": []any{map[string]any{
		"id": "balcony", "name": "阳台", "points": []any{[]float64{.3, .3}, []float64{.8, .3}, []float64{.8, .8}, []float64{.3, .8}},
	}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	def := rules.Definition{SchemaVersion: 1, Name: "entry", Enabled: true,
		Scope: rules.RuleScope{StreamIDs: []string{"cam1"}},
		When:  rules.RuleTrigger{Event: "zone.entered", Entity: rules.RuleEntity{Capability: "PET"}, ZoneID: "balcony"},
		Then:  rules.RuleAction{EventType: "zone_enter", Severity: "medium", Channels: "inherit", Deduplication: "once_per_visit"},
	}
	if _, err := rules.CreateRule(ctx, st, def, "test"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	raw := func(stream string, frame int, x float64) string {
		payload, _ := json.Marshal(map[string]any{"event_id": fmt.Sprintf("%s_%d", stream, frame), "stream_id": stream,
			"session_id": "s1", "track_id": "t1", "type": "PET", "confidence": .95, "wall_time_ms": now + int64(frame*10),
			"calibration_version": cal.Version, "bbox": rules.BBox{X: x, Y: .4, W: .1, H: .1}})
		return string(payload)
	}
	c.handleMessage(ctx, enqueuePending(t, rdb, raw("cam1", 0, .05)))
	for frame := 1; frame <= 35; frame++ {
		enqueuePending(t, rdb, raw("cam1", frame, .4))
	}
	if _, err := st.DB().Exec(`CREATE TRIGGER fail_ordered_detection BEFORE INSERT ON detection_events WHEN NEW.event_id='cam1_1' BEGIN SELECT RAISE(ABORT,'temporary write failure'); END`); err != nil {
		t.Fatal(err)
	}
	for _, stream := range []string{"cam1", "cam2"} {
		if err := rdb.XAdd(ctx, &redis.XAddArgs{Stream: "detection.events", Values: map[string]any{"data": raw(stream, 36, .4)}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.processDetectionCycle(ctx); err != nil {
		t.Fatal(err)
	}
	var firstCamera, secondCamera int
	if err := st.DB().QueryRow(`SELECT (SELECT COUNT(*) FROM detection_events WHERE stream_id='cam1'),(SELECT COUNT(*) FROM detection_events WHERE stream_id='cam2')`).Scan(&firstCamera, &secondCamera); err != nil || firstCamera != 1 || secondCamera != 1 {
		t.Fatalf("first camera must wait and second must progress: %d %d %v", firstCamera, secondCamera, err)
	}
	if _, err := st.DB().Exec(`DROP TRIGGER fail_ordered_detection`); err != nil {
		t.Fatal(err)
	}
	restarted := NewConsumer(st, rdb, c.engine, nil, c.sse)
	if err := restarted.processDetectionCycle(ctx); err != nil {
		t.Fatal(err)
	}
	matches, err := st.ListPendingRuleMatches(ctx, 10)
	if err != nil || len(matches) != 1 || matches[0].DetectionEventID != "cam1_2" || pending(t, rdb) != 0 {
		t.Fatalf("ordered replay did not confirm the original edge: %+v err=%v", matches, err)
	}
}
