package httpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
	"github.com/ding-butler/mi-butler/media/internal/miaccount"
)

func TestPresetProbeManagementAuthenticationAndMethods(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := NewWithContext(ctx, config.Config{ServiceToken: "test-preset-service-token"}, nil, nil, nil, nil, nil)
	for _, tc := range []struct {
		method, token string
		want          int
	}{
		{http.MethodPost, "", 401}, {http.MethodPost, "wrong", 401},
		{http.MethodGet, "test-preset-service-token", 405},
		{http.MethodPost, "test-preset-service-token", 503},
	} {
		r := httptest.NewRequest(tc.method, "/streams/preset-probe", strings.NewReader(`{"stream_id":"cam1","source_hash":"`+strings.Repeat("0", 64)+`"}`))
		if tc.token != "" {
			r.Header.Set("Authorization", "Bearer "+tc.token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("%s status=%d want=%d", tc.method, w.Code, tc.want)
		}
	}
}

func TestPresetProbeReadsRegisteredSourceWithoutChangingIt(t *testing.T) {
	dir := t.TempDir()
	bin, cfgPath := filepath.Join(dir, "go2rtc"), filepath.Join(dir, "go2rtc.yaml")
	if err := os.WriteFile(bin, []byte("test binary never executed"), 0o700); err != nil {
		t.Fatal(err)
	}
	rtc := go2rtc.NewManager(bin, "127.0.0.1:1", ":8554", ":8555", cfgPath, true)
	if _, err := rtc.UpsertStream("cam1", "xiaomi://test-private-user:cn@192.0.2.1?did=private-did&model=chuangmi.camera.029a02"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	streams := rtc.Streams()
	s := &Server{rtc: rtc, mi: miaccount.NewManager(filepath.Join(dir, "missing-creds.json"))}
	request := func(method, payload string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.handlePresetProbe(w, httptest.NewRequest(method, "/streams/preset-probe", strings.NewReader(payload)))
		return w
	}
	payloadFor := func(id string) string {
		source := ""
		for _, stream := range rtc.Streams() {
			if stream.StreamID == id {
				source = stream.Source
			}
		}
		hash := sha256.Sum256([]byte(source))
		raw, _ := json.Marshal(map[string]string{"stream_id": id, "source_hash": hex.EncodeToString(hash[:])})
		return string(raw)
	}
	for _, payload := range []string{`{}`, `null`, `{"stream_id":"../cam1"}`, `{"stream_id":"cam1","source":"http://evil.test"}`, `{"stream_id":"cam1"} {}`, strings.Repeat("x", 2048)} {
		if w := request("POST", payload); w.Code != 400 {
			t.Fatalf("accepted invalid request status=%d", w.Code)
		}
	}
	if w := request("POST", payloadFor("missing")); w.Code != 404 || !strings.Contains(w.Body.String(), `"code":"stream_not_registered"`) {
		t.Fatalf("missing source response=%d %s", w.Code, w.Body)
	}
	if w := request("POST", `{"stream_id":"cam1","source_hash":"`+strings.Repeat("0", 64)+`"}`); w.Code != 409 {
		t.Fatal("accepted stale source fingerprint")
	}
	w := request("POST", payloadFor("cam1"))
	var result miaccount.PresetProbeResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.StreamID != "cam1" || result.Status != "unknown" || result.Reason != "credentials_missing" || result.Capabilities.Goto != "unknown" {
		t.Fatalf("invalid unknown result: %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "private-") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("leaked source or cacheable response")
	}
	if w := request("POST", payloadFor("cam1")); w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatal("rapid duplicate probe was not rate limited")
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil || !bytes.Equal(before, after) || !reflect.DeepEqual(streams, rtc.Streams()) {
		t.Fatal("probe changed source configuration")
	}
	for _, tc := range []struct {
		id, source string
		want       int
	}{
		{"mock", "mock://camera", 409}, {"rtsp", "rtsp://192.0.2.1/live", 400},
	} {
		if _, err := rtc.UpsertStream(tc.id, tc.source); err != nil {
			t.Fatal(err)
		}
		if w := request("POST", payloadFor(tc.id)); w.Code != tc.want {
			t.Fatalf("%s status=%d", tc.id, w.Code)
		}
	}
}

func TestPresetProbeLimiterBoundsConcurrencyAndCooldown(t *testing.T) {
	var limiter presetProbeLimiter
	if !limiter.acquire("one") || limiter.acquire("one") || !limiter.acquire("two") || limiter.acquire("three") {
		t.Fatal("concurrency limit failed")
	}
	limiter.release("one")
	if limiter.acquire("one") {
		t.Fatal("cooldown was ignored")
	}
	limiter.mu.Lock()
	limiter.lastRun["one"] = time.Now().Add(-6 * time.Second)
	limiter.mu.Unlock()
	if !limiter.acquire("one") {
		t.Fatal("expired cooldown did not allow retry")
	}
	limiter.release("one")
	limiter.release("two")
}
