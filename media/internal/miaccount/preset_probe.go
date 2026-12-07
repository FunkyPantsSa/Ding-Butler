package miaccount

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	presetProbePath             = "/miotspec/prop/get"
	presetProbeMaxResponse      = 256 << 10
	presetProbeTimeout          = 8 * time.Second
	presetProbeCandidateWarning = "本次仅查询一个候选属性；未读到预置位不能证明摄像头硬件不支持。"
)

// PresetProbeItem is a position reported by the camera, not a locally saved alias.
type PresetProbeItem struct {
	Token string `json:"token"`
	Name  string `json:"name"`
}

type PresetProbeCapabilities struct {
	List   string `json:"list"`
	Goto   string `json:"goto"`
	Set    string `json:"set"`
	Remove string `json:"remove"`
}

// PresetProbeResult only reports evidence obtained by this read-only probe.
// In particular, listing positions does not verify any movement or write action.
type PresetProbeResult struct {
	StreamID     string                  `json:"stream_id"`
	CheckedAt    time.Time               `json:"checked_at"`
	Source       string                  `json:"source"`
	Status       string                  `json:"status"`
	Reason       string                  `json:"reason"`
	Message      string                  `json:"message"`
	Model        string                  `json:"model"`
	Presets      []PresetProbeItem       `json:"presets"`
	Capabilities PresetProbeCapabilities `json:"capabilities"`
	Warnings     []string                `json:"warnings"`
}

var presetProbeMessages = map[string]string{
	"presets_found":        "已从摄像头接口读到预置位；尚未验证转到、保存或删除能力。",
	"empty_list":           "预置位列表为空；请先在米家保存一个位置后再检查。",
	"property_unsupported": "米家云端返回常看位置服务或属性不存在。该型号可能使用其他接口。",
	"invalid_source":       "当前视频源缺少有效的小米设备信息，无法进行此项检查。",
	"model_unknown":        "当前视频源没有有效的设备型号，无法进行此项检查。",
	"credentials_missing":  "缺少现有米家凭据，请先完成米家登录。",
	"credentials_invalid":  "现有米家凭据不完整或无效，请重新登录后检查。",
	"account_mismatch":     "视频源与现有米家凭据所属账号不一致，未发送查询。",
	"region_unsupported":   "当前米家区域未配置可用的查询端点，未发送查询。",
	"auth_failed":          "米家接口未通过身份验证，请重新登录后检查。",
	"device_offline":       "米家接口报告设备离线，暂时无法验证预置位。",
	"timeout":              "查询超时，暂时无法验证预置位。",
	"cloud_error":          "米家接口暂时无法完成查询，不能据此判断设备不支持。",
	"invalid_response":     "接口响应不符合已知预置位格式，暂时无法确认支持情况。",
	"cancelled":            "本次检查已取消，未确认设备能力。",
}

func newPresetProbeResult(reason string) PresetProbeResult {
	return PresetProbeResult{
		CheckedAt: time.Now().UTC(), Source: "xiaomi_miot", Status: "unknown",
		Reason: reason, Message: presetProbeMessages[reason],
		Presets: []PresetProbeItem{}, Warnings: []string{presetProbeCandidateWarning},
		Capabilities: PresetProbeCapabilities{List: "unknown", Goto: "unknown", Set: "unknown", Remove: "unknown"},
	}
}

func (r *PresetProbeResult) setReason(reason string) {
	r.Reason, r.Message = reason, presetProbeMessages[reason]
}

type presetProbeSource struct{ model, did, userID, baseURL string }

var (
	presetProbeIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	presetProbeModel      = regexp.MustCompile(`^[a-z0-9_-]+(?:\.[a-z0-9_-]+){2,5}$`)
)

// parsePresetProbeSource never derives the cloud hostname from the camera IP.
func parsePresetProbeSource(source string) (presetProbeSource, string) {
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "xiaomi" || u.Opaque != "" || u.User == nil || u.Hostname() == "" ||
		(u.Path != "" && u.Path != "/") || u.Fragment != "" {
		return presetProbeSource{}, "invalid_source"
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q["did"]) != 1 || !presetProbeIdentifier.MatchString(q.Get("did")) ||
		!presetProbeIdentifier.MatchString(u.User.Username()) {
		return presetProbeSource{}, "invalid_source"
	}
	if len(q["model"]) != 1 || !presetProbeModel.MatchString(q.Get("model")) {
		return presetProbeSource{}, "model_unknown"
	}
	region, _ := u.User.Password()
	var base string
	switch region {
	case "", "cn":
		base = "https://api.io.mi.com/app"
	case "de", "i2", "ru", "sg", "us":
		base = "https://" + region + ".api.io.mi.com/app"
	default:
		return presetProbeSource{}, "region_unsupported"
	}
	return presetProbeSource{model: q.Get("model"), did: q.Get("did"), userID: u.User.Username(), baseURL: base}, ""
}

// ProbePresets reads one candidate MIoT property exactly once. It never moves
// the camera, writes a property, opens a video connection, or refreshes tokens.
func (m *Manager) ProbePresets(ctx context.Context, source string) PresetProbeResult {
	return m.probePresets(ctx, source, http.DefaultTransport)
}

func (m *Manager) probePresets(ctx context.Context, source string, transport http.RoundTripper) PresetProbeResult {
	r := newPresetProbeResult("invalid_source")
	src, reason := parsePresetProbeSource(source)
	if reason != "" {
		r.setReason(reason)
		return r
	}
	r.Model = src.model
	creds, reason := m.presetCredentials(ctx, src)
	if reason != "" {
		r.setReason(reason)
		return r
	}
	plaintext, reason := requestMIoTProperties(ctx, src, creds, transport, presetProbePath, []miotProperty{{DID: src.did, SIID: 10, PIID: 1}})
	if reason != "" {
		r.setReason(reason)
		return r
	}
	presets, reason := parsePresetProbeResponse(plaintext, src.did)
	r.setReason(reason)
	switch reason {
	case "presets_found":
		r.Status, r.Capabilities.List, r.Presets = "supported", "supported", presets
	case "empty_list":
		r.Capabilities.List = "supported"
	case "property_unsupported":
		r.Capabilities.List = "unsupported"
	}
	return r
}

func (m *Manager) presetCredentials(ctx context.Context, src presetProbeSource) (*Creds, string) {
	if ctx.Err() != nil {
		return nil, presetProbeRequestError(ctx.Err())
	}
	if m == nil || m.store == nil {
		return nil, "credentials_missing"
	}
	creds, err := m.LoadCreds()
	if err != nil || creds == nil {
		return nil, "credentials_missing"
	}
	security, err := base64.StdEncoding.DecodeString(creds.Ssecurity)
	if err != nil || len(security) == 0 || !presetProbeCookieValue(creds.UserID) || !presetProbeCookieValue(creds.ServiceToken) {
		return nil, "credentials_invalid"
	}
	if creds.UserID != src.userID {
		return nil, "account_mismatch"
	}
	return creds, ""
}

type miotProperty struct {
	DID   string          `json:"did"`
	SIID  int             `json:"siid"`
	PIID  int             `json:"piid"`
	Code  *int            `json:"code,omitempty"`
	Value json.RawMessage `json:"value,omitempty"`
}

func requestMIoTProperties(ctx context.Context, src presetProbeSource, creds *Creds, transport http.RoundTripper, path string, properties []miotProperty) ([]byte, string) {
	data, err := json.Marshal(struct {
		Params []miotProperty `json:"params"`
	}{Params: properties})
	if err != nil {
		return nil, "invalid_response"
	}
	return requestXiaomiCloud(ctx, src, creds, transport, path, data)
}

func requestXiaomiCloud(ctx context.Context, src presetProbeSource, creds *Creds, transport http.RoundTripper, path string, data []byte) ([]byte, string) {
	nonce := genNonce()
	signedNonce, err := SignedNonce(creds.Ssecurity, nonce)
	if err != nil {
		return nil, "credentials_invalid"
	}
	key, _ := base64.StdEncoding.DecodeString(signedNonce)
	hash := EncSignature(http.MethodPost, path, signedNonce, []string{"data=" + string(data)})
	encryptedData, _ := RC4Drop1024(key, data)
	encryptedHash, _ := RC4Drop1024(key, []byte(hash))
	form := url.Values{
		"data":       {base64.StdEncoding.EncodeToString(encryptedData)},
		"rc4_hash__": {base64.StdEncoding.EncodeToString(encryptedHash)},
		"_nonce":     {nonce},
	}
	form.Set("signature", EncSignature(http.MethodPost, path, signedNonce,
		[]string{"data=" + form.Get("data"), "rc4_hash__=" + form.Get("rc4_hash__")}))
	if path == subdeviceListPath {
		form.Set("ssecurity", creds.Ssecurity)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, src.baseURL+path, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, "invalid_source"
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if path == subdeviceListPath {
		req.Header.Set("User-Agent", "Android-7.1.1-1.0.0-ONEPLUS A3010-136-QNSQ/1.0.0 MICloud/1.0")
	}
	req.AddCookie(&http.Cookie{Name: "userId", Value: creds.UserID})
	req.AddCookie(&http.Cookie{Name: "serviceToken", Value: creds.ServiceToken})
	client := &http.Client{
		Transport: transport, Timeout: presetProbeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, presetProbeRequestError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, "auth_failed"
		}
		return nil, "cloud_error"
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, presetProbeMaxResponse+1))
	if err != nil {
		return nil, presetProbeRequestError(err)
	}
	if len(body) > presetProbeMaxResponse {
		return nil, "invalid_response"
	}
	ciphertext, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(body)))
	if err != nil {
		return nil, "invalid_response"
	}
	plaintext, _ := RC4Drop1024(key, ciphertext)
	return plaintext, ""
}

func presetProbeCookieValue(value string) bool {
	if value == "" || len(value) > 4096 {
		return false
	}
	for _, c := range []byte(value) {
		if c <= ' ' || c >= 127 || c == ';' || c == ',' || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

func presetProbeRequestError(err error) string {
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	var timeout interface{ Timeout() bool }
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return "timeout"
	}
	return "cloud_error"
}

// These MIoT protocol errors describe only this candidate property. No protocol
// error is treated as proof that the camera hardware lacks preset support.
func presetProbeCodeReason(code int) string {
	switch code {
	case -704040002, -704040003, -704030003:
		return "property_unsupported"
	case -704042011:
		return "device_offline"
	case 401, 403:
		return "auth_failed"
	default:
		return "cloud_error"
	}
}

func parsePresetProbeResponse(raw []byte, did string) ([]PresetProbeItem, string) {
	var envelope struct {
		Code   *int            `json:"code"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Code == nil {
		return nil, "invalid_response"
	}
	if *envelope.Code != 0 {
		return nil, presetProbeCodeReason(*envelope.Code)
	}
	var items []struct {
		DID   string          `json:"did"`
		SIID  *int            `json:"siid"`
		PIID  *int            `json:"piid"`
		Code  *int            `json:"code"`
		Value json.RawMessage `json:"value"`
	}
	if json.Unmarshal(envelope.Result, &items) != nil || len(items) != 1 || items[0].DID != did ||
		items[0].SIID == nil || *items[0].SIID != 10 || items[0].PIID == nil || *items[0].PIID != 1 || items[0].Code == nil {
		return nil, "invalid_response"
	}
	if *items[0].Code != 0 {
		return nil, presetProbeCodeReason(*items[0].Code)
	}
	return parsePresetProbeList(items[0].Value)
}

func parsePresetProbeList(raw json.RawMessage) ([]PresetProbeItem, string) {
	var encoded string
	if json.Unmarshal(raw, &encoded) != nil || !strings.HasPrefix(strings.TrimSpace(encoded), "[") {
		return nil, "invalid_response"
	}
	var positions []struct {
		Index    *int            `json:"idx"`
		Location *int            `json:"location"`
		Name     json.RawMessage `json:"name"`
	}
	if json.Unmarshal([]byte(encoded), &positions) != nil || len(positions) > 65 {
		return nil, "invalid_response"
	}
	presets := make([]PresetProbeItem, 0, len(positions))
	seen := make(map[int]bool, len(positions))
	for _, position := range positions {
		id := position.Location
		if id == nil {
			id = position.Index
		}
		if id == nil || *id < 0 || *id > 64 || seen[*id] {
			return nil, "invalid_response"
		}
		var name string
		if len(position.Name) > 0 && (position.Name[0] != '"' || json.Unmarshal(position.Name, &name) != nil) {
			return nil, "invalid_response"
		}
		if !utf8.ValidString(name) || strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			return nil, "invalid_response"
		}
		if decoded, err := base64.StdEncoding.DecodeString(name); err == nil && len(decoded) > 0 && utf8.Valid(decoded) &&
			strings.IndexFunc(string(decoded), func(r rune) bool { return !unicode.IsPrint(r) }) < 0 {
			name = string(decoded)
		}
		name = strings.TrimSpace(name)
		if utf8.RuneCountInString(name) > 128 {
			return nil, "invalid_response"
		}
		if name == "" {
			name = "未命名位置 #" + strconv.Itoa(*id)
		}
		seen[*id] = true
		presets = append(presets, PresetProbeItem{Token: strconv.Itoa(*id), Name: name})
	}
	if len(presets) == 0 {
		return presets, "empty_list"
	}
	return presets, "presets_found"
}
