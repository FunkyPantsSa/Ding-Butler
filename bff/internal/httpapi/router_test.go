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
	"time"

	analyzerv1 "github.com/ding-butler/mi-butler/api/gen/go/analyzer/v1"
	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/events"
	"github.com/ding-butler/mi-butler/bff/internal/miniredis"
	"github.com/ding-butler/mi-butler/bff/internal/report"
	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/internal/stream"
	"github.com/redis/go-redis/v9"
)

func setupTestRouter(t *testing.T) (http.Handler, *events.Consumer, *store.Store, *redis.Client, func()) {
	return setupTestRouterWithAnalyzer(t, nil)
}

func setupTestRouterWithAnalyzer(t *testing.T, analyzer analyzerv1.AnalyzerServiceClient) (http.Handler, *events.Consumer, *store.Store, *redis.Client, func()) {
	t.Helper()
	mini, err := miniredis.Start("127.0.0.1:0")
	if err != nil {
		t.Fatalf("miniredis start: %v", err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: mini.Addr()})

	mig, err := os.ReadFile("../../migrations/001_init.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	st, err := store.Open(":memory:", string(mig))
	if err != nil {
		t.Fatalf("store open: %v", err)
	}

	cfg := config.Load()
	cfg.AuthOptional = true
	authMgr := auth.New("sec", "live", "admin", "mibutler", true)
	sseHub := events.NewSSEHub()
	eng := rules.NewDefaultEngine(rdb, st)
	cons := events.NewConsumer(st, rdb, eng, nil, sseHub)
	mgr := stream.NewManager(st, rdb, nil, analyzer)
	if analyzer != nil {
		camera, err := st.GetStream(context.Background(), "cam1")
		if err != nil {
			t.Fatal(err)
		}
		if err := mgr.StartStream(context.Background(), *camera); err != nil {
			t.Fatal(err)
		}
	}
	rep := report.NewGenerator(st, rdb)

	h := NewRouter(cfg, st, rdb, authMgr, mgr, cons, sseHub, rep, nil, nil)
	cleanup := func() {
		_ = st.Close()
		_ = rdb.Close()
		_ = mini.Close()
	}
	return h, cons, st, rdb, cleanup
}

// simulatedDetection builds a detection payload whose session matches the
// currently active analyzer session. The router bootstrap opens the session
// asynchronously, so wait (bounded) for the session key before sending.
func simulatedDetection(t *testing.T, rdb *redis.Client, kind string, calVersion int) string {
	t.Helper()
	raw, err := events.BuildSimulatedDetectionJSON("cam1", kind, calVersion)
	if err != nil {
		t.Fatal(err)
	}
	active := "sim_sess"
	for i := 0; i < 100; i++ {
		if v, err := rdb.Get(context.Background(), "stream:session:cam1").Result(); err == nil && v != "" {
			active = v
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	return strings.Replace(raw, `"session_id":"sim_sess"`, `"session_id":"`+active+`"`, 1)
}

func TestEndToEndRulesCalibrationAndReport(t *testing.T) {
	h, cons, _, rdb, cleanup := setupTestRouterWithAnalyzer(t, &calibrationHTTPAnalyzer{})
	defer cleanup()

	// 1. Default seeded stream exists
	req := httptest.NewRequest(http.MethodGet, "/api/streams", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/streams = %d", rec.Code)
	}

	// 2. Update calibration to v2 -> stale calibration filter check
	calBody := `{"preset_id":1,"resolution_w":640,"resolution_h":360,"polygons":{"danger_zones":[{"name":"gate","points":[[0,0],[1,0],[1,1],[0,1]]}]}}`
	req = httptest.NewRequest(http.MethodPut, "/api/streams/cam1/calibration", bytes.NewBufferString(calBody))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT calibration = %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Stale calibration_version=1 detection must be filtered
	staleJSON := simulatedDetection(t, rdb, "fall", 1)
	if err := cons.HandleRawDetection(context.Background(), staleJSON); err != nil {
		t.Fatalf("handle stale detection: %v", err)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/events", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var evResp struct {
		Events []store.BusinessEvent `json:"events"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &evResp)
	if len(evResp.Events) != 0 {
		t.Fatalf("expected stale event filtered, got %d", len(evResp.Events))
	}

	// 4. Current calibration_version=2 fall event creates business event
	freshJSON := simulatedDetection(t, rdb, "fall", 2)
	if err := cons.HandleRawDetection(context.Background(), freshJSON); err != nil {
		t.Fatalf("handle fresh detection: %v", err)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/events", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	_ = json.Unmarshal(rec.Body.Bytes(), &evResp)
	if len(evResp.Events) != 1 || evResp.Events[0].EventType != "fall" {
		t.Fatalf("expected 1 fall business event, got %+v", evResp.Events)
	}

	// 5. Daily report aggregates the business event
	req = httptest.NewRequest(http.MethodGet, "/api/reports/daily", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/reports/daily = %d", rec.Code)
	}
	var rep report.DailyReport
	_ = json.Unmarshal(rec.Body.Bytes(), &rep)
	if rep.TotalEvents != 1 {
		t.Fatalf("expected report TotalEvents=1, got %d", rep.TotalEvents)
	}
}

func TestFalsePositiveLearningAndIllnessFusion(t *testing.T) {
	h, cons, st, rdb, cleanup := setupTestRouter(t)
	defer cleanup()
	ctx := context.Background()

	// Record 3 false positives for "fall" in cell c2_2 (center of x=0.4,y=0.45,w=0.2,h=0.25 => cx=0.5, cy=0.575 => c3_2)
	cell := rules.CellOf(&rules.BBox{X: 0.4, Y: 0.45, W: 0.2, H: 0.25})
	for i := 0; i < 3; i++ {
		if err := st.RecordFalsePositive(ctx, "cam1", "fall", cell, "be_old"); err != nil {
			t.Fatalf("record fp: %v", err)
		}
	}
	_ = rdb.Del(ctx, "rules:cooldown:fall:cam1").Err()
	raw := simulatedDetection(t, rdb, "fall", 1)
	if err := cons.HandleRawDetection(ctx, raw); err != nil {
		t.Fatalf("handle detection: %v", err)
	}
	evs, _ := st.ListBusinessEvents(ctx, "cam1", "fall", 0, 0, 10)
	if len(evs) != 1 || evs[0].Severity != "medium" {
		t.Fatalf("expected severity downgraded from high to medium, got %+v", evs)
	}

	// Outbox list & retry endpoint
	req := httptest.NewRequest(http.MethodGet, "/api/outbox", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/outbox = %d", rec.Code)
	}
}

func TestPresetsAndBatchImportExport(t *testing.T) {
	h, _, _, _, cleanup := setupTestRouter(t)
	defer cleanup()

	// Create preset
	req := httptest.NewRequest(http.MethodPut, "/api/streams/cam1/presets", bytes.NewBufferString(`{"preset_id":1,"name":"客厅全景"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT presets = %d: %s", rec.Code, rec.Body.String())
	}

	// Export streams + presets
	req = httptest.NewRequest(http.MethodGet, "/api/streams/export", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET export = %d", rec.Code)
	}

	// Batch import new camera with preset
	impBody := `{"streams":[{"id":"cam_imp","name":"导入摄像头","internal_rtsp_url":"mock://cam_imp","mode":"home","presets":[{"preset_id":2,"name":"门口"}]}]}`
	req = httptest.NewRequest(http.MethodPost, "/api/streams/import", bytes.NewBufferString(impBody))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST import = %d: %s", rec.Code, rec.Body.String())
	}

	// Verify LAN Host header dynamically rewrites media URLs
	req = httptest.NewRequest(http.MethodGet, "/api/streams/cam1/live-token", nil)
	req.Host = "192.0.2.88:8080"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var tokResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &tokResp)
	if mp4, _ := tokResp["mp4_url"].(string); !strings.HasPrefix(mp4, "http://192.0.2.88:8091/") {
		t.Fatalf("expected LAN rewritten mp4_url, got %v", tokResp["mp4_url"])
	}
}
