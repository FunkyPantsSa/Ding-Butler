package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func timelineGET(t *testing.T, h http.Handler, path string, status int, result any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != status {
		t.Fatalf("GET %s = %d, want %d: %s", path, rec.Code, status, rec.Body.String())
	}
	if result != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), result); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEventTimelinePaginationAndFilteredStatistics(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	for i := 0; i < 53; i++ {
		status := []string{"open", "acked", "confirmed", "false_positive"}[i%4]
		kind := "fall"
		if i == 52 {
			kind = "fire"
		}
		_, err := st.InsertBusinessEvent(context.Background(), store.BusinessEvent{
			ID: fmt.Sprintf("event-%03d", i), StreamID: "cam1", EventType: kind,
			Severity: "high", DedupKey: fmt.Sprintf("dedup-%d", i), Status: status,
			OccurredAt: 100 + int64(i), CreatedAt: 100 + int64(i),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var page store.BusinessEventPage
	timelineGET(t, h, "/api/events?page=2&page_size=20&stream_id=cam1&type=fall&from=100&to=151", 200, &page)
	if page.Page != 2 || page.PageSize != 20 || !page.HasMore || len(page.Events) != 20 || page.Events[0].ID != "event-031" || page.Events[19].ID != "event-012" {
		t.Fatalf("wrong page: %+v", page)
	}
	timelineGET(t, h, "/api/events?page=3&type=fall", 200, &page)
	if page.Page != 3 || page.PageSize != 20 || page.HasMore || len(page.Events) != 12 {
		t.Fatalf("wrong final page: %+v", page)
	}
	timelineGET(t, h, "/api/events?page_size=10&type=fall", 200, &page)
	if page.Page != 1 || page.PageSize != 10 || len(page.Events) != 10 || !page.HasMore {
		t.Fatalf("wrong default page: %+v", page)
	}
	timelineGET(t, h, "/api/events?page=20&type=fall", 200, &page)
	if page.Events == nil || len(page.Events) != 0 || page.HasMore {
		t.Fatalf("empty page must contain events array: %+v", page)
	}
	var stats store.BusinessEventStats
	timelineGET(t, h, "/api/events/stats?stream_id=cam1&type=fall&from=100&to=151", 200, &stats)
	if stats != (store.BusinessEventStats{Total: 52, Pending: 13, Acked: 26, FalsePositive: 13, High: 52}) {
		t.Fatalf("stats described only a page or used wrong filters: %+v", stats)
	}
	timelineGET(t, h, "/api/events/stats?stream_id=missing", 200, &stats)
	if stats != (store.BusinessEventStats{}) {
		t.Fatalf("empty statistics: %+v", stats)
	}
	var legacy map[string]json.RawMessage
	timelineGET(t, h, "/api/events?limit=3&type=fall", 200, &legacy)
	var legacyEvents []store.BusinessEvent
	if err := json.Unmarshal(legacy["events"], &legacyEvents); err != nil || len(legacyEvents) != 3 || len(legacy) != 1 {
		t.Fatalf("legacy list changed: %v, %v", legacy, err)
	}
}

func TestEventTimelineRejectsInvalidPaginationAndTimeRanges(t *testing.T) {
	h, _, _, _, cleanup := setupTestRouter(t)
	defer cleanup()
	for _, query := range []string{
		"page=", "page=zero", "page=0", "page=-1", "page=1.5", "page=9223372036854775808", "page=9223372036854775807&page_size=100",
		"page_size=", "page_size=-1", "page_size=0", "page_size=101", "page_size=1.5",
		"page=1&from=bad", "page=1&to=-1", "page=1&from=200&to=100", "page=1&severity=critical",
	} {
		timelineGET(t, h, "/api/events?"+query, http.StatusBadRequest, nil)
	}
	for _, query := range []string{"from=", "from=bad", "from=-1", "to=bad", "to=-1", "from=200&to=100", "severity=critical"} {
		timelineGET(t, h, "/api/events/stats?"+query, http.StatusBadRequest, nil)
	}
}

func TestEventTimelineFiltersSeverityBeforePaginationAndAggregation(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	for i := 0; i < 30; i++ {
		severity := "medium"
		if i%3 == 0 {
			severity = "high"
		}
		_, err := st.InsertBusinessEvent(context.Background(), store.BusinessEvent{
			ID: fmt.Sprintf("risk-%02d", i), StreamID: "cam1", EventType: "fall", Severity: severity,
			DedupKey: fmt.Sprintf("risk-dedup-%02d", i), Status: "open", OccurredAt: int64(100 + i), CreatedAt: int64(100 + i),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	filter := "severity=high&stream_id=cam1&type=fall&from=103&to=124"
	var page store.BusinessEventPage
	timelineGET(t, h, "/api/events?page=2&page_size=3&"+filter, 200, &page)
	if page.Severity != "high" || !page.HasMore || len(page.Events) != 3 || page.Events[0].ID != "risk-15" || page.Events[2].ID != "risk-09" {
		t.Fatalf("unexpected filtered page: %+v", page)
	}
	var stats store.BusinessEventStats
	timelineGET(t, h, "/api/events/stats?"+filter, 200, &stats)
	if stats != (store.BusinessEventStats{Severity: "high", Total: 8, Pending: 8, High: 8}) {
		t.Fatalf("unexpected filtered stats: %+v", stats)
	}
}

func TestEventTimelineReportsDatabaseFailure(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	_ = st.Close()
	h := &Handler{st: st}
	// Call handlers directly because authentication also reads the database and
	// would reject the request before it reaches timeline queries.
	timelineGET(t, http.HandlerFunc(h.handleListEvents), "/api/events?page=1", http.StatusInternalServerError, nil)
	timelineGET(t, http.HandlerFunc(h.handleEventStats), "/api/events/stats", http.StatusInternalServerError, nil)
}
