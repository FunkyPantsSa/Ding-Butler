package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/events"
	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func TestEventStatusValidatesBeforeWritingAndDistinguishesStorageFailure(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	_, err := st.InsertBusinessEvent(context.Background(), store.BusinessEvent{ID: "event-action", StreamID: "cam1", EventType: "fall", Severity: "high", Status: "open", DedupKey: "event-action", OccurredAt: 100, CreatedAt: 100})
	if err != nil {
		t.Fatal(err)
	}
	post := func(id, status string, want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/events/"+id, strings.NewReader(`{"status":"`+status+`"}`)))
		if rec.Code != want {
			t.Fatalf("event=%s status=%s: got %d want %d: %s", id, status, rec.Code, want, rec.Body.String())
		}
	}
	post("event-action", "arbitrary", http.StatusBadRequest)
	ev, err := st.GetBusinessEvent(context.Background(), "event-action")
	if err != nil || ev.Status != "open" {
		t.Fatal("invalid status changed event", ev, err)
	}
	for _, status := range []string{"acked", "confirmed", "false_positive"} {
		post("event-action", status, http.StatusOK)
	}
	post("missing", "acked", http.StatusNotFound)
	// Remove only the table in this temporary test DB so authentication remains
	// available; a storage error must not be reported as a missing event.
	if _, err := st.DB().Exec(`DROP TABLE business_events`); err != nil {
		t.Fatal(err)
	}
	post("event-action", "acked", http.StatusInternalServerError)
}

type blockedSSEWriter struct {
	*httptest.ResponseRecorder
	started chan struct{}
	resume  chan struct{}
	flushed bool
}

func (w *blockedSSEWriter) Flush() {
	if !w.flushed {
		w.flushed = true
		close(w.started)
		<-w.resume
	}
	w.ResponseRecorder.Flush()
}

func TestSSEHandlerEndsClosedSlowSubscriptionWithoutEmptyRecordLoop(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	hub := events.NewSSEHub()
	h := &Handler{st: st, sse: hub, cfg: config.Config{AuthOptional: true}, auth: auth.New("test", "test", "admin", "", true)}
	w := &blockedSSEWriter{ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{}), resume: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.handleSSE(w, httptest.NewRequest(http.MethodGet, "/api/events/stream", nil).WithContext(ctx))
	}()
	<-w.started
	for i := 0; i < 34; i++ {
		hub.Broadcast(events.SSEMessage{ID: "event", ClipStatus: "ready"})
	}
	close(w.resume)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		cancel()
		<-done
		t.Fatal("SSE did not close after its slow subscription was retired")
	}
	if strings.Contains(w.Body.String(), "id: \nevent:") {
		t.Fatal("closed subscription emitted an empty SSE record")
	}
}
