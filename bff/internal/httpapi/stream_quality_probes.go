package httpapi

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// These response types deliberately exclude Xiaomi source URLs, device IDs,
// command output and raw go2rtc metadata, including unexpected upstream fields.
type qualityProbeVideo struct {
	CodecName       string   `json:"codec_name"`
	Profile         string   `json:"profile"`
	Width           int      `json:"width"`
	Height          int      `json:"height"`
	PixelFormat     string   `json:"pix_fmt"`
	FrameRate       string   `json:"avg_frame_rate"`
	DeclaredBitRate *float64 `json:"declared_bit_rate_bps"`
}

type qualityProbeResult struct {
	Subtype           string             `json:"subtype"`
	Status            string             `json:"status"`
	ProbeStatus       string             `json:"probe_status"`
	Video             *qualityProbeVideo `json:"video"`
	AverageReceiveBPS *float64           `json:"average_receive_bitrate_bps"`
	WindowSeconds     *float64           `json:"measurement_window_seconds"`
	AudioTracks       []string           `json:"audio_tracks"`
}

type qualityProbeTask struct {
	ProbeID             string               `json:"probe_id"`
	StreamID            string               `json:"stream_id"`
	State               string               `json:"state"`
	CandidateCount      int                  `json:"candidate_count"`
	CompletedCandidates int                  `json:"completed_candidates"`
	CurrentCandidate    *string              `json:"current_candidate"`
	CreatedAt           time.Time            `json:"created_at"`
	StartedAt           *time.Time           `json:"started_at"`
	FinishedAt          *time.Time           `json:"finished_at"`
	Results             []qualityProbeResult `json:"results"`
	Warnings            []string             `json:"warnings"`
}

var qualityProbeFrameRatePattern = regexp.MustCompile(`^[0-9]{1,8}(?:\.[0-9]{1,6})?(?:/[0-9]{1,8})?$`)

func (h *Handler) qualityProbeStream(w http.ResponseWriter, r *http.Request, starting bool) bool {
	w.Header().Set("Cache-Control", "no-store")
	stream, err := h.st.GetStream(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, sql.ErrNoRows) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]string{"error": "摄像头不存在或暂不可用"})
		return false
	}
	source, err := url.Parse(stream.InternalRTSPURL)
	if err != nil || source.Scheme != "xiaomi" || source.Host == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "拉流档位检测仅适用于米家摄像头"})
		return false
	}
	if starting && !stream.Enabled {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "请先启用并连接摄像头后检测"})
		return false
	}
	return true
}

func (h *Handler) handleStartQualityProbe(w http.ResponseWriter, r *http.Request) {
	if !h.qualityProbeStream(w, r, true) {
		return
	}
	var body *struct {
		Channel *string `json:"channel,omitempty"`
		Subdid  *string `json:"subdid,omitempty"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err != nil || !json.Valid(raw) || decoder.Decode(&body) != nil || body == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "检测参数无效，仅接受 channel 和 subdid"})
		return
	}
	for _, option := range []*string{body.Channel, body.Subdid} {
		if option != nil && (len(*option) > 128 || strings.ContainsAny(*option, "\r\n\x00")) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "channel 和 subdid 最多 128 字节且不能包含换行或空字符"})
			return
		}
	}
	payload, _ := json.Marshal(struct {
		StreamID string  `json:"stream_id"`
		Channel  *string `json:"channel,omitempty"`
		Subdid   *string `json:"subdid,omitempty"`
	}{chi.URLParam(r, "id"), body.Channel, body.Subdid})
	response, ok := h.qualityProbeRequest(w, r, http.MethodPost, "", payload)
	if !ok {
		return
	}
	task, ok := decodeQualityProbeTask(response, chi.URLParam(r, "id"), "")
	if !ok {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "媒体服务返回了无效的检测任务"})
		return
	}
	writeJSON(w, http.StatusAccepted, task)
}

func (h *Handler) readQualityProbe(w http.ResponseWriter, r *http.Request) (*qualityProbeTask, bool) {
	probeID := chi.URLParam(r, "probe_id")
	if !validQualityProbeID(probeID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "任务已失效，请重新检测"})
		return nil, false
	}
	response, ok := h.qualityProbeRequest(w, r, http.MethodGet, probeID, nil)
	if !ok {
		return nil, false
	}
	task, ok := decodeQualityProbeTask(response, chi.URLParam(r, "id"), probeID)
	if !ok {
		// Ownership mismatches are indistinguishable from unknown jobs.
		var identity struct {
			StreamID string `json:"stream_id"`
		}
		if json.Unmarshal(response, &identity) == nil && identity.StreamID != "" && identity.StreamID != chi.URLParam(r, "id") {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "任务已失效，请重新检测"})
		} else {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "媒体服务返回了无效的检测任务"})
		}
		return nil, false
	}
	return task, true
}

func (h *Handler) handleGetQualityProbe(w http.ResponseWriter, r *http.Request) {
	if !h.qualityProbeStream(w, r, false) {
		return
	}
	if task, ok := h.readQualityProbe(w, r); ok {
		writeJSON(w, http.StatusOK, task)
	}
}

func (h *Handler) handleCancelQualityProbe(w http.ResponseWriter, r *http.Request) {
	if !h.qualityProbeStream(w, r, false) {
		return
	}
	if _, ok := h.readQualityProbe(w, r); !ok {
		return
	}
	response, ok := h.qualityProbeRequest(w, r, http.MethodDelete, chi.URLParam(r, "probe_id"), nil)
	if !ok {
		return
	}
	var result struct {
		OK    bool   `json:"ok"`
		State string `json:"state"`
	}
	if json.Unmarshal(response, &result) != nil || !result.OK || (result.State != "cancelling" && result.State != "cancelled" && result.State != "completed" && result.State != "failed") {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "媒体服务返回了无效的取消状态"})
		return
	}
	status := http.StatusOK
	if result.State == "cancelling" {
		status = http.StatusAccepted
	}
	writeJSON(w, status, result)
}

// Only the configured service origin and fixed path can receive its bearer
// token. Browser query strings, cookies and authorization are never forwarded.
func (h *Handler) qualityProbeRequest(w http.ResponseWriter, r *http.Request, method, probeID string, body []byte) ([]byte, bool) {
	base := strings.TrimRight(h.cfg.MediaInternalBase, "/")
	if base == "" {
		base = "http://127.0.0.1:8091"
	}
	target, err := url.Parse(base)
	if err != nil || target.Host == "" || target.User != nil || (target.Scheme != "http" && target.Scheme != "https") || h.cfg.MediaServiceTokenValue() == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "媒体服务尚未配置，暂时无法检测"})
		return nil, false
	}
	target.Path = strings.TrimRight(target.Path, "/") + "/streams/probes"
	if probeID != "" {
		target.Path += "/" + probeID
	}
	target.RawPath, target.RawQuery, target.Fragment = "", "", ""
	req, err := http.NewRequestWithContext(r.Context(), method, target.String(), bytes.NewReader(body))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "无法创建媒体检测请求"})
		return nil, false
	}
	req.Header.Set("Authorization", "Bearer "+h.cfg.MediaServiceTokenValue())
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := doServiceRequest(client, req, "media")
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "媒体检测服务暂不可达，请稍后重试"})
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		status, message := http.StatusBadGateway, "媒体检测服务返回异常，请稍后重试"
		switch resp.StatusCode {
		case http.StatusBadRequest:
			status, message = http.StatusBadRequest, "检测参数无效"
		case http.StatusNotFound:
			status, message = http.StatusNotFound, "任务已失效，请重新检测"
			if method == http.MethodPost {
				status, message = http.StatusConflict, "摄像头尚未在媒体服务连接，请先启用或重连"
			}
		case http.StatusConflict:
			status, message = http.StatusConflict, "摄像头尚未就绪或已有检测任务，请确认已连接并等待当前任务结束"
		case http.StatusTooManyRequests:
			status, message = http.StatusTooManyRequests, "已有检测任务正在运行，请稍后重试"
			w.Header().Set("Retry-After", "5")
		case http.StatusServiceUnavailable:
			status, message = http.StatusServiceUnavailable, "媒体检测能力暂不可用，请检查 go2rtc 和探测工具"
		case http.StatusUnauthorized, http.StatusForbidden:
			message = "媒体服务认证失败，请检查服务配置"
		}
		writeJSON(w, status, map[string]string{"error": message})
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (256<<10)+1))
	if err != nil || len(raw) > 256<<10 || !json.Valid(raw) {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "媒体服务返回了无效的检测响应"})
		return nil, false
	}
	return raw, true
}

func validQualityProbeID(id string) bool {
	if !strings.HasPrefix(id, "qp_") || len(id) < 4 || len(id) > 80 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func validQualitySubtype(value string) bool {
	return value == "" || value == "hd" || value == "sd" || value == "auto" || len(value) == 1 && value[0] >= '0' && value[0] <= '5'
}

func validQualityProbeState(value string) bool {
	switch value {
	case "queued", "running", "completed", "failed", "cancelling", "cancelled":
		return true
	}
	return false
}

func qualityProbeStatus(status string) string {
	switch status {
	case "queued":
		return "等待检测"
	case "running":
		return "正在检测"
	case "success":
		return "视频流已实测"
	case "connect_failed":
		return "本次未能验证，可能受设备并发连接限制"
	case "timeout":
		return "本次未能验证：检测超时，可能受设备并发连接限制"
	case "no_video":
		return "未收到视频包"
	case "probe_unavailable":
		return "探测工具不可用"
	case "cancelled":
		return "已取消"
	case "internal_error":
		return "检测暂不可用"
	}
	return ""
}

func decodeQualityProbeTask(raw []byte, streamID, probeID string) (*qualityProbeTask, bool) {
	var task qualityProbeTask
	if json.Unmarshal(raw, &task) != nil || !validQualityProbeID(task.ProbeID) || task.StreamID != streamID || (probeID != "" && task.ProbeID != probeID) || !validQualityProbeState(task.State) || task.CandidateCount != 10 || task.CompletedCandidates < 0 || task.CompletedCandidates > 10 || task.CreatedAt.IsZero() || len(task.Results) > 10 || (task.CurrentCandidate != nil && !validQualitySubtype(*task.CurrentCandidate)) {
		return nil, false
	}
	validNumber := func(number *float64) bool {
		return number == nil || *number >= 0 && !math.IsInf(*number, 0) && !math.IsNaN(*number)
	}
	validToken := func(value string) bool {
		if len(value) > 80 {
			return false
		}
		for _, c := range value {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(" _.:/-", c)) {
				return false
			}
		}
		return !strings.Contains(value, "//")
	}
	validFrameRate := func(value string) bool {
		if value == "" {
			return true
		}
		return qualityProbeFrameRatePattern.MatchString(value) && !strings.HasSuffix(value, "/0")
	}
	seen := make(map[string]bool)
	for i := range task.Results {
		result := &task.Results[i]
		if !validQualitySubtype(result.Subtype) || seen[result.Subtype] || qualityProbeStatus(result.Status) == "" || !validNumber(result.AverageReceiveBPS) || !validNumber(result.WindowSeconds) || len(result.AudioTracks) > 16 {
			return nil, false
		}
		seen[result.Subtype] = true
		result.ProbeStatus = qualityProbeStatus(result.Status)
		if result.Status != "success" {
			result.Video, result.AverageReceiveBPS, result.WindowSeconds = nil, nil, nil
			result.AudioTracks = []string{}
		} else if result.Video == nil || (result.AverageReceiveBPS == nil) != (result.WindowSeconds == nil) || (result.WindowSeconds != nil && *result.WindowSeconds <= 0) {
			return nil, false
		}
		if video := result.Video; video != nil {
			if video.Width <= 0 || video.Width > 16384 || video.Height <= 0 || video.Height > 16384 || video.CodecName == "" || !validNumber(video.DeclaredBitRate) || !validToken(video.CodecName) || !validToken(video.Profile) || !validToken(video.PixelFormat) || !validFrameRate(video.FrameRate) {
				return nil, false
			}
		}
		for _, audio := range result.AudioTracks {
			if !validToken(audio) {
				return nil, false
			}
		}
		if result.AudioTracks == nil {
			result.AudioTracks = []string{}
		}
	}
	if task.Results == nil {
		task.Results = []qualityProbeResult{}
	}
	// The service may attach diagnostics during cleanup; the browser receives
	// only fixed warnings, never an upstream error or stderr string.
	warnings := []string{}
	for _, warning := range task.Warnings {
		switch warning {
		case "临时检测流回收失败，请稍后检查媒体服务。", "源流计数发生变化或采样不可用，未提供平均接收速率。", "检测总时限已到，剩余档位未能完成。", "媒体服务正在关闭，检测已取消。", "探测工具不可用，未生成设备检测结果。":
			warnings = append(warnings, warning)
		default:
			warnings = append(warnings, "检测存在异常，请检查媒体服务后重试。")
		}
		if len(warnings) >= 10 {
			break
		}
	}
	task.Warnings = warnings
	return &task, true
}
