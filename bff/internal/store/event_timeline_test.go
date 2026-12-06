package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func seedTimelineEvent(t *testing.T, s *Store, id, stream, kind, status, severity string, at int64) {
	t.Helper()
	_, err := s.InsertBusinessEvent(context.Background(), BusinessEvent{
		ID: id, StreamID: stream, EventType: kind, Severity: severity,
		DedupKey: id, Status: status, OccurredAt: at, CreatedAt: at,
		DetectionEventIDs: []string{"det-" + id},
		RuleID:            "rule", RuleName: "区域告警", RuleVersion: 3,
		TriggerEvidence: map[string]any{"transition": "entered"},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBusinessEventPagesUseStableOrderAndEnrichRequestedRows(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		seedTimelineEvent(t, s, id, "cam1", "fall", "open", "high", 100)
	}
	seedTimelineEvent(t, s, "wrong-stream", "cam2", "fall", "open", "high", 100)
	seedTimelineEvent(t, s, "wrong-type", "cam1", "fire", "open", "high", 100)
	seedTimelineEvent(t, s, "older", "cam1", "fall", "open", "high", 99)
	seedTimelineEvent(t, s, "newer", "cam1", "fall", "open", "high", 101)
	if err := s.InsertMediaRef(ctx, MediaRef{RefID: "snapshot-c", BusinessEventID: "c", StreamID: "cam1", Kind: "snapshot", Path: "snapshot.jpg"}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertDetectionEvent(ctx, DetectionEventRow{EventID: "det-c", SessionID: "test", StreamID: "cam1", Type: "PERSON", BBoxJSON: `{"x":0.1,"y":0.2,"w":0.3,"h":0.4}`}); err != nil {
		t.Fatal(err)
	}
	for i, want := range [][]string{{"e", "d"}, {"c", "b"}, {"a"}, {}} {
		page, err := s.ListBusinessEventPage(ctx, BusinessEventFilter{StreamID: "cam1", EventType: "fall", FromMS: 100, ToMS: 100}, i+1, 2)
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, event := range page.Events {
			ids = append(ids, event.ID)
			if event.RuleID != "rule" || event.RuleVersion != 3 || event.TriggerEvidence["transition"] != "entered" {
				t.Fatalf("page lost event evidence: %+v", event)
			}
			if event.ID == "c" && (event.SnapshotURL != "/api/media/snapshot-c" || event.BBox == nil || event.BBoxType != "PERSON") {
				t.Fatalf("page lost media/bbox: %+v", event)
			}
		}
		if !reflect.DeepEqual(ids, want) || page.Page != i+1 || page.PageSize != 2 || page.HasMore != (i < 2) || page.Events == nil {
			t.Fatalf("page %d = %+v (%v), want %v", i+1, page, ids, want)
		}
	}
	for _, args := range [][2]int{{0, 20}, {-1, 20}, {1, 0}, {1, 101}, {int(^uint(0) >> 1), 100}} {
		if _, err := s.ListBusinessEventPage(ctx, BusinessEventFilter{}, args[0], args[1]); !errors.Is(err, ErrEventPagination) {
			t.Fatalf("invalid pagination accepted: %v: %v", args, err)
		}
	}
}

func TestEventStatisticsCoverAllMatchingRowsWithoutMediaQueries(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	statuses := []string{"open", "notified", "acked", "confirmed", "false_positive"}
	for i := 0; i < 250; i++ {
		severity := "low"
		if i%2 == 0 {
			severity = "high"
		}
		seedTimelineEvent(t, s, fmt.Sprintf("event-%03d", i), "cam1", "fall", statuses[i%5], severity, 100+int64(i))
	}
	seedTimelineEvent(t, s, "wrong-stream", "cam2", "fall", "open", "high", 200)
	seedTimelineEvent(t, s, "wrong-type", "cam1", "fire", "open", "high", 200)
	seedTimelineEvent(t, s, "before", "cam1", "fall", "open", "high", 99)
	seedTimelineEvent(t, s, "after", "cam1", "fall", "open", "high", 350)
	// Aggregates must work without resolving any snapshot, clip, or bbox data.
	for _, table := range []string{"media_refs", "detection_events", "event_clip_jobs"} {
		if _, err := s.DB().Exec("DROP TABLE " + table); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := s.BusinessEventStatistics(ctx, BusinessEventFilter{StreamID: "cam1", EventType: "fall", FromMS: 100, ToMS: 349})
	if err != nil {
		t.Fatal(err)
	}
	want := BusinessEventStats{Total: 250, Pending: 100, Acked: 100, FalsePositive: 50, High: 125}
	if *stats != want {
		t.Fatalf("stats = %+v, want %+v", stats, want)
	}
	empty, err := s.BusinessEventStatistics(ctx, BusinessEventFilter{StreamID: "missing"})
	if err != nil || *empty != (BusinessEventStats{}) {
		t.Fatalf("empty stats = %+v, %v", empty, err)
	}
}

func TestLegacyEventListKeepsBoundedLimit(t *testing.T) {
	s := openTestStore(t, ":memory:")
	ctx := context.Background()
	for i := 0; i < 205; i++ {
		seedTimelineEvent(t, s, fmt.Sprintf("event-%03d", i), "cam1", "fall", "open", "high", int64(i))
	}
	for limit, want := range map[int]int{0: 50, -1: 50, 201: 50, 200: 200, 20: 20} {
		events, err := s.ListBusinessEvents(ctx, "", "", 0, 0, limit)
		if err != nil || len(events) != want {
			t.Fatalf("limit %d: got %d events, %v", limit, len(events), err)
		}
	}
}
