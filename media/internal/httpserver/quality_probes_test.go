package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
)

type fakeProbeRelay struct {
	mu             sync.Mutex
	registered     []string
	removed        []string
	options        []go2rtc.ProbeOptions
	frozen         []string
	released       []string
	registerError  bool
	removeFailures int
	snapshots      int
	resetCounter   bool
}

// RTSP's demuxer accepts -timeout; -rw_timeout caused the deployed FFmpeg
// 7.1 binary to reject the entire input before opening a consumer.
const rtspTimeoutFixture = "timeout_seen=0\nfor argument do\n  case \"$argument\" in\n    -rw_timeout) exit 8 ;;\n    -timeout) timeout_seen=1 ;;\n  esac\ndone\n[ \"$timeout_seen\" = 1 ] || exit 9\n"

func (f *fakeProbeRelay) FreezeProbeSource(streamID, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.frozen = append(f.frozen, id)
	return nil
}
func (f *fakeProbeRelay) ReleaseProbeSource(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released = append(f.released, id)
}
func (f *fakeProbeRelay) Diagnostics(context.Context, string) (go2rtc.StreamDiagnostics, error) {
	return go2rtc.StreamDiagnostics{}, nil
}
func (f *fakeProbeRelay) RegisterProbeSource(ctx context.Context, streamID, name, subtype string, options go2rtc.ProbeOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.registered = append(f.registered, name)
	f.options = append(f.options, options)
	if f.registerError {
		return errors.New("private-source-error")
	}
	return nil
}
func (f *fakeProbeRelay) RemoveProbeSource(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, name)
	if f.removeFailures > 0 {
		f.removeFailures--
		return errors.New("private-cleanup-error")
	}
	return nil
}
func (f *fakeProbeRelay) ProbeRTSPURL(name string) string { return "rtsp://127.0.0.1:18554/" + name }
func (f *fakeProbeRelay) ProbeSnapshot(context.Context, string) (go2rtc.ProbeSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snapshots++
	identity := "producer-1"
	if f.resetCounter && f.snapshots > 1 {
		identity = "producer-2"
	}
	return go2rtc.ProbeSnapshot{ProducerID: identity, BytesReceived: int64(f.snapshots) * 10000, AudioTracks: []string{"AAC"}}, nil
}

func waitForProbeRegistry(t *testing.T, p *qualityProbeRegistry) {
	t.Helper()
	done := make(chan struct{})
	go func() { p.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("probe did not clean up")
	}
}

func TestQualityProbeRunsFixedCandidatesAndPreservesOptions(t *testing.T) {
	f := &fakeProbeRelay{}
	p := newQualityProbeRegistry(context.Background(), f, "")
	p.measure = func(ctx context.Context, name, subtype string) qualityProbeResult {
		r := newProbeResult(subtype, "success")
		r.Video = &qualityProbeVideo{Codec: "hevc", Width: 2560, Height: 1440}
		return r
	}
	channel, subdid := "2", "private-did"
	task, status := p.start("cam1", go2rtc.ProbeOptions{Channel: &channel, Subdid: &subdid})
	if status != 202 || task.CandidateCount != 10 || task.State != "queued" {
		t.Fatalf("invalid accepted task: %+v %d", task, status)
	}
	waitForProbeRegistry(t, p)
	task, _ = p.get(task.ProbeID)
	if task.State != "completed" || task.CompletedCandidates != 10 || task.FinishedAt == nil || task.CurrentCandidate != nil {
		t.Fatalf("invalid final task: %+v", task)
	}
	var subtypes []string
	for _, r := range task.Results {
		if r.Status != "success" {
			t.Fatal("missing result")
		}
		subtypes = append(subtypes, r.Subtype)
	}
	if !reflect.DeepEqual(subtypes, go2rtc.ProbeSubtypes()) || len(f.registered) != 10 || !reflect.DeepEqual(f.registered, f.removed) || len(f.frozen) != 1 || !reflect.DeepEqual(f.frozen, f.released) {
		t.Fatal("scan did not freeze, traverse, or release all temporary sources")
	}
	for _, options := range f.options {
		if *options.Channel != channel || *options.Subdid != subdid {
			t.Fatal("scan changed captured options")
		}
	}
	raw, _ := json.Marshal(task)
	if strings.Contains(string(raw), "private-") || strings.Contains(string(raw), "rtsp://") {
		t.Fatal("task exposed credentials or source")
	}
	state, status := p.cancel(task.ProbeID)
	if state != "completed" || status != 200 {
		t.Fatal("terminal cancel is not idempotent")
	}
}

func TestQualityProbeCancellationLimitsTTLAndShutdown(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(map[bool]string{false: "delete", true: "shutdown"}[shutdown], func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			f := &fakeProbeRelay{}
			p := newQualityProbeRegistry(ctx, f, "")
			entered := make(chan struct{})
			p.measure = func(ctx context.Context, name, subtype string) qualityProbeResult {
				close(entered)
				<-ctx.Done()
				return newProbeResult(subtype, "cancelled")
			}
			task, status := p.start("cam1", go2rtc.ProbeOptions{})
			if status != 202 {
				t.Fatal(status)
			}
			<-entered
			if _, status = p.start("cam1", go2rtc.ProbeOptions{}); status != 409 {
				t.Fatal("camera concurrency not limited")
			}
			if _, status = p.start("cam2", go2rtc.ProbeOptions{}); status != 429 {
				t.Fatal("global concurrency not limited")
			}
			if shutdown {
				stop()
			} else {
				if state, status := p.cancel(task.ProbeID); state != "cancelling" || status != 202 {
					t.Fatal("cancel not accepted")
				}
			}
			waitForProbeRegistry(t, p)
			final, _ := p.get(task.ProbeID)
			if final.State != "cancelled" || len(f.registered) != 1 || !reflect.DeepEqual(f.registered, f.removed) || len(f.released) != 1 {
				t.Fatal("cancel left an active consumer or alias")
			}
			for _, r := range final.Results {
				if r.Status != "cancelled" {
					t.Fatal("cancel left pending rows")
				}
			}
			p.now = func() time.Time { return final.FinishedAt.Add(probeRetention + time.Second) }
			if _, ok := p.get(task.ProbeID); ok {
				t.Fatal("expired task retained")
			}
			if _, status := p.cancel(task.ProbeID); status != 404 {
				t.Fatal("unknown cancel not 404")
			}
		})
	}
}

func TestQualityProbeEveryFailurePathCleansAlias(t *testing.T) {
	for _, status := range []string{"success", "connect_failed", "timeout", "no_video", "probe_unavailable", "internal_error"} {
		t.Run(status, func(t *testing.T) {
			f := &fakeProbeRelay{}
			p := newQualityProbeRegistry(context.Background(), f, "")
			p.measure = func(context.Context, string, string) qualityProbeResult { return newProbeResult("", status) }
			task, _ := p.start("cam1", go2rtc.ProbeOptions{})
			waitForProbeRegistry(t, p)
			if len(f.registered) == 0 || !reflect.DeepEqual(f.registered, f.removed) {
				t.Fatal("failure leaked source")
			}
			final, _ := p.get(task.ProbeID)
			if status == "probe_unavailable" {
				if final.State != "failed" {
					t.Fatal("missing tool reported completed")
				}
				for _, r := range final.Results {
					if r.Status != "probe_unavailable" {
						t.Fatal("missing tool left pending rows")
					}
				}
			}
		})
	}
	f := &fakeProbeRelay{registerError: true}
	p := newQualityProbeRegistry(context.Background(), f, "")
	p.measure = func(context.Context, string, string) qualityProbeResult {
		t.Error("consumer opened after failed registration")
		return qualityProbeResult{}
	}
	p.start("cam1", go2rtc.ProbeOptions{})
	waitForProbeRegistry(t, p)
	if !reflect.DeepEqual(f.registered, f.removed) {
		t.Fatal("lost registration response leaked source")
	}
}

func TestQualityProbeCleanupRetryFailureStopsScanAndTotalTimeout(t *testing.T) {
	for _, failures := range []int{2, 30} {
		t.Run(map[int]string{2: "retried", 30: "failed"}[failures], func(t *testing.T) {
			f := &fakeProbeRelay{removeFailures: failures}
			p := newQualityProbeRegistry(context.Background(), f, "")
			p.measure = func(ctx context.Context, name, subtype string) qualityProbeResult {
				return newProbeResult(subtype, "connect_failed")
			}
			task, _ := p.start("cam1", go2rtc.ProbeOptions{})
			waitForProbeRegistry(t, p)
			final, _ := p.get(task.ProbeID)
			if failures == 2 && (final.State != "completed" || len(f.removed) != 12) {
				t.Fatal("cleanup retry failed")
			}
			if failures == 30 && (final.State != "failed" || len(f.registered) != 1 || len(f.removed) != 3 || len(final.Warnings) != 1) {
				t.Fatal("scan continued after cleanup failed")
			}
		})
	}
	f := &fakeProbeRelay{}
	p := newQualityProbeRegistry(context.Background(), f, "")
	p.totalTimeout = 20 * time.Millisecond
	p.measure = func(ctx context.Context, name, subtype string) qualityProbeResult {
		<-ctx.Done()
		return newProbeResult(subtype, "cancelled")
	}
	task, _ := p.start("cam1", go2rtc.ProbeOptions{})
	waitForProbeRegistry(t, p)
	final, _ := p.get(task.ProbeID)
	if final.State != "failed" || len(f.removed) != 1 {
		t.Fatal("total timeout did not clean up")
	}
	for _, r := range final.Results {
		if r.Status != "timeout" {
			t.Fatal("total timeout left pending rows")
		}
	}
}

func TestQualityProbeRoutesRequireManagementAuthAndRejectArbitraryInput(t *testing.T) {
	cfg := config.Config{ServiceToken: "test-probe-secret"}
	h := New(cfg, nil, nil, nil, nil, nil)
	for _, path := range []string{"/streams/probes", "/streams/probes/qp_test"} {
		for _, method := range []string{"GET", "POST", "DELETE"} {
			req := httptest.NewRequest(method, path, nil)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != 401 {
				t.Fatalf("unguarded probe route: %s %s = %d", method, path, w.Code)
			}
		}
	}
	s := &Server{}
	for _, body := range []string{`{"stream_id":"cam1","source":"xiaomi://private"}`, `{"stream_id":"cam1","subtypes":["hd"]}`, `{"stream_id":"cam1","channel":"x"} {}`, `{"stream_id":"../bad"}`, `{"stream_id":"cam1","channel":"` + strings.Repeat("x", 129) + `"}`} {
		w := httptest.NewRecorder()
		s.handleQualityProbes(w, httptest.NewRequest("POST", "/streams/probes", strings.NewReader(body)))
		if w.Code != 400 || strings.Contains(w.Body.String(), "xiaomi://") {
			t.Fatal("unsafe or unbounded input accepted")
		}
	}
	f := &fakeProbeRelay{}
	s.qualityProbes = newQualityProbeRegistry(context.Background(), f, "")
	w := httptest.NewRecorder()
	s.handleQualityProbe(w, httptest.NewRequest("GET", "/streams/probes/qp_unknown", nil))
	if w.Code != 404 {
		t.Fatal("unknown task not 404")
	}
}

func TestPersistentProbeConsumerSamplesFramesAndRejectsCounterReset(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses a POSIX shell")
	}
	binary := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\n" + rtspTimeoutFixture + "printf '  Stream #0:0: Video: hevc (Main), yuv420p, 2560x1440, 15 fps\\n' >&2\ni=1\nwhile [ $i -lt 100 ]; do\n  printf 'frame=%s\\nprogress=continue\\n' \"$i\"\n  i=$((i+1))\n  sleep 0.02\ndone\n"
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, reset := range []bool{false, true} {
		f := &fakeProbeRelay{resetCounter: reset}
		p := newQualityProbeRegistry(context.Background(), f, binary)
		p.sampleWindow = 100 * time.Millisecond
		p.startupTimeout = time.Second
		result := p.measureCandidate(context.Background(), "qp_test", "hd")
		if result.Status != "success" || result.Video == nil || result.Video.Width != 2560 || result.Video.DeclaredBitRate != nil {
			t.Fatalf("consumer failed: %+v", result)
		}
		if reset && (result.AverageReceiveBitrate != nil || result.MeasurementWindow != nil) {
			t.Fatal("reset yielded a false bitrate")
		}
		if !reset && (result.AverageReceiveBitrate == nil || *result.AverageReceiveBitrate <= 0 || result.MeasurementWindow == nil || *result.MeasurementWindow < 0.1) {
			t.Fatal("consumer did not sample the fixed window")
		}
	}
	// A codec header alone does not prove a video packet/frame arrived.
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf 'Stream #0:0: Video: hevc (Main), yuv420p, 2560x1440, 15 fps\\n' >&2\nexec sleep 3\n"), 0700); err != nil {
		t.Fatal(err)
	}
	p := newQualityProbeRegistry(context.Background(), &fakeProbeRelay{}, binary)
	p.startupTimeout = 30 * time.Millisecond
	result := p.measureCandidate(context.Background(), "qp_test", "hd")
	if result.Status != "timeout" || result.Video != nil || result.AverageReceiveBitrate != nil {
		t.Fatal("header without packets was accepted")
	}
}

func TestProbeVideoAllowlistRejectsRawDecoderStrings(t *testing.T) {
	video := normalizeProbeVideo(&videoProbe{Codec: "hevc", Profile: "private-profile-token", Width: 1920, Height: 1080, PixelFormat: "private-token", FrameRate: "private-token", BitRate: "N/A"})
	raw, _ := json.Marshal(video)
	if video == nil || strings.Contains(string(raw), "private-") || video.DeclaredBitRate != nil {
		t.Fatal("unsafe decoder output returned")
	}
	if normalizeProbeVideo(&videoProbe{Codec: "private-token", Width: 1920, Height: 1080}) != nil {
		t.Fatal("unrecognized codec returned")
	}
}

func TestFFprobeOnlyConsumerReadsPacketMetadataAndKeepsSampling(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses a POSIX shell")
	}
	binary := filepath.Join(t.TempDir(), "ffprobe")
	script := "#!/bin/sh\n" + rtspTimeoutFixture + "packets=0\nfor argument do\n  [ \"$argument\" = -show_packets ] && packets=1\ndone\nif [ \"$packets\" = 1 ]; then\n  i=1\n  while [ $i -lt 100 ]; do\n    printf 'packet|size=1500\\n'\n    i=$((i+1))\n    sleep 0.02\n  done\nelse\n  printf '%s' '{\"streams\":[{\"codec_name\":\"hevc\",\"profile\":\"Main\",\"width\":2560,\"height\":1440,\"pix_fmt\":\"yuv420p\",\"avg_frame_rate\":\"15/1\",\"bit_rate\":\"2000000\",\"nb_read_packets\":\"1\"}]}'\nfi\n"
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	p := newQualityProbeRegistry(context.Background(), &fakeProbeRelay{}, "")
	p.tools = func() (string, string) { return "", binary }
	p.sampleWindow = 100 * time.Millisecond
	p.startupTimeout = time.Second
	result := p.measureCandidate(context.Background(), "qp_ffprobe", "sd")
	if result.Status != "success" || result.Video == nil || result.Video.Width != 2560 || result.Video.FrameRate != "15/1" || result.Video.DeclaredBitRate == nil || *result.Video.DeclaredBitRate != 2000000 || result.AverageReceiveBitrate == nil || result.MeasurementWindow == nil {
		t.Fatalf("ffprobe-only failed: %+v", result)
	}
	// Metadata without an actual packet is unusable, even when dimensions exist.
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s' '{\"streams\":[{\"codec_name\":\"hevc\",\"width\":2560,\"height\":1440,\"nb_read_packets\":\"0\"}]}'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if readProbePacketMetadata(context.Background(), binary, "rtsp://127.0.0.1:18554/qp_test") != nil {
		t.Fatal("ffprobe metadata without packets accepted")
	}
	p.tools = func() (string, string) { return "", "" }
	result = p.measureCandidate(context.Background(), "qp_unavailable", "hd")
	if result.Status != "probe_unavailable" || result.Video != nil || result.AverageReceiveBitrate != nil {
		t.Fatal("missing binaries fabricated a result")
	}
}
