package stream

import (
	"context"
	"testing"
	"time"

	analyzerv1 "github.com/ding-butler/mi-butler/api/gen/go/analyzer/v1"
	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func TestPatrolKeepsCalibrationPendingAcrossBackgroundResetAndReopen(t *testing.T) {
	analyzer := &calibrationRetryAnalyzer{}
	manager, st, _ := durableCalibrationManager(t, analyzer)
	ctx := context.Background()
	camera := store.Stream{ID: "patrol-cal", Name: "Patrol camera", Enabled: true, Mode: "home", InternalRTSPURL: "xiaomi://fixture@192.0.2.21?did=scene"}
	if err := st.UpsertStream(ctx, camera); err != nil {
		t.Fatal(err)
	}
	cal, err := st.SaveCalibrationForApply(ctx, camera.ID, 0, 640, 360, map[string]any{}, "fixture-base")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StartStream(ctx, camera); err != nil {
		t.Fatal(err)
	}
	device, binding := store.PatrolBinding(camera.InternalRTSPURL)
	_, err = st.SavePatrolPlan(ctx, store.PatrolPlan{
		StreamID: camera.ID, DeviceKey: device, SourceHash: binding, ProviderBinding: "bridge",
		Home:   store.PatrolPosition{Provider: "onvif", Token: "test-home"},
		Points: []store.PatrolPosition{{Provider: "onvif", Token: "test-door"}}, Interval: 60, Settle: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if _, err := st.QueuePatrol(ctx, camera.ID, "cal-test", now); err != nil {
		t.Fatal(err)
	}
	run, err := st.ClaimPatrol(ctx, "cal-worker", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PatrolStep(ctx, run, "capturing", 0, []store.PatrolWindow{{StreamID: camera.ID, Version: cal.Version, Eligible: true}}); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkLatestCalibrationPending(ctx, camera.ID); err != nil {
		t.Fatal(err)
	}
	if pending, err := manager.applyPendingCalibration(ctx, camera.ID); err != nil || !pending || analyzer.resets != 0 {
		t.Fatalf("background retry applied the old view: pending=%v resets=%d err=%v", pending, analyzer.resets, err)
	}
	if err := manager.StartStream(ctx, camera); err != nil {
		t.Fatal(err)
	}
	if pending, err := st.CalibrationPending(ctx, camera.ID); err != nil || !pending || !manager.IsCalibrationStale(ctx, camera.ID) {
		t.Fatalf("session reopen cleared pending calibration: %v %v", pending, err)
	}
	analyzer.resetHook = func(req *analyzerv1.ResetSessionRequest) {
		if int(req.GetCalibrationVersion()) != cal.Version {
			t.Fatalf("restored wrong version: %v", req)
		}
		if !manager.IsCalibrationStale(ctx, camera.ID) {
			t.Fatal("region rules resumed before analyzer confirmation")
		}
	}
	if err := st.PatrolStep(ctx, run, "returning", -1, nil); err != nil {
		t.Fatal(err)
	}
	if pending, err := manager.RestorePatrolCalibration(ctx, camera.ID, cal.Version); err != nil || pending || analyzer.resets != 1 {
		t.Fatalf("return could not restore known calibration: pending=%v resets=%d err=%v", pending, analyzer.resets, err)
	}
	if !manager.IsCalibrationStale(ctx, camera.ID) {
		t.Fatal("region rules resumed before the fenced window was closed")
	}
	if _, err := st.SaveCalibrationForApply(ctx, camera.ID, 0, 640, 360, map[string]any{}, "edited-base"); err != nil {
		t.Fatal(err)
	}
	if err := st.ClosePatrolWindow(ctx, run, camera.ID, cal.Version); err == nil {
		t.Fatal("outdated verification resumed region rules after an edit")
	}
	if pending, err := manager.RestorePatrolCalibration(ctx, camera.ID, cal.Version); err != nil || !pending || analyzer.resets != 1 {
		t.Fatalf("outdated version was applied: pending=%v resets=%d err=%v", pending, analyzer.resets, err)
	}
}
