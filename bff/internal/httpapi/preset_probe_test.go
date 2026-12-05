package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/go-chi/chi/v5"
)

func presetProbeFixture() map[string]any {
	return map[string]any{
		"stream_id": "cam1", "checked_at": time.Now().UTC(), "source": "xiaomi_miot",
		"status": "supported", "reason": "presets_found", "model": "chuangmi.camera.029a02",
		"message": "private-upstream-message", "warnings": []string{"private-upstream-warning"},
		"presets":      []map[string]string{{"token": strconv.Itoa(7), "name": "客厅全景"}},
		"capabilities": map[string]string{"list": "supported", "goto": "unknown", "set": "unknown", "remove": "unknown"},
		"credentials":  "private-upstream-credentials",
	}
}

func TestPresetProbeProxyIsReadOnlyAuthenticatedAndSanitized(t *testing.T) {
	_, _, st, rdb, cleanup := setupTestRouter(t)
	defer cleanup()
	ctx := context.Background()
	cam, _ := st.GetStream(ctx, "cam1")
	cam.InternalRTSPURL, cam.Enabled = "xiaomi://test-private-user:cn@192.0.2.1?did=private-did&model=chuangmi.camera.029a02", true
	if err := st.UpsertStream(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	before, _ := st.GetStream(ctx, "cam1")
	if err := rdb.Set(ctx, "stream:calibration:stale:cam1", "unchanged", 0).Err(); err != nil {
		t.Fatal(err)
	}
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/base/streams/preset-probe" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer test-internal-preset-token" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Private-Browser") != "" {
			t.Errorf("invalid proxy request: %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		hash := sha256.Sum256([]byte(before.InternalRTSPURL))
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 2 || body["stream_id"] != "cam1" || body["source_hash"] != hex.EncodeToString(hash[:]) {
			t.Error("proxy did not bind the saved camera source")
		}
		_ = json.NewEncoder(w).Encode(presetProbeFixture())
	}))
	defer upstream.Close()
	h := &Handler{st: st, cfg: config.Config{MediaInternalBase: upstream.URL + "/base?private-query=secret#fragment", MediaServiceToken: "test-internal-preset-token"}}
	router := chi.NewRouter()
	h.registerStreamDiagnosticRoutes(router)
	r := httptest.NewRequest("POST", "/streams/cam1/preset-probe?source=http://evil.test", strings.NewReader(`{}`))
	r.Header.Set("Cookie", "browser-secret=private-cookie")
	r.Header.Set("Authorization", "Bearer test-private-browser-token")
	r.Header.Set("X-Private-Browser", "secret")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	if w.Code != 200 || calls != 1 || strings.Contains(w.Body.String(), "private-") || !strings.Contains(w.Body.String(), "客厅全景") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unsafe proxy result %d %s", w.Code, w.Body)
	}
	after, _ := st.GetStream(ctx, "cam1")
	stale, _ := rdb.Get(ctx, "stream:calibration:stale:cam1").Result()
	if !reflect.DeepEqual(before, after) || stale != "unchanged" {
		t.Fatal("read-only probe changed camera or calibration")
	}
}

func TestPresetProbeRouteRequiresLogin(t *testing.T) {
	cfg := config.Config{AuthOptional: false}
	router := NewRouter(cfg, nil, nil, auth.New("test", "test", "admin", "test", false), nil, nil, nil, nil, nil, nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("POST", "/api/streams/cam1/preset-probe", strings.NewReader(`{}`)))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated probe status=%d", w.Code)
	}
}

func TestPresetProbeRejectsCameraChangesDuringQuery(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	cam, _ := st.GetStream(context.Background(), "cam1")
	cam.InternalRTSPURL, cam.Enabled = "xiaomi://test-user:cn@192.0.2.1?did=device&model=chuangmi.camera.029a02", true
	if err := st.UpsertStream(context.Background(), *cam); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cam.InternalRTSPURL = "xiaomi://test-user:cn@192.0.2.2?did=other-device&model=chuangmi.camera.039a01"
		if err := st.UpsertStream(context.Background(), *cam); err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(presetProbeFixture())
	}))
	defer upstream.Close()
	h := &Handler{st: st, cfg: config.Config{MediaInternalBase: upstream.URL, MediaServiceToken: "test-internal-preset-token"}}
	router := chi.NewRouter()
	h.registerStreamDiagnosticRoutes(router)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("POST", "/streams/cam1/preset-probe", strings.NewReader(`{}`)))
	if w.Code != http.StatusConflict || strings.Contains(w.Body.String(), `"supported"`) {
		t.Fatalf("returned stale evidence %d %s", w.Code, w.Body)
	}
}

func TestPresetProbeRejectsInvalidBrowserInputAndPreservesUnknown(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	ctx := context.Background()
	cam, _ := st.GetStream(ctx, "cam1")
	cam.InternalRTSPURL = "xiaomi://test-user:cn@192.0.2.1?did=device&model=chuangmi.camera.039a01"
	cam.Enabled = true
	if err := st.UpsertStream(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	calls, status := 0, http.StatusOK
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if status != 200 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte("private-upstream-error"))
			return
		}
		fixture := presetProbeFixture()
		fixture["status"], fixture["reason"], fixture["presets"] = "unknown", "empty_list", []any{}
		_ = json.NewEncoder(w).Encode(fixture)
	}))
	defer upstream.Close()
	h := &Handler{st: st, cfg: config.Config{MediaInternalBase: upstream.URL, MediaServiceToken: "test-internal-token"}}
	router := chi.NewRouter()
	h.registerStreamDiagnosticRoutes(router)
	request := func(id, payload string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", "/streams/"+id+"/preset-probe", strings.NewReader(payload)))
		return w
	}
	for _, body := range []string{`null`, ``, `{"source":"http://evil.test"}`, `{"command":"preset"}`, `{} {}`, strings.Repeat("x", 2048)} {
		if w := request("cam1", body); w.Code != 400 {
			t.Fatalf("accepted invalid body %d", w.Code)
		}
	}
	if w := request("missing", `{}`); w.Code != 404 || !strings.Contains(w.Body.String(), `"code":"stream_not_found"`) {
		t.Fatalf("unknown camera %d %s", w.Code, w.Body)
	}
	cam.Enabled = false
	_ = st.UpsertStream(ctx, *cam)
	if w := request("cam1", `{}`); w.Code != 409 {
		t.Fatalf("disabled camera %d", w.Code)
	}
	cam.Enabled = true
	cam.InternalRTSPURL = "rtsp://192.0.2.1/live"
	_ = st.UpsertStream(ctx, *cam)
	if w := request("cam1", `{}`); w.Code != 400 {
		t.Fatalf("non-Xiaomi camera %d", w.Code)
	}
	cam.InternalRTSPURL = "xiaomi://test-user:cn@192.0.2.1?did=device&model=chuangmi.camera.039a01"
	_ = st.UpsertStream(ctx, *cam)
	if calls != 0 {
		t.Fatal("invalid request reached media service")
	}
	w := request("cam1", `{}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"unknown"`) || !strings.Contains(w.Body.String(), `"list":"supported"`) {
		t.Fatalf("empty list misrepresented %d %s", w.Code, w.Body)
	}
	for _, tc := range []struct{ upstream, want int }{{401, 502}, {403, 502}, {404, 503}, {409, 409}, {429, 429}, {503, 503}, {500, 502}, {302, 502}} {
		status = tc.upstream
		w = request("cam1", `{}`)
		if w.Code != tc.want || strings.Contains(w.Body.String(), "private-") {
			t.Fatalf("unsafe mapped error %d %s", w.Code, w.Body)
		}
	}
}

func TestPresetProbeDistinguishesMissingEndpointFromUnregisteredStream(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	cam, _ := st.GetStream(context.Background(), "cam1")
	cam.InternalRTSPURL, cam.Enabled = "xiaomi://test-user:cn@192.0.2.1?did=device&model=chuangmi.camera.029a02", true
	if err := st.UpsertStream(context.Background(), *cam); err != nil {
		t.Fatal(err)
	}
	const unavailable = "媒体服务尚未提供预置位检测接口，请同步更新并重启 BFF 和 media"
	for _, tc := range []struct {
		name, payload, code, message string
		upstream, want               int
	}{
		{"old router", "404 page not found\nprivate-upstream-secret", "preset_probe_unavailable", unavailable, 404, 503},
		{"unrelated JSON", `{"code":"not_found","error":"private-upstream-secret"}`, "preset_probe_unavailable", unavailable, 404, 503},
		{"invalid code type", `{"code":404,"error":"private-upstream-secret"}`, "preset_probe_unavailable", unavailable, 404, 503},
		{"oversized response", `{"code":"stream_not_registered"}` + strings.Repeat(" ", 4096), "preset_probe_unavailable", unavailable, 404, 503},
		{"unregistered stream", `{"code":"stream_not_registered","error":"private-upstream-secret"}`, "stream_not_registered", "摄像头尚未在媒体服务登记，请先启用或重连", 404, 409},
		{"media unavailable", "private-upstream-secret", "", "媒体或米家账号服务暂不可用", 503, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.upstream)
				_, _ = w.Write([]byte(tc.payload))
			}))
			defer upstream.Close()
			h := &Handler{st: st, cfg: config.Config{MediaInternalBase: upstream.URL, MediaServiceToken: "test-internal-preset-token"}}
			router := chi.NewRouter()
			h.registerStreamDiagnosticRoutes(router)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest("POST", "/streams/cam1/preset-probe", strings.NewReader(`{}`)))
			var body map[string]string
			if w.Code != tc.want || json.Unmarshal(w.Body.Bytes(), &body) != nil || body["code"] != tc.code || body["error"] != tc.message {
				t.Fatalf("misclassified media response %d %s", w.Code, w.Body)
			}
			if strings.Contains(w.Body.String(), "private-") || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("error leaked upstream text or enabled caching")
			}
		})
	}
}

func TestPresetProbeRejectsInvalidEvidence(t *testing.T) {
	for _, mutate := range []func(map[string]any){
		func(f map[string]any) { f["stream_id"] = "other" },
		func(f map[string]any) { f["checked_at"] = "" },
		func(f map[string]any) { f["source"] = "mock" },
		func(f map[string]any) { f["model"] = "http://private-source" },
		func(f map[string]any) { f["reason"] = "private-error" },
		func(f map[string]any) { f["status"] = "unsupported" },
		func(f map[string]any) { f["presets"] = []any{} },
		func(f map[string]any) { f["capabilities"].(map[string]string)["goto"] = "supported" },
		func(f map[string]any) { f["capabilities"].(map[string]string)["list"] = "unknown" },
		func(f map[string]any) {
			f["presets"] = []map[string]string{{"token": strconv.Itoa(1), "name": "客厅"}, {"token": strconv.Itoa(1), "name": "重复"}}
		},
		func(f map[string]any) {
			f["presets"] = []map[string]string{{"token": (&url.URL{Scheme: "http", Host: "test-private-url"}).String(), "name": "客厅"}}
		},
		func(f map[string]any) {
			f["presets"] = []map[string]string{{"token": strconv.Itoa(1), "name": "invalid\nname"}}
		},
	} {
		f := presetProbeFixture()
		mutate(f)
		raw, _ := json.Marshal(f)
		if _, ok := decodePresetProbe(raw, "cam1"); ok {
			t.Fatalf("accepted invalid evidence: %s", raw)
		}
	}
}

func TestPresetProbeProxyRejectsRedirectAndOversizedBody(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	cam, _ := st.GetStream(context.Background(), "cam1")
	cam.InternalRTSPURL = "xiaomi://test-user:cn@192.0.2.1?did=device&model=chuangmi.camera.039a01"
	cam.Enabled = true
	if err := st.UpsertStream(context.Background(), *cam); err != nil {
		t.Fatal(err)
	}
	redirectCalls := 0
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirectCalls++ }))
	defer target.Close()
	redirect := true
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if redirect {
			http.Redirect(w, r, target.URL, 307)
			return
		}
		_, _ = w.Write([]byte(strings.Repeat("x", (128<<10)+1)))
	}))
	defer upstream.Close()
	h := &Handler{st: st, cfg: config.Config{MediaInternalBase: upstream.URL, MediaServiceToken: "test-internal-token"}}
	router := chi.NewRouter()
	h.registerStreamDiagnosticRoutes(router)
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", "/streams/cam1/preset-probe", strings.NewReader(`{}`)))
		if w.Code != 502 {
			t.Fatalf("unsafe upstream response accepted %d", w.Code)
		}
		redirect = false
	}
	if redirectCalls != 0 {
		t.Fatal("followed redirect with service credentials")
	}
}
