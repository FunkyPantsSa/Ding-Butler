package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/go-chi/chi/v5"
	"google.golang.org/grpc"
)

type playbackMediaClient struct {
	mediav1.MediaServiceClient
	query       *mediav1.QuerySegmentsRequest
	beforeReply func()
}

func (c *playbackMediaClient) QuerySegments(_ context.Context, req *mediav1.QuerySegmentsRequest, _ ...grpc.CallOption) (*mediav1.SegmentList, error) {
	c.query = req
	if c.beforeReply != nil {
		c.beforeReply()
	}
	return &mediav1.SegmentList{Segments: []*mediav1.SegmentInfo{
		{SegmentId: "video", StreamId: req.StreamId, Path: "segments/cam1/video.mp4", StartWallMs: 1000, EndWallMs: 6000, Codec: "h264"},
		{SegmentId: "frame", StreamId: req.StreamId, Path: "segments/cam1/frame.jpg", StartWallMs: 6000, EndWallMs: 11000, Codec: "mjpeg-mock"},
	}}, nil
}

func seedPlaybackSegments(t *testing.T, st *store.Store) {
	t.Helper()
	for _, item := range []struct {
		id, path, codec string
		from, to        int64
	}{{"video", "segments/cam1/video.mp4", "h264", 1000, 6000}, {"frame", "segments/cam1/frame.jpg", "mjpeg-mock", 6000, 11000}} {
		if _, err := st.DB().Exec(`INSERT INTO segments (segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,codec,created_at)
			VALUES (?, 'cam1', ?, 10, 20, ?, ?, ?, 1000)`, item.id, item.path, item.from, item.to, item.codec); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPlaybackSegmentsValidateRangeAndDescribeMedia(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	seedPlaybackSegments(t, st)
	client := &playbackMediaClient{}
	h := &Handler{st: st, mediaClient: client}
	router := chi.NewRouter()
	router.Get("/streams/{id}/segments", h.handleSegments)
	for _, query := range []string{"from=invalid", "from=-1", "to=invalid", "to=-1", "from=2000&to=1000"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/streams/cam1/segments?"+query, nil))
		if rec.Code != http.StatusBadRequest || client.query != nil {
			t.Fatalf("invalid range %s reached media or returned %d", query, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/streams/cam1/segments?from=1000&to=11000", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("valid range = %d: %s", rec.Code, rec.Body.String())
	}
	if client.query.StreamId != "cam1" || client.query.FromWallMs != 1000 || client.query.ToWallMs != 11000 {
		t.Fatalf("wrong media range: %v", client.query)
	}
	var response struct {
		Segments []struct {
			MIMEType string `json:"mime_type"`
			MediaURL string `json:"media_url"`
		} `json:"segments"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Segments) != 2 || response.Segments[0].MIMEType != "video/mp4" || response.Segments[1].MIMEType != "image/jpeg" {
		t.Fatalf("wrong media descriptions: %+v", response)
	}
	for _, item := range response.Segments {
		ref, err := st.GetMediaRef(context.Background(), item.MediaURL[len("/api/media/"):])
		if err != nil || ref.StreamID != "cam1" {
			t.Fatalf("unresolvable playback media %s: %v", item.MediaURL, err)
		}
	}
}

func TestPlaybackSegmentsSkipStaleRepliesAfterRecordingCleanup(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	seedPlaybackSegments(t, st)
	client := &playbackMediaClient{beforeReply: func() {
		if _, err := st.DB().Exec(`DELETE FROM segments`); err != nil {
			t.Fatal(err)
		}
	}}
	h := &Handler{st: st, mediaClient: client}
	router := chi.NewRouter()
	router.Get("/streams/{id}/segments", h.handleSegments)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/streams/cam1/segments", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("query after cleanup: %d %s", rec.Code, rec.Body.String())
	}
	var response struct {
		Segments []json.RawMessage `json:"segments"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || len(response.Segments) != 0 {
		t.Fatalf("stale deleted recordings returned: %s %v", rec.Body.String(), err)
	}
	var count int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM media_refs`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("query resurrected orphan references: %d %v", count, err)
	}
}

func TestPlaybackSegmentsReuseRefsAndReportDatabaseFailure(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	seedPlaybackSegments(t, st)
	h := &Handler{st: st, mediaClient: &playbackMediaClient{}}
	router := chi.NewRouter()
	router.Get("/streams/{id}/segments", h.handleSegments)
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/streams/cam1/segments", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("repeat %d: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	var count int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM media_refs WHERE kind = 'segment'`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("repeated listing duplicated refs: %d %v", count, err)
	}
	if _, err := st.DB().Exec(`DROP TABLE media_refs`); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/streams/cam1/segments", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("database failure reported playback success: %d %s", rec.Code, rec.Body.String())
	}
}
