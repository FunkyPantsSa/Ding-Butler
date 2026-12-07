package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/stream"
)

func TestLiveDetectionsRequireBrowserAuthentication(t *testing.T) {
	recorder := httptest.NewRecorder()
	modelProxyRouter("http://127.0.0.1:1", false).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/streams/cam1/live-detections", nil))
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated live detections returned %d", recorder.Code)
	}
}

func TestAlertSnapshotRequiresBrowserAuthentication(t *testing.T) {
	recorder := httptest.NewRecorder()
	modelProxyRouter("http://127.0.0.1:1", false).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/events/event1/snapshot", nil))
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated alert snapshot returned %d", recorder.Code)
	}
}

func TestLivePreviewProxyReturnsOnlyTheMatchingFreshImage(t *testing.T) {
	var currentAge atomic.Int64
	currentAge.Store(20)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("image") != "1" || r.URL.Query().Get("after") != "session:1" || r.URL.Query().Has("url") {
			t.Errorf("unexpected preview query: %s", r.URL.RawQuery)
		}
		wall, age := int64(1000), currentAge.Load()
		_ = json.NewEncoder(w).Encode(liveDetectionFrame{
			StreamID: "cam1", SessionID: "session", AnalysisActive: true, WallTimeMS: &wall, FrameAgeMS: &age,
			FrameID: "session:2", JPEG: "AA==", ConfidenceThreshold: 0.5, Detections: []json.RawMessage{},
		})
	}))
	defer upstream.Close()
	_, _, st, rdb, cleanup := setupTestRouter(t)
	defer cleanup()
	cfg := config.Config{AnalyzerHTTP: upstream.URL, AuthOptional: true}
	router := NewRouter(cfg, st, rdb, auth.New("fixture", "fixture", "admin", "fixture", true), nil, nil, nil, nil, nil, nil)
	request := func() liveDetectionFrame {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/streams/cam1/live-detections?image=1&after=session%3A1&url=ignored", nil))
		var result liveDetectionFrame
		if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &result) != nil {
			t.Fatalf("live preview returned %d %s", recorder.Code, recorder.Body)
		}
		return result
	}
	if result := request(); result.FrameID != "session:2" || result.JPEG != "AA==" {
		t.Fatalf("image was detached from result: %+v", result)
	}
	currentAge.Store(3001)
	if result := request(); result.FrameID != "" || result.JPEG != "" {
		t.Fatal("stale image was forwarded")
	}
}

func TestLiveDetectionProxyPreservesModelFrameWithoutDependingOnLeaseOrHistory(t *testing.T) {
	wire, err := os.ReadFile("../../../analyzer/tests/fixtures/pet_detection_wire.json")
	if err != nil {
		t.Fatal(err)
	}
	var detection map[string]any
	if err := json.Unmarshal(wire, &detection); err != nil {
		t.Fatal(err)
	}
	wallTime, age := int64(1_000_000), int64(25)
	frame := liveDetectionFrame{StreamID: "cam1", SessionID: "live-session", AnalysisActive: true,
		WallTimeMS: &wallTime, FrameAgeMS: &age, FrameWidth: 2304, FrameHeight: 1296,
		ConfidenceThreshold: 0.55, Detections: []json.RawMessage{wire}}
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/internal/live-detections/cam1" || r.URL.RawQuery != "" {
			t.Errorf("unexpected upstream target: %s", r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer test-fixture-service-token" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Analyzer-Model-Token") != "" {
			t.Error("proxy did not isolate service and browser credentials")
		}
		_ = json.NewEncoder(w).Encode(frame)
	}))
	defer upstream.Close()
	_, _, st, rdb, cleanup := setupTestRouter(t)
	defer cleanup()
	cfg := config.Config{AnalyzerHTTP: upstream.URL + "/internal?ignore=this", AnalyzerServiceToken: "test-fixture-service-token", AuthOptional: true}
	mgr := stream.NewManager(st, rdb, nil, nil)
	router := NewRouter(cfg, st, rdb, auth.New("fixture", "fixture", "admin", "fixture", true), mgr, nil, nil, nil, nil, nil)
	request := func(id string) (int, liveDetectionFrame) {
		t.Helper()
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/streams/"+id+"/live-detections?url=https://example.invalid", nil)
		req.Header.Set("Authorization", "Bearer test-browser-secret")
		req.Header.Set("Cookie", "session=test-browser-secret")
		req.Header.Set("X-Analyzer-Model-Token", "test-browser-secret")
		router.ServeHTTP(recorder, req)
		var result liveDetectionFrame
		if recorder.Code == http.StatusOK {
			if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if recorder.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("live frame must not be cached")
			}
		}
		return recorder.Code, result
	}

	// No Redis lease and no database detection event exist. The live analyzer's
	// server-computed age controls freshness even with a different browser clock.
	status, result := request("cam1")
	if status != http.StatusOK || !result.AnalysisActive || len(result.Detections) != 1 || result.SessionID != "live-session" || result.ConfidenceThreshold != 0.55 {
		t.Fatalf("live frame was blocked by alert history/lease state: %d %+v", status, result)
	}
	var got map[string]any
	_ = json.Unmarshal(result.Detections[0], &got)
	if got["type"] != detection["type"] || got["confidence"] != detection["confidence"] {
		t.Fatal("actual analyzer wire detection was changed")
	}
	wantBox, _ := json.Marshal(detection["bbox"])
	gotBox, _ := json.Marshal(got["bbox"])
	if string(wantBox) != string(gotBox) {
		t.Fatalf("normalized bbox changed: %s != %s", gotBox, wantBox)
	}
	frame.Detections = []json.RawMessage{}
	if _, result = request("cam1"); len(result.Detections) != 0 {
		t.Fatal("empty current frame retained an old target")
	}
	frame.Detections = []json.RawMessage{wire}
	age = 3001
	if _, result = request("cam1"); len(result.Detections) != 0 {
		t.Fatal("stale frame retained targets")
	}
	age = 0
	if err := rdb.Set(context.Background(), "stream:analysis:off:cam1", "1", 0).Err(); err != nil {
		t.Fatal(err)
	}
	before := calls
	if status, result = request("cam1"); status != http.StatusOK || result.AnalysisActive || len(result.Detections) != 0 || calls != before {
		t.Fatal("explicitly stopped analysis should not read an old analyzer frame")
	}
	if status, _ = request("missing-camera"); status != http.StatusNotFound || calls != before {
		t.Fatal("missing stream should not reach analyzer")
	}
}

func TestLiveDetectionProxyRejectsUnavailableMalformedAndOtherCameraFrames(t *testing.T) {
	for _, response := range []string{
		`not-json`, `null`, strings.Repeat("x", (1<<20)+1),
		`{"stream_id":"other-camera","confidence_threshold":0.5,"detections":[]}`,
		`{"stream_id":"cam1","confidence_threshold":0.5,"detections":null}`,
		`{"stream_id":"cam1","session_id":"session","analysis_active":true,"frame_age_ms":-1,"confidence_threshold":0.5,"detections":[]}`,
	} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(response)) }))
		_, _, st, rdb, cleanup := setupTestRouter(t)
		cfg := config.Config{AnalyzerHTTP: upstream.URL, AuthOptional: true}
		router := NewRouter(cfg, st, rdb, auth.New("fixture", "fixture", "admin", "fixture", true), nil, nil, nil, nil, nil, nil)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/streams/cam1/live-detections", nil))
		upstream.Close()
		cleanup()
		if recorder.Code != http.StatusBadGateway {
			t.Fatalf("invalid analyzer frame accepted: %d", recorder.Code)
		}
	}
}
