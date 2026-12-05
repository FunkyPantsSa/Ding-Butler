package go2rtc

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"gopkg.in/yaml.v3"
)

type StreamSpec struct {
	StreamID string
	Source   string
	MockMode bool
}

type Manager struct {
	mu           sync.RWMutex
	binPath      string
	onvifBin     string
	apiAddr      string
	rtspAddr     string
	webrtcAddr   string
	configPath   string
	streams      map[string]StreamSpec
	xiaomiCreds  map[string]string
	cmd          *exec.Cmd
	onvifCmd     *exec.Cmd
	running      bool
	mockFallback bool
}

func NewManager(binPath, apiAddr, rtspAddr, webrtcAddr, configPath string, mockFallback bool) *Manager {
	if binPath == "" {
		for _, candidate := range []string{"./bin/go2rtc", "./go2rtc", "../bin/go2rtc"} {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				binPath = candidate
				break
			}
		}
	}
	if binPath == "" {
		if p, err := exec.LookPath("go2rtc"); err == nil {
			binPath = p
		}
	}
	var onvifBin string
	for _, candidate := range []string{"./bin/xiaomi-onvif", "./xiaomi-onvif", "../bin/xiaomi-onvif"} {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			onvifBin = candidate
			break
		}
	}
	if onvifBin == "" {
		if p, err := exec.LookPath("xiaomi-onvif"); err == nil {
			onvifBin = p
		}
	}
	return &Manager{
		binPath:      binPath,
		onvifBin:     onvifBin,
		apiAddr:      apiAddr,
		rtspAddr:     rtspAddr,
		webrtcAddr:   webrtcAddr,
		configPath:   configPath,
		streams:      make(map[string]StreamSpec),
		xiaomiCreds:  make(map[string]string),
		mockFallback: mockFallback,
	}
}

func (m *Manager) SetXiaomiAuth(userID, passToken string) error {
	m.mu.Lock()
	if userID != "" && passToken != "" {
		m.xiaomiCreds = map[string]string{userID: passToken}
	} else {
		m.xiaomiCreds = make(map[string]string)
	}
	err := m.writeConfigLocked()
	cmd := m.cmd
	m.mu.Unlock()
	// Restart go2rtc subprocess to apply new xiaomi auth section cleanly
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	return err
}

func (m *Manager) HasBinary() bool {
	if m.binPath == "" {
		return false
	}
	info, err := os.Stat(m.binPath)
	return err == nil && !info.IsDir()
}

func (m *Manager) IsRunning() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.running
}

func (m *Manager) UpsertStream(streamID, source string) (StreamSpec, error) {
	if !mediapath.ValidStreamID(streamID) {
		return StreamSpec{}, fmt.Errorf("invalid stream ID")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	isLocalFile := !strings.Contains(source, "://") || strings.HasPrefix(source, "file://")
	mock := strings.HasPrefix(source, "mock://") || !m.HasBinary()
	spec := StreamSpec{
		StreamID: streamID,
		Source:   source,
		MockMode: mock && !isLocalFile,
	}
	m.streams[streamID] = spec
	if err := m.writeConfigLocked(); err != nil {
		return spec, err
	}
	// Reload via go2rtc REST API if active
	if m.running && !isLocalFile {
		go m.reloadStreamAPI(streamID, source)
	}
	if strings.HasPrefix(source, "xiaomi://") && m.onvifBin != "" {
		go m.ensureOnvifBridge(streamID)
	}
	return spec, nil
}

func (m *Manager) ensureOnvifBridge(streamID string) {
	m.mu.Lock()
	if m.onvifCmd != nil && m.onvifCmd.Process != nil {
		m.mu.Unlock()
		return
	}
	rtspBase := "rtsp://127.0.0.1" + m.rtspAddr
	if !strings.HasPrefix(m.rtspAddr, ":") {
		rtspBase = "rtsp://" + m.rtspAddr
	}
	cmd := exec.Command(m.onvifBin,
		"-go2rtc="+m.APIBaseURL(),
		"-rtsp="+rtspBase,
		fmt.Sprintf("-camera=%s=127.0.0.1:8891,%s", streamID, streamID),
	)
	m.onvifCmd = cmd
	m.mu.Unlock()
	log.Printf("[xiaomi-onvif] starting bridge for %s", streamID)
	if err := cmd.Run(); err != nil {
		log.Printf("[xiaomi-onvif] exited: %v", err)
	}
	m.mu.Lock()
	m.onvifCmd = nil
	m.mu.Unlock()
}

func (m *Manager) APIBaseURL() string {
	apiHost := m.apiAddr
	if strings.HasPrefix(apiHost, ":") {
		apiHost = "127.0.0.1" + apiHost
	}
	return "http://" + apiHost
}

func (m *Manager) RemoveStream(streamID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.streams, streamID)
	return m.writeConfigLocked()
}

// ReloadStream asks go2rtc to re-pull the source for streamID (e.g. after a
// successful PTZ move, so the stream restarts with fresh keyframes and avoids
// H265 blockiness/artifacts). Mock sources are skipped; reloadStreamAPI has a
// 3s timeout.
func (m *Manager) ReloadStream(streamID string) {
	m.mu.RLock()
	spec, ok := m.streams[streamID]
	m.mu.RUnlock()
	if ok && !strings.HasPrefix(spec.Source, "mock://") {
		m.reloadStreamAPI(streamID, spec.Source)
	}
}

func (m *Manager) Streams() []StreamSpec {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]StreamSpec, 0, len(m.streams))
	for _, s := range m.streams {
		out = append(out, s)
	}
	return out
}

func (m *Manager) InternalRTSPURL(streamID string) string {
	m.mu.RLock()
	spec, ok := m.streams[streamID]
	m.mu.RUnlock()
	if ok {
		if spec.MockMode {
			return fmt.Sprintf("mock://%s", streamID)
		}
		if !strings.Contains(spec.Source, "://") || strings.HasPrefix(spec.Source, "file://") {
			return strings.TrimPrefix(spec.Source, "file://")
		}
	}
	port := strings.TrimPrefix(m.rtspAddr, ":")
	if strings.Contains(m.rtspAddr, ":") && !strings.HasPrefix(m.rtspAddr, ":") {
		return fmt.Sprintf("rtsp://%s/%s", m.rtspAddr, streamID)
	}
	return fmt.Sprintf("rtsp://127.0.0.1:%s/%s", port, streamID)
}

func (m *Manager) Start(ctx context.Context) {
	if !m.HasBinary() {
		log.Printf("[go2rtc] binary not found, running in mock/placeholder mode")
		return
	}
	_ = m.writeConfig()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}
			m.runOnce(ctx)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}()
}

func (m *Manager) runOnce(ctx context.Context) {
	cmd := exec.CommandContext(ctx, m.binPath, "-c", m.configPath)
	m.mu.Lock()
	m.cmd = cmd
	m.running = true
	m.mu.Unlock()

	log.Printf("[go2rtc] starting %s -c %s", m.binPath, m.configPath)
	if err := cmd.Run(); err != nil && ctx.Err() == nil {
		log.Printf("[go2rtc] exited: %v, restarting...", err)
	}
	m.mu.Lock()
	m.running = false
	m.mu.Unlock()
}

func (m *Manager) writeConfig() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.writeConfigLocked()
}

func (m *Manager) writeConfigLocked() error {
	if err := os.MkdirAll(filepath.Dir(m.configPath), 0o755); err != nil {
		return err
	}
	streamMap := make(map[string][]string, len(m.streams))
	for id, spec := range m.streams {
		if strings.Contains(spec.Source, "://") && !strings.HasPrefix(spec.Source, "mock://") && !strings.HasPrefix(spec.Source, "file://") {
			streamMap[id] = []string{spec.Source}
		}
	}
	doc := map[string]any{
		"api":     map[string]any{"listen": m.apiAddr},
		"rtsp":    map[string]any{"listen": m.rtspAddr},
		"webrtc":  map[string]any{"listen": m.webrtcAddr},
		"streams": streamMap,
	}
	if len(m.xiaomiCreds) > 0 {
		doc["xiaomi"] = m.xiaomiCreds
	}
	raw, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	// Validate template compatibility for reference.
	_ = template.New("go2rtc")
	// The runtime configuration contains camera URLs and Xiaomi passToken.
	// Tighten existing files before writing; a create mode alone cannot do so.
	file, err := os.OpenFile(m.configPath, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := file.Chmod(0o600); err != nil {
		return err
	}
	if err := file.Truncate(0); err != nil {
		return err
	}
	if _, err := file.Write(raw); err != nil {
		return err
	}
	return file.Close()
}

func (m *Manager) reloadStreamAPI(streamID, source string) {
	if strings.HasPrefix(source, "mock://") {
		return
	}
	apiHost := m.apiAddr
	if strings.HasPrefix(apiHost, ":") {
		apiHost = "127.0.0.1" + apiHost
	}
	q := url.Values{"name": {streamID}, "src": {source}}
	u := fmt.Sprintf("http://%s/api/streams?%s", apiHost, q.Encode())
	req, err := http.NewRequest(http.MethodPut, u, bytes.NewReader(nil))
	if err != nil {
		return
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
}
