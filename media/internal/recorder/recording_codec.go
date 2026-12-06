package recorder

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Keep the browser playback contract. Unknown streams and H.265 still use the
// recorder's existing H.264 encoder. Audio retains the existing AAC output.
func (r *Recorder) canCopyRecordingVideo(ctx context.Context, source string) bool {
	probe := filepath.Join(filepath.Dir(r.ffmpegBin), "ffprobe")
	if filepath.Ext(r.ffmpegBin) == ".exe" {
		probe += ".exe"
	}
	if info, err := os.Stat(probe); err != nil || !info.Mode().IsRegular() {
		var err error
		probe, err = exec.LookPath("ffprobe")
		if err != nil {
			return false
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	args := []string{"-v", "error"}
	if strings.HasPrefix(source, "rtsp://") || strings.HasPrefix(source, "rtsps://") {
		args = append(args, "-rtsp_transport", "tcp")
	}
	args = append(args, "-select_streams", "v", "-show_entries", "stream=codec_name,pix_fmt", "-of", "json", "-i", source)
	out, err := exec.CommandContext(probeCtx, probe, args...).Output()
	if err != nil {
		return false
	}
	var tracks struct {
		Streams []struct {
			Codec       string `json:"codec_name"`
			PixelFormat string `json:"pix_fmt"`
		} `json:"streams"`
	}
	return json.Unmarshal(out, &tracks) == nil && len(tracks.Streams) == 1 &&
		tracks.Streams[0].Codec == "h264" && tracks.Streams[0].PixelFormat == "yuv420p"
}
