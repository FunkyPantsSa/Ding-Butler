package miaccount

import (
	"crypto/rand"
	"crypto/rc4"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Creds stores Xiaomi cloud credentials. Never logged or exposed outside media.
type Creds struct {
	UserID       string `json:"userId"`
	ServiceToken string `json:"serviceToken"`
	Ssecurity    string `json:"ssecurity"`
	PassToken    string `json:"passToken"`
	UpdatedAt    int64  `json:"updated_at"`
}

// Manager is a singleton manager for Xiaomi credentials and stream session key refresh.
type Manager struct {
	mu       sync.Mutex
	store    credentialStore
	cached   *Creds
	keyCache map[string]cachedKey
}

type credentialStore interface {
	Load() (*Creds, error)
	Save(Creds) error
	Clear() error
}

// fileCredentialStore is retained for legacy import and file-based callers.
// The media service uses the encrypted database store.
type fileCredentialStore struct{ path string }

type cachedKey struct {
	url       string
	expiresAt time.Time
}

func NewManager(credsPath string) *Manager {
	return &Manager{
		store:    &fileCredentialStore{path: credsPath},
		keyCache: make(map[string]cachedKey),
	}
}

func (m *Manager) LoadCreds() (*Creds, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cached != nil {
		c := *m.cached
		return &c, nil
	}
	c, err := m.store.Load()
	if err != nil {
		return nil, err
	}
	m.cached = c
	copy := *c
	return &copy, nil
}

func (s *fileCredentialStore) Load() (*Creds, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return nil, err
	}
	var c Creds
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// SaveCreds persists credentials before updating the in-memory cache.
func (m *Manager) SaveCreds(c Creds) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c.UpdatedAt = time.Now().UnixMilli()
	if err := m.store.Save(c); err != nil {
		return err
	}
	m.cached = &c
	m.keyCache = make(map[string]cachedKey)
	return nil
}

func (s *fileCredentialStore) Save(c Creds) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.path, raw, 0o600); err != nil {
		return err
	}
	return os.Chmod(s.path, 0o600)
}

func (m *Manager) ClearCreds() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.store.Clear(); err != nil {
		return err
	}
	m.cached = nil
	m.keyCache = make(map[string]cachedKey)
	return nil
}

func (s *fileCredentialStore) Clear() error {
	if err := os.Remove(s.path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Close releases the database connection owned by a database-backed manager.
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if closer, ok := m.store.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

// ResolveStreamURL returns a cached or refreshed RTSP/miss source URL for mi_device_id.
// When Xiaomi credentials are absent, it safely returns fallbackURL (mock/direct RTSP).
func (m *Manager) ResolveStreamURL(deviceID, fallbackURL string) (string, bool) {
	if deviceID == "" {
		return fallbackURL, false
	}
	m.mu.Lock()
	if ck, ok := m.keyCache[deviceID]; ok && time.Now().Before(ck.expiresAt) && (fallbackURL == "" || ck.url == fallbackURL) {
		m.mu.Unlock()
		return ck.url, false
	}
	m.mu.Unlock()

	if _, err := m.LoadCreds(); err != nil {
		// Placeholder / mock mode when Mi credentials are not configured yet.
		if fallbackURL != "" {
			return fallbackURL, true
		}
		return fmt.Sprintf("mock://mi-camera/%s", deviceID), true
	}

	// Credentials exist; if fallbackURL is provided (e.g. via go2rtc miss), use it and cache TTL.
	resolved := fallbackURL
	if resolved == "" {
		resolved = fmt.Sprintf("miss://%s", deviceID)
	}
	m.mu.Lock()
	m.keyCache[deviceID] = cachedKey{url: resolved, expiresAt: time.Now().Add(5 * time.Minute)}
	m.mu.Unlock()
	return resolved, false
}

// RC4Drop1024 implements Xiaomi cloud's RC4-drop1024 cipher for future direct API calls.
func RC4Drop1024(key, data []byte) ([]byte, error) {
	c, err := rc4.NewCipher(key)
	if err != nil {
		return nil, err
	}
	drop := make([]byte, 1024)
	c.XORKeyStream(drop, drop)
	out := make([]byte, len(data))
	c.XORKeyStream(out, data)
	return out, nil
}

// SignedNonce computes Xiaomi API signed_nonce = base64(sha256(ssecurity + nonce)).
func SignedNonce(ssecurityB64, nonceB64 string) (string, error) {
	sec, err := base64.StdEncoding.DecodeString(ssecurityB64)
	if err != nil {
		return "", err
	}
	nc, err := base64.StdEncoding.DecodeString(nonceB64)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write(sec)
	h.Write(nc)
	return base64.StdEncoding.EncodeToString(h.Sum(nil)), nil
}

// EncSignature computes Xiaomi API SHA1 signature.
func EncSignature(method, uriPath, signedNonce string, orderedParams []string) string {
	parts := append([]string{method, uriPath}, orderedParams...)
	parts = append(parts, signedNonce)
	joined := ""
	for i, p := range parts {
		if i > 0 {
			joined += "&"
		}
		joined += p
	}
	sum := sha1.Sum([]byte(joined))
	return base64.StdEncoding.EncodeToString(sum[:])
}

type MiDevice struct {
	Name     string `json:"name"`
	Model    string `json:"model"`
	DID      string `json:"did"`
	LocalIP  string `json:"localip"`
	IsOnline bool   `json:"isOnline"`
}

// ListDevices queries Xiaomi Cloud /home/device_list using stored credentials.
func (m *Manager) ListDevices(server string) ([]MiDevice, error) {
	c, err := m.LoadCreds()
	if err != nil {
		return nil, fmt.Errorf("未配置米家凭据: %w", err)
	}
	if c.Ssecurity == "" && c.PassToken != "" {
		if err := m.RefreshWithPassToken(); err == nil {
			c, _ = m.LoadCreds()
		}
	}
	if c.Ssecurity == "" {
		return nil, fmt.Errorf("米家凭据缺少 ssecurity，请重新登录小米账号")
	}
	if server == "" {
		server = "cn"
	}
	prefix := ""
	if server != "cn" {
		prefix = server + "."
	}
	apiURL := fmt.Sprintf("https://%sapi.io.mi.com/app/home/device_list", prefix)
	nonce := genNonce()
	sn, err := SignedNonce(c.Ssecurity, nonce)
	if err != nil {
		return nil, err
	}
	snBytes, err := base64.StdEncoding.DecodeString(sn)
	if err != nil {
		return nil, err
	}
	dataVal := `{"getVirtualModel":true,"getHuamiDevices":1,"get_split_device":false,"support_smart_home":true}`
	rc4Hash := EncSignature("POST", "/home/device_list", sn, []string{"data=" + dataVal})
	encData, _ := RC4Drop1024(snBytes, []byte(dataVal))
	encHash, _ := RC4Drop1024(snBytes, []byte(rc4Hash))
	dataB64 := base64.StdEncoding.EncodeToString(encData)
	hashB64 := base64.StdEncoding.EncodeToString(encHash)
	sig := EncSignature("POST", "/home/device_list", sn, []string{"data=" + dataB64, "rc4_hash__=" + hashB64})

	form := url.Values{}
	form.Set("data", dataB64)
	form.Set("rc4_hash__", hashB64)
	form.Set("signature", sig)
	form.Set("ssecurity", c.Ssecurity)
	form.Set("_nonce", nonce)

	req, err := http.NewRequest(http.MethodPost, apiURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Android-7.1.1-1.0.0-ONEPLUS A3010-136-QNSQ/1.0.0 MICloud/1.0")
	req.AddCookie(&http.Cookie{Name: "userId", Value: c.UserID})
	req.AddCookie(&http.Cookie{Name: "serviceToken", Value: c.ServiceToken})

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	rawEnc, _ := io.ReadAll(resp.Body)
	cipherBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(rawEnc)))
	if err != nil {
		return nil, fmt.Errorf("xiaomi api status %d", resp.StatusCode)
	}
	plain, err := RC4Drop1024(snBytes, cipherBytes)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Code   int `json:"code"`
		Result struct {
			List []MiDevice `json:"list"`
		} `json:"result"`
	}
	if err := json.Unmarshal(plain, &parsed); err != nil {
		return nil, err
	}
	return parsed.Result.List, nil
}

func genNonce() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b[:8])
	part2 := uint32(time.Now().UnixMilli() / 60000)
	binary.BigEndian.PutUint32(b[8:12], part2)
	return base64.StdEncoding.EncodeToString(b)
}
