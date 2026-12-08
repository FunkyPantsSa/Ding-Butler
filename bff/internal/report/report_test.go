package report

import (
	"context"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
)

func TestDailyReportCountsBeyondAPIPageLimits(t *testing.T) {
	s, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	day := time.Date(2026, 12, 4, 0, 0, 0, 0, time.Local)
	ctx := context.Background()
	_, err = s.DB().Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<205)
		INSERT INTO business_events (id,stream_id,event_type,severity,dedup_key,detection_event_ids_json,status,occurred_at,created_at)
		SELECT 'be_'||i,'cam1','fire','high','key_'||i,'[]','open',?,? FROM n`, day.UnixMilli(), day.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	latest := day.Add(2 * time.Hour).UnixMilli()
	if _, err := s.DB().Exec(`UPDATE business_events SET occurred_at = ? WHERE id = 'be_205'`, latest); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertMediaRef(ctx, store.MediaRef{
		RefID: "snapshot", BusinessEventID: "be_205", StreamID: "cam1", Kind: "snapshot", Path: "snapshot.jpg", CreatedAt: latest,
	}); err != nil {
		t.Fatal(err)
	}
	_, err = s.DB().Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<10005)
		INSERT INTO detection_events (event_id,session_id,stream_id,type,confidence,bbox_json,pts,wall_time_ms,calibration_version,created_at)
		SELECT 'de_'||i,'session','cam1','PERSON',0.9,'{"x":0,"y":0,"w":0.1,"h":0.1}',0,?,1,? FROM n`, day.Add(time.Hour).UnixMilli(), day.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	rep, err := NewGenerator(s, nil).Generate(ctx, "2026-12-04")
	if err != nil {
		t.Fatal(err)
	}
	if rep.TotalEvents != 205 || rep.ByType["fire"] != 205 {
		t.Fatalf("event totals were truncated: %+v", rep.ByType)
	}
	if rep.HourlyAlerts[0] != 204 || rep.HourlyAlerts[1] != 0 || rep.HourlyAlerts[2] != 1 || rep.DetectionCount != 10005 {
		t.Fatalf("hourly alerts and detection records must be separate: %+v", rep.HourlyAlerts)
	}
	if len(rep.EventBreakdown) != 1 || rep.EventBreakdown[0] != (EventCount{Type: "fire", Severity: "high", Count: 205}) {
		t.Fatalf("incorrect event breakdown: %+v", rep.EventBreakdown)
	}
	if rep.HourlyActive[1] != 10005 || rep.Heatmap[0][0] != 10005 {
		t.Fatalf("detection totals were truncated: hourly=%d heatmap=%d", rep.HourlyActive[1], rep.Heatmap[0][0])
	}
	if len(rep.RecentEvents) != 10 {
		t.Fatalf("recent events length = %d, want 10", len(rep.RecentEvents))
	}
	if event := rep.RecentEvents[0]; event.ID != "be_205" || event.StreamID != "cam1" || event.OccurredAt != latest || event.SnapshotURL != "/api/media/snapshot" {
		t.Fatalf("latest event is missing playback or snapshot information: %+v", event)
	}
}
