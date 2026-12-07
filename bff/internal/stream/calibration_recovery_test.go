package stream

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	analyzerv1 "github.com/ding-butler/mi-butler/api/gen/go/analyzer/v1"
	commonv1 "github.com/ding-butler/mi-butler/api/gen/go/common/v1"
	"github.com/ding-butler/mi-butler/bff/internal/miniredis"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

type calibrationRetryAnalyzer struct {
	analyzerv1.AnalyzerServiceClient
	closed     int
	failResets int
	resets     int
	opened     int
	nilAck     bool
	resetHook  func(*analyzerv1.ResetSessionRequest)
	openHook   func(*analyzerv1.OpenSessionRequest) error
	closeHook  func(*analyzerv1.CloseSessionRequest) error
}

func (a *calibrationRetryAnalyzer) OpenSession(_ context.Context, req *analyzerv1.OpenSessionRequest, _ ...grpc.CallOption) (*analyzerv1.SessionAck, error) {
	a.opened++
	if a.openHook != nil {
		if err := a.openHook(req); err != nil {
			return nil, err
		}
	}
	return &analyzerv1.SessionAck{}, nil
}

func (a *calibrationRetryAnalyzer) CloseSession(_ context.Context, request *analyzerv1.CloseSessionRequest, _ ...grpc.CallOption) (*commonv1.Empty, error) {
	a.closed++
	if a.closeHook != nil {
		if err := a.closeHook(request); err != nil {
			return nil, err
		}
	}
	return &commonv1.Empty{}, nil
}

func (a *calibrationRetryAnalyzer) Heartbeat(_ context.Context, req *analyzerv1.HeartbeatRequest, _ ...grpc.CallOption) (*analyzerv1.HeartbeatAck, error) {
	return &analyzerv1.HeartbeatAck{SessionId: req.SessionId, Status: "running"}, nil
}

func (a *calibrationRetryAnalyzer) ResetSession(_ context.Context, req *analyzerv1.ResetSessionRequest, _ ...grpc.CallOption) (*commonv1.Empty, error) {
	a.resets++
	if a.resetHook != nil {
		a.resetHook(req)
	}
	if a.nilAck {
		return nil, nil
	}
	if a.failResets > 0 {
		a.failResets--
		return nil, errors.New("temporary analyzer failure")
	}
	return &commonv1.Empty{}, nil
}

func durableCalibrationManager(t *testing.T, analyzer *calibrationRetryAnalyzer) (*Manager, *store.Store, *redis.Client) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "calibration.db"), migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	mini, err := miniredis.Start("127.0.0.1:0")
	if err != nil {
		st.Close()
		t.Fatal(err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = rdb.Close(); mini.Close(); _ = st.Close() })
	return NewManager(st, rdb, &mediaMock{}, analyzer), st, rdb
}

func prepareCalibrationRetry(t *testing.T, m *Manager, st *store.Store, analyzer *calibrationRetryAnalyzer) int {
	t.Helper()
	ctx := context.Background()
	cam, err := st.GetStream(ctx, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveCalibrationForApply(ctx, cam.ID, 0, 640, 360, map[string]any{}, ""); err != nil {
		t.Fatal(err)
	}
	if err := m.StartStream(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	analyzer.failResets = 1
	cal, err := st.SaveCalibrationForApply(ctx, cam.ID, 0, 640, 360, map[string]any{}, "")
	if err != nil {
		t.Fatal(err)
	}
	m.ClearCalibrationStale(ctx, cam.ID, cal.Version)
	return cal.Version
}

func TestCalibrationResetFailureIsRetriedWithHealthyLease(t *testing.T) {
	m, st, rdb := durableCalibrationManager(t, &calibrationRetryAnalyzer{})
	ctx := context.Background()
	analyzer := m.analyzerClient.(*calibrationRetryAnalyzer)
	version := prepareCalibrationRetry(t, m, st, analyzer)
	if !m.AnalysisActive(ctx, "cam1") {
		t.Fatal("test setup did not retain a healthy lease")
	}
	if got, err := rdb.Get(ctx, "stream:calibration:pending:cam1").Result(); err != nil || got != strconv.Itoa(version) {
		t.Fatalf("failed reset must retain durable pending version 2, got %q err=%v", got, err)
	}
	if got, err := rdb.Get(ctx, "stream:calibration:stale:cam1").Result(); err != nil || got != "1" {
		t.Fatalf("failed reset must retain stale marker, got %q err=%v", got, err)
	}
	if err := rdb.Del(ctx, "lock:lease_patrol").Err(); err != nil {
		t.Fatal(err)
	}
	m.checkLeases(ctx)
	if analyzer.resets != 2 {
		t.Fatalf("healthy lease pending calibration was not retried: resets=%d", analyzer.resets)
	}
	if _, err := rdb.Get(ctx, "stream:calibration:pending:cam1").Result(); err != redis.Nil {
		t.Fatalf("successful retry retained pending marker: err=%v", err)
	}
	if _, err := rdb.Get(ctx, "stream:calibration:stale:cam1").Result(); err != redis.Nil {
		t.Fatalf("successful retry retained stale marker: err=%v", err)
	}
}

func TestCalibrationResetPendingSurvivesManagerRestartAndAnalysisOff(t *testing.T) {
	analyzer := &calibrationRetryAnalyzer{}
	m, st, rdb := durableCalibrationManager(t, analyzer)
	ctx := context.Background()
	version := prepareCalibrationRetry(t, m, st, analyzer)
	if err := rdb.Set(ctx, "stream:analysis:off:cam1", "1", 0).Err(); err != nil {
		t.Fatal(err)
	}
	m2 := NewManager(st, rdb, &mediaMock{}, analyzer)
	m2.checkLeases(ctx)
	if analyzer.opened != 1 {
		t.Fatalf("patrol silently reopened analysis while explicitly stopped: opens=%d", analyzer.opened)
	}
	if got, err := st.GetSetting(ctx, "stream:calibration:pending:cam1"); err != nil || got != strconv.Itoa(version) {
		t.Fatalf("restart lost SQL pending calibration: value=%q err=%v", got, err)
	}
	if err := rdb.Del(ctx, "stream:analysis:off:cam1", "lock:lease_patrol").Err(); err != nil {
		t.Fatal(err)
	}
	m3 := NewManager(st, rdb, &mediaMock{}, analyzer)
	m3.checkLeases(ctx)
	if analyzer.opened != 2 {
		t.Fatalf("startup should recover the pending active stream using the saved calibration: opens=%d", analyzer.opened)
	}
	if got, err := rdb.Get(ctx, "stream:calibration:pending:cam1").Result(); err != redis.Nil {
		t.Fatalf("successful startup recovery retained pending marker: got=%q err=%v", got, err)
	}
}

func TestCalibrationResetCanceledRequestLeavesRetryState(t *testing.T) {
	m, st, rdb := durableCalibrationManager(t, &calibrationRetryAnalyzer{failResets: 1})
	ctx := context.Background()
	cam, _ := st.GetStream(ctx, "cam1")
	_, _ = st.SaveCalibrationForApply(ctx, cam.ID, 0, 640, 360, map[string]any{}, "")
	if err := m.StartStream(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	cal, err := st.SaveCalibrationForApply(ctx, cam.ID, 0, 640, 360, map[string]any{}, "")
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	m.ClearCalibrationStale(canceled, cam.ID, cal.Version)
	if got, err := rdb.Get(context.Background(), "stream:calibration:pending:"+cam.ID).Result(); err != nil || got != strconv.Itoa(cal.Version) {
		t.Fatalf("canceled request lost retry marker: got=%q err=%v", got, err)
	}
}

func TestStopAnalysisKeepsCalibrationPendingUntilExplicitStart(t *testing.T) {
	m, st, rdb := durableCalibrationManager(t, &calibrationRetryAnalyzer{})
	ctx := context.Background()
	cam, _ := st.GetStream(ctx, "cam1")
	_, _ = st.SaveCalibrationForApply(ctx, cam.ID, 0, 640, 360, map[string]any{}, "")
	if err := m.StartStream(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	m.StopAnalysis(ctx, cam.ID)
	cal, err := st.SaveCalibrationForApply(ctx, cam.ID, 0, 640, 360, map[string]any{}, "")
	if err != nil {
		t.Fatal(err)
	}
	m.ClearCalibrationStale(ctx, cam.ID, cal.Version)
	if !m.IsAnalysisOff(ctx, cam.ID) {
		t.Fatal("saving calibration cleared explicit analysis-off preference")
	}
	if got, err := rdb.Get(ctx, "stream:calibration:pending:"+cam.ID).Result(); err != nil || got != strconv.Itoa(cal.Version) {
		t.Fatalf("stopped analysis must retain pending calibration: got=%q err=%v", got, err)
	}
	if analyzer := m.analyzerClient.(*calibrationRetryAnalyzer); analyzer.resets != 0 {
		t.Fatalf("stopped analysis must not reset/start an analyzer session: resets=%d", analyzer.resets)
	}
	if err := m.StartAnalysis(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	if _, err := rdb.Get(ctx, "stream:calibration:pending:"+cam.ID).Result(); err != redis.Nil {
		t.Fatalf("explicit StartAnalysis did not apply latest calibration: err=%v", err)
	}
}

func TestStopAnalysisRetriesAnUnconfirmedCloseWithoutRestarting(t *testing.T) {
	analyzer := &calibrationRetryAnalyzer{}
	manager, st, rdb := durableCalibrationManager(t, analyzer)
	ctx := context.Background()
	camera, err := st.GetStream(ctx, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StartStream(ctx, *camera); err != nil {
		t.Fatal(err)
	}
	sessionID := manager.activeAnalyzerSessionID(ctx, camera.ID)
	analyzer.closeHook = func(request *analyzerv1.CloseSessionRequest) error {
		if request.GetSessionId() != sessionID {
			t.Errorf("close targeted %s, want %s", request.GetSessionId(), sessionID)
		}
		if analyzer.closed == 1 {
			return errors.New("analyzer temporarily unavailable")
		}
		return nil
	}
	if err := manager.StopAnalysis(ctx, camera.ID); err == nil || !manager.IsAnalysisOff(ctx, camera.ID) {
		t.Fatalf("unconfirmed close should retain the stop preference: %v", err)
	}
	manager.checkLeases(ctx)
	if analyzer.closed != 2 || analyzer.opened != 1 || !manager.mediaReady[camera.ID] {
		t.Fatalf("patrol did not retry only analysis, close=%d open=%d", analyzer.closed, analyzer.opened)
	}
	if exists, err := rdb.Exists(ctx, "stream:lease:"+camera.ID).Result(); err != nil || exists != 0 {
		t.Fatalf("closed session still holds a lease: %d %v", exists, err)
	}
}

func TestScheduledPauseClosesAnalysisAndHonorsManualStopOnResume(t *testing.T) {
	for _, manual := range []bool{false, true} {
		a := &calibrationRetryAnalyzer{}
		m, st, rdb := durableCalibrationManager(t, a)
		ctx := context.Background()
		cam, _ := st.GetStream(ctx, "cam1")
		if err := m.StartStream(ctx, *cam); err != nil {
			t.Fatal(err)
		}
		local := time.Now().In(time.FixedZone("UTC+8", 8*60*60))
		window := fmt.Sprintf(`{"quiet_hours":{"mode":"pause_analysis","start":"%s","end":"%s"}}`, local.Add(-time.Hour).Format("15:04"), local.Add(time.Hour).Format("15:04"))
		if err := st.PutSetting(ctx, "notifications", window); err != nil {
			t.Fatal(err)
		}
		m.checkLeases(ctx)
		if m.activeAnalyzerSessionID(ctx, cam.ID) != "" || !m.mediaReady[cam.ID] || a.closed != 1 {
			t.Fatal("scheduled pause failed to release analysis and retain recorder")
		}
		if manual {
			m.StopAnalysis(ctx, cam.ID)
		}
		if err := st.PutSetting(ctx, "notifications", `{}`); err != nil {
			t.Fatal(err)
		}
		if err := rdb.Del(ctx, "lock:lease_patrol").Err(); err != nil {
			t.Fatal(err)
		}
		m.checkLeases(ctx)
		if (m.activeAnalyzerSessionID(ctx, cam.ID) != "") == manual {
			t.Fatalf("manual=%t session restore incorrect", manual)
		}
	}
}
