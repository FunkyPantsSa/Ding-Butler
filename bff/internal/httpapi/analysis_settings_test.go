package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	analyzerv1 "github.com/ding-butler/mi-butler/api/gen/go/analyzer/v1"
	commonv1 "github.com/ding-butler/mi-butler/api/gen/go/common/v1"
	"github.com/ding-butler/mi-butler/bff/internal/stream"
	"github.com/go-chi/chi/v5"
	"google.golang.org/grpc"
)

type analysisSettingsAnalyzer struct {
	analyzerv1.AnalyzerServiceClient
	opened int
}

func (a *analysisSettingsAnalyzer) OpenSession(context.Context, *analyzerv1.OpenSessionRequest, ...grpc.CallOption) (*analyzerv1.SessionAck, error) {
	a.opened++
	return &analyzerv1.SessionAck{}, nil
}

func (a *analysisSettingsAnalyzer) CloseSession(context.Context, *analyzerv1.CloseSessionRequest, ...grpc.CallOption) (*commonv1.Empty, error) {
	return &commonv1.Empty{}, nil
}

func (a *analysisSettingsAnalyzer) Heartbeat(_ context.Context, req *analyzerv1.HeartbeatRequest, _ ...grpc.CallOption) (*analyzerv1.HeartbeatAck, error) {
	return &analyzerv1.HeartbeatAck{SessionId: req.SessionId, Status: "running"}, nil
}

func TestAnalysisSettingsReloadOnlyWhenAnalysisWasActive(t *testing.T) {
	_, _, st, rdb, cleanup := setupTestRouter(t)
	defer cleanup()
	ctx := context.Background()
	cam, err := st.GetStream(ctx, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	analyzer := &analysisSettingsAnalyzer{}
	mgr := stream.NewManager(st, rdb, nil, analyzer)
	if err := mgr.StartAnalysis(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	h := &Handler{st: st, streamMgr: mgr}
	router := chi.NewRouter()
	router.Post("/streams/{id}/analysis-settings", h.handleAnalysisSettings)
	request := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/streams/cam1/analysis-settings", strings.NewReader(body)))
		return w
	}
	w := request(`{"analysis_resolution":"720p","analysis_fps":11}`)
	if w.Code != http.StatusOK || analyzer.opened != 2 || !strings.Contains(w.Body.String(), `"analysis_active":true`) {
		t.Fatalf("active settings response=%d %s, analyzer opens=%d", w.Code, w.Body, analyzer.opened)
	}
	updated, _ := st.GetStream(ctx, cam.ID)
	if updated.AnalysisResolution != "720p" || updated.AnalysisFPS != 11 {
		t.Fatalf("settings not persisted: %+v", updated)
	}

	mgr.StopAnalysis(ctx, cam.ID)
	w = request(`{"analysis_fps":6}`)
	if w.Code != http.StatusOK || analyzer.opened != 2 || !strings.Contains(w.Body.String(), `"analysis_active":false`) || !mgr.IsAnalysisOff(ctx, cam.ID) {
		t.Fatalf("stopped analysis was restarted: status=%d body=%s opens=%d", w.Code, w.Body, analyzer.opened)
	}
	updated, _ = st.GetStream(ctx, cam.ID)
	if updated.AnalysisResolution != "720p" || updated.AnalysisFPS != 6 {
		t.Fatalf("stopped settings not persisted: %+v", updated)
	}
	if w := request(`{"analysis_resolution":"4k"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid resolution accepted: %d %s", w.Code, w.Body)
	}
}
