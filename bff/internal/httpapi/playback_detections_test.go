package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func TestPlaybackDetectionsWindowFiltersAndPagination(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	setConfidence(t, h, 0.8)
	for _, item := range []struct {
		id, stream, kind string
		time             int64
		confidence       float64
	}{
		{"before", "cam1", "PERSON", 999, 0.9},
		{"after", "cam1", "PERSON", 2001, 0.9},
		{"other_camera", "cam2", "PERSON", 1500, 0.9},
		{"low", "cam1", "PERSON", 1000, 0.79},
		{"invalid_score", "cam1", "PERSON", 1000, 1.1},
		{"pet", "cam1", "PET", 1000, 0.9},
		// Insert simultaneous detections out of order: the cursor must not
		// skip another track with the same timestamp at a page boundary.
		{"b", "cam1", "PERSON", 1000, 0.9},
		{"a", "cam1", "PERSON", 1000, 0.8},
		{"c", "cam1", "PERSON", 2000, 0.9},
	} {
		if err := st.InsertDetectionEvent(context.Background(), store.DetectionEventRow{
			EventID: item.id, StreamID: item.stream, SessionID: "old-session", Type: item.kind,
			WallTimeMS: item.time, Confidence: item.confidence, TrackID: "track-" + item.id,
			BBoxJSON: `{"x":0.1,"y":0.2,"w":0.3,"h":0.4}`, PayloadJSON: `{"moved":true}`,
		}); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/streams/cam1/detections?from=1000&to=2000&type=PERSON&limit=1"
	cursor := ""
	for i, want := range []string{"a", "b", "c"} {
		requestPath := path
		if cursor != "" {
			requestPath += "&cursor=" + url.QueryEscape(cursor)
		}
		response := confidenceRequest(t, h, http.MethodGet, requestPath, "", http.StatusOK)
		rows := response["detections"].([]any)
		if len(rows) != 1 {
			t.Fatalf("page %d = %+v", i, response)
		}
		row := rows[0].(map[string]any)
		if row["event_id"] != want || row["session_id"] != "old-session" || row["track_id"] != "track-"+want || row["bbox"].(map[string]any)["x"] != 0.1 {
			t.Fatalf("page %d detection = %+v, want %s and its geometry", i, row, want)
		}
		if response["has_more"] != (i < 2) || response["confidence_threshold"] != 0.8 {
			t.Fatalf("wrong pagination or threshold: %+v", response)
		}
		cursor = response["next_cursor"].(string)
		if (cursor != "") != (i < 2) {
			t.Fatalf("wrong next cursor: %+v", response)
		}
	}
	response := confidenceRequest(t, h, http.MethodGet, "/api/streams/cam1/detections?from=0&to=0", "", http.StatusOK)
	if len(response["detections"].([]any)) != 0 || response["has_more"] != false {
		t.Fatalf("empty historical result = %+v", response)
	}
}

func TestPlaybackDetectionsRejectInvalidWindowsAndCursors(t *testing.T) {
	h, _, _, _, cleanup := setupTestRouter(t)
	defer cleanup()
	for _, query := range []string{
		"from=1", "to=2", "from=&to=2", "from=-1&to=2", "from=1&to=-2", "from=bad&to=2", "from=2&to=1",
		"from=1&to=2&limit=0", "from=1&to=2&limit=bad", "cursor=bad", "from=1&to=2&cursor=bad",
		// Valid base64 but no cursor tuple.
		"from=1&to=2&cursor=e30",
	} {
		t.Run(query, func(t *testing.T) {
			confidenceRequest(t, h, http.MethodGet, "/api/streams/cam1/detections?"+query, "", http.StatusBadRequest)
		})
	}
}
