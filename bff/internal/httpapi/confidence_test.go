package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/events"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/redis/go-redis/v9"
)

func confidenceRequest(t *testing.T, h http.Handler, method, path, body string, wantStatus int) map[string]any {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, wantStatus, rec.Body.String())
	}
	var obj map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &obj); err != nil {
		t.Fatalf("decode %s response: %v", path, err)
	}
	return obj
}

func setConfidence(t *testing.T, h http.Handler, threshold float64) {
	t.Helper()
	confidenceRequest(t, h, http.MethodPut, "/api/settings/notifications",
		fmt.Sprintf(`{"confidence_threshold":%g,"channels":["console"]}`, threshold), http.StatusOK)
}

func sendConfidenceDetection(t *testing.T, cons *events.Consumer, rdb *redis.Client, id, kind string, confidence float64) {
	t.Helper()
	now := time.Now().UnixMilli()
	// Real detections carry the currently active analyzer session, which the
	// router bootstrap opens asynchronously. Wait (bounded) for the session key
	// to appear so every detection in a test shares one session id; without
	// this, the eligibility gate could reject a later detection whose session
	// differs from a session recorded mid-test.
	session := "confidence_test"
	if rdb != nil {
		ctx := context.Background()
		for i := 0; i < 100; i++ {
			if active, err := rdb.Get(ctx, "stream:session:cam1").Result(); err == nil && active != "" {
				session = active
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	raw, err := json.Marshal(map[string]any{
		"event_id": id, "session_id": session, "stream_id": "cam1",
		"type": kind, "confidence": confidence, "track_id": "test_track",
		"bbox":         map[string]float64{"x": 0.4, "y": 0.45, "w": 0.2, "h": 0.25},
		"pts":          map[string]any{"value": now, "timebase": "1/1000"},
		"wall_time_ms": now, "calibration_version": 1, "model_version": "test",
		"payload": map[string]any{"moved": true, "fall_candidate": true, "stgcn_prob": 0.86},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := cons.HandleRawDetection(context.Background(), string(raw)); err != nil {
		t.Fatalf("handle %s detection %s: %v", kind, id, err)
	}
}

func TestConfidenceSettingsValidationAndPersistence(t *testing.T) {
	h, _, _, _, cleanup := setupTestRouter(t)
	defer cleanup()
	const path = "/api/settings/notifications"

	obj := confidenceRequest(t, h, http.MethodGet, path, "", http.StatusOK)
	if obj["confidence_threshold"] != 0.5 {
		t.Fatalf("default confidence_threshold = %v, want 0.5", obj["confidence_threshold"])
	}
	for _, threshold := range []float64{0, 1, 0.72} {
		setConfidence(t, h, threshold)
		obj = confidenceRequest(t, h, http.MethodGet, path, "", http.StatusOK)
		if obj["confidence_threshold"] != threshold {
			t.Fatalf("saved confidence_threshold = %v, want %g", obj["confidence_threshold"], threshold)
		}
	}
	for _, value := range []string{`null`, `"0.7"`, `true`, `-0.01`, `1.01`, `{}`, `[]`} {
		t.Run(value, func(t *testing.T) {
			confidenceRequest(t, h, http.MethodPut, path,
				`{"confidence_threshold":`+value+`}`, http.StatusBadRequest)
			obj := confidenceRequest(t, h, http.MethodGet, path, "", http.StatusOK)
			if obj["confidence_threshold"] != 0.72 {
				t.Fatalf("invalid request changed saved threshold: %v", obj["confidence_threshold"])
			}
		})
	}
	confidenceRequest(t, h, http.MethodPut, path, `{"retain_days":14}`, http.StatusOK)
	obj = confidenceRequest(t, h, http.MethodGet, path, "", http.StatusOK)
	if obj["confidence_threshold"] != 0.72 {
		t.Fatalf("omitted confidence_threshold reset saved value: %v", obj["confidence_threshold"])
	}
}

func TestConfidenceFiltersBeforePersistenceAlertsAndFusion(t *testing.T) {
	h, cons, st, rdb, cleanup := setupTestRouter(t)
	defer cleanup()
	ctx := context.Background()
	setConfidence(t, h, 0.7)

	for _, kind := range []string{"PERSON", "PET", "POSE", "FIRE", "SMOKE", "CRY", "SCREAM", "AUDIO_ALARM", "GLASS_BREAK", "PET_VOCAL"} {
		sendConfidenceDetection(t, cons, rdb, "low_"+kind, kind, 0.69)
	}
	detections, err := st.ListDetectionsBetween(ctx, 0, time.Now().UnixMilli()+1000)
	if err != nil || len(detections) != 0 {
		t.Fatalf("low confidence detections persisted: count=%d, error=%v", len(detections), err)
	}
	alerts, err := st.ListBusinessEvents(ctx, "cam1", "", 0, 0, 100)
	if err != nil || len(alerts) != 0 {
		t.Fatalf("low confidence alerts created: count=%d, error=%v", len(alerts), err)
	}
	outbox, err := st.ListOutbox(ctx, 100)
	if err != nil || len(outbox) != 0 {
		t.Fatalf("low confidence notifications queued: count=%d, error=%v", len(outbox), err)
	}
	for _, key := range []string{
		"recent_audio:distress:cam1", "recent_fall:cam1", "last_seen:PERSON:cam1", "last_seen:PET:cam1",
		"rules:cooldown:cry:cam1", "rules:cooldown:fall:cam1",
	} {
		if n, err := rdb.Exists(ctx, key).Result(); err != nil || n != 0 {
			t.Fatalf("low confidence detection changed fusion/cooldown key %s: exists=%d, error=%v", key, n, err)
		}
	}

	// Equality is accepted, and an earlier rejected detection must not consume cooldown.
	sendConfidenceDetection(t, cons, rdb, "boundary_cry", "CRY", 0.7)
	detections, err = st.ListDetectionsBetween(ctx, 0, time.Now().UnixMilli()+1000)
	if err != nil || len(detections) != 1 || detections[0].EventID != "boundary_cry" {
		t.Fatalf("boundary detection not persisted: %+v, error=%v", detections, err)
	}
	alerts, err = st.ListBusinessEvents(ctx, "cam1", "cry", 0, 0, 100)
	if err != nil || len(alerts) != 1 {
		t.Fatalf("boundary detection did not alert: %+v, error=%v", alerts, err)
	}
	outbox, err = st.ListOutbox(ctx, 100)
	if err != nil || len(outbox) != 1 || outbox[0].BusinessEventID != alerts[0].ID {
		t.Fatalf("boundary alert notification missing: %+v, error=%v", outbox, err)
	}
}

func TestConfidenceFireSmokeWindowsOnlyCountAcceptedDetections(t *testing.T) {
	for _, kind := range []string{"FIRE", "SMOKE"} {
		t.Run(kind, func(t *testing.T) {
			h, cons, st, rdb, cleanup := setupTestRouter(t)
			defer cleanup()
			ctx := context.Background()
			setConfidence(t, h, 0.7)
			sendConfidenceDetection(t, cons, rdb, "low_first", kind, 0.69)
			sendConfidenceDetection(t, cons, rdb, "high_first", kind, 0.7)
			sendConfidenceDetection(t, cons, rdb, "low_second", kind, 0.69)
			alerts, err := st.ListBusinessEvents(ctx, "cam1", "", 0, 0, 100)
			if err != nil || len(alerts) != 0 {
				t.Fatalf("%s alerted with only one accepted hit: %+v, error=%v", kind, alerts, err)
			}
			sendConfidenceDetection(t, cons, rdb, "high_second", kind, 0.71)
			alerts, err = st.ListBusinessEvents(ctx, "cam1", "", 0, 0, 100)
			if err != nil || len(alerts) != 1 {
				t.Fatalf("%s did not alert after two accepted hits: %+v, error=%v", kind, alerts, err)
			}
		})
	}
}

func TestConfidenceCanLowerLegacyPetAndFireSmokeThresholds(t *testing.T) {
	h, cons, st, rdb, cleanup := setupTestRouter(t)
	defer cleanup()
	ctx := context.Background()
	setConfidence(t, h, 0.3)

	// The seeded pet zone contains this detection's box center.
	sendConfidenceDetection(t, cons, rdb, "pet_above_global", "PET", 0.35)
	for _, kind := range []string{"FIRE", "SMOKE"} {
		sendConfidenceDetection(t, cons, rdb, kind+"_first", kind, 0.35)
		sendConfidenceDetection(t, cons, rdb, kind+"_second", kind, 0.35)
	}
	alerts, err := st.ListBusinessEvents(ctx, "cam1", "", 0, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]int{}
	for _, alert := range alerts {
		types[alert.EventType]++
	}
	for _, kind := range []string{"cat_zone", "fire", "smoke"} {
		if types[kind] != 1 {
			t.Fatalf("global threshold did not replace legacy %s threshold: %+v", kind, types)
		}
	}
}

func TestConfidenceLiveQueryFiltersHistoryBeforeLimit(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	ctx := context.Background()
	setConfidence(t, h, 0.8)
	now := time.Now().UnixMilli()
	insert := func(id string, confidence float64, ageMS int64) {
		t.Helper()
		if err := st.InsertDetectionEvent(ctx, store.DetectionEventRow{
			EventID: id, SessionID: "old_session", StreamID: "cam1", Type: "PERSON", Confidence: confidence,
			BBoxJSON: `{"x":0.1,"y":0.1,"w":0.1,"h":0.1}`, TrackID: "old_track", PTS: now - ageMS,
			WallTimeMS: now - ageMS, CalibrationVersion: 1, ModelVersion: "test", PayloadJSON: `{}`, CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	insert("accepted", 0.85, 1000)
	insert("boundary", 0.8, 2000)
	// More than the store's maximum result limit of 20 newer low-score rows.
	for i := 0; i < 25; i++ {
		insert(fmt.Sprintf("old_low_%d", i), 0.79, int64(i))
	}
	obj := confidenceRequest(t, h, http.MethodGet, "/api/streams/cam1/detections?type=PERSON&limit=2", "", http.StatusOK)
	if obj["confidence_threshold"] != 0.8 {
		t.Fatalf("live query threshold = %v, want 0.8", obj["confidence_threshold"])
	}
	detections, ok := obj["detections"].([]any)
	if !ok || len(detections) != 2 {
		t.Fatalf("filtering after limit hid eligible detections: %v", obj["detections"])
	}
	for i, id := range []string{"accepted", "boundary"} {
		if got := detections[i].(map[string]any)["event_id"]; got != id {
			t.Fatalf("detection %d = %v, want %s", i, got, id)
		}
	}
	setConfidence(t, h, 0.9)
	obj = confidenceRequest(t, h, http.MethodGet, "/api/streams/cam1/detections?limit=2", "", http.StatusOK)
	if obj["confidence_threshold"] != 0.9 || len(obj["detections"].([]any)) != 0 {
		t.Fatalf("raising threshold did not hide historical low-score detections: %+v", obj)
	}
}
