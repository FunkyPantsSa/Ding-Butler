package notify

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

const QQChannel = "qq"
const qqAuthorizationScheme = "QQBot "

type QQSettings struct {
	AppID                 string `json:"app_id"`
	AppSecret             string `json:"app_secret,omitempty"`
	TargetType            string `json:"target_type"`
	TargetOpenID          string `json:"target_openid"`
	IncludeSnapshot       bool   `json:"include_snapshot"`
	IncludeDetectionBoxes bool   `json:"include_detection_boxes"`
	WaitForSnapshot       bool   `json:"wait_for_snapshot"`
}

func (s QQSettings) TargetFingerprint() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s.AppID+"/"+s.TargetType+"/"+s.TargetOpenID)))
}

var (
	qqAppID  = regexp.MustCompile(`^[0-9]{1,32}$`)
	qqOpenID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

func (s QQSettings) Validate(enabled bool) error {
	if s.WaitForSnapshot && !s.IncludeSnapshot {
		return qqError("等待抓拍就绪需要先启用随 QQ 告警发送抓拍")
	}
	if enabled && (s.AppID == "" || s.AppSecret == "" || s.TargetType == "" || s.TargetOpenID == "") {
		return qqError("启用 QQ 机器人需要填写 AppID、AppSecret、接收类型和 OpenID")
	}
	if s.AppID != "" && !qqAppID.MatchString(s.AppID) {
		return qqError("QQ 机器人 AppID 格式无效")
	}
	if s.TargetType != "" && s.TargetType != "group" && s.TargetType != "private" {
		return qqError("QQ 机器人接收类型必须为群聊或私聊")
	}
	if s.TargetOpenID != "" && !qqOpenID.MatchString(s.TargetOpenID) {
		return qqError("QQ 接收目标 OpenID 格式无效")
	}
	return nil
}

type qqError string

func (e qqError) Error() string { return string(e) }

type qqClient struct {
	client  *http.Client
	baseURL string

	tokenMu   sync.Mutex
	appID     string
	appSecret string
	token     string
	refreshAt time.Time
}

var officialQQ = &qqClient{
	baseURL: "https://api.bot.qq.com",
	client: &http.Client{
		Timeout:       8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	},
}

type qqResponse struct {
	Code        int         `json:"code"`
	ErrorCode   int         `json:"err_code"`
	AccessToken string      `json:"access_token"`
	ExpiresIn   json.Number `json:"expires_in"`
	MessageID   string      `json:"id"`
	GatewayURL  string      `json:"url"`
	FileInfo    string      `json:"file_info"`
}

func (r qqResponse) errorCode() int {
	if r.ErrorCode != 0 {
		return r.ErrorCode
	}
	return r.Code
}

func (c *qqClient) request(ctx context.Context, operation, method, path, token string, payload any) (qqResponse, int, error) {
	var result qqResponse
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return result, 0, qqError(operation + "：无法编码请求")
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return result, 0, qqError(operation + "：无法构建请求")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", qqAuthorizationScheme+token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return result, 0, qqError(operation + "：" + store.ConnectionFailureReason(err))
	}
	defer resp.Body.Close()
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result)
	if code := result.errorCode(); code != 0 {
		message := fmt.Sprintf("%s（QQ 错误码 %d）", operation, code)
		switch code {
		case 100016:
			message += "：请检查 AppID 和 AppSecret"
		case 40034105:
			message += "：主动发送无权限，请检查机器人权限和接收方设置"
		case 40054004:
			message += "：请先添加机器人为好友"
		}
		return result, resp.StatusCode, qqError(message)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return result, resp.StatusCode, qqError(fmt.Sprintf("%s（HTTP %d）", operation, resp.StatusCode))
	}
	if decodeErr != nil {
		return result, resp.StatusCode, qqError(operation + "：返回的响应无效")
	}
	return result, resp.StatusCode, nil
}

func (c *qqClient) accessToken(ctx context.Context, cfg QQSettings, rejectedToken string) (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if c.appID == cfg.AppID && c.appSecret == cfg.AppSecret && c.token != rejectedToken && time.Now().Before(c.refreshAt) {
		return c.token, nil
	}
	// Clear a rejected cached token even when the refresh cannot complete.
	if rejectedToken != "" && c.token == rejectedToken {
		c.refreshAt = time.Time{}
	}
	result, _, err := c.request(ctx, "获取 QQ 机器人访问凭证失败", http.MethodPost, "/app/getAppAccessToken", "", map[string]string{
		"appId": cfg.AppID, "clientSecret": cfg.AppSecret,
	})
	if err != nil {
		return "", err
	}
	seconds, err := result.ExpiresIn.Int64()
	if err != nil || seconds <= 0 || result.AccessToken == "" {
		return "", qqError("QQ 开放平台未返回有效的访问凭证")
	}
	validity := time.Duration(min(seconds, 7200)) * time.Second
	c.appID, c.appSecret, c.token = cfg.AppID, cfg.AppSecret, result.AccessToken
	c.refreshAt = time.Now().Add(validity - min(time.Minute, validity/10))
	return result.AccessToken, nil
}

func (c *qqClient) authorizedRequest(ctx context.Context, cfg QQSettings, operation, method, path string, payload any) (qqResponse, error) {
	token, err := c.accessToken(ctx, cfg, "")
	if err != nil {
		return qqResponse{}, err
	}
	reply, status, err := c.request(ctx, operation, method, path, token, payload)
	if status == http.StatusUnauthorized || reply.errorCode() == 11243 {
		token, err = c.accessToken(ctx, cfg, token)
		if err != nil {
			return qqResponse{}, err
		}
		reply, _, err = c.request(ctx, operation, method, path, token, payload)
	}
	return reply, err
}

func (s QQSettings) targetPath() string {
	if s.TargetType == "private" {
		return "/v2/users/" + s.TargetOpenID
	}
	return "/v2/groups/" + s.TargetOpenID
}

type qqMessage struct {
	Type    int      `json:"msg_type"`
	Content string   `json:"content"`
	Media   *qqMedia `json:"media,omitempty"`
}

type qqMedia struct {
	FileInfo string `json:"file_info"`
}

func (c *qqClient) send(ctx context.Context, cfg QQSettings, summary string) error {
	if err := cfg.Validate(true); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	return c.sendMessage(ctx, cfg, qqMessage{Content: "【Ding-Butler 告警】" + summary})
}

func (c *qqClient) sendMessage(ctx context.Context, cfg QQSettings, message qqMessage) error {
	reply, err := c.authorizedRequest(ctx, cfg, "QQ 告警发送失败", http.MethodPost, cfg.targetPath()+"/messages", message)
	if err != nil {
		return err
	}
	if reply.MessageID == "" {
		return qqError("QQ 开放平台未返回消息 ID，无法确认投递")
	}
	return nil
}
