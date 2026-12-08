package store_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func TestPostgresPatrolPipeline(t *testing.T) {
	s := postgresStore(t)
	ctx := context.Background()
	camera := store.Stream{ID: "patrol-pg", Name: "PostgreSQL patrol", Enabled: true, Mode: "home", InternalRTSPURL: "xiaomi://fixture@192.0.2.4?did=pg-patrol"}
	if err := s.UpsertStream(ctx, camera); err != nil {
		t.Fatal(err)
	}
	device, binding := store.PatrolBinding(camera.InternalRTSPURL)
	p, err := s.SavePatrolPlan(ctx, store.PatrolPlan{
		StreamID: camera.ID, DeviceKey: device, SourceHash: binding, ProviderBinding: "provider",
		Enabled: true, Settle: 1, Interval: 60, ComparisonMode: "fixed",
		Home:   store.PatrolPosition{Provider: "onvif", Token: "test-home"},
		Points: []store.PatrolPosition{{Provider: "onvif", Token: "test-door"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var standard string
	for n, request := range []string{"manual-01", "manual-02", "manual-03"} {
		now := time.Now().UnixMilli()
		id, err := s.QueuePatrol(ctx, camera.ID, request, now)
		if err != nil {
			t.Fatal(err)
		}
		run, err := s.ClaimPatrol(ctx, "worker", now)
		if err != nil || run.ID != id {
			t.Fatalf("claim: %+v %v", run, err)
		}
		if err := s.PatrolStep(ctx, run, "capturing", 0, []store.PatrolWindow{{StreamID: camera.ID}}); err != nil {
			t.Fatal(err)
		}
		blocked, err := s.PatrolViewBlocked(ctx, camera.ID, now)
		if err != nil || !blocked {
			t.Fatalf("patrol window: %v %v", blocked, err)
		}
		ref := store.PatrolFrameRef(id, 0)
		if err := s.InsertMediaRef(ctx, store.MediaRef{RefID: ref, StreamID: camera.ID, Kind: "patrol_protected",
			Path: "images/patrol/" + ref + ".jpg", CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		point := store.PatrolPoint{Ordinal: 0, Capture: "captured", Vision: "awaiting_confirmation", ModelState: "off",
			ImageRef: ref, Frame: store.PatrolFrame{CapturedAt: now + 1000*int64(n)}}
		if n > 0 {
			point.Vision = "pending"
		}
		if err := s.SavePatrolCapture(ctx, run, point); err != nil {
			t.Fatal(err)
		}
		if err := s.PatrolStep(ctx, run, "returning", -1, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.ClosePatrolWindow(ctx, run, camera.ID, 0); err != nil {
			t.Fatal(err)
		}
		if err := s.FinishPatrol(ctx, run, "verified", "not_configured", ""); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			if err := s.ConfirmPatrolView(ctx, camera.ID, id, 0); err != nil {
				t.Fatal(err)
			}
			standard = ref
			continue
		}
		task, err := s.ClaimPatrolAnalysis(ctx, "compare", false)
		if err != nil || task.Run.ID != id || task.Point.ImageRef != ref {
			t.Fatalf("comparison claim %+v %v", task, err)
		}
		prev, err := s.PatrolReference(ctx, camera.ID, p.Points[0].Version)
		if err != nil {
			t.Fatal(err)
		}
		if n == 2 && prev.Latest == standard {
			t.Fatal("previous successful photo should be distinct from the fixed standard")
		}
		task.Point.PreviousRef, task.Point.PreviousAt = standard, prev.ViewCapturedAt
		task.Point.Vision, task.Point.ModelState = "changed", "pending"
		if err := s.CompletePatrolAnalysis(ctx, task, "compare", true, false); err != nil {
			t.Fatal(err)
		}
		review, err := s.ClaimPatrolAnalysis(ctx, "model", true)
		if err != nil || review.Point.PreviousRef != standard {
			t.Fatalf("review lost evidence: %+v %v", review, err)
		}
		review.Point.ModelState = "done"
		if err := s.CompletePatrolAnalysis(ctx, review, "model", false, true); err != nil {
			t.Fatal(err)
		}
		runs, cursor, err := s.PatrolHistory(ctx, camera.ID, "", "changed", 1)
		if err != nil || len(runs) != 1 || runs[0].ID != id || (cursor == "") != (n == 1) {
			t.Fatalf("change history: %v %q %v", runs, cursor, err)
		}
	}
	if err := s.DeleteStream(ctx, camera.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PatrolPlan(ctx, camera.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stream deletion retained plan: %v", err)
	}
}
