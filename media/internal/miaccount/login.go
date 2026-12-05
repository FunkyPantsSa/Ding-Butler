package miaccount

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"
)

const miUA = "Android-7.1.1-1.0.0-ONEPLUS A3010-136-QNSQ/1.0.0 MICloud/1.0"

type LoginState struct {
	Status          string `json:"status"` // ok | need_2fa | need_browser_confirm | error
	Message         string `json:"message,omitempty"`
	MaskedTarget    string `json:"masked_target,omitempty"`
	NotificationURL string `json:"notification_url,omitempty"`
	UserID          string `json:"user_id,omitempty"`
}

type activeLogin struct {
	user     string
	password string
	client   *http.Client
	flag     int
	flagName string
	nurl     string
}

var pendingLogin *activeLogin

func stripMiPrefix(body string) string {
	return strings.TrimPrefix(strings.TrimSpace(body), "&&&START&&&")
}

func md5Upper(s string) string {
	sum := md5.Sum([]byte(s))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func newMiClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{
		Jar:     jar,
		Timeout: 12 * time.Second,
	}
}

func (m *Manager) StartLogin(user, password string, force bool) (LoginState, error) {
	if user == "" || password == "" {
		return LoginState{Status: "error", Message: "账号和密码不能为空"}, nil
	}

	// 1. Try cached passToken silent renewal unless forced
	if !force {
		if cached, err := m.LoadCreds(); err == nil && cached.PassToken != "" {
			client := newMiClient()
			u, _ := url.Parse("https://account.xiaomi.com")
			client.Jar.SetCookies(u, []*http.Cookie{
				{Name: "userId", Value: user},
				{Name: "passToken", Value: cached.PassToken},
			})
			d, err := miServiceLogin(client)
			if err == nil && d.Code == 0 && d.Ssecurity != "" {
				got := make(map[string]string)
				if d.Location != "" {
					got = chaseLocation(client, d.Location)
				}
				svt := cookieVal(client, "https://api.io.mi.com", "serviceToken")
				if svt == "" {
					svt = got["serviceToken"]
				}
				if svt == "" {
					svt = cached.ServiceToken
				}
				pt := d.PassToken
				if pt == "" {
					pt = cached.PassToken
				}
				uid := d.UserID.String()
				if uid == "" {
					uid = user
				}
				if err := m.SaveCreds(Creds{
					UserID:       uid,
					ServiceToken: svt,
					Ssecurity:    d.Ssecurity,
					PassToken:    pt,
				}); err != nil {
					return LoginState{Status: "error", Message: "保存小米登录凭据失败"}, err
				}
				return LoginState{Status: "ok", Message: "passToken 静默续期成功", UserID: uid}, nil
			}
		}
	}

	// 2. Password auth
	client := newMiClient()
	d2, err := miPasswordAuth(client, user, password)
	if err != nil {
		return LoginState{Status: "error", Message: err.Error()}, nil
	}

	if d2.Location != "" {
		return m.finishLoginLocation(client, d2.Location, d2.Ssecurity, d2.PassToken, d2.UserID.String())
	}

	if d2.SecurityStatus == 16 && d2.NotificationURL != "" {
		listURL := strings.Replace(d2.NotificationURL, "/fe/service/identity/authStart", "/identity/list", 1)
		if strings.Contains(listURL, "?") {
			listURL += "&_json=true"
		} else {
			listURL += "?_json=true"
		}
		raw, err := miGet(client, listURL)
		if err != nil {
			return LoginState{Status: "error", Message: err.Error()}, nil
		}
		var d3 struct {
			Flag int `json:"flag"`
		}
		_ = json.Unmarshal([]byte(stripMiPrefix(raw)), &d3)
		flagName := map[int]string{4: "Phone", 8: "Email"}[d3.Flag]
		if flagName == "" {
			return LoginState{
				Status:          "need_browser_confirm",
				Message:         "小米账号需要网页端安全验证，请在浏览器打开链接确认后再试",
				NotificationURL: d2.NotificationURL,
			}, nil
		}
		vURL := fmt.Sprintf("https://account.xiaomi.com/identity/auth/verify%s?_flag=%d&_json=true", flagName, d3.Flag)
		raw4, _ := miGet(client, vURL)
		var d4 struct {
			MaskedPhone string `json:"maskedPhone"`
			MaskedEmail string `json:"maskedEmail"`
		}
		_ = json.Unmarshal([]byte(stripMiPrefix(raw4)), &d4)
		target := d4.MaskedPhone
		if target == "" {
			target = d4.MaskedEmail
		}

		m.mu.Lock()
		pendingLogin = &activeLogin{
			user:     user,
			password: password,
			client:   client,
			flag:     d3.Flag,
			flagName: flagName,
			nurl:     d2.NotificationURL,
		}
		m.mu.Unlock()

		return LoginState{
			Status:          "need_2fa",
			Message:         "需要短信/邮箱二次验证，请点击发送验证码",
			MaskedTarget:    target,
			NotificationURL: d2.NotificationURL,
		}, nil
	}

	return LoginState{
		Status:          "error",
		Message:         fmt.Sprintf("登录未完成 (code=%d, securityStatus=%d, desc=%s)", d2.Code, d2.SecurityStatus, d2.Desc),
		NotificationURL: d2.NotificationURL,
	}, nil
}

func (m *Manager) Send2FACode() (LoginState, error) {
	m.mu.Lock()
	act := pendingLogin
	m.mu.Unlock()
	if act == nil {
		return LoginState{Status: "error", Message: "当前没有待验证的登录会话，请先输入账号密码"}, nil
	}
	sendURL := fmt.Sprintf("https://account.xiaomi.com/identity/auth/send%sTicket", act.flagName)
	form := url.Values{"_json": {"true"}, "icode": {""}, "retry": {"0"}}
	raw, err := miPost(act.client, sendURL, form)
	if err != nil {
		return LoginState{Status: "error", Message: err.Error()}, nil
	}
	var d5 struct {
		Code   int    `json:"code"`
		Reason string `json:"reason"`
		Desc   string `json:"desc"`
	}
	_ = json.Unmarshal([]byte(stripMiPrefix(raw)), &d5)
	if d5.Code != 0 {
		return LoginState{Status: "error", Message: fmt.Sprintf("发送失败 code=%d: %s %s", d5.Code, d5.Reason, d5.Desc)}, nil
	}
	return LoginState{Status: "need_2fa", Message: "验证码已发送，请查收并输入"}, nil
}

func (m *Manager) Verify2FACode(code string) (LoginState, error) {
	m.mu.Lock()
	act := pendingLogin
	m.mu.Unlock()
	if act == nil {
		return LoginState{Status: "error", Message: "当前没有待验证的登录会话"}, nil
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return LoginState{Status: "error", Message: "请输入验证码"}, nil
	}
	verifyURL := fmt.Sprintf(
		"https://account.xiaomi.com/identity/auth/verify%s?_flag=%d&ticket=%s&trust=false&_json=true",
		act.flagName, act.flag, url.QueryEscape(code),
	)
	raw, err := miPost(act.client, verifyURL, url.Values{})
	if err != nil {
		return LoginState{Status: "error", Message: err.Error()}, nil
	}
	var d struct {
		Code     int    `json:"code"`
		Desc     string `json:"desc"`
		Location string `json:"location"`
	}
	_ = json.Unmarshal([]byte(stripMiPrefix(raw)), &d)
	if d.Code != 0 {
		return LoginState{Status: "error", Message: fmt.Sprintf("验证码校验失败 (code=%d): %s", d.Code, d.Desc)}, nil
	}

	d2, err := miPasswordAuth(act.client, act.user, act.password)
	loc := d.Location
	var preSsec, prePT, preUID string
	if err == nil {
		preSsec = d2.Ssecurity
		prePT = d2.PassToken
		preUID = d2.UserID.String()
		if d2.Location != "" {
			loc = d2.Location
		}
	}
	if loc == "" {
		return LoginState{Status: "error", Message: "验证通过但未拿到登录回调 location"}, nil
	}
	res, err := m.finishLoginLocation(act.client, loc, preSsec, prePT, preUID)
	if res.Status == "ok" {
		m.mu.Lock()
		pendingLogin = nil
		m.mu.Unlock()
	}
	return res, err
}

func (m *Manager) finishLoginLocation(client *http.Client, loc, preSsec, prePT, preUID string) (LoginState, error) {
	got := chaseLocation(client, loc)
	svt := cookieVal(client, "https://api.io.mi.com", "serviceToken")
	if svt == "" {
		svt = got["serviceToken"]
	}
	uid := got["userId"]
	if uid == "" {
		uid = preUID
	}
	if uid == "" {
		uid = cookieVal(client, "https://account.xiaomi.com", "userId")
	}
	ssec := got["ssecurity"]
	if ssec == "" {
		ssec = preSsec
	}
	pt := got["passToken"]
	if pt == "" {
		pt = prePT
	}
	if pt == "" {
		pt = cookieVal(client, "https://account.xiaomi.com", "passToken")
	}
	if svt == "" || uid == "" {
		return LoginState{Status: "error", Message: "未能从小米回调中提取 serviceToken / userId"}, nil
	}
	err := m.SaveCreds(Creds{
		UserID:       uid,
		ServiceToken: svt,
		Ssecurity:    ssec,
		PassToken:    pt,
	})
	if err != nil {
		return LoginState{Status: "error", Message: err.Error()}, nil
	}
	// If ssecurity was not present in redirect hops, immediately refresh via passToken to obtain ssecurity
	if ssec == "" && pt != "" {
		_ = m.RefreshWithPassToken()
	}
	return LoginState{Status: "ok", Message: "小米账号登录成功", UserID: uid}, nil
}

// RefreshWithPassToken silently refreshes ssecurity and serviceToken using passToken.
func (m *Manager) RefreshWithPassToken() error {
	cached, err := m.LoadCreds()
	if err != nil || cached.PassToken == "" || cached.UserID == "" {
		return fmt.Errorf("缺少 passToken")
	}
	client := newMiClient()
	u, _ := url.Parse("https://account.xiaomi.com")
	client.Jar.SetCookies(u, []*http.Cookie{
		{Name: "userId", Value: cached.UserID},
		{Name: "passToken", Value: cached.PassToken},
	})
	d, err := miServiceLogin(client)
	if err != nil || d.Code != 0 || d.Ssecurity == "" {
		return fmt.Errorf("passToken 刷新失败")
	}
	got := make(map[string]string)
	if d.Location != "" {
		got = chaseLocation(client, d.Location)
	}
	svt := cookieVal(client, "https://api.io.mi.com", "serviceToken")
	if svt == "" {
		svt = got["serviceToken"]
	}
	if svt == "" {
		svt = cached.ServiceToken
	}
	pt := d.PassToken
	if pt == "" {
		pt = cached.PassToken
	}
	return m.SaveCreds(Creds{
		UserID:       cached.UserID,
		ServiceToken: svt,
		Ssecurity:    d.Ssecurity,
		PassToken:    pt,
	})
}

type miLoginResp struct {
	Code            int         `json:"code"`
	Desc            string      `json:"desc"`
	Sign            string      `json:"_sign"`
	Location        string      `json:"location"`
	SecurityStatus  int         `json:"securityStatus"`
	NotificationURL string      `json:"notificationUrl"`
	Ssecurity       string      `json:"ssecurity"`
	PassToken       string      `json:"passToken"`
	UserID          json.Number `json:"userId"`
}

func miServiceLogin(client *http.Client) (*miLoginResp, error) {
	raw, err := miGet(client, "https://account.xiaomi.com/pass/serviceLogin?sid=xiaomiio&_json=true")
	if err != nil {
		return nil, err
	}
	var out miLoginResp
	if err := json.Unmarshal([]byte(stripMiPrefix(raw)), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func miPasswordAuth(client *http.Client, user, pwd string) (*miLoginResp, error) {
	u, _ := url.Parse("https://account.xiaomi.com")
	client.Jar.SetCookies(u, []*http.Cookie{{Name: "userId", Value: user}})
	d1, err := miServiceLogin(client)
	if err != nil {
		return nil, err
	}
	form := url.Values{
		"sid":   {"xiaomiio"},
		"_json": {"true"},
		"qs":    {"%3Fsid%3Dxiaomiio%26_json%3Dtrue"},
		"_sign": {d1.Sign},
		"user":  {user},
		"hash":  {md5Upper(pwd)},
	}
	raw, err := miPost(client, "https://account.xiaomi.com/pass/serviceLoginAuth2", form)
	if err != nil {
		return nil, err
	}
	var out miLoginResp
	if err := json.Unmarshal([]byte(stripMiPrefix(raw)), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func chaseLocation(client *http.Client, loc string) map[string]string {
	got := make(map[string]string)
	noRedir := &http.Client{
		Jar:     client.Jar,
		Timeout: 10 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	cur := loc
	for hop := 0; hop < 15 && cur != ""; hop++ {
		req, err := http.NewRequest(http.MethodGet, cur, nil)
		if err != nil {
			break
		}
		req.Header.Set("User-Agent", miUA)
		resp, err := noRedir.Do(req)
		if err != nil {
			break
		}
		for _, c := range resp.Cookies() {
			got[c.Name] = c.Value
		}
		bodyBytes, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if nxt := resp.Header.Get("Location"); nxt != "" {
			cur = nxt
			continue
		}
		body := string(bodyBytes)
		if strings.Contains(body, "&&&START&&&") {
			var j map[string]any
			if json.Unmarshal([]byte(stripMiPrefix(body)), &j) == nil {
				if v, ok := j["userId"]; ok {
					got["userId"] = fmt.Sprintf("%v", v)
				}
				if v, ok := j["ssecurity"].(string); ok && v != "" {
					got["ssecurity"] = v
				}
				if v, ok := j["location"].(string); ok && v != "" {
					cur = v
					continue
				}
			}
		}
		parsed, err := url.Parse(cur)
		if err != nil {
			break
		}
		q := parsed.Query()
		nextFound := false
		for _, key := range []string{"skipUrl", "callback", "_redirectUrl"} {
			if val := q.Get(key); val != "" {
				cur = val
				nextFound = true
				break
			}
		}
		if !nextFound {
			break
		}
	}
	return got
}

func cookieVal(client *http.Client, rawURL, name string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	for _, c := range client.Jar.Cookies(u) {
		if c.Name == name && c.Value != "" {
			return c.Value
		}
	}
	return ""
}

func miGet(client *http.Client, rawURL string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", miUA)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

func miPost(client *http.Client, rawURL string, form url.Values) (string, error) {
	req, err := http.NewRequest(http.MethodPost, rawURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", miUA)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}
