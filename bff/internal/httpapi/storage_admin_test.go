package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
)

func storageProxyRouter(base string, optional bool) http.Handler {
	cfg := config.Config{MediaInternalBase: base, MediaServiceToken: "test-media-service-secret", MediaSignSecret: "test-media-signing-secret", AuthOptional: optional}
	return NewRouter(cfg, nil, nil, auth.New("test", "test", "admin", "test", optional), nil, nil, nil, nil, nil, nil)
}

func TestStorageAdminRoutesRequireAuthentication(t *testing.T) {
	router := storageProxyRouter("http://127.0.0.1:1", false)
	for _, endpoint := range []struct{ method, path string }{
		{http.MethodGet, "/api/storage"},
		{http.MethodGet, "/api/storage/objects"},
		{http.MethodPost, "/api/storage/cleanup/preview"},
		{http.MethodPost, "/api/storage/cleanup"},
		{http.MethodGet, "/api/storage/retention/policy"},
		{http.MethodPost, "/api/storage/retention/policy"},
		{http.MethodPost, "/api/storage/retention/preview"},
		{http.MethodGet, "/api/storage/retention/jobs"},
		{http.MethodPost, "/api/storage/retention/jobs"},
		{http.MethodPost, "/api/storage/retention/jobs/06051492-219c-4099-a90f-d771c2f0de4b/resume"},
	} {
		reply := httptest.NewRecorder()
		router.ServeHTTP(reply, httptest.NewRequest(endpoint.method, endpoint.path, strings.NewReader(`{}`)))
		if reply.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s: %d", endpoint.method, endpoint.path, reply.Code)
		}
	}
}

func TestStorageAdminProxyUsesServerCredentialAndFiltersQueries(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/internal/storage/objects" || r.URL.RawQuery != "cursor=next%2Fpage&limit=25" {
			t.Errorf("unexpected upstream target: %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer test-media-service-secret" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Client-Secret") != "" {
			t.Error("proxy did not isolate browser and service credentials")
		}
		w.Header().Set("Set-Cookie", "must-not-reach-browser=true")
		_, _ = w.Write([]byte(`{"objects":[],"next_cursor":""}`))
	}))
	defer upstream.Close()
	request := httptest.NewRequest(http.MethodGet, "/api/storage/objects?cursor=next%2Fpage&limit=25&url=https://example.invalid&bucket=unrelated&path=/mi/creds", nil)
	request.Header.Set("Authorization", "Bearer browser-value")
	request.Header.Set("Cookie", "private-cookie=browser-value")
	request.Header.Set("X-Client-Secret", "browser-value")
	reply := httptest.NewRecorder()
	storageProxyRouter(upstream.URL+"/internal", true).ServeHTTP(reply, request)
	if reply.Code != http.StatusOK || reply.Header().Get("Cache-Control") != "no-store" || reply.Header().Get("Set-Cookie") != "" {
		t.Fatalf("proxy returned %d, headers %v", reply.Code, reply.Header())
	}
}

func TestStorageAdminProxyPreservesCleanupPayloadAndJSONStatus(t *testing.T) {
	for _, status := range []int{200, 400, 409, 503} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if r.Method != http.MethodPost || r.URL.Path != "/storage/cleanup" || r.URL.RawQuery != "" || string(body) != `{"preview_token":"test-preview","confirm":true}` {
				t.Error("cleanup payload or fixed upstream path changed")
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"deleted_count":2,"skipped_count":1}`))
		}))
		reply := httptest.NewRecorder()
		storageProxyRouter(upstream.URL, true).ServeHTTP(reply, httptest.NewRequest(http.MethodPost, "/api/storage/cleanup?bucket=unrelated", strings.NewReader(`{"preview_token":"test-preview","confirm":true}`)))
		upstream.Close()
		if reply.Code != status || reply.Body.String() != `{"deleted_count":2,"skipped_count":1}` {
			t.Fatalf("status/payload changed: %d %s", reply.Code, reply.Body.String())
		}
	}
}

func TestStorageAdminProxyPreservesDirectoryIncludingEmptyRoot(t *testing.T) {
	for _, directory := range []string{"", "images/events/2026/"} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			if !query.Has("directory") || query.Get("directory") != directory || query.Get("cursor") != "" || query.Get("bucket") != "" {
				t.Errorf("directory query changed: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"directories":[],"objects":[],"next_cursor":""}`))
		}))
		request := httptest.NewRequest(http.MethodGet, "/api/storage/objects?directory="+strings.ReplaceAll(directory, "/", "%2F")+"&limit=50&bucket=unrelated", nil)
		reply := httptest.NewRecorder()
		storageProxyRouter(upstream.URL, true).ServeHTTP(reply, request)
		upstream.Close()
		if reply.Code != http.StatusOK {
			t.Fatalf("directory proxy=%d %s", reply.Code, reply.Body)
		}
	}
}

func TestStorageAdminProxyRejectsInvalidBodiesBeforeForwarding(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer upstream.Close()
	for _, body := range []string{`invalid-json`, `{`, strings.Repeat("x", storageAdminRequestLimit+1)} {
		reply := httptest.NewRecorder()
		storageProxyRouter(upstream.URL, true).ServeHTTP(reply, httptest.NewRequest(http.MethodPost, "/api/storage/cleanup/preview", strings.NewReader(body)))
		if reply.Code != http.StatusBadRequest && reply.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("invalid body returned %d", reply.Code)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid request reached media service")
	}
}

func TestStorageAdminProxyRejectsRedirectsAndBadReplies(t *testing.T) {
	var redirected atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Add(1) }))
	defer destination.Close()
	for _, mode := range []string{"redirect", "text", "oversize", "unauthorized"} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch mode {
			case "redirect":
				http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
			case "text":
				_, _ = w.Write([]byte("private-upstream-detail"))
			case "oversize":
				_, _ = w.Write([]byte(`{"data":"` + strings.Repeat("x", storageAdminReplyLimit) + `"}`))
			case "unauthorized":
				http.Error(w, "private-upstream-detail", http.StatusUnauthorized)
			}
		}))
		reply := httptest.NewRecorder()
		storageProxyRouter(upstream.URL, true).ServeHTTP(reply, httptest.NewRequest(http.MethodGet, "/api/storage", nil))
		upstream.Close()
		if reply.Code != http.StatusBadGateway || strings.Contains(reply.Body.String(), "private-upstream-detail") {
			t.Fatalf("%s response was not rejected safely: %d", mode, reply.Code)
		}
	}
	if redirected.Load() != 0 {
		t.Fatal("service credential followed a redirect")
	}
}

func TestStorageAdminProxyRejectsInvalidConfigurationWithoutEcho(t *testing.T) {
	for _, base := range []string{"file:///tmp/media", "http://test-user:test-password@example.invalid", "://bad-host"} {
		reply := httptest.NewRecorder()
		storageProxyRouter(base, true).ServeHTTP(reply, httptest.NewRequest(http.MethodGet, "/api/storage", nil))
		if reply.Code != http.StatusBadGateway || strings.Contains(reply.Body.String(), base) {
			t.Fatal("invalid configuration was not rejected safely")
		}
	}
	cfg := config.Config{AuthOptional: true}
	router := NewRouter(cfg, nil, nil, auth.New("test", "test", "admin", "test", true), nil, nil, nil, nil, nil, nil)
	reply := httptest.NewRecorder()
	router.ServeHTTP(reply, httptest.NewRequest(http.MethodGet, "/api/storage", nil))
	if reply.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing service credential returned %d", reply.Code)
	}
}

func TestStorageAdminProxyDerivesServiceTokenWithoutSendingSigningSecret(t *testing.T) {
	cfg := config.Config{MediaSignSecret: "test-media-signing-secret", AuthOptional: true}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token := r.Header.Get("Authorization"); token != "Bearer "+cfg.MediaServiceTokenValue() || strings.Contains(token, cfg.MediaSignSecret) {
			t.Error("storage management sent a signing key instead of its service token")
		}
		_, _ = w.Write([]byte(`{"directories":[],"objects":[],"next_cursor":""}`))
	}))
	defer upstream.Close()
	cfg.MediaInternalBase = upstream.URL
	router := NewRouter(cfg, nil, nil, auth.New("test", "test", "admin", "test", true), nil, nil, nil, nil, nil, nil)
	reply := httptest.NewRecorder()
	router.ServeHTTP(reply, httptest.NewRequest(http.MethodGet, "/api/storage/objects?directory=", nil))
	if reply.Code != http.StatusOK {
		t.Fatalf("derived service token proxy=%d %s", reply.Code, reply.Body)
	}
}

func TestRetentionProxyForwardsOnlyManagedJobPaths(t *testing.T) {
	const jobID = "06051492-219c-4099-a90f-d771c2f0de4b"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer test-media-service-secret" {
			t.Errorf("unexpected cleanup proxy request: %s", r.URL)
		}
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/storage/retention/policy":
			if r.Method != http.MethodPost || string(body) != `{"enabled":true,"retain_hours":3}` {
				t.Errorf("policy payload %q", body)
			}
		case "/storage/retention/preview":
			if r.Method != http.MethodPost || string(body) != `{"retain_hours":3}` {
				t.Errorf("preview payload %q", body)
			}
		case "/storage/retention/jobs/" + jobID + "/resume":
			if r.Method != http.MethodPost || string(body) != `{"confirm":true}` {
				t.Errorf("resume payload %q", body)
			}
		case "/storage/retention/jobs/" + jobID:
			if r.Method != http.MethodGet {
				t.Errorf("job method %s", r.Method)
			}
		default:
			t.Errorf("unknown target %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"before_ms":1796500000000}`))
	}))
	defer upstream.Close()
	router := storageProxyRouter(upstream.URL, true)
	for _, call := range []struct{ method, path, body string }{
		{http.MethodPost, "/policy", `{"enabled":true,"retain_hours":3}`},
		{http.MethodPost, "/preview", `{"retain_hours":3}`},
		{http.MethodPost, "/jobs/" + jobID + "/resume", `{"confirm":true}`},
		{http.MethodGet, "/jobs/" + jobID, ""},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(call.method, "/api/storage/retention"+call.path+"?bucket=unrelated", strings.NewReader(call.body)))
		if w.Code != http.StatusOK || w.Body.String() != `{"before_ms":1796500000000}` {
			t.Fatalf("proxy returned %d: %s", w.Code, w.Body)
		}
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/storage/retention/jobs/invalid-id", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("invalid job ID returned %d", w.Code)
	}
}
