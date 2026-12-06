package recorder

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const compactionTestSession = "11111111-1111-4111-8111-111111111111"

func compactionTestRecorder(t *testing.T, fail bool) (*Recorder, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("ffmpeg stand-in uses a POSIX shell script")
	}
	r, _ := newTestRecorder(t)
	argsFile := filepath.Join(t.TempDir(), "arguments.txt")
	t.Setenv("COMPACTION_ARGUMENTS", argsFile)
	bin := filepath.Join(t.TempDir(), "ffmpeg")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$COMPACTION_ARGUMENTS"
previous=
duration=
for arg in "$@"; do
  if [ "$previous" = "-t" ]; then duration="$arg"; fi
  previous="$arg"
  output="$arg"
done
if [ -n "$COMPACTION_TEST_STARTED" ]; then
  : > "$COMPACTION_TEST_STARTED"
  while [ ! -f "$COMPACTION_TEST_RELEASE" ]; do /bin/sleep 0.01; done
fi
`
	if fail {
		script += "exit 1\n"
	} else {
		script += `printf 'closed merged recording' > "$output"
if [ "$COMPACTION_SHORT_OUTPUT" = "1" ]; then duration=1; fi
/usr/bin/awk -v seconds="$duration" 'BEGIN {printf "out_time_us=%.0f\nprogress=end\n", seconds * 1000000}'
`
	}
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r.ffmpegBin, r.hasFFmpeg = bin, true
	return r, argsFile
}

func seedCompactionSession(t *testing.T, r *Recorder, session string, start time.Time, count int) []Segment {
	t.Helper()
	streamDir := filepath.Join(r.recordDir, "cam1")
	if err := os.MkdirAll(streamDir, 0o755); err != nil {
		t.Fatal(err)
	}
	segments := make([]Segment, count)
	for i := range segments {
		filename := fmt.Sprintf("seg_%s_%06d.mp4", session, i)
		abs := filepath.Join(streamDir, filename)
		if err := os.WriteFile(abs, []byte("closed source recording"), 0o600); err != nil {
			t.Fatal(err)
		}
		entry := []string{filename, fmt.Sprintf("%d.000000", i*5), fmt.Sprintf("%d.000000", (i+1)*5)}
		if err := r.indexFFmpegSegment(context.Background(), "cam1", streamDir, start, entry); err != nil {
			t.Fatal(err)
		}
		segments[i] = Segment{SegmentID: "cam1_" + filename, StreamID: "cam1", Path: "segments/cam1/" + filename, StartPTS: start.UnixMilli() + int64(i*5000), EndPTS: start.UnixMilli() + int64((i+1)*5000), StartWallMS: start.UnixMilli() + int64(i*5000), EndWallMS: start.UnixMilli() + int64((i+1)*5000), Codec: "h264"}
	}
	return segments
}

func TestRecordingCompactionKeepsRecentTailAndOldPlaybackSources(t *testing.T) {
	r, arguments := compactionTestRecorder(t, false)
	now := time.Now()
	sources := seedCompactionSession(t, r, compactionTestSession, now.Add(-610*time.Second), 122)
	count, err := r.compactRecordingBatch(context.Background(), now)
	if err != nil || count != 1 {
		t.Fatalf("compact count=%d err=%v", count, err)
	}
	segments, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segments) != 3 {
		t.Fatalf("visible recordings=%+v err=%v", segments, err)
	}
	var merged *Segment
	for i := range segments {
		if segments[i].EndWallMS-segments[i].StartWallMS == 600000 {
			merged = &segments[i]
		}
	}
	if merged == nil || merged.StartWallMS != sources[0].StartWallMS || merged.EndWallMS != sources[119].EndWallMS {
		t.Fatalf("ten-minute coverage changed: %+v", merged)
	}
	for _, source := range sources {
		if _, err := os.Stat(filepath.Join(r.dataRoot(), source.Path)); err != nil {
			t.Fatalf("existing playback source was removed before its grace period: %v", err)
		}
	}
	var retired int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM segment_compaction_sources`).Scan(&retired); err != nil || retired != 120 {
		t.Fatalf("retired=%d err=%v", retired, err)
	}
	status, err := r.RecordingStorageStatus(context.Background())
	if err != nil || status.PendingCount != 3 {
		t.Fatalf("retired recordings leaked into upload status: %+v err=%v", status, err)
	}
	args, err := os.ReadFile(arguments)
	if err != nil || !strings.Contains(string(args), "-c\ncopy\n") {
		t.Fatalf("compaction did not stream-copy: %s err=%v", args, err)
	}
	if strings.Contains(string(args), "libx264") || strings.Contains(string(args), "videotoolbox") {
		t.Fatalf("compaction unexpectedly re-encodes video: %s", args)
	}
}

func TestRecordingCompactionFailureRetainsAllSources(t *testing.T) {
	r, _ := compactionTestRecorder(t, true)
	now := time.Now()
	sources := seedCompactionSession(t, r, compactionTestSession, now.Add(-20*time.Minute), 120)
	if count, err := r.compactRecordingBatch(context.Background(), now); count != 0 || err == nil {
		t.Fatalf("failed ffmpeg count=%d err=%v", count, err)
	}
	segments, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segments) != len(sources) {
		t.Fatalf("failed merge changed source index: %d err=%v", len(segments), err)
	}
	for _, source := range sources {
		if _, err := os.Stat(filepath.Join(r.dataRoot(), source.Path)); err != nil {
			t.Fatalf("failed merge lost source %s: %v", source.Path, err)
		}
	}
	var retired int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM segment_compaction_sources`).Scan(&retired); err != nil || retired != 0 {
		t.Fatalf("failed merge retired=%d err=%v", retired, err)
	}
}

func TestRecordingCompactionPreservesStoppedTail(t *testing.T) {
	r, _ := compactionTestRecorder(t, false)
	now := time.Now()
	sources := seedCompactionSession(t, r, compactionTestSession, now.Add(-2*time.Minute), 10)
	count, err := r.compactRecordingBatch(context.Background(), now)
	if err != nil || count != 1 {
		t.Fatalf("stopped tail count=%d err=%v", count, err)
	}
	segments, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segments) != 1 || segments[0].StartWallMS != sources[0].StartWallMS || segments[0].EndWallMS != sources[len(sources)-1].EndWallMS {
		t.Fatalf("stopped tail coverage changed: %+v err=%v", segments, err)
	}
}

func TestRecordingCompactionDoesNotHideGapsOrMixSessions(t *testing.T) {
	r, _ := compactionTestRecorder(t, false)
	now := time.Now()
	first := seedCompactionSession(t, r, compactionTestSession, now.Add(-10*time.Minute), 2)
	// Leave a real gap between source files in the same encoding session. Each
	// side is only one file, so neither is an independently mergeable group.
	if _, err := r.exec(`UPDATE segments SET start_wall_ms=start_wall_ms+2000,end_wall_ms=end_wall_ms+2000 WHERE segment_id=?`, first[1].SegmentID); err != nil {
		t.Fatal(err)
	}
	seedCompactionSession(t, r, "22222222-2222-4222-8222-222222222222", now.Add(-10*time.Minute+12*time.Second), 1)
	count, err := r.compactRecordingBatch(context.Background(), now)
	if err != nil || count != 0 {
		t.Fatalf("gap/session boundary was merged: count=%d err=%v", count, err)
	}
	segments, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segments) != 3 {
		t.Fatalf("gap/session source coverage changed: %+v err=%v", segments, err)
	}
}

func TestRecordingCompactionSkipsBusinessProtectedAndArchivedSources(t *testing.T) {
	for _, protection := range []string{"event", "archive"} {
		t.Run(protection, func(t *testing.T) {
			r, _ := compactionTestRecorder(t, false)
			now := time.Now()
			sources := seedCompactionSession(t, r, compactionTestSession, now.Add(-10*time.Minute), 2)
			if protection == "event" {
				cleanupBusinessTables(t, r)
				if _, err := r.exec(`INSERT INTO media_refs(ref_id,path,kind,business_event_id) VALUES('protected',?,'segment','event1')`, sources[0].Path); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := r.exec(`INSERT INTO segment_archives(segment_id,storage_id,object_key,size_bytes,etag,archived_at) VALUES(?,'old-bucket',?,10,'immutable',?)`, sources[0].SegmentID, sources[0].Path, now.UnixMilli()); err != nil {
					t.Fatal(err)
				}
			}
			count, err := r.compactRecordingBatch(context.Background(), now)
			if err != nil || count != 0 {
				t.Fatalf("protected source merged: count=%d err=%v", count, err)
			}
			segments, err := r.QuerySegments("cam1", 0, 0)
			if err != nil || len(segments) != 2 {
				t.Fatalf("protected sources changed: %+v err=%v", segments, err)
			}
		})
	}
}

func TestRecordingCompactionSkipsNewClipProtectionDuringCopy(t *testing.T) {
	r, _ := compactionTestRecorder(t, false)
	cleanupBusinessTables(t, r)
	now := time.Now()
	sources := seedCompactionSession(t, r, compactionTestSession, now.Add(-2*time.Minute), 3)
	barrierDir := t.TempDir()
	started := filepath.Join(barrierDir, "started")
	release := filepath.Join(barrierDir, "release")
	t.Setenv("COMPACTION_TEST_STARTED", started)
	t.Setenv("COMPACTION_TEST_RELEASE", release)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	type result struct {
		count int
		err   error
	}
	completed := make(chan result, 1)
	go func() {
		count, err := r.compactRecordingBatch(ctx, now)
		completed <- result{count, err}
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(started); err == nil {
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		select {
		case got := <-completed:
			t.Fatalf("compaction finished before the copy barrier: %+v", got)
		case <-ctx.Done():
			t.Fatal("compaction never reached the copy barrier")
		case <-ticker.C:
		}
	}
	// The candidate snapshot was unprotected, but a new event now needs the
	// original recordings. Commit must skip the whole group without an error.
	if _, err := r.db.ExecContext(ctx, `INSERT INTO event_clip_jobs VALUES('cam1',?,'pending')`, sources[0].StartWallMS); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-completed:
		if got.count != 0 || got.err != nil {
			t.Fatalf("new clip protection was reported as a failed consolidation: %+v", got)
		}
	case <-ctx.Done():
		t.Fatal("compaction did not finish after the copy barrier was released")
	}
	segments, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segments) != len(sources) {
		t.Fatalf("protected original index changed: %+v err=%v", segments, err)
	}
	for _, source := range sources {
		data, err := os.ReadFile(filepath.Join(r.dataRoot(), source.Path))
		if err != nil || string(data) != "closed source recording" {
			t.Fatalf("protected original recording changed: %s err=%v", source.Path, err)
		}
	}
	var retired int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM segment_compaction_sources`).Scan(&retired); err != nil || retired != 0 {
		t.Fatalf("protected sources retired=%d err=%v", retired, err)
	}
	files, err := filepath.Glob(filepath.Join(r.recordDir, "cam1", "recording_*.mp4"))
	if err != nil || len(files) != 0 {
		t.Fatalf("skipped compaction left a published target: %v err=%v", files, err)
	}
	if _, err := r.db.Exec(`DELETE FROM event_clip_jobs`); err != nil {
		t.Fatal(err)
	}
	if count, err := r.compactRecordingBatch(ctx, now); count != 1 || err != nil {
		t.Fatalf("cleared clip protection prevented a later consolidation: count=%d err=%v", count, err)
	}
}

func TestCompactedSourceCleanupHonorsGraceAndNewBusinessReferences(t *testing.T) {
	r, _ := compactionTestRecorder(t, false)
	cleanupBusinessTables(t, r)
	now := time.Now()
	sources := seedCompactionSession(t, r, compactionTestSession, now.Add(-2*time.Minute), 3)
	if _, err := r.exec(`INSERT INTO media_refs(ref_id,path,kind,business_event_id) VALUES('temporary',?,'segment','')`, sources[0].Path); err != nil {
		t.Fatal(err)
	}
	if count, err := r.compactRecordingBatch(context.Background(), now); count != 1 || err != nil {
		t.Fatalf("compact count=%d err=%v", count, err)
	}
	// A business reference created after compaction must protect its original
	// source when the grace period expires.
	if _, err := r.exec(`INSERT INTO media_refs(ref_id,path,kind,business_event_id) VALUES('event',?,'segment','event1')`, sources[1].Path); err != nil {
		t.Fatal(err)
	}
	if err := r.cleanupCompactedSources(context.Background(), now.Add(9*time.Minute)); err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		if _, err := os.Stat(filepath.Join(r.dataRoot(), source.Path)); err != nil {
			t.Fatalf("source lost inside grace: %v", err)
		}
	}
	if err := r.cleanupCompactedSources(context.Background(), now.Add(11*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.dataRoot(), sources[0].Path)); !os.IsNotExist(err) {
		t.Fatalf("temporary source was not reclaimed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.dataRoot(), sources[1].Path)); err != nil {
		t.Fatalf("new business dependency lost its source: %v", err)
	}
	var count int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM media_refs WHERE ref_id='temporary'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("temporary playback reference was left orphaned: count=%d err=%v", count, err)
	}
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM media_refs WHERE ref_id='event'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("business reference was removed: count=%d err=%v", count, err)
	}
	segments, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segments) != 1 {
		t.Fatalf("cleanup changed visible merged recording: %+v err=%v", segments, err)
	}
}

func TestFFmpegIntegrationCompactionPreservesPlayableAudioVideoTail(t *testing.T) {
	bin := os.Getenv("MEDIA_TEST_FFMPEG")
	if bin == "" {
		t.Skip("set MEDIA_TEST_FFMPEG to check real MP4 stream-copy compaction")
	}
	r, _ := newTestRecorder(t)
	input := filepath.Join(t.TempDir(), "input.mp4")
	generate := exec.Command(bin, "-y", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=10", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "18", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", input)
	if out, err := generate.CombinedOutput(); err != nil {
		t.Fatalf("generate audio/video source: %v: %s", err, out)
	}
	streamDir := filepath.Join(r.recordDir, "cam1")
	if err := os.MkdirAll(streamDir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.ffmpegBin, r.hasFFmpeg = bin, true
	if _, err := r.recordFFmpegSegments(context.Background(), "cam1", input, streamDir, false); err != nil {
		t.Fatal(err)
	}
	before, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(before) < 2 {
		t.Fatalf("independent source files: %d err=%v", len(before), err)
	}
	if count, err := r.compactRecordingBatch(context.Background(), time.Now().Add(2*time.Minute)); count != 1 || err != nil {
		t.Fatalf("compact audio/video tail: count=%d err=%v", count, err)
	}
	after, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(after) != 1 {
		t.Fatalf("merged audio/video index: %+v err=%v", after, err)
	}
	merged := after[0]
	decode := exec.Command(bin, "-v", "error", "-i", filepath.Join(r.dataRoot(), merged.Path), "-progress", "pipe:1", "-f", "null", "-")
	var errors strings.Builder
	decode.Stderr = &errors
	out, err := decode.Output()
	if err != nil || errors.Len() != 0 {
		t.Fatalf("merged audio/video cannot decode cleanly: %v: %s", err, errors.String())
	}
	var decodedUS int64
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "out_time_us=") {
			decodedUS, _ = strconv.ParseInt(strings.TrimPrefix(line, "out_time_us="), 10, 64)
		}
	}
	wallUS := (merged.EndWallMS - merged.StartWallMS) * 1000
	if decodedUS < wallUS-500000 || decodedUS > wallUS+500000 {
		t.Fatalf("stream-copy changed wall-clock coverage: decoded=%dus indexed=%dus", decodedUS, wallUS)
	}
}

func TestRecordingCompactionIndexFailureLeavesOriginalFilesAndIndex(t *testing.T) {
	r, _ := compactionTestRecorder(t, false)
	now := time.Now()
	sources := seedCompactionSession(t, r, compactionTestSession, now.Add(-2*time.Minute), 3)
	if _, err := r.db.Exec(`CREATE TRIGGER reject_compaction BEFORE INSERT ON segment_compaction_sources BEGIN SELECT RAISE(ABORT,'source ledger unavailable');END`); err != nil {
		t.Fatal(err)
	}
	if count, err := r.compactRecordingBatch(context.Background(), now); count != 0 || err == nil {
		t.Fatalf("failed source ledger count=%d err=%v", count, err)
	}
	segments, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segments) != len(sources) {
		t.Fatalf("partial index transaction was published: %+v err=%v", segments, err)
	}
	files, err := filepath.Glob(filepath.Join(r.recordDir, "cam1", "recording_*.mp4"))
	if err != nil || len(files) != 0 {
		t.Fatalf("failed transaction left an unindexed canonical recording: %v err=%v", files, err)
	}
	for _, source := range sources {
		if _, err := os.Stat(filepath.Join(r.dataRoot(), source.Path)); err != nil {
			t.Fatalf("source was lost after index failure: %v", err)
		}
	}
}

func TestCompactedSourceCleanupRetainsSourcesWhenCanonicalFileIsMissing(t *testing.T) {
	r, _ := compactionTestRecorder(t, false)
	now := time.Now()
	sources := seedCompactionSession(t, r, compactionTestSession, now.Add(-2*time.Minute), 3)
	if count, err := r.compactRecordingBatch(context.Background(), now); count != 1 || err != nil {
		t.Fatalf("compact count=%d err=%v", count, err)
	}
	segments, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segments) != 1 {
		t.Fatalf("canonical index: %+v err=%v", segments, err)
	}
	if err := os.Remove(filepath.Join(r.dataRoot(), segments[0].Path)); err != nil {
		t.Fatal(err)
	}
	if err := r.cleanupCompactedSources(context.Background(), now.Add(11*time.Minute)); err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		if _, err := os.Stat(filepath.Join(r.dataRoot(), source.Path)); err != nil {
			t.Fatalf("missing canonical file led to source loss: %v", err)
		}
	}
	// A missing canonical index is equally unsafe: source expiry alone is not
	// proof that a complete recording was retained anywhere.
	if _, err := r.exec(`DELETE FROM segments WHERE segment_id=?`, segments[0].SegmentID); err != nil {
		t.Fatal(err)
	}
	if err := r.cleanupCompactedSources(context.Background(), now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		if _, err := os.Stat(filepath.Join(r.dataRoot(), source.Path)); err != nil {
			t.Fatalf("missing canonical index led to source loss: %v", err)
		}
	}
}

func TestRecordingArchiveUploadsCanonicalRecordingAndKeepsOldPlaybackLocal(t *testing.T) {
	r, _ := compactionTestRecorder(t, false)
	st := newArchiveMemoryStore()
	r.SetStorage(st)
	now := time.Now()
	sources := seedCompactionSession(t, r, compactionTestSession, now.Add(-2*time.Minute), 3)
	if count, err := r.compactRecordingBatch(context.Background(), now); count != 1 || err != nil {
		t.Fatalf("compact count=%d err=%v", count, err)
	}
	result, err := r.ArchivePendingRecordings(context.Background(), 100)
	if err != nil || result.UploadedCount != 1 || result.PendingCount != 0 {
		t.Fatalf("canonical archive=%+v err=%v", result, err)
	}
	st.mu.Lock()
	puts := st.puts
	st.mu.Unlock()
	if puts != 1 {
		t.Fatalf("superseded short sources were uploaded: %d PUTs", puts)
	}
	url, _, recording, err := r.RecordingURL(context.Background(), sources[0].Path, 300)
	if err != nil || !recording || url != "" {
		t.Fatalf("old playback must remain recognized as a local recording: url=%q recording=%v err=%v", url, recording, err)
	}
	segments, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segments) != 1 {
		t.Fatalf("canonical index: %+v err=%v", segments, err)
	}
	url, _, recording, err = r.RecordingURL(context.Background(), segments[0].Path, 300)
	if err != nil || !recording || !strings.HasPrefix(url, "https://objects.invalid/videos/recordings/") {
		t.Fatalf("canonical archive playback unavailable: url=%q recording=%v err=%v", url, recording, err)
	}
	if err := r.cleanupCompactedSources(context.Background(), now.Add(11*time.Minute)); err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		if _, err := os.Stat(filepath.Join(r.dataRoot(), source.Path)); !os.IsNotExist(err) {
			t.Fatalf("archived recording source was not reclaimed: %v", err)
		}
	}
}

func TestRecordingCompactionRejectsTruncatedSuccessfulOutput(t *testing.T) {
	r, _ := compactionTestRecorder(t, false)
	t.Setenv("COMPACTION_SHORT_OUTPUT", "1")
	now := time.Now()
	sources := seedCompactionSession(t, r, compactionTestSession, now.Add(-2*time.Minute), 3)
	if count, err := r.compactRecordingBatch(context.Background(), now); count != 0 || err == nil {
		t.Fatalf("successful but truncated output was accepted: count=%d err=%v", count, err)
	}
	segments, err := r.QuerySegments("cam1", 0, 0)
	if err != nil || len(segments) != len(sources) {
		t.Fatalf("truncated output displaced source index: %+v err=%v", segments, err)
	}
	for _, source := range sources {
		if _, err := os.Stat(filepath.Join(r.dataRoot(), source.Path)); err != nil {
			t.Fatalf("truncated merge lost a source: %v", err)
		}
	}
	var retired int
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM segment_compaction_sources`).Scan(&retired); err != nil || retired != 0 {
		t.Fatalf("truncated output retired=%d err=%v", retired, err)
	}
}

func TestRecordingArchiveWaitingSourcesDoNotStarveCompletedRecording(t *testing.T) {
	r, _ := compactionTestRecorder(t, false)
	st := newArchiveMemoryStore()
	r.SetStorage(st)
	now := time.Now()
	seedCompactionSession(t, r, compactionTestSession, now.Add(-10*time.Minute), 120)
	r.mu.Lock()
	r.streamState["cam1"] = streamRecording{ctx: context.Background(), cancel: func() {}}
	r.mu.Unlock()
	// It sorts behind every fresh short segment, but must still fit into a
	// one-recording archive batch after deferred sources have been skipped.
	completed := cleanupSegment(t, r, "ready", "cam2", now.Add(time.Second).UnixMilli())
	result, err := r.ArchivePendingRecordings(context.Background(), 1)
	if err != nil || result.UploadedCount != 1 || result.FailedCount != 0 || result.PendingCount != 120 {
		t.Fatalf("waiting sources starved completed upload: %+v err=%v", result, err)
	}
	archive, err := r.recordingArchive(context.Background(), "ready")
	if err != nil || archive == nil || archive.ObjectKey == completed {
		t.Fatalf("completed recording did not receive its dated archive: %+v err=%v", archive, err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.puts != 1 {
		t.Fatalf("waiting sources were unexpectedly uploaded: %d", st.puts)
	}
}

func TestRecordingStoppedTailWaitsForConsolidationBeforeArchive(t *testing.T) {
	r, _ := compactionTestRecorder(t, false)
	r.SetStorage(newArchiveMemoryStore())
	now := time.Now()
	sources := seedCompactionSession(t, r, compactionTestSession, now.Add(-15*time.Second), 3)
	if count, err := r.compactRecordingBatch(context.Background(), now); count != 0 || err != nil {
		t.Fatalf("tail should first wait for quiet window: count=%d err=%v", count, err)
	}
	if result, err := r.ArchivePendingRecordings(context.Background(), 100); err != nil || result.UploadedCount != 0 {
		t.Fatalf("stopped tail uploaded before consolidation: %+v err=%v", result, err)
	}
	for _, source := range sources {
		if !r.deferShortRecordingArchive(source, now) {
			t.Fatal("recent stopped-session source did not wait for consolidation")
		}
		if r.deferShortRecordingArchive(source, now.Add(31*time.Second)) {
			t.Fatal("stopped-session source cannot fall back after the quiet window")
		}
	}
	if count, err := r.compactRecordingBatch(context.Background(), now.Add(31*time.Second)); count != 1 || err != nil {
		t.Fatalf("stopped tail did not consolidate: count=%d err=%v", count, err)
	}
	if result, err := r.ArchivePendingRecordings(context.Background(), 100); err != nil || result.UploadedCount != 1 || result.PendingCount != 0 {
		t.Fatalf("stopped tail did not archive as one recording: %+v err=%v", result, err)
	}
}
