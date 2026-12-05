package recorder

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestClipTimingMatchesExportedVideo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ffmpeg stand-in is a POSIX shell script")
	}
	for _, tc := range []struct {
		name           string
		ffmpeg         bool
		event, pre     int64
		wantStart, end int64
	}{
		{"trimmed", true, 3000, 1000, 2000, 4000},
		{"missing pre-roll", true, 1500, 1000, 1000, 2500},
		{"copied whole segment", false, 3000, 1000, 1000, 6000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := newTestRecorder(t)
			seedTestSegment(t, r, []byte("recorded MP4"))
			if tc.ffmpeg {
				bin := filepath.Join(t.TempDir(), "ffmpeg")
				if err := os.WriteFile(bin, []byte("#!/bin/sh\nfor arg in \"$@\"; do output=\"$arg\"; done\nprintf 'trimmed MP4' > \"$output\"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				r.ffmpegBin, r.hasFFmpeg = bin, true
			}
			clip, err := r.ExportClipWithTiming(context.Background(), "cam1", tc.event, tc.event, tc.pre, 1000)
			if err != nil || clip.StartWallMS != tc.wantStart || clip.EndWallMS != tc.end {
				t.Fatalf("exported interval = %+v, err=%v; want %d..%d", clip, err, tc.wantStart, tc.end)
			}
		})
	}
}

func TestImagePreviewHasNoVideoTiming(t *testing.T) {
	r, _ := newTestRecorder(t)
	clip, err := r.ExportClipWithTiming(context.Background(), "cam1", 3000, 3000, 1000, 1000)
	if err != nil || clip.StartWallMS != 0 || clip.EndWallMS != 0 {
		t.Fatalf("image preview claimed a video interval: %+v, %v", clip, err)
	}
}
