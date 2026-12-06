package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
)

func TestDeprecatedEventClearRequiresAuthenticationAndPreservesData(t *testing.T) {
	st, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	old := time.Now().Add(-30 * 24 * time.Hour).UnixMilli()
	event := store.BusinessEvent{ID: "protected-event", StreamID: "cam1", EventType: "fall", Severity: "high", DedupKey: "protected-event", Status: "open", OccurredAt: old, CreatedAt: old}
	items := []store.OutboxItem{{ID: "pending", Channel: "console", Status: "pending", CreatedAt: old}, {ID: "failed", Channel: "webhook", Status: "failed", CreatedAt: old}}
	if inserted, err := st.InsertBusinessEventWithOutboxAndClip(ctx, event, items, true); err != nil || !inserted {
		t.Fatalf("seed event: inserted=%v err=%v", inserted, err)
	}
	for _, ref := range []store.MediaRef{
		{RefID: "calibration-base", StreamID: "cam1", Kind: "calibration", Path: "basemaps/test-base.jpg", CreatedAt: old},
		{RefID: "event-snapshot", BusinessEventID: event.ID, StreamID: "cam1", Kind: "snapshot", Path: "images/events/cam1/snap_test.jpg", CreatedAt: old},
	} {
		if err := st.InsertMediaRef(ctx, ref); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.SaveCalibration(ctx, "cam1", 0, 640, 360, map[string]any{}, "calibration-base"); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertDetectionEvent(ctx, store.DetectionEventRow{EventID: "old-detection", SessionID: "test-session", StreamID: "cam1", Type: "PERSON", WallTimeMS: old, CreatedAt: old}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordFalsePositive(ctx, "cam1", "fall", "c0_0", event.ID); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	for _, table := range []string{"business_events", "detection_events", "media_refs", "notification_outbox", "false_positive_feedback", "event_clip_jobs", "calibrations"} {
		var count int64
		if err := st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil || count == 0 {
			t.Fatalf("seed %s: count=%d err=%v", table, count, err)
		}
		counts[table] = count
	}
	manager := auth.New("test-session", "test-live", "admin", "test-password", false)
	router := NewRouter(config.Config{}, st, nil, manager, nil, nil, nil, nil, nil, nil)
	cookieResponse := httptest.NewRecorder()
	manager.IssueSessionCookie(cookieResponse, "admin")
	cookie := cookieResponse.Result().Cookies()[0]
	request := func(body string, authenticated bool) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/events/clear", strings.NewReader(body))
		if authenticated {
			r.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, r)
		return response
	}
	if response := request("{}", false); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated legacy clear: %d %s", response.Code, response.Body.String())
	}
	for _, body := range []string{"", "{}", `{"confirm":true,"scope":"history","retain_hours":1}`} {
		response := request(body, true)
		if response.Code != http.StatusGone {
			t.Fatalf("legacy clear: status=%d body=%s", response.Code, response.Body.String())
		}
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("legacy clear response is cacheable")
		}
		var reply map[string]string
		if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		if reply["code"] != "event_clear_deprecated" || reply["preview_url"] != "/api/database/cleanup/preview" || !strings.Contains(reply["error"], "preview") {
			t.Fatalf("legacy clear lacks preview cleanup guidance: %+v", reply)
		}
	}
	for table, want := range counts {
		var count int64
		if err := st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil || count != want {
			t.Errorf("legacy clear changed %s: count=%d want=%d err=%v", table, count, want, err)
		}
	}
	if saved, err := st.GetBusinessEvent(ctx, event.ID); err != nil || saved.Status != "open" || saved.ClipStatus != "pending" || saved.SnapshotURL != "/api/media/event-snapshot" {
		t.Fatalf("legacy clear changed pending alert: event=%+v err=%v", saved, err)
	}
	calibration, err := st.GetLatestCalibration(ctx, "cam1")
	if err != nil || calibration.SnapshotRef != "calibration-base" {
		t.Fatalf("legacy clear changed calibration: calibration=%+v err=%v", calibration, err)
	}
	if ref, err := st.GetMediaRef(ctx, calibration.SnapshotRef); err != nil || ref.Path != "basemaps/test-base.jpg" {
		t.Fatalf("legacy clear broke calibration base map: ref=%+v err=%v", ref, err)
	}
}
