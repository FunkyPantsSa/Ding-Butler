package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func TestNotificationSettingsHideWebhookCredentialsAndMergeChanges(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	ctx := context.Background()
	const path = "/api/settings/notifications"
	const original = "https://example.invalid/webhook?token=fake"
	const feishu = "https://example.invalid/bot/fake-secret"
	const replacement = "https://example.invalid/replacement"
	if err := st.PutSetting(ctx, "notifications", `{"channels":["console","webhook","feishu"],"webhook_url":"`+original+`","feishu_webhook":"`+feishu+`","retain_days":14,"analysis_fps":5,"confidence_threshold":0.6}`); err != nil {
		t.Fatal(err)
	}
	assertHidden := func(public map[string]any, webhookConfigured, feishuConfigured bool) {
		t.Helper()
		if _, exposed := public["webhook_url"]; exposed {
			t.Fatal("public settings exposed Webhook address")
		}
		if _, exposed := public["feishu_webhook"]; exposed {
			t.Fatal("public settings exposed Feishu address")
		}
		if public["webhook_url_configured"] != webhookConfigured || public["feishu_webhook_configured"] != feishuConfigured {
			t.Fatal("public settings returned incorrect credential status")
		}
	}
	assertHidden(confidenceRequest(t, h, http.MethodGet, path, "", http.StatusOK), true, true)
	analysis := confidenceRequest(t, h, http.MethodPatch, path, `{"analysis_fps":8}`, http.StatusOK)["settings"].(map[string]any)
	assertHidden(analysis, true, true)
	updated := confidenceRequest(t, h, http.MethodPatch, path, `{"channels":["console","webhook"],"webhook_url":"`+replacement+`"}`, http.StatusOK)["settings"].(map[string]any)
	assertHidden(updated, true, true)
	if updated["retain_days"] != float64(14) || updated["analysis_fps"] != float64(8) || updated["confidence_threshold"] != 0.6 {
		t.Fatal("notification update changed independent settings")
	}
	confidenceRequest(t, h, http.MethodPatch, path, `{"webhook_url":false}`, http.StatusBadRequest)
	cleared := confidenceRequest(t, h, http.MethodPatch, path, `{"feishu_webhook":""}`, http.StatusOK)["settings"].(map[string]any)
	assertHidden(cleared, true, false)
	raw, err := st.GetSetting(ctx, "notifications")
	var settings map[string]any
	if err != nil || json.Unmarshal([]byte(raw), &settings) != nil || settings["webhook_url"] != replacement || settings["feishu_webhook"] != "" {
		t.Fatal("stored Webhook credentials did not reflect the requested changes")
	}
}

func TestWebhookOutboxHidesLegacyDeliveryError(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	item := store.OutboxItem{
		ID: "ob_legacy", BusinessEventID: "event_legacy", Channel: "webhook", Status: "failed",
		PayloadJSON: "{}", LastError: `Post "https://example.invalid/hook/fake-secret": context deadline exceeded`,
	}
	if err := st.EnqueueOutbox(context.Background(), item); err != nil {
		t.Fatal(err)
	}
	response := confidenceRequest(t, h, http.MethodGet, "/api/outbox", "", http.StatusOK)
	items := response["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["last_error"] != "" {
		t.Fatal("public outbox exposed legacy Webhook error")
	}
}

func TestQQSettingsAndTestNotification(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	const path = "/api/settings/notifications"
	const secret = "test-qq-app-secret"
	const openID = "GROUP_OPENID"
	confidenceRequest(t, h, http.MethodPut, path, `{"channels":["qq"]}`, http.StatusBadRequest)
	confidenceRequest(t, h, http.MethodPost, path+"/qq/bind", `{"app_id":"12345","app_secret":"test-qq-app-secret","target_type":"group","code":"invalid"}`, http.StatusBadRequest)
	input := `{"channels":["qq"],"qq_bot":{"app_id":"12345","target_type":"group","target_openid":"` + openID + `"`
	response := confidenceRequest(t, h, http.MethodPut, path, input+`,"app_secret":"`+secret+`"}}`, http.StatusOK)
	for _, response := range []map[string]any{response["settings"].(map[string]any), confidenceRequest(t, h, http.MethodGet, path, "", http.StatusOK)} {
		qq := response["qq_bot"].(map[string]any)
		if _, exposed := qq["app_secret"]; exposed || qq["app_secret_configured"] != true || qq["target_openid"] != openID {
			t.Fatal("unexpected public QQ settings")
		}
	}
	confidenceRequest(t, h, http.MethodPut, path, input+`,"wait_for_snapshot":true}}`, http.StatusBadRequest)
	confidenceRequest(t, h, http.MethodPut, path, input+`,"include_snapshot":true,"include_detection_boxes":true,"wait_for_snapshot":true}}`, http.StatusOK)
	confidenceRequest(t, h, http.MethodPut, path, input+`}}`, http.StatusOK)
	confidenceRequest(t, h, http.MethodPut, path, input+`,"include_detection_boxes":"true"}}`, http.StatusBadRequest)
	confidenceRequest(t, h, http.MethodPut, path, input+`,"wait_for_snapshot":"true"}}`, http.StatusBadRequest)
	confidenceRequest(t, h, http.MethodPut, path, strings.Replace(input, "12345", "54321", 1)+`}}`, http.StatusBadRequest)
	raw, err := st.GetSetting(context.Background(), "notifications")
	var saved struct {
		QQBot struct {
			AppSecret             string `json:"app_secret"`
			IncludeSnapshot       bool   `json:"include_snapshot"`
			IncludeDetectionBoxes bool   `json:"include_detection_boxes"`
			WaitForSnapshot       bool   `json:"wait_for_snapshot"`
		} `json:"qq_bot"`
	}
	if err != nil || json.Unmarshal([]byte(raw), &saved) != nil || saved.QQBot.AppSecret != secret || !saved.QQBot.IncludeSnapshot || !saved.QQBot.IncludeDetectionBoxes || !saved.QQBot.WaitForSnapshot {
		t.Fatal("existing QQ settings were not preserved")
	}
	response = confidenceRequest(t, h, http.MethodPut, path, input+`,"include_snapshot":false}}`, http.StatusOK)
	if qq := response["settings"].(map[string]any)["qq_bot"].(map[string]any); qq["wait_for_snapshot"] != false {
		t.Fatal("turning off snapshots from an older client must clear the wait setting")
	}
	confidenceRequest(t, h, http.MethodPost, "/api/settings/test-notify", "{}", http.StatusOK)
	items, err := st.ListOutbox(context.Background(), 1)
	if err != nil || len(items) != 1 || items[0].Channel != "qq" || items[0].Status != "pending" || !strings.Contains(items[0].PayloadJSON, "测试告警") {
		t.Fatalf("test notification did not reach the QQ queue: %+v, %v", items, err)
	}
}

func TestQQImageTestQueuesSyntheticMediaForSavedTarget(t *testing.T) {
	h, _, st, _, cleanup := setupTestRouter(t)
	defer cleanup()
	const path = "/api/settings/notifications/qq/test-image"
	confidenceRequest(t, h, http.MethodPost, path, "{}", http.StatusBadRequest)
	if err := st.PutSetting(context.Background(), "notifications", `{"channels":["qq","console"],"qq_bot":{"app_id":"12345","app_secret":"test-qq-app-secret","target_type":"group","target_openid":"GROUP_OPENID"}}`); err != nil {
		t.Fatal(err)
	}
	confidenceRequest(t, h, http.MethodPost, path, "{}", http.StatusOK)
	items, err := st.ListOutbox(context.Background(), 2)
	if err != nil || len(items) != 1 || items[0].Channel != "qq" || items[0].Status != "pending" || !strings.Contains(items[0].PayloadJSON, `"qq_image_test_target"`) || strings.Contains(items[0].PayloadJSON, "GROUP_OPENID") {
		t.Fatalf("unexpected test image delivery: %+v, %v", items, err)
	}
}
