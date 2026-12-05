package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/go-chi/chi/v5"
	"google.golang.org/grpc"
)

type playbackMediaClient struct {
	mediav1.MediaServiceClient
	query *mediav1.QuerySegmentsRequest
}

func (c *playbackMediaClient) QuerySegments(_ context.Context, req *mediav1.QuerySegmentsRequest, _ ...grpc.CallOption) (*mediav1.SegmentList, error) {
	c.query = req
	return &mediav1.SegmentList{Segments: []*mediav1.SegmentInfo{
		{SegmentId: "video", StreamId: req.StreamId, Path: "segments/cam1/video.mp4", StartWallMs: 1000, EndWallMs: 6000, Codec: "h264"},
		{SegmentId: "frame", StreamId: req.StreamId, Path: "segments/cam1/frame.jpg", StartWallMs: 6000, EndWallMs: 11000, Codec: "mjpeg-mock"},
	}}, nil
}

func TestPlaybackSegmentsValidateRangeAndDescribeMedia(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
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
