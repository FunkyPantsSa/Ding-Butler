package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/notify"
	"github.com/ding-butler/mi-butler/bff/internal/store"
)

var webhookSettingKeys = []string{"webhook_url", "feishu_webhook"}

func (h *Handler) loadNotificationSettings(ctx context.Context) (map[string]any, error) {
	raw, err := h.st.GetSetting(ctx, "notifications")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var settings map[string]any
	if json.Unmarshal([]byte(raw), &settings) != nil || settings == nil {
		settings = map[string]any{"channels": []any{"console"}, "retain_days": 7}
	}
	if threshold, ok := settings["confidence_threshold"].(float64); !ok || !store.ValidConfidenceThreshold(threshold) {
		settings["confidence_threshold"] = store.DefaultConfidenceThreshold
	}
	return settings, nil
}

func (h *Handler) saveNotificationSettings(ctx context.Context, obj map[string]any) (int, error) {
	// Merge under the lock so independent settings forms preserve each other's writes.
	h.notifySettingsMu.Lock()
	defer h.notifySettingsMu.Unlock()
	current, err := h.loadNotificationSettings(ctx)
	if err != nil {
		return http.StatusInternalServerError, errors.New("无法读取通知设置")
	}
	for _, key := range webhookSettingKeys {
		delete(obj, key+"_configured")
		delete(current, key+"_configured")
		if value, exists := obj[key]; exists {
			address, ok := value.(string)
			if !ok {
				return http.StatusBadRequest, errors.New("Webhook 地址必须为字符串")
			}
			obj[key] = strings.TrimSpace(address)
		}
	}
	if input, ok := obj["quiet_hours"]; ok {
		var quiet store.QuietHours
		data, err := json.Marshal(input)
		if err != nil || json.Unmarshal(data, &quiet) != nil || !quiet.Valid() {
			return http.StatusBadRequest, errors.New("请选择静默方式，并设置不同的开始与结束时间")
		}
	}
	qqInput, updateQQ := obj["qq_bot"]
	_, updateChannels := obj["channels"]
	for key, value := range current {
		if _, exists := obj[key]; !exists {
			obj[key] = value
		}
	}
	var qq *notify.QQSettings
	if fields, ok := current["qq_bot"].(map[string]any); ok {
		appID, _ := fields["app_id"].(string)
		targetType, _ := fields["target_type"].(string)
		targetOpenID, _ := fields["target_openid"].(string)
		secret, _ := fields["app_secret"].(string)
		includeSnapshot, _ := fields["include_snapshot"].(bool)
		includeBoxes, _ := fields["include_detection_boxes"].(bool)
		waitForSnapshot, _ := fields["wait_for_snapshot"].(bool)
		qq = &notify.QQSettings{
			AppID: appID, TargetType: targetType, TargetOpenID: targetOpenID, AppSecret: secret,
			IncludeSnapshot: includeSnapshot, IncludeDetectionBoxes: includeBoxes,
			WaitForSnapshot: waitForSnapshot,
		}
	}
	if updateQQ {
		fields, ok := qqInput.(map[string]any)
		if !ok {
			return http.StatusBadRequest, errors.New("qq_bot 必须为 JSON 对象")
		}
		for _, key := range []string{"app_id", "target_type", "target_openid", "app_secret"} {
			if value, exists := fields[key]; exists {
				if _, ok := value.(string); !ok {
					return http.StatusBadRequest, errors.New("QQ 机器人配置字段必须为字符串")
				}
			}
		}
		appID, _ := fields["app_id"].(string)
		targetType, _ := fields["target_type"].(string)
		openID, _ := fields["target_openid"].(string)
		secret, submitted := fields["app_secret"].(string)
		appID = strings.TrimSpace(appID)
		targetType, openID = strings.TrimSpace(targetType), strings.TrimSpace(openID)
		if !submitted && qq != nil && qq.AppID == appID {
			secret = qq.AppSecret
		}
		next := &notify.QQSettings{AppID: appID, TargetType: targetType, TargetOpenID: openID, AppSecret: strings.TrimSpace(secret)}
		if qq != nil && qq.AppID == appID && qq.TargetType == targetType && qq.TargetOpenID == openID {
			next.IncludeSnapshot = qq.IncludeSnapshot
			next.IncludeDetectionBoxes = qq.IncludeDetectionBoxes
			next.WaitForSnapshot = qq.WaitForSnapshot
		}
		for key, flag := range map[string]*bool{
			"include_snapshot": &next.IncludeSnapshot, "include_detection_boxes": &next.IncludeDetectionBoxes,
			"wait_for_snapshot": &next.WaitForSnapshot,
		} {
			if value, exists := fields[key]; exists {
				enabled, valid := value.(bool)
				if !valid {
					return http.StatusBadRequest, errors.New("QQ 抓拍设置必须为布尔值")
				}
				*flag = enabled
			}
		}
		// Older settings clients can turn off snapshots without sending the new flag.
		if _, submitted := fields["wait_for_snapshot"]; !submitted && !next.IncludeSnapshot {
			next.WaitForSnapshot = false
		}
		qq = next
	}
	channels, _ := obj["channels"].([]any)
	enabled := slices.Contains(channels, notify.QQChannel)
	if qq == nil && enabled {
		qq = &notify.QQSettings{}
	}
	if qq != nil && (updateQQ || updateChannels) {
		if err := qq.Validate(enabled); err != nil {
			return http.StatusBadRequest, err
		}
		obj["qq_bot"] = map[string]any{
			"app_id": qq.AppID, "target_type": qq.TargetType, "target_openid": qq.TargetOpenID,
			"app_secret": qq.AppSecret, "include_snapshot": qq.IncludeSnapshot,
			"include_detection_boxes": qq.IncludeDetectionBoxes,
			"wait_for_snapshot":       qq.WaitForSnapshot,
		}
	}
	raw, _ := json.Marshal(obj)
	if err := h.st.PutSetting(ctx, "notifications", string(raw)); err != nil {
		return http.StatusInternalServerError, errors.New("无法保存通知设置")
	}
	return http.StatusOK, nil
}

func (h *Handler) handleTestQQImage(w http.ResponseWriter, r *http.Request) {
	raw, err := h.st.GetSetting(r.Context(), "notifications")
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "无法读取 QQ 通知设置"})
		return
	}
	var settings notify.Settings
	if json.Unmarshal([]byte(raw), &settings) != nil || !slices.Contains(settings.Channels, notify.QQChannel) || settings.QQBot.Validate(true) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请先启用 QQ 官方机器人并保存接收目标"})
		return
	}
	payload, _ := json.Marshal(map[string]string{
		"summary": "【Ding-Butler】QQ 图片投递测试", "qq_image_test_target": settings.QQBot.TargetFingerprint(),
	})
	id := "qq_image_test_" + randHex(8)
	if err := h.st.EnqueueOutbox(r.Context(), store.OutboxItem{
		ID: "ob_" + randHex(8), BusinessEventID: id, Channel: notify.QQChannel,
		PayloadJSON: string(payload), Status: "pending", CreatedAt: time.Now().UnixMilli(),
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "无法将 QQ 测试图片加入通知队列"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func publicNotificationSettings(obj map[string]any) map[string]any {
	for _, key := range webhookSettingKeys {
		address, _ := obj[key].(string)
		delete(obj, key)
		obj[key+"_configured"] = strings.TrimSpace(address) != ""
	}
	if qq, ok := obj["qq_bot"].(map[string]any); ok {
		secret, _ := qq["app_secret"].(string)
		delete(qq, "app_secret")
		qq["app_secret_configured"] = secret != ""
	}
	return obj
}

func (h *Handler) savedQQSettings(ctx context.Context) (*notify.QQSettings, error) {
	raw, err := h.st.GetSetting(ctx, "notifications")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var settings struct {
		QQBot *notify.QQSettings `json:"qq_bot"`
	}
	_ = json.Unmarshal([]byte(raw), &settings)
	return settings.QQBot, nil
}

func (h *Handler) handleBindQQTarget(w http.ResponseWriter, r *http.Request) {
	var input struct {
		AppID      string `json:"app_id"`
		AppSecret  string `json:"app_secret"`
		TargetType string `json:"target_type"`
		Code       string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "QQ 绑定请求格式无效"})
		return
	}
	if !h.qqBindingMu.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "已有正在等待的 QQ 绑定请求"})
		return
	}
	defer h.qqBindingMu.Unlock()

	appID, secret := strings.TrimSpace(input.AppID), strings.TrimSpace(input.AppSecret)
	if secret == "" {
		saved, err := h.savedQQSettings(r.Context())
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "无法读取 QQ 机器人配置"})
			return
		}
		if saved != nil && saved.AppID == appID {
			secret = saved.AppSecret
		}
	}
	cfg := notify.QQSettings{AppID: appID, AppSecret: secret, TargetType: input.TargetType}
	if err := notify.ValidateQQBinding(cfg, input.Code); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	openID, err := notify.FindQQTarget(ctx, cfg, input.Code)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "未收到对应的 QQ 绑定消息，请确认已启用 WebSocket 事件订阅后重试"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"target_openid": openID})
}
