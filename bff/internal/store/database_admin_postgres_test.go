package store_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func TestPostgresDatabaseManagement(t *testing.T) {
	s := postgresStore(t)
	ctx := context.Background()
	old := time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	for _, item := range []struct{ id, status string }{{"acked", "acked"}, {"open", "open"}, {"notified", "notified"}, {"notify-failed", "confirmed"}, {"clip-pending", "acked"}} {
		if _, err := s.InsertBusinessEvent(ctx, store.BusinessEvent{ID: item.id, StreamID: "cam1", EventType: "fall", Severity: "high", DedupKey: item.id, Status: item.status, OccurredAt: old, CreatedAt: old}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO notification_outbox (id,business_event_id,channel,payload_json,status,created_at) VALUES ('fail','notify-failed','console','{}','failed',?)`, old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO event_clip_jobs (business_event_id,stream_id,occurred_at,next_attempt_at) VALUES ('clip-pending','cam1',?,?)`, old, old); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertDetectionEvent(ctx, store.DetectionEventRow{EventID: "det", SessionID: "s", StreamID: "cam1", Type: "PERSON", WallTimeMS: old, CreatedAt: old}); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []store.MediaRef{
		{RefID: "event-ref", BusinessEventID: "acked", StreamID: "cam1", Kind: "snapshot", Path: "secret-path", CreatedAt: old},
		{RefID: "expired", StreamID: "cam1", Kind: "snapshot", Path: "secret-path", CreatedAt: old, ExpiresAt: old},
		{RefID: "permanent", StreamID: "cam1", Kind: "snapshot", Path: "secret-path", CreatedAt: old},
	} {
		if err := s.InsertMediaRef(ctx, ref); err != nil {
			t.Fatal(err)
		}
	}
	overview, err := s.DatabaseOverview(ctx)
	if err != nil || overview.Driver != "postgres" || overview.SizeBytes == 0 || len(overview.Tables) != 16 {
		t.Fatalf("overview: %+v %v", overview, err)
	}
	for _, table := range overview.Tables {
		page, err := s.BrowseDatabase(ctx, table.Name, 1, 25)
		if err != nil {
			t.Fatalf("browse %s: %v", table.Name, err)
		}
		raw, _ := json.Marshal(page)
		if strings.Contains(string(raw), "secret-path") {
			t.Fatal("browser exposed stored paths")
		}
	}
	preview, err := s.PreviewDatabaseCleanup(ctx, store.CleanupRequest{Scope: "history", RetainHours: 168})
	if err != nil || preview.Counts["business_events"] != 1 || preview.Counts["media_refs"] != 2 || preview.Counts["detection_events"] != 1 {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	if _, err := s.GetBusinessEvent(ctx, "acked"); err != nil {
		t.Fatal("preview deleted alert")
	}
	deleted, err := s.CleanupDatabase(ctx, store.CleanupRequest{Scope: "history", RetainHours: 168, BeforeMS: preview.BeforeMS, Confirm: true})
	if err != nil || deleted["business_events"] != 1 || deleted["media_refs"] != 2 {
		t.Fatalf("cleanup: %v %v", deleted, err)
	}
	for _, id := range []string{"open", "notified", "notify-failed", "clip-pending"} {
		if _, err := s.GetBusinessEvent(ctx, id); err != nil {
			t.Fatalf("protected event %s lost: %v", id, err)
		}
	}
	if _, err := s.PurgeRetentionData(ctx, time.Now().Add(-7*24*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
}
