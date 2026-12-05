package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/go2rtc"
	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/google/uuid"
)

const (
	probeTotalTimeout   = 4 * time.Minute
	probeStartupTimeout = 8 * time.Second
	probeSampleWindow   = 10 * time.Second
	probeRetention      = 15 * time.Minute
)

type qualityProbeVideo struct {
	Codec           string `json:"codec_name"`
	Profile         string `json:"profile"`
	Width           int    `json:"width"`
	Height          int    `json:"height"`
	PixelFormat     string `json:"pix_fmt"`
	FrameRate       string `json:"avg_frame_rate"`
	DeclaredBitRate *int64 `json:"declared_bit_rate_bps"`
}

type qualityProbeResult struct {
	Subtype               string             `json:"subtype"`
	Status                string             `json:"status"`
	ProbeStatus           string             `json:"probe_status"`
	Video                 *qualityProbeVideo `json:"video"`
	AverageReceiveBitrate *float64           `json:"average_receive_bitrate_bps"`
	MeasurementWindow     *float64           `json:"measurement_window_seconds"`
	AudioTracks           []string           `json:"audio_tracks"`
}

type qualityProbeTask struct {
	ProbeID             string               `json:"probe_id"`
	StreamID            string               `json:"stream_id"`
	State               string               `json:"state"`
	CandidateCount      int                  `json:"candidate_count"`
	CompletedCandidates int                  `json:"completed_candidates"`
	CurrentCandidate    *string              `json:"current_candidate"`
	CreatedAt           time.Time            `json:"created_at"`
	StartedAt           *time.Time           `json:"started_at"`
	FinishedAt          *time.Time           `json:"finished_at"`
	Results             []qualityProbeResult `json:"results"`
	Warnings            []string             `json:"warnings"`
}

type qualityProbeRelay interface {
	FreezeProbeSource(string, string) error
	ReleaseProbeSource(string)
	Diagnostics(context.Context, string) (go2rtc.StreamDiagnostics, error)
	RegisterProbeSource(context.Context, string, string, string, go2rtc.ProbeOptions) error
	RemoveProbeSource(context.Context, string) error
	ProbeRTSPURL(string) string
	ProbeSnapshot(context.Context, string) (go2rtc.ProbeSnapshot, error)
}

type qualityProbeJob struct {
	task   qualityProbeTask
	cancel context.CancelFunc
}

type qualityProbeRegistry struct {
	mu             sync.Mutex
	ctx            context.Context
	rtc            qualityProbeRelay
	ffmpeg         string
	jobs           map[string]*qualityProbeJob
	wg             sync.WaitGroup
	totalTimeout   time.Duration
	startupTimeout time.Duration
	sampleWindow   time.Duration
	retention      time.Duration
	now            func() time.Time
	// Each candidate owns its consumer until this function returns. The
	// registry owns temporary-source deletion on every return path.
	measure func(context.Context, string, string) qualityProbeResult
	tools   func() (string, string)
}

func newQualityProbeRegistry(ctx context.Context, rtc qualityProbeRelay, ffmpeg string) *qualityProbeRegistry {
	p := &qualityProbeRegistry{ctx: ctx, rtc: rtc, ffmpeg: ffmpeg, jobs: make(map[string]*qualityProbeJob),
		totalTimeout: probeTotalTimeout, startupTimeout: probeStartupTimeout, sampleWindow: probeSampleWindow,
		retention: probeRetention, now: time.Now}
	p.measure = p.measureCandidate
	p.tools = func() (string, string) {
		binary := findFFmpeg(p.ffmpeg)
		if binary != "" {
			return binary, ""
		}
		return "", findFFprobe(p.ffmpeg)
	}
	return p
}

func (s *Server) handleQualityProbes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		probeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		StreamID string  `json:"stream_id"`
		Channel  *string `json:"channel"`
		Subdid   *string `json:"subdid"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.Decode(&struct{}{}) != io.EOF || !mediapath.ValidStreamID(body.StreamID) || !validProbeOption(body.Channel) || !validProbeOption(body.Subdid) {
		probeJSONError(w, http.StatusBadRequest, "invalid probe options")
		return
	}
	if s.rtc == nil || s.qualityProbes == nil {
		probeJSONError(w, http.StatusServiceUnavailable, "media relay unavailable")
		return
	}
	d, err := s.rtc.Diagnostics(r.Context(), body.StreamID)
	if errors.Is(err, go2rtc.ErrUnknownStream) {
		probeJSONError(w, http.StatusNotFound, "stream is not registered; enable or reconnect it first")
		return
	}
	if err != nil {
		probeJSONError(w, http.StatusServiceUnavailable, "media relay unavailable")
		return
	}
	if d.SourceType != "xiaomi" {
		probeJSONError(w, http.StatusBadRequest, "probe requires a Xiaomi stream")
		return
	}
	if !d.Running || d.MockMode {
		probeJSONError(w, http.StatusServiceUnavailable, "real media relay is not running")
		return
	}
	task, status := s.qualityProbes.start(body.StreamID, go2rtc.ProbeOptions{Channel: body.Channel, Subdid: body.Subdid})
	if status != http.StatusAccepted {
		message := "probe capacity exhausted; retry after the current task finishes"
		if status == http.StatusConflict {
			message = "this camera already has an active probe"
		}
		if status == http.StatusServiceUnavailable {
			message = "media service is shutting down"
		}
		probeJSONError(w, status, message)
		return
	}
	probeJSON(w, http.StatusAccepted, task)
}

func validProbeOption(value *string) bool {
	if value == nil {
		return true
	}
	if len(*value) > 128 {
		return false
	}
	for _, r := range *value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func (s *Server) handleQualityProbe(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/streams/probes/")
	if !validQualityProbeID(id) || s.qualityProbes == nil {
		probeJSONError(w, http.StatusNotFound, "probe has expired; start a new probe")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodDelete {
		probeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if r.Method == http.MethodDelete {
		state, status := s.qualityProbes.cancel(id)
		if status == http.StatusNotFound {
			probeJSONError(w, status, "probe has expired; start a new probe")
			return
		}
		probeJSON(w, status, map[string]any{"ok": true, "state": state})
		return
	}
	task, ok := s.qualityProbes.get(id)
	if !ok {
		probeJSONError(w, http.StatusNotFound, "probe has expired; start a new probe")
		return
	}
	probeJSON(w, http.StatusOK, task)
}

func validQualityProbeID(id string) bool {
	if !strings.HasPrefix(id, "qp_") || len(id) > 80 || len(id) < 4 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z') && !(c >= 'A' && c <= 'Z') && !(c >= '0' && c <= '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func probeJSONError(w http.ResponseWriter, status int, message string) {
	probeJSON(w, status, map[string]string{"error": message})
}
func probeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func probeActive(state string) bool {
	return state == "queued" || state == "running" || state == "cancelling"
}

func (p *qualityProbeRegistry) pruneLocked() {
	now := p.now()
	for id, job := range p.jobs {
		if job.task.FinishedAt != nil && now.Sub(*job.task.FinishedAt) >= p.retention {
			delete(p.jobs, id)
		}
	}
}

func (p *qualityProbeRegistry) start(streamID string, options go2rtc.ProbeOptions) (qualityProbeTask, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx.Err() != nil {
		return qualityProbeTask{}, http.StatusServiceUnavailable
	}
	p.pruneLocked()
	for _, job := range p.jobs {
		if probeActive(job.task.State) && job.task.StreamID == streamID {
			return qualityProbeTask{}, http.StatusConflict
		}
	}
	for _, job := range p.jobs {
		if probeActive(job.task.State) {
			return qualityProbeTask{}, http.StatusTooManyRequests
		}
	}
	id := "qp_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if err := p.rtc.FreezeProbeSource(streamID, id); err != nil {
		return qualityProbeTask{}, http.StatusServiceUnavailable
	}
	subtypes := go2rtc.ProbeSubtypes()
	results := make([]qualityProbeResult, 0, len(subtypes))
	for _, subtype := range subtypes {
		results = append(results, newProbeResult(subtype, "queued"))
	}
	ctx, cancel := context.WithTimeout(p.ctx, p.totalTimeout)
	job := &qualityProbeJob{task: qualityProbeTask{ProbeID: id, StreamID: streamID, State: "queued", CandidateCount: len(subtypes), CreatedAt: p.now().UTC(), Results: results, Warnings: []string{}}, cancel: cancel}
	p.jobs[id] = job
	p.wg.Add(1)
	go p.run(ctx, job, options)
	return cloneProbeTask(job.task), http.StatusAccepted
}

func cloneProbeTask(task qualityProbeTask) qualityProbeTask {
	task.Results = append([]qualityProbeResult{}, task.Results...)
	for i := range task.Results {
		task.Results[i].AudioTracks = append([]string{}, task.Results[i].AudioTracks...)
	}
	task.Warnings = append([]string{}, task.Warnings...)
	return task
}

func (p *qualityProbeRegistry) get(id string) (qualityProbeTask, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneLocked()
	job, ok := p.jobs[id]
	if !ok {
		return qualityProbeTask{}, false
	}
	return cloneProbeTask(job.task), true
}

func (p *qualityProbeRegistry) cancel(id string) (string, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pruneLocked()
	job, ok := p.jobs[id]
	if !ok {
		return "", http.StatusNotFound
	}
	if !probeActive(job.task.State) {
		return job.task.State, http.StatusOK
	}
	job.task.State = "cancelling"
	job.cancel()
	return "cancelling", http.StatusAccepted
}

func newProbeResult(subtype, status string) qualityProbeResult {
	labels := map[string]string{"queued": "尚未检测", "running": "正在连接并采样", "success": "视频流已实测", "connect_failed": "本次未能验证，可能受设备并发连接限制", "timeout": "本次未能验证，连接或读取超时", "no_video": "未收到有效视频包", "probe_unavailable": "探测工具不可用", "cancelled": "检测已取消", "internal_error": "检测暂不可用，请重试"}
	return qualityProbeResult{Subtype: subtype, Status: status, ProbeStatus: labels[status], AudioTracks: []string{}}
}

func (p *qualityProbeRegistry) warning(job *qualityProbeJob, message string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, old := range job.task.Warnings {
		if old == message {
			return
		}
	}
	job.task.Warnings = append(job.task.Warnings, message)
}

func (p *qualityProbeRegistry) run(ctx context.Context, job *qualityProbeJob, options go2rtc.ProbeOptions) {
	defer p.wg.Done()
	defer job.cancel()
	defer p.rtc.ReleaseProbeSource(job.task.ProbeID)
	// Unexpected failures still publish a terminal state after the candidate's
	// deferred consumer/source cleanup. No command output enters task errors.
	defer func() {
		panicked := recover() != nil
		p.mu.Lock()
		defer p.mu.Unlock()
		now := p.now().UTC()
		job.task.FinishedAt, job.task.CurrentCandidate = &now, nil
		switch {
		case panicked:
			job.task.State = "failed"
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			job.task.State = "failed"
			job.task.Warnings = append(job.task.Warnings, "检测总时限已到，剩余档位未能完成。")
			for i, result := range job.task.Results {
				if result.Status == "queued" || result.Status == "running" || result.Status == "cancelled" {
					job.task.Results[i] = newProbeResult(result.Subtype, "timeout")
				}
			}
		case ctx.Err() != nil || job.task.State == "cancelling":
			job.task.State = "cancelled"
			for i, result := range job.task.Results {
				if result.Status == "queued" || result.Status == "running" {
					job.task.Results[i] = newProbeResult(result.Subtype, "cancelled")
				}
			}
		case job.task.State == "failed":
		default:
			job.task.State = "completed"
		}
		if job.task.State == "failed" {
			for i, result := range job.task.Results {
				if result.Status == "queued" || result.Status == "running" {
					job.task.Results[i] = newProbeResult(result.Subtype, "internal_error")
				}
			}
		}
		time.AfterFunc(p.retention, func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.jobs[job.task.ProbeID] == job {
				delete(p.jobs, job.task.ProbeID)
			}
		})
	}()
	p.mu.Lock()
	now := p.now().UTC()
	job.task.StartedAt = &now
	if job.task.State != "cancelling" {
		job.task.State = "running"
	}
	p.mu.Unlock()
	for i, subtype := range go2rtc.ProbeSubtypes() {
		if ctx.Err() != nil {
			return
		}
		p.mu.Lock()
		job.task.CurrentCandidate = &subtype
		job.task.Results[i] = newProbeResult(subtype, "running")
		p.mu.Unlock()
		result := p.runCandidate(ctx, job, options, subtype, i)
		p.mu.Lock()
		job.task.Results[i] = result
		job.task.CompletedCandidates++
		failed := job.task.State == "failed"
		p.mu.Unlock()
		if result.Status == "probe_unavailable" {
			p.warning(job, "探测工具不可用，未生成设备检测结果。")
			p.mu.Lock()
			job.task.State = "failed"
			for j, old := range job.task.Results {
				if old.Status == "queued" {
					job.task.Results[j] = newProbeResult(old.Subtype, "probe_unavailable")
				}
			}
			p.mu.Unlock()
			return
		}
		if failed {
			return
		}
	}
}

func (p *qualityProbeRegistry) runCandidate(ctx context.Context, job *qualityProbeJob, options go2rtc.ProbeOptions, subtype string, index int) (result qualityProbeResult) {
	name := job.task.ProbeID + "_" + string(rune('a'+index))
	// Registration may succeed remotely even if its HTTP response is lost.
	// Cleanup is therefore installed before the registration request.
	defer func() {
		if !p.cleanupSource(name) {
			p.warning(job, "临时检测流回收失败，请稍后检查媒体服务。")
			p.mu.Lock()
			job.task.State = "failed"
			p.mu.Unlock()
			log.Printf("[quality-probe] cleanup failed probe_id=%s", job.task.ProbeID)
		}
	}()
	if err := p.rtc.RegisterProbeSource(ctx, job.task.StreamID, name, subtype, options); err != nil {
		if ctx.Err() != nil {
			return newProbeResult(subtype, "cancelled")
		}
		return newProbeResult(subtype, "connect_failed")
	}
	result = p.measure(ctx, name, subtype)
	if result.Status == "success" && result.AverageReceiveBitrate == nil {
		p.warning(job, "源流计数发生变化或采样不可用，未提供平均接收速率。")
	}
	return result
}

func (p *qualityProbeRegistry) cleanupSource(name string) bool {
	for attempt := 0; attempt < 3; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := p.rtc.RemoveProbeSource(ctx, name)
		cancel()
		if err == nil {
			return true
		}
	}
	return false
}

// WaitForQualityProbes lets main wait for command termination and runtime alias
// deletion before returning from its shutdown sequence.
func WaitForQualityProbes(ctx context.Context, handler http.Handler) error {
	h, ok := handler.(*qualityProbeHandler)
	if !ok {
		return nil
	}
	done := make(chan struct{})
	go func() { h.probes.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type qualityProbeHandler struct {
	http.Handler
	probes *qualityProbeRegistry
}
