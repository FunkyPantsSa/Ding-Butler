package stream

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"strconv"
	"sync"
	"time"

	analyzerv1 "github.com/ding-butler/mi-butler/api/gen/go/analyzer/v1"
	commonv1 "github.com/ding-butler/mi-butler/api/gen/go/common/v1"
	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/diagnostics"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

type Manager struct {
	st               *store.Store
	rdb              *redis.Client
	mediaClient      mediav1.MediaServiceClient
	analyzerClient   analyzerv1.AnalyzerServiceClient
	sourceMu         sync.RWMutex
	analyzerSources  map[string]string
	analyzerSessions map[string]string
	scheduledPauses  map[string]bool
	mediaReady       map[string]bool
	mediaLifecycleMu sync.Mutex
	analysisLocks    [32]sync.Mutex
	calibrationMu    sync.Mutex
	calibrationLocks map[string]*sync.Mutex
	failures         *diagnostics.FailureLog
}

func NewManager(st *store.Store, rdb *redis.Client, mediaClient mediav1.MediaServiceClient, analyzerClient analyzerv1.AnalyzerServiceClient) *Manager {
	return &Manager{
		st:               st,
		rdb:              rdb,
		mediaClient:      mediaClient,
		analyzerClient:   analyzerClient,
		analyzerSources:  make(map[string]string),
		analyzerSessions: make(map[string]string),
		mediaReady:       make(map[string]bool),
		scheduledPauses:  make(map[string]bool),
		calibrationLocks: make(map[string]*sync.Mutex),
		failures:         diagnostics.NewFailureLog(log.Default()),
	}
}

func (m *Manager) BootstrapStreams(ctx context.Context) {
	streams, err := m.st.ListStreams(ctx)
	if err != nil {
		log.Printf("[stream] bootstrap list failed reason=%q", store.ConnectionFailureReason(err))
		return
	}
	for _, st := range streams {
		if ctx.Err() != nil {
			return
		}
		if st.Enabled {
			if err := m.StartStream(ctx, st); err != nil {
				log.Printf("[stream] bootstrap failed stream_id=%q code=%s", st.ID, status.Code(err))
			}
		}
	}
}

func (m *Manager) StartStream(ctx context.Context, st store.Stream) (result error) {
	defer m.lockAnalysis(st.ID)()
	started := time.Now()
	analysisOff := m.IsAnalysisOff(ctx, st.ID)
	defer func() {
		log.Printf("[stream] start completed stream_id=%q analysis_enabled=%t code=%s elapsed_ms=%d", st.ID, !analysisOff, status.Code(result), time.Since(started).Milliseconds())
	}()
	if analysisOff {
		_, err := m.ensureMediaStream(ctx, st)
		return err
	}
	sessID, calVer, err := m.openAnalyzerSession(ctx, st)
	if err != nil {
		return err
	}
	m.sourceMu.Lock()
	delete(m.scheduledPauses, st.ID)
	m.analyzerSessions[st.ID] = sessID
	m.sourceMu.Unlock()
	if m.rdb != nil {
		logStreamStateError("save_session", st.ID, m.rdb.Set(ctx, "stream:session:"+st.ID, sessID, 2*time.Minute).Err())
		logStreamStateError("save_lease", st.ID, m.rdb.Set(ctx, "stream:lease:"+st.ID, "bff-init", 30*time.Second).Err())
	}
	m.completeCalibrationAfterOpen(ctx, st.ID, sessID, calVer)
	return nil
}

// openAnalyzerSession ensures the stream is known to media, picks the current
// calibration version, opens an analyzer session and returns the session id.
func (m *Manager) ensureMediaStream(ctx context.Context, st store.Stream) (string, error) {
	m.mediaLifecycleMu.Lock()
	defer m.mediaLifecycleMu.Unlock()
	return m.registerMediaStream(ctx, st)
}

func (m *Manager) registerMediaStream(ctx context.Context, st store.Stream) (string, error) {
	internalURL := st.InternalRTSPURL
	if m.mediaClient != nil {
		started := time.Now()
		mCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		info, err := m.mediaClient.EnsureStream(mCtx, &mediav1.EnsureStreamRequest{
			StreamId:   st.ID,
			Name:       st.Name,
			SourceUrl:  st.InternalRTSPURL,
			MiDeviceId: st.MiDeviceID,
		}, grpc.WaitForReady(true))
		cancel()
		logStreamRPC("media.EnsureStream", st.ID, "", started, err)
		if err != nil {
			m.sourceMu.Lock()
			delete(m.mediaReady, st.ID)
			m.sourceMu.Unlock()
			return "", fmt.Errorf("media.EnsureStream: %w", err)
		}
		internalURL = info.InternalRtspUrl
	}
	m.sourceMu.Lock()
	m.mediaReady[st.ID] = true
	m.sourceMu.Unlock()
	return internalURL, nil
}

func (m *Manager) openAnalyzerSession(ctx context.Context, st store.Stream) (string, int, error) {
	internalURL, err := m.ensureMediaStream(ctx, st)
	if err != nil {
		return "", 0, err
	}
	m.sourceMu.Lock()
	m.analyzerSources[st.ID] = internalURL
	m.sourceMu.Unlock()
	return m.openAnalyzerAtSource(ctx, st, internalURL)
}

func (m *Manager) openAnalyzerAtSource(ctx context.Context, st store.Stream, internalURL string) (string, int, error) {

	calVer := 1
	if cal, err := m.st.GetLatestCalibration(ctx, st.ID); err == nil {
		calVer = cal.Version
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", 0, fmt.Errorf("read calibration before open: %w", err)
	}

	sessID := fmt.Sprintf("sess_%s_%d", st.ID, time.Now().UnixNano())
	if m.analyzerClient != nil {
		// Record recovery before an RPC whose outcome can become unknown after
		// cancellation or a crash. Only a verified open may complete this work.
		if err := m.st.MarkLatestCalibrationPending(ctx, st.ID); err != nil {
			return "", 0, fmt.Errorf("persist analyzer open state: %w", err)
		}
		started := time.Now()
		enabled := m.enabledDetectors(ctx)
		detectorConfig, _ := json.Marshal(map[string]any{
			"confidence_threshold": m.st.ConfidenceThreshold(ctx),
			"enabled_detectors":    enabled,
			"analysis_resolution":  effectiveAnalysisResolution(st.AnalysisResolution),
		})
		aCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		_, err := m.analyzerClient.OpenSession(aCtx, &analyzerv1.OpenSessionRequest{
			SessionId:          sessID,
			StreamId:           st.ID,
			InternalRtspUrl:    internalURL,
			CalibrationVersion: int32(calVer),
			TargetFps:          int32(m.analysisFPS(ctx, st.AnalysisFPS)),
			EnabledDetectors:   enabled,
			DetectorConfigJson: detectorConfig,
		}, grpc.WaitForReady(true))
		cancel()
		logStreamRPC("analyzer.OpenSession", st.ID, sessID, started, err)
		if err != nil {
			return "", 0, fmt.Errorf("analyzer.OpenSession: %w", err)
		}
	}
	return sessID, calVer, nil
}

// ReloadAnalysis replaces only an already-running analyzer session. Its source
// was resolved during startup, so live playback and recording are untouched.
func (m *Manager) ReloadAnalysis(ctx context.Context, st store.Stream) (result error) {
	defer m.lockAnalysis(st.ID)()
	started := time.Now()
	defer func() {
		log.Printf("[stream] reload analysis completed stream_id=%q code=%s elapsed_ms=%d", st.ID, status.Code(result), time.Since(started).Milliseconds())
	}()
	if m.analyzerClient == nil {
		return fmt.Errorf("analyzer client unavailable")
	}
	if !st.Enabled || !m.AnalysisActive(ctx, st.ID) {
		return fmt.Errorf("analysis is not active")
	}
	m.sourceMu.RLock()
	source, ok := m.analyzerSources[st.ID]
	m.sourceMu.RUnlock()
	if !ok {
		return fmt.Errorf("active analysis source unavailable; reconnect the stream first")
	}
	sessID, calVer, err := m.openAnalyzerAtSource(ctx, st, source)
	if err != nil {
		return err
	}
	m.sourceMu.Lock()
	delete(m.scheduledPauses, st.ID)
	m.analyzerSessions[st.ID] = sessID
	m.sourceMu.Unlock()
	if m.rdb != nil {
		if err := m.rdb.Set(ctx, "stream:session:"+st.ID, sessID, 2*time.Minute).Err(); err != nil {
			logStreamStateError("save_session", st.ID, err)
			return fmt.Errorf("save analyzer session: %w", err)
		}
		if err := m.rdb.Set(ctx, "stream:lease:"+st.ID, "bff-init", 30*time.Second).Err(); err != nil {
			logStreamStateError("save_lease", st.ID, err)
			return fmt.Errorf("save analyzer lease: %w", err)
		}
	}
	m.completeCalibrationAfterOpen(ctx, st.ID, sessID, calVer)
	return nil
}

// analysisFPS returns the configured analysis frame rate (frames per second)
// from the "notifications" settings JSON, clamped to the 1..15 range.
// Missing or non-numeric values default to 5.
func (m *Manager) analysisFPS(ctx context.Context, streamFPS int) int {
	if streamFPS >= 1 && streamFPS <= 15 {
		return streamFPS
	}
	fps := 5
	if raw, err := m.st.GetSetting(ctx, "notifications"); err == nil {
		var cfg struct {
			AnalysisFPS float64 `json:"analysis_fps"`
		}
		if json.Unmarshal([]byte(raw), &cfg) == nil && cfg.AnalysisFPS > 0 {
			fps = int(cfg.AnalysisFPS)
		}
	}
	if fps < 1 {
		fps = 1
	}
	if fps > 15 {
		fps = 15
	}
	return fps
}

func effectiveAnalysisResolution(resolution string) string {
	if resolution == "" {
		return "original"
	}
	return resolution
}

// StopAnalysis closes the analyzer session for a stream and marks the stream
// as "analysis off" so the lease patrol does not rebuild it.
func (m *Manager) StopAnalysis(ctx context.Context, streamID string) error {
	defer m.lockAnalysis(streamID)()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
	defer cancel()
	log.Printf("[stream] stop analysis requested stream_id=%q", streamID)
	// Persist the administrative choice before closing the session. Redis loss
	// must not allow a recovery patrol to silently enable analysis again.
	if err := m.st.PutSetting(ctx, "stream:analysis:off:"+streamID, "1"); err != nil {
		logStreamStateError("disable_analysis_sql", streamID, err)
		return fmt.Errorf("save stopped analysis state: %w", err)
	}
	if m.rdb != nil {
		logStreamStateError("disable_analysis", streamID, m.rdb.Set(ctx, "stream:analysis:off:"+streamID, "1", 0).Err())
	}
	return m.closeAnalysisSession(ctx, streamID)
}

func (m *Manager) closeAnalysisSession(ctx context.Context, streamID string) error {
	if m.analyzerClient != nil {
		started := time.Now()
		aCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		sessionID := m.activeAnalyzerSessionID(aCtx, streamID)
		_, err := m.analyzerClient.CloseSession(aCtx, &analyzerv1.CloseSessionRequest{StreamId: streamID, SessionId: sessionID})
		cancel()
		logStreamRPC("analyzer.CloseSession", streamID, sessionID, started, err)
		if err != nil {
			return fmt.Errorf("close analyzer session: %w", err)
		}
	}
	m.sourceMu.Lock()
	delete(m.analyzerSessions, streamID)
	m.sourceMu.Unlock()
	if m.rdb != nil {
		logStreamStateError("delete_session_lease", streamID, m.rdb.Del(ctx, "stream:session:"+streamID, "stream:lease:"+streamID).Err())
	}
	return nil
}

// StartAnalysis re-opens the analyzer session for a stream and clears the
// "analysis off" marker.
func (m *Manager) StartAnalysis(ctx context.Context, st store.Stream) (result error) {
	defer m.lockAnalysis(st.ID)()
	started := time.Now()
	defer func() {
		log.Printf("[stream] start analysis completed stream_id=%q code=%s elapsed_ms=%d", st.ID, status.Code(result), time.Since(started).Milliseconds())
	}()
	quiet, err := m.st.QuietHours(ctx)
	if err != nil {
		return err
	}
	if quiet.Mode == "pause_analysis" && quiet.Active(time.Now()) {
		// Remember the manual enable for the end of the scheduled pause.
		if _, err := m.st.DeleteSettingIfValue(ctx, "stream:analysis:off:"+st.ID, "1"); err != nil {
			return err
		}
		if m.rdb != nil {
			return m.rdb.Del(ctx, "stream:analysis:off:"+st.ID).Err()
		}
		return nil
	}
	sessID, calVer, err := m.openAnalyzerSession(ctx, st)
	if err != nil {
		return err
	}
	m.sourceMu.Lock()
	delete(m.scheduledPauses, st.ID)
	m.analyzerSessions[st.ID] = sessID
	m.sourceMu.Unlock()
	if _, err := m.st.DeleteSettingIfValue(ctx, "stream:analysis:off:"+st.ID, "1"); err != nil {
		return fmt.Errorf("enable analysis: %w", err)
	}
	if m.rdb != nil {
		logStreamStateError("save_session", st.ID, m.rdb.Set(ctx, "stream:session:"+st.ID, sessID, 2*time.Minute).Err())
		logStreamStateError("save_lease", st.ID, m.rdb.Set(ctx, "stream:lease:"+st.ID, "bff-init", 30*time.Second).Err())
		if err := m.rdb.Del(ctx, "stream:analysis:off:"+st.ID).Err(); err != nil {
			return fmt.Errorf("enable analysis state: %w", err)
		}
	}
	m.completeCalibrationAfterOpen(ctx, st.ID, sessID, calVer)
	return nil
}

// IsAnalysisOff reports whether analysis was explicitly stopped for the stream.
func (m *Manager) IsAnalysisOff(ctx context.Context, streamID string) bool {
	off, err := m.analysisOff(ctx, streamID)
	return off || err != nil
}

func (m *Manager) analysisOff(ctx context.Context, streamID string) (bool, error) {
	quiet, err := m.st.QuietHours(ctx)
	if err != nil {
		return false, err
	}
	if quiet.Mode == "pause_analysis" && quiet.Active(time.Now()) {
		return true, nil
	}
	value, err := m.st.GetSetting(ctx, "stream:analysis:off:"+streamID)
	if err == nil && value == "1" {
		return true, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		m.logProbe("analysis_off_sql_probe", streamID, err)
		return false, err
	}
	if m.rdb == nil {
		return false, nil
	}
	n, err := m.rdb.Exists(ctx, "stream:analysis:off:"+streamID).Result()
	m.logProbe("analysis_off_probe", streamID, err)
	return n > 0, err
}

// AnalysisActive reports whether analysis is currently running for the stream:
// not explicitly off and a live lease is present.
func (m *Manager) AnalysisActive(ctx context.Context, streamID string) bool {
	if m.IsAnalysisOff(ctx, streamID) {
		return false
	}
	if m.rdb == nil {
		return false
	}
	n, err := m.rdb.Exists(ctx, "stream:lease:"+streamID).Result()
	m.logProbe("analysis_lease_probe", streamID, err)
	return err == nil && n > 0
}

func (m *Manager) StopStream(ctx context.Context, streamID string) {
	defer m.lockAnalysis(streamID)()
	log.Printf("[stream] stop requested stream_id=%q", streamID)
	m.mediaLifecycleMu.Lock()
	defer m.mediaLifecycleMu.Unlock()
	m.sourceMu.Lock()
	delete(m.scheduledPauses, streamID)
	delete(m.analyzerSources, streamID)
	delete(m.analyzerSessions, streamID)
	delete(m.mediaReady, streamID)
	m.sourceMu.Unlock()
	if m.analyzerClient != nil {
		started := time.Now()
		aCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		_, err := m.analyzerClient.CloseSession(aCtx, &analyzerv1.CloseSessionRequest{StreamId: streamID})
		cancel()
		logStreamRPC("analyzer.CloseSession", streamID, "", started, err)
	}
	if m.mediaClient != nil {
		started := time.Now()
		mCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		_, err := m.mediaClient.RemoveStream(mCtx, &mediav1.RemoveStreamRequest{StreamId: streamID})
		cancel()
		logStreamRPC("media.RemoveStream", streamID, "", started, err)
	}
	if m.rdb != nil {
		logStreamStateError("delete_stream_state", streamID, m.rdb.Del(ctx, "stream:lease:"+streamID, "stream:session:"+streamID, "stream:calibration:stale:"+streamID, "stream:analysis:off:"+streamID).Err())
	}
}

const retentionCleanupTimeout = 2 * time.Minute

func (m *Manager) RunRetentionCleaner(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.runRetention(ctx)
		}
	}
}

func (m *Manager) runRetention(ctx context.Context) {
	// Bound policy reads, lock acquisition and the transaction together. This
	// budget remains shorter than the Redis lease, even when SQL is blocked.
	ctx, cancel := context.WithTimeout(ctx, retentionCleanupTimeout)
	defer cancel()
	if ctx.Err() != nil {
		return
	}
	if m.rdb != nil {
		ok, err := m.rdb.SetNX(ctx, "lock:retention_clean", "1", 10*time.Minute).Result()
		m.logProbe("retention_lock", "", err)
		if err != nil || !ok {
			return
		}
	}
	retainDays, err := m.st.RetentionDaysStrict(ctx)
	if err != nil {
		reason := store.ConnectionFailureReason(err)
		if errors.Is(err, store.ErrRetentionPolicy) {
			reason = "invalid retention policy"
		}
		log.Printf("[retention] cleanup skipped stage=policy error_type=%T reason=%q", err, reason)
		return
	}
	cutoff := time.Now().Add(-time.Duration(retainDays) * 24 * time.Hour).UnixMilli()
	if deleted, err := m.st.PurgeRetentionData(ctx, cutoff); err != nil {
		log.Printf("[retention] cleanup failed error_type=%T reason=%q", err, store.ConnectionFailureReason(err))
	} else {
		for table, count := range deleted {
			if count > 0 {
				log.Printf("[retention] purged %d %s older than %d days", count, table, retainDays)
			}
		}
	}
}

func (m *Manager) RunLeasePatrol(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.checkLeases(ctx)
		}
	}
}

func (m *Manager) pauseScheduledAnalysis(ctx context.Context, id string) {
	defer m.lockAnalysis(id)()
	if m.analyzerClient == nil {
		return
	}
	// A previous BFF instance may have left an active session behind.
	m.sourceMu.RLock()
	alreadyPaused := m.scheduledPauses[id]
	m.sourceMu.RUnlock()
	if alreadyPaused {
		return
	}
	quiet, err := m.st.QuietHours(ctx)
	if err != nil || quiet.Mode != "pause_analysis" || !quiet.Active(time.Now()) {
		return
	}
	if err := m.closeAnalysisSession(ctx, id); err != nil {
		m.logProbe("scheduled_pause", id, err)
		return
	}
	m.sourceMu.Lock()
	m.scheduledPauses[id] = true
	m.sourceMu.Unlock()
}

func (m *Manager) checkLeases(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	// Acquire patrol lock for multi-instance safety
	if m.rdb != nil {
		ok, err := m.rdb.SetNX(ctx, "lock:lease_patrol", "1", 8*time.Second).Result()
		m.logProbe("lease_patrol_lock", "", err)
		if err == nil && !ok {
			return
		}
	}
	streams, err := m.st.ListStreams(ctx)
	if err != nil {
		m.logProbe("lease_patrol_list_streams", "", err)
		return
	}
	m.logProbe("lease_patrol_list_streams", "", nil)
	quiet, quietErr := m.st.QuietHours(ctx)
	paused := quietErr == nil && quiet.Mode == "pause_analysis" && quiet.Active(time.Now())
	recorders := m.activeMediaRecorders(ctx)
	for _, st := range streams {
		if ctx.Err() != nil {
			return
		}
		if !st.Enabled {
			continue
		}
		m.sourceMu.RLock()
		mediaReady := m.mediaReady[st.ID]
		m.sourceMu.RUnlock()
		// Media and recording must recover even when the user has explicitly
		// stopped analysis. Successful streams are left alone on later patrols.
		if !mediaReady {
			log.Printf("[stream] media startup retry stream_id=%q", st.ID)
			if err := m.StartStream(ctx, st); err != nil {
				log.Printf("[stream] media startup retry failed stream_id=%q code=%s", st.ID, status.Code(err))
			}
			continue
		}
		if recorders != nil && !recorders[st.ID] {
			m.restoreMissingRecorder(ctx, st.ID)
		}
		if paused {
			m.pauseScheduledAnalysis(ctx, st.ID)
			continue
		}
		pending, pendingErr := m.pendingCalibration(ctx, st.ID)
		if pendingErr != nil {
			logStreamStateError("probe_calibration_pending", st.ID, pendingErr)
		}
		analysisOff := m.IsAnalysisOff(ctx, st.ID)
		patrolAway, patrolErr := m.st.PatrolViewBlocked(ctx, st.ID, 0)
		if patrolErr != nil {
			logStreamStateError("probe_patrol_window", st.ID, patrolErr)
		}
		if pending && !analysisOff && !patrolAway && patrolErr == nil {
			stillPending, resetErr := m.applyPendingCalibration(ctx, st.ID)
			if resetErr != nil {
				log.Printf("[stream] calibration reset retry failed stream_id=%q code=%s", st.ID, status.Code(resetErr))
				if err := m.StartStream(ctx, st); err != nil {
					log.Printf("[stream] calibration session rebuild failed stream_id=%q code=%s", st.ID, status.Code(err))
				}
			} else if stillPending {
				continue
			}
		}
		m.sourceMu.RLock()
		resumeScheduled := m.scheduledPauses[st.ID]
		m.sourceMu.RUnlock()
		if analysisOff {
			m.retryStoppedAnalysis(ctx, st.ID)
			continue
		}
		if resumeScheduled {
			if err := m.StartStream(ctx, st); err != nil {
				m.logProbe("scheduled_resume", st.ID, err)
			}
			continue
		}
		if m.rdb == nil {
			continue
		}
		n, err := m.rdb.Exists(ctx, "stream:lease:"+st.ID).Result()
		m.logProbe("lease_probe", st.ID, err)
		if err == nil && n == 0 {
			log.Printf("[stream] lease expired stream_id=%q rebuilding=true", st.ID)
			if err := m.StartStream(ctx, st); err != nil {
				log.Printf("[stream] rebuild failed stream_id=%q code=%s", st.ID, status.Code(err))
			}
		}
	}
}

func (m *Manager) lockAnalysis(id string) func() {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(id))
	lock := &m.analysisLocks[hash.Sum32()%uint32(len(m.analysisLocks))]
	lock.Lock()
	return lock.Unlock
}

func (m *Manager) retryStoppedAnalysis(ctx context.Context, id string) {
	defer m.lockAnalysis(id)()
	off, err := m.analysisOff(ctx, id)
	if err == nil && off && m.activeAnalyzerSessionID(ctx, id) != "" {
		m.logProbe("retry_stop_analysis", id, m.closeAnalysisSession(ctx, id))
	}
}

// A nil set means the media process could not report its recorder inventory.
// Older media versions omit the field. Only an explicit empty list triggers
// restoration for every enabled camera.
func (m *Manager) activeMediaRecorders(ctx context.Context) map[string]bool {
	if m.mediaClient == nil {
		return nil
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ack, err := m.mediaClient.Health(probe, &commonv1.Empty{})
	m.logProbe("media_health", "", err)
	if err != nil {
		return nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(ack.GetDetails()["recording_streams"]), &ids); err != nil || ids == nil {
		return nil
	}
	recorders := make(map[string]bool, len(ids))
	for _, id := range ids {
		recorders[id] = true
	}
	return recorders
}

func (m *Manager) restoreMissingRecorder(ctx context.Context, streamID string) {
	m.mediaLifecycleMu.Lock()
	defer m.mediaLifecycleMu.Unlock()
	st, err := m.st.GetStream(ctx, streamID)
	if err != nil || !st.Enabled {
		return
	}
	if _, err := m.registerMediaStream(ctx, *st); err != nil {
		log.Printf("[stream] media recorder restore failed stream_id=%q code=%s", safeStreamID(streamID), status.Code(err))
	}
}

func (m *Manager) MovePTZ(ctx context.Context, streamID, cmd string, presetID int32, durationSec float32) (bool, string, error) {
	if m.mediaClient == nil {
		return false, "media service unavailable", nil
	}
	mCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	started := time.Now()
	ack, err := m.mediaClient.PTZ(mCtx, &mediav1.PTZRequest{
		StreamId:    streamID,
		Command:     cmd,
		PresetId:    presetID,
		DurationSec: durationSec,
		Speed:       0.5,
	})
	logStreamRPC("media.PTZ", streamID, "", started, err)
	if err != nil {
		return false, "", err
	}
	log.Printf("[stream] PTZ completed stream_id=%q accepted=%t calibration_reset_requested=%t", streamID, ack.Ok, ack.Ok)
	if ack.Ok {
		m.InvalidateCalibrationAfterPTZ(ctx, streamID)
	}
	return ack.Ok, ack.Message, nil
}

func (m *Manager) InvalidateCalibrationAfterPTZ(ctx context.Context, streamID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if m.rdb != nil {
		logStreamStateError("invalidate_calibration", streamID, m.rdb.Set(ctx, calibrationStaleKey(streamID), "1", 0).Err())
	}
	if m.analyzerClient != nil {
		started := time.Now()
		_, err := m.analyzerClient.ResetSession(ctx, &analyzerv1.ResetSessionRequest{StreamId: streamID})
		logStreamRPC("analyzer.ResetSession", streamID, "", started, err)
	}
}

func (m *Manager) IsCalibrationStale(ctx context.Context, streamID string) bool {
	if blocked, err := m.st.PatrolViewBlocked(ctx, streamID, 0); blocked || err != nil {
		return true
	}
	pending, err := m.pendingCalibration(ctx, streamID)
	if pending || err != nil {
		return true // Fail closed: an unreadable or pending apply is not current.
	}
	if m.rdb == nil {
		return false
	}
	v, err := m.rdb.Get(ctx, calibrationStaleKey(streamID)).Result()
	if errors.Is(err, redis.Nil) {
		err = nil
	}
	m.logProbe("calibration_stale_probe", streamID, err)
	return err != nil || v == "1"
}

const calibrationPendingClearScript = `-- ding-butler:calibration-pending-clear:v1
local current = redis.call('GET', KEYS[1])
if current and current ~= ARGV[1] then return 0 end
redis.call('DEL', KEYS[1], KEYS[2])
return 1`

func calibrationStaleKey(streamID string) string { return "stream:calibration:stale:" + streamID }
func calibrationPendingSettingKey(streamID string) string {
	return store.CalibrationPendingKey(streamID)
}
func calibrationPendingRedisKey(streamID string) string { return store.CalibrationPendingKey(streamID) }

func (m *Manager) lockCalibration(streamID string) func() {
	m.calibrationMu.Lock()
	lock := m.calibrationLocks[streamID]
	if lock == nil {
		lock = &sync.Mutex{}
		m.calibrationLocks[streamID] = lock
	}
	m.calibrationMu.Unlock()
	lock.Lock()
	return lock.Unlock
}

func (m *Manager) pendingCalibration(ctx context.Context, streamID string) (bool, error) {
	// SQL is authoritative. Redis may be flushed or unavailable, and an old
	// mirror must never resurrect work already completed in the database.
	return m.st.CalibrationPending(ctx, streamID)
}

func (m *Manager) mirrorPendingCalibration(ctx context.Context, streamID string, version int) error {
	if m.rdb == nil {
		return nil
	}
	if err := m.rdb.Set(ctx, calibrationPendingRedisKey(streamID), strconv.Itoa(version), 0).Err(); err != nil {
		return err
	}
	return m.rdb.Set(ctx, calibrationStaleKey(streamID), "1", 0).Err()
}

func (m *Manager) latestCalibrationVersion(ctx context.Context, streamID string) (int, error) {
	cal, err := m.st.GetLatestCalibration(ctx, streamID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return cal.Version, nil
}

func (m *Manager) clearPendingCalibration(ctx context.Context, streamID string, expectedVersion int) (bool, error) {
	expected := strconv.Itoa(expectedVersion)
	// Clean the cache first. A cache outage leaves durable work available for
	// the next patrol; SQL readers still see pending throughout this step.
	if m.rdb != nil {
		cleared, err := m.rdb.Eval(ctx, calibrationPendingClearScript,
			[]string{calibrationPendingRedisKey(streamID), calibrationStaleKey(streamID)}, expected).Int64()
		if err != nil {
			return true, err
		}
		if cleared == 0 {
			return true, nil
		}
	}
	if _, err := m.st.DeleteSettingIfValue(ctx, calibrationPendingSettingKey(streamID), expected); err != nil {
		return true, err
	}
	// A concurrent save can defeat the conditional delete. Report the actual
	// remaining work instead of claiming that the saved version is active.
	pending, err := m.pendingCalibration(ctx, streamID)
	return pending || err != nil, err
}

func (m *Manager) activeAnalyzerSessionID(ctx context.Context, streamID string) string {
	if m.rdb != nil {
		if sessionID, err := m.rdb.Get(ctx, "stream:session:"+streamID).Result(); err == nil && sessionID != "" {
			return sessionID
		}
	}
	m.sourceMu.RLock()
	sessionID := m.analyzerSessions[streamID]
	m.sourceMu.RUnlock()
	return sessionID
}

// ClearCalibrationStale applies the work atomically recorded by the save. It
// finishes independently of HTTP cancellation and never overwrites that marker.
func (m *Manager) ClearCalibrationStale(ctx context.Context, streamID string, requestedVersion int) (pending bool, result error) {
	workCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
	defer cancel()
	version, err := m.latestCalibrationVersion(workCtx, streamID)
	if err != nil {
		return true, err
	}
	if requestedVersion > version {
		return true, fmt.Errorf("saved calibration version %d is not available", requestedVersion)
	}
	return m.applyPendingCalibration(workCtx, streamID)
}

func (m *Manager) verifyAnalyzerSession(ctx context.Context, streamID, sessionID string) error {
	hCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	hb, err := m.analyzerClient.Heartbeat(hCtx, &analyzerv1.HeartbeatRequest{StreamId: streamID, SessionId: sessionID})
	if err != nil {
		return err
	}
	if hb == nil || hb.Status != "running" || hb.SessionId != sessionID {
		return fmt.Errorf("analyzer session is not running")
	}
	return nil
}

func (m *Manager) applyPendingCalibration(ctx context.Context, streamID string) (bool, error) {
	return m.applyCalibration(ctx, streamID, 0)
}

func (m *Manager) RestorePatrolCalibration(ctx context.Context, streamID string, version int) (bool, error) {
	latest, err := m.latestCalibrationVersion(ctx, streamID)
	if err != nil || latest != version || version <= 0 {
		return true, err
	}
	if err := m.st.MarkLatestCalibrationPending(ctx, streamID); err != nil {
		return true, err
	}
	return m.applyCalibration(ctx, streamID, version)
}

func (m *Manager) applyCalibration(ctx context.Context, streamID string, patrolVersion int) (pending bool, result error) {
	unlock := m.lockCalibration(streamID)
	defer unlock()
	if patrolVersion == 0 {
		if blocked, err := m.st.PatrolViewBlocked(ctx, streamID, 0); blocked || err != nil {
			return true, err
		}
	}
	pending, err := m.pendingCalibration(ctx, streamID)
	if err != nil || !pending {
		return pending || err != nil, err
	}
	defer func() {
		if result != nil {
			// Another manager may have completed its reset while this attempt was
			// in flight. Failed/late attempts must leave recoverable work, too.
			persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			logStreamStateError("retain_calibration_pending", streamID, m.st.MarkLatestCalibrationPending(persistCtx, streamID))
		}
	}()
	for attempt := 0; attempt < 3; attempt++ {
		version, err := m.latestCalibrationVersion(ctx, streamID)
		if err != nil {
			return true, err
		}
		if patrolVersion > 0 && version != patrolVersion {
			return true, nil
		}
		logStreamStateError("mirror_calibration_pending", streamID, m.mirrorPendingCalibration(ctx, streamID, version))
		off, err := m.analysisOff(ctx, streamID)
		if err != nil {
			return true, fmt.Errorf("read analysis state: %w", err)
		}
		if off {
			return true, nil
		}
		if m.analyzerClient == nil {
			return true, fmt.Errorf("analyzer client unavailable")
		}
		sessionID := m.activeAnalyzerSessionID(ctx, streamID)
		if sessionID == "" {
			return true, fmt.Errorf("active analyzer session is unavailable")
		}
		if err := m.verifyAnalyzerSession(ctx, streamID, sessionID); err != nil {
			return true, fmt.Errorf("verify analyzer session: %w", err)
		}
		rCtx, rCancel := context.WithTimeout(ctx, 5*time.Second)
		started := time.Now()
		ack, err := m.analyzerClient.ResetSession(rCtx, &analyzerv1.ResetSessionRequest{
			StreamId: streamID, SessionId: sessionID, CalibrationVersion: int32(version),
		})
		rCancel()
		logStreamRPC("analyzer.ResetSession", streamID, sessionID, started, err)
		if err != nil {
			return true, fmt.Errorf("analyzer.ResetSession: %w", err)
		}
		if ack == nil {
			return true, fmt.Errorf("analyzer.ResetSession returned an empty response")
		}
		if err := m.verifyAnalyzerSession(ctx, streamID, sessionID); err != nil {
			return true, fmt.Errorf("confirm analyzer reset: %w", err)
		}
		latest, err := m.latestCalibrationVersion(ctx, streamID)
		if err != nil {
			return true, err
		}
		if latest != version {
			continue
		}
		return m.clearPendingCalibration(ctx, streamID, version)
	}
	return true, fmt.Errorf("calibration changed during reset; retry remains pending")
}

func (m *Manager) completeCalibrationAfterOpen(ctx context.Context, streamID, sessionID string, openedVersion int) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
	defer cancel()
	unlock := m.lockCalibration(streamID)
	defer unlock()
	if blocked, err := m.st.PatrolViewBlocked(ctx, streamID, 0); blocked || err != nil {
		return
	}
	latest, err := m.latestCalibrationVersion(ctx, streamID)
	if err != nil {
		logStreamStateError("read_calibration_version", streamID, err)
		return
	}
	if latest > openedVersion {
		// A delayed open can replace a newer session even after its reset was
		// acknowledged. Recreate durable work for the current database version.
		logStreamStateError("update_calibration_pending", streamID, m.st.MarkLatestCalibrationPending(ctx, streamID))
		return
	}
	pending, err := m.pendingCalibration(ctx, streamID)
	if err != nil || !pending || m.IsAnalysisOff(ctx, streamID) || m.analyzerClient == nil {
		logStreamStateError("probe_calibration_pending", streamID, err)
		return
	}
	if err := m.verifyAnalyzerSession(ctx, streamID, sessionID); err != nil {
		logStreamStateError("confirm_calibration_open", streamID, err)
		return
	}
	if err := m.mirrorPendingCalibration(ctx, streamID, latest); err != nil {
		logStreamStateError("mirror_calibration_pending", streamID, err)
		return
	}
	_, err = m.clearPendingCalibration(ctx, streamID, latest)
	logStreamStateError("clear_calibration_pending", streamID, err)
}

// RPC error messages may contain camera URLs or credentials; the status code
// and operation identify the failing boundary without exposing that message.
func logStreamRPC(operation, streamID, sessionID string, started time.Time, err error) {
	log.Printf("[stream] rpc operation=%s stream_id=%q session_id=%q code=%s elapsed_ms=%d", operation, streamID, sessionID, status.Code(err), time.Since(started).Milliseconds())
}

func logStreamStateError(operation, streamID string, err error) {
	if err != nil {
		log.Printf("[stream] state update failed operation=%s stream_id=%q reason=%q", operation, streamID, store.ConnectionFailureReason(err))
	}
}

func (m *Manager) logProbe(operation, streamID string, err error) {
	key := "stream." + operation
	fields := fmt.Sprintf("[stream] operation=%s stream_id=%q", operation, safeStreamID(streamID))
	if err != nil {
		m.failures.Failed(key, fields, store.ConnectionFailureReason(err))
		return
	}
	m.failures.Recovered(key, fields)
}

func safeStreamID(streamID string) string {
	if len(streamID) > 128 {
		return "<redacted>"
	}
	for _, c := range streamID {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return "<redacted>"
		}
	}
	return streamID
}

func (m *Manager) enabledDetectors(ctx context.Context) []string {
	raw, err := m.st.GetSetting(ctx, "notifications")
	if err == nil {
		var parsed struct {
			EnabledDetectors []string `json:"enabled_detectors"`
		}
		if json.Unmarshal([]byte(raw), &parsed) == nil && parsed.EnabledDetectors != nil {
			return parsed.EnabledDetectors
		}
	}
	return []string{"person", "pet", "pose", "fire", "smoke", "audio", "stgcn"}
}
