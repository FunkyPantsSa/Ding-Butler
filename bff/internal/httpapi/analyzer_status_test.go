package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAnalyzerStatusRequiresAuthentication(t *testing.T) {
	h := modelProxyRouter("http://127.0.0.1:1", false)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/analyzer/status", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want unauthorized", rec.Code)
	}
}

func TestAnalyzerStatusProxyReturnsHealthJSONWithoutForwardingBrowserCredentials(t *testing.T) {
	const body = `{"status":"ok","service":"analyzer","instance_id":"worker-1","uptime_sec":123,"redis_ok":true,"degraded":false,"sessions":{"cam1":{"decode_fps":4.8,"inference_fps":4.7,"queue_depth":1,"frame_width":1280,"frame_height":720,"input_codec":"H264"}}}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/healthz" || r.URL.RawQuery != "" {
			t.Errorf("unexpected target: %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Analyzer-Model-Token") != "" {
			t.Error("browser credentials must not be forwarded to analyzer")
		}
		_, _ = w.Write([]byte(body))
	}))
	defer upstream.Close()
	req := httptest.NewRequest(http.MethodGet, "/api/analyzer/status?url=https://example.invalid", nil)
	req.Header.Set("Cookie", "session=browser-secret")
	req.Header.Set("Authorization", "Bearer browser-secret")
	req.Header.Set("X-Analyzer-Model-Token", "browser-secret")
	rec := httptest.NewRecorder()
	modelProxyRouter(upstream.URL, true).ServeHTTP(rec, req)
	var got, want map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("invalid proxy JSON: %v", err)
	}
	if err := json.Unmarshal([]byte(body), &want); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || got["service"] != want["service"] || got["sessions"] == nil {
		t.Fatalf("proxy = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("status response should not be cached")
	}
}

func TestAnalyzerStatusProxyRejectsInvalidHealthJSON(t *testing.T) {
	for _, response := range []string{"not-json", strings.Repeat("x", (1<<20)+1)} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(response))
		}))
		rec := httptest.NewRecorder()
		modelProxyRouter(upstream.URL, true).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/analyzer/status", nil))
		upstream.Close()
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("invalid upstream response returned %d", rec.Code)
		}
	}
}
