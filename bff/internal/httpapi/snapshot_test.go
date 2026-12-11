package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/internal/stream"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type snapshotSpyClient struct {
	preview    []byte
	previewErr error
	mediav1.MediaServiceClient
	requests []*mediav1.GetSnapshotRequest
	path     string
}

func (s *snapshotSpyClient) GetSnapshot(_ context.Context, req *mediav1.GetSnapshotRequest, _ ...grpc.CallOption) (*mediav1.SnapshotAck, error) {
	s.requests = append(s.requests, req)
	if req.GetPurpose() == mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_RECORDED_PREVIEW {
		return &mediav1.SnapshotAck{WallTimeMs: req.GetRecordedWallTimeMs(), PreviewJpeg: s.preview}, s.previewErr
	}
	return &mediav1.SnapshotAck{Path: s.path, WallTimeMs: 42, Pts: req.Pts}, nil
}

func setupSnapshotRouter(t *testing.T, media *snapshotSpyClient) (http.Handler, *store.Store) {
	t.Helper()
	migration, err := os.ReadFile("../../migrations/001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(":memory:", string(migration))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	authMgr := auth.New("session", "live", "admin", "password", true)
	manager := stream.NewManager(st, nil, nil, &calibrationHTTPAnalyzer{})
	camera, err := st.GetStream(context.Background(), "cam1")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StartStream(context.Background(), *camera); err != nil {
		t.Fatal(err)
	}
	router := NewRouter(config.Config{AuthOptional: true}, st, nil, authMgr, manager, nil, nil, nil, media, nil)
	return router, st
}

func TestSnapshotHTTPPurpose(t *testing.T) {
	for _, tc := range []struct {
		name    string
		query   string
		purpose mediav1.SnapshotPurpose
		kind    string
		status  int
	}{
		{"default", "", mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_UNSPECIFIED, "snapshot", http.StatusOK},
		{"empty", "?purpose=", mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_UNSPECIFIED, "snapshot", http.StatusOK},
		{"snapshot", "?purpose=snapshot", mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_UNSPECIFIED, "snapshot", http.StatusOK},
		{"calibration", "?purpose=calibration", mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_CALIBRATION, "calibration", http.StatusOK},
		{"invalid", "?purpose=unknown", mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_UNSPECIFIED, "", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			media := &snapshotSpyClient{path: "stored/cam1/snapshot.jpg"}
			router, st := setupSnapshotRouter(t, media)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/streams/cam1/snapshot"+tc.query, nil))
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, tc.status, response.Body.String())
			}
			if tc.status == http.StatusBadRequest {
				if len(media.requests) != 0 {
					t.Fatal("invalid purpose called media")
				}
				return
			}
			if len(media.requests) != 1 {
				t.Fatalf("media requests = %d, want 1", len(media.requests))
			}
			request := media.requests[0]
			if request.Purpose != tc.purpose || request.StreamId != "cam1" || request.Pts <= 0 {
				t.Fatalf("unexpected media request: %v", request)
			}
			var body struct {
				RefID       string `json:"ref_id"`
				SnapshotURL string `json:"snapshot_url"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.RefID == "" || body.SnapshotURL != "/api/media/"+body.RefID {
				t.Fatalf("invalid snapshot response: %+v", body)
			}
			ref, err := st.GetMediaRef(context.Background(), body.RefID)
			if err != nil {
				t.Fatal(err)
			}
			if ref.Kind != tc.kind || ref.Path != media.path || ref.StreamID != "cam1" {
				t.Fatalf("unexpected stored media reference: %+v", ref)
			}
		})
	}
}

func TestCalibrationSaveRequestsBasemap(t *testing.T) {
	media := &snapshotSpyClient{path: "basemaps/2026/12/04/21/cam1/calibration.jpg"}
	router, st := setupSnapshotRouter(t, media)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/api/streams/cam1/calibration", strings.NewReader(`{}`)))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body.String())
	}
	if len(media.requests) != 1 || media.requests[0].Purpose != mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_CALIBRATION {
		t.Fatalf("calibration did not request a basemap: %v", media.requests)
	}
	calibration, err := st.GetLatestCalibration(context.Background(), "cam1")
	if err != nil {
		t.Fatal(err)
	}
	ref, err := st.GetMediaRef(context.Background(), calibration.SnapshotRef)
	if err != nil {
		t.Fatal(err)
	}
	if ref.Kind != "calibration" || ref.Path != media.path || ref.StreamID != "cam1" {
		t.Fatalf("unexpected calibration media reference: %+v", ref)
	}
	var body struct {
		SnapshotURL string `json:"snapshot_url"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.SnapshotURL != "/api/media/"+calibration.SnapshotRef {
		t.Fatalf("calibration response does not reference saved basemap: %+v", body)
	}
}

func TestVisitPreviewUsesFirstObservationWithoutCreatingMediaReference(t *testing.T) {
	media := &snapshotSpyClient{preview: []byte{0xff, 0xd8, 0xff, 0xdb}}
	h, st := setupSnapshotRouter(t, media)
	ctx := context.Background()
	_, err := st.DB().ExecContext(ctx, `INSERT INTO rule_visits
		(id,rule_id,revision,stream_id,zone_id,rule_name,zone_name,scope_key,session_id,start_ms,last_ms,end_ms,confirmed_ms,expires_at,end_reason,visit_json)
		VALUES ('rv_first','rule',1,'cam1','','pet','','scope','session',1000,1300,1500,1200,0,'confirmed_empty','{}')`)
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/events/rv_first/snapshot", nil))
	if res.Code != http.StatusOK || res.Header().Get("Content-Type") != "image/jpeg" || !bytes.Equal(res.Body.Bytes(), media.preview) {
		t.Fatalf("preview response: %d %s", res.Code, res.Body.String())
	}
	if len(media.requests) != 1 || media.requests[0].GetPurpose() != mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_RECORDED_PREVIEW || media.requests[0].GetRecordedWallTimeMs() != 1000 ||
		media.requests[0].StreamId != "cam1" {
		t.Fatalf("preview request: %+v", media.requests)
	}
	var refs int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM media_refs`).Scan(&refs); err != nil || refs != 0 {
		t.Fatalf("preview created archive reference: %d %v", refs, err)
	}
	media.previewErr = status.Error(codes.NotFound, "no recording")
	res = httptest.NewRecorder()
	h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/events/rv_first/snapshot", nil))
	if res.Code != http.StatusNotFound {
		t.Fatalf("missing recording response: %d", res.Code)
	}
}
