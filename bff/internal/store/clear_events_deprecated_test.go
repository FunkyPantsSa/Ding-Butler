package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestClearEventsDataDeprecatedPreservesProtectedData(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	old := time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	event := BusinessEvent{ID: "protected-event", StreamID: "cam1", EventType: "fall", Severity: "high", DedupKey: "protected-event", Status: "open", OccurredAt: old, CreatedAt: old}
	items := []OutboxItem{
		{ID: "pending-notification", Channel: "console", Status: "pending", CreatedAt: old},
		{ID: "failed-notification", Channel: "webhook", Status: "failed", CreatedAt: old},
		{ID: "sent-notification", Channel: "console", Status: "sent", CreatedAt: old},
	}
	if inserted, err := s.InsertBusinessEventWithOutboxAndClip(ctx, event, items, true); err != nil || !inserted {
		t.Fatalf("seed protected event: inserted=%v err=%v", inserted, err)
	}
	if err := s.InsertDetectionEvent(ctx, DetectionEventRow{EventID: "old-detection", SessionID: "test-session", StreamID: "cam1", Type: "PERSON", WallTimeMS: old, CreatedAt: old}); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []MediaRef{
		{RefID: "calibration-base", StreamID: "cam1", Kind: "calibration", Path: "basemaps/test-base.jpg", CreatedAt: old},
		{RefID: "event-snapshot", BusinessEventID: event.ID, StreamID: "cam1", Kind: "snapshot", Path: "images/events/cam1/snap_test.jpg", CreatedAt: old},
		{RefID: "expired-snapshot", StreamID: "cam1", Kind: "snapshot", Path: "snapshots/cam1/snap_expired.jpg", ExpiresAt: old, CreatedAt: old},
	} {
		if err := s.InsertMediaRef(ctx, ref); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.SaveCalibration(ctx, "cam1", 0, 640, 360, map[string]any{}, "calibration-base"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordFalsePositive(ctx, "cam1", "fall", "c0_0", event.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO rule_matches (id,rule_id,stream_id,detection_event_id,pts,occurred_at,candidate_json,created_at) VALUES ('pending-match','test-rule','cam1','old-detection',0,?,'{}',?)`, old, old); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	for _, table := range []string{"business_events", "detection_events", "media_refs", "notification_outbox", "false_positive_feedback", "event_clip_jobs", "calibrations", "rule_matches", "streams", "settings"} {
		var count int64
		if err := s.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil || count == 0 {
			t.Fatalf("seed %s: count=%d err=%v", table, count, err)
		}
		counts[table] = count
	}
	for attempt := 0; attempt < 2; attempt++ {
		if deleted, err := s.ClearEventsData(ctx); !errors.Is(err, ErrEventClearDeprecated) || deleted != nil {
			t.Fatalf("deprecated clear: deleted=%v err=%v", deleted, err)
		}
	}
	for table, want := range counts {
		var count int64
		if err := s.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil || count != want {
			t.Errorf("deprecated clear changed %s: count=%d want=%d err=%v", table, count, want, err)
		}
	}
	calibration, err := s.GetLatestCalibration(ctx, "cam1")
	if err != nil || calibration.SnapshotRef != "calibration-base" {
		t.Fatalf("calibration lost its base map: calibration=%+v err=%v", calibration, err)
	}
	if ref, err := s.GetMediaRef(ctx, calibration.SnapshotRef); err != nil || ref.Kind != "calibration" || ref.Path != "basemaps/test-base.jpg" {
		t.Fatalf("calibration reference changed: ref=%+v err=%v", ref, err)
	}
	if job, err := s.ClaimClipJob(ctx, time.Now().UnixMilli(), time.Now().Add(time.Minute).UnixMilli()); err != nil || job == nil || job.BusinessEventID != event.ID {
		t.Fatalf("pending clip is no longer claimable: job=%+v err=%v", job, err)
	}
}
