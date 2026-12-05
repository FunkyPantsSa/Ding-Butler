package httpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ding-butler/mi-butler/media/internal/config"
)

func TestStreamDiagnosticsManagementAuthentication(t *testing.T) {
	s := &Server{cfg: config.Config{ServiceToken: "test-management-secret"}}
	called := false
	h := s.requireManagementAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/streams/diagnostics?stream_id=cam1", nil))
	if called {
		t.Fatal("stream diagnostics bypassed management authentication")
	}
}

func TestProbeReportsActualRelayResolutionAndHidesCommandErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	file := filepath.Join(t.TempDir(), "ffprobe")
	if err := os.WriteFile(file, []byte("#!/bin/sh\n"+rtspTimeoutFixture+"printf '%s' '{\"streams\":[{\"codec_name\":\"hevc\",\"width\":800,\"height\":640,\"pix_fmt\":\"yuv420p\",\"avg_frame_rate\":\"15/1\"}]}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	video, status := probeRelay(context.Background(), file, "rtsp://127.0.0.1:8554/cam1")
	if video == nil || video.Width != 800 || video.Height != 640 || !strings.Contains(status, "已实测") {
		t.Fatalf("probe=%+v status=%s", video, status)
	}
	if err := os.WriteFile(file, []byte("#!/bin/sh\necho 'private-token-private-url' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if video, status = probeRelay(context.Background(), file, "rtsp://127.0.0.1:8554/cam1"); video != nil || strings.Contains(status, "private-") {
		t.Fatal("failed probe exposed a command error")
	}
}

func TestFFmpegFallbackReportsActualDimensionsWithoutExposingStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	file := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(file, []byte("#!/bin/sh\n"+rtspTimeoutFixture+"printf '%s\\n' '  Stream #0:0: Video: hevc (Main), yuv420p(tv, bt709), 2560x1440, 15 fps, 15 tbr, 90k tbn, 2 Mb/s' >&2\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	video, status := probeRelayWithFFmpeg(context.Background(), file, "rtsp://127.0.0.1:8554/cam1")
	if video == nil || video.Codec != "hevc" || video.Profile != "Main" || video.Width != 2560 || video.Height != 1440 || video.PixelFormat != "yuv420p" || video.FrameRate != "15/1" || video.BitRate != "2000000" || !strings.Contains(status, "ffprobe 不可用") {
		t.Fatalf("fallback probe=%+v status=%s", video, status)
	}
	if err := os.WriteFile(file, []byte("#!/bin/sh\necho 'private-token-private-url' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if video, status = probeRelayWithFFmpeg(context.Background(), file, "rtsp://127.0.0.1:8554/cam1"); video != nil || strings.Contains(status, "private-") {
		t.Fatal("failed FFmpeg probe exposed command output")
	}
}
