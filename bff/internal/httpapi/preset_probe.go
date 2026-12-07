package httpapi

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
)

type presetProbeCapabilities struct {
	List   string `json:"list"`
	Goto   string `json:"goto"`
	Set    string `json:"set"`
	Remove string `json:"remove"`
}

type presetProbePosition struct {
	Token string `json:"token"`
	Name  string `json:"name"`
}

type presetProbeResponse struct {
	StreamID     string                  `json:"stream_id"`
	CheckedAt    time.Time               `json:"checked_at"`
	Source       string                  `json:"source"`
	Status       string                  `json:"status"`
	Reason       string                  `json:"reason"`
	Message      string                  `json:"message"`
	Model        string                  `json:"model"`
	Presets      []presetProbePosition   `json:"presets"`
	Capabilities presetProbeCapabilities `json:"capabilities"`
	Warnings     []string                `json:"warnings"`
}

var presetProbeModelPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{0,128}$`)
var presetProbeTokenPattern = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)

// Only fixed messages cross the media boundary. An upstream error, source
// URL or credential must never become a diagnostic message in the browser.
func presetProbeMessage(reason string) string {
	switch reason {
	case "presets_found":
		return "已读到设备预置位列表；实际回位、保存和删除能力尚未验证。"
	case "empty_list":
		return "预置位列表接口可读，但没有已保存的位置；可先在米家 App 保存一个位置后重新检测。"
	case "property_unsupported":
		return "米家云端返回常看位置服务或属性不存在。米家 App 可能通过该型号的其他接口访问常看位置。"
	case "invalid_source":
		return "摄像头接入信息不完整，无法确认检测对象；请检查或重新接入。"
	case "model_unknown":
		return "无法识别摄像头型号，本次尚未验证预置位能力。"
	case "credentials_missing":
		return "尚未配置可用于查询的小米账号，请在系统设置中登录后重试。"
	case "credentials_invalid", "auth_failed":
		return "小米账号凭据不完整或已失效，请在系统设置中重新登录后重试。"
	case "account_mismatch":
		return "当前小米账号与摄像头接入账号不一致，请使用对应账号重新接入后检测。"
	case "region_unsupported":
		return "当前接入地区尚未适配此次查询，无法判断设备预置位能力。"
	case "device_offline":
		return "设备离线或当前无法响应，尚不能判断预置位能力。"
	case "timeout":
		return "查询超时，请确认摄像头及网络正常后重试；超时不代表设备不支持。"
	case "cloud_error":
		return "米家查询暂未成功，请检查账号、地区及设备连接后重试。"
	case "invalid_response":
		return "设备未返回可识别的预置位列表，此型号或固件可能使用其他接口。"
	case "cancelled":
		return "本次检测已取消，尚未得到设备能力结论。"
	}
	return ""
}

func decodePresetProbe(raw []byte, streamID string) (*presetProbeResponse, bool) {
	var result presetProbeResponse
	if json.Unmarshal(raw, &result) != nil || result.StreamID != streamID || result.Source != "xiaomi_miot" || result.CheckedAt.IsZero() || !presetProbeModelPattern.MatchString(result.Model) || len(result.Presets) > 100 || presetProbeMessage(result.Reason) == "" {
		return nil, false
	}
	if result.Status != "supported" && result.Status != "unknown" {
		return nil, false
	}
	caps := result.Capabilities
	if (caps.List != "supported" && caps.List != "unsupported" && caps.List != "unknown") || caps.Goto != "unknown" || caps.Set != "unknown" || caps.Remove != "unknown" {
		return nil, false
	}
	if result.Reason == "presets_found" {
		if result.Status != "supported" || caps.List != "supported" || len(result.Presets) == 0 {
			return nil, false
		}
	} else if result.Status != "unknown" || len(result.Presets) != 0 || (result.Reason == "empty_list" && caps.List != "supported") || (result.Reason == "property_unsupported" && caps.List != "unsupported") || (result.Reason != "empty_list" && result.Reason != "property_unsupported" && caps.List != "unknown") {
		return nil, false
	}
	seen := make(map[string]bool)
	for _, position := range result.Presets {
		if !presetProbeTokenPattern.MatchString(position.Token) || seen[position.Token] || !utf8.ValidString(position.Name) || len(position.Name) == 0 || len(position.Name) > 512 || strings.IndexFunc(position.Name, unicode.IsControl) >= 0 {
			return nil, false
		}
		seen[position.Token] = true
	}
	if result.Presets == nil {
		result.Presets = []presetProbePosition{}
	}
	result.Message = presetProbeMessage(result.Reason)
	result.Warnings = []string{
		"本次仅查询设备预置位列表，不会转动镜头、修改设备位置或本地预置位。",
		"仅验证一个米家候选接口；未读到位置不能排除设备通过其他接口提供收藏点。",
		"回位、保存及删除未进行实测；当前全局 ONVIF 服务没有单台摄像头绑定，未作为本次检测依据。",
	}
	return &result, true
}

func (h *Handler) handlePresetProbe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := chi.URLParam(r, "id")
	stream, err := h.st.GetStream(r.Context(), id)
	if err != nil {
		status := http.StatusInternalServerError
		body := map[string]string{"error": "摄像头不存在或暂不可用"}
		if errors.Is(err, sql.ErrNoRows) {
			status = http.StatusNotFound
			body["code"] = "stream_not_found"
		}
		writeJSON(w, status, body)
		return
	}
	u, err := url.Parse(stream.InternalRTSPURL)
	if err != nil || u.Scheme != "xiaomi" || u.Host == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "当前预置位只读检测适用于米家摄像头"})
		return
	}
	if !stream.Enabled {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "请先启用摄像头并确认已接入后检测"})
		return
	}
	var body *struct{}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || body == nil || decoder.Decode(&struct{}{}) != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "检测请求仅接受空对象，不接受设备地址、凭据或控制指令"})
		return
	}
	base := strings.TrimRight(h.cfg.MediaInternalBase, "/")
	if base == "" {
		base = "http://127.0.0.1:8091"
	}
	target, err := url.Parse(base)
	if err != nil || target.Host == "" || target.User != nil || (target.Scheme != "http" && target.Scheme != "https") || h.cfg.MediaServiceTokenValue() == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "媒体服务尚未配置，暂时无法检测"})
		return
	}
	target.Path = strings.TrimRight(target.Path, "/") + "/streams/preset-probe"
	target.RawPath, target.RawQuery, target.Fragment = "", "", ""
	hash := sha256.Sum256([]byte(stream.InternalRTSPURL))
	payload, _ := json.Marshal(map[string]string{"stream_id": id, "source_hash": hex.EncodeToString(hash[:])})
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target.String(), bytes.NewReader(payload))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "无法创建媒体检测请求"})
		return
	}
	req.Header.Set("Authorization", "Bearer "+h.cfg.MediaServiceTokenValue())
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := doServiceRequest(client, req, "media")
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "媒体检测服务暂不可达或超时，本次未取得设备能力结论"})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		status, message := http.StatusBadGateway, "媒体检测服务返回异常，本次未取得设备能力结论"
		errorCode := ""
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			message = "媒体服务认证失败，请检查服务配置"
		case http.StatusBadRequest:
			status, message = http.StatusBadRequest, "摄像头媒体配置不适用于本次检测，请刷新后重试"
		case http.StatusNotFound:
			// An older media binary returns a router 404 here. Only an explicit
			// protocol code proves that this endpoint exists but lacks the stream.
			status, errorCode, message = http.StatusServiceUnavailable, "preset_probe_unavailable", "媒体服务尚未提供预置位检测接口，请同步更新并重启 BFF 和 media"
			var upstream struct {
				Code string `json:"code"`
			}
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4097))
			if readErr == nil && len(raw) <= 4096 && json.Unmarshal(raw, &upstream) == nil && upstream.Code == "stream_not_registered" {
				status, errorCode, message = http.StatusConflict, "stream_not_registered", "摄像头尚未在媒体服务登记，请先启用或重连"
			}
		case http.StatusConflict:
			status, message = http.StatusConflict, "摄像头尚未连接或为演示流，请启用真实设备并重连后检测"
		case http.StatusTooManyRequests:
			status, message = http.StatusTooManyRequests, "已有检测正在进行或刚刚完成，请稍后重试"
			w.Header().Set("Retry-After", "5")
		case http.StatusServiceUnavailable:
			status, message = http.StatusServiceUnavailable, "媒体或米家账号服务暂不可用"
		}
		body := map[string]string{"error": message}
		if errorCode != "" {
			body["code"] = errorCode
		}
		writeJSON(w, status, body)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (128<<10)+1))
	if err != nil || len(raw) > 128<<10 {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "媒体服务返回了无效的检测响应"})
		return
	}
	result, ok := decodePresetProbe(raw, id)
	if !ok {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "媒体服务返回了无法验证的检测结果，本次不作设备能力判断"})
		return
	}
	current, err := h.st.GetStream(r.Context(), id)
	if err != nil || !current.Enabled || current.InternalRTSPURL != stream.InternalRTSPURL {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "检测期间摄像头接入配置已改变，请刷新后重新检测"})
		return
	}
	writeJSON(w, http.StatusOK, result)
}
