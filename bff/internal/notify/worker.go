package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/store"
)

type Settings struct {
	QuietHours       store.QuietHours `json:"quiet_hours"`
	Channels         []string         `json:"channels"`
	WebhookURL       string           `json:"webhook_url"`
	FeishuWebhook    string           `json:"feishu_webhook"`
	QQBot            QQSettings       `json:"qq_bot"`
	RetainDays       int              `json:"retain_days"`
	EnabledDetectors []string         `json:"enabled_detectors"`
}

const (
	qqSnapshotWaitLimit    = 15 * time.Minute
	qqSnapshotPollInterval = 5 * time.Second
	errQQSnapshotPending   = qqError("等待 QQ 告警抓拍就绪")
)

type Worker struct {
	st                *store.Store
	client            *http.Client
	qq                *qqClient
	snapshots         AlertSnapshots
	fetchFailedAt     time.Time
	consolePublicBase string
}

func (w *Worker) WithSnapshotSource(media mediav1.MediaServiceClient, internalBase string) *Worker {
	w.snapshots = NewAlertSnapshots(w.st, media, internalBase)
	return w
}

func NewWorker(st *store.Store) *Worker {
	return &Worker{
		st:     st,
		client: &http.Client{Timeout: 6 * time.Second},
		qq:     officialQQ,
	}
}

func (w *Worker) Run(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.flushOnce(ctx)
		}
	}
}

func (w *Worker) flushOnce(ctx context.Context) {
	nowMS := time.Now().UnixMilli()
	items, err := w.st.FetchDueOutbox(ctx, nowMS, 20)
	if err != nil {
		if ctx.Err() == nil && w.fetchFailedAt.IsZero() {
			w.fetchFailedAt = time.Now()
			log.Printf("[notify] fetch outbox failed reason=%q", store.ConnectionFailureReason(err))
		}
		return
	}
	if !w.fetchFailedAt.IsZero() {
		log.Printf("[notify] fetch outbox recovered outage_ms=%d", time.Since(w.fetchFailedAt).Milliseconds())
		w.fetchFailedAt = time.Time{}
	}
	if len(items) == 0 {
		return
	}
	cfg := w.loadSettings(ctx)
	for _, it := range items {
		if ctx.Err() != nil || cfg.QuietHours.Active(time.Now()) {
			return
		}
		started := time.Now()
		err := w.deliver(ctx, it, cfg)
		if err == nil {
			log.Printf("[notify] delivery succeeded outbox_id=%q event_id=%q channel=%q attempt=%d recovered=%t elapsed_ms=%d", it.ID, it.BusinessEventID, it.Channel, it.Attempts+1, it.Attempts > 0, time.Since(started).Milliseconds())
			w.st.MarkOutboxSent(ctx, it.ID, it.BusinessEventID)
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errQQSnapshotPending) {
			w.waitForQQSnapshot(ctx, it, time.Now())
			continue
		}
		attempts := it.Attempts + 1
		dead := attempts >= 5
		backoff := time.Duration(1<<attempts) * 5 * time.Second
		retryMS := backoff.Milliseconds()
		if dead {
			retryMS = 0
		}
		reason := deliveryFailureReason(err)
		log.Printf("[notify] delivery failed outbox_id=%q event_id=%q channel=%q attempt=%d terminal=%t retry_ms=%d reason=%q elapsed_ms=%d", it.ID, it.BusinessEventID, it.Channel, attempts, dead, retryMS, reason, time.Since(started).Milliseconds())
		w.st.MarkOutboxRetry(ctx, it.ID, attempts, time.Now().Add(backoff).UnixMilli(), reason, dead)
	}
}

func (w *Worker) waitForQQSnapshot(ctx context.Context, it store.OutboxItem, now time.Time) {
	deadline := time.UnixMilli(it.CreatedAt).Add(qqSnapshotWaitLimit)
	if !now.Before(deadline) {
		const reason = "等待 QQ 告警抓拍超时，可在图片可用后重试"
		log.Printf("[notify] QQ snapshot wait expired outbox_id=%q event_id=%q", it.ID, it.BusinessEventID)
		w.st.MarkOutboxRetry(ctx, it.ID, it.Attempts, 0, reason, true)
		return
	}
	next := min(now.Add(qqSnapshotPollInterval).UnixMilli(), deadline.UnixMilli())
	if it.LastError != errQQSnapshotPending.Error() {
		log.Printf("[notify] QQ snapshot not ready outbox_id=%q event_id=%q", it.ID, it.BusinessEventID)
	}
	w.st.MarkOutboxRetry(ctx, it.ID, it.Attempts, next, errQQSnapshotPending.Error(), false)
}

func (w *Worker) deliver(ctx context.Context, it store.OutboxItem, cfg Settings) error {
	var payload map[string]any
	_ = json.Unmarshal([]byte(it.PayloadJSON), &payload)
	summary, _ := payload["summary"].(string)

	switch it.Channel {
	case "console":
		log.Printf("[notify][console] event=%s summary=%s", it.BusinessEventID, summary)
		return nil
	case "webhook":
		if cfg.WebhookURL == "" {
			return fmt.Errorf("webhook URL is not configured")
		}
		if eventURL := w.eventURL(it.BusinessEventID); eventURL != "" && payload != nil {
			payload["event_url"] = eventURL
		}
		return w.postJSON(ctx, cfg.WebhookURL, payload)
	case "feishu":
		if cfg.FeishuWebhook == "" {
			return fmt.Errorf("feishu webhook is not configured")
		}
		msg := map[string]any{
			"msg_type": "text",
			"content":  map[string]string{"text": fmt.Sprintf("【Ding-Butler 告警】%s", summary)},
		}
		if eventURL := w.eventURL(it.BusinessEventID); eventURL != "" {
			msg = map[string]any{
				"msg_type": "post",
				"content": map[string]any{"post": map[string]any{"zh_cn": map[string]any{
					"content": [][]map[string]string{{
						{"tag": "text", "text": "【Ding-Butler 告警】" + summary + "\n"},
						{"tag": "a", "text": "查看事件", "href": eventURL},
					}},
				}}},
			}
		}
		return w.postJSON(ctx, cfg.FeishuWebhook, msg, true)
	case QQChannel:
		target := cfg.QQBot.TargetFingerprint()
		qqEnabled := slices.Contains(cfg.Channels, QQChannel)
		if testTarget, _ := payload["qq_image_test_target"].(string); testTarget != "" {
			if !qqEnabled || testTarget != target {
				return qqError("QQ 接收目标已变更，请重新发送测试图片")
			}
			img, err := qqTestImage()
			if err != nil {
				return qqError("无法生成 QQ 测试图片")
			}
			return w.qq.sendImage(ctx, cfg.QQBot, summary, img)
		}
		if cfg.QQBot.WaitForSnapshot {
			if !qqEnabled {
				return qqError("QQ 告警渠道已停用")
			}
			caption := "【Ding-Butler 告警】" + summary
			if payload["event_type"] == "test_alert" {
				img, err := qqTestImage()
				if err != nil {
					return qqError("无法生成 QQ 测试图片")
				}
				return w.qq.sendImage(ctx, cfg.QQBot, caption, img)
			}
			snapshotTarget, _ := payload["qq_snapshot_target"].(string)
			if snapshotTarget == "" || snapshotTarget != target {
				return qqError("该告警未绑定到当前 QQ 图片接收目标")
			}
			img := w.readAlertSnapshot(ctx, it.BusinessEventID, cfg.QQBot.IncludeDetectionBoxes)
			if len(img) == 0 {
				return errQQSnapshotPending
			}
			return w.qq.sendImage(ctx, cfg.QQBot, caption, img)
		}
		if qqEnabled && cfg.QQBot.IncludeSnapshot && payload["qq_snapshot_target"] == target {
			if img := w.readAlertSnapshot(ctx, it.BusinessEventID, cfg.QQBot.IncludeDetectionBoxes); len(img) > 0 {
				err := w.qq.sendImage(ctx, cfg.QQBot, "【Ding-Butler 告警】"+summary, img)
				var uploadErr qqImageUploadError
				if !errors.As(err, &uploadErr) || ctx.Err() != nil {
					return err
				}
				log.Printf("[notify] QQ snapshot upload failed; sending text outbox_id=%q reason=%q", it.ID, deliveryFailureReason(err))
			}
		}
		return w.qq.send(ctx, cfg.QQBot, summary)
	default:
		return fmt.Errorf("unsupported notification channel %q", it.Channel)
	}
}

func (w *Worker) postJSON(ctx context.Context, url string, body any, feishu ...bool) error {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return webhookStatusError(resp.StatusCode)
	}
	if len(feishu) > 0 && feishu[0] {
		var result struct {
			Code       *int `json:"code"`
			LegacyCode *int `json:"StatusCode"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
			return fmt.Errorf("invalid feishu response: %w", err)
		}
		code := result.Code
		if code == nil {
			code = result.LegacyCode
		}
		if code == nil || *code != 0 {
			return fmt.Errorf("feishu webhook rejected notification")
		}
	}
	return nil
}

type webhookStatusError int

func (e webhookStatusError) Error() string { return fmt.Sprintf("webhook status %d", int(e)) }

// A transport error can contain the full webhook URL, including its secret.
// Keep only known local failures and HTTP status codes in diagnostic logs.
func deliveryFailureReason(err error) string {
	var httpError webhookStatusError
	if errors.As(err, &httpError) {
		return httpError.Error()
	}
	var qqFailure qqError
	if errors.As(err, &qqFailure) {
		return qqFailure.Error()
	}
	switch err.Error() {
	case "webhook URL is not configured", "feishu webhook is not configured", "feishu webhook rejected notification":
		return err.Error()
	}
	return store.ConnectionFailureReason(err)
}

func (w *Worker) loadSettings(ctx context.Context) Settings {
	raw, err := w.st.GetSetting(ctx, "notifications")
	if err != nil {
		return Settings{Channels: []string{"console"}}
	}
	var s Settings
	_ = json.Unmarshal([]byte(raw), &s)
	return s
}
