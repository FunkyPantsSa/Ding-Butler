package rules

import (
	"reflect"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func frameTestRule(trigger, capability, zone string) Definition {
	return frameRuleDefaults(Definition{
		SchemaVersion: 2, Enabled: true, Name: "Frame rule",
		Scope: RuleScope{StreamIDs: []string{"cam"}},
		When:  RuleTrigger{Event: trigger, Entity: RuleEntity{Capability: capability}, ZoneID: zone},
		Then:  RuleAction{EventType: "frame_alert"},
	})
}

func testFrame(id, offset int64, targets ...FrameTarget) FrameInput {
	return FrameInput{Mode: "home", Confidence: .5, AnalysisFrame: AnalysisFrame{
		StreamID: "cam", SessionID: "session", FrameID: id, WallTimeMS: 100000 + offset, CalibrationVersion: 1,
		Capabilities: map[string]string{"PERSON": "complete", "PET": "complete"}, Targets: targets,
	}, Calibration: &store.Calibration{Version: 1, Polygons: map[string]any{"custom": []any{map[string]any{
		"id": "sofa", "name": "沙发", "points": []any{[]any{.4, .3}, []any{.8, .3}, []any{.8, .75}, []any{.4, .75}},
	}}}}}
}

func testPet(track, raw, stable string, x float64) FrameTarget {
	return FrameTarget{Capability: "PET", TrackID: track, RawSpecies: raw, StableSpecies: stable,
		Confidence: .9, BBox: &BBox{X: x, Y: .4, W: .2, H: .2}}
}

func matchedSteps(t *testing.T, d Definition, frames []FrameInput) []SimulationStep {
	t.Helper()
	var matched []SimulationStep
	steps, err := SimulateFrames(d, frames)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range steps {
		if step.Matched {
			matched = append(matched, step)
		}
	}
	return matched
}

func TestFrameWindowCountsSamplesAndRearmsAfterExpiry(t *testing.T) {
	cat, dog := testPet("p1", "cat", "cat", .32), testPet("p2", "dog", "dog", .33)
	d := frameTestRule("window.count_reached", "PET", "sofa")
	d.When.Window = &RuleWindow{WindowMS: 2000, MinHits: 2}
	d.Then.CooldownSeconds = 4
	f1 := testFrame(1, 0, dog, cat)
	f2 := testFrame(2, 500, cat, dog)
	frames := []FrameInput{f1, f2, f2, f1, testFrame(3, 2500, cat), testFrame(4, 2700, cat),
		testFrame(5, 4300, cat), testFrame(6, 4600, cat), testFrame(7, 7000, cat), testFrame(8, 8000, cat)}
	matches := matchedSteps(t, d, frames)
	if len(matches) != 2 || matches[0].EventID != "session:2" || matches[1].EventID != "session:8" {
		t.Fatalf("expected no replay or cooldown catch-up: %+v", matches)
	}
	got := matches[0].Evidence["observation_counts"]
	if want := (observationCounts{Frames: 2, Cat: 2, Dog: 2}); got != want {
		t.Fatalf("observation counts = %+v, want %+v", got, want)
	}
	f1.Targets[0], f1.Targets[1] = f1.Targets[1], f1.Targets[0]
	frames[0] = f1
	if reversed := matchedSteps(t, d, frames); !reflect.DeepEqual(reversed, matches) {
		t.Fatal("target arrival order affected matches")
	}
}

func TestFrameOverallVisitsUseWholeFrameAndConfirmEmpty(t *testing.T) {
	cat, dog := testPet("p1", "cat", "cat", .32), testPet("p2", "dog", "dog", .33)
	outside := testPet("p1", "cat", "cat", .01)
	failed := testFrame(8, 3500)
	failed.Capabilities["PET"] = "failed"
	frames := []FrameInput{
		testFrame(1, 0), testFrame(2, 500), testFrame(3, 1000, cat), testFrame(4, 1500, cat),
		testFrame(5, 2000, outside, dog), testFrame(6, 2500, dog), testFrame(7, 3000),
		failed, testFrame(9, 4000), testFrame(10, 4500),
	}
	enter := matchedSteps(t, frameTestRule("zone.entered", "PET", "sofa"), frames)
	if len(enter) != 1 || enter[0].EventID != "session:4" {
		t.Fatalf("enter: %+v", enter)
	}
	exit := matchedSteps(t, frameTestRule("zone.exited", "PET", "sofa"), frames)
	if len(exit) != 1 || exit[0].EventID != "session:10" || exit[0].Evidence["exit_wall_ms"] != int64(104000) {
		t.Fatalf("exit: %+v", exit)
	}
	frames[4].Targets[0], frames[4].Targets[1] = frames[4].Targets[1], frames[4].Targets[0]
	if got := matchedSteps(t, frameTestRule("zone.exited", "PET", "sofa"), frames); !reflect.DeepEqual(got, exit) {
		t.Fatal("same-frame target order affected exit")
	}
}

func TestFrameDwellsBridgeOnlyWithinGraceAndAccumulateAcrossConnections(t *testing.T) {
	cat := testPet("p1", "cat", "cat", .32)
	d := frameTestRule("zone.dwell_threshold", "PET", "")
	d.When.DurationMS = 3000
	d.When.Confirmation = DefaultConfirmation()
	d.When.Confirmation.LostGraceMS = 3000
	for _, tc := range []struct {
		recovery int64
		want     int
	}{{3000, 1}, {3001, 0}} {
		missing := testFrame(2, 2990)
		missing.Capabilities["PET"] = "not_run"
		matches := matchedSteps(t, d, []FrameInput{testFrame(1, 0, cat), missing, testFrame(3, tc.recovery, cat)})
		if len(matches) != tc.want {
			t.Errorf("recovery at %d: %+v", tc.recovery, matches)
		}
	}
	d.When.Event, d.When.DurationMS, d.When.AccumulationWindowMS = "presence.accumulated_dwell", 3000, 10000
	first, second := testFrame(1, 0, cat), testFrame(2, 2000, cat)
	restart, final := testFrame(1, 5000, cat), testFrame(2, 6000, cat)
	restart.SessionID, final.SessionID = "restarted", "restarted"
	for _, tc := range []struct {
		statistics  string
		calibration int
		want        int
	}{
		{"overall", 1, 1}, {"track", 1, 0}, {"overall", 2, 0},
	} {
		d.When.StatisticsScope = tc.statistics
		restart.CalibrationVersion, final.CalibrationVersion = tc.calibration, tc.calibration
		matches := matchedSteps(t, d, []FrameInput{first, second, restart, final})
		if len(matches) != tc.want {
			t.Errorf("scope %s calibration %d: %+v", tc.statistics, tc.calibration, matches)
		}
		if tc.want == 1 && matches[0].Evidence["observed_duration_ms"] != int64(3000) {
			t.Errorf("wrong clipped duration: %v", matches[0])
		}
	}
}

func TestUnconfirmedSpeciesIsUnknownAndCannotCreateCatEntry(t *testing.T) {
	unknown := testPet("p1", "dog", "", .32)
	cat := testPet("p1", "cat", "cat", .32)
	d := frameTestRule("zone.entered", "PET", "sofa")
	d.When.Entity.Attributes = map[string]string{"species": "cat"}
	frames := []FrameInput{testFrame(1, 0), testFrame(2, 500), testFrame(3, 1000, unknown),
		testFrame(4, 1500, cat), testFrame(5, 2000, cat)}
	if got := matchedSteps(t, d, frames); len(got) != 0 {
		t.Fatalf("species confirmation is not entry evidence: %+v", got)
	}
	d.When.Event, d.When.DurationMS = "zone.dwell_threshold", 500
	if got := matchedSteps(t, d, frames); len(got) != 1 || got[0].EventID != "session:5" {
		t.Fatalf("cat dwell should start at stable confirmation: %+v", got)
	}
}

func TestFrameRepeatedDwellWaitsForBothCooldownAndRecovery(t *testing.T) {
	cat := testPet("p1", "cat", "cat", .32)
	d := frameTestRule("zone.dwell_threshold", "PET", "")
	d.When.DurationMS = 1000
	d.When.Confirmation = &Confirmation{InsideHits: 2, OutsideHits: 2, LostGraceMS: 3000, MaxObservationGapMS: 1500}
	d.Then.CooldownSeconds, d.Then.RepeatEverySeconds = 4, 2
	failed := testFrame(6, 5000)
	failed.Capabilities["PET"] = "failed"
	frames := []FrameInput{testFrame(1, 0, cat), testFrame(2, 1000, cat), testFrame(3, 2000, cat),
		testFrame(4, 3000, cat), testFrame(5, 4000, cat), failed, testFrame(7, 5500, cat), testFrame(8, 6000, cat)}
	matches := matchedSteps(t, d, frames)
	if len(matches) != 2 || matches[0].EventID != "session:2" || matches[1].EventID != "session:7" {
		t.Fatalf("expected one repeated reminder on recovery: %+v", matches)
	}
}

func TestFramePresenceDoesNotBackfillSuppressedVisit(t *testing.T) {
	person1 := FrameTarget{Capability: "PERSON", TrackID: "t1", Confidence: .9}
	person2 := FrameTarget{Capability: "PERSON", TrackID: "t2", Confidence: .9}
	d := frameTestRule("presence.started", "PERSON", "")
	d.Then.CooldownSeconds = 4
	f1 := testFrame(1, 0, person1)
	f1.Capabilities["PET"] = "not_run"
	frames := []FrameInput{
		f1, testFrame(2, 500, person1, person2), testFrame(3, 1000, person2),
		testFrame(4, 1500), testFrame(5, 2000), testFrame(6, 2500, person1),
		testFrame(7, 3500, person1), testFrame(8, 4500, person1), testFrame(9, 5000),
		testFrame(10, 5500), testFrame(11, 6000, person2),
	}
	matches := matchedSteps(t, d, frames)
	if len(matches) != 2 || matches[0].EventID != "session:1" || matches[1].EventID != "session:11" {
		t.Fatalf("expected one alert per eligible presence visit: %+v", matches)
	}
}

func TestFrameCumulativeDwellWaitsForExitConfirmationWithoutRearming(t *testing.T) {
	cat := testPet("p1", "cat", "cat", .32)
	rule := frameTestRule("presence.accumulated_dwell", "PET", "sofa")
	rule.When.AccumulationWindowMS = 60000
	frames := []FrameInput{
		testFrame(1, 0, cat), testFrame(2, 500, cat), testFrame(3, 1000, cat), testFrame(4, 1500, cat),
		testFrame(5, 2000), testFrame(6, 2500),
		testFrame(7, 3000, cat), testFrame(8, 3500, cat), testFrame(9, 4000, cat), testFrame(10, 4500, cat),
		testFrame(11, 5000), testFrame(12, 5500),
	}
	for _, tc := range []struct {
		threshold int64
		want      string
	}{
		{3000, "session:9"},
		{3750, "session:12"},
	} {
		rule.When.DurationMS = tc.threshold
		matches := matchedSteps(t, rule, frames)
		if len(matches) != 1 || matches[0].EventID != tc.want {
			t.Errorf("threshold %d ms: expected one match at %s, got %+v", tc.threshold, tc.want, matches)
		}
	}
}
