package store_test

import (
	"context"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
)

func TestCompactVisitTimelineSQLite(t *testing.T) {
	st, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkCompactVisitTimeline(t, st)
}

func TestPostgresCompactVisitTimeline(t *testing.T) {
	checkCompactVisitTimeline(t, postgresStore(t))
}

func checkCompactVisitTimeline(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	_, err := st.InsertAlertRuleRow(ctx, store.AlertRuleRow{
		ID: "rule", Name: "pet", SchemaVersion: 2, Revision: 1,
		DefinitionJSON: `{"when":{"accumulation_window_ms":360000}}`,
	}, "test", false)
	if err != nil {
		t.Fatal(err)
	}
	insert := func(id, camera, scope string, at, until int64) {
		t.Helper()
		_, err := st.DB().ExecContext(ctx, `INSERT INTO rule_visits
			(id,rule_id,revision,stream_id,zone_id,rule_name,zone_name,scope_key,session_id,start_ms,last_ms,end_ms,confirmed_ms,expires_at,end_reason,visit_json)
			VALUES (?,'rule',1,?,'bed','宠物在床上','床上',?,'session',?,?,?,0,0,'confirmed_empty','{}')`,
			id, camera, scope, at, until-200, until)
		if err != nil {
			t.Fatal(err)
		}
	}
	insert("rv_a", "cam1", "scope-one", 361000, 363000)
	insert("rv_b", "cam1", "scope-one", 365000, 368000)
	insert("rv_c", "cam1", "scope-one", 369000, 370000)
	insert("rv_d", "cam1", "scope-one", 371000, 372000)
	insert("rv_e", "cam1", "scope-one", 725000, 726000)
	insert("rv_f", "cam1", "scope-two", 371000, 372000)
	insert("rv_other", "cam2", "scope-other-camera", 371000, 372000)
	alert := store.BusinessEvent{ID: "be_1", StreamID: "cam1", EventType: "accumulated_dwell", RuleID: "rule",
		DedupKey: "match", Severity: "medium", Status: "open", OccurredAt: 374000,
		TriggerEvidence: map[string]any{"visit_id": "rv_c", "segments": []map[string]string{{"visit_id": "rv_d"}}}}
	if _, err := st.InsertBusinessEvent(ctx, alert); err != nil {
		t.Fatal(err)
	}
	filter := store.BusinessEventFilter{StreamID: "cam1", IncludeVisits: true, CompactVisits: true}
	stats, err := st.BusinessEventStatistics(ctx, filter)
	if err != nil || stats.Total != 7 || stats.VisitCount != 6 || stats.TimelineCount == nil || *stats.TimelineCount != 4 {
		t.Fatalf("counts: %+v %v", stats, err)
	}
	page, err := st.ListBusinessEventPage(ctx, filter, 1, 3)
	if err != nil || len(page.Events) != 3 || !page.HasMore || page.Events[0].ID != "rv_e" ||
		page.Events[1].ID != "be_1" || page.Events[2].ID != "rv_f" {
		t.Fatalf("page 1: %+v %v", page, err)
	}
	page, err = st.ListBusinessEventPage(ctx, filter, 2, 3)
	if err != nil || len(page.Events) != 1 || page.HasMore {
		t.Fatalf("page 2: %+v %v", page, err)
	}
	item := page.Events[0]
	if item.ID != "vg_rv_a" || item.OccurredAt != 365000 || item.SnapshotURL != "/api/events/rv_a/snapshot" ||
		item.VisitGroup.Count != 2 || item.VisitGroup.DurationMS != 5000 {
		t.Fatalf("group: %+v", item)
	}
	detail, err := st.GetFilteredTimelineEvent(ctx, item.ID, 0, 0)
	if err != nil || detail.VisitGroup.Count != 2 || len(detail.VisitGroup.Visits) != 2 ||
		detail.VisitGroup.Visits[1].ID != "rv_b" || detail.VisitGroup.Visits[1].EndMS != 368000 {
		t.Fatalf("group detail: %+v %v", detail, err)
	}
	// When the alarm falls outside the date filter, the clipped view still
	// shows visits that happened during the selected range.
	filter.FromMS, filter.ToMS = 364000, 372000
	page, err = st.ListBusinessEventPage(ctx, filter, 1, 10)
	if err != nil || len(page.Events) != 2 || page.Events[0].ID != "vg_rv_b" || page.Events[0].VisitGroup.Count != 3 {
		t.Fatalf("filtered groups: %+v %v", page, err)
	}
	detail, err = st.GetFilteredTimelineEvent(ctx, "vg_rv_b", 364000, 372000)
	if err != nil || len(detail.VisitGroup.Visits) != 3 || detail.VisitGroup.Visits[0].ID != "rv_b" {
		t.Fatalf("filtered detail: %+v %v", detail, err)
	}
	filter.FromMS, filter.ToMS, filter.EventType = 0, 0, store.RuleVisitEventType
	page, err = st.ListBusinessEventPage(ctx, filter, 1, 10)
	if err != nil || len(page.Events) != 6 {
		t.Fatalf("unmerged visit filter: %+v %v", page, err)
	}
}
