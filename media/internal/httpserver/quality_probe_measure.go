package httpserver

import (
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
)

// probeConsumerOutput only retains a bounded header and a packet/frame counter.
// It never writes a decoder diagnostic or URL to the log or HTTP response.
type probeConsumerOutput struct {
	mu      sync.Mutex
	header  limitedProbeOutput
	pending string
	frames  int64
}

func (b *probeConsumerOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending += string(p)
	if len(b.pending) > 64<<10 {
		b.pending = b.pending[len(b.pending)-(64<<10):]
	}
	for {
		line, rest, ok := strings.Cut(b.pending, "\n")
		if !ok {
			break
		}
		b.pending = rest
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "frame=") {
			if frame, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "frame=")), 10, 64); err == nil && frame > b.frames {
				b.frames = frame
			}
		} else if strings.HasPrefix(line, "packet|") {
			for _, field := range strings.Split(line, "|") {
				if strings.HasPrefix(field, "size=") {
					if size, err := strconv.Atoi(strings.TrimPrefix(field, "size=")); err == nil && size > 0 {
						b.frames++
					}
				}
			}
		}
	}
	return len(p), nil
}

type probeHeaderOutput struct{ capture *probeConsumerOutput }

func (w probeHeaderOutput) Write(p []byte) (int, error) {
	w.capture.mu.Lock()
	defer w.capture.mu.Unlock()
	return w.capture.header.Write(p)
}

func (b *probeConsumerOutput) snapshot() (*qualityProbeVideo, int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return normalizeProbeVideo(parseFFmpegVideo(b.header.String())), b.frames
}

func normalizeProbeVideo(raw *videoProbe) *qualityProbeVideo {
	if raw == nil || raw.Width <= 0 || raw.Height <= 0 || raw.Width > 16384 || raw.Height > 16384 {
		return nil
	}
	codec := strings.ToLower(raw.Codec)
	switch codec {
	case "h264", "hevc", "h265", "av1", "vp8", "vp9", "mjpeg", "mpeg4", "mpeg2video":
	default:
		return nil
	}
	profile := ""
	switch raw.Profile {
	case "Baseline", "Constrained Baseline", "Main", "Main 10", "Main Still Picture", "High", "High 10", "High 4:2:2", "High 4:4:4 Predictive", "Simple Profile", "Advanced Simple Profile", "Profile 0", "Profile 1", "Profile 2", "Profile 3":
		profile = raw.Profile
	}
	pixelFormat := ""
	if regexp.MustCompile(`^(?:yuvj?|yuva|gbrp|gray|nv|p0)[a-z0-9]{0,20}$`).MatchString(raw.PixelFormat) {
		pixelFormat = raw.PixelFormat
	}
	frameRate := ""
	if regexp.MustCompile(`^[0-9]{1,8}(?:\.[0-9]{1,6})?/[0-9]{1,8}$`).MatchString(raw.FrameRate) && !strings.HasSuffix(raw.FrameRate, "/0") {
		frameRate = raw.FrameRate
	}
	var declared *int64
	if value, err := strconv.ParseInt(raw.BitRate, 10, 64); err == nil && value > 0 {
		declared = &value
	}
	return &qualityProbeVideo{Codec: codec, Profile: profile, Width: raw.Width, Height: raw.Height, PixelFormat: pixelFormat, FrameRate: frameRate, DeclaredBitRate: declared}
}

// The FFmpeg null output decodes frames without retaining media. Its process
// remains alive for the entire counter window, including both snapshots. No
// single-frame diagnostic process is reused as a bitrate sampler.
func (p *qualityProbeRegistry) measureCandidate(ctx context.Context, name, subtype string) qualityProbeResult {
	result := newProbeResult(subtype, "connect_failed")
	source := p.rtc.ProbeRTSPURL(name)
	if !strings.HasPrefix(source, "rtsp://") && !strings.HasPrefix(source, "rtsps://") {
		return newProbeResult(subtype, "internal_error")
	}
	ffmpeg, ffprobe := p.tools()
	if ffmpeg == "" && ffprobe == "" {
		return newProbeResult(subtype, "probe_unavailable")
	}
	consumerCtx, stop := context.WithCancel(ctx)
	defer stop()
	capture := &probeConsumerOutput{}
	var cmd *exec.Cmd
	if ffmpeg != "" {
		cmd = exec.CommandContext(consumerCtx, ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "info", "-nostats", "-stats_period", "0.25", "-progress", "pipe:1",
			"-rtsp_transport", "tcp", "-timeout", "4000000", "-analyzeduration", "1500000", "-probesize", "1000000", "-i", source, "-map", "0:v:0", "-an", "-f", "null", "-")
		cmd.Stderr = probeHeaderOutput{capture}
	} else {
		// The persistent packet reader keeps the producer alive. A second,
		// bounded local RTSP read obtains codec metadata and proves a video
		// packet arrived; both readers share this temporary source producer.
		cmd = exec.CommandContext(consumerCtx, ffprobe, "-v", "error", "-rtsp_transport", "tcp", "-timeout", "4000000", "-select_streams", "v:0", "-show_packets", "-show_entries", "packet=size", "-of", "compact=p=1:nk=0", source)
		cmd.Stderr = io.Discard
	}
	cmd.Stdout = capture
	cmd.WaitDelay = time.Second
	if cmd.Start() != nil {
		return result
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	defer func() { stop(); <-exited }()
	startupCtx, startupCancel := context.WithTimeout(consumerCtx, p.startupTimeout)
	defer startupCancel()
	var video *qualityProbeVideo
	if ffprobe != "" {
		video = readProbePacketMetadata(startupCtx, ffprobe, source)
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	var initialFrames int64
	for {
		v, frames := capture.snapshot()
		if video == nil {
			video = v
		}
		if video != nil && frames > 0 {
			initialFrames = frames
			break
		}
		select {
		case <-ctx.Done():
			return newProbeResult(subtype, "cancelled")
		case <-startupCtx.Done():
			return newProbeResult(subtype, "timeout")
		case <-exited:
			if frames > 0 {
				return newProbeResult(subtype, "no_video")
			}
			return result
		case <-ticker.C:
		}
	}
	select {
	case <-exited:
		return newProbeResult(subtype, "no_video")
	default:
	}
	start, startErr := p.rtc.ProbeSnapshot(consumerCtx, name)
	started := time.Now()
	window := time.NewTimer(p.sampleWindow)
	defer window.Stop()
	select {
	case <-ctx.Done():
		return newProbeResult(subtype, "cancelled")
	case <-exited:
		return newProbeResult(subtype, "no_video")
	case <-window.C:
	}
	end, endErr := p.rtc.ProbeSnapshot(consumerCtx, name)
	elapsed := time.Since(started)
	select {
	case <-exited:
		return newProbeResult(subtype, "no_video")
	default:
	}
	_, finalFrames := capture.snapshot()
	if finalFrames <= initialFrames {
		return newProbeResult(subtype, "no_video")
	}
	result = newProbeResult(subtype, "success")
	result.Video = video
	if startErr == nil && endErr == nil {
		result.AverageReceiveBitrate = go2rtc.ReceiveBitrate(start, end, elapsed)
		if result.AverageReceiveBitrate != nil {
			seconds := elapsed.Seconds()
			result.MeasurementWindow = &seconds
		}
		result.AudioTracks = append([]string{}, end.AudioTracks...)
	}
	return result
}

func readProbePacketMetadata(ctx context.Context, binary, source string) *qualityProbeVideo {
	cmd := exec.CommandContext(ctx, binary, "-v", "error", "-rtsp_transport", "tcp", "-timeout", "4000000", "-analyzeduration", "1500000", "-probesize", "1000000", "-select_streams", "v:0", "-read_intervals", "%+#1", "-count_packets", "-show_entries", "stream=codec_name,profile,width,height,pix_fmt,avg_frame_rate,bit_rate,nb_read_packets", "-of", "json", source)
	var out limitedProbeOutput
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	cmd.WaitDelay = time.Second
	if cmd.Run() != nil {
		return nil
	}
	var raw struct {
		Streams []struct {
			videoProbe
			Packets string `json:"nb_read_packets"`
		} `json:"streams"`
	}
	if json.Unmarshal(out.Bytes(), &raw) != nil || len(raw.Streams) == 0 {
		return nil
	}
	count, err := strconv.ParseInt(raw.Streams[0].Packets, 10, 64)
	if err != nil || count <= 0 {
		return nil
	}
	return normalizeProbeVideo(&raw.Streams[0].videoProbe)
}
