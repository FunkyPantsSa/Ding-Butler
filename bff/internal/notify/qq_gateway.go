package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const qqGroupAndC2CIntent = 1 << 25

var qqBindingCode = regexp.MustCompile(`^[A-F0-9]{12}$`)

func ValidateQQBinding(cfg QQSettings, code string) error {
	if err := cfg.Validate(false); err != nil {
		return err
	}
	if cfg.AppID == "" || cfg.AppSecret == "" || cfg.TargetType == "" || !qqBindingCode.MatchString(code) {
		return qqError("获取 OpenID 需要有效的 AppID、AppSecret、接收类型和绑定码")
	}
	return nil
}

func FindQQTarget(ctx context.Context, cfg QQSettings, code string) (string, error) {
	return officialQQ.findTarget(ctx, cfg, code)
}

func (c *qqClient) findTarget(ctx context.Context, cfg QQSettings, code string) (string, error) {
	token, err := c.accessToken(ctx, cfg, "")
	if err != nil {
		return "", err
	}
	gateway, status, err := c.request(ctx, "获取 QQ WebSocket 网关失败", http.MethodGet, "/gateway", token, nil)
	if status == http.StatusUnauthorized || gateway.errorCode() == 11243 {
		token, err = c.accessToken(ctx, cfg, token)
		if err != nil {
			return "", err
		}
		gateway, _, err = c.request(ctx, "获取 QQ WebSocket 网关失败", http.MethodGet, "/gateway", token, nil)
	}
	if err != nil {
		return "", err
	}
	apiURL, _ := url.Parse(c.baseURL)
	gatewayURL, err := url.Parse(gateway.GatewayURL)
	if err != nil || gatewayURL.Scheme != "wss" || gatewayURL.Host != apiURL.Host || gatewayURL.User != nil {
		return "", qqError("QQ 开放平台未返回有效的 WebSocket 网关地址")
	}
	setupCtx, cancelSetup := context.WithTimeout(ctx, 8*time.Second)
	defer cancelSetup()
	conn, _, err := websocket.Dial(setupCtx, gateway.GatewayURL, &websocket.DialOptions{HTTPClient: c.client})
	if err != nil {
		return "", qqError("无法连接 QQ WebSocket 网关")
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)

	var hello qqGatewayEvent
	var helloData struct {
		HeartbeatInterval int64 `json:"heartbeat_interval"`
	}
	if err := wsjson.Read(setupCtx, conn, &hello); err != nil || hello.Op != 10 ||
		json.Unmarshal(hello.Data, &helloData) != nil || helloData.HeartbeatInterval <= 0 || helloData.HeartbeatInterval > 300000 {
		return "", qqError("QQ WebSocket 网关未返回有效的 Hello 数据")
	}
	if err := wsjson.Write(setupCtx, conn, map[string]any{
		"op": 2,
		"d":  map[string]any{"token": qqAuthorizationScheme + token, "intents": qqGroupAndC2CIntent, "shard": [2]int{0, 1}},
	}); err != nil {
		return "", qqError("无法向 QQ WebSocket 网关发送鉴权请求")
	}
	cancelSetup()

	readCtx, cancelRead := context.WithCancel(ctx)
	defer cancelRead()
	events := make(chan qqGatewayEvent)
	readErrors := make(chan error, 1)
	go func() {
		for {
			var event qqGatewayEvent
			if err := wsjson.Read(readCtx, conn, &event); err != nil {
				readErrors <- err
				return
			}
			select {
			case events <- event:
			case <-readCtx.Done():
				return
			}
		}
	}()

	heartbeat := time.NewTicker(time.Duration(helloData.HeartbeatInterval) * time.Millisecond)
	defer heartbeat.Stop()
	var sequence *int64
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case err := <-readErrors:
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if status := websocket.CloseStatus(err); status > 0 {
				return "", qqError(fmt.Sprintf("QQ WebSocket 网关已断开（%d），请检查事件订阅权限后重试", status))
			}
			return "", qqError("读取 QQ WebSocket 事件失败，请重试")
		case <-heartbeat.C:
			if err := sendQQHeartbeat(ctx, conn, sequence); err != nil {
				return "", err
			}
		case event := <-events:
			if event.Sequence != nil {
				sequence = event.Sequence
			}
			switch event.Op {
			case 0:
				if openID := event.bindingTarget(cfg.TargetType, code); openID != "" {
					return openID, nil
				}
			case 1:
				if err := sendQQHeartbeat(ctx, conn, sequence); err != nil {
					return "", err
				}
			case 7, 9:
				return "", qqError("QQ WebSocket 网关要求重新连接，请检查开发平台的订阅配置后重试")
			}
		}
	}
}

func sendQQHeartbeat(ctx context.Context, conn *websocket.Conn, sequence *int64) error {
	if err := wsjson.Write(ctx, conn, map[string]any{"op": 1, "d": sequence}); err != nil {
		return qqError("无法发送 QQ WebSocket 心跳")
	}
	return nil
}

type qqGatewayEvent struct {
	Op       int             `json:"op"`
	Sequence *int64          `json:"s"`
	Type     string          `json:"t"`
	Data     json.RawMessage `json:"d"`
}

func (e qqGatewayEvent) bindingTarget(targetType, code string) string {
	if (targetType == "private" && e.Type != "C2C_MESSAGE_CREATE") ||
		(targetType == "group" && e.Type != "GROUP_AT_MESSAGE_CREATE") {
		return ""
	}
	var message struct {
		Content string `json:"content"`
		GroupID string `json:"group_openid"`
		Author  struct {
			UserID string `json:"user_openid"`
			Bot    bool   `json:"bot"`
		} `json:"author"`
	}
	if json.Unmarshal(e.Data, &message) != nil || message.Author.Bot || strings.TrimSpace(message.Content) != "绑定告警 "+code {
		return ""
	}
	id := message.GroupID
	if targetType == "private" {
		id = message.Author.UserID
	}
	if !qqOpenID.MatchString(id) {
		return ""
	}
	return id
}
