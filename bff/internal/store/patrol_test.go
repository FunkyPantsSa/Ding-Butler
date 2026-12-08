package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/migrations"
)

func patrolTestPlan(t *testing.T, s *Store, stream, source string) PatrolPlan {
	t.Helper()
	ctx := context.Background()
	if err := s.UpsertStream(ctx, Stream{ID: stream, Name: stream, Enabled: true, Mode: "home", InternalRTSPURL: source}); err != nil {
		t.Fatal(err)
	}
	device, binding := PatrolBinding(source)
	p, err := s.SavePatrolPlan(ctx, PatrolPlan{StreamID: stream, DeviceKey: device, SourceHash: binding, ProviderBinding: "provider",
		Enabled: true, Interval: 60, Settle: 1, Home: PatrolPosition{Provider: "onvif", Token: "test-home", Name: "home"},
		Points: []PatrolPosition{{Provider: "onvif", Token: "test-gate", Name: "gate"}}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPatrolDurableLeaseAndDeduplication(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "patrol.db")
	first, err := Open(path, migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := Open(path, migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	p := patrolTestPlan(t, first, "front", "xiaomi://demo@192.0.2.1?did=parent&subdid=physical")
	alias := patrolTestPlan(t, first, "front-low", "xiaomi://demo@192.0.2.1?did=other-parent&subdid=physical&subtype=1")
	now := time.Now().UnixMilli()
	result := make([]string, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, s := range []*Store{first, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result[i], errs[i] = s.QueuePatrol(ctx, p.StreamID, "idem-0001", now)
		}()
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || result[0] == "" || result[0] != result[1] {
		t.Fatalf("manual idempotency: ids=%v errors=%v", result, errs)
	}
	id := result[0]
	if joined, err := second.QueuePatrol(ctx, p.StreamID, "joined-001", now); err != nil || joined != id {
		t.Fatalf("active run %q: %v", joined, err)
	}
	if _, err := second.QueuePatrol(ctx, alias.StreamID, "alias-0001", now); !errors.Is(err, ErrPatrolConflict) {
		t.Fatalf("physical alias was allowed to move: %v", err)
	}
	skipped, err := second.QueuePatrol(ctx, alias.StreamID, "", alias.NextAt+600000)
	if err != nil {
		t.Fatal(err)
	}
	if run, err := first.PatrolRun(ctx, alias.StreamID, skipped); err != nil || run.Reason != "device_busy" || run.Phase != "done" {
		t.Fatalf("scheduled skip: %+v %v", run, err)
	}
	if duplicate, err := second.QueuePatrol(ctx, alias.StreamID, "", alias.NextAt+600000); err != nil || duplicate != "" {
		t.Fatalf("scheduled backlog was replayed: %q %v", duplicate, err)
	}

	now = time.Now().UnixMilli()
	fences := make([]PatrolRun, 2)
	for i, s := range []*Store{first, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fences[i], errs[i] = s.ClaimPatrol(ctx, []string{"first", "second"}[i], now)
		}()
	}
	wg.Wait()
	var current PatrolRun
	for i, err := range errs {
		if err == nil {
			if current.ID != "" {
				t.Fatal("two workers acquired one round")
			}
			current = fences[i]
		} else if !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
	}
	if current.ID != id {
		t.Fatalf("unclaimed round: %+v", current)
	}
	if err := first.PatrolStep(ctx, current, "capturing", 0, []PatrolWindow{{StreamID: p.StreamID, Version: 1, Eligible: true}}); err != nil {
		t.Fatal(err)
	}
	if err := second.StopPatrol(ctx, p.StreamID, id); err != nil {
		t.Fatal(err)
	}
	if err := first.PatrolStep(ctx, current, "capturing", 1, nil); !errors.Is(err, ErrPatrolConflict) {
		t.Fatalf("stop didn't fence next move: %v", err)
	}
	if _, err := first.db.ExecContext(ctx, `UPDATE patrol_runs SET lease_until=0 WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	recovered, err := second.ClaimPatrol(ctx, "recovery", time.Now().UnixMilli())
	if err != nil || recovered.Epoch <= current.Epoch || recovered.Phase != "capturing" {
		t.Fatalf("recovery did not fence expired worker: %+v %v", recovered, err)
	}
	if err := first.PatrolStep(ctx, current, "returning", -1, nil); !errors.Is(err, ErrPatrolConflict) {
		t.Fatalf("expired worker could return: %v", err)
	}
	if err := second.FinishPatrol(ctx, recovered, "unconfirmed", "view_stale", "return_unconfirmed"); err != nil {
		t.Fatal(err)
	}
	if reused, err := first.QueuePatrol(ctx, p.StreamID, "joined-001", time.Now().UnixMilli()); err != nil || reused != id {
		t.Fatalf("joined key didn't survive completion: %q %v", reused, err)
	}
	if stale, err := first.PatrolViewBlocked(ctx, p.StreamID, 0); err != nil || !stale {
		t.Fatalf("failed return cleared spatial gate: %t %v", stale, err)
	}
	if err := first.ResolvePatrolWindows(ctx, p.StreamID, now-1000); err != nil {
		t.Fatal(err)
	}
	if stale, err := first.PatrolViewBlocked(ctx, p.StreamID, 0); err != nil || !stale {
		t.Fatalf("calibration observed during patrol cleared the gate: %t %v", stale, err)
	}
	if err := first.ResolvePatrolWindows(ctx, p.StreamID, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if stale, err := first.PatrolViewBlocked(ctx, p.StreamID, time.Now().UnixMilli()+1000); err != nil || stale {
		t.Fatalf("explicit calibration left view stale: %t %v", stale, err)
	}
	var started int64
	if err := first.db.QueryRowContext(ctx, `SELECT started_at FROM patrol_windows WHERE run_id=? AND stream_id=?`, id, p.StreamID).Scan(&started); err != nil {
		t.Fatal(err)
	}
	if stale, err := first.PatrolViewBlocked(ctx, p.StreamID, started); err != nil || !stale {
		t.Fatalf("late observation was allowed: %t %v", stale, err)
	}
}

func TestPatrolReferenceVersionsAndMediaPins(t *testing.T) {
	s, err := Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	plan := patrolTestPlan(t, s, "cam", "xiaomi://demo@192.0.2.1?did=physical")
	id, err := s.QueuePatrol(ctx, plan.StreamID, "manual-01", time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.ClaimPatrol(ctx, "worker", time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	ref := PatrolFrameRef(id, 0)
	if err := s.InsertMediaRef(ctx, MediaRef{RefID: ref, StreamID: plan.StreamID, Kind: "patrol_protected", Path: "images/patrol/fixture.jpg", CreatedAt: 123}); err != nil {
		t.Fatal(err)
	}
	if err := s.SavePatrolCapture(ctx, run, PatrolPoint{Ordinal: 0, ImageRef: ref, Capture: "captured", Vision: "awaiting_confirmation", ModelState: "off", Frame: PatrolFrame{CapturedAt: 123}}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishPatrol(ctx, run, "awaiting_confirmation", "", ""); err != nil {
		t.Fatal(err)
	}
	getKind := func() string {
		t.Helper()
		row, err := s.GetMediaRef(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		return row.Kind
	}
	if getKind() != "patrol" {
		t.Fatal("history image became permanently protected before user confirmation")
	}
	if err := s.ConfirmPatrolView(ctx, plan.StreamID, id, 0); err != nil {
		t.Fatal(err)
	}
	if getKind() != "patrol_protected" {
		t.Fatal("confirmed view is eligible for cleanup")
	}
	originalVersion := plan.Points[0].Version
	now := time.Now().UnixMilli()
	mismatchID, err := s.QueuePatrol(ctx, plan.StreamID, "manual-02", now)
	if err != nil {
		t.Fatal(err)
	}
	mismatch, err := s.ClaimPatrol(ctx, "worker", now)
	if err != nil {
		t.Fatal(err)
	}
	mismatchRef := PatrolFrameRef(mismatchID, 0)
	if err := s.InsertMediaRef(ctx, MediaRef{RefID: mismatchRef, StreamID: plan.StreamID, Kind: "patrol_protected", Path: "images/patrol/mismatch.jpg"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SavePatrolCapture(ctx, mismatch, PatrolPoint{Ordinal: 0, ImageRef: mismatchRef, PreviousRef: ref,
		Capture: "captured", Vision: "unclear", ModelState: "off", Reason: "position_unconfirmed",
		Frame: PatrolFrame{CapturedAt: 456}, Comparison: PatrolComparison{Reason: "infrared_switch"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishPatrol(ctx, mismatch, "verified", "", ""); err != nil {
		t.Fatal(err)
	}
	detail, err := s.PatrolRun(ctx, plan.StreamID, mismatchID)
	if err != nil || len(detail.Points) != 2 || detail.Points[1].PreviousRef != ref || detail.Points[1].ImageRef != mismatchRef ||
		detail.Summary.Captured != 1 || detail.Summary.Failed != 1 {
		t.Fatalf("unmatched photo and verified view were not retained: %+v, %v", detail, err)
	}
	if _, err := s.ClaimPatrolAnalysis(ctx, "compare", false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unmatched photo entered comparison: %v", err)
	}
	if baseline, err := s.PatrolReference(ctx, plan.StreamID, originalVersion); err != nil || baseline.Latest != ref {
		t.Fatalf("unmatched photo changed the baseline: %+v, %v", baseline, err)
	}
	if err := s.ConfirmPatrolView(ctx, plan.StreamID, mismatchID, 0); err != nil {
		t.Fatal(err)
	}
	reference, err := s.PatrolReference(ctx, plan.StreamID, originalVersion)
	if err != nil || reference.View != ref || reference.Alternate != mismatchRef || reference.Latest != mismatchRef {
		t.Fatalf("alternate replaced the standard or was not adopted as the latest: %+v %v", reference, err)
	}
	plan.Points[0].Region = &BBox{X: .1, Y: .1, W: .5, H: .5}
	edited, err := s.SavePatrolPlan(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	if edited.Points[0].ViewRef != ref || edited.Points[0].Version == originalVersion {
		t.Fatalf("ROI change did not preserve view and rotate the comparison version: %+v", edited.Points[0])
	}
	if baseline, err := s.PatrolReference(ctx, plan.StreamID, edited.Points[0].Version); err != nil || baseline.Latest != "" {
		t.Fatalf("ROI reused old baseline: %+v %v", baseline, err)
	}
	edited.Points[0].Reset = true
	if _, err := s.SavePatrolPlan(ctx, edited); err != nil {
		t.Fatal(err)
	}
	if getKind() != "patrol" {
		t.Fatal("old view is still protected after reset")
	}
	if _, err := s.SavePatrolPlan(ctx, plan); !errors.Is(err, ErrPatrolConflict) {
		t.Fatalf("stale revision replaced plan: %v", err)
	}
}

func TestPatrolHistoryIncludesPointSummariesWithoutHome(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	plan := patrolTestPlan(t, st, "front", "xiaomi://demo@192.0.2.1?did=front")
	plan.Points = append(plan.Points, PatrolPosition{Provider: "onvif", Token: "test-porch"}, PatrolPosition{Provider: "onvif", Token: "test-yard"})
	if _, err := st.SavePatrolPlan(ctx, plan); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	id, err := st.QueuePatrol(ctx, plan.StreamID, "test-summary", now)
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.ClaimPatrol(ctx, "summary-test", now)
	if err != nil {
		t.Fatal(err)
	}
	for _, point := range []PatrolPoint{
		{Ordinal: -1, Capture: "captured", Vision: "awaiting_confirmation"},
		{Ordinal: 0, Capture: "captured", Vision: "changed", ModelState: "pending"},
		{Ordinal: 1, Capture: "failed", Vision: "skipped"},
		{Ordinal: 2, Capture: "captured", Vision: "unchanged"},
	} {
		if err := st.SavePatrolCapture(ctx, run, point); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.FinishPatrol(ctx, run, "awaiting_confirmation", "", ""); err != nil {
		t.Fatal(err)
	}
	want := PatrolRunSummary{Captured: 2, Changed: 1, Unchanged: 1, Failed: 1, ReviewPending: 1}
	runs, _, err := st.PatrolHistory(ctx, plan.StreamID, "", "changed", 20)
	if err != nil || len(runs) != 1 {
		t.Fatalf("list changed runs: %+v, %v", runs, err)
	}
	if runs[0].Summary != want || len(runs[0].Points) != 0 {
		t.Fatalf("history should have lightweight point counts: %+v", runs[0])
	}
	detail, err := st.PatrolRun(ctx, plan.StreamID, id)
	if err != nil || detail.Summary != want || len(detail.Points) != 4 {
		t.Fatalf("detail summary diverges: %+v, %v", detail, err)
	}
}
