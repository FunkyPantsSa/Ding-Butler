package stream

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"testing"

	analyzerv1 "github.com/ding-butler/mi-butler/api/gen/go/analyzer/v1"
	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func savePendingCalibration(t *testing.T, st *store.Store) *store.Calibration {
	t.Helper()
	cal, err := st.SaveCalibrationForApply(context.Background(), "cam1", 0, 640, 360, map[string]any{}, "")
	if err != nil {
		t.Fatal(err)
	}
	return cal
}

func assertSQLCalibrationPending(t *testing.T, st *store.Store, version int) {
	t.Helper()
	value, err := st.GetSetting(context.Background(), store.CalibrationPendingKey("cam1"))
	if version == 0 {
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("pending work retained: value=%q err=%v", value, err)
		}
		return
	}
	if err != nil || value != strconv.Itoa(version) {
		t.Fatalf("pending version=%q err=%v, want %d", value, err, version)
	}
}

func TestCalibrationConditionalCleanupReportsNewerPendingWork(t *testing.T) {
	m, st, _ := durableCalibrationManager(t, &calibrationRetryAnalyzer{})
	old := savePendingCalibration(t, st)
	newer := savePendingCalibration(t, st)
	// A delayed attempt can still have an older cache mirror while SQL has
	// already committed a newer request from another manager.
	if err := m.mirrorPendingCalibration(context.Background(), "cam1", old.Version); err != nil {
		t.Fatal(err)
	}
	pending, err := m.clearPendingCalibration(context.Background(), "cam1", old.Version)
	if err != nil || !pending {
		t.Fatalf("conditional cleanup claimed activation: pending=%v err=%v", pending, err)
	}
	assertSQLCalibrationPending(t, st, newer.Version)
	if !m.IsCalibrationStale(context.Background(), "cam1") {
		t.Fatal("newer SQL pending was hidden after cache cleanup")
	}
}

func TestCalibrationAppliesNewestVersionSavedDuringReset(t *testing.T) {
	a := &calibrationRetryAnalyzer{}
	m, st, _ := durableCalibrationManager(t, a)
	ctx := context.Background()
	cam, _ := st.GetStream(ctx, "cam1")
	if err := m.StartStream(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	first := savePendingCalibration(t, st)
	var latest *store.Calibration
	var versions []int32
	a.resetHook = func(req *analyzerv1.ResetSessionRequest) {
		versions = append(versions, req.CalibrationVersion)
		if latest == nil {
			latest = savePendingCalibration(t, st)
		}
	}
	pending, err := m.ClearCalibrationStale(ctx, "cam1", first.Version)
	if err != nil || pending {
		t.Fatalf("latest reset did not finish: pending=%v err=%v", pending, err)
	}
	if len(versions) != 2 || versions[0] != int32(first.Version) || versions[1] != int32(latest.Version) {
		t.Fatalf("reset versions=%v, want [%d %d]", versions, first.Version, latest.Version)
	}
	assertSQLCalibrationPending(t, st, 0)
}

func TestCalibrationUnavailableAnalyzerAndNilAckRemainPending(t *testing.T) {
	for _, mode := range []string{"unavailable", "nil-ack"} {
		t.Run(mode, func(t *testing.T) {
			a := &calibrationRetryAnalyzer{nilAck: mode == "nil-ack"}
			m, st, _ := durableCalibrationManager(t, a)
			ctx := context.Background()
			cam, _ := st.GetStream(ctx, "cam1")
			if err := m.StartStream(ctx, *cam); err != nil {
				t.Fatal(err)
			}
			if mode == "unavailable" {
				m.analyzerClient = nil
			}
			cal := savePendingCalibration(t, st)
			pending, err := m.ClearCalibrationStale(ctx, "cam1", cal.Version)
			if err == nil || !pending {
				t.Fatalf("unconfirmed apply reported success: pending=%v err=%v", pending, err)
			}
			assertSQLCalibrationPending(t, st, cal.Version)
		})
	}
}

func TestCalibrationRedisFailureRetainsDurableWorkForNewManager(t *testing.T) {
	a := &calibrationRetryAnalyzer{}
	m, st, rdb := durableCalibrationManager(t, a)
	ctx := context.Background()
	cam, _ := st.GetStream(ctx, "cam1")
	if err := m.StartStream(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	cal := savePendingCalibration(t, st)
	_ = rdb.Close()
	pending, err := m.ClearCalibrationStale(ctx, "cam1", cal.Version)
	if err == nil || !pending {
		t.Fatalf("Redis failure must be saved/pending: pending=%v err=%v", pending, err)
	}
	assertSQLCalibrationPending(t, st, cal.Version)
	// Recover using SQL and a fresh manager, without relying on any Redis key.
	recovered := NewManager(st, nil, &mediaMock{}, a)
	if err := recovered.StartStream(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	assertSQLCalibrationPending(t, st, 0)
}

func TestCalibrationMissingSessionWithHealthyLeaseRebuilds(t *testing.T) {
	a := &calibrationRetryAnalyzer{}
	m, st, rdb := durableCalibrationManager(t, a)
	ctx := context.Background()
	cam, _ := st.GetStream(ctx, "cam1")
	if err := m.StartStream(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	savePendingCalibration(t, st)
	m.sourceMu.Lock()
	delete(m.analyzerSessions, "cam1")
	m.sourceMu.Unlock()
	if err := rdb.Del(ctx, "stream:session:cam1").Err(); err != nil {
		t.Fatal(err)
	}
	m.checkLeases(ctx)
	if a.opened != 2 {
		t.Fatalf("missing session was not rebuilt despite healthy lease: opens=%d", a.opened)
	}
	assertSQLCalibrationPending(t, st, 0)
}

func TestCalibrationExplicitStopSurvivesRedisMarkerLoss(t *testing.T) {
	a := &calibrationRetryAnalyzer{}
	m, st, rdb := durableCalibrationManager(t, a)
	ctx := context.Background()
	cam, _ := st.GetStream(ctx, "cam1")
	if err := m.StartStream(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	m.StopAnalysis(ctx, "cam1")
	cal := savePendingCalibration(t, st)
	if err := rdb.Del(ctx, "stream:analysis:off:cam1", "stream:calibration:pending:cam1", "stream:calibration:stale:cam1").Err(); err != nil {
		t.Fatal(err)
	}
	recovered := NewManager(st, rdb, &mediaMock{}, a)
	recovered.checkLeases(ctx)
	if !recovered.IsAnalysisOff(ctx, "cam1") || a.opened != 1 {
		t.Fatalf("Redis marker loss restarted stopped analysis: opens=%d", a.opened)
	}
	assertSQLCalibrationPending(t, st, cal.Version)
	if err := recovered.StartAnalysis(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	assertSQLCalibrationPending(t, st, 0)
	if recovered.IsAnalysisOff(ctx, "cam1") {
		t.Fatal("explicit start failed to clear durable stopped preference")
	}
}

func TestAnalyzerOpenUnknownOutcomeRetainsCalibrationWork(t *testing.T) {
	a := &calibrationRetryAnalyzer{openHook: func(*analyzerv1.OpenSessionRequest) error { return context.DeadlineExceeded }}
	m, st, _ := durableCalibrationManager(t, a)
	ctx := context.Background()
	cam, _ := st.GetStream(ctx, "cam1")
	latest, _ := st.GetLatestCalibration(ctx, "cam1")
	if err := m.StartStream(ctx, *cam); err == nil {
		t.Fatal("uncertain open reported success")
	}
	assertSQLCalibrationPending(t, st, latest.Version)
}

func TestAnalyzerOpenCompletionSurvivesRequestCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &calibrationRetryAnalyzer{openHook: func(*analyzerv1.OpenSessionRequest) error { cancel(); return nil }}
	m, st, _ := durableCalibrationManager(t, a)
	cam, _ := st.GetStream(ctx, "cam1")
	if err := m.StartStream(ctx, *cam); err != nil {
		t.Fatal(err)
	}
	assertSQLCalibrationPending(t, st, 0)
}
