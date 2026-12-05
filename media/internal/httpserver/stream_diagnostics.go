package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
	"github.com/ding-butler/mi-butler/media/internal/mediapath"
)

type videoProbe struct {
	Codec       string `json:"codec_name"`
	Profile     string `json:"profile"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	PixelFormat string `json:"pix_fmt"`
	FrameRate   string `json:"avg_frame_rate"`
	BitRate     string `json:"bit_rate"`
}

// The probe reads the already-registered internal RTSP relay, never a source
// URL supplied by the browser, and discards ffprobe stderr (it may contain URLs).
func (s *Server) handleStreamDiagnostics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id := r.URL.Query().Get("stream_id")
	if !mediapath.ValidStreamID(id) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid stream ID"})
		return
	}
	if s.rtc == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "media relay unavailable"})
		return
	}
	d, err := s.rtc.Diagnostics(r.Context(), id)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, go2rtc.ErrUnknownStream) {
			status = http.StatusNotFound
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "stream is not available; reconnect it first"})
		return
	}
	var probe *videoProbe
	probeStatus := "未探测"
	if d.Running && !d.MockMode {
		bin := findFFprobe(s.cfg.FFmpegBin)
		if bin != "" {
			probe, probeStatus = probeRelay(r.Context(), bin, s.rtc.InternalRTSPURL(id))
		} else if ffmpeg := findFFmpeg(s.cfg.FFmpegBin); ffmpeg != "" {
			probe, probeStatus = probeRelayWithFFmpeg(r.Context(), ffmpeg, s.rtc.InternalRTSPURL(id))
		} else {
			probeStatus = "未安装 ffprobe 或 ffmpeg，无法实测中转流分辨率。"
		}
	}
	_ = json.NewEncoder(w).Encode(struct {
		go2rtc.StreamDiagnostics
		RelayVideo  *videoProbe `json:"relay_video"`
		ProbeStatus string      `json:"probe_status"`
		MP4Mode     string      `json:"mp4_mode"`
	}{d, probe, probeStatus, "原始视频转封装 MP4（不缩放、不转码）；JPEG 预览来自分析服务"})
}

func findFFprobe(ffmpeg string) string {
	if ffmpeg != "" {
		candidate := filepath.Join(filepath.Dir(ffmpeg), "ffprobe")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	bin, _ := exec.LookPath("ffprobe")
	return bin
}

func findFFmpeg(configured string) string {
	if configured != "" {
		if info, err := os.Stat(configured); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return configured
		}
	}
	if bin, err := exec.LookPath("ffmpeg"); err == nil {
		return bin
	}
	for _, candidate := range []string{"./bin/ffmpeg", "./ffmpeg", "../bin/ffmpeg"} {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

type limitedProbeOutput struct{ bytes.Buffer }

func (b *limitedProbeOutput) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 64<<10 {
		return 0, errors.New("probe output too large")
	}
	return b.Buffer.Write(p)
}

func probeRelay(ctx context.Context, binary, source string) (*videoProbe, string) {
	if !strings.HasPrefix(source, "rtsp://") && !strings.HasPrefix(source, "rtsps://") {
		return nil, "当前不是 RTSP 中转流，无法探测。"
	}
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-v", "error", "-rtsp_transport", "tcp", "-timeout", "4000000", "-analyzeduration", "1500000", "-probesize", "1000000", "-select_streams", "v:0", "-show_entries", "stream=codec_name,profile,width,height,pix_fmt,avg_frame_rate,bit_rate", "-of", "json", source)
	var out limitedProbeOutput
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, "中转流探测失败或超时，请确认摄像头在线后重试。"
	}
	var result struct {
		Streams []videoProbe `json:"streams"`
	}
	if json.Unmarshal(out.Bytes(), &result) != nil || len(result.Streams) == 0 || result.Streams[0].Width <= 0 || result.Streams[0].Height <= 0 {
		return nil, "中转流尚未返回视频尺寸。"
	}
	return &result.Streams[0], "已实测内部 RTSP 中转流"
}

var (
	ffmpegVideoLine = regexp.MustCompile(`(?m)^\s*Stream #\d+:\d+(?:\[[^\]]+\])?(?:\([^)]+\))?: Video: (.+)$`)
	videoDimensions = regexp.MustCompile(`\b(\d{2,5})x(\d{2,5})\b`)
	videoPixelFmt   = regexp.MustCompile(`,\s*([a-zA-Z][a-zA-Z0-9_]+)(?:\(|,)`)
	videoFrameRate  = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)\s+fps\b`)
	videoBitRate    = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)\s*(k|M)?b/s\b`)
)

func parseFFmpegVideo(stderr string) *videoProbe {
	match := ffmpegVideoLine.FindStringSubmatch(stderr)
	if len(match) != 2 {
		return nil
	}
	line := match[1]
	dimensions := videoDimensions.FindStringSubmatch(line)
	if len(dimensions) != 3 {
		return nil
	}
	result := &videoProbe{}
	parts := strings.SplitN(line, ",", 2)
	codecAndProfile := strings.Fields(parts[0])
	if len(codecAndProfile) > 0 {
		result.Codec = codecAndProfile[0]
	}
	if profile := regexp.MustCompile(`\(([^)]+)\)`).FindStringSubmatch(parts[0]); len(profile) == 2 {
		result.Profile = profile[1]
	}
	if pixelFmt := videoPixelFmt.FindStringSubmatch(line); len(pixelFmt) == 2 {
		result.PixelFormat = pixelFmt[1]
	}
	result.Width, _ = strconv.Atoi(dimensions[1])
	result.Height, _ = strconv.Atoi(dimensions[2])
	if frameRate := videoFrameRate.FindStringSubmatch(line); len(frameRate) == 2 {
		result.FrameRate = frameRate[1] + "/1"
	}
	if bitRate := videoBitRate.FindStringSubmatch(line); len(bitRate) == 3 {
		multiplier := 1.0
		if bitRate[2] == "k" {
			multiplier = 1000
		} else if bitRate[2] == "M" {
			multiplier = 1_000_000
		}
		if value, err := strconv.ParseFloat(bitRate[1], 64); err == nil {
			result.BitRate = strconv.FormatInt(int64(value*multiplier), 10)
		}
	}
	return result
}

// probeRelayWithFFmpeg is a fallback for minimal installations that bundle
// ffmpeg but omit the separate ffprobe executable. Output is parsed in memory;
// ffmpeg stderr may contain private source details and is never returned.
func probeRelayWithFFmpeg(ctx context.Context, binary, source string) (*videoProbe, string) {
	if !strings.HasPrefix(source, "rtsp://") && !strings.HasPrefix(source, "rtsps://") {
		return nil, "当前不是 RTSP 中转流，无法探测。"
	}
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-nostdin", "-hide_banner", "-loglevel", "info",
		"-rtsp_transport", "tcp", "-timeout", "4000000", "-analyzeduration", "1500000", "-probesize", "1000000",
		"-i", source, "-map", "0:v:0", "-frames:v", "1", "-f", "null", "-")
	var stderr limitedProbeOutput
	cmd.Stdout = io.Discard
	cmd.Stderr = &stderr
	_ = cmd.Run()
	if video := parseFFmpegVideo(stderr.String()); video != nil && video.Width > 0 && video.Height > 0 {
		return video, "已通过 FFmpeg 实测内部 RTSP 中转流（ffprobe 不可用时的探测）"
	}
	if ctx.Err() != nil {
		return nil, "内部 RTSP 中转流探测超时，请确认摄像头在线后重试。"
	}
	return nil, "FFmpeg 未能读取中转流尺寸，请确认摄像头在线后重试。"
}
