package recorder

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/ding-butler/mi-butler/media/internal/observability"
	"github.com/ding-butler/mi-butler/media/internal/storage"
	"github.com/google/uuid"
)

type Segment struct {
	SegmentID   string
	StreamID    string
	Path        string
	StartPTS    int64
	EndPTS      int64
	StartWallMS int64
	EndWallMS   int64
	Codec       string
}

// ErrClipRecordingUnavailable means the requested historical footage cannot be
// completed by waiting for the active recorder. Retrying cannot fill that gap.
var ErrClipRecordingUnavailable = errors.New("requested event recording is unavailable")

type streamRecording struct {
	cancel   context.CancelFunc
	ctx      context.Context
	done     chan struct{}
	rtspURL  string
	mockMode bool
}

type Recorder struct {
	db            *sql.DB
	dbDriver      string
	recordDir     string
	snapshotDir   string
	clipDir       string
	segmentSec    int
	retainMinutes int
	mockFallback  bool
	hasFFmpeg     bool
	requireAVC    bool
	ffmpegBin     string
	h264Encoder   string
	go2rtcAPI     string
	go2rtcEnabled bool

	mu                      sync.Mutex
	streamState             map[string]streamRecording
	activeRecordingSessions map[string]struct{}
	rtspURLs                map[string]string
	panFn                   func(string) (float64, float64)
	analyzerHTTPBase        string
	analyzerServiceToken    string
	closed                  bool
	workers                 sync.WaitGroup
	closeOnce               sync.Once
	closeErr                error
	shutdownCtx             context.Context
	shutdownCancel          context.CancelFunc

	stor              storage.Storage
	archiveRetainDays int
	archiveMu         sync.Mutex
	archiveWake       chan struct{}
	compactionMu      sync.Mutex

	segmentFilesMu           sync.RWMutex
	recordingCleanupMu       sync.Mutex
	recordingCleanupPlans    map[string]recordingCleanupPlan
	recordingCleanupInFlight int
	recordingCleanupOwner    string
	recordingCleanupJobID    string
	recordingCleanupCancel   bool
}

func (r *Recorder) SetAnalyzerHTTPBase(base string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.analyzerHTTPBase = strings.TrimRight(base, "/")
}

func (r *Recorder) SetAnalyzerServiceToken(token string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.analyzerServiceToken = strings.TrimSpace(token)
}

// SetGo2RTC configures relay access for live frames and MP4 recording fallback.
func (r *Recorder) SetGo2RTC(base string, enabled bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.go2rtcAPI = strings.TrimRight(base, "/")
	r.go2rtcEnabled = enabled
}

// SetStorage configures the media storage backend (local disk or S3). Called
// once at startup; writes are also mirrored to local disk regardless.
func (r *Recorder) SetStorage(s storage.Storage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stor = s
}

// Storage returns the configured media storage backend (may be nil).
func (r *Recorder) Storage() storage.Storage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stor
}

// putToStorage best-effort mirrors data to the configured storage backend.
// Local disk writes are always the fallback, so failures here are logged, not fatal.
func (r *Recorder) putToStorage(relPath string, data []byte) {
	st := r.Storage()
	if st == nil || len(data) == 0 {
		return
	}
	if err := st.Put(relPath, data); err != nil {
		log.Printf("[recorder] storage mirror failed reason=%s", observability.ErrorKind(err))
	}
}

// A locally saved snapshot is usable even if the S3 mirror is slow. Leave time
// for the caller to receive and attach its path before the RPC deadline.
func (r *Recorder) mirrorSnapshot(ctx context.Context, path string, data []byte) {
	s3, ok := r.Storage().(*storage.S3Storage)
	if !ok {
		r.putToStorage(path, data)
		return
	}
	deadline := time.Now().Add(time.Second)
	if callerDeadline, ok := ctx.Deadline(); ok && callerDeadline.Add(-500*time.Millisecond).Before(deadline) {
		deadline = callerDeadline.Add(-500 * time.Millisecond)
	}
	uploadCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := s3.PutContext(uploadCtx, path, data); err != nil {
		log.Printf("[recorder] snapshot mirror failed reason=%s", observability.ErrorKind(err))
	}
}

func (r *Recorder) FetchAnalyzerSnapshot(ctx context.Context, streamID string) ([]byte, bool) {
	resp, ok := r.fetchAnalyzerSnapshot(ctx, "/snapshot/", streamID)
	if !ok {
		return nil, false
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || !validJPEG(b, false) {
		return nil, false
	}
	return b, true
}

// FetchRelaySnapshot reads a real keyframe from the relay when analysis is off
// or the analyzer has yet to produce a frame.
func (r *Recorder) FetchRelaySnapshot(ctx context.Context, streamID string) ([]byte, bool) {
	r.mu.Lock()
	base, enabled, source := r.go2rtcAPI, r.go2rtcEnabled, r.rtspURLs[streamID]
	r.mu.Unlock()
	if !enabled || base == "" || !(strings.HasPrefix(source, "rtsp://") || strings.HasPrefix(source, "rtsps://")) {
		return nil, false
	}
	query := url.Values{"src": {streamID}, "cache": {"1s"}, "timeout": {"3s"}}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/frame.jpeg?"+query.Encode(), nil)
	if err != nil {
		return nil, false
	}
	client := &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return nil, false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, false
	}
	const maxSnapshotBytes = 8 << 20
	frame, err := io.ReadAll(io.LimitReader(response.Body, maxSnapshotBytes+1))
	if err != nil || len(frame) > maxSnapshotBytes || !validJPEG(frame, false) {
		return nil, false
	}
	return frame, true
}

func (r *Recorder) fetchAnalyzerSnapshot(ctx context.Context, route, streamID string) (*http.Response, bool) {
	r.mu.Lock()
	base := r.analyzerHTTPBase
	token := r.analyzerServiceToken
	r.mu.Unlock()
	if base == "" || token == "" {
		return nil, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+route+url.PathEscape(streamID), nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	// A redirect must not carry the internal token to another HTTP endpoint.
	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, false
	}
	return resp, true
}

// validJPEG checks the JPEG header on frequently served live frames and fully
// decodes the image before a one-off snapshot is archived. The latter avoids
// storing truncated or malformed frames as successful camera captures.
func validJPEG(data []byte, decodePixels bool) bool {
	if len(data) < 100 || data[0] != 0xff || data[1] != 0xd8 {
		return false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || int64(cfg.Width)*int64(cfg.Height) > 64*1024*1024 {
		return false
	}
	if !decodePixels {
		return true
	}
	_, err = jpeg.Decode(bytes.NewReader(data))
	return err == nil
}

// DatabaseOptions selects the shared business/segment index database.
type DatabaseOptions struct {
	Driver      string
	Path        string
	DatabaseURL string
}

func New(dbPath, recordDir, snapshotDir, clipDir string, segmentSec, retainMinutes int, mockFallback bool, ffmpegPath string) (*Recorder, error) {
	return NewWithDatabase(DatabaseOptions{Driver: "sqlite", Path: dbPath}, recordDir, snapshotDir, clipDir, segmentSec, retainMinutes, mockFallback, ffmpegPath)
}

func NewWithDatabase(opts DatabaseOptions, recordDir, snapshotDir, clipDir string, segmentSec, retainMinutes int, mockFallback bool, ffmpegPath string) (*Recorder, error) {
	for _, d := range []string{recordDir, snapshotDir, clipDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	db, driver, err := openDatabase(opts)
	if err != nil {
		return nil, err
	}

	// Resolve ffmpeg binary: explicit path first, then PATH lookup.
	bin := strings.TrimSpace(ffmpegPath)
	if bin != "" {
		if info, statErr := os.Stat(bin); statErr != nil || info.IsDir() {
			bin = ""
		}
	}
	if bin == "" {
		if p, lookErr := exec.LookPath("ffmpeg"); lookErr == nil {
			bin = p
		}
	}
	// Prefer macOS VideoToolbox hardware H.264 encoding (cheap, low CPU);
	// fall back to libx264 software encoding when unavailable.
	h264Encoder := "libx264"
	if bin != "" {
		if out, encErr := exec.Command(bin, "-hide_banner", "-encoders").Output(); encErr == nil {
			if strings.Contains(string(out), "h264_videotoolbox") {
				h264Encoder = "h264_videotoolbox"
			}
		}
	}
	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	r := &Recorder{
		db:                      db,
		dbDriver:                driver,
		recordDir:               recordDir,
		snapshotDir:             snapshotDir,
		clipDir:                 clipDir,
		segmentSec:              maxInt(segmentSec, 5),
		retainMinutes:           maxInt(retainMinutes, 10),
		mockFallback:            mockFallback,
		ffmpegBin:               bin,
		requireAVC:              strings.EqualFold(os.Getenv("MEDIA_RECORD_REQUIRE_H264"), "true"),
		h264Encoder:             h264Encoder,
		hasFFmpeg:               bin != "",
		streamState:             make(map[string]streamRecording),
		activeRecordingSessions: make(map[string]struct{}),
		rtspURLs:                make(map[string]string),
		shutdownCtx:             shutdownCtx,
		shutdownCancel:          shutdownCancel,
		archiveRetainDays:       7,
		archiveWake:             make(chan struct{}, 1),
	}
	if err := r.initRecordingCleanupJobs(); err != nil {
		shutdownCancel()
		_ = db.Close()
		return nil, fmt.Errorf("recording cleanup job initialization failed: %w", err)
	}
	return r, nil
}

func (r *Recorder) SetPositionFunc(fn func(string) (float64, float64)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.panFn = fn
}

func (r *Recorder) Close() error {
	r.closeOnce.Do(func() {
		r.mu.Lock()
		r.closed = true
		r.shutdownCancel()
		for _, stream := range r.streamState {
			stream.cancel()
		}
		r.mu.Unlock()
		// Workers may need mu to finish. Never wait while holding it, and
		// never close the database while a canceled writer is still exiting.
		r.workers.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		now := time.Now().UnixMilli()
		_, cleanupErr := r.db.ExecContext(ctx, r.bind(`UPDATE recording_cleanup_jobs SET state='interrupted', updated_at=?, finished_at=?, lease_until=0, error=? WHERE owner=? AND `+recordingCleanupActiveSQL), now, now, recordingCleanupInterrupted, r.recordingCleanupOwner)
		cancel()
		r.closeErr = errors.Join(cleanupErr, r.db.Close())
	})
	return r.closeErr
}

func (r *Recorder) HasFFmpeg() bool {
	return r.hasFFmpeg
}

// Count file-producing API operations with recording/cleanup workers so Close
// can cancel ongoing HTTP/ffmpeg work and wait until all file writes finish.
func (r *Recorder) beginOperation(parent context.Context) (context.Context, func(), error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, nil, fmt.Errorf("recorder is closed")
	}
	r.workers.Add(1)
	r.mu.Unlock()
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(r.shutdownCtx, cancel)
	return ctx, func() {
		stop()
		cancel()
		r.workers.Done()
	}, nil
}

func (r *Recorder) position(streamID string) (float64, float64) {
	r.mu.Lock()
	fn := r.panFn
	r.mu.Unlock()
	if fn != nil {
		return fn(streamID)
	}
	return 0, 0
}

func (r *Recorder) EnsureStream(parent context.Context, streamID, rtspURL string, mockMode bool) {
	if !mediapath.ValidStreamID(streamID) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.rtspURLs[streamID] = rtspURL
	var previousDone chan struct{}
	if current, exists := r.streamState[streamID]; exists {
		if current.rtspURL == rtspURL && current.mockMode == mockMode && (current.ctx == nil || current.ctx.Err() == nil) {
			select {
			case <-current.done:
			default:
				return
			}
		}
		current.cancel()
		previousDone = current.done
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	r.streamState[streamID] = streamRecording{cancel: cancel, ctx: ctx, done: done, rtspURL: rtspURL, mockMode: mockMode}
	r.workers.Add(1)
	go func() {
		defer r.workers.Done()
		defer close(done)
		// Preserve the full chain even when this generation was canceled.
		// Otherwise a third generation could pass an already-canceled second
		// generation and write while the first generation is still stopping.
		if previousDone != nil {
			<-previousDone
		}
		if ctx.Err() == nil {
			r.runStreamLoop(ctx, streamID, rtspURL, mockMode)
		}
	}()
}

func (r *Recorder) StopStream(streamID string) {
	r.mu.Lock()
	current, ok := r.streamState[streamID]
	if ok {
		current.cancel()
	}
	r.mu.Unlock()
	if current.done != nil {
		<-current.done
	}
	r.mu.Lock()
	// A concurrent EnsureStream may already have installed a replacement.
	if latest, exists := r.streamState[streamID]; ok && exists && latest.done == current.done {
		delete(r.streamState, streamID)
		delete(r.rtspURLs, streamID)
	}
	r.mu.Unlock()
}

func (r *Recorder) ActiveStreamIDs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]string, 0, len(r.streamState))
	for id, stream := range r.streamState {
		if stream.ctx == nil || stream.ctx.Err() == nil {
			select {
			case <-stream.done:
			default:
				ids = append(ids, id)
			}
		}
	}
	sort.Strings(ids)
	return ids
}

func (r *Recorder) StartRetentionCleaner(ctx context.Context) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.workers.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.workers.Done()
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		schedule := time.NewTicker(retentionSchedulePoll)
		defer schedule.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-r.shutdownCtx.Done():
				return
			case <-schedule.C:
				r.runScheduledRetention(ctx)
			case <-ticker.C:
				r.recordingCleanupMu.Lock()
				r.expireRecordingCleanupPlansLocked(time.Now())
				r.recordingCleanupMu.Unlock()
				r.cleanOldSegments()
			}
		}
	}()
}

func (r *Recorder) cleanOldSegments() {
	started := time.Now()
	ctx, cancel := context.WithTimeout(r.shutdownCtx, 45*time.Second)
	defer cancel()
	policy, err := r.RetentionPolicy(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("[recorder] retention policy read failed reason=%s", observability.ErrorKind(err))
		}
		return
	}
	if policy.Enabled {
		return
	}
	minutes, err := r.recordingCacheMinutes(ctx, r.db)
	if err != nil {
		log.Printf("[recorder] recording cache policy read failed reason=%s", observability.ErrorKind(err))
		return
	}
	cutoff := cacheCutoff(time.Now(), minutes)
	if _, remote := r.Storage().(storage.RecordingStorage); remote {
		if err := r.evictArchivedRecordingCache(ctx, cutoff); err != nil && ctx.Err() == nil {
			log.Printf("[recorder] recording cache cleanup failed reason=%s", observability.ErrorKind(err))
		}
		r.mu.Lock()
		days := r.archiveRetainDays
		r.mu.Unlock()
		cutoff = time.Now().Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
	}
	result, err := r.cleanupRecordingBatch(ctx, "", cutoff, nil)
	if err != nil && ctx.Err() == nil {
		log.Printf("[recorder] retention cleanup failed elapsed_ms=%d reason=%s", time.Since(started).Milliseconds(), observability.ErrorKind(err))
	} else if result.DeletedCount > 0 || result.FailedCount > 0 {
		log.Printf("[recorder] retention cleanup deleted=%d failed=%d skipped=%d freed_bytes=%d elapsed_ms=%d", result.DeletedCount, result.FailedCount, result.SkippedCount, result.FreedBytes, time.Since(started).Milliseconds())
	}
}

func (r *Recorder) dataRoot() string {
	return filepath.Dir(r.recordDir)
}

// HasLocalMedia checks the same confined tree used by the signed file handler.
func (r *Recorder) HasLocalMedia(path string) bool {
	if !mediapath.Valid(path) {
		return false
	}
	root, err := os.OpenRoot(r.dataRoot())
	if err != nil {
		return false
	}
	defer root.Close()
	info, err := root.Stat(filepath.FromSlash(path))
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func (r *Recorder) runStreamLoop(ctx context.Context, streamID, rtspURL string, mockMode bool) {
	if ctx.Err() != nil {
		return
	}
	streamDir := filepath.Join(r.recordDir, streamID)
	if err := os.MkdirAll(streamDir, 0o755); err != nil {
		log.Printf("[recorder] stream directory unavailable stream_id=%q reason=%s", streamID, observability.ErrorKind(err))
	}
	started := time.Now()
	defer func() {
		log.Printf("[recorder] stream stopped stream_id=%q elapsed_ms=%d reason=%s", streamID, time.Since(started).Milliseconds(), observability.ErrorKind(ctx.Err()))
	}()
	if r.hasFFmpeg && !mockMode && rtspURL != "" && !strings.HasPrefix(rtspURL, "mock://") {
		log.Printf("[recorder] stream started stream_id=%q mode=ffmpeg encoder=%s segment_sec=%d", streamID, r.h264Encoder, r.segmentSec)
		r.runFFmpegSegmenter(ctx, streamID, rtspURL, streamDir)
		return
	}
	r.mu.Lock()
	go2rtcEnabled, go2rtcAPI := r.go2rtcEnabled, r.go2rtcAPI
	r.mu.Unlock()
	if go2rtcEnabled && go2rtcAPI != "" && !mockMode && rtspURL != "" && !strings.HasPrefix(rtspURL, "mock://") {
		log.Printf("[recorder] stream started stream_id=%q mode=go2rtc_mp4 segment_sec=%d", streamID, r.segmentSec)
		r.runGo2RTCMp4Loop(ctx, streamID, streamDir, go2rtcAPI)
		return
	}
	// Synthetic segment heartbeat in mock/placeholder mode
	log.Printf("[recorder] stream started stream_id=%q mode=synthetic segment_sec=%d", streamID, r.segmentSec)
	ticker := time.NewTicker(time.Duration(r.segmentSec) * time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		r.writeSyntheticSegment(streamID, streamDir)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *Recorder) runFFmpegSegmenter(ctx context.Context, streamID, rtspURL, streamDir string) {
	attempt := 0
	tryCopy := true
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		attempt++
		started := time.Now()
		tracks := r.probeRecordingTracks(ctx, rtspURL)
		if !tryCopy {
			tracks.video = ""
		}
		copyVideo := tracks.video == "h264" || tracks.video == "hevc"
		closed, err := r.recordFFmpegSegments(ctx, streamID, rtspURL, streamDir, tracks)
		if ctx.Err() == nil {
			// Retry the native codec on a new connection after one fallback run.
			tryCopy = true
			if copyVideo && (closed == 0 || errors.Is(err, errRecordingStalled)) {
				tryCopy = false
				log.Printf("[recorder] copy recording stalled stream_id=%q next_mode=transcode", streamID)
			}
			if err != nil {
				log.Printf("[recorder] ffmpeg segmenter failed stream_id=%q attempt=%d elapsed_ms=%d retry_in_sec=3 reason=%s", streamID, attempt, time.Since(started).Milliseconds(), observability.ErrorKind(err))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func (r *Recorder) recordFFmpegSegments(ctx context.Context, streamID, rtspURL, streamDir string, tracks recordingTracks) (int, error) {
	startedAt := time.Now()
	sessionID := uuid.NewString()
	pattern := filepath.Join(streamDir, "seg_"+sessionID+"_%06d.mp4")
	manifestDir := filepath.Join(r.recordDir, recordingManifestDir, streamID)
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		return 0, err
	}
	codec := "h264"
	if tracks.video == "hevc" {
		codec = "hevc"
	}
	manifest := newRecordingManifest(manifestDir, sessionID, startedAt, codec)
	sessionKey := streamID + "/" + sessionID
	r.mu.Lock()
	r.activeRecordingSessions[sessionKey] = struct{}{}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.activeRecordingSessions, sessionKey)
		r.mu.Unlock()
	}()
	// Transcode H.265 camera feeds to H.264 so every browser can play the
	// segments; prefer VideoToolbox hardware encoding on macOS.
	args := []string{"-loglevel", "error"}
	if strings.HasPrefix(rtspURL, "rtsp://") || strings.HasPrefix(rtspURL, "rtsps://") {
		args = append(args, "-rtsp_transport", "tcp")
	}
	args = append(args, "-i", rtspURL, "-map", "0:v:0", "-map", "0:a:0?")
	copyVideo := tracks.video == "h264" || tracks.video == "hevc"
	if tracks.video == "hevc" {
		args = append(args, "-c:v", "copy", "-tag:v", "hvc1")
	} else if copyVideo {
		args = append(args, "-c:v", "copy", "-tag:v", "avc1")
	} else {
		args = append(args, r.h264EncodingArgs()...)
		args = append(args, "-pix_fmt", "yuv420p", "-force_key_frames", "expr:gte(t,n_forced*2)")
	}
	if tracks.aac {
		args = append(args, "-c:a", "copy")
	} else {
		args = append(args, "-c:a", "aac", "-ac", "1", "-b:a", "96k")
	}
	args = append(args,
		"-f", "segment",
		"-segment_time", fmt.Sprintf("%d", r.segmentSec),
		"-reset_timestamps", "1",
		"-segment_format_options", "movflags=+faststart",
		"-segment_list", manifest.path, "-segment_list_type", "csv",
		pattern,
	)
	captureCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(captureCtx, r.ffmpegBin, args...)
	// Ask the muxer to close and publish its final partial segment on stop.
	// A stalled camera still has a bounded shutdown before forced termination.
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 4 * time.Second
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	encoder := r.h264Encoder
	if copyVideo {
		encoder = "copy-" + tracks.video
	}
	log.Printf("[recorder] ffmpeg started stream_id=%q pid=%d encoder=%s", streamID, cmd.Process.Pid, encoder)
	return r.watchRecordingManifest(ctx, cancel, cmd, streamID, manifest)
}

func (r *Recorder) h264EncodingArgs() []string {
	if r.h264Encoder == "h264_videotoolbox" {
		return []string{"-c:v", "h264_videotoolbox", "-b:v", "3M"}
	}
	return []string{"-c:v", "libx264", "-preset", "veryfast", "-crf", "23"}
}

func (r *Recorder) indexFFmpegSegment(ctx context.Context, streamID, streamDir string, startedAt time.Time, entry []string, codec string) error {
	start, err := strconv.ParseFloat(entry[1], 64)
	end, endErr := strconv.ParseFloat(entry[2], 64)
	if err != nil || endErr != nil || math.IsNaN(start) || math.IsNaN(end) || start < 0 || end <= start ||
		end*1000 >= float64(math.MaxInt64-startedAt.UnixMilli()) {
		return errInvalidRecordingEntry
	}
	// The controlled output pattern may appear as a basename or full path.
	filename := filepath.Base(entry[0])
	absPath := filepath.Join(streamDir, filename)
	info, err := os.Lstat(absPath)
	if errors.Is(err, os.ErrNotExist) {
		return errInvalidRecordingEntry
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return errInvalidRecordingEntry
	}
	relPath, err := filepath.Rel(r.dataRoot(), absPath)
	if err != nil {
		return err
	}
	startMS := startedAt.UnixMilli() + int64(start*1000)
	endMS := startedAt.UnixMilli() + int64(end*1000)
	result, err := r.db.ExecContext(ctx, r.bind(`INSERT INTO segments
        (segment_id, stream_id, path, start_pts, end_pts, start_wall_ms, end_wall_ms, codec, created_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`),
		streamID+"_"+filename, streamID, filepath.ToSlash(relPath), startMS, endMS, startMS, endMS, codec, time.Now().UnixMilli())
	if err == nil {
		if count, _ := result.RowsAffected(); count > 0 {
			r.wakeRecordingArchiver()
		}
	}
	return err
}

// go2rtc's MP4 endpoint records the NEXT N seconds; it is not a historical
// buffer. Start the next request immediately so a ticker never adds a whole
// segment of idle time before recording or after a slow request.
func (r *Recorder) runGo2RTCMp4Loop(ctx context.Context, streamID, streamDir, go2rtcAPI string) {
	client := &http.Client{Timeout: time.Duration(r.segmentSec)*time.Second + 5*time.Second}
	for {
		if ctx.Err() != nil {
			return
		}
		u := fmt.Sprintf("%s/api/stream.mp4?src=%s&duration=%d", go2rtcAPI, url.QueryEscape(streamID), r.segmentSec)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("[recorder] go2rtc recording failed stream_id=%q stage=request reason=%s", streamID, observability.ErrorKind(err))
			if !waitRecordingRetry(ctx) {
				return
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			log.Printf("[recorder] go2rtc recording failed stream_id=%q stage=response status=%d", streamID, resp.StatusCode)
			_ = resp.Body.Close()
			if !waitRecordingRetry(ctx) {
				return
			}
			continue
		}
		startMS := time.Now().UnixMilli()
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || len(data) < 1000 {
			if ctx.Err() != nil {
				return
			}
			log.Printf("[recorder] go2rtc recording failed stream_id=%q stage=body bytes=%d reason=%s", streamID, len(data), observability.ErrorKind(err))
			if !waitRecordingRetry(ctx) {
				return
			}
			continue
		}
		now := time.Now()
		ms := now.UnixMilli()
		fileName := fmt.Sprintf("seg_%d_%s.mp4", ms, uuid.NewString())
		absPath := filepath.Join(streamDir, fileName)
		if err := os.WriteFile(absPath, data, 0o644); err != nil {
			log.Printf("[recorder] go2rtc recording failed stream_id=%q stage=write reason=%s", streamID, observability.ErrorKind(err))
			continue
		}
		segID := streamID + "_" + fileName
		relPath, err := filepath.Rel(r.dataRoot(), absPath)
		if err != nil {
			log.Printf("[recorder] go2rtc recording failed stream_id=%q stage=path reason=%s", streamID, observability.ErrorKind(err))
			continue
		}
		relPath = filepath.ToSlash(relPath)
		_, indexErr := r.exec(`INSERT INTO segments
			(segment_id, stream_id, path, start_pts, end_pts, start_wall_ms, end_wall_ms, codec, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			// go2rtc remuxes the camera codec without transcoding. This may be
			// HEVC; do not advertise H.264 merely because the container is MP4.
			segID, streamID, relPath, startMS, ms, startMS, ms, "mp4", ms,
		)
		if indexErr == nil {
			r.wakeRecordingArchiver()
		} else {
			log.Printf("[recorder] segment index failed stream_id=%q reason=%s", streamID, observability.ErrorKind(indexErr))
		}
	}
}

func waitRecordingRetry(ctx context.Context) bool {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (r *Recorder) writeSyntheticSegment(streamID, streamDir string) {
	now := time.Now()
	segID := fmt.Sprintf("seg_%s_%d_%s", streamID, now.UnixMilli(), uuid.NewString())
	relPath := filepath.ToSlash(filepath.Join(filepath.Base(r.recordDir), streamID, segID+".jpg"))
	absPath := filepath.Join(r.dataRoot(), relPath)
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return
	}
	pan, tilt := r.position(streamID)
	frame, err := RenderSyntheticFrame(streamID, now, pan, tilt)
	if err == nil {
		err = os.WriteFile(absPath, frame, 0o644)
	}
	if err != nil {
		return
	}
	endMS := now.UnixMilli()
	startMS := endMS - int64(r.segmentSec)*1000
	_, err = r.exec(`INSERT INTO segments
		(segment_id, stream_id, path, start_pts, end_pts, start_wall_ms, end_wall_ms, codec, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		segID, streamID, relPath, startMS, endMS, startMS, endMS, "mjpeg-mock", endMS,
	)
	if err == nil {
		r.wakeRecordingArchiver()
	}
}

// GetSnapshot captures a JPEG frame for streamID and returns its relative path under dataRoot.
func (r *Recorder) GetSnapshot(ctx context.Context, streamID string, pts int64) (string, int64, error) {
	return r.GetSnapshotForPurpose(ctx, streamID, pts, SnapshotDefault)
}

// GetSnapshotForPurpose archives a frame in its own purpose and hourly folder.
func (r *Recorder) GetSnapshotForPurpose(ctx context.Context, streamID string, pts int64, purpose SnapshotPurpose) (string, int64, error) {
	if !mediapath.ValidStreamID(streamID) {
		return "", 0, fmt.Errorf("invalid stream ID")
	}
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return "", 0, err
	}
	defer finish()
	if err := r.lockRecordingCleanupFiles(ctx, false); err != nil {
		return "", 0, err
	}
	defer r.segmentFilesMu.RUnlock()
	category, filenamePrefix := "images/snapshots", "snap"
	switch purpose {
	case SnapshotDefault:
	case SnapshotCalibration:
		category, filenamePrefix = "basemaps", "base"
	case SnapshotEvent:
		category = "images/events"
	default:
		return "", 0, fmt.Errorf("unknown snapshot purpose: %q", purpose)
	}
	now := time.Now()
	filename := fmt.Sprintf("%s_%d_%s.jpg", filenamePrefix, now.UnixMilli(), uuid.NewString())
	relPath := archivedMediaPath(category, streamID, filename, now)
	absPath := filepath.Join(r.dataRoot(), relPath)
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return "", 0, err
	}

	r.mu.Lock()
	rtspURL := r.rtspURLs[streamID]
	r.mu.Unlock()

	// Prefer the analyzer's long-lived decoder. A new FFmpeg RTSP connection can
	// begin in the middle of an H.264/H.265 GOP; taking its first decoded frame
	// often produces a valid JPEG containing only gray/block artifacts.
	if rtspURL != "" && rtspURL != fmt.Sprintf("mock://%s", streamID) {
		if realJpg, ok := r.FetchAnalyzerSnapshot(ctx, streamID); ok && validJPEG(realJpg, true) {
			if err := os.WriteFile(absPath, realJpg, 0o644); err == nil {
				r.mirrorSnapshot(ctx, relPath, realJpg)
				return relPath, now.UnixMilli(), nil
			}
		}
	}

	if r.hasFFmpeg && rtspURL != "" && rtspURL != fmt.Sprintf("mock://%s", streamID) {
		args := []string{"-y", "-loglevel", "error"}
		if strings.HasPrefix(rtspURL, "rtsp://") || strings.HasPrefix(rtspURL, "rtsps://") {
			args = append(args, "-rtsp_transport", "tcp")
		}
		tmpPath := absPath + ".tmp.jpg"
		defer os.Remove(tmpPath)
		// A fresh decoder may join mid-GOP. Ignore inter-frames and wait for a
		// keyframe so a successful one-shot capture cannot archive a concealed
		// gray/block-artifact frame with missing references.
		args = append(args, "-skip_frame", "nokey", "-i", rtspURL, "-vsync", "0", "-frames:v", "1", "-q:v", "3", tmpPath)
		cmd := exec.CommandContext(ctx, r.ffmpegBin, args...)
		if err := cmd.Run(); err == nil {
			if b, rerr := os.ReadFile(tmpPath); rerr == nil && validJPEG(b, true) {
				if rerr = os.Rename(tmpPath, absPath); rerr == nil {
					r.mirrorSnapshot(ctx, relPath, b)
					return relPath, now.UnixMilli(), nil
				}
			}
		}
	}

	if rtspURL != "" && rtspURL != fmt.Sprintf("mock://%s", streamID) {
		return "", 0, fmt.Errorf("no valid frame available for camera snapshot")
	}

	pan, tilt := r.position(streamID)
	jpg, err := RenderSyntheticFrame(streamID, now, pan, tilt)
	if err != nil {
		return "", 0, err
	}
	if err := os.WriteFile(absPath, jpg, 0o644); err != nil {
		return "", 0, err
	}
	r.mirrorSnapshot(ctx, relPath, jpg)
	return relPath, now.UnixMilli(), nil
}

// ExportClip exports a clip covering [startPTS-preMS, endPTS+postMS].
// Live exports wait for the post-event window and its final segment to close.
// Only mock recordings may produce a synthetic JPEG preview.
func (r *Recorder) ExportClip(ctx context.Context, streamID string, startPTS, endPTS, preMS, postMS int64) (string, string, int64, error) {
	clip, err := r.ExportClipWithTiming(ctx, streamID, startPTS, endPTS, preMS, postMS)
	return clip.ClipID, clip.Path, clip.ReadyAtMS, err
}

// ExportedClip records the wall-clock time represented by the first video frame
// and the end of the exported recording. Image previews have no video interval.
type ExportedClip struct {
	ClipID      string
	Path        string
	ReadyAtMS   int64
	StartWallMS int64
	EndWallMS   int64
}

func (r *Recorder) ExportClipWithTiming(ctx context.Context, streamID string, startPTS, endPTS, preMS, postMS int64) (ExportedClip, error) {
	if !mediapath.ValidStreamID(streamID) {
		return ExportedClip{}, fmt.Errorf("invalid stream ID")
	}
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return ExportedClip{}, err
	}
	defer finish()
	now := time.Now()
	if preMS <= 0 {
		preMS = 25000
	}
	if postMS <= 0 {
		postMS = 25000
	}
	if endPTS < startPTS {
		return ExportedClip{}, fmt.Errorf("clip end precedes its start")
	}
	if err := r.lockRecordingCleanupFiles(ctx, false); err != nil {
		return ExportedClip{}, err
	}
	defer r.segmentFilesMu.RUnlock()
	winStart := startPTS - preMS
	winEnd := endPTS + postMS

	// The stream is already a parent directory. Keep it out of the filename
	// so long stream IDs cannot push a filename over the filesystem limit.
	clipID := fmt.Sprintf("clip_%d_%s", now.UnixMilli(), uuid.NewString())
	mp4Path := archivedMediaPath("videos/clips", streamID, clipID+".mp4", now)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(r.dataRoot(), mp4Path)), 0o755); err != nil {
		return ExportedClip{}, err
	}

	segs, err := r.clipSegments(ctx, streamID, winStart, winEnd)
	if err != nil {
		return ExportedClip{}, err
	}
	// A stream may have switched from demonstration frames to a real camera.
	// Never feed JPEGs into the MP4 concat demuxer or replace a real event clip
	// with a synthetic preview just because an older mock segment sorts first.
	var videos []Segment
	for _, seg := range segs {
		if seg.Codec != "mjpeg-mock" {
			videos = append(videos, seg)
		}
	}
	if len(videos) > 0 {
		coversEvent := false
		for _, seg := range videos {
			if seg.StartWallMS <= endPTS && seg.EndWallMS >= startPTS {
				coversEvent = true
				break
			}
		}
		if !coversEvent {
			return ExportedClip{}, fmt.Errorf("%w: recordings do not cover the event time", ErrClipRecordingUnavailable)
		}
		segs = videos
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i].StartWallMS < segs[j].StartWallMS })
	if len(videos) > 0 {
		end := segs[0].EndWallMS
		for _, seg := range segs[1:] {
			// Small clock/index rounding differences are tolerable; a real
			// recording gap would collapse wall time and move the event.
			if seg.StartWallMS > end+1000 {
				return ExportedClip{}, fmt.Errorf("%w: recording gap inside the requested event window", ErrClipRecordingUnavailable)
			}
			end = max(end, seg.EndWallMS)
		}
	}

	sourceFiles := make(map[string]string)
	if !r.hasFFmpeg && len(videos) > 0 && (len(segs) != 1 || segs[0].StartWallMS > winStart || segs[0].EndWallMS < winEnd) {
		return ExportedClip{}, fmt.Errorf("ffmpeg is required to assemble a clip from multiple recordings")
	}
	if len(videos) > 0 {
		exportDir, err := os.MkdirTemp(r.dataRoot(), "recording-export-")
		if err != nil {
			return ExportedClip{}, err
		}
		defer os.RemoveAll(exportDir)
		for _, seg := range videos {
			filename, err := r.recordingExportFile(ctx, seg, exportDir)
			if err != nil {
				return ExportedClip{}, fmt.Errorf("read archived event recording: %w", err)
			}
			sourceFiles[seg.SegmentID] = filename
		}
	}
	if r.hasFFmpeg && len(segs) > 0 && segs[0].Codec != "mjpeg-mock" {
		relPath := mp4Path
		absPath := filepath.Join(r.dataRoot(), relPath)
		dir := filepath.Join(r.dataRoot(), archivedMediaPath("tmp/clip-concat", streamID, "", now))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return ExportedClip{}, err
		}
		listFile := filepath.Join(dir, clipID+"_concat.txt")
		var listBody string
		for _, s := range segs {
			// ffmpeg resolves relative entries against the list file's directory,
			// which is separate from the segment directory. Quote absolute paths
			// using concat-demuxer escaping so spaces and apostrophes are safe.
			segmentPath := sourceFiles[s.SegmentID]
			listBody += fmt.Sprintf("file '%s'\n", strings.ReplaceAll(segmentPath, "'", "'\\''"))
		}
		if err := os.WriteFile(listFile, []byte(listBody), 0o644); err != nil {
			return ExportedClip{}, err
		}
		defer os.Remove(listFile)
		actualStart := max(winStart, segs[0].StartWallMS)
		durSec := float64(winEnd-actualStart) / 1000.0
		offsetSec := float64(actualStart-segs[0].StartWallMS) / 1000.0
		args := []string{"-y", "-loglevel", "error",
			"-f", "concat", "-safe", "0", "-i", listFile,
			"-ss", fmt.Sprintf("%.3f", offsetSec),
			"-t", fmt.Sprintf("%.3f", durSec)}
		// Decode the requested start instead of stream-copying from between
		// keyframes. This preserves the first frame and also converts legacy
		// camera HEVC recordings to a browser-compatible H.264 event clip.
		args = append(args, r.h264EncodingArgs()...)
		args = append(args, "-pix_fmt", "yuv420p", "-force_key_frames", "expr:gte(t,n_forced*2)",
			"-c:a", "aac", "-ac", "1", "-b:a", "96k", "-movflags", "+faststart", absPath)
		cmd := exec.CommandContext(ctx, r.ffmpegBin, args...)
		if err := cmd.Run(); err != nil {
			_ = os.Remove(absPath)
			return ExportedClip{}, fmt.Errorf("assemble recorded clip: %w", err)
		}
		data, err := os.ReadFile(absPath)
		if err != nil || len(data) == 0 {
			_ = os.Remove(absPath)
			return ExportedClip{}, fmt.Errorf("assembled clip is missing or empty")
		}
		r.putToStorage(relPath, data)
		return ExportedClip{ClipID: clipID, Path: relPath, ReadyAtMS: time.Now().UnixMilli(), StartWallMS: actualStart, EndWallMS: winEnd}, nil
	} else if len(segs) > 0 && segs[0].Codec != "mjpeg-mock" {
		// A standalone MP4 can be copied only if it contains the entire window.
		// Copying the first of many segments loses both the event and post-roll;
		// a new go2rtc request cannot recover historical frames either.
		data, err := os.ReadFile(sourceFiles[segs[0].SegmentID])
		if err != nil {
			return ExportedClip{}, err
		}
		if err := os.WriteFile(filepath.Join(r.dataRoot(), mp4Path), data, 0o644); err != nil {
			return ExportedClip{}, err
		}
		r.putToStorage(mp4Path, data)
		return ExportedClip{ClipID: clipID, Path: mp4Path, ReadyAtMS: time.Now().UnixMilli(), StartWallMS: segs[0].StartWallMS, EndWallMS: segs[0].EndWallMS}, nil
	}
	if len(segs) == 0 && r.isRecordingRealStream(streamID) {
		return ExportedClip{}, fmt.Errorf("no completed recordings cover the requested event window")
	}

	// Mock/placeholder fallback clip (JPEG preview frame when ffmpeg is unavailable)
	relPath := archivedMediaPath("images/clip-previews", streamID, clipID+".jpg", now)
	absPath := filepath.Join(r.dataRoot(), relPath)
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return ExportedClip{}, err
	}
	pan, tilt := r.position(streamID)
	jpg, err := RenderSyntheticFrame(streamID, now, pan, tilt)
	if err != nil {
		return ExportedClip{}, err
	}
	if err := os.WriteFile(absPath, jpg, 0o644); err != nil {
		return ExportedClip{}, err
	}
	r.putToStorage(relPath, jpg)
	return ExportedClip{ClipID: clipID, Path: relPath, ReadyAtMS: time.Now().UnixMilli()}, nil
}

func (r *Recorder) isRecordingRealStream(streamID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	state, ok := r.streamState[streamID]
	return ok && !state.mockMode && (state.ctx == nil || state.ctx.Err() == nil)
}

// The final MP4 is invisible until ffmpeg closes it. Waiting for wall time
// alone still drops the last part of post-roll; wait for its indexed end too.
func (r *Recorder) clipSegments(ctx context.Context, streamID string, fromMS, toMS int64) ([]Segment, error) {
	r.mu.Lock()
	state, knownStream := r.streamState[streamID]
	wasRealStream := knownStream && !state.mockMode
	r.mu.Unlock()
	now := time.Now()
	// Each attempt needs time for late segment publication, including retries
	// and requests delayed by consolidation. An event-relative deadline alone
	// is already expired for every retry after the first timeout.
	waitStart := now
	if requestedEnd := time.UnixMilli(toMS); requestedEnd.After(waitStart) {
		waitStart = requestedEnd
	}
	deadline := waitStart.Add(time.Duration(2*r.segmentSec+5) * time.Second)
	if limit := now.Add(2 * time.Minute); deadline.After(limit) {
		deadline = limit
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	historyAdvanced := false
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		segs, err := r.querySegments(ctx, streamID, fromMS, toMS)
		if err != nil {
			return nil, err
		}
		hasVideo := false
		for _, seg := range segs {
			if seg.Codec == "mjpeg-mock" {
				continue
			}
			hasVideo = true
			if seg.EndWallMS >= toMS {
				return segs, nil
			}
		}
		if historyAdvanced {
			return nil, fmt.Errorf("%w: recording resumed after the requested clip window; historical post-event recordings are missing", ErrClipRecordingUnavailable)
		}
		// The recorder indexes each stream in order. Once a later recording is
		// closed, waiting cannot create missing footage in this older window.
		// Requery the window once after observing that watermark so a final
		// segment published between these two queries is not misclassified.
		if err := r.db.QueryRowContext(ctx, r.bind(`SELECT EXISTS(SELECT 1 FROM segments
			WHERE stream_id=? AND codec <> 'mjpeg-mock' AND start_wall_ms>?)`), streamID, toMS).Scan(&historyAdvanced); err != nil {
			return nil, err
		}
		if historyAdvanced {
			continue
		}
		if !r.isRecordingRealStream(streamID) {
			if hasVideo || wasRealStream {
				// Cancellation can precede FFmpeg's final CSV entry during a
				// graceful stop. Keep this retryable until later recordings prove
				// that the historical window really cannot be completed.
				return nil, fmt.Errorf("recordings do not cover the end of the requested clip window")
			}
			return segs, nil
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("timed out waiting for completed post-event recordings")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (r *Recorder) QuerySegments(streamID string, fromWallMS, toWallMS int64) ([]Segment, error) {
	return r.querySegments(context.Background(), streamID, fromWallMS, toWallMS)
}

func (r *Recorder) querySegments(ctx context.Context, streamID string, fromWallMS, toWallMS int64) ([]Segment, error) {
	if toWallMS <= 0 {
		toWallMS = time.Now().UnixMilli() + 86400000
	}
	rows, err := r.db.QueryContext(ctx, r.bind(`SELECT segment_id, stream_id, path, start_pts, end_pts, start_wall_ms, end_wall_ms, codec
		FROM segments WHERE stream_id = ? AND end_wall_ms >= ? AND start_wall_ms <= ?
		AND NOT EXISTS (SELECT 1 FROM segment_compaction_sources c WHERE c.source_id = segments.segment_id)
		ORDER BY start_wall_ms DESC`), streamID, fromWallMS, toWallMS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Segment
	for rows.Next() {
		var s Segment
		if err := rows.Scan(&s.SegmentID, &s.StreamID, &s.Path, &s.StartPTS, &s.EndPTS, &s.StartWallMS, &s.EndWallMS, &s.Codec); err == nil {
			out = append(out, s)
		}
	}
	return out, rows.Err()
}
