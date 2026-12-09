package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/redis/go-redis/v9"
)

type capabilityState struct {
	AnalysisFrameVersion int    `json:"analysis_frame_version,omitempty"`
	StreamID             string `json:"stream_id"`
	Status               string `json:"status"`
	Reason               string `json:"reason,omitempty"`
}
type alertCapability struct {
	FrameTriggers []string            `json:"frame_triggers,omitempty"`
	ID            string              `json:"id"`
	Label         string              `json:"label"`
	Attributes    map[string][]string `json:"attributes"`
	Supports      []string            `json:"supports"`
	Spatial       bool                `json:"spatial"`
	Status        string              `json:"status"`
	Reason        string              `json:"reason,omitempty"`
	Streams       []capabilityState   `json:"streams"`
	detector      string
	loaded        string
}
type analyzerCapabilitySession struct {
	AnalysisFrameVersion int      `json:"analysis_frame_version"`
	Status               string   `json:"status"`
	HasFrame             bool     `json:"has_frame"`
	SyntheticFallback    bool     `json:"synthetic_fallback"`
	LastFrameAge         *float64 `json:"last_frame_age_sec"`
	Enabled              []string `json:"enabled_detectors"`
	Loaded               []string `json:"loaded_detectors"`
	AudioActive          bool     `json:"audio_listener_active"`
	AudioAvailable       bool     `json:"audio_source_available"`
}

func (h *Handler) capabilityCatalog(ctx context.Context, selected string) ([]alertCapability, error) {
	streams, err := h.st.ListStreams(ctx)
	if err != nil {
		return nil, err
	}
	var status struct {
		Sessions map[string]analyzerCapabilitySession `json:"sessions"`
	}
	if target := h.internalAnalyzerURL("/healthz"); target != nil {
		requestCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		req, _ := http.NewRequestWithContext(requestCtx, http.MethodGet, target.String(), nil)
		if resp, requestErr := doServiceRequest(analyzerStatusHTTPClient, req, "analyzer"); requestErr == nil {
			if resp.StatusCode == http.StatusOK {
				raw, readErr := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
				if readErr == nil && len(raw) <= 1<<20 {
					_ = json.Unmarshal(raw, &status)
				}
			}
			resp.Body.Close()
		}
		cancel()
	}
	enabled := []string{"person", "pet", "pose", "fire", "smoke", "audio", "stgcn"}
	if raw, getErr := h.st.GetSetting(ctx, "notifications"); getErr == nil {
		var settings struct {
			Enabled []string `json:"enabled_detectors"`
		}
		if json.Unmarshal([]byte(raw), &settings) == nil && settings.Enabled != nil {
			enabled = settings.Enabled
		}
	}
	catalog := []alertCapability{
		{ID: "PERSON", Label: "人员", Spatial: true, detector: "person", loaded: "person", Attributes: map[string][]string{"moved": {"true", "false"}, "is_child": {"true", "false"}}},
		{ID: "PET", Label: "宠物", Spatial: true, detector: "pet", loaded: "pet", Attributes: map[string][]string{"species": {"cat", "dog"}}},
		{ID: "POSE", Label: "人体姿态", Spatial: true, detector: "pose", loaded: "pose", Attributes: map[string][]string{"posture": {"stand", "sit", "lie"}, "fall_candidate": {"true", "false"}, "is_child": {"true", "false"}}},
		{ID: "FIRE", Label: "火焰", Spatial: true, detector: "fire", loaded: "fire_smoke"},
		{ID: "SMOKE", Label: "烟雾", Spatial: true, detector: "smoke", loaded: "fire_smoke"},
		{ID: "CRY", Label: "婴儿哭声", detector: "audio", loaded: "audio"},
		{ID: "SCREAM", Label: "呼救 / 尖叫", detector: "audio", loaded: "audio"},
		{ID: "AUDIO_ALARM", Label: "报警器声音", detector: "audio", loaded: "audio"},
		{ID: "GLASS_BREAK", Label: "玻璃碎裂", detector: "audio", loaded: "audio"},
		{ID: "PET_VOCAL", Label: "宠物叫声", detector: "audio", loaded: "audio"},
	}
	for i := range catalog {
		cap := &catalog[i]
		cap.Status = "source_unavailable"
		cap.Reason = "没有运行中的分析会话"
		cap.Streams = []capabilityState{}
		if cap.Attributes == nil {
			cap.Attributes = map[string][]string{}
		}
		cap.Supports = []string{"detection", "window_count"}
		if cap.Spatial {
			cap.Supports = append(cap.Supports, "zone")
		}
		if cap.ID == "PERSON" || cap.ID == "PET" || cap.ID == "POSE" {
			cap.Supports = append(cap.Supports, "track", "zone_transition", "dwell")
		}
		if cap.ID == "PERSON" || cap.ID == "PET" {
			cap.FrameTriggers = []string{"detection.match", "window.count_reached", "presence.started", "zone.visit_recorded", "zone.entered", "zone.exited", "zone.dwell_threshold", "presence.accumulated_dwell"}
		}
		for _, stream := range streams {
			if selected != "" && stream.ID != selected {
				continue
			}
			state := capabilityState{StreamID: stream.ID, Status: "source_unavailable", Reason: "没有运行中的分析会话"}
			session, ok := status.Sessions[stream.ID]
			state.AnalysisFrameVersion = session.AnalysisFrameVersion
			switch {
			case !stream.Enabled || !hasString(enabled, cap.detector) || (h.streamMgr != nil && h.streamMgr.IsAnalysisOff(ctx, stream.ID)):
				state.Status = "disabled"
				state.Reason = "摄像头或检测器已停用"
			case !ok:
			case !hasString(session.Enabled, cap.detector):
				state.Status = "disabled"
				state.Reason = "当前分析会话未启用此检测器"
			case !hasString(session.Loaded, cap.loaded):
				state.Status = "model_missing"
				state.Reason = "当前分析会话未加载所需模型"
			case session.SyntheticFallback || !session.HasFrame || session.Status != "running" || session.LastFrameAge == nil || *session.LastFrameAge < 0 || *session.LastFrameAge > 10:
				state.Reason = "视频源未就绪或暂时不可用"
			case cap.detector == "audio" && (!session.AudioActive || !session.AudioAvailable):
				state.Reason = "音频分析源未启动"
			default:
				state.Status = "available"
				state.Reason = ""
			}
			cap.Streams = append(cap.Streams, state)
			if state.Status == "available" || cap.Status != "available" {
				cap.Status = state.Status
				cap.Reason = state.Reason
			}
		}
	}
	return catalog, nil
}
func hasString(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}

func (h *Handler) handleAlertCapabilities(w http.ResponseWriter, r *http.Request) {
	selected := r.URL.Query().Get("stream_id")
	if selected != "" {
		if _, err := h.st.GetStream(r.Context(), selected); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "camera not found"})
			return
		}
	}
	catalog, err := h.capabilityCatalog(r.Context(), selected)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "could not read capabilities"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"capabilities": catalog, "confidence_threshold": h.st.ConfidenceThreshold(r.Context())})
}

func (h *Handler) ruleRuntime(ctx context.Context, def rules.Definition, catalog []alertCapability) (string, string) {
	if !def.Enabled {
		return "disabled", "规则已停用"
	}
	var runtimeReady int
	if err := h.st.DB().QueryRowContext(ctx, `SELECT 1 FROM rule_runtime_state LIMIT 1`).Scan(&runtimeReady); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "state_unavailable", "无法读取规则状态存储，规则已暂停"
	}
	scope := def.Scope.StreamIDs
	if len(scope) == 0 {
		streams, err := h.st.ListStreams(ctx)
		if err != nil {
			return "source_unavailable", "无法读取摄像头"
		}
		for _, stream := range streams {
			scope = append(scope, stream.ID)
		}
	}
	available := 0
	reason := "没有可用的分析会话"
	state := "source_unavailable"
	for _, streamID := range scope {
		current := "source_unavailable"
		currentReason := "没有可用的分析会话"
		for _, cap := range catalog {
			if cap.ID == def.When.Entity.Capability {
				for _, stream := range cap.Streams {
					if stream.StreamID == streamID {
						current = stream.Status
						currentReason = stream.Reason
						if current == "available" && def.SchemaVersion == 2 && stream.AnalysisFrameVersion < 1 {
							current = "source_unavailable"
							currentReason = "分析会话未提供完整采样帧"
						}
					}
				}
			}
		}
		zoneKeys := builtinZoneDependencies(def)
		if def.When.ZoneID != "" || len(zoneKeys) > 0 {
			marker, markerErr := "", error(nil)
			if h.rdb != nil {
				marker, markerErr = h.rdb.Get(ctx, "stream:calibration:stale:"+streamID).Result()
			}
			if markerErr != nil && markerErr != redis.Nil {
				current = "state_unavailable"
				currentReason = "无法读取摄像头视角状态，区域规则已暂停"
			} else if marker == "1" || h.streamMgr != nil && h.streamMgr.IsCalibrationStale(ctx, streamID) {
				current = "calibration_stale"
				currentReason = "摄像头视角已改变，请重新标定"
			} else {
				cal, err := h.st.GetLatestCalibration(ctx, streamID)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					current = "state_unavailable"
					currentReason = "无法读取区域配置，规则已暂停"
				} else if (def.When.ZoneID != "" && !calibrationHasZone(cal, def.When.ZoneID)) || (len(zoneKeys) > 0 && !calibrationHasZoneType(cal, zoneKeys)) {
					current = "zone_missing"
					currentReason = "请先标定规则所需区域；引用区域不可为空或已停用"
				}
			}
		}
		if current == "available" {
			available++
		} else {
			state = current
			reason = currentReason
		}
	}
	if available == len(scope) && available > 0 {
		return "available", ""
	}
	if available > 0 {
		return "partial", "部分摄像头暂停：" + reason
	}
	return state, reason
}
func calibrationHasZone(cal *store.Calibration, id string) bool {
	if cal == nil {
		return false
	}
	for _, raw := range cal.Polygons {
		zones, _ := raw.([]any)
		for _, raw := range zones {
			zone, _ := raw.(map[string]any)
			if zone["id"] == id && zone["enabled"] != false {
				return true
			}
		}
	}
	return false
}

// Legacy templates retain their existing OR semantics for named zone groups.
// A custom rule always references its stable ID instead.
func builtinZoneDependencies(def rules.Definition) []string {
	if def.Legacy == nil || def.When.Event != "legacy.builtin" {
		return nil
	}
	switch def.Then.EventType {
	case "cat_zone":
		return []string{"cat_zones", "danger_zones"}
	case "intrusion", "child_danger":
		return []string{"danger_zones"}
	case "zone_dwell":
		return []string{"bathroom_zones"}
	case "night_wander":
		return []string{"bedroom_zones"}
	}
	return nil
}
func calibrationHasZoneType(cal *store.Calibration, keys []string) bool {
	if cal == nil {
		return false
	}
	for _, key := range keys {
		zones, _ := cal.Polygons[key].([]any)
		for _, raw := range zones {
			zone, _ := raw.(map[string]any)
			points, _ := zone["points"].([]any)
			if zone != nil && zone["enabled"] != false && len(points) >= 3 {
				return true
			}
		}
	}
	return false
}
