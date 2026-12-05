package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/config"
)

func TestRequestSecurityBlocksCrossOriginMutations(t *testing.T) {
	for _, tc := range []struct {
		name, origin, referer, site string
		secure                      bool
		want                        int
	}{
		{"same origin", "http://console.test:8080", "", "same-origin", false, 204},
		{"cross origin", "https://evil.test", "", "cross-site", false, 403},
		{"same site different port", "http://console.test:9999", "", "same-site", false, 403},
		{"null origin", "null", "", "", false, 403},
		{"referer fallback", "", "http://console.test:8080/settings", "", false, 204},
		{"cross referer", "", "http://evil.test/settings", "", false, 403},
		{"fetch metadata fallback", "", "", "cross-site", false, 403},
		{"CLI without browser headers", "", "", "", false, 204},
		{"HTTPS proxy configured", "https://console.test:8080", "", "same-origin", true, 204},
		{"HTTP origin to HTTPS console", "http://console.test:8080", "", "same-site", true, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &Handler{cfg: config.Config{CookieSecure: tc.secure}}
			r := httptest.NewRequest(http.MethodPost, "http://console.test:8080/api/auth/logout", nil)
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Referer", tc.referer)
			r.Header.Set("Sec-Fetch-Site", tc.site)
			w := httptest.NewRecorder()
			h.requestSecurity(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })).ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status=%d, expected=%d", w.Code, tc.want)
			}
			if w.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatal("unexpected credentialed CORS permission")
			}
		})
	}
}

func TestLoginRateLimitAndSocketPeerIsolation(t *testing.T) {
	h := &Handler{}
	r := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{}`))
	r.RemoteAddr = "127.0.0.1:1234"
	for i := 0; i < 10; i++ {
		if !h.allowLogin(httptest.NewRecorder(), r) {
			t.Fatal("limit fired early")
		}
	}
	r.Header.Set("X-Forwarded-For", "203.0.113.99")
	w := httptest.NewRecorder()
	if h.allowLogin(w, r) || w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatal("forged forwarded IP bypassed login limit")
	}
	r.RemoteAddr = "127.0.0.2:1234"
	if !h.allowLogin(httptest.NewRecorder(), r) {
		t.Fatal("independent client was rate limited")
	}
	r.RemoteAddr = "127.0.0.1:1234"
	h.loginSucceeded(r)
	if !h.allowLogin(httptest.NewRecorder(), r) {
		t.Fatal("successful login did not clear failures")
	}
}
