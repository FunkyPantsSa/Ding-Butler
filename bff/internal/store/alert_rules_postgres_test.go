package store_test

import (
	"context"
	"errors"
	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"testing"
	"time"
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
	failure := errors.New("rollback")
	if err := st.AdvanceRuleRuntime(ctx, "rollback", time.Now().UnixMilli(), func(string) (string, []store.RuleMatchRow, error) { return "bad", nil, failure }); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if err := st.AdvanceRuleRuntime(ctx, "rollback", time.Now().UnixMilli(), func(raw string) (string, []store.RuleMatchRow, error) {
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
