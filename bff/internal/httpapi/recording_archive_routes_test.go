package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRecordingArchiveAndStatusRoutesAuthenticateAndConstrainForwarding(t *testing.T) {
	for _, endpoint := range []struct {
		method, path, body string
	}{{http.MethodGet, "/recordings/storage", ""}, {http.MethodPost, "/recordings/storage/cache", `{"local_cache_minutes":30}`}, {http.MethodGet, "/recordings/processing", ""}, {http.MethodPost, "/recordings/processing", `{"segment_seconds":60,"video_mode":"original"}`}, {http.MethodPost, "/recordings/archive", `{}`}, {http.MethodPost, "/recordings/exports", `{"stream_id":"cam1","start_wall_ms":1,"end_wall_ms":2}`}} {
		t.Run(endpoint.path, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, _ := io.ReadAll(r.Body)
				if r.Method != endpoint.method || r.URL.Path != "/internal"+endpoint.path || r.URL.RawQuery != "" || string(body) != endpoint.body {
					t.Errorf("unexpected target or body: %s %s %q", r.Method, r.URL, body)
				}
				if r.Header.Get("Authorization") != "Bearer test-media-service-secret" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Client-Secret") != "" {
					t.Error("browser credentials crossed the recording management proxy")
				}
				w.Header().Set("Set-Cookie", "must-not-cross-proxy=true")
				_, _ = w.Write([]byte(`{"storage_mode":"s3","uploaded_count":1}`))
			}))
			defer upstream.Close()
			unauthorized := httptest.NewRecorder()
			storageProxyRouter(upstream.URL, false).ServeHTTP(unauthorized, httptest.NewRequest(endpoint.method, "/api"+endpoint.path, strings.NewReader(endpoint.body)))
			if unauthorized.Code != http.StatusUnauthorized || calls.Load() != 0 {
				t.Fatalf("unauthenticated route=%d forwarded=%d", unauthorized.Code, calls.Load())
			}
			req := httptest.NewRequest(endpoint.method, "/api"+endpoint.path+"?url=https://unrelated.invalid&bucket=unrelated&path=/mi/creds", strings.NewReader(endpoint.body))
			req.Header.Set("Authorization", "Bearer browser-secret")
			req.Header.Set("Cookie", "private-browser-cookie=true")
			req.Header.Set("X-Client-Secret", "private-browser-header")
			reply := httptest.NewRecorder()
			storageProxyRouter(upstream.URL+"/internal", true).ServeHTTP(reply, req)
			if reply.Code != http.StatusOK || calls.Load() != 1 || reply.Header().Get("Cache-Control") != "no-store" || reply.Header().Get("Set-Cookie") != "" {
				t.Fatalf("proxy=%d forwarded=%d headers=%v", reply.Code, calls.Load(), reply.Header())
			}
		})
	}
}

func TestRecordingArchiveProxyPreservesValidationConflictAndFailureStatuses(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusBadRequest, http.StatusConflict, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"recording archive unavailable"}`))
			}))
			defer upstream.Close()
			reply := httptest.NewRecorder()
			storageProxyRouter(upstream.URL, true).ServeHTTP(reply, httptest.NewRequest(http.MethodPost, "/api/recordings/archive", strings.NewReader(`{}`)))
			if reply.Code != status || reply.Body.String() != `{"error":"recording archive unavailable"}` {
				t.Fatalf("recording status/payload changed: %d %s", reply.Code, reply.Body.String())
			}
		})
	}
}

func TestRecordingArchiveProxyRejectsWrongMethodsAndMalformedBodiesBeforeForwarding(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer upstream.Close()
	router := storageProxyRouter(upstream.URL, true)
	for _, request := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/recordings/storage", `{}`},
		{http.MethodGet, "/api/recordings/archive", ""},
		{http.MethodDelete, "/api/recordings/archive", `{}`},
	} {
		reply := httptest.NewRecorder()
		router.ServeHTTP(reply, httptest.NewRequest(request.method, request.path, strings.NewReader(request.body)))
		if reply.Code != http.StatusMethodNotAllowed {
			t.Fatalf("wrong method %s %s=%d", request.method, request.path, reply.Code)
		}
	}
	for _, body := range []string{"", `{`, `{} {}`, strings.Repeat("x", storageAdminRequestLimit+1)} {
		reply := httptest.NewRecorder()
		router.ServeHTTP(reply, httptest.NewRequest(http.MethodPost, "/api/recordings/archive", strings.NewReader(body)))
		if reply.Code != http.StatusBadRequest && reply.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("invalid body=%d %s", reply.Code, reply.Body.String())
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid request reached media service %d times", calls.Load())
	}
}
