package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func eventTimeRange(q url.Values) (int64, int64, error) {
	var from, to int64
	for key, target := range map[string]*int64{"from": &from, "to": &to} {
		if !q.Has(key) {
			continue
		}
		value, err := strconv.ParseInt(q.Get(key), 10, 64)
		if err != nil || value < 0 {
			return 0, 0, fmt.Errorf("%s must be a nonnegative Unix millisecond timestamp", key)
		}
		*target = value
	}
	if from > 0 && to > 0 && from > to {
		return 0, 0, fmt.Errorf("from must not exceed to")
	}
	return from, to, nil
}

func eventTimelineFilter(q url.Values) (store.BusinessEventFilter, error) {
	from, to, err := eventTimeRange(q)
	if err != nil {
		return store.BusinessEventFilter{}, err
	}
	severity := q.Get("severity")
	switch severity {
	case "", "low", "medium", "high":
		return store.BusinessEventFilter{StreamID: q.Get("stream_id"), EventType: q.Get("type"), Severity: severity, FromMS: from, ToMS: to, IncludeVisits: q.Get("include_visits") == "true", CompactVisits: q.Get("compact_visits") == "true", ZoneID: q.Get("zone_id")}, nil
	default:
		return store.BusinessEventFilter{}, errors.New("severity must be low, medium or high")
	}
}

func (h *Handler) handleListEventPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter, err := eventTimelineFilter(q)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	page, pageSize := 1, 20
	for key, target := range map[string]*int{"page": &page, "page_size": &pageSize} {
		if !q.Has(key) {
			continue
		}
		value, err := strconv.Atoi(q.Get(key))
		if err != nil || value < 1 || (key == "page_size" && value > 100) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": store.ErrEventPagination.Error()})
			return
		}
		*target = value
	}
	result, err := h.st.ListBusinessEventPage(r.Context(), filter, page, pageSize)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrEventPagination) {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) handleEventStats(w http.ResponseWriter, r *http.Request) {
	filter, err := eventTimelineFilter(r.URL.Query())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	result, err := h.st.BusinessEventStatistics(r.Context(), filter)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, result)
}
