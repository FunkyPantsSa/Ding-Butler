package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"google.golang.org/grpc"
)

type signedMediaFixture struct {
	mediav1.MediaServiceClient
	urls map[string]string
}

func (f signedMediaFixture) SignMediaURL(_ context.Context, req *mediav1.SignMediaURLRequest, _ ...grpc.CallOption) (*mediav1.SignedURL, error) {
	return &mediav1.SignedURL{Url: f.urls[req.GetPath()]}, nil
}

func TestMediaAccessSwitchSelectsDirectOrProxiedFiles(t *testing.T) {
	st, _, manager, cookie := securityFixture(t)
	const snapshot = "images/events/cam1/snap.jpg"
	const segment = "segments/cam1/segment.mp4"
	const objectQuery = "X-Amz-Credential=example%2Fscope&X-Amz-Signature=example"
	const localQuery = "expires=100&sig=test"
	for ref, file := range map[string]string{"snapshot": snapshot, "segment": segment, "redirect": "images/events/redirect.jpg"} {
		if err := st.InsertMediaRef(context.Background(), store.MediaRef{RefID: ref, StreamID: "cam1", Path: file}); err != nil {
			t.Fatal(err)
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Amz-Meta-Example") != "" {
			t.Error("browser credentials or storage headers reached upstream")
		}
		w.Header().Set("Set-Cookie", "upstream=example")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		switch r.URL.Path {
		case "/bucket/" + snapshot:
			if r.URL.RawQuery != objectQuery {
				t.Error("object signature query changed")
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "image")
		case "/files/" + segment:
			if r.URL.RawQuery != localQuery {
				t.Error("local signature query changed")
			}
			w.Header().Set("ETag", `"video"`)
			http.ServeContent(w, r, "segment.mp4", time.Time{}, strings.NewReader("0123456789"))
		case "/bucket/redirect":
			http.Redirect(w, r, "/should-not-follow", http.StatusFound)
		default:
			t.Errorf("unexpected upstream request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	const publicMedia = "http://media.example.invalid:8091"
	objectURL := upstream.URL + "/bucket/" + snapshot + "?" + objectQuery
	client := signedMediaFixture{urls: map[string]string{
		snapshot:                     objectURL,
		segment:                      publicMedia + "/files/" + segment + "?" + localQuery,
		"images/events/redirect.jpg": upstream.URL + "/bucket/redirect?" + objectQuery,
	}}
	cfg := config.Config{MediaPublicBase: publicMedia, MediaInternalBase: upstream.URL}
	newRouter := func() http.Handler { return NewRouter(cfg, st, nil, manager, nil, nil, nil, nil, client, nil) }
	router := newRouter()
	const settings = "/api/settings/media-access"
	if w := securityRequest(router, http.MethodGet, settings, "", cookie); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"proxy_enabled":false`) {
		t.Fatalf("initial settings %d %s", w.Code, w.Body.String())
	}
	for ref, want := range map[string]string{"snapshot": objectURL, "segment": client.urls[segment]} {
		w := securityRequest(router, http.MethodGet, "/api/media/"+ref, "", cookie)
		if w.Code != http.StatusFound || w.Header().Get("Location") != want {
			t.Fatalf("direct %s response %d, Location %s", ref, w.Code, w.Header().Get("Location"))
		}
	}
	if w := securityRequest(router, http.MethodPut, settings, `{"proxy_enabled":true}`, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated write %d", w.Code)
	}
	for _, invalid := range []string{`{}`, `{"proxy_enabled":null}`, `{"proxy_enabled":"true"}`, `{"proxy_enabled":true} {}`} {
		if w := securityRequest(router, http.MethodPut, settings, invalid, cookie); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid settings %q returned %d", invalid, w.Code)
		}
	}
	if w := securityRequest(router, http.MethodPut, settings, `{"proxy_enabled":true}`, cookie); w.Code != http.StatusOK {
		t.Fatalf("could not enable proxy: %d %s", w.Code, w.Body.String())
	}
	router = newRouter()
	if w := securityRequest(router, http.MethodGet, settings, "", cookie); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"proxy_enabled":true`) {
		t.Fatalf("settings after router restart %d %s", w.Code, w.Body.String())
	}
	if w := securityRequest(router, http.MethodGet, "/api/media/snapshot", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated image fetch %d", w.Code)
	}
	snapshotRequest := httptest.NewRequest(http.MethodGet, "/api/media/snapshot?url=http://ignored.invalid/", nil)
	snapshotRequest.AddCookie(cookie)
	snapshotRequest.Header.Set("Authorization", "Bearer browser-token")
	snapshotRequest.Header.Set("X-Amz-Meta-Example", "browser-header")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, snapshotRequest)
	if w.Code != http.StatusOK || w.Body.String() != "image" || w.Header().Get("Content-Type") != "image/jpeg" ||
		w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Location") != "" || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("proxied snapshot %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	for _, test := range []struct {
		rangeValue, etag, contentRange, body string
		status                               int
	}{
		{"bytes=2-5", "", "bytes 2-5/10", "2345", http.StatusPartialContent},
		{"bytes=99-", "", "bytes */10", "", http.StatusRequestedRangeNotSatisfiable},
		{"", `"video"`, "", "", http.StatusNotModified},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/media/segment", nil)
		r.AddCookie(cookie)
		if test.rangeValue != "" {
			r.Header.Set("Range", test.rangeValue)
		}
		if test.etag != "" {
			r.Header.Set("If-None-Match", test.etag)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != test.status || w.Header().Get("Content-Range") != test.contentRange || test.body != "" && w.Body.String() != test.body {
			t.Fatalf("range %s etag %s returned %d %v %q", test.rangeValue, test.etag, w.Code, w.Header(), w.Body.String())
		}
	}
	if w := securityRequest(router, http.MethodGet, "/api/media/redirect", "", cookie); w.Code != http.StatusBadGateway || w.Header().Get("Location") != "" {
		t.Fatalf("upstream redirect escaped proxy: %d %v", w.Code, w.Header())
	}
	if w := securityRequest(router, http.MethodPut, settings, `{"proxy_enabled":false}`, cookie); w.Code != http.StatusOK {
		t.Fatalf("could not disable proxy: %d %s", w.Code, w.Body.String())
	}
	if w := securityRequest(router, http.MethodGet, "/api/media/snapshot", "", cookie); w.Code != http.StatusFound || w.Header().Get("Location") != objectURL {
		t.Fatalf("direct access after disabling: %d %v", w.Code, w.Header())
	}
}

func TestLiveProxyUsesSessionAndStreamsBeforeUpstreamCloses(t *testing.T) {
	st, _, manager, cookie := securityFixture(t)
	upstreamCanceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("stream_id") != "cam1" || r.URL.Query().Get("token") == "" || r.Header.Get("Cookie") != "" {
			t.Error("incorrect live proxy credentials or stream ID")
		}
		switch r.URL.Path {
		case "/live/frame":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = io.WriteString(w, "frame")
		case "/live/mjpeg":
			w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
			_, _ = io.WriteString(w, "--frame\r\n")
		case "/live/mp4":
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = io.WriteString(w, "first chunk")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			close(upstreamCanceled)
		default:
			t.Errorf("unexpected live endpoint %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	const publicMedia = "http://media.example.invalid:8091"
	cfg := config.Config{MediaInternalBase: upstream.URL, MediaPublicBase: publicMedia}
	router := NewRouter(cfg, st, nil, manager, nil, nil, nil, nil, nil, nil)
	const liveURLsPath = "/api/streams/cam1/live-token"
	getLiveURLs := func() map[string]string {
		t.Helper()
		var result struct {
			WebRTC string `json:"webrtc_url"`
			MP4    string `json:"mp4_url"`
			MJPEG  string `json:"mjpeg_url"`
			Frame  string `json:"frame_url"`
		}
		w := securityRequest(router, http.MethodGet, liveURLsPath, "", cookie)
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("live URLs %d %s", w.Code, w.Body.String())
		}
		if !strings.HasPrefix(result.WebRTC, publicMedia+"/webrtc?") {
			t.Fatalf("unexpected WebRTC address %s", result.WebRTC)
		}
		return map[string]string{"mp4": result.MP4, "mjpeg": result.MJPEG, "frame": result.Frame}
	}
	for format, addr := range getLiveURLs() {
		if !strings.HasPrefix(addr, publicMedia+"/live/"+format+"?") {
			t.Fatalf("unexpected direct %s URL %s", format, addr)
		}
	}
	if w := securityRequest(router, http.MethodGet, "/api/live/frame", "", cookie); w.Code != http.StatusNotFound {
		t.Fatalf("disabled live proxy returned %d", w.Code)
	}
	if w := securityRequest(router, http.MethodPut, "/api/settings/media-access", `{"proxy_enabled":true}`, cookie); w.Code != http.StatusOK {
		t.Fatalf("enable live proxy: %d %s", w.Code, w.Body.String())
	}
	urls := getLiveURLs()
	for format, addr := range urls {
		if !strings.HasPrefix(addr, "/api/live/"+format+"?") {
			t.Fatalf("unexpected proxied %s URL %s", format, addr)
		}
	}
	if w := securityRequest(router, http.MethodGet, urls["frame"], "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("live proxy skipped session check: %d", w.Code)
	}
	if w := securityRequest(router, http.MethodGet, urls["frame"], "", cookie); w.Code != http.StatusOK || w.Body.String() != "frame" {
		t.Fatalf("frame proxy %d %s", w.Code, w.Body.String())
	}
	if w := securityRequest(router, http.MethodGet, urls["mjpeg"], "", cookie); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "multipart/x-mixed-replace; boundary=frame" {
		t.Fatalf("MJPEG proxy %d %v", w.Code, w.Header())
	}
	entry := httptest.NewServer(router)
	defer entry.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, entry.URL+urls["mp4"], nil)
	if err != nil {
		t.Fatal(err)
	}
	r.AddCookie(cookie)
	res, err := entry.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	chunk := make([]byte, len("first chunk"))
	if _, err := io.ReadFull(res.Body, chunk); err != nil || res.StatusCode != http.StatusOK || !bytes.Equal(chunk, []byte("first chunk")) {
		t.Fatalf("first live chunk: status=%d body=%q err=%v", res.StatusCode, chunk, err)
	}
	cancel()
	select {
	case <-upstreamCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("browser disconnection did not cancel upstream stream")
	}
	if w := securityRequest(router, http.MethodPut, "/api/settings/media-access", `{"proxy_enabled":false}`, cookie); w.Code != http.StatusOK {
		t.Fatalf("disable live proxy: %d", w.Code)
	}
	if w := securityRequest(router, http.MethodGet, urls["frame"], "", cookie); w.Code != http.StatusFound ||
		!strings.HasPrefix(w.Header().Get("Location"), publicMedia+"/live/frame?") || w.Header().Get("X-Media-Delivery") != "direct" {
		t.Fatalf("old live address should redirect after disabling proxy: %d %v", w.Code, w.Header())
	}
}
