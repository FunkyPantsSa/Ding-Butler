package httpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
)

// Probes only read a single Xiaomi cloud property. They never use the PTZ
// command path, its mock fallback, or the recorder/analyzer lifecycle.
type presetProbeLimiter struct {
	mu      sync.Mutex
	active  map[string]bool
	lastRun map[string]time.Time
}

func (p *presetProbeLimiter) acquire(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active == nil {
		p.active = make(map[string]bool)
		p.lastRun = make(map[string]time.Time)
	}
	if p.active[id] || len(p.active) >= 2 || time.Since(p.lastRun[id]) < 5*time.Second {
		return false
	}
	p.active[id] = true
	p.lastRun[id] = time.Now()
	return true
}

func (p *presetProbeLimiter) release(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.active, id)
	// Retain only a short cooldown; removed cameras must not grow this map.
	for key, last := range p.lastRun {
		if !p.active[key] && time.Since(last) >= 5*time.Second {
			delete(p.lastRun, key)
		}
	}
}

func (s *Server) handlePresetProbe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	fail := func(status int, message string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		fail(http.StatusMethodNotAllowed, "请使用 POST 发起只读检测")
		return
	}
	var body struct {
		StreamID   string `json:"stream_id"`
		SourceHash string `json:"source_hash"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || !mediapath.ValidStreamID(body.StreamID) || len(body.SourceHash) != 64 || decoder.Decode(&struct{}{}) != io.EOF {
		fail(http.StatusBadRequest, "检测参数无效，仅接受已接入的摄像头 ID")
		return
	}
	if s.rtc == nil || s.mi == nil {
		fail(http.StatusServiceUnavailable, "媒体或米家账号服务暂不可用")
		return
	}
	var source string
	for _, spec := range s.rtc.Streams() {
		if spec.StreamID == body.StreamID {
			if spec.MockMode {
				fail(http.StatusConflict, "当前为演示流，无法验证真实设备预置位")
				return
			}
			source = spec.RequestedSource
			if source == "" {
				source = spec.Source
			}
			break
		}
	}
	if source == "" {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"code":  "stream_not_registered",
			"error": "摄像头尚未在媒体服务登记，请先启用或重连",
		})
		return
	}
	hash := sha256.Sum256([]byte(source))
	if body.SourceHash != hex.EncodeToString(hash[:]) {
		fail(http.StatusConflict, "摄像头接入配置尚未同步，请重新连接后检测")
		return
	}
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "xiaomi" || u.Host == "" {
		fail(http.StatusBadRequest, "当前只读检测适用于已接入的米家摄像头")
		return
	}
	if !s.presetProbes.acquire(body.StreamID) {
		w.Header().Set("Retry-After", "5")
		fail(http.StatusTooManyRequests, "已有检测正在进行或刚刚完成，请稍后重试")
		return
	}
	defer s.presetProbes.release(body.StreamID)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	result := s.mi.ProbePresets(ctx, source)
	unchanged := false
	for _, spec := range s.rtc.Streams() {
		if spec.StreamID == body.StreamID && (spec.RequestedSource == source || spec.RequestedSource == "" && spec.Source == source) && !spec.MockMode {
			unchanged = true
			break
		}
	}
	if !unchanged {
		fail(http.StatusConflict, "检测期间摄像头配置已改变，请刷新后重新检测")
		return
	}
	result.StreamID = body.StreamID
	_ = json.NewEncoder(w).Encode(result)
}
