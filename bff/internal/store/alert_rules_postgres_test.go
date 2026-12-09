package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func TestPostgresAlertRuleRevisionsAndAtomicHandoff(t *testing.T) {
	st := postgresStore(t)
	ctx := context.Background()
	if err := rules.EnsureBuiltins(ctx, st); err != nil {
		t.Fatal(err)
	}
	items, err := rules.ListRules(ctx, st)
	if err != nil || len(items) != 18 {
		t.Fatal(items, err)
	}
	def := rules.Definition{SchemaVersion: 1, Name: "fire", Enabled: true, Scope: rules.RuleScope{StreamIDs: []string{"cam1"}}, When: rules.RuleTrigger{Event: "detection.match", Entity: rules.RuleEntity{Capability: "FIRE"}}, Then: rules.RuleAction{EventType: "custom_fire", Severity: "high", Channels: "inherit", Deduplication: "rule_camera", CooldownSeconds: 10}}
	r, err := rules.CreateRule(ctx, st, def, "postgres_test")
	if err != nil {
		t.Fatal(err)
	}
	def.Name = "updated"
	if _, err := rules.UpdateRule(ctx, st, r.ID, 1, def, "postgres_test"); err != nil {
		t.Fatal(err)
	}
	if _, err := rules.UpdateRule(ctx, st, r.ID, 1, def, "postgres_test"); !errors.Is(err, rules.ErrRevisionConflict) {
		t.Fatal(err)
	}
	evaluator := rules.NewCustomEvaluator(st)
	for i, id := range []string{"first", "second"} {
		if err := evaluator.Evaluate(ctx, rules.DetectionInput{EventID: id, StreamID: "cam1", Type: "FIRE", Confidence: .9, WallTimeMS: int64(10000 + i*500)}, "home", nil); err != nil {
			t.Fatal(err)
		}
	}
	matches, err := st.ListPendingRuleMatches(ctx, 100)
	if err != nil || len(matches) != 1 {
		t.Fatal(matches, err)
	}
	matchID, now := matches[0].ID, time.Now().UnixMilli()
	if err := st.RecordRuleMatchFailure(ctx, matchID, "delivery_failed", now, now+1000, 0); err != nil {
		t.Fatal(err)
	}
	if due, err := st.ListDeliverableRuleMatches(ctx, now); err != nil || len(due) != 0 {
		t.Fatal(due, err)
	}
	if due, err := st.ListDeliverableRuleMatches(ctx, now+1000); err != nil || len(due) != 1 || due[0].Attempts != 1 {
		t.Fatal(due, err)
	}
	if err := st.RecordRuleMatchFailure(ctx, matchID, "invalid_candidate", now, 0, now); err != nil {
		t.Fatal(err)
	}
	if due, err := st.ListDeliverableRuleMatches(ctx, now+1000); err != nil || len(due) != 0 {
		t.Fatal(due, err)
	}
	if err := st.RetryRuleMatch(ctx, matchID); err != nil {
		t.Fatal(err)
	}
	if due, err := st.ListDeliverableRuleMatches(ctx, now); err != nil || len(due) != 1 || due[0].ID != matchID {
		t.Fatal(due, err)
	}
	failure := errors.New("rollback")
	if err := st.AdvanceRuleRuntime(ctx, "rollback", "", time.Now().UnixMilli(), func(string, int64) (string, *store.RuleMatchRow, error) { return "bad", nil, failure }); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if err := st.AdvanceRuleRuntime(ctx, "rollback", "", time.Now().UnixMilli(), func(raw string, _ int64) (string, *store.RuleMatchRow, error) {
		if raw != "" {
			t.Fatal("state leaked after rollback")
		}
		return "ok", nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkRuleMatchDone(ctx, matches[0].ID); err != nil {
		t.Fatal(err)
	}
	matches, err = st.ListPendingRuleMatches(ctx, 100)
	if err != nil || len(matches) != 0 {
		t.Fatal(matches, err)
	}
}

func TestPostgresSharedRuleCooldownAcrossEvaluators(t *testing.T) {
	st := postgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cal, err := st.SaveCalibration(ctx, "cam1", 0, 640, 480, map[string]any{
		"custom": []any{map[string]any{"id": "balcony", "name": "阳台", "points": []any{[]float64{.3, .3}, []float64{.8, .3}, []float64{.8, .8}, []float64{.3, .8}}}},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	def := rules.Definition{SchemaVersion: 1, Name: "pet zone", Enabled: true,
		Scope: rules.RuleScope{StreamIDs: []string{"cam1"}},
		When: rules.RuleTrigger{Event: "zone.entered", Entity: rules.RuleEntity{Capability: "PET"}, ZoneID: "balcony",
			Confirmation: &rules.Confirmation{InsideHits: 1, OutsideHits: 1, LostGraceMS: 1500, MaxObservationGapMS: 1500}},
		Then: rules.RuleAction{EventType: "pet_zone", Severity: "medium", Channels: "inherit", Deduplication: "rule_camera", CooldownSeconds: 10},
	}
	if _, err := rules.CreateRule(ctx, st, def, "postgres_test"); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, track := range []string{"t1", "t2"} {
		evaluator := rules.NewCustomEvaluator(st)
		d := rules.DetectionInput{EventID: track + "-outside", StreamID: "cam1", SessionID: "s1", TrackID: track,
			Type: "PET", Confidence: .9, WallTimeMS: 10000, CalibrationVersion: cal.Version, BBox: &rules.BBox{X: .05, Y: .4, W: .1, H: .1}}
		if err := evaluator.Evaluate(ctx, d, "home", cal); err != nil {
			t.Fatal(err)
		}
		d.EventID = track + "-inside"
		d.WallTimeMS = 10500
		d.BBox.X = .4
		go func() {
			select {
			case <-start:
				results <- evaluator.Evaluate(ctx, d, "home", cal)
			case <-ctx.Done():
				results <- ctx.Err()
			}
		}()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	matches, err := st.ListPendingRuleMatches(ctx, 10)
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected one shared-cooldown match, got %+v, err=%v", matches, err)
	}
}

func TestPostgresFrameReplayAndSharedCooldownAreAtomic(t *testing.T) {
	st := postgresStore(t)
	ctx := context.Background()
	r, err := rules.CreateRule(ctx, st, rules.Definition{
		SchemaVersion: 2, Name: "shared cooldown", Enabled: true,
		Scope: rules.RuleScope{StreamIDs: []string{"cam1"}},
		When:  rules.RuleTrigger{Event: "presence.started", Entity: rules.RuleEntity{Capability: "PERSON"}, StatisticsScope: "track"},
		Then:  rules.RuleAction{EventType: "shared_presence", Deduplication: "rule_camera", CooldownSeconds: 120},
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
	frame := rules.FrameInput{AnalysisFrame: rules.AnalysisFrame{
		StreamID: "cam1", SessionID: "one-session", FrameID: 1, WallTimeMS: time.Now().UnixMilli(),
		Capabilities: map[string]string{"PERSON": "complete"},
		Targets: []rules.FrameTarget{
			{Capability: "PERSON", TrackID: "t1", Confidence: .9},
			{Capability: "PERSON", TrackID: "t2", Confidence: .9},
		},
	}}
	errs := make(chan error, 8)
	for range cap(errs) {
		go func() { errs <- rules.NewCustomEvaluator(st).EvaluateFrame(ctx, frame) }()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	matches, err := st.ListPendingRuleMatches(ctx, 10)
	if err != nil || len(matches) != 1 || matches[0].RuleID != r.ID {
		t.Fatalf("expected one durable match: %+v %v", matches, err)
	}
	page, err := st.ListBusinessEventPage(ctx, store.BusinessEventFilter{IncludeVisits: true}, 1, 10)
	if err != nil || len(page.Events) != 2 {
		t.Fatalf("expected two independent visits: %+v %v", page, err)
	}
	visits, err := st.ListRuleVisitsSuppressedBy(ctx, matches[0].ID, 10)
	if err != nil || len(visits) != 1 {
		t.Fatalf("expected one suppressed visit: %+v %v", visits, err)
	}
}
