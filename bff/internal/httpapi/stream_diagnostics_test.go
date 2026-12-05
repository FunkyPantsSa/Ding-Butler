package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/stream"
	"github.com/go-chi/chi/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type qualityMediaClient struct {
	mediav1.MediaServiceClient
	source string
	fail   bool
}

func (c *qualityMediaClient) EnsureStream(_ context.Context, request *mediav1.EnsureStreamRequest, _ ...grpc.CallOption) (*mediav1.StreamInfo, error) {
	c.source = request.SourceUrl
	if c.fail {
		return nil, status.Error(codes.Unavailable, "private-camera-credential")
	}
	return &mediav1.StreamInfo{InternalRtspUrl: "rtsp://127.0.0.1:8554/cam1"}, nil
}

func TestXiaomiQualityPreservesConfigurationAndStoppedAnalysis(t *testing.T) {
	_, _, st, rdb, cleanup := setupTestRouter(t)
	defer cleanup()
	ctx := context.Background()
	cam, _ := st.GetStream(ctx, "cam1")
	cam.Name = "保留名称"
	cam.MiDeviceID = "test-device"
	cam.Mode = "night"
	cam.Enabled = true
	cam.InternalRTSPURL = "xiaomi://test-user:cn@192.0.2.1?did=test-device&model=test&subtype=2&channel=old&subdid=old-device&custom=keep"
	if err := st.UpsertStream(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Set(ctx, "stream:analysis:off:cam1", "1", 0).Err(); err != nil {
		t.Fatal(err)
	}
	media := &qualityMediaClient{}
	h := &Handler{st: st, rdb: rdb, mediaClient: media, streamMgr: stream.NewManager(st, rdb, media, nil)}
	router := chi.NewRouter()
	h.registerStreamDiagnosticRoutes(router)
	request := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/streams/cam1/quality", strings.NewReader(body)))
		return w
	}
	w := request(`{"subtype":"hd","channel":"2","subdid":"custom-device"}`)
	if w.Code != http.StatusOK || !strings.Contains(media.source, "subtype=hd") || !strings.Contains(media.source, "channel=2") || !strings.Contains(media.source, "subdid=custom-device") {
		t.Fatalf("quality status=%d body=%s", w.Code, w.Body)
	}
	w = request(`{"subtype":"5"}`)
	if w.Code != http.StatusOK || !strings.Contains(media.source, "subtype=5") || !strings.Contains(media.source, "channel=2") || !strings.Contains(media.source, "subdid=custom-device") {
		t.Fatalf("numeric subtype or omitted channel preservation failed: %d %s (%s)", w.Code, w.Body, media.source)
	}
	w = request(`{"subtype":"3","channel":"","subdid":""}`)
	if w.Code != http.StatusOK || strings.Contains(media.source, "channel=") || strings.Contains(media.source, "subdid=") || !strings.Contains(media.source, "subtype=3") {
		t.Fatalf("channel/subdid clear failed: %d %s (%s)", w.Code, w.Body, media.source)
	}
	updated, _ := st.GetStream(ctx, "cam1")
	if updated.Name != cam.Name || updated.MiDeviceID != cam.MiDeviceID || updated.Mode != cam.Mode || !updated.Enabled || !strings.Contains(updated.InternalRTSPURL, "custom=keep") || !h.streamMgr.IsAnalysisOff(ctx, "cam1") {
		t.Fatal("quality switch changed unrelated camera configuration or restarted stopped analysis")
	}
	for _, body := range []string{`{}`, `null`, `{"subtype":null}`, `{"subtype":"6"}`, `{"subtype":"invalid"}`, `{"subtype":"hd","source":"rtsp://arbitrary"}`} {
		if w := request(body); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid request accepted: %s %d", body, w.Code)
		}
	}
	media.fail = true
	w = request(`{"subtype":"sd"}`)
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"configuration_saved":true`) || strings.Contains(w.Body.String(), "private-camera-credential") {
		t.Fatalf("failure reported incorrectly: %d %s", w.Code, w.Body)
	}
	if !h.streamMgr.IsAnalysisOff(ctx, "cam1") {
		t.Fatal("failed reconnect lost stopped-analysis state")
	}
	media.fail = false
	w = request(`{"subtype":""}`)
	updated, _ = st.GetStream(ctx, "cam1")
	if w.Code != http.StatusOK || strings.Contains(updated.InternalRTSPURL, "subtype=") {
		t.Fatal("device default did not remove subtype")
	}
}

func TestDiagnosticsProxyUsesConfiguredMediaAndForwardsNoBrowserCredentials(t *testing.T) {
	_, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/streams/diagnostics" || r.URL.Query().Get("stream_id") != "cam1" || len(r.URL.Query()) != 1 || r.Header.Get("Authorization") != "Bearer test-internal-secret" || r.Header.Get("Cookie") != "" {
			t.Error("invalid or unsafe upstream request")
		}
		_, _ = w.Write([]byte(`{"stream_id":"cam1","relay_video":{"width":800,"height":640}}`))
	}))
	defer upstream.Close()
	h := &Handler{st: st}
	h.cfg.MediaInternalBase = upstream.URL
	h.cfg.MediaSignSecret = "test-internal-secret"
	h.cfg.MediaServiceToken = "test-internal-secret"
	router := chi.NewRouter()
	h.registerStreamDiagnosticRoutes(router)
	r := httptest.NewRequest(http.MethodGet, "/streams/cam1/diagnostics?stream_id=other&url=http://arbitrary", nil)
	r.Header.Set("Cookie", "session=private")
	r.Header.Set("Authorization", "Bearer browser-secret")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	var response map[string]any
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || response["stream_id"] != "cam1" {
		t.Fatalf("diagnostic status=%d body=%s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/streams/missing/diagnostics", nil))
	if w.Code != http.StatusNotFound || calls != 1 {
		t.Fatal("missing stream accessed media diagnostics")
	}
}
