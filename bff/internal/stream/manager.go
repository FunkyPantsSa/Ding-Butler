package stream

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	analyzerv1 "github.com/ding-butler/mi-butler/api/gen/go/analyzer/v1"
	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/redis/go-redis/v9"
)

type Manager struct {
	st              *store.Store
	rdb             *redis.Client
	mediaClient     mediav1.MediaServiceClient
	analyzerClient  analyzerv1.AnalyzerServiceClient
	sourceMu        sync.RWMutex
	analyzerSources map[string]string
}

func NewManager(st *store.Store, rdb *redis.Client, mediaClient mediav1.MediaServiceClient, analyzerClient analyzerv1.AnalyzerServiceClient) *Manager {
	return &Manager{
		st:              st,
		rdb:             rdb,
		mediaClient:     mediaClient,
		analyzerClient:  analyzerClient,
		analyzerSources: make(map[string]string),
	}
}

func (m *Manager) BootstrapStreams(ctx context.Context) {
	streams, err := m.st.ListStreams(ctx)
	if err != nil {
		return
	}
	for _, st := range streams {
		if st.Enabled {
			if err := m.StartStream(ctx, st); err != nil {
				log.Printf("[stream] bootstrap %s failed: %v", st.ID, err)
			}
		}
	}
}

func (m *Manager) StartStream(ctx context.Context, st store.Stream) error {
	if m.IsAnalysisOff(ctx, st.ID) {
		_, err := m.ensureMediaStream(ctx, st)
		return err
	}
	sessID, err := m.openAnalyzerSession(ctx, st)
	if err != nil {
		return err
	}
	if m.rdb != nil {
		_ = m.rdb.Set(ctx, "stream:session:"+st.ID, sessID, 2*time.Minute).Err()
		_ = m.rdb.Set(ctx, "stream:lease:"+st.ID, "bff-init", 30*time.Second).Err()
	}
	return nil
}

// openAnalyzerSession ensures the stream is known to media, picks the current
// calibration version, opens an analyzer session and returns the session id.
func (m *Manager) ensureMediaStream(ctx context.Context, st store.Stream) (string, error) {
	internalURL := st.InternalRTSPURL
	if m.mediaClient != nil {
		mCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		info, err := m.mediaClient.EnsureStream(mCtx, &mediav1.EnsureStreamRequest{
			StreamId:   st.ID,
			Name:       st.Name,
			SourceUrl:  st.InternalRTSPURL,
			MiDeviceId: st.MiDeviceID,
		})
		cancel()
		if err != nil {
			return "", fmt.Errorf("media.EnsureStream: %w", err)
		}
		internalURL = info.InternalRtspUrl
	}
	return internalURL, nil
}

func (m *Manager) openAnalyzerSession(ctx context.Context, st store.Stream) (string, error) {
	internalURL, err := m.ensureMediaStream(ctx, st)
	if err != nil {
		return "", err
	}
	m.sourceMu.Lock()
	m.analyzerSources[st.ID] = internalURL
	m.sourceMu.Unlock()
	return m.openAnalyzerAtSource(ctx, st, internalURL)
}

func (m *Manager) openAnalyzerAtSource(ctx context.Context, st store.Stream, internalURL string) (string, error) {

	calVer := 1
	if cal, err := m.st.GetLatestCalibration(ctx, st.ID); err == nil {
		calVer = cal.Version
	}

	sessID := fmt.Sprintf("sess_%s_%d", st.ID, time.Now().UnixNano())
	if m.analyzerClient != nil {
		enabled := m.enabledDetectors(ctx)
		detectorConfig, _ := json.Marshal(map[string]any{
			"confidence_threshold": m.st.ConfidenceThreshold(ctx),
			"enabled_detectors":    enabled,
		})
		aCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		_, err := m.analyzerClient.OpenSession(aCtx, &analyzerv1.OpenSessionRequest{
			SessionId:          sessID,
			StreamId:           st.ID,
			InternalRtspUrl:    internalURL,
			CalibrationVersion: int32(calVer),
			TargetFps:          int32(m.analysisFPS(ctx)),
			EnabledDetectors:   enabled,
			DetectorConfigJson: detectorConfig,
		})
		cancel()
		if err != nil {
			return "", fmt.Errorf("analyzer.OpenSession: %w", err)
		}
	}
	return sessID, nil
}

// ReloadAnalysis replaces only an already-running analyzer session. Its source
// was resolved during startup, so live playback and recording are untouched.
func (m *Manager) ReloadAnalysis(ctx context.Context, st store.Stream) error {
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
	sessID, err := m.openAnalyzerAtSource(ctx, st, source)
	if err != nil {
		return err
	}
	if m.rdb != nil {
		if err := m.rdb.Set(ctx, "stream:session:"+st.ID, sessID, 2*time.Minute).Err(); err != nil {
			return fmt.Errorf("save analyzer session: %w", err)
		}
		if err := m.rdb.Set(ctx, "stream:lease:"+st.ID, "bff-init", 30*time.Second).Err(); err != nil {
			return fmt.Errorf("save analyzer lease: %w", err)
		}
	}
	return nil
}

// analysisFPS returns the configured analysis frame rate (frames per second)
// from the "notifications" settings JSON, clamped to the 1..15 range.
// Missing or non-numeric values default to 5.
func (m *Manager) analysisFPS(ctx context.Context) int {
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

// StopAnalysis closes the analyzer session for a stream and marks the stream
// as "analysis off" so the lease patrol does not rebuild it.
func (m *Manager) StopAnalysis(ctx context.Context, streamID string) {
	if m.analyzerClient != nil {
		aCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		_, _ = m.analyzerClient.CloseSession(aCtx, &analyzerv1.CloseSessionRequest{StreamId: streamID})
		cancel()
	}
	if m.rdb != nil {
		_ = m.rdb.Del(ctx, "stream:session:"+streamID, "stream:lease:"+streamID).Err()
		_ = m.rdb.Set(ctx, "stream:analysis:off:"+streamID, "1", 0).Err()
	}
}

// StartAnalysis re-opens the analyzer session for a stream and clears the
// "analysis off" marker.
func (m *Manager) StartAnalysis(ctx context.Context, st store.Stream) error {
	sessID, err := m.openAnalyzerSession(ctx, st)
	if err != nil {
		return err
	}
	if m.rdb != nil {
		_ = m.rdb.Set(ctx, "stream:session:"+st.ID, sessID, 2*time.Minute).Err()
		_ = m.rdb.Set(ctx, "stream:lease:"+st.ID, "bff-init", 30*time.Second).Err()
		_ = m.rdb.Del(ctx, "stream:analysis:off:"+st.ID).Err()
	}
	return nil
}

// IsAnalysisOff reports whether analysis was explicitly stopped for the stream.
func (m *Manager) IsAnalysisOff(ctx context.Context, streamID string) bool {
	if m.rdb == nil {
		return false
	}
	n, err := m.rdb.Exists(ctx, "stream:analysis:off:"+streamID).Result()
	return err == nil && n > 0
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
	return err == nil && n > 0
}

func (m *Manager) StopStream(ctx context.Context, streamID string) {
	m.sourceMu.Lock()
	delete(m.analyzerSources, streamID)
	m.sourceMu.Unlock()
	if m.analyzerClient != nil {
		aCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		_, _ = m.analyzerClient.CloseSession(aCtx, &analyzerv1.CloseSessionRequest{StreamId: streamID})
		cancel()
	}
	if m.mediaClient != nil {
		mCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		_, _ = m.mediaClient.RemoveStream(mCtx, &mediav1.RemoveStreamRequest{StreamId: streamID})
		cancel()
	}
	if m.rdb != nil {
		_ = m.rdb.Del(ctx, "stream:lease:"+streamID, "stream:session:"+streamID, "stream:calibration:stale:"+streamID, "stream:analysis:off:"+streamID).Err()
	}
}

func (m *Manager) RunRetentionCleaner(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if m.rdb != nil {
				ok, err := m.rdb.SetNX(ctx, "lock:retention_clean", "1", 10*time.Minute).Result()
				if err == nil && !ok {
					continue
				}
			}
			retainDays := m.st.RetentionDays(ctx)
			cutoff := time.Now().Add(-time.Duration(retainDays) * 24 * time.Hour).UnixMilli()
			if deleted, err := m.st.PurgeRetentionData(ctx, cutoff); err != nil {
				log.Printf("[retention] cleanup failed: %v", err)
			} else {
				for table, count := range deleted {
					if count > 0 {
						log.Printf("[retention] purged %d %s older than %d days", count, table, retainDays)
					}
				}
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

func (m *Manager) checkLeases(ctx context.Context) {
	if m.rdb == nil {
		return
	}
	// Acquire patrol lock for multi-instance safety
	ok, err := m.rdb.SetNX(ctx, "lock:lease_patrol", "1", 8*time.Second).Result()
	if err == nil && !ok {
		return
	}
	streams, err := m.st.ListStreams(ctx)
	if err != nil {
		return
	}
	for _, st := range streams {
		if !st.Enabled {
			continue
		}
		if m.IsAnalysisOff(ctx, st.ID) {
			continue
		}
		n, err := m.rdb.Exists(ctx, "stream:lease:"+st.ID).Result()
		if err == nil && n == 0 {
			log.Printf("[stream] lease expired for %s, rebuilding session...", st.ID)
			if err := m.StartStream(ctx, st); err != nil {
				log.Printf("[stream] rebuild %s failed: %v", st.ID, err)
			}
		}
	}
}

func (m *Manager) MovePTZ(ctx context.Context, streamID, cmd string, presetID int32, durationSec float32) (bool, string, error) {
	if m.mediaClient == nil {
		return false, "media service unavailable", nil
	}
	mCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ack, err := m.mediaClient.PTZ(mCtx, &mediav1.PTZRequest{
		StreamId:    streamID,
		Command:     cmd,
		PresetId:    presetID,
		DurationSec: durationSec,
		Speed:       0.5,
	})
	if err != nil {
		return false, "", err
	}
	if ack.Ok {
		if m.rdb != nil {
			_ = m.rdb.Set(ctx, "stream:calibration:stale:"+streamID, "1", 0).Err()
		}
		if m.analyzerClient != nil {
			aCtx, aCancel := context.WithTimeout(ctx, 5*time.Second)
			_, _ = m.analyzerClient.ResetSession(aCtx, &analyzerv1.ResetSessionRequest{StreamId: streamID})
			aCancel()
		}
	}
	return ack.Ok, ack.Message, nil
}

func (m *Manager) IsCalibrationStale(ctx context.Context, streamID string) bool {
	if m.rdb == nil {
		return false
	}
	v, err := m.rdb.Get(ctx, "stream:calibration:stale:"+streamID).Result()
	return err == nil && v == "1"
}

func (m *Manager) ClearCalibrationStale(ctx context.Context, streamID string, newVersion int) {
	if m.rdb != nil {
		_ = m.rdb.Del(ctx, "stream:calibration:stale:"+streamID).Err()
	}
	if m.analyzerClient != nil {
		aCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, _ = m.analyzerClient.ResetSession(aCtx, &analyzerv1.ResetSessionRequest{
			StreamId:           streamID,
			CalibrationVersion: int32(newVersion),
		})
		cancel()
	}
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
