package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
)

// syntheticProbeRelay keeps the task-lifecycle fake but reads real loopback
// go2rtc producer counters. No registered camera or Xiaomi account is used.
type syntheticProbeRelay struct {
	fakeProbeRelay
	url string
	api string
}

func (f *syntheticProbeRelay) ProbeRTSPURL(string) string { return f.url }
func (f *syntheticProbeRelay) ProbeSnapshot(ctx context.Context, _ string) (go2rtc.ProbeSnapshot, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.api+"/api/streams?src=synthetic", nil)
	if err != nil {
		return go2rtc.ProbeSnapshot{}, err
	}
	resp, err := (&http.Client{Timeout: time.Second}).Do(req)
	if err != nil {
		return go2rtc.ProbeSnapshot{}, err
	}
	defer resp.Body.Close()
	var data struct {
		Producers []struct {
			ID    uint32 `json:"id"`
			Bytes int64  `json:"bytes_recv"`
		} `json:"producers"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&data) != nil || len(data.Producers) != 1 || data.Producers[0].ID == 0 {
		return go2rtc.ProbeSnapshot{}, errors.New("synthetic producer unavailable")
	}
	p := data.Producers[0]
	return go2rtc.ProbeSnapshot{ProducerID: strconv.FormatUint(uint64(p.ID), 10), BytesReceived: p.Bytes, AudioTracks: []string{}}, nil
}

// A real optional check is needed because shell fixtures cannot catch invalid
// FFmpeg demuxer flags, startup parsing or conflicting progress output pipes.
func TestQualityProbeMeasuresSyntheticRTSPWithRealFFmpeg(t *testing.T) {
	if testing.Short() {
		t.Skip("optional local media integration test")
	}
	binary, err := filepath.Abs("../../../bin/go2rtc")
	if err != nil {
		t.Fatal(err)
	}
	version, err := exec.Command(binary, "-version").Output()
	if err != nil || !strings.Contains(string(version), "version 1.10.0") {
		t.Skip("deployed go2rtc 1.10.0 binary unavailable")
	}
	ffmpeg := findFFmpeg("")
	if ffmpeg == "" {
		t.Skip("FFmpeg unavailable")
	}
	encoders, err := exec.Command(ffmpeg, "-hide_banner", "-encoders").Output()
	if err != nil || !strings.Contains(string(encoders), "libx264") {
		t.Skip("FFmpeg libx264 synthetic encoder unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var reservations []net.Listener
	freeAddr := func() string {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		reservations = append(reservations, listener)
		return listener.Addr().String()
	}
	apiAddr, rtspAddr := freeAddr(), freeAddr()
	for _, listener := range reservations {
		_ = listener.Close()
	}
	raw, err := json.Marshal(map[string]any{
		"api":     map[string]any{"listen": apiAddr},
		"rtsp":    map[string]any{"listen": rtspAddr},
		"webrtc":  map[string]any{"listen": ""},
		"streams": map[string]any{"synthetic": nil},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := exec.CommandContext(ctx, binary, "-c", string(raw))
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Process.Kill(); _ = server.Wait() }()
	api := "http://" + apiAddr
	client := &http.Client{Timeout: 100 * time.Millisecond}
	ready := false
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		resp, err := client.Get(api + "/api/streams?src=synthetic")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				conn, err := net.DialTimeout("tcp", rtspAddr, 100*time.Millisecond)
				if err == nil {
					_ = conn.Close()
					ready = true
					break
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ready {
		t.Fatal("isolated go2rtc did not start")
	}
	source := (&url.URL{Scheme: "rtsp", Host: rtspAddr, Path: "/synthetic"}).String()
	// Frequent keyframes make startup deterministic; the default GOP can
	// otherwise exceed the production eight-second startup allowance.
	publisher := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-re", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=15", "-c:v", "libx264", "-g", "15", "-preset", "ultrafast", "-tune", "zerolatency", "-pix_fmt", "yuv420p", "-f", "rtsp", source)
	if err := publisher.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = publisher.Process.Kill(); _ = publisher.Wait() }()
	relay := &syntheticProbeRelay{url: source, api: api}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		if snap, err := relay.ProbeSnapshot(ctx, "synthetic"); err == nil && snap.BytesReceived > 0 {
			ready = true
			break
		}
		ready = false
		time.Sleep(20 * time.Millisecond)
	}
	if !ready {
		t.Fatal("synthetic RTSP publisher did not start")
	}
	p := newQualityProbeRegistry(ctx, relay, ffmpeg)
	p.startupTimeout = 8 * time.Second
	p.sampleWindow = 500 * time.Millisecond
	result := p.measureCandidate(ctx, "qp_synthetic_0", "hd")
	if result.Status != "success" || result.Video == nil {
		t.Fatalf("real probe failed: %+v", result)
	}
	v := result.Video
	if v.Codec != "h264" || v.Width != 320 || v.Height != 240 || v.FrameRate != "15/1" || v.PixelFormat != "yuv420p" {
		t.Fatalf("wrong real video metadata: %+v", v)
	}
	if result.AverageReceiveBitrate == nil || *result.AverageReceiveBitrate <= 0 || result.MeasurementWindow == nil || *result.MeasurementWindow < .5 {
		t.Fatalf("no real producer counter sample: %+v", result)
	}
}
