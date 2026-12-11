package recorder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRelaySnapshotUsesRegisteredCameraWithoutAnalyzer(t *testing.T) {
	want := makeTestJPEG(t)
	var requests atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		if req.URL.Path != "/api/frame.jpeg" || req.URL.Query().Get("src") != "cam1" {
			t.Error("relay request must select the registered live source")
		}
		_, _ = w.Write(want)
	}))
	defer relay.Close()
	r := &Recorder{rtspURLs: map[string]string{"cam1": "rtsp://relay/cam1", "demo": "mock://demo"}}
	r.SetGo2RTC(relay.URL, true)
	if frame, ok := r.FetchRelaySnapshot(context.Background(), "cam1"); !ok || !bytes.Equal(frame, want) {
		t.Fatal("relay frame was not returned")
	}
	for _, stream := range []string{"missing", "demo"} {
		if _, ok := r.FetchRelaySnapshot(context.Background(), stream); ok {
			t.Fatalf("unexpected relay frame for %s", stream)
		}
	}
	if requests.Load() != 1 {
		t.Fatal("unregistered or synthetic sources must not invoke the relay")
	}
}

type recordingStorage struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (s *recordingStorage) Put(key string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[key] = bytes.Clone(data)
	return nil
}

func (s *recordingStorage) SignURL(string, int64) (string, int64, bool) {
	return "", 0, false
}

func newTestRecorder(t *testing.T) (*Recorder, *recordingStorage) {
	t.Helper()
	return newTestRecorderAt(t, t.TempDir())
}

func newTestRecorderAt(t *testing.T, root string) (*Recorder, *recordingStorage) {
	t.Helper()
	// Prevent host ffmpeg installations from affecting the capture/export branch.
	t.Setenv("PATH", t.TempDir())
	r, err := New(filepath.Join(root, "media.db"), filepath.Join(root, "segments"),
		filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 10, true, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	st := &recordingStorage{objects: make(map[string][]byte)}
	r.SetStorage(st)
	return r, st
}

func assertDatedMediaPath(t *testing.T, key, category, streamID, extension string, before, after time.Time) {
	t.Helper()
	beijing := time.FixedZone("Asia/Shanghai", 8*60*60)
	valid := false
	for _, instant := range []time.Time{before, after} {
		prefix := category + "/" + instant.In(beijing).Format("2006/01/02/15") + "/" + streamID + "/"
		if strings.HasPrefix(key, prefix) && !strings.Contains(strings.TrimPrefix(key, prefix), "/") {
			valid = true
		}
	}
	if !valid {
		t.Fatalf("path %q is not under %s/<Beijing year/month/day/hour>/%s/", key, category, streamID)
	}
	if path.Ext(key) != extension {
		t.Fatalf("path %q extension = %q, want %q", key, path.Ext(key), extension)
	}
}

func assertStoredContent(t *testing.T, r *Recorder, st *recordingStorage, key string) []byte {
	t.Helper()
	local, err := os.ReadFile(filepath.Join(r.dataRoot(), filepath.FromSlash(key)))
	if err != nil {
		t.Fatalf("read local media %q: %v", key, err)
	}
	st.mu.Lock()
	uploaded, exists := st.objects[key]
	st.mu.Unlock()
	if !exists {
		t.Fatalf("media %q was not uploaded", key)
	}
	if len(local) == 0 || !bytes.Equal(local, uploaded) {
		t.Fatalf("local media and uploaded object %q differ or are empty", key)
	}
	return local
}

func makeTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 64; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x * 3), G: uint8(y * 5), B: uint8((x + y) * 2), A: 255})
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestCaptureEventSnapshotWithBoxesArchivesBothImages(t *testing.T) {
	r, st := newTestRecorder(t)
	raw := makeTestJPEG(t)
	boxed := append(bytes.Clone(raw), 0)
	frameTime := time.Now().Truncate(time.Millisecond)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/snapshot-with-boxes/cam1" || req.Header.Get("Authorization") != "Bearer test-analyzer-token" {
			t.Error("unexpected snapshot request")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jpeg": raw, "annotated_jpeg": boxed, "wall_time_ms": frameTime.UnixMilli()})
	}))
	defer srv.Close()
	r.SetAnalyzerHTTPBase(srv.URL)
	r.SetAnalyzerServiceToken("test-analyzer-token")

	rawPath, annotatedPath, wallMS, err := r.CaptureEventSnapshotWithBoxes(context.Background(), "cam1")
	if err != nil || rawPath == annotatedPath || wallMS != frameTime.UnixMilli() {
		t.Fatalf("unexpected annotated snapshot result: %q %q %d %v", rawPath, annotatedPath, wallMS, err)
	}
	for name, expected := range map[string][]byte{rawPath: raw, annotatedPath: boxed} {
		assertDatedMediaPath(t, name, "images/events", "cam1", ".jpg", frameTime, frameTime)
		if data := assertStoredContent(t, r, st, name); !bytes.Equal(data, expected) {
			t.Errorf("snapshot %q differs from its analyzer response", name)
		}
	}
}

func newSnapshotRecorderWithFFmpeg(t *testing.T, fallbackJPEG []byte) (*Recorder, *recordingStorage, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake ffmpeg helper requires a POSIX shell")
	}
	root := t.TempDir()
	inputPath := filepath.Join(root, "fallback.jpg")
	if err := os.WriteFile(inputPath, fallbackJPEG, 0o644); err != nil {
		t.Fatal(err)
	}
	argsPath := filepath.Join(root, "ffmpeg-args.txt")
	ffmpegPath := filepath.Join(root, "fake-ffmpeg")
	// PATH is isolated below, so the helper must invoke cat by its absolute path.
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"-hide_banner\" ]; then exit 0; fi\n" +
		"printf '%s\\n' \"$@\" > " + shellQuote(argsPath) + "\n" +
		"last=\"\"\nfor arg in \"$@\"; do last=\"$arg\"; done\n" +
		"[ \"$last\" = pipe:1 ] || exit 7\n" +
		"/bin/cat " + shellQuote(inputPath) + "\n"
	if err := os.WriteFile(ffmpegPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	r, err := New(filepath.Join(root, "media.db"), filepath.Join(root, "segments"),
		filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 10, true, ffmpegPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	st := &recordingStorage{objects: make(map[string][]byte)}
	r.SetStorage(st)
	r.rtspURLs["cam1"] = "rtsp://camera/stream"
	return r, st, argsPath
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func TestSnapshotsSeparatePurposesAndUpload(t *testing.T) {
	r, st := newTestRecorder(t)
	cases := []struct {
		name     string
		purpose  SnapshotPurpose
		category string
	}{
		{"ordinary", SnapshotDefault, "images/snapshots"},
		{"event", SnapshotEvent, "images/events"},
		{"calibration", SnapshotCalibration, "basemaps"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := time.Now()
			key, wallMS, err := r.GetSnapshotForPurpose(context.Background(), "cam1", 123, tc.purpose)
			if err != nil {
				t.Fatal(err)
			}
			assertDatedMediaPath(t, key, tc.category, "cam1", ".jpg", before, time.Now())
			if wallMS < before.UnixMilli() {
				t.Fatalf("snapshot wall time %d precedes capture", wallMS)
			}
			if _, err := jpeg.Decode(bytes.NewReader(assertStoredContent(t, r, st, key))); err != nil {
				t.Fatalf("snapshot is not a valid JPEG: %v", err)
			}
		})
	}
	before := time.Now()
	key, _, err := r.GetSnapshot(context.Background(), "cam1", 123)
	if err != nil {
		t.Fatal(err)
	}
	assertDatedMediaPath(t, key, "images/snapshots", "cam1", ".jpg", before, time.Now())
	assertStoredContent(t, r, st, key)
}

func TestSnapshotPrefersAnalyzerLongLivedFrame(t *testing.T) {
	wantJPEG := makeTestJPEG(t)
	r, st, ffmpegArgs := newSnapshotRecorderWithFFmpeg(t, makeTestJPEG(t))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(wantJPEG)
	}))
	defer server.Close()
	r.SetAnalyzerHTTPBase(server.URL)
	r.SetAnalyzerServiceToken("test-analyzer-service-token")

	key, _, err := r.GetSnapshotForPurpose(context.Background(), "cam1", 0, SnapshotDefault)
	if err != nil {
		t.Fatal(err)
	}
	if got := assertStoredContent(t, r, st, key); !bytes.Equal(got, wantJPEG) {
		t.Fatal("snapshot did not use the analyzer's latest JPEG")
	}
	if _, err := os.Stat(ffmpegArgs); !os.IsNotExist(err) {
		t.Fatalf("one-shot ffmpeg should not run when the analyzer has a valid frame; stat error: %v", err)
	}
}

func TestAnalysisSnapshotUsesOnlyTheRequestedDetectionFrame(t *testing.T) {
	wantJPEG := makeTestJPEG(t)
	r, st, ffmpegArgs := newSnapshotRecorderWithFFmpeg(t, wantJPEG)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/event-frame/cam1" || req.Header.Get("Authorization") != "Bearer test-analyzer-service-token" {
			t.Errorf("unexpected route or missing service token: %s", req.URL)
		}
		if req.URL.Query().Get("event_id") != "de_0123456789abcdef" {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(wantJPEG)
	}))
	defer server.Close()
	r.SetAnalyzerHTTPBase(server.URL)
	r.SetAnalyzerServiceToken("test-analyzer-service-token")
	key, err := r.CaptureAnalysisSnapshot(context.Background(), "cam1", "de_0123456789abcdef", time.Now().UnixMilli())
	if err != nil || !bytes.Equal(assertStoredContent(t, r, st, key), wantJPEG) {
		t.Fatalf("exact image failed: %s %v", key, err)
	}
	if path, err := r.CaptureAnalysisSnapshot(context.Background(), "cam1", "de_missing", time.Now().UnixMilli()); path != "" || !errors.Is(err, ErrAnalysisFrameUnavailable) {
		t.Fatalf("missing detection returned a substitute image: %s %v", path, err)
	}
	if _, err := os.Stat(ffmpegArgs); !os.IsNotExist(err) {
		t.Fatalf("exact lookup ran substitute FFmpeg capture: %v", err)
	}
}

func TestSnapshotFallbackWaitsForFramesAndRejectsBadAnalyzerJPEG(t *testing.T) {
	fallbackJPEG := makeTestJPEG(t)
	r, st, ffmpegArgs := newSnapshotRecorderWithFFmpeg(t, fallbackJPEG)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(bytes.Repeat([]byte("not-a-jpeg"), 20))
	}))
	defer server.Close()
	r.SetAnalyzerHTTPBase(server.URL)
	r.SetAnalyzerServiceToken("test-analyzer-service-token")

	key, _, err := r.GetSnapshotForPurpose(context.Background(), "cam1", 0, SnapshotDefault)
	if err != nil {
		args, _ := os.ReadFile(ffmpegArgs)
		t.Fatalf("snapshot fallback failed: %v; ffmpeg args: %s", err, args)
	}
	if got := assertStoredContent(t, r, st, key); !bytes.Equal(got, fallbackJPEG) {
		t.Fatal("snapshot did not use the valid ffmpeg fallback frame")
	}
	args, err := os.ReadFile(ffmpegArgs)
	if err != nil {
		t.Fatalf("ffmpeg fallback was not invoked: %v", err)
	}
	if !strings.Contains(string(args), "-skip_frame") || !strings.Contains(string(args), "nokey") || !strings.Contains(string(args), "-frames:v") {
		t.Fatalf("ffmpeg should wait for a keyframe before capturing; args were:\n%s", args)
	}
}

func TestRealStreamSnapshotDoesNotReturnSyntheticImage(t *testing.T) {
	r, st := newTestRecorder(t)
	r.rtspURLs["cam1"] = "rtsp://camera/stream"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("not a jpeg"))
	}))
	defer server.Close()
	r.SetAnalyzerHTTPBase(server.URL)
	r.SetAnalyzerServiceToken("test-analyzer-service-token")

	if _, _, err := r.GetSnapshotForPurpose(context.Background(), "cam1", 0, SnapshotDefault); err == nil {
		t.Fatal("expected a real-stream snapshot error when neither capture path returns a valid image")
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.objects) != 0 {
		t.Fatalf("invalid/synthetic snapshot was uploaded: %v", st.objects)
	}
}

func TestRecordedEventSnapshotUsesCoveringRealSegment(t *testing.T) {
	frame := makeTestJPEG(t)
	r, st, argsFile := newSnapshotRecorderWithFFmpeg(t, frame)
	wallTime := time.Now().Add(-2 * time.Hour).Truncate(time.Millisecond)
	start := wallTime.Add(-1250 * time.Millisecond).UnixMilli()
	segmentPath := filepath.Join("segments", "cam1", "event.mp4")
	filename := filepath.Join(r.dataRoot(), segmentPath)
	if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte("recorded fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.exec(`INSERT INTO segments
		(segment_id, stream_id, path, start_pts, end_pts, start_wall_ms, end_wall_ms, codec, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'h264', ?)`,
		"real", "cam1", filepath.ToSlash(segmentPath), start, start+5000, start, start+5000, start+5000); err != nil {
		t.Fatal(err)
	}
	key, err := r.CaptureRecordedEventSnapshot(context.Background(), "cam1", wallTime.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	assertDatedMediaPath(t, key, "images/events", "cam1", ".jpg", wallTime, wallTime)
	if !bytes.Equal(assertStoredContent(t, r, st, key), frame) {
		t.Fatal("expected the decoded frame")
	}
	args, err := os.ReadFile(argsFile)
	if err != nil || !strings.Contains(string(args), "-ss\n1.250\n-i\n") || !strings.Contains(string(args), filename) {
		t.Fatalf("wrong recording or event offset: %s; %v", args, err)
	}
	preview, err := r.RecordedSnapshotPreview(context.Background(), "cam1", wallTime.UnixMilli())
	if err != nil || !bytes.Equal(preview, frame) {
		t.Fatalf("inline preview did not use the recorded JPEG: %v", err)
	}
	st.mu.Lock()
	numArchived := len(st.objects)
	st.mu.Unlock()
	if numArchived != 1 {
		t.Fatalf("inline preview wrote an extra archive object: %d", numArchived)
	}
	for _, ms := range []int64{start - 1, start + 5000} {
		if _, err := r.CaptureRecordedEventSnapshot(context.Background(), "cam1", ms); !errors.Is(err, ErrClipRecordingUnavailable) {
			t.Fatalf("expected no snapshot for time outside the recording: %v", err)
		}
	}
}

func TestConcurrentSnapshotsKeepDistinctObjects(t *testing.T) {
	r, st := newTestRecorder(t)
	const captures = 16
	start := make(chan struct{})
	keys := make(chan string, captures)
	errs := make(chan error, captures)
	var wg sync.WaitGroup
	for range captures {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			key, _, err := r.GetSnapshot(context.Background(), "cam1", 123)
			if err != nil {
				errs <- err
				return
			}
			keys <- key
		}()
	}
	close(start)
	wg.Wait()
	close(keys)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for key := range keys {
		if seen[key] {
			t.Fatalf("concurrent snapshots overwrote object %q", key)
		}
		seen[key] = true
		assertStoredContent(t, r, st, key)
	}
	if len(seen) != captures {
		t.Fatalf("captured %d objects, want %d", len(seen), captures)
	}
}

func TestExportClipPreviewIsAnImageAndUploaded(t *testing.T) {
	r, st := newTestRecorder(t)
	before := time.Now()
	id, key, _, err := r.ExportClip(context.Background(), "cam1", 3000, 4000, 1000, 1000)
	if err != nil {
		t.Fatal(err)
	}
	assertDatedMediaPath(t, key, "images/clip-previews", "cam1", ".jpg", before, time.Now())
	if path.Base(key) != id+".jpg" {
		t.Fatalf("clip ID %q does not match preview key %q", id, key)
	}
	if _, err := jpeg.Decode(bytes.NewReader(assertStoredContent(t, r, st, key))); err != nil {
		t.Fatalf("clip preview is not a valid JPEG: %v", err)
	}
}

func TestExportDoesNotReplaceHistoryWithFutureGo2RTCVideo(t *testing.T) {
	r, st := newTestRecorder(t)
	seedTestSegment(t, r, []byte("recorded event video"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		t.Errorf("historical export must not capture a new live video: %s", req.URL)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()
	r.SetGo2RTC(srv.URL, true)
	_, key, _, err := r.ExportClip(context.Background(), "cam1", 3000, 4000, 1000, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if actual := assertStoredContent(t, r, st, key); string(actual) != "recorded event video" {
		t.Fatalf("export returned unrelated video: %q", actual)
	}
}

func seedTestSegment(t *testing.T, r *Recorder, data []byte) {
	t.Helper()
	key := "segments/cam1/segment.mp4"
	abs := filepath.Join(r.dataRoot(), filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, data, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := r.db.Exec(`INSERT INTO segments
		(segment_id, stream_id, path, start_pts, end_pts, start_wall_ms, end_wall_ms, codec, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, "seg1", "cam1", key, 1000, 6000, 1000, 6000, "h264", 6000)
	if err != nil {
		t.Fatal(err)
	}
}

func TestExportCopiedSegmentUploadsVideo(t *testing.T) {
	r, st := newTestRecorder(t)
	video := []byte("existing real MP4 segment")
	seedTestSegment(t, r, video)
	before := time.Now()
	_, key, _, err := r.ExportClip(context.Background(), "cam1", 3000, 4000, 1000, 1000)
	if err != nil {
		t.Fatal(err)
	}
	assertDatedMediaPath(t, key, "videos/clips", "cam1", ".mp4", before, time.Now())
	if actual := assertStoredContent(t, r, st, key); !bytes.Equal(actual, video) {
		t.Fatal("copied clip contents differ")
	}
}

func TestExportFFmpegClipUploadsVideo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ffmpeg stand-in is a POSIX shell script")
	}
	t.Chdir(t.TempDir())
	r, st := newTestRecorderAt(t, filepath.Join("relative", "root'with quote"))
	seedTestSegment(t, r, []byte("input MP4 segment"))
	segmentPath, err := filepath.Abs(filepath.Join(r.dataRoot(), "segments", "cam1", "segment.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	// A list received on stdin uses the file protocol for absolute paths and
	// preserves FFmpeg's quote escaping even when a data directory has quotes.
	t.Setenv("EXPECTED_CONCAT_LINE", "file 'file:"+strings.ReplaceAll(segmentPath, "'", "'\\''")+"'")
	// Keep the executable outside PATH to exercise the configured ffmpeg binary.
	bin := filepath.Join(t.TempDir(), "ffmpeg")
	script := `#!/bin/sh
previous=
for arg in "$@"; do
  if [ "$previous" = "-i" ]; then list="$arg"; fi
  previous="$arg"
  output="$arg"
done
[ "$list" = pipe:0 ] || exit 5
IFS= read -r actual || exit 6
[ "$actual" = "$EXPECTED_CONCAT_LINE" ] || exit 7
printf 'concatenated MP4' > "$output"
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r.ffmpegBin = bin
	r.hasFFmpeg = true
	before := time.Now()
	_, key, _, err := r.ExportClip(context.Background(), "cam1", 3000, 4000, 1000, 1000)
	if err != nil {
		t.Fatal(err)
	}
	assertDatedMediaPath(t, key, "videos/clips", "cam1", ".mp4", before, time.Now())
	if actual := assertStoredContent(t, r, st, key); string(actual) != "concatenated MP4" {
		t.Fatalf("unexpected ffmpeg output: %q", actual)
	}
}

func TestFFmpegCompletedSegmentsAreQueryableAndRetained(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ffmpeg stand-in is a POSIX shell script")
	}
	r, _ := newTestRecorder(t)
	streamDir := filepath.Join(r.recordDir, "cam1")
	if err := os.MkdirAll(streamDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "ffmpeg")
	script := `#!/bin/sh
previous=
list=
for arg in "$@"; do
  if [ "$previous" = "-segment_list" ]; then list="$arg"; fi
  previous="$arg"
  pattern="$arg"
done
[ -n "$list" ] || exit 7
first=$(printf "$pattern" 0)
second=$(printf "$pattern" 1)
printf 'first MP4' > "$first"
printf 'second MP4' > "$second"
printf '"%s",0.000000,5.000000\n' "$first" > "$list"
printf '"%s",5.000000,10.000000\n' "$second" >> "$list"
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r.ffmpegBin = bin
	before := time.Now().UnixMilli()
	if _, err := r.recordFFmpegSegments(context.Background(), "cam1", "rtsp://example.test/live", streamDir, recordingTracks{}); err != nil {
		t.Fatal(err)
	}
	segs, err := r.QuerySegments("cam1", before, before+20000)
	if err != nil || len(segs) != 2 {
		t.Fatalf("query completed segments: %v, %v", segs, err)
	}
	for _, seg := range segs {
		if seg.Codec != "h264" || seg.EndWallMS-seg.StartWallMS != 5000 {
			t.Fatalf("incorrect segment metadata: %+v", seg)
		}
		if _, err := os.Stat(filepath.Join(r.dataRoot(), seg.Path)); err != nil {
			t.Fatal(err)
		}
	}
	// The same indexed files must now be eligible for automatic disk cleanup.
	_, err = r.db.Exec(`UPDATE segments SET end_wall_ms = ?`, time.Now().Add(-11*time.Minute).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	r.cleanOldSegments()
	for _, seg := range segs {
		if _, err := os.Stat(filepath.Join(r.dataRoot(), seg.Path)); !os.IsNotExist(err) {
			t.Fatalf("expired recording was not removed: %v", err)
		}
	}
	segs, err = r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segs) != 0 {
		t.Fatalf("expired index remains: %v, %v", segs, err)
	}
}

func TestExportFFmpegUsesChronologicalSegmentsAndWindowOffset(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ffmpeg stand-in is a POSIX shell script")
	}
	r, st := newTestRecorder(t)
	seedTestSegment(t, r, []byte("first segment"))
	second := "segments/cam1/segment2.mp4"
	if err := os.WriteFile(filepath.Join(r.dataRoot(), second), []byte("second segment"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := r.db.Exec(`INSERT INTO segments (segment_id, stream_id, path, start_pts, end_pts, start_wall_ms, end_wall_ms, codec, created_at) VALUES ('seg2', 'cam1', ?, 6000, 11000, 6000, 11000, 'h264', 11000)`, second)
	if err != nil {
		t.Fatal(err)
	}
	firstAbs, _ := filepath.Abs(filepath.Join(r.dataRoot(), "segments/cam1/segment.mp4"))
	secondAbs, _ := filepath.Abs(filepath.Join(r.dataRoot(), second))
	t.Setenv("EXPECTED_FIRST", "file 'file:"+firstAbs+"'")
	t.Setenv("EXPECTED_SECOND", "file 'file:"+secondAbs+"'")
	bin := filepath.Join(t.TempDir(), "ffmpeg")
	script := `#!/bin/sh
previous=
for arg in "$@"; do
  if [ "$previous" = "-i" ]; then list="$arg"; fi
  if [ "$previous" = "-ss" ]; then offset="$arg"; fi
  previous="$arg"
  output="$arg"
done
[ "$offset" = "1.000" ] || exit 7
[ "$list" = pipe:0 ] || exit 6
IFS= read -r first
IFS= read -r second
[ "$first" = "$EXPECTED_FIRST" ] || exit 8
[ "$second" = "$EXPECTED_SECOND" ] || exit 9
printf 'ordered MP4' > "$output"
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r.ffmpegBin, r.hasFFmpeg = bin, true
	_, key, _, err := r.ExportClip(context.Background(), "cam1", 3000, 9000, 1000, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if path.Ext(key) != ".mp4" || string(assertStoredContent(t, r, st, key)) != "ordered MP4" {
		t.Fatalf("incorrect export: %s", key)
	}
}

func TestCaptureRejectsStreamPathTraversal(t *testing.T) {
	r, _ := newTestRecorder(t)
	for _, id := range []string{"../escape", "../../../../escape", "cam/child", `cam\child`, ""} {
		if _, _, err := r.GetSnapshot(context.Background(), id, 0); err == nil {
			t.Fatalf("accepted snapshot stream ID %q", id)
		}
		if _, _, _, err := r.ExportClip(context.Background(), id, 1000, 2000, 1000, 1000); err == nil {
			t.Fatalf("accepted clip stream ID %q", id)
		}
	}
}

func TestFFmpegIntegrationIndexesPlayableSegment(t *testing.T) {
	bin := os.Getenv("MEDIA_TEST_FFMPEG")
	if bin == "" {
		t.Skip("set MEDIA_TEST_FFMPEG to run with a real ffmpeg binary")
	}
	r, _ := newTestRecorder(t)
	r.ffmpegBin = bin
	for _, mode := range []struct{ name, inputCodec, copyCodec string }{{"transcode", "libx264", ""}, {"copy", "libx264", "h264"}, {"native-hevc", "libx265", "hevc"}} {
		t.Run(mode.name, func(t *testing.T) {
			input := filepath.Join(t.TempDir(), "input.mp4")
			cmd := exec.Command(bin, "-y", "-loglevel", "error", "-f", "lavfi", "-i", "color=c=blue:size=160x90:rate=10", "-t", "2", "-c:v", mode.inputCodec, input)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("generate input: %v: %s", err, out)
			}
			id := "cam-" + mode.name
			dir := filepath.Join(r.recordDir, id)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if _, err := r.recordFFmpegSegments(context.Background(), id, input, dir, recordingTracks{video: mode.copyCodec}); err != nil {
				t.Fatal(err)
			}
			segs, err := r.QuerySegments(id, 0, 0)
			if err != nil || len(segs) != 1 {
				t.Fatalf("real ffmpeg index: %v, %v", segs, err)
			}
			if mode.copyCodec != "" && segs[0].Codec != mode.copyCodec {
				t.Fatalf("incorrect codec: %s", segs[0].Codec)
			}
			if segs[0].EndWallMS-segs[0].StartWallMS < 1900 {
				t.Fatalf("segment duration too short: %+v", segs[0])
			}
			cmd = exec.Command(bin, "-loglevel", "error", "-i", filepath.Join(r.dataRoot(), segs[0].Path), "-f", "null", "-")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("indexed MP4 cannot decode: %v: %s", err, out)
			}
		})
	}
}

func TestClipSegmentsWaitsForClosedPostRoll(t *testing.T) {
	for _, age := range []time.Duration{100 * time.Millisecond, time.Minute} {
		t.Run(age.String(), func(t *testing.T) {
			r, _ := newTestRecorder(t)
			_, cancel := context.WithCancel(context.Background())
			r.streamState["cam1"] = streamRecording{cancel: cancel}
			// Wall time has already passed, but the final MP4 has not been indexed yet.
			// The older window reproduces a retry after its event-relative deadline.
			end := time.Now().Add(-age).UnixMilli()
			inserted := make(chan struct{})
			go func() {
				time.Sleep(30 * time.Millisecond)
				_, err := r.db.Exec(`INSERT INTO segments (segment_id, stream_id, path, start_pts, end_pts, start_wall_ms, end_wall_ms, codec, created_at) VALUES ('closed', 'cam1', 'segments/cam1/closed.mp4', ?, ?, ?, ?, 'h264', ?)`, end-5000, end, end-5000, end, end)
				if err != nil {
					t.Errorf("index post-roll: %v", err)
				}
				close(inserted)
			}()
			ctx, stop := context.WithTimeout(context.Background(), time.Second)
			defer stop()
			segs, err := r.clipSegments(ctx, "cam1", end-5000, end)
			<-inserted
			if err != nil || len(segs) != 1 || segs[0].SegmentID != "closed" {
				t.Fatalf("did not wait for the final completed recording: %+v, %v", segs, err)
			}
		})
	}
}

func TestClipWaitHonorsCancellationAndMissingPostRoll(t *testing.T) {
	r, _ := newTestRecorder(t)
	recordCtx, cancel := context.WithCancel(context.Background())
	r.streamState["cam1"] = streamRecording{cancel: cancel, ctx: recordCtx}
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer stop()
	if _, err := r.clipSegments(ctx, "cam1", time.Now().UnixMilli(), time.Now().Add(time.Second).UnixMilli()); err != context.DeadlineExceeded {
		t.Fatalf("waiting ignored context cancellation: %v", err)
	}
	// An old requested window cannot keep waiting for a disconnected camera.
	cancel()
	seedTestSegment(t, r, []byte("recorded MP4"))
	if _, err := r.clipSegments(context.Background(), "cam1", 1000, 7000); err == nil || errors.Is(err, ErrClipRecordingUnavailable) {
		t.Fatalf("a stopped recorder awaiting its final segment must remain retryable: %v", err)
	}
}

func TestClipSegmentsRejectsMissingHistoricalPostRoll(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(strconv.FormatBool(partial), func(t *testing.T) {
			r, _ := newTestRecorder(t)
			r.streamState["cam1"] = streamRecording{ctx: context.Background(), cancel: func() {}}
			end := time.Now().Add(-4 * time.Minute).UnixMilli()
			if partial {
				if _, err := r.db.Exec(`INSERT INTO segments VALUES('old','cam1','segments/cam1/old.mp4',?,?,?,?,'h264',?)`, end-50000, end-30000, end-50000, end-30000, end-30000); err != nil {
					t.Fatal(err)
				}
			}
			// Recording restarted several minutes after the requested window.
			if _, err := r.db.Exec(`INSERT INTO segments VALUES('current','cam1','segments/cam1/current.mp4',?,?,?,?,'h264',?)`, end+180000, end+185000, end+180000, end+185000, end+185000); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if _, err := r.clipSegments(ctx, "cam1", end-50000, end); !errors.Is(err, ErrClipRecordingUnavailable) {
				t.Fatalf("historical gap should fail without waiting for current recordings: %v", err)
			}
		})
	}
}

func TestExportClipDoesNotPreviewStoppedRealStream(t *testing.T) {
	r, _ := newTestRecorder(t)
	recordCtx, cancel := context.WithCancel(context.Background())
	cancel()
	r.streamState["cam1"] = streamRecording{ctx: recordCtx, cancel: cancel}
	clip, err := r.ExportClipWithTiming(context.Background(), "cam1", 3000, 3000, 1000, 1000)
	if err == nil || errors.Is(err, ErrClipRecordingUnavailable) || clip.Path != "" {
		t.Fatalf("real recorder shutdown must remain retryable without a synthetic preview: clip=%+v err=%v", clip, err)
	}
}

func TestClipSegmentsLaterMockDoesNotEndPostRollWait(t *testing.T) {
	r, _ := newTestRecorder(t)
	r.streamState["cam1"] = streamRecording{ctx: context.Background(), cancel: func() {}}
	r.writeSyntheticSegment("cam1", filepath.Join(r.recordDir, "cam1"))
	end := time.Now().Add(-time.Minute).UnixMilli()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := r.clipSegments(ctx, "cam1", end-50000, end); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("mock heartbeat was treated as completed camera footage: %v", err)
	}
}

func TestExportClipFileLockHonorsCancellation(t *testing.T) {
	r, _ := newTestRecorder(t)
	r.segmentFilesMu.Lock()
	defer r.segmentFilesMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := r.ExportClipWithTiming(ctx, "cam1", 3000, 3000, 1000, 1000)
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("file lock ignored cancellation: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("clip export remained blocked on the consolidation file lock")
	}
}

func TestExportRejectsFirstSegmentAsMultiSegmentClip(t *testing.T) {
	r, _ := newTestRecorder(t)
	seedTestSegment(t, r, []byte("first recorded segment"))
	_, err := r.db.Exec(`INSERT INTO segments (segment_id, stream_id, path, start_pts, end_pts, start_wall_ms, end_wall_ms, codec, created_at) VALUES ('second', 'cam1', 'segments/cam1/second.mp4', 6000, 11000, 6000, 11000, 'h264', 11000)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := r.ExportClip(context.Background(), "cam1", 5000, 8000, 1000, 1000); err == nil || !strings.Contains(err.Error(), "ffmpeg") {
		t.Fatalf("silently substituted first segment for the whole clip: %v", err)
	}
}

func TestExportRejectsGapsInsideEventWindow(t *testing.T) {
	r, _ := newTestRecorder(t)
	seedTestSegment(t, r, []byte("first recorded segment"))
	_, err := r.db.Exec(`INSERT INTO segments (segment_id, stream_id, path, start_pts, end_pts, start_wall_ms, end_wall_ms, codec, created_at) VALUES ('after-gap', 'cam1', 'segments/cam1/after.mp4', 8000, 13000, 8000, 13000, 'h264', 13000)`)
	if err != nil {
		t.Fatal(err)
	}
	r.hasFFmpeg = true
	if _, _, _, err := r.ExportClip(context.Background(), "cam1", 5000, 9000, 1000, 1000); err == nil || !strings.Contains(err.Error(), "gap") {
		t.Fatalf("recording gap was silently collapsed in an event clip: %v", err)
	}
}

func TestQuerySegmentsReturnsEntireRequestedRange(t *testing.T) {
	r, _ := newTestRecorder(t)
	tx, err := r.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 240; i++ {
		_, err := tx.Exec(`INSERT INTO segments (segment_id, stream_id, path, start_pts, end_pts, start_wall_ms, end_wall_ms, codec, created_at) VALUES (?, 'cam1', 'segments/cam1/file.mp4', ?, ?, ?, ?, 'h264', ?)`, strconv.Itoa(i), i*5000, (i+1)*5000, i*5000, (i+1)*5000, i*5000)
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	segs, err := r.QuerySegments("cam1", 0, 240*5000)
	if err != nil || len(segs) != 240 {
		t.Fatalf("requested history was silently truncated: %d segments, %v", len(segs), err)
	}
}

func TestGo2RTCRecordingStartsImmediatelyAndIndexesRealInterval(t *testing.T) {
	r, _ := newTestRecorder(t)
	streamDir := filepath.Join(r.recordDir, "cam1")
	if err := os.MkdirAll(streamDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := time.Now()
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests++
		if requests > 1 {
			cancel()
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if time.Since(started) > time.Second {
			t.Error("recorder delayed its first request by a segment interval")
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(30 * time.Millisecond)
		_, _ = w.Write(bytes.Repeat([]byte("mp4"), 400))
	}))
	defer srv.Close()
	r.runGo2RTCMp4Loop(ctx, "cam1", streamDir, srv.URL)
	segs, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segs) != 1 {
		t.Fatalf("go2rtc capture was not indexed: %+v, %v", segs, err)
	}
	if segs[0].StartWallMS < started.UnixMilli() || segs[0].EndWallMS-segs[0].StartWallMS >= 1000 {
		t.Fatalf("invented a full segment of historical coverage: %+v", segs[0])
	}
	if segs[0].Codec != "mp4" {
		t.Fatalf("go2rtc's unchanged camera codec was mislabeled: %s", segs[0].Codec)
	}
}

func TestFFmpegIntegrationExportsPlayableMultiSegmentClip(t *testing.T) {
	bin := os.Getenv("MEDIA_TEST_FFMPEG")
	if bin == "" {
		t.Skip("set MEDIA_TEST_FFMPEG to run with a real ffmpeg binary")
	}
	r, st := newTestRecorder(t)
	input := filepath.Join(t.TempDir(), "input.mp4")
	cmd := exec.Command(bin, "-y", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=10", "-t", "12", "-c:v", "libx264", input)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate input: %v: %s", err, out)
	}
	streamDir := filepath.Join(r.recordDir, "cam1")
	if err := os.MkdirAll(streamDir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.ffmpegBin, r.hasFFmpeg = bin, true
	if _, err := r.recordFFmpegSegments(context.Background(), "cam1", input, streamDir, recordingTracks{}); err != nil {
		t.Fatal(err)
	}
	segs, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segs) < 2 {
		t.Fatalf("forced keyframes did not produce independently playable segments: %d, %v", len(segs), err)
	}
	for _, seg := range segs {
		cmd := exec.Command(bin, "-v", "error", "-i", filepath.Join(r.dataRoot(), seg.Path), "-f", "null", "-")
		if out, err := cmd.CombinedOutput(); err != nil || len(out) > 0 {
			t.Fatalf("segment cannot decode independently: %v: %s", err, out)
		}
	}
	first := segs[len(segs)-1]
	eventTime := first.StartWallMS + 7000
	_, key, _, err := r.ExportClip(context.Background(), "cam1", eventTime, eventTime, 2500, 2500)
	if err != nil {
		t.Fatal(err)
	}
	assertStoredContent(t, r, st, key)
	cmd = exec.Command(bin, "-v", "error", "-i", filepath.Join(r.dataRoot(), key), "-f", "null", "-")
	if out, err := cmd.CombinedOutput(); err != nil || len(out) > 0 {
		t.Fatalf("assembled event clip cannot decode: %v: %s", err, out)
	}
	// Starting at 4.5s falls between the forced keyframes at 4s and 6s.
	// Stream-copy seeking can discard those first 1.5s; a complete 5-second
	// export at 10 fps must still decode to all 50 frames.
	cmd = exec.Command(bin, "-v", "error", "-i", filepath.Join(r.dataRoot(), key), "-map", "0:v:0", "-an", "-pix_fmt", "gray", "-f", "rawvideo", "-")
	frames, err := cmd.Output()
	if err != nil || len(frames) != 160*90*50 {
		t.Fatalf("non-keyframe seek lost event footage: decoded %d bytes, want %d; %v", len(frames), 160*90*50, err)
	}
	// A newly started camera cannot supply pre-roll before its first frame.
	// Keep the real 0..3s window instead of extending past its requested end
	// to make up for the missing negative-time pre-roll.
	eventTime = first.StartWallMS + 1000
	_, key, _, err = r.ExportClip(context.Background(), "cam1", eventTime, eventTime, 2500, 2000)
	if err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(bin, "-v", "error", "-i", filepath.Join(r.dataRoot(), key), "-map", "0:v:0", "-an", "-pix_fmt", "gray", "-f", "rawvideo", "-")
	frames, err = cmd.Output()
	if err != nil || len(frames) != 160*90*30 {
		t.Fatalf("missing pre-roll extended clip past its end: decoded %d bytes, want %d; %v", len(frames), 160*90*30, err)
	}
}

func TestCanceledParentDoesNotCreateRecordingFiles(t *testing.T) {
	r, _ := newTestRecorder(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 40; i++ {
		r.EnsureStream(ctx, "canceled"+strconv.Itoa(i), "mock://camera", true)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(r.recordDir)
	if err != nil || len(files) != 0 {
		t.Fatalf("canceled recording workers created late files: %d entries, %v", len(files), err)
	}
}

func TestStreamReplacementAndStopWaitForPreviousWriter(t *testing.T) {
	r, _ := newTestRecorder(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var calls atomic.Int32
	r.SetPositionFunc(func(string) (float64, float64) {
		calls.Add(1)
		once.Do(func() { close(entered) })
		<-release
		return 0, 0
	})
	r.EnsureStream(context.Background(), "cam1", "mock://first", true)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("recording worker did not start")
	}
	ensured := make(chan struct{})
	go func() {
		for i := 0; i < 40; i++ {
			r.EnsureStream(context.Background(), "cam1", "mock://replacement"+strconv.Itoa(i), true)
		}
		close(ensured)
	}()
	select {
	case <-ensured:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("EnsureStream blocked while the previous writer was stopping")
	}
	stopped := make(chan struct{})
	go func() { r.StopStream("cam1"); close(stopped) }()
	select {
	case <-stopped:
		close(release)
		t.Fatal("StopStream returned before the canceled writer finished")
	case <-time.After(20 * time.Millisecond):
	}
	if calls.Load() != 1 {
		close(release)
		t.Fatal("replacement workers wrote concurrently with the previous generation")
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("StopStream deadlocked waiting for the previous recording generations")
	}
	if calls.Load() != 1 {
		t.Fatal("canceled replacement wrote a frame after StopStream")
	}
}

func TestCloseWaitsForWritersAndRejectsNewWork(t *testing.T) {
	r, _ := newTestRecorder(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.SetPositionFunc(func(string) (float64, float64) {
		once.Do(func() { close(entered) })
		<-release
		return 0, 0
	})
	r.StartRetentionCleaner(context.Background())
	r.EnsureStream(context.Background(), "cam1", "mock://first", true)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("recording worker did not start")
	}
	closed := make(chan error, 1)
	go func() { closed <- r.Close() }()
	<-r.shutdownCtx.Done()
	select {
	case err := <-closed:
		close(release)
		t.Fatalf("Close returned with an active file writer: %v", err)
	default:
	}
	if err := r.db.Ping(); err != nil {
		close(release)
		t.Fatalf("Close shut down the database before its file writer finished: %v", err)
	}
	// New tasks cannot race WaitGroup.Wait or write after Close returns.
	r.EnsureStream(context.Background(), "late", "mock://late", true)
	r.StartRetentionCleaner(context.Background())
	close(release)
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close deadlocked waiting for a writer or retention cleaner")
	}
	if _, err := os.Stat(filepath.Join(r.recordDir, "late")); !os.IsNotExist(err) {
		t.Fatalf("EnsureStream started a writer during shutdown: %v", err)
	}
	if _, _, err := r.GetSnapshot(context.Background(), "cam1", 0); err == nil {
		t.Fatal("snapshot accepted after Close")
	}
	if _, _, _, err := r.ExportClip(context.Background(), "cam1", 3000, 4000, 1000, 1000); err == nil {
		t.Fatal("clip accepted after Close")
	}
	if err := r.Close(); err != nil {
		t.Fatalf("second Close is not idempotent: %v", err)
	}
}

func TestCloseCancelsClipPostRollWait(t *testing.T) {
	r, _ := newTestRecorder(t)
	ctx, cancel := context.WithCancel(context.Background())
	r.streamState["cam1"] = streamRecording{cancel: cancel, ctx: ctx}
	started := make(chan struct{})
	result := make(chan error, 1)
	exportCtx, finish, err := r.beginOperation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		defer finish()
		close(started)
		now := time.Now().UnixMilli()
		_, err := r.clipSegments(exportCtx, "cam1", now-25000, now+25000)
		result <- err
	}()
	<-started
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("shutdown returned a completed clip without post-roll")
		}
	case <-time.After(time.Second):
		t.Fatal("Close left a clip export waiting for post-roll")
	}
}
