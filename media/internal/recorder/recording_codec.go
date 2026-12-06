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

// Probe once per connection. Compatible packet streams can be remuxed
// without running an encoder for the lifetime of the camera connection.
type recordingTracks struct {
	video string
	aac   bool
}

func (r *Recorder) probeRecordingTracks(ctx context.Context, source string) recordingTracks {
	probe := filepath.Join(filepath.Dir(r.ffmpegBin), "ffprobe")
	if filepath.Ext(r.ffmpegBin) == ".exe" {
		probe += ".exe"
	}
	if info, err := os.Stat(probe); err != nil || !info.Mode().IsRegular() {
		var err error
		probe, err = exec.LookPath("ffprobe")
		if err != nil {
			return recordingTracks{}
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	args := []string{"-v", "error"}
	if strings.HasPrefix(source, "rtsp://") || strings.HasPrefix(source, "rtsps://") {
		args = append(args, "-rtsp_transport", "tcp")
	}
	args = append(args, "-show_entries", "stream=codec_type,codec_name,pix_fmt", "-of", "json", "-i", source)
	out, err := exec.CommandContext(probeCtx, probe, args...).Output()
	if err != nil {
		return recordingTracks{}
	}
	var tracks struct {
		Streams []struct {
			Type        string `json:"codec_type"`
			Codec       string `json:"codec_name"`
			PixelFormat string `json:"pix_fmt"`
		} `json:"streams"`
	}
	var result recordingTracks
	if json.Unmarshal(out, &tracks) != nil {
		return result
	}
	audioSeen := false
	for _, track := range tracks.Streams {
		switch track.Type {
		case "video":
			if result.video != "" {
				continue
			}
			result.video = "transcode"
			if track.PixelFormat == "yuv420p" && track.Codec == "h264" {
				result.video = "h264"
			}
			if track.Codec == "hevc" && !r.requireAVC {
				result.video = "hevc"
			}
		case "audio":
			if !audioSeen {
				result.aac = track.Codec == "aac"
				audioSeen = true
			}
		}
	}
	return result
}
