package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ding-butler/mi-butler/bff/internal/patrol"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/go-chi/chi/v5"
)

type xiaomiPresetAction struct {
	Command  string `json:"command"`
	Token    string `json:"token,omitempty"`
	Name     string `json:"name,omitempty"`
	Revision string `json:"revision,omitempty"`
	Binding  string `json:"binding,omitempty"`
}

type xiaomiPresetResult struct {
	Provider         string                `json:"provider"`
	Binding          string                `json:"binding,omitempty"`
	Reason           string                `json:"reason"`
	Revision         string                `json:"revision,omitempty"`
	Presets          []presetProbePosition `json:"presets"`
	CanGoto          bool                  `json:"can_goto"`
	CanSave          bool                  `json:"can_save"`
	CanRename        bool                  `json:"can_rename"`
	CanRemove        bool                  `json:"can_remove"`
	CanMove          bool                  `json:"can_move"`
	CalibrationStale bool                  `json:"calibration_stale"`
}

var xiaomiPresetMessages = map[string]string{
	"catalogue_unavailable":  "暂时无法查询小米设备规格，请稍后刷新。",
	"model_not_in_catalogue": "公开规格暂未收录这个型号。可以按设备接入支持预置位的 ONVIF 桥。",
	"child_model_unknown":    "暂时无法确认 Hub 子摄像头的预置位协议。可以按子设备接入 ONVIF 桥。",
	"property_unsupported":   "米家云端暂无可用的常看位置接口。可以在米家管理，或按设备接入支持预置位的 ONVIF 桥。",
	"bridge_unavailable":     "摄像头的 ONVIF 桥未能读取预置位。请检查桥是否在线及配置是否匹配。",
	"invalid_response":       "媒体服务返回的预置位结果无效。",
	"invalid_request":        "预置位操作参数无效。",
	"configuration_changed":  "摄像头配置或位置列表已改变，请刷新后重试。",
	"stream_not_registered":  "摄像头尚未在媒体服务登记，请启用或重连。",
	"device_busy":            "摄像头已有预置位操作在进行，请稍后重试。",
	"position_missing":       "该位置已不存在，请刷新列表。",
	"operation_unavailable":  "当前接入方式暂未提供此操作。",
	"action_unconfirmed":     "设备未确认指令结果。请先检查画面或刷新列表，再决定是否重试。",
	"control_lost":           "摄像头控制权已变更。",
	"media_unavailable":      "媒体服务暂不可用。",
}

func xiaomiPresetMessage(reason string) string {
	if message := xiaomiPresetMessages[reason]; message != "" {
		return message
	}
	return presetProbeMessage(reason)
}

func decodeXiaomiPresetResult(r io.Reader) (xiaomiPresetResult, bool) {
	var result xiaomiPresetResult
	const limit = 128 << 10
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, &result) != nil {
		return result, false
	}
	provider := result.Provider == "xiaomi_miot" || result.Provider == "onvif"
	if result.Reason != "ready" && result.Reason != "accepted" {
		return xiaomiPresetResult{Reason: result.Reason}, xiaomiPresetMessage(result.Reason) != ""
	}
	if !provider {
		return result, false
	}
	if result.Reason == "accepted" {
		return xiaomiPresetResult{Provider: result.Provider, Reason: result.Reason, Presets: []presetProbePosition{}}, true
	}
	if decoded, err := hex.DecodeString(result.Revision); err != nil || len(decoded) != sha256.Size || len(result.Presets) > 128 {
		return result, false
	}
	if result.Binding != "" {
		if encoded, err := hex.DecodeString(result.Binding); err != nil || len(encoded) != sha256.Size {
			return result, false
		}
	}
	seen := make(map[string]bool, len(result.Presets))
	for _, p := range result.Presets {
		if p.Token == "" || len(p.Token) > 256 || !utf8.ValidString(p.Token) || strings.IndexFunc(p.Token, unicode.IsControl) >= 0 ||
			p.Name == "" || len(p.Name) > 512 || !utf8.ValidString(p.Name) || strings.IndexFunc(p.Name, unicode.IsControl) >= 0 || seen[p.Token] {
			return result, false
		}
		seen[p.Token] = true
	}
	if result.Presets == nil {
		result.Presets = []presetProbePosition{}
	}
	return result, true
}

func (h *Handler) handleXiaomiPresets(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	fail := func(status int, code, message string) {
		writeJSON(w, status, map[string]string{"code": code, "error": message})
	}
	id := chi.URLParam(r, "id")
	camera, err := h.st.GetStream(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		fail(http.StatusNotFound, "stream_not_found", "摄像头不存在。")
		return
	}
	if err != nil {
		fail(http.StatusInternalServerError, "stream_unavailable", "摄像头配置暂不可用。")
		return
	}
	source, err := url.Parse(camera.InternalRTSPURL)
	if err != nil || source.Scheme != "xiaomi" || source.Hostname() == "" || !camera.Enabled {
		fail(http.StatusConflict, "invalid_source", "请先启用已接入的米家摄像头。")
		return
	}
	action := xiaomiPresetAction{Command: "list"}
	moves := false
	if r.Method == http.MethodPost {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
		decoder.DisallowUnknownFields()
		err := decoder.Decode(&action)
		switch action.Command {
		case "goto", "up", "down", "left", "right", "stop":
			moves = true
		case "save", "rename", "remove":
		default:
			fail(http.StatusBadRequest, "invalid_request", xiaomiPresetMessage("invalid_request"))
			return
		}
		if err != nil || action.Binding != "" || decoder.Decode(&struct{}{}) != io.EOF {
			fail(http.StatusBadRequest, "invalid_request", xiaomiPresetMessage("invalid_request"))
			return
		}
	}
	result, err := h.callXiaomiPresets(r.Context(), id, camera.InternalRTSPURL, action, nil)
	invalidate := func() {
		if moves && h.streamMgr != nil {
			h.streamMgr.InvalidateCalibrationAfterPTZ(r.Context(), id)
		}
	}
	if err != nil {
		var callErr *presetCallError
		errors.As(err, &callErr)
		if moves && callErr.uncertain {
			invalidate()
			if callErr.reason == "media_unavailable" {
				callErr.reason = "action_unconfirmed"
			}
		}
		fail(callErr.status, callErr.reason, xiaomiPresetMessage(callErr.reason))
		return
	}
	if result.Reason == "accepted" || result.Reason == "action_unconfirmed" {
		invalidate()
		result.CalibrationStale = moves
	}
	if r.Method == http.MethodGet {
		current, err := h.st.GetStream(r.Context(), id)
		if err != nil || current.InternalRTSPURL != camera.InternalRTSPURL || !current.Enabled {
			fail(http.StatusConflict, "configuration_changed", xiaomiPresetMessage("configuration_changed"))
			return
		}
	}
	if result.Presets == nil {
		result.Presets = []presetProbePosition{}
	}
	writeJSON(w, http.StatusOK, struct {
		xiaomiPresetResult
		Message string `json:"message,omitempty"`
	}{result, xiaomiPresetMessage(result.Reason)})
}

type presetCallError struct {
	status    int
	reason    string
	uncertain bool
}

func (e *presetCallError) Error() string { return e.reason }

func (h *Handler) callXiaomiPresets(ctx context.Context, id, source string, action xiaomiPresetAction, fence *patrol.Fence) (xiaomiPresetResult, error) {
	var result xiaomiPresetResult
	target := h.internalMediaURL("/streams/xiaomi-presets", "")
	serviceToken := h.cfg.MediaServiceTokenValue()
	if target == nil || serviceToken == "" {
		return result, &presetCallError{http.StatusServiceUnavailable, "media_unavailable", false}
	}
	hash := sha256.Sum256([]byte(source))
	payload, _ := json.Marshal(struct {
		StreamID   string `json:"stream_id"`
		SourceHash string `json:"source_hash"`
		xiaomiPresetAction
		Patrol *patrol.Fence `json:"patrol,omitempty"`
	}{id, hex.EncodeToString(hash[:]), action, fence})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(payload))
	if err != nil {
		return result, &presetCallError{http.StatusBadGateway, "media_unavailable", false}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+serviceToken)
	client := &http.Client{Timeout: 26 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := doServiceRequest(client, req, "media")
	if err != nil {
		return result, &presetCallError{http.StatusBadGateway, "media_unavailable", true}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return result, &presetCallError{http.StatusBadGateway, "media_unavailable", resp.StatusCode >= 500}
	}
	result, valid := decodeXiaomiPresetResult(resp.Body)
	if !valid || result.Reason == "ready" && action.Command != "list" || result.Reason == "accepted" && action.Command == "list" {
		return result, &presetCallError{http.StatusBadGateway, "invalid_response", true}
	}
	return result, nil
}

func (h *Handler) patrolPresets(ctx context.Context, camera store.Stream, action patrol.PresetAction, fence *patrol.Fence) (patrol.Presets, error) {
	result, err := h.callXiaomiPresets(ctx, camera.ID, camera.InternalRTSPURL, xiaomiPresetAction{
		Command: action.Command, Token: action.Token, Revision: action.Revision, Binding: action.Binding,
	}, fence)
	positions := make(map[string]string, len(result.Presets))
	for _, position := range result.Presets {
		positions[position.Token] = position.Name
	}
	return patrol.Presets{Provider: result.Provider, Binding: result.Binding, Revision: result.Revision,
		Reason: result.Reason, CanGoto: result.CanGoto, Positions: positions}, err
}
