package httpserver

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
	"github.com/ding-butler/mi-butler/media/internal/recorder"
	"github.com/ding-butler/mi-butler/media/internal/signer"
)

func newLiveFrameFixture(t *testing.T, source string, fallback bool) *Server {
	t.Helper()
	root := t.TempDir()
	rtc := go2rtc.NewManager(filepath.Join(root, "missing-go2rtc"), ":1984", ":8554", ":8555", filepath.Join(root, "go2rtc.yaml"), fallback)
	if source != "" {
		spec, err := rtc.UpsertStream("cam1", source)
		if err != nil {
			t.Fatal(err)
		}
		if !spec.MockMode {
			t.Fatal("fixture must exercise missing-binary MockMode, including for real sources")
		}
	}
	return &Server{rtc: rtc, cfg: config.Config{MockFallback: fallback}, sig: signer.New("fixture-media-secret", "fixture-live-secret")}
}

type cancelOnLiveFlush struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (w *cancelOnLiveFlush) Flush() {
	w.ResponseRecorder.Flush()
	w.cancel()
}

func requestLivePreview(t *testing.T, server *Server, endpoint string, stopAfterFrame bool) *httptest.ResponseRecorder {
	t.Helper()
	token, _ := server.sig.IssueLiveToken("cam1", 30)
	request := httptest.NewRequest(http.MethodGet, endpoint+"?stream_id=cam1&token="+url.QueryEscape(token), nil)
	ctx, cancel := context.WithTimeout(request.Context(), 2*time.Second)
	defer cancel()
	request = request.WithContext(ctx)
	response := httptest.NewRecorder()
	if endpoint == "/live/frame" {
		server.handleLiveFrame(response, request)
	} else if stopAfterFrame {
		server.handleLiveMJPEG(&cancelOnLiveFlush{ResponseRecorder: response, cancel: cancel}, request)
	} else {
		server.handleLiveMJPEG(response, request)
	}
	return response
}

func TestLivePreviewsRejectSyntheticFallbackForRealOrUnknownSources(t *testing.T) {
	t.Parallel()
	analyzer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound) // The decoder has not produced its first camera frame yet.
	}))
	defer analyzer.Close()
	for _, fixture := range []struct {
		name     string
		source   string
		fallback bool
		nilRTC   bool
	}{
		{name: "real_rtsp_even_with_missing_binary", source: "rtsp://camera/live", fallback: true},
		{name: "real_rtsps_even_with_missing_binary", source: "rtsps://camera/live", fallback: true},
		{name: "explicit_mock_disabled", source: "mock://cam1", fallback: false},
		{name: "unknown_source", fallback: true},
		{name: "no_stream_registry", fallback: true, nilRTC: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			server := newLiveFrameFixture(t, fixture.source, fixture.fallback)
			server.rec = &recorder.Recorder{}
			server.rec.SetAnalyzerHTTPBase(analyzer.URL)
			server.rec.SetAnalyzerServiceToken("fixture-analyzer-token")
			if fixture.nilRTC {
				server.rtc = nil
			}
			for _, endpoint := range []string{"/live/frame", "/live/mjpeg"} {
				t.Run(endpoint, func(t *testing.T) {
					response := requestLivePreview(t, server, endpoint, true)
					if response.Code != http.StatusServiceUnavailable {
						t.Fatalf("status=%d, want 503", response.Code)
					}
					if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Retry-After") != "1" {
						t.Fatal("unavailable preview must be uncached and retryable")
					}
					if !strings.HasPrefix(response.Header().Get("Content-Type"), "text/plain") || bytes.Contains(response.Body.Bytes(), []byte{0xff, 0xd8}) {
						t.Fatal("unavailable camera returned image data or a streaming response")
					}
				})
			}
		})
	}
}

func TestLivePreviewsAllowExplicitlyEnabledMockSources(t *testing.T) {
	t.Parallel()
	server := newLiveFrameFixture(t, "mock://cam1", true)
	for _, endpoint := range []string{"/live/frame", "/live/mjpeg"} {
		t.Run(endpoint, func(t *testing.T) {
			response := requestLivePreview(t, server, endpoint, true)
			if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("enabled mock status=%d", response.Code)
			}
			body := response.Body.Bytes()
			start := bytes.Index(body, []byte{0xff, 0xd8})
			if start < 0 {
				t.Fatal("explicit mock did not return a JPEG")
			}
			frame, err := jpeg.Decode(bytes.NewReader(body[start:]))
			if err != nil || frame.Bounds().Dx() != 640 || frame.Bounds().Dy() != 360 {
				t.Fatalf("invalid mock preview: %v", err)
			}
		})
	}
}

func liveFrameJPEG(t *testing.T) []byte {
	t.Helper()
	frame := image.NewRGBA(image.Rect(0, 0, 8, 8))
	frame.SetRGBA(2, 3, color.RGBA{R: 240, G: 80, B: 30, A: 255})
	var data bytes.Buffer
	if err := jpeg.Encode(&data, frame, nil); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestLivePreviewsPreferAuthenticatedRealSnapshotsWithoutChangingBytes(t *testing.T) {
	t.Parallel()
	want := liveFrameJPEG(t)
	var requests atomic.Int32
	analyzer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/snapshot/cam1" || r.Header.Get("Authorization") != "Bearer fixture-analyzer-token" {
			t.Error("snapshot request must use the internal analyzer credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(want)
	}))
	defer analyzer.Close()
	for _, source := range []string{"rtsp://camera/live", "mock://cam1"} {
		server := newLiveFrameFixture(t, source, true)
		server.rec = &recorder.Recorder{}
		server.rec.SetAnalyzerHTTPBase(analyzer.URL)
		server.rec.SetAnalyzerServiceToken("fixture-analyzer-token")
		for _, endpoint := range []string{"/live/frame", "/live/mjpeg"} {
			response := requestLivePreview(t, server, endpoint, true)
			if response.Code != http.StatusOK {
				t.Fatalf("real snapshot status=%d", response.Code)
			}
			if endpoint == "/live/frame" {
				if response.Header().Get("Content-Type") != "image/jpeg" || !bytes.Equal(response.Body.Bytes(), want) {
					t.Fatal("single frame response changed the real camera JPEG")
				}
			} else if !strings.HasPrefix(response.Header().Get("Content-Type"), "multipart/x-mixed-replace;") || !bytes.Contains(response.Body.Bytes(), want) || bytes.Count(response.Body.Bytes(), []byte("Content-Type: image/jpeg")) != 1 {
				t.Fatal("MJPEG must forward exactly the original camera frame")
			}
		}
	}
	if requests.Load() != 4 {
		t.Fatalf("analyzer requests=%d, want 4", requests.Load())
	}
}

func TestLiveMJPEGStopsWhenRealFramesBecomeUnavailable(t *testing.T) {
	t.Parallel()
	want := liveFrameJPEG(t)
	var requests atomic.Int32
	analyzer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) > 1 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(want)
	}))
	defer analyzer.Close()
	server := newLiveFrameFixture(t, "rtsp://camera/live", true)
	server.rec = &recorder.Recorder{}
	server.rec.SetAnalyzerHTTPBase(analyzer.URL)
	server.rec.SetAnalyzerServiceToken("fixture-analyzer-token")
	response := requestLivePreview(t, server, "/live/mjpeg", false)
	if requests.Load() != 2 {
		t.Fatalf("stream did not stop on the first missing real frame: requests=%d", requests.Load())
	}
	if response.Code != http.StatusOK || bytes.Count(response.Body.Bytes(), []byte("Content-Type: image/jpeg")) != 1 || !bytes.Contains(response.Body.Bytes(), want) {
		t.Fatal("a missing real frame appended a synthetic replacement or corrupted the active stream")
	}
	if bytes.Contains(response.Body.Bytes(), []byte("camera frame not available yet")) {
		t.Fatal("an already started MJPEG response must not append an HTTP error body")
	}
}
