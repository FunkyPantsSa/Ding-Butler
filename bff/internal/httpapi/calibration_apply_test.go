package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	analyzerv1 "github.com/ding-butler/mi-butler/api/gen/go/analyzer/v1"
	commonv1 "github.com/ding-butler/mi-butler/api/gen/go/common/v1"
	"github.com/ding-butler/mi-butler/bff/internal/stream"
	"github.com/go-chi/chi/v5"
	"google.golang.org/grpc"
)

type calibrationHTTPAnalyzer struct {
	analyzerv1.AnalyzerServiceClient
	failReset bool
}

func (a *calibrationHTTPAnalyzer) OpenSession(context.Context, *analyzerv1.OpenSessionRequest, ...grpc.CallOption) (*analyzerv1.SessionAck, error) {
	return &analyzerv1.SessionAck{}, nil
}

func (a *calibrationHTTPAnalyzer) Heartbeat(_ context.Context, req *analyzerv1.HeartbeatRequest, _ ...grpc.CallOption) (*analyzerv1.HeartbeatAck, error) {
	return &analyzerv1.HeartbeatAck{SessionId: req.SessionId, Status: "running"}, nil
}

func (a *calibrationHTTPAnalyzer) ResetSession(context.Context, *analyzerv1.ResetSessionRequest, ...grpc.CallOption) (*commonv1.Empty, error) {
	if a.failReset {
		return nil, errors.New("temporary reset failure")
	}
	return &commonv1.Empty{}, nil
}

func (a *calibrationHTTPAnalyzer) CloseSession(context.Context, *analyzerv1.CloseSessionRequest, ...grpc.CallOption) (*commonv1.Empty, error) {
	return &commonv1.Empty{}, nil
}

func calibrationHTTPRequest(h *Handler, method string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/api/streams/cam1/calibration", strings.NewReader(`{}`))
	route := chi.NewRouteContext()
	route.URLParams.Add("id", "cam1")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, route))
	w := httptest.NewRecorder()
	if method == http.MethodPut {
		h.handlePutCalibration(w, r)
	} else {
		h.handleGetCalibration(w, r)
	}
	return w
}

func TestCalibrationSaveAndReadReportActualApplyState(t *testing.T) {
	for _, tc := range []struct {
		name     string
		analyzer bool
		stopped  bool
		status   int
		pending  bool
	}{
		{"active", true, false, http.StatusOK, false},
		{"stopped", true, true, http.StatusOK, true},
		{"unavailable", false, false, http.StatusBadGateway, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, st, rdb, cleanup := setupTestRouter(t)
			defer cleanup()
			var analyzer analyzerv1.AnalyzerServiceClient
			if tc.analyzer {
				analyzer = &calibrationHTTPAnalyzer{}
			}
			mgr := stream.NewManager(st, rdb, nil, analyzer)
			cam, _ := st.GetStream(context.Background(), "cam1")
			if tc.analyzer {
				if err := mgr.StartStream(context.Background(), *cam); err != nil {
					t.Fatal(err)
				}
			}
			if tc.stopped {
				mgr.StopAnalysis(context.Background(), "cam1")
			}
			h := &Handler{st: st, rdb: rdb, streamMgr: mgr}
			w := calibrationHTTPRequest(h, http.MethodPut)
			if w.Code != tc.status {
				t.Fatalf("save status=%d body=%s", w.Code, w.Body)
			}
			var saved map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil {
				t.Fatal(err)
			}
			if saved["configuration_saved"] != true || saved["retry_pending"] != tc.pending || saved["stale"] != tc.pending {
				t.Fatalf("incorrect save state: %v", saved)
			}
			w = calibrationHTTPRequest(h, http.MethodGet)
			var read map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &read); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusOK || read["retry_pending"] != tc.pending || read["stale"] != tc.pending || read["version"] != saved["version"] {
				t.Fatalf("reload lost saved state: status=%d body=%v", w.Code, read)
			}
			if tc.stopped && !mgr.IsAnalysisOff(context.Background(), "cam1") {
				t.Fatal("save restarted explicitly stopped analysis")
			}
		})
	}
}

func TestCalibrationResetFailureReportsSavedPendingState(t *testing.T) {
	_, _, st, rdb, cleanup := setupTestRouter(t)
	defer cleanup()
	ctx := context.Background()
	cam, err := st.GetStream(ctx, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	previous, err := st.GetLatestCalibration(ctx, cam.ID)
	previousVersion := 0
	if err == nil {
		previousVersion = previous.Version
	} else if err != sql.ErrNoRows {
		t.Fatal(err)
	}
	analyzer := &calibrationHTTPAnalyzer{failReset: true}
	mgr := stream.NewManager(st, rdb, nil, analyzer)
	if err := mgr.StartStream(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	h := &Handler{st: st, rdb: rdb, streamMgr: mgr}
	r := httptest.NewRequest(http.MethodPut, "/api/streams/cam1/calibration", strings.NewReader(`{}`))
	ctxRoute := chi.NewRouteContext()
	ctxRoute.URLParams.Add("id", "cam1")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, ctxRoute))
	w := httptest.NewRecorder()
	h.handlePutCalibration(w, r)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("failed reset was reported as success: status=%d body=%s", w.Code, w.Body.String())
	}
	var response map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response["configuration_saved"] != true || response["retry_pending"] != true || response["stale"] != true {
		t.Fatalf("failed reset response omitted saved/pending state: %v", response)
	}
	cal, err := st.GetLatestCalibration(ctx, cam.ID)
	if err != nil || cal.Version != previousVersion+1 {
		t.Fatalf("calibration must be saved exactly once: previous=%d cal=%+v err=%v", previousVersion, cal, err)
	}
	if pending, err := st.GetSetting(ctx, "stream:calibration:pending:cam1"); err != nil || pending != strconv.Itoa(cal.Version) {
		t.Fatalf("saved calibration retry state missing: pending=%q err=%v", pending, err)
	}
	if stale, err := rdb.Get(ctx, "stream:calibration:stale:cam1").Result(); err != nil || stale != "1" {
		t.Fatalf("failed reset cleared stale marker: stale=%q err=%v", stale, err)
	}
}
