package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRecordingCleanupJobProxyAuthenticatesAndUsesOnlyFixedPaths(t *testing.T) {
	const id = "12345678-1234-4234-8234-123456789abc"
	for _, endpoint := range []struct {
		method, path, body, forwarded string
		status                        int
	}{
		{http.MethodPost, "/recordings/cleanup/jobs", `{"preview_token":"test-preview-token","confirm":true}`, `{"preview_token":"test-preview-token","confirm":true}`, http.StatusAccepted},
		{http.MethodGet, "/recordings/cleanup/jobs", "", "", http.StatusOK},
		{http.MethodGet, "/recordings/cleanup/jobs/" + id, "", "", http.StatusOK},
		{http.MethodPost, "/recordings/cleanup/jobs/" + id + "/cancel", "", `{}`, http.StatusOK},
		{http.MethodPost, "/recordings/cleanup/jobs/" + id + "/cancel", " \n\t", `{}`, http.StatusOK},
		{http.MethodPost, "/recordings/cleanup/jobs/" + id + "/cancel", `{}`, `{}`, http.StatusOK},
	} {
		t.Run(endpoint.method+endpoint.path+endpoint.body, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, _ := io.ReadAll(r.Body)
				if r.Method != endpoint.method || r.URL.Path != "/internal"+endpoint.path || r.URL.RawQuery != "" || string(body) != endpoint.forwarded {
					t.Errorf("unexpected upstream request: %s %s %s", r.Method, r.URL, body)
				}
				if r.Header.Get("Authorization") != "Bearer test-media-service-secret" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Client-Secret") != "" {
					t.Error("browser credentials were not isolated from the media service")
				}
				w.Header().Set("Set-Cookie", "private-cookie=must-not-forward")
				w.WriteHeader(endpoint.status)
				_, _ = w.Write([]byte(`{"id":"` + id + `","state":"running"}`))
			}))
			defer upstream.Close()
			w := httptest.NewRecorder()
			storageProxyRouter(upstream.URL+"/internal", false).ServeHTTP(w, httptest.NewRequest(endpoint.method, "/api"+endpoint.path, strings.NewReader(endpoint.body)))
			if w.Code != http.StatusUnauthorized || calls.Load() != 0 {
				t.Fatalf("unauthenticated route reached media: %d calls=%d", w.Code, calls.Load())
			}
			r := httptest.NewRequest(endpoint.method, "/api"+endpoint.path+"?path=/mi/creds&url=https://example.invalid&arbitrary=1", strings.NewReader(endpoint.body))
			r.Header.Set("Authorization", "Bearer browser-secret")
			r.Header.Set("Cookie", "private-cookie=browser-secret")
			r.Header.Set("X-Client-Secret", "browser-secret")
			w = httptest.NewRecorder()
			storageProxyRouter(upstream.URL+"/internal", true).ServeHTTP(w, r)
			if w.Code != endpoint.status || calls.Load() != 1 || w.Header().Get("Set-Cookie") != "" || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("proxy response=%d headers=%v calls=%d body=%s", w.Code, w.Header(), calls.Load(), w.Body)
			}
		})
	}
}

func TestRecordingCleanupJobProxyRejectsUnsafeIDsAndArbitraryEndpoints(t *testing.T) {
	const id = "12345678-1234-4234-8234-123456789abc"
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer upstream.Close()
	router := storageProxyRouter(upstream.URL, true)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, invalid := range []string{
			"not-a-job", strings.ToUpper(id), "urn:uuid:" + id, strings.ReplaceAll(id, "-", ""),
			"%31" + id[1:], id + "%2fextra", id + "%5cextra", id + "%3fpath=mi", "..", "",
		} {
			path := "/api/recordings/cleanup/jobs/" + invalid
			if method == http.MethodPost {
				path += "/cancel"
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(method, path, nil))
			if w.Code < 400 || w.Code >= 500 {
				t.Fatalf("unsafe job ID was not rejected: %s %s: %d", method, path, w.Code)
			}
		}
	}
	for _, path := range []string{"/api/recordings/cleanup/jobs/" + id + "/anything", "/api/recordings/cleanup/jobs/" + id + "/cancel/arbitrary"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("arbitrary job endpoint accepted: %s: %d", path, w.Code)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("unsafe ID/path reached media %d times", calls.Load())
	}
}

func TestRecordingCleanupJobProxyPreservesConfirmationErrorsAndStatuses(t *testing.T) {
	for _, status := range []int{http.StatusAccepted, http.StatusBadRequest, http.StatusConflict, http.StatusNotFound, http.StatusServiceUnavailable} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if r.URL.Path != "/recordings/cleanup/jobs" || r.URL.RawQuery != "" || string(body) != `{"preview_token":"test-preview-token","confirm":false}` {
				t.Errorf("confirmation or fixed path changed: %s %s", r.URL, body)
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"confirmation required"}`))
		}))
		w := httptest.NewRecorder()
		storageProxyRouter(upstream.URL, true).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/recordings/cleanup/jobs?path=anything", strings.NewReader(`{"preview_token":"test-preview-token","confirm":false}`)))
		upstream.Close()
		if w.Code != status || w.Body.String() != `{"error":"confirmation required"}` {
			t.Fatalf("status/body changed: want=%d got=%d body=%s", status, w.Code, w.Body)
		}
	}
}
