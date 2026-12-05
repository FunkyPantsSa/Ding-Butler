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
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

type Settings struct {
	Channels         []string `json:"channels"`
	WebhookURL       string   `json:"webhook_url"`
	FeishuWebhook    string   `json:"feishu_webhook"`
	RetainDays       int      `json:"retain_days"`
	EnabledDetectors []string `json:"enabled_detectors"`
}

type Worker struct {
	st            *store.Store
	client        *http.Client
	fetchFailedAt time.Time
}

func NewWorker(st *store.Store) *Worker {
	return &Worker{
		st:     st,
		client: &http.Client{Timeout: 6 * time.Second},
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
		started := time.Now()
		err := w.deliver(ctx, it, cfg)
		if err == nil {
			log.Printf("[notify] delivery succeeded outbox_id=%q event_id=%q channel=%q attempt=%d recovered=%t elapsed_ms=%d", it.ID, it.BusinessEventID, it.Channel, it.Attempts+1, it.Attempts > 0, time.Since(started).Milliseconds())
			w.st.MarkOutboxSent(ctx, it.ID, it.BusinessEventID)
			continue
		}
		attempts := it.Attempts + 1
		dead := attempts >= 5
		backoff := time.Duration(1<<attempts) * 5 * time.Second
		retryMS := backoff.Milliseconds()
		if dead {
			retryMS = 0
		}
		log.Printf("[notify] delivery failed outbox_id=%q event_id=%q channel=%q attempt=%d terminal=%t retry_ms=%d reason=%q elapsed_ms=%d", it.ID, it.BusinessEventID, it.Channel, attempts, dead, retryMS, deliveryFailureReason(err), time.Since(started).Milliseconds())
		w.st.MarkOutboxRetry(ctx, it.ID, attempts, time.Now().Add(backoff).UnixMilli(), err.Error(), dead)
	}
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
		return w.postJSON(ctx, cfg.WebhookURL, payload)
	case "feishu":
		if cfg.FeishuWebhook == "" {
			return fmt.Errorf("feishu webhook is not configured")
		}
		msg := map[string]any{
			"msg_type": "text",
			"content":  map[string]string{"text": fmt.Sprintf("【Ding-Butler 告警】%s", summary)},
		}
		return w.postJSON(ctx, cfg.FeishuWebhook, msg, true)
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
