package recorder

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCopyRecordingVideoSelectsFirstVideoTrack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ffprobe stand-in is a POSIX shell script")
	}
	dir := t.TempDir()
	probe := filepath.Join(dir, "ffprobe")
	rec := Recorder{ffmpegBin: filepath.Join(dir, "ffmpeg")}
	for _, tc := range []struct {
		name, streams string
		compatible    bool
	}{
		{"h264", `[{"codec_type":"video","codec_name":"h264","pix_fmt":"yuv420p"}]`, true},
		{"hevc", `[{"codec_type":"video","codec_name":"hevc","pix_fmt":"yuv420p"}]`, true},
		{"10-bit", `[{"codec_type":"video","codec_name":"h264","pix_fmt":"yuv420p10le"}]`, false},
		{"multiple", `[{"codec_type":"video","codec_name":"h264","pix_fmt":"yuv420p"},{"codec_type":"video","codec_name":"h264","pix_fmt":"yuv420p"}]`, true},
		{"unknown", `[]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := "#!/bin/sh\nprintf '%s' '{\"streams\":" + tc.streams + "}'\n"
			if err := os.WriteFile(probe, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			tracks := rec.probeRecordingTracks(context.Background(), "rtsp://example.test/stream")
			if got := tracks.video == "h264" || tracks.video == "hevc"; got != tc.compatible {
				t.Fatalf("copy compatible = %t, want %t", got, tc.compatible)
			}
		})
	}
}
