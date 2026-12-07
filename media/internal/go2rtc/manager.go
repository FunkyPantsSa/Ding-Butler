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
	"github.com/ding-butler/mi-butler/media/internal/observability"
	"gopkg.in/yaml.v3"
)

type StreamSpec struct {
	StreamID        string
	Source          string
	RequestedSource string
	MockMode        bool
	SourceChanged   bool
}

type Manager struct {
	mu                sync.RWMutex
	binPath           string
	onvifBin          string
	apiAddr           string
	rtspAddr          string
	webrtcAddr        string
	webrtcCandidate   string
	configPath        string
	streams           map[string]StreamSpec
	probeSources      map[string]struct{}
	probeSpecs        map[string]StreamSpec
	processGeneration uint64
	xiaomiCreds       map[string]string
	cmd               *exec.Cmd
	onvifCmd          *exec.Cmd
	running           bool
	mockFallback      bool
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
		probeSources: make(map[string]struct{}),
		probeSpecs:   make(map[string]StreamSpec),
		xiaomiCreds:  make(map[string]string),
		mockFallback: mockFallback,
	}
}

func (m *Manager) SetWebRTCCandidate(candidate string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.webrtcCandidate = candidate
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
	if err != nil {
		log.Printf("[go2rtc] credentials configuration failed reason=%s", observability.ErrorKind(err))
	} else {
		log.Printf("[go2rtc] credentials configuration updated configured=%t restart=%t", userID != "" && passToken != "", cmd != nil && cmd.Process != nil)
	}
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
	requestedSource := source
	source = preferTCPForXiaomi(source)
	m.mu.Lock()
	defer m.mu.Unlock()
	isLocalFile := !strings.Contains(source, "://") || strings.HasPrefix(source, "file://")
	mock := strings.HasPrefix(source, "mock://") || !m.HasBinary()
	spec := StreamSpec{
		StreamID:        streamID,
		Source:          source,
		RequestedSource: requestedSource,
		MockMode:        mock && !isLocalFile,
	}
	previous, exists := m.streams[streamID]
	spec.SourceChanged = exists && previous.Source != source
	replaceProducer := spec.SourceChanged && (strings.HasPrefix(previous.Source, "xiaomi://") || strings.HasPrefix(source, "xiaomi://"))
	rollback := func() {
		if exists {
			m.streams[streamID] = previous
		} else {
			delete(m.streams, streamID)
		}
		_ = m.writeConfigLocked()
	}
	m.streams[streamID] = spec
	if err := m.writeConfigLocked(); err != nil {
		rollback()
		log.Printf("[go2rtc] stream update failed stream_id=%q stage=config reason=%s", streamID, observability.ErrorKind(err))
		return spec, err
	}
	// Reload via go2rtc REST API if active
	if m.running && !isLocalFile {
		if replaceProducer {
			// Updating a source in place can leave consumers attached to the old
			// producer. Remove the named source first so the new Xiaomi subtype is
			// guaranteed to start a fresh producer before consumers reconnect.
			if err := m.removeStreamAPI(streamID); err != nil {
				rollback()
				log.Printf("[go2rtc] stream update failed stream_id=%q stage=remove_producer reason=%s", streamID, observability.ErrorKind(err))
				return spec, err
			}
		}
		if err := m.reloadStreamAPI(streamID, source); err != nil {
			if replaceProducer && exists {
				// Restore the previous live source if registering the new one failed.
				_ = m.reloadStreamAPI(streamID, previous.Source)
			}
			rollback()
			log.Printf("[go2rtc] stream update failed stream_id=%q stage=register_producer reason=%s", streamID, observability.ErrorKind(err))
			return spec, err
		}
	}
	if strings.HasPrefix(source, "xiaomi://") && m.onvifBin != "" {
		go m.ensureOnvifBridge(streamID)
	}
	if !exists || spec.SourceChanged || previous.MockMode != spec.MockMode {
		log.Printf("[go2rtc] stream configured stream_id=%q created=%t source_changed=%t mock=%t relay_running=%t", streamID, !exists, spec.SourceChanged, spec.MockMode, m.running)
	}
	return spec, nil
}

func (m *Manager) RegisteredStream(id string) (StreamSpec, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	spec, ok := m.streams[id]
	return spec, ok
}

// Xiaomi MISS/CS2 streams can negotiate UDP or TCP. Prefer TCP for live video
// so packet loss is retransmitted instead of becoming missing HEVC references
// and visibly corrupted decoded frames. Forced TCP connections can time out on
// some chuangmi.camera.029a02 firmware, so retain default negotiation for that
// model. Legacy Xiaomi streams ignore this parameter; an explicit
// transport always remains an intentional override.
func preferTCPForXiaomi(source string) string {
	if !strings.HasPrefix(source, "xiaomi://") {
		return source
	}
	u, err := url.Parse(source)
	if err != nil {
		return source
	}
	query := u.Query()
	if query.Get("transport") != "" || query.Get("model") == "chuangmi.camera.029a02" {
		return source
	}
	query.Set("transport", "tcp")
	u.RawQuery = query.Encode()
	return u.String()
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
	started := time.Now()
	log.Printf("[xiaomi-onvif] bridge starting stream_id=%q", streamID)
	if err := cmd.Run(); err != nil {
		log.Printf("[xiaomi-onvif] bridge exited stream_id=%q elapsed_ms=%d reason=%s", streamID, time.Since(started).Milliseconds(), observability.ErrorKind(err))
	} else {
		log.Printf("[xiaomi-onvif] bridge stopped stream_id=%q elapsed_ms=%d", streamID, time.Since(started).Milliseconds())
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
	err := m.writeConfigLocked()
	log.Printf("[go2rtc] stream removed stream_id=%q reason=%s", safeStreamID(streamID), observability.ErrorKind(err))
	return err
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
		started := time.Now()
		err := m.reloadStreamAPI(streamID, spec.Source)
		log.Printf("[go2rtc] stream reload stream_id=%q elapsed_ms=%d reason=%s", streamID, time.Since(started).Milliseconds(), observability.ErrorKind(err))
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
	if err := m.writeConfig(); err != nil {
		log.Printf("[go2rtc] initial configuration failed reason=%s", observability.ErrorKind(err))
	}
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
	// go2rtc 1.10.0's DELETE stream API rewrites its startup config even for
	// aliases created only with PATCH. Give it a private runtime copy so those
	// requests cannot touch the authoritative config or race its replacement.
	// Sources/credentials stay in a 0600 file, never in process arguments.
	m.mu.Lock()
	runtimeConfig, err := m.createRuntimeConfigLocked()
	if err != nil {
		m.mu.Unlock()
		log.Printf("[go2rtc] private runtime configuration failed reason=%s", observability.ErrorKind(err))
		return
	}
	defer os.Remove(runtimeConfig)
	cmd := exec.CommandContext(ctx, m.binPath, "-c", runtimeConfig)
	m.cmd = cmd
	if err := cmd.Start(); err != nil {
		m.mu.Unlock()
		log.Printf("[go2rtc] subprocess start failed reason=%s", observability.ErrorKind(err))
		return
	}
	m.processGeneration++
	generation := m.processGeneration
	m.running = true
	m.mu.Unlock()

	started := time.Now()
	log.Printf("[go2rtc] subprocess started pid=%d generation=%d", cmd.Process.Pid, generation)
	err = cmd.Wait()
	log.Printf("[go2rtc] subprocess exited pid=%d generation=%d elapsed_ms=%d restart=%t reason=%s", cmd.Process.Pid, generation, time.Since(started).Milliseconds(), ctx.Err() == nil, observability.ErrorKind(err))
	m.mu.Lock()
	m.running = false
	m.mu.Unlock()
}

// createRuntimeConfig is serialized with formal saves; the subprocess can
// modify this disposable copy, while all Manager saves retain m.configPath as
// the authoritative configuration used by the next subprocess generation.
func (m *Manager) createRuntimeConfig() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.createRuntimeConfigLocked()
}

func (m *Manager) createRuntimeConfigLocked() (string, error) {
	raw, err := os.ReadFile(m.configPath)
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp(filepath.Dir(m.configPath), ".go2rtc-runtime-*.yaml")
	if err != nil {
		return "", err
	}
	name := file.Name()
	if err = file.Chmod(0o600); err == nil {
		_, err = file.Write(raw)
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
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
	webrtc := map[string]any{"listen": m.webrtcAddr}
	if m.webrtcCandidate != "" {
		webrtc["candidates"] = []string{m.webrtcCandidate}
	}
	doc := map[string]any{
		"api":    map[string]any{"listen": m.apiAddr},
		"rtsp":   map[string]any{"listen": m.rtspAddr},
		"webrtc": webrtc,
	}
	// go2rtc 1.10.0 cannot insert the first stream into a flow-style empty
	// mapping (`streams: {}`): its PUT handler registers the source but then
	// fails to patch the YAML and returns HTTP 400. An omitted streams section
	// is also empty and lets go2rtc create a valid block mapping on first PUT.
	if len(streamMap) > 0 {
		doc["streams"] = streamMap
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

func (m *Manager) reloadStreamAPI(streamID, source string) error {
	if strings.HasPrefix(source, "mock://") {
		return nil
	}
	apiHost := m.apiAddr
	if strings.HasPrefix(apiHost, ":") {
		apiHost = "127.0.0.1" + apiHost
	}
	q := url.Values{"name": {streamID}, "src": {source}}
	u := fmt.Sprintf("http://%s/api/streams?%s", apiHost, q.Encode())
	req, err := http.NewRequest(http.MethodPut, u, bytes.NewReader(nil))
	if err != nil {
		return fmt.Errorf("could not prepare go2rtc stream update")
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("[go2rtc] stream API failed stream_id=%q operation=update reason=%s", safeStreamID(streamID), observability.ErrorKind(err))
		return fmt.Errorf("go2rtc stream update unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Printf("[go2rtc] stream API rejected stream_id=%q operation=update status=%d", safeStreamID(streamID), resp.StatusCode)
		return fmt.Errorf("go2rtc rejected stream update (HTTP %d)", resp.StatusCode)
	}
	return nil
}

func (m *Manager) removeStreamAPI(streamID string) error {
	apiHost := m.apiAddr
	if strings.HasPrefix(apiHost, ":") {
		apiHost = "127.0.0.1" + apiHost
	}
	q := url.Values{"src": {streamID}}
	u := fmt.Sprintf("http://%s/api/streams?%s", apiHost, q.Encode())
	req, err := http.NewRequest(http.MethodDelete, u, nil)
	if err != nil {
		return fmt.Errorf("could not prepare go2rtc stream removal")
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("[go2rtc] stream API failed stream_id=%q operation=remove reason=%s", safeStreamID(streamID), observability.ErrorKind(err))
		return fmt.Errorf("go2rtc stream removal unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Printf("[go2rtc] stream API rejected stream_id=%q operation=remove status=%d", safeStreamID(streamID), resp.StatusCode)
		return fmt.Errorf("go2rtc rejected stream removal (HTTP %d)", resp.StatusCode)
	}
	return nil
}

func safeStreamID(value string) string {
	if len(value) <= 128 && mediapath.ValidStreamID(value) {
		return value
	}
	return "invalid"
}
