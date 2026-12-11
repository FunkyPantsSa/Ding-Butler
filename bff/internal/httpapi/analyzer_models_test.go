package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	analyzerv1 "github.com/ding-butler/mi-butler/api/gen/go/analyzer/v1"
	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/miniredis"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/internal/stream"
	"github.com/ding-butler/mi-butler/bff/migrations"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

func modelProxyRouter(base string, optional bool) http.Handler {
	cfg := config.Config{AnalyzerHTTP: base, AuthOptional: optional}
	return NewRouter(cfg, nil, nil, auth.New("test", "test", "admin", "test", optional), nil, nil, nil, nil, nil, nil)
}

func TestAnalyzerModelRoutesRequireAuthentication(t *testing.T) {
	h := modelProxyRouter("http://127.0.0.1:1", false)
	for _, endpoint := range []struct{ method, path string }{
		{http.MethodGet, "/api/analyzer/models"},
		{http.MethodPost, "/api/analyzer/models/downloads"},
		{http.MethodPost, "/api/analyzer/models/devices"},
		{http.MethodPost, "/api/analyzer/models/reload"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(endpoint.method, endpoint.path, strings.NewReader(`{}`)))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s returned %d, want unauthorized", endpoint.path, rec.Code)
		}
	}
}

func TestAnalyzerModelProxySuppliesServerToken(t *testing.T) {
	for _, tc := range []struct {
		name, explicit, session, want string
	}{
		{"explicit overrides derivation", "dedicated-model-token", "model-session-secret-for-known-test", "dedicated-model-token"},
		{"session HMAC known vector", "", "model-session-secret-for-known-test", "0c1985616e9145772e21e65962596c657ad2aa45a202668812b264218df4b7f6"}, // gitleaks:allow -- deterministic HMAC test vector, not a credential
		{"missing credentials do not forward browser token", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if got := r.Header.Get("X-Analyzer-Model-Token"); got != tc.want {
						t.Errorf("upstream token differs from configured/derived token for %s", method)
					}
					if tc.want == "" && len(r.Header.Values("X-Analyzer-Model-Token")) != 0 {
						t.Error("empty credentials should omit internal token header")
					}
					_, _ = w.Write([]byte(`{"ok":true}`))
				}))
				cfg := config.Config{AnalyzerHTTP: upstream.URL, AnalyzerModelToken: tc.explicit, SessionSecret: tc.session, AuthOptional: true}
				h := NewRouter(cfg, nil, nil, auth.New("test", "test", "admin", "test", true), nil, nil, nil, nil, nil, nil)
				path := "/api/analyzer/models"
				if method == http.MethodPost {
					path += "/downloads"
				}
				req := httptest.NewRequest(method, path, strings.NewReader(`{"profile":"auto","model_ids":["pose"]}`))
				req.Header.Set("X-Analyzer-Model-Token", "browser-cannot-override-this")
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				upstream.Close()
				if rec.Code != http.StatusOK {
					t.Fatalf("proxy = %d: %s", rec.Code, rec.Body.String())
				}
			}
		})
	}
}

func TestAnalyzerModelProxyPreservesJSONAndStatusWithoutCredentials(t *testing.T) {
	for _, status := range []int{200, 202, 400, 409, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/models/downloads" || r.Method != http.MethodPost || r.URL.RawQuery != "" {
					t.Errorf("unexpected upstream target: %s %s", r.Method, r.URL)
				}
				if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
					t.Error("browser credentials forwarded to analyzer")
				}
				raw, _ := io.ReadAll(r.Body)
				if string(raw) != `{"profile":"auto","model_ids":["pose"]}` {
					t.Errorf("request altered: %s", raw)
				}
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"message":"模型下载","status":42}`))
			}))
			defer upstream.Close()
			req := httptest.NewRequest(http.MethodPost, "/api/analyzer/models/downloads?url=https://example.invalid", strings.NewReader(`{"profile":"auto","model_ids":["pose"]}`))
			req.Header.Set("Cookie", "private-cookie=secret")
			req.Header.Set("Authorization", "Bearer secret")
			rec := httptest.NewRecorder()
			modelProxyRouter(upstream.URL, true).ServeHTTP(rec, req)
			if rec.Code != status || rec.Body.String() != `{"message":"模型下载","status":42}` {
				t.Fatalf("proxy = %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestAnalyzerModelProxyFiltersQueryAndRejectsBadResponses(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" || r.URL.RawQuery != "profile=macos" {
			t.Errorf("unexpected list target: %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"models":[],"jobs":[]}`))
	}))
	defer upstream.Close()
	rec := httptest.NewRecorder()
	modelProxyRouter(upstream.URL, true).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/analyzer/models?profile=macos&path=/healthz&url=elsewhere", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list proxy = %d: %s", rec.Code, rec.Body.String())
	}
	for _, body := range []string{`not-json`, strings.Repeat("x", analyzerModelRequestLimit+1)} {
		rec = httptest.NewRecorder()
		modelProxyRouter(upstream.URL, true).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/analyzer/models/downloads", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("invalid request = %d", rec.Code)
		}
	}
	unavailable := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	unavailable.Close()
	rec = httptest.NewRecorder()
	modelProxyRouter(unavailable.URL, true).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/analyzer/models", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("unavailable upstream = %d", rec.Code)
	}
}

func TestAnalyzerModelProxyDoesNotFollowRedirects(t *testing.T) {
	visited := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { visited = true }))
	defer target.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer upstream.Close()
	rec := httptest.NewRecorder()
	modelProxyRouter(upstream.URL, true).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/analyzer/models", nil))
	if visited || rec.Code != http.StatusBadGateway {
		t.Fatalf("redirect followed=%v status=%d", visited, rec.Code)
	}
}

type modelReloadAnalyzer struct {
	analyzerv1.AnalyzerServiceClient
	opened []string
	fail   string
}

func (m *modelReloadAnalyzer) OpenSession(_ context.Context, req *analyzerv1.OpenSessionRequest, _ ...grpc.CallOption) (*analyzerv1.SessionAck, error) {
	m.opened = append(m.opened, req.StreamId)
	if req.StreamId == m.fail {
		return nil, errors.New("test reload failure")
	}
	return &analyzerv1.SessionAck{}, nil
}

func (m *modelReloadAnalyzer) Heartbeat(_ context.Context, req *analyzerv1.HeartbeatRequest, _ ...grpc.CallOption) (*analyzerv1.HeartbeatAck, error) {
	return &analyzerv1.HeartbeatAck{SessionId: req.SessionId, Status: "running"}, nil
}

type modelReloadMedia struct {
	mediav1.MediaServiceClient
	ensured int
}

func (m *modelReloadMedia) EnsureStream(_ context.Context, req *mediav1.EnsureStreamRequest, _ ...grpc.CallOption) (*mediav1.StreamInfo, error) {
	m.ensured++
	return &mediav1.StreamInfo{InternalRtspUrl: "mock://" + req.StreamId}, nil
}

func TestModelReloadOnlyTouchesActiveAnalysisAndReportsFailures(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mini, err := miniredis.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer mini.Close()
	rdb := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	defer rdb.Close()
	a, media := &modelReloadAnalyzer{}, &modelReloadMedia{}
	mgr := stream.NewManager(s, rdb, media, a)
	for _, id := range []string{"cam1", "disabled", "stopped", "inactive", "failing"} {
		st := store.Stream{ID: id, Name: id, Enabled: id != "disabled", InternalRTSPURL: "mock://" + id}
		if err := s.UpsertStream(ctx, st); err != nil {
			t.Fatal(err)
		}
		if id != "inactive" {
			if err := mgr.StartAnalysis(ctx, st); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := rdb.Set(ctx, "stream:analysis:off:stopped", "1", 0).Err(); err != nil {
		t.Fatal(err)
	}
	a.opened = nil
	a.fail = "failing"
	beforeMedia := media.ensured
	h := NewRouter(config.Config{AuthOptional: true}, s, rdb, auth.New("test", "test", "admin", "test", true), mgr, nil, nil, nil, media, a)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/analyzer/models/reload", nil))
	var got struct {
		OK       bool `json:"ok"`
		Reloaded int  `json:"reloaded"`
		Failed   []struct {
			StreamID string `json:"stream_id"`
			Error    string `json:"error"`
		} `json:"failed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || got.OK || got.Reloaded != 1 || len(got.Failed) != 1 || got.Failed[0].StreamID != "failing" || got.Failed[0].Error == "" {
		t.Fatalf("reload = %d %s", rec.Code, rec.Body.String())
	}
	if len(a.opened) != 2 || media.ensured != beforeMedia || !mgr.IsAnalysisOff(ctx, "stopped") {
		t.Fatalf("reload touched unrelated streams/media: analyzer=%v media=%d->%d", a.opened, beforeMedia, media.ensured)
	}
	if !mgr.AnalysisActive(ctx, "cam1") {
		t.Fatal("reloaded analysis lost its lease")
	}
	lease, _ := rdb.TTL(ctx, "stream:lease:cam1").Result()
	if lease <= 0 || lease > 30*time.Second {
		t.Fatalf("invalid renewed lease: %s", lease)
	}
}
