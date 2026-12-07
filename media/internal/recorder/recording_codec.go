package recorder

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Probe once per connection. Compatible packet streams can be remuxed
// without running an encoder for the lifetime of the camera connection.
type recordingTracks struct {
	video string
	aac   bool
}

func (r *Recorder) ffprobePath() string {
	if r.ffmpegBin == "" {
		probe, _ := exec.LookPath("ffprobe")
		return probe
	}
	probe := filepath.Join(filepath.Dir(r.ffmpegBin), "ffprobe")
	if filepath.Ext(r.ffmpegBin) == ".exe" {
		probe += ".exe"
	}
	if info, err := os.Stat(probe); err != nil || !info.Mode().IsRegular() {
		probe, _ = exec.LookPath("ffprobe")
	}
	return probe
}

func (r *Recorder) HasFFprobe() bool { return r.ffprobePath() != "" }

func (r *Recorder) H264Encoder() string {
	if !r.hasFFmpeg {
		return ""
	}
	return r.h264Encoder
}

func (r *Recorder) probeRecordingTracks(ctx context.Context, source string) recordingTracks {
	probe := r.ffprobePath()
	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if probe == "" {
		return r.probeTracksWithFFmpeg(probeCtx, source)
	}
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
			if track.Codec == "hevc" {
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

func chooseRecordingTracks(tracks recordingTracks, mode string, tryCopy bool) recordingTracks {
	if mode == "original" {
		if tracks.video != "hevc" && tracks.video != "h264" {
			tracks.video = "copy"
		}
	} else if tracks.video != "h264" || !tryCopy {
		tracks.video = "transcode"
	}
	return tracks
}

var ffmpegInputTrack = regexp.MustCompile(`(?m)^\s*Stream #0:[^\r\n]*?\b(Video|Audio): ([A-Za-z0-9_]+)([^\r\n]*)`)
var ffmpegYUV420 = regexp.MustCompile(`\byuv420p\b`)

func (r *Recorder) probeTracksWithFFmpeg(ctx context.Context, source string) recordingTracks {
	args := []string{"-hide_banner", "-nostdin", "-nostats"}
	if strings.HasPrefix(source, "rtsp://") || strings.HasPrefix(source, "rtsps://") {
		args = append(args, "-rtsp_transport", "tcp")
	}
	args = append(args, "-i", source, "-map", "0:v:0", "-map", "0:a:0?", "-c", "copy", "-t", "0", "-f", "null", "-")
	out, _ := exec.CommandContext(ctx, r.ffmpegBin, args...).CombinedOutput()
	var result recordingTracks
	audioSeen := false
	for _, match := range ffmpegInputTrack.FindAllSubmatch(out, -1) {
		switch string(match[1]) {
		case "Video":
			if result.video == "" {
				result.video = "transcode"
				switch string(match[2]) {
				case "hevc":
					result.video = "hevc"
				case "h264":
					if ffmpegYUV420.Match(match[3]) {
						result.video = "h264"
					}
				}
			}
		case "Audio":
			if !audioSeen {
				audioSeen = true
				result.aac = string(match[2]) == "aac"
			}
		}
	}
	return result
}
