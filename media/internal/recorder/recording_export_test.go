package recorder

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func seedExportSegment(t *testing.T, r *Recorder, id string, startMS, endMS int64) {
	t.Helper()
	key := "segments/cam1/" + id + ".mp4"
	abs := filepath.Join(r.dataRoot(), filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("source video "+id), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.exec(`INSERT INTO segments(segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,codec,created_at) VALUES(?,?,?,0,5000,?,?, 'h264',?)`, id, "cam1", key, startMS, endMS, endMS); err != nil {
		t.Fatal(err)
	}
}

func TestExportRecordingRangeUploadsCompleteConcatToObjectStorage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ffmpeg stand-in is a POSIX shell script")
	}
	r, _ := newTestRecorder(t)
	st := newArchiveMemoryStore()
	r.SetStorage(st)
	now := time.Now().Add(-time.Minute).UnixMilli()
	start, end := now, now+10_000
	seedExportSegment(t, r, "part-a", start, start+5_000)
	seedExportSegment(t, r, "part-b", start+5_000, end)
	bin := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nfor arg in \"$@\"; do output=\"$arg\"; done\nprintf 'joined recording' > \"$output\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.ffmpegBin, r.hasFFmpeg = bin, true
	before := time.Now()
	export, err := r.ExportRecordingRange(context.Background(), "cam1", start+1000, end-1000)
	if err != nil {
		t.Fatal(err)
	}
	if export.StreamID != "cam1" || export.StartWallMS != start+1000 || export.EndWallMS != end-1000 || export.SizeBytes != int64(len("joined recording")) || !strings.HasPrefix(export.DownloadURL, "https://objects.invalid/videos/exports/") || export.ExpiresAt <= time.Now().UnixMilli() {
		t.Fatalf("unexpected export metadata: %+v", export)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	found := false
	for key, data := range st.objects {
		if strings.HasPrefix(key, "videos/exports/") && strings.HasSuffix(key, "/"+export.Filename) {
			assertDatedMediaPath(t, key, "videos/exports", "cam1", ".mp4", before, time.Now())
			found = string(data) == "joined recording"
		}
	}
	if !found {
		t.Fatal("separate export object was not saved to RustFS/S3")
	}
}

func TestExportRecordingRangeRejectsGapsAndNonObjectStorage(t *testing.T) {
	r, _ := newTestRecorder(t)
	start := time.Now().Add(-time.Minute).UnixMilli()
	seedExportSegment(t, r, "first", start, start+4000)
	seedExportSegment(t, r, "second", start+5500, start+10_000)
	if _, err := r.ExportRecordingRange(context.Background(), "cam1", start, start+10_000); err != ErrRecordingExportUnavailable {
		t.Fatalf("missing ffmpeg should be rejected before work: %v", err)
	}
	r.hasFFmpeg, r.ffmpegBin = true, "/missing/ffmpeg"
	r.SetStorage(nil)
	if _, err := r.ExportRecordingRange(context.Background(), "cam1", start, start+10_000); err != ErrRecordingExportUnavailable {
		t.Fatalf("missing RustFS/S3 should be rejected: %v", err)
	}
	r.SetStorage(newArchiveMemoryStore())
	if _, err := r.ExportRecordingRange(context.Background(), "cam1", start, start+10_000); err != ErrRecordingExportCoverage {
		t.Fatalf("recording gap should be rejected: %v", err)
	}
}

func TestExportRecordingRangeLogsSafeFailureStage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ffmpeg stand-in is a POSIX shell script")
	}
	r, _ := newTestRecorder(t)
	r.SetStorage(newArchiveMemoryStore())
	start := time.Now().Add(-time.Minute).UnixMilli()
	seedExportSegment(t, r, "part-a", start, start+5_000)
	bin := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' 'https://objects.invalid/export.mp4?token=private-secret' >&2\nexit 9\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.ffmpegBin, r.hasFFmpeg = bin, true

	var logs bytes.Buffer
	originalWriter := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(originalWriter) })
	if _, err := r.ExportRecordingRange(context.Background(), "cam1", start, start+5_000); err == nil {
		t.Fatal("expected ffmpeg failure")
	}

	got := logs.String()
	for _, want := range []string{
		"operation=recording_export status=failed",
		`stream_id="cam1"`,
		"stage=assemble_video",
		"segment_count=1",
		"elapsed_ms=",
		"reason=process_exit_9",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("failure log missing %q: %s", want, got)
		}
	}
	for _, forbidden := range []string{"private-secret", "objects.invalid", bin, r.dataRoot(), "recordings.txt", "stderr"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("failure log contains sensitive or internal content %q: %s", forbidden, got)
		}
	}
}

func TestExportRecordingRangeValidatesDurationAndCamera(t *testing.T) {
	r, _ := newTestRecorder(t)
	for _, request := range []struct {
		stream string
		start  int64
		end    int64
	}{{"../private", 1, 2}, {"cam1", 0, 2}, {"cam1", 2, 1}, {"cam1", 1, 1 + recordingExportMaxRangeMS + 1}} {
		if _, err := r.ExportRecordingRange(context.Background(), request.stream, request.start, request.end); err != ErrRecordingExportRequest {
			t.Fatalf("invalid request %+v returned %v", request, err)
		}
	}
}
