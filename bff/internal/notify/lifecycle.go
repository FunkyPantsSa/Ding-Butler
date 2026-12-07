package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

type LifecycleEvent string

const (
	LifecycleStarted LifecycleEvent = "started"
	LifecycleStopped LifecycleEvent = "stopped"
	LifecycleUpdated LifecycleEvent = "updated"
)

var errQQGroupUnavailable = qqError("QQ 群通知未启用或群聊配置不完整")

// SendLifecycle sends an operational message independently of the alert queue,
// including when the queue worker has already stopped during shutdown.
func SendLifecycle(ctx context.Context, readSetting func(context.Context, string) (string, error), event LifecycleEvent, release string) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	err := officialQQ.sendLifecycle(ctx, readSetting, event, release)
	switch {
	case err == nil:
		log.Printf("[notify] QQ lifecycle delivered event=%q provider_acknowledged=true", event)
	case errors.Is(err, errQQGroupUnavailable):
		log.Printf("[notify] QQ lifecycle skipped event=%q reason=%q", event, err)
	default:
		log.Printf("[notify] QQ lifecycle failed event=%q reason=%q", event, deliveryFailureReason(err))
	}
	return err
}

func (c *qqClient) sendLifecycle(ctx context.Context, readSetting func(context.Context, string) (string, error), event LifecycleEvent, release string) error {
	var message string
	switch event {
	case LifecycleStarted:
		message = "服务已启动。"
	case LifecycleStopped:
		message = "服务已正常下线。"
	case LifecycleUpdated:
		message = "服务更新成功，已通过健康检查。版本：" + release
	default:
		return qqError("未知的服务状态通知类型")
	}

	raw, err := readSetting(ctx, "notifications")
	if errors.Is(err, sql.ErrNoRows) {
		return errQQGroupUnavailable
	}
	if err != nil {
		return qqError("读取 QQ 通知设置失败：" + store.ConnectionFailureReason(err))
	}
	var settings Settings
	if json.Unmarshal([]byte(raw), &settings) != nil {
		return qqError("已保存的 QQ 通知设置格式无效")
	}
	if !slices.Contains(settings.Channels, QQChannel) || settings.QQBot.TargetType != "group" || settings.QQBot.Validate(true) != nil {
		return errQQGroupUnavailable
	}
	return c.sendMessage(ctx, settings.QQBot, qqMessage{Content: "【Ding-Butler 运维】" + message})
}
