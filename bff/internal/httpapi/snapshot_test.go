package httpapi

import (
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
)

type snapshotSpyClient struct {
	mediav1.MediaServiceClient
	requests []*mediav1.GetSnapshotRequest
	path     string
}

func (s *snapshotSpyClient) GetSnapshot(_ context.Context, req *mediav1.GetSnapshotRequest, _ ...grpc.CallOption) (*mediav1.SnapshotAck, error) {
	s.requests = append(s.requests, req)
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
