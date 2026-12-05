package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/go-chi/chi/v5"
)

const probeTaskFixture = `{"probe_id":"qp_test","stream_id":"cam1","state":"running","candidate_count":10,"completed_candidates":1,"created_at":"2026-12-05T09:00:00Z","started_at":"2026-12-05T09:00:01Z","current_candidate":"hd","results":[{"subtype":"","status":"success","probe_status":"private-command-stderr","video":{"codec_name":"hevc","profile":"Main","width":2560,"height":1440,"pix_fmt":"yuv420p","avg_frame_rate":"15/1","declared_bit_rate_bps":null,"source":"xiaomi://test-private-user:test-private-token@private-device"},"average_receive_bitrate_bps":1840000,"measurement_window_seconds":10,"audio_tracks":["AAC"],"raw":"private-raw"}],"warnings":[],"source":"xiaomi://test-private-user:test-private-token@private-device","did":"private-device"}`

func TestQualityProbeProxyIsolationAndOwnership(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	cam, _ := st.GetStream(context.Background(), "cam1")
	cam.Enabled = true
	cam.InternalRTSPURL = "xiaomi://test-private-user:cn@192.0.2.1?did=private-device&model=test&subtype=sd"
	if err := st.UpsertStream(context.Background(), *cam); err != nil {
		t.Fatal(err)
	}
	original := cam.InternalRTSPURL
	methods := []string{}
	wrongOwner := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		if r.Header.Get("Authorization") != "Bearer test-internal-secret" || r.Header.Get("Cookie") != "" || r.URL.RawQuery != "" || r.Header.Get("X-Private") != "" {
			t.Error("browser credentials or arbitrary query were forwarded")
		}
		if r.Method == http.MethodPost {
			if r.URL.Path != "/streams/probes" {
				t.Errorf("unsafe creation path %s", r.URL.Path)
			}
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["stream_id"] != "cam1" || body["channel"] != "2&subtype=5" || body["subdid"] != "" || len(body) != 3 {
				t.Errorf("invalid internal body %+v", body)
			}
			w.WriteHeader(http.StatusAccepted)
		} else if r.URL.Path != "/streams/probes/qp_test" {
			t.Errorf("unsafe task path %s", r.URL.Path)
		}
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"ok":true,"state":"cancelling","source":"private-source"}`))
			return
		}
		body := probeTaskFixture
		if wrongOwner {
			body = strings.Replace(body, `"stream_id":"cam1"`, `"stream_id":"other"`, 1)
		}
		_, _ = w.Write([]byte(body))
	}))
	defer upstream.Close()
	h := &Handler{st: st, cfg: config.Config{MediaInternalBase: upstream.URL, MediaServiceToken: "test-internal-secret"}}
	router := chi.NewRouter()
	h.registerStreamDiagnosticRoutes(router)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path+"?url=http://arbitrary&stream_id=other", strings.NewReader(body))
		r.Header.Set("Cookie", "session=private-cookie")
		r.Header.Set("Authorization", "Bearer browser-private")
		r.Header.Set("X-Private", "browser-private")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		path, body, want := "/streams/cam1/quality-probes/qp_test", "", http.StatusOK
		if method == http.MethodPost {
			path, body, want = "/streams/cam1/quality-probes", `{"channel":"2&subtype=5","subdid":""}`, http.StatusAccepted
		}
		if method == http.MethodDelete {
			want = http.StatusAccepted
		}
		w := request(method, path, body)
		if w.Code != want || strings.Contains(w.Body.String(), "private-") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unsafe or failed response %s: %d %s", method, w.Code, w.Body)
		}
	}
	if strings.Join(methods, ",") != "POST,GET,GET,DELETE" {
		t.Fatalf("cancel must verify ownership first: %v", methods)
	}
	wrongOwner = true
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		before := len(methods)
		w := request(method, "/streams/cam1/quality-probes/qp_test", "")
		if w.Code != http.StatusNotFound || len(methods) != before+1 || methods[len(methods)-1] != http.MethodGet {
			t.Fatalf("other stream job was exposed or cancelled: %d %v", w.Code, methods)
		}
	}
	updated, _ := st.GetStream(context.Background(), "cam1")
	if updated.InternalRTSPURL != original {
		t.Fatal("probing changed saved stream source")
	}
}

func TestQualityProbeValidationAndSafeErrors(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	cam, _ := st.GetStream(context.Background(), "cam1")
	cam.Enabled, cam.InternalRTSPURL = true, "xiaomi://test-user:cn@192.0.2.1?did=device&model=test"
	if err := st.UpsertStream(context.Background(), *cam); err != nil {
		t.Fatal(err)
	}
	status, payload, calls := http.StatusAccepted, probeTaskFixture, 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Location", "http://untrusted.example/private-secret")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(payload))
	}))
	defer upstream.Close()
	h := &Handler{st: st, cfg: config.Config{MediaInternalBase: upstream.URL, MediaServiceToken: "test-internal-secret"}}
	router := chi.NewRouter()
	h.registerStreamDiagnosticRoutes(router)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
	for _, body := range []string{`null`, `[]`, `{"url":"http://arbitrary"}`, `{"subtype":"hd"}`, `{"subtypes":["hd"]}`, `{"channel":1}`, `{"channel":"a\nb"}`, `{"subdid":"a\u0000b"}`, `{"subdid":"` + strings.Repeat("a", 129) + `"}`, `{}` + `{}`, strings.Repeat(" ", 2049)} {
		if w := request(http.MethodPost, "/streams/cam1/quality-probes", body); w.Code != http.StatusBadRequest {
			t.Fatalf("accepted invalid body %s: %d", body, w.Code)
		}
	}
	if calls != 0 {
		t.Fatal("invalid bodies accessed media")
	}
	for _, id := range []string{"unsafe", "qp_%2Fcredentials", strings.Repeat("x", 81)} {
		if w := request(http.MethodGet, "/streams/cam1/quality-probes/"+id, ""); w.Code != http.StatusNotFound {
			t.Fatalf("unsafe job id accepted: %s %d", id, w.Code)
		}
	}
	if calls != 0 {
		t.Fatal("invalid IDs accessed media")
	}
	for _, tc := range []struct{ upstream, expected int }{{400, 400}, {401, 502}, {403, 502}, {404, 409}, {409, 409}, {429, 429}, {503, 503}, {500, 502}, {302, 502}} {
		status, payload = tc.upstream, `{"error":"xiaomi://test-private-user:test-private-token@private-device","stderr":"private-secret"}`
		w := request(http.MethodPost, "/streams/cam1/quality-probes", `{}`)
		if w.Code != tc.expected || strings.Contains(w.Body.String(), "private-") || w.Header().Get("Location") != "" {
			t.Fatalf("unsafe media error mapping %d: %d %s", tc.upstream, w.Code, w.Body)
		}
	}
	status = http.StatusOK
	for _, invalid := range []string{`null`, `{}`, `{"probe_id":"qp_test"}`, strings.Repeat(" ", 256<<10) + probeTaskFixture, strings.Replace(probeTaskFixture, `"codec_name":"hevc"`, `"codec_name":"xiaomi://private-secret"`, 1)} {
		payload = invalid
		if w := request(http.MethodGet, "/streams/cam1/quality-probes/qp_test", ""); w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "private-") {
			t.Fatalf("invalid media payload exposed: %d %s", w.Code, w.Body)
		}
	}
	status, payload = http.StatusNotFound, `{"error":"private-secret"}`
	if w := request(http.MethodGet, "/streams/cam1/quality-probes/qp_test", ""); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "任务已失效") {
		t.Fatalf("expired task: %d %s", w.Code, w.Body)
	}
	before := calls
	cam.Enabled = false
	_ = st.UpsertStream(context.Background(), *cam)
	if w := request(http.MethodPost, "/streams/cam1/quality-probes", `{}`); w.Code != http.StatusConflict {
		t.Fatalf("disabled camera accepted: %d", w.Code)
	}
	cam.Enabled, cam.InternalRTSPURL = true, "rtsp://private-source"
	_ = st.UpsertStream(context.Background(), *cam)
	if w := request(http.MethodPost, "/streams/cam1/quality-probes", `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("non-Xiaomi accepted: %d", w.Code)
	}
	if w := request(http.MethodPost, "/streams/missing/quality-probes", `{}`); w.Code != http.StatusNotFound {
		t.Fatalf("missing camera accepted: %d", w.Code)
	}
	if calls != before {
		t.Fatal("unavailable cameras accessed media")
	}
}

func TestQualityProbeRoutesRequireLogin(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	manager := auth.New("test-secret", "live-secret", "admin", "test-password", false)
	router := NewRouter(config.Config{}, st, nil, manager, nil, nil, nil, nil, nil, nil)
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		path := "/api/streams/cam1/quality-probes/qp_test"
		if method == http.MethodPost {
			path = "/api/streams/cam1/quality-probes"
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(`{}`)))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s reached probe route: %d %s", method, w.Code, w.Body)
		}
	}
}

func TestQualityProbeResponseMeasurementsAndWarnings(t *testing.T) {
	valid := strings.Replace(probeTaskFixture, `"profile":"Main"`, `"profile":"High 4:2:2"`, 1)
	valid = strings.Replace(valid, `"avg_frame_rate":"15/1"`, `"avg_frame_rate":"29.97/1"`, 1)
	if _, ok := decodeQualityProbeTask([]byte(valid), "cam1", "qp_test"); !ok {
		t.Fatal("rejected valid media profile or decimal frame rate")
	}
	raw := strings.Replace(probeTaskFixture, `"warnings":[]`, `"warnings":["源流计数发生变化或采样不可用，未提供平均接收速率。","private-secret"]`, 1)
	raw = strings.Replace(raw, `"status":"success"`, `"status":"timeout"`, 1)
	task, ok := decodeQualityProbeTask([]byte(raw), "cam1", "qp_test")
	if !ok || task.Results[0].Video != nil || task.Results[0].AverageReceiveBPS != nil || task.Results[0].WindowSeconds != nil || !strings.Contains(task.Results[0].ProbeStatus, "本次未能验证") || len(task.Warnings) != 2 || !strings.Contains(task.Warnings[0], "计数") || strings.Contains(task.Warnings[1], "private") {
		t.Fatalf("invalid metrics or unsafe warnings: %+v", task)
	}
	for _, replacement := range []struct{ old, new string }{
		{`"width":2560`, `"width":0`},
		{`"codec_name":"hevc"`, `"codec_name":""`},
		{`"avg_frame_rate":"15/1"`, `"avg_frame_rate":"test-private-token"`},
		{`"measurement_window_seconds":10`, `"measurement_window_seconds":0`},
		{`"measurement_window_seconds":10`, `"measurement_window_seconds":null`},
		{`"average_receive_bitrate_bps":1840000`, `"average_receive_bitrate_bps":null`},
	} {
		if _, ok := decodeQualityProbeTask([]byte(strings.Replace(probeTaskFixture, replacement.old, replacement.new, 1)), "cam1", "qp_test"); ok {
			t.Fatalf("accepted invalid measurement: %s", replacement.new)
		}
	}
	var withoutVideo map[string]any
	_ = json.Unmarshal([]byte(probeTaskFixture), &withoutVideo)
	withoutVideo["results"].([]any)[0].(map[string]any)["video"] = nil
	missing, _ := json.Marshal(withoutVideo)
	if _, ok := decodeQualityProbeTask(missing, "cam1", "qp_test"); ok {
		t.Fatal("accepted successful candidate without video")
	}
}
