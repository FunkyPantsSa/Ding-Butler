package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRecordingCleanupRoutesAuthenticateAndForwardFixedMediaPath(t *testing.T) {
	for _, path := range []string{"/recordings/cleanup/preview", "/recordings/cleanup"} {
		t.Run(path, func(t *testing.T) {
			var called bool
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				body, _ := io.ReadAll(r.Body)
				if r.URL.Path != path || r.URL.RawQuery != "" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer test-media-service-secret" || string(body) != `{"retain_hours":1}` {
					t.Errorf("unexpected request: %s %s %s", r.Method, r.URL, body)
				}
				w.WriteHeader(http.StatusConflict)
				w.Write([]byte(`{"error":"preview expired"}`))
			}))
			defer upstream.Close()
			w := httptest.NewRecorder()
			storageProxyRouter(upstream.URL, false).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api"+path, strings.NewReader(`{"retain_hours":1}`)))
			if w.Code != http.StatusUnauthorized || called {
				t.Fatalf("unauthed=%d called=%v", w.Code, called)
			}
			w = httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api"+path+"?path=/mi/creds", strings.NewReader(`{"retain_hours":1}`))
			req.Header.Set("Authorization", "Bearer browser-secret")
			storageProxyRouter(upstream.URL, true).ServeHTTP(w, req)
			if w.Code != http.StatusConflict || !called || !strings.Contains(w.Body.String(), "preview expired") {
				t.Fatalf("proxy=%d %s called=%v", w.Code, w.Body, called)
			}
		})
	}
}
