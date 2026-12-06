package rules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func ruleTestStore(t *testing.T) *store.Store {
	t.Helper()
	schema, err := os.ReadFile("../../migrations/001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "rules.db"), string(schema))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}
func catRule(trigger string) Definition {
	return Definition{SchemaVersion: 1, Name: "猫咪区域", Enabled: true, Scope: RuleScope{StreamIDs: []string{"cam1"}}, When: RuleTrigger{Event: trigger, Entity: RuleEntity{Capability: "PET", Attributes: map[string]string{"species": "cat"}}, ZoneID: "balcony", Confirmation: DefaultConfirmation(), DurationMS: 2000}, Then: RuleAction{EventType: "cat_visit", Severity: "medium", Channels: "inherit", Deduplication: "once_per_visit"}}
}
func testCalibration() *store.Calibration {
	var polygons map[string]any
	_ = json.Unmarshal([]byte(`{"custom":[{"id":"balcony","name":"阳台","points":[[0.4,0.2],[0.9,0.2],[0.9,0.9],[0.4,0.9]]}]}`), &polygons)
	return &store.Calibration{StreamID: "cam1", Version: 1, Polygons: polygons}
}
func observation(n int, inside bool) DetectionInput {
	x := 0.1
	if inside {
		x = 0.5
	}
	return DetectionInput{EventID: fmt.Sprintf("d%d", n), SessionID: "s1", StreamID: "cam1", Type: "PET", Confidence: .9, BBox: &BBox{X: x, Y: .4, W: .1, H: .1}, TrackID: "t1", WallTimeMS: int64(10000 + n*500), CalibrationVersion: 1, Payload: map[string]any{"species": "cat"}}
}
func TestCatVisitEnterDwellExitAndEvidence(t *testing.T) {
	st := ruleTestStore(t)
	ctx := context.Background()
	for _, trigger := range []string{"zone.entered", "zone.exited", "zone.dwell_threshold"} {
		if _, err := CreateRule(ctx, st, catRule(trigger), "test"); err != nil {
			t.Fatal(err)
		}
	}
	e := NewCustomEvaluator(st)
	for i, inside := range []bool{false, true, true, true, true, true, true, false, false} {
		if err := e.Evaluate(ctx, observation(i, inside), "home", testCalibration()); err != nil {
			t.Fatal(err)
		}
	}
	matches, err := st.ListPendingRuleMatches(ctx, 100)
	if err != nil || len(matches) != 3 {
		t.Fatalf("matches=%+v err=%v", matches, err)
	}
	seen := map[string]bool{}
	for _, m := range matches {
		var c Candidate
		if err := json.Unmarshal([]byte(m.CandidateJSON), &c); err != nil {
			t.Fatal(err)
		}
		trigger := c.Evidence["trigger"].(string)
		seen[trigger] = true
		if c.RuleID == "" || c.RuleVersion != 1 || c.Evidence["species"] != "cat" {
			t.Fatal(c)
		}
		if trigger == "zone.exited" {
			if c.Evidence["observed_duration_ms"] != float64(3000) ||
				c.Evidence["exit_first_wall_ms"] != float64(13500) ||
				c.Evidence["exit_confirmed_wall_ms"] != float64(14000) {
				t.Fatal(c.Evidence)
			}
			if len(c.Evidence["detection_event_ids"].([]any)) != 4 {
				t.Fatal(c.Evidence)
			}
		}
	}
	for _, trigger := range []string{"zone.entered", "zone.exited", "zone.dwell_threshold"} {
		if !seen[trigger] {
			t.Fatal("missing", trigger)
		}
	}
	// A restart retries the same durable match and cannot create another edge.
	e = NewCustomEvaluator(st)
	if err := e.Evaluate(ctx, observation(8, false), "home", testCalibration()); err != nil {
		t.Fatal(err)
	}
	again, _ := st.ListPendingRuleMatches(ctx, 100)
	if len(again) != 3 {
		t.Fatal(len(again))
	}
}
func TestZoneBaselinesLossSpeciesAndReset(t *testing.T) {
	def := catRule("zone.entered")
	seq := []DetectionInput{observation(0, true), observation(1, true), observation(2, false), observation(3, false), observation(4, true), observation(5, false), observation(6, true), observation(7, true)}
	steps := Simulate(def, seq, "home", testCalibration())
	if !steps[7].Matched {
		t.Fatal(steps)
	}
	for _, i := range []int{0, 1, 2, 3, 4, 5, 6} {
		if steps[i].Matched {
			t.Fatal(i)
		}
	}
	lost := []DetectionInput{observation(0, false), observation(1, true), observation(2, true), observation(10, true), observation(11, true)}
	steps = Simulate(def, lost, "home", testCalibration())
	if steps[3].Reason != "history_incomplete" || steps[4].Matched {
		t.Fatal(steps)
	}
	dog := observation(2, true)
	dog.Payload["species"] = "dog"
	if reason := prefilter(def, dog); reason != "attribute_mismatch" {
		t.Fatal(reason)
	}
	st := ruleTestStore(t)
	ctx := context.Background()
	r, err := CreateRule(ctx, st, def, "test")
	if err != nil {
		t.Fatal(err)
	}
	e := NewCustomEvaluator(st)
	for _, d := range []DetectionInput{observation(0, false), observation(1, true)} {
		if err := e.Evaluate(ctx, d, "home", testCalibration()); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.ResetStream(ctx, "cam1"); err != nil {
		t.Fatal(err)
	}
	if err := e.Evaluate(ctx, observation(2, true), "home", testCalibration()); err != nil {
		t.Fatal(err)
	}
	m, _ := st.ListPendingRuleMatches(ctx, 10)
	if len(m) != 0 {
		t.Fatal(m)
	}
	def.Name = "new revision"
	if _, err := UpdateRule(ctx, st, r.ID, r.Revision, def, "test"); err != nil {
		t.Fatal(err)
	}
	if err := e.Evaluate(ctx, observation(3, true), "home", testCalibration()); err != nil {
		t.Fatal(err)
	}
	m, _ = st.ListPendingRuleMatches(ctx, 10)
	if len(m) != 0 {
		t.Fatal(m)
	}
}
func TestWindowDuplicatesEqualMillisecondsAndIndependentRules(t *testing.T) {
	d := catRule("window.count_reached")
	d.When.ZoneID = ""
	d.When.Confirmation = nil
	d.When.Window = &RuleWindow{WindowMS: 2000, MinHits: 2}
	d.Then.Deduplication = "rule_camera"
	a := observation(0, false)
	b := a
	b.EventID = "other"
	seq := []DetectionInput{a, a, b}
	steps := Simulate(d, seq, "home", nil)
	if steps[0].Matched || steps[1].Matched || !steps[2].Matched {
		t.Fatal(steps)
	}
	st := ruleTestStore(t)
	ctx := context.Background()
	d.When.Event = "detection.match"
	d.Then.CooldownSeconds = 10
	for i := 0; i < 2; i++ {
		if _, err := CreateRule(ctx, st, d, "test"); err != nil {
			t.Fatal(err)
		}
	}
	e := NewCustomEvaluator(st)
	if err := e.Evaluate(ctx, a, "home", nil); err != nil {
		t.Fatal(err)
	}
	b = observation(1, false)
	b.TrackID = "t2"
	if err := e.Evaluate(ctx, b, "home", nil); err != nil {
		t.Fatal(err)
	}
	matches, _ := st.ListPendingRuleMatches(ctx, 100)
	if len(matches) != 2 {
		t.Fatal(len(matches))
	}
}
func TestSharedZoneCooldownAndIndependentTargets(t *testing.T) {
	for _, scope := range []string{"rule_camera", "rule_entity_session", "once_per_visit"} {
		t.Run(scope, func(t *testing.T) {
			st := ruleTestStore(t)
			ctx := context.Background()
			def := catRule("zone.entered")
			def.Then.Deduplication = scope
			def.Then.CooldownSeconds = 60
			if _, err := CreateRule(ctx, st, def, "test"); err != nil {
				t.Fatal(err)
			}
			e := NewCustomEvaluator(st)
			for _, track := range []string{"t1", "t2"} {
				for i, inside := range []bool{false, true, true} {
					d := observation(i, inside)
					d.TrackID = track
					d.EventID += track
					if err := e.Evaluate(ctx, d, "home", testCalibration()); err != nil {
						t.Fatal(err)
					}
				}
			}
			for i, inside := range []bool{false, false, true, true} {
				d := observation(i+3, inside)
				if err := e.Evaluate(ctx, d, "home", testCalibration()); err != nil {
					t.Fatal(err)
				}
			}
			matches, err := st.ListPendingRuleMatches(ctx, 20)
			want := 2
			switch scope {
			case "rule_camera":
				want = 1
			case "once_per_visit":
				want = 3
			}
			if err != nil || len(matches) != want {
				t.Fatalf("got %d want %d err=%v", len(matches), want, err)
			}
		})
	}
}

func TestDwellRetriesAfterSharedCooldownInLiveAndSimulation(t *testing.T) {
	for _, scope := range []string{"rule_camera", "rule_zone"} {
		t.Run(scope, func(t *testing.T) {
			st := ruleTestStore(t)
			ctx := context.Background()
			def := catRule("zone.dwell_threshold")
			def.When.DurationMS = 1000
			def.Then.Deduplication = scope
			def.Then.CooldownSeconds = 3
			if _, err := CreateRule(ctx, st, def, "test"); err != nil {
				t.Fatal(err)
			}
			e := NewCustomEvaluator(st)
			cal := testCalibration()
			var observations []DetectionInput
			for frame := 0; frame <= 12; frame++ {
				for _, track := range []string{"a", "b"} {
					d := observation(frame, frame > 0 && (track == "a" || frame > 1))
					d.TrackID = track
					d.EventID += track
					observations = append(observations, d)
					if err := e.Evaluate(ctx, d, "home", cal); err != nil {
						t.Fatal(err)
					}
				}
			}
			matches, err := st.ListPendingRuleMatches(ctx, 10)
			if err != nil || len(matches) != 2 {
				t.Fatalf("live matches=%+v, err=%v", matches, err)
			}
			simulated := map[string]bool{}
			for _, step := range Simulate(def, observations, "home", cal) {
				if step.EventID == "d4b" && step.Reason != "cooldown_active" {
					t.Fatalf("expected second visit to wait for cooldown, got %+v", step)
				}
				if step.Matched {
					simulated[step.EventID] = true
				}
			}
			if len(simulated) != 2 || !simulated["d3a"] || !simulated["d9b"] {
				t.Fatalf("simulation matches=%v", simulated)
			}
			for _, match := range matches {
				if !simulated[match.DetectionEventID] {
					t.Fatalf("live match differed from simulation: %+v", match)
				}
			}
		})
	}
}
func TestDefinitionValidationAndGeometry(t *testing.T) {
	d := catRule("zone.entered")
	raw, _ := json.Marshal(d)
	if _, err := DecodeDefinition(raw); err != nil {
		t.Fatal(err)
	}
	unknown := append([]byte(`{"unknown":true,`), raw[1:]...)
	if _, err := DecodeDefinition(unknown); err == nil {
		t.Fatal("accepted unknown")
	}
	d.When.Entity.Capability = "SCREAM"
	if len(ValidateDefinition(d)) == 0 {
		t.Fatal("audio zone accepted")
	}
	if !pointInZone(.4, .2, [][2]float64{{.4, .2}, {.9, .2}, {.9, .9}, {.4, .9}}) {
		t.Fatal("boundary excluded")
	}
	bad := observation(1, true)
	bad.BBox.W = 2
	if prefilter(catRule("zone.entered"), bad) != "invalid_geometry" {
		t.Fatal("invalid bbox accepted")
	}
}
func TestRepositoryMigrationRevisionArchiveAndLegacyAdapter(t *testing.T) {
	st := ruleTestStore(t)
	ctx := context.Background()
	if err := st.PutSetting(ctx, "alert_rules", `{"rules":{"cat_zone":{"enabled":false,"cooldown_seconds":42}}}`); err != nil {
		t.Fatal(err)
	}
	if err := EnsureBuiltins(ctx, st); err != nil {
		t.Fatal(err)
	}
	r, err := GetRule(ctx, st, "builtin_cat_zone")
	if err != nil || r.Definition.Enabled || r.Definition.Then.CooldownSeconds != 42 {
		t.Fatalf("%+v %v", r, err)
	}
	if err := EnsureBuiltins(ctx, st); err != nil {
		t.Fatal(err)
	}
	d := r.Definition
	d.Name = "renamed"
	d.Enabled = true
	if _, err := UpdateRule(ctx, st, r.ID, 1, d, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateRule(ctx, st, r.ID, 1, d, "admin"); !errors.Is(err, ErrRevisionConflict) {
		t.Fatal(err)
	}
	if err := EnsureBuiltins(ctx, st); err != nil {
		t.Fatal(err)
	}
	r, _ = GetRule(ctx, st, r.ID)
	if r.Definition.Name != "renamed" || r.Revision != 2 {
		t.Fatal(r)
	}
	settings := CurrentAlertSettings(ctx, st)
	settings.Rules["cat_zone"] = RuleOptions{Enabled: false, Severity: "high", CooldownSeconds: 77}
	if err := SaveAlertSettings(ctx, st, settings, "old_client"); err != nil {
		t.Fatal(err)
	}
	r, _ = GetRule(ctx, st, r.ID)
	if r.Revision != 3 || r.Definition.Enabled || r.Definition.Then.CooldownSeconds != 77 {
		t.Fatal(r)
	}
	custom, err := CreateRule(ctx, st, catRule("zone.entered"), "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := DeleteRule(ctx, st, custom.ID, 1, "test"); err != nil {
		t.Fatal(err)
	}
	rows, _ := ListRules(ctx, st)
	if len(rows) != 18 {
		t.Fatal(len(rows))
	}
	var count int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM alert_rule_revisions WHERE rule_id=?`, custom.ID).Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
}
func TestAtomicRuntimeRollbackAndPendingSurvivesCleanup(t *testing.T) {
	st := ruleTestStore(t)
	ctx := context.Background()
	failure := errors.New("commit callback failed")
	if err := st.AdvanceRuleRuntime(ctx, "state", "", time.Now().UnixMilli()-1, func(string, int64) (string, *store.RuleMatchRow, error) { return "advanced", nil, failure }); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if err := st.AdvanceRuleRuntime(ctx, "state", "", time.Now().UnixMilli()-1, func(raw string, _ int64) (string, *store.RuleMatchRow, error) {
		if raw != "" {
			t.Fatal("failed state leaked", raw)
		}
		return "advanced", &store.RuleMatchRow{ID: "match", RuleID: "r", StreamID: "cam1", DetectionEventID: "d", CandidateJSON: "{}", CreatedAt: 1}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PruneRuleRuntime(ctx, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	m, err := st.ListPendingRuleMatches(ctx, 10)
	if err != nil || len(m) != 1 {
		t.Fatal(m, err)
	}
}

func TestBuiltinAdapterPreservesExistingObservations(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name            string
		det             DetectionInput
		mode            string
		event, severity string
	}{
		{"away", DetectionInput{Type: "PERSON", Payload: map[string]any{"moved": true}}, "away", "intrusion", "high"},
		{"fall", DetectionInput{Type: "POSE", Payload: map[string]any{"fall_candidate": true, "stgcn_prob": .9}}, "home", "fall", "high"},
		{"suspect", DetectionInput{Type: "POSE", Payload: map[string]any{"fall_candidate": true, "stgcn_prob": .1}}, "home", "fall_suspect", "medium"},
		{"lying", DetectionInput{Type: "POSE", Payload: map[string]any{"posture": "lie", "lying_sec": 31}}, "home", "lying_long", "high"},
		{"cry", DetectionInput{Type: "CRY"}, "home", "cry", "medium"},
		{"scream", DetectionInput{Type: "SCREAM"}, "home", "scream", "high"},
		{"alarm", DetectionInput{Type: "AUDIO_ALARM"}, "home", "audio_alarm", "high"},
		{"glass", DetectionInput{Type: "GLASS_BREAK"}, "home", "glass_break", "high"},
		{"pet_vocal", DetectionInput{Type: "PET_VOCAL"}, "home", "pet_distress", "low"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := ruleTestStore(t)
			if err := EnsureBuiltins(ctx, st); err != nil {
				t.Fatal(err)
			}
			det := tc.det
			det.EventID = "existing_" + tc.name
			det.StreamID = "cam1"
			det.WallTimeMS = 10000
			det.Confidence = .9
			c, err := NewDefaultEngine(nil, st).Evaluate(ctx, det, tc.mode, nil)
			if err != nil || c == nil || c.EventType != tc.event || c.Severity != tc.severity || c.RuleID == "" || c.RuleVersion != 1 {
				t.Fatalf("got %+v err %v", c, err)
			}
			det.CalibrationStale = true
			c, err = NewDefaultEngine(nil, st).Evaluate(ctx, det, tc.mode, nil)
			if tc.name == "lying" {
				if c != nil {
					t.Fatal("stale zones should pause lying", c)
				}
			} else if c == nil || err != nil {
				t.Fatal("independent detector paused", err)
			}
		})
	}
}

func BenchmarkCustomEvaluatorTenZones(b *testing.B) {
	schema, err := os.ReadFile("../../migrations/001_init.sql")
	if err != nil {
		b.Fatal(err)
	}
	st, err := store.Open(filepath.Join(b.TempDir(), "rules.db"), string(schema))
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	for i := 0; i < 10; i++ {
		d := catRule("zone.entered")
		d.Name = fmt.Sprint("zone rule", i)
		if _, err := CreateRule(ctx, st, d, "benchmark"); err != nil {
			b.Fatal(err)
		}
	}
	evaluator := NewCustomEvaluator(st)
	cal := testCalibration()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		d := observation(i, true)
		d.TrackID = fmt.Sprint("track", i%100)
		d.WallTimeMS = int64(10000 + i*10)
		if err := evaluator.Evaluate(ctx, d, "home", cal); err != nil {
			b.Fatal(err)
		}
	}
}

func TestLegacyBatchConflictRollsBackAllRevisions(t *testing.T) {
	st := ruleTestStore(t)
	ctx := context.Background()
	if err := EnsureBuiltins(ctx, st); err != nil {
		t.Fatal(err)
	}
	rows := []store.AlertRuleRow{}
	for _, key := range []string{"cat_zone", "cry"} {
		r, err := st.GetAlertRuleRow(ctx, "builtin_"+key)
		if err != nil {
			t.Fatal(err)
		}
		r.Name = "should rollback"
		rows = append(rows, *r)
	}
	rows[1].Revision = 0
	if err := st.SaveBuiltinAlertRuleRows(ctx, rows, "test", `{"rules":{}}`); !errors.Is(err, store.ErrRuleRevisionConflict) {
		t.Fatal(err)
	}
	first, err := st.GetAlertRuleRow(ctx, "builtin_cat_zone")
	if err != nil || first.Revision != 1 || first.Name == "should rollback" {
		t.Fatalf("partial update %+v %v", first, err)
	}
}
func TestZoneOutOfOrderSameFrameSessionAndCalibration(t *testing.T) {
	def := catRule("zone.entered")
	a := observation(0, false)
	b := observation(1, true)
	same := b
	same.EventID = "duplicate-frame"
	old := observation(0, false)
	steps := Simulate(def, []DetectionInput{a, b, same, old, observation(2, true)}, "home", testCalibration())
	if !steps[4].Matched || steps[2].Reason != "duplicate_or_out_of_order" || steps[3].Reason != "duplicate_or_out_of_order" {
		t.Fatal(steps)
	}
	nextSession := observation(2, true)
	nextSession.SessionID = "new_session"
	steps = Simulate(def, []DetectionInput{a, b, nextSession}, "home", testCalibration())
	if steps[2].Matched || steps[2].Reason != "history_incomplete" {
		t.Fatal(steps)
	}
	st := ruleTestStore(t)
	ctx := context.Background()
	if _, err := CreateRule(ctx, st, def, "test"); err != nil {
		t.Fatal(err)
	}
	e := NewCustomEvaluator(st)
	cal := testCalibration()
	for _, d := range []DetectionInput{a, b} {
		if err := e.Evaluate(ctx, d, "home", cal); err != nil {
			t.Fatal(err)
		}
	}
	cal.Version = 2
	if err := e.Evaluate(ctx, observation(2, true), "home", cal); err != nil {
		t.Fatal(err)
	}
	m, _ := st.ListPendingRuleMatches(ctx, 10)
	if len(m) != 0 {
		t.Fatal(m)
	}
}

func TestNewWindowCrossesOnceAndRearmsWithoutChangingLegacyRules(t *testing.T) {
	ctx := context.Background()
	st := ruleTestStore(t)
	def := catRule("window.count_reached")
	def.When.ZoneID = ""
	def.When.Confirmation = nil
	def.When.Window = &RuleWindow{WindowMS: 2000, MinHits: 2}
	def.Then.Deduplication = "rule_camera"
	created, err := CreateRule(ctx, st, def, "test")
	if err != nil || created.Definition.When.Window.TriggerMode != "threshold_crossing" || created.Definition.When.Window.CountScope != "target" {
		t.Fatalf("new window defaults: %+v err=%v", created, err)
	}
	legacyJSON, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertAlertRuleRow(ctx, store.AlertRuleRow{ID: "old_window", Name: def.Name, Enabled: true, DefinitionJSON: string(legacyJSON), SchemaVersion: 1, Revision: 1}, "test", false); err != nil {
		t.Fatal(err)
	}
	legacy, err := UpdateRule(ctx, st, "old_window", 1, def, "test")
	if err != nil || legacy.Definition.When.Window.TriggerMode != "" || legacy.Definition.When.Window.CountScope != "" {
		t.Fatalf("legacy update changed behavior: %+v err=%v", legacy, err)
	}
	observations := []DetectionInput{observation(0, false), observation(1, false), observation(2, false), observation(3, false), observation(10, false), observation(11, false)}
	observations[1].TrackID = "other"
	for _, item := range []struct {
		rule *Rule
		want map[string]bool
	}{
		{created, map[string]bool{"d2": true, "d11": true}},
		{legacy, map[string]bool{"d1": true, "d2": true, "d3": true, "d11": true}},
	} {
		for _, step := range Simulate(item.rule.Definition, observations, "home", nil) {
			if step.Matched != item.want[step.EventID] {
				t.Fatalf("rule=%s step=%+v", item.rule.ID, step)
			}
		}
	}
	e := NewCustomEvaluator(st)
	for _, d := range observations {
		if err := e.Evaluate(ctx, d, "home", nil); err != nil {
			t.Fatal(err)
		}
	}
	matches, err := st.ListPendingRuleMatches(ctx, 10)
	if err != nil || len(matches) != 6 {
		t.Fatalf("live evaluator and simulation differ: %+v err=%v", matches, err)
	}
}

func TestTargetWindowSharesCameraCooldownAfterReidentification(t *testing.T) {
	st := ruleTestStore(t)
	ctx := context.Background()
	def := catRule("window.count_reached")
	def.When.Confirmation = nil
	def.When.Window = &RuleWindow{WindowMS: 20000, MinHits: 8, TriggerMode: "threshold_crossing", CountScope: "target"}
	def.Then.Deduplication = "rule_camera"
	def.Then.CooldownSeconds = 240
	if _, err := CreateRule(ctx, st, def, "test"); err != nil {
		t.Fatal(err)
	}
	// Each group reaches eight hits on a distinct track. Restart the evaluator
	// to make the second and third groups read the durable cooldown.
	for group, offset := range []int64{0, 10000, 240000} {
		evaluator := NewCustomEvaluator(st)
		for hit := 0; hit < 8; hit++ {
			d := observation(group*8+hit, true)
			d.WallTimeMS = 10000 + offset + int64(hit)*1000
			d.TrackID = fmt.Sprint("track", group)
			d.SessionID = fmt.Sprint("session", group)
			if err := evaluator.Evaluate(ctx, d, "home", testCalibration()); err != nil {
				t.Fatal(err)
			}
		}
	}
	matches, err := st.ListPendingRuleMatches(ctx, 10)
	if err != nil || len(matches) != 2 {
		t.Fatalf("matches=%v err=%v", matches, err)
	}
	for _, m := range matches {
		if m.OccurredAt != 17000 && m.OccurredAt != 257000 {
			t.Fatalf("match inside cooldown at %d", m.OccurredAt)
		}
	}
}
