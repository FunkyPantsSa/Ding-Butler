package rules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

type CustomEvaluator struct {
	st          *store.Store
	mu          sync.Mutex
	initialized bool
	lastPrune   int64
}

func NewCustomEvaluator(st *store.Store) *CustomEvaluator { return &CustomEvaluator{st: st} }

type windowObservation struct {
	ID   string `json:"id"`
	Time int64  `json:"time"`
}
type runtimeState struct {
	Phase      string              `json:"phase"`
	LastMS     int64               `json:"last_ms"`
	LastID     string              `json:"last_id"`
	PendingMS  int64               `json:"pending_ms"`
	PendingIDs []string            `json:"pending_ids,omitempty"`
	EntryMS    int64               `json:"entry_ms"`
	EntryIDs   []string            `json:"entry_ids,omitempty"`
	VisitID    string              `json:"visit_id"`
	DwellMS    int64               `json:"dwell_ms"`
	CooldownMS int64               `json:"cooldown_ms"`
	Window     []windowObservation `json:"window,omitempty"`
}
type SimulationStep struct {
	EventID    string         `json:"event_id"`
	WallTimeMS int64          `json:"wall_time_ms"`
	Matched    bool           `json:"matched"`
	Reason     string         `json:"reason"`
	Evidence   map[string]any `json:"evidence,omitempty"`
}

func hashID(parts ...string) string {
	s := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(s[:16])
}
func (e *CustomEvaluator) Evaluate(ctx context.Context, d DetectionInput, mode string, cal *store.Calibration) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.st == nil {
		return fmt.Errorf("rule storage unavailable")
	}
	if !e.initialized {
		if err := EnsureBuiltins(ctx, e.st); err != nil {
			return err
		}
		e.initialized = true
	}
	now := time.Now().UnixMilli()
	if now-e.lastPrune > 60000 {
		if err := e.st.PruneRuleRuntime(ctx, now); err != nil {
			return err
		}
		e.lastPrune = now
	}
	rows, err := e.st.ListAlertRuleRows(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.BuiltinKey != "" || !row.Enabled {
			continue
		}
		r, err := ruleFromRow(row)
		if err != nil {
			return err
		}
		if len(ValidateDefinition(r.Definition)) > 0 {
			return fmt.Errorf("invalid persisted rule %s", r.ID)
		}
		if prefilter(r.Definition, d) != "" {
			continue
		}
		if r.Definition.When.ZoneID != "" {
			points, _ := resolveZone(cal, r.Definition.When.ZoneID)
			if len(points) < 3 {
				continue
			}
		}
		err = e.st.AdvanceRuleRuntime(ctx, runtimeKey(*r, d, cal), cooldownKey(*r, d), now+86400000, func(raw string, lastAlertMS int64) (string, *store.RuleMatchRow, error) {
			var state runtimeState
			if raw != "" {
				if err := json.Unmarshal([]byte(raw), &state); err != nil {
					return "", nil, err
				}
			}
			cand, _ := advanceRule(*r, &state, d, mode, cal, lastAlertMS)
			encoded, err := json.Marshal(state)
			if err != nil {
				return "", nil, err
			}
			if cand == nil {
				return string(encoded), nil, nil
			}
			candidate, err := json.Marshal(cand)
			if err != nil {
				return "", nil, err
			}
			return string(encoded), &store.RuleMatchRow{
				ID: cand.DedupKey, RuleID: r.ID, StreamID: d.StreamID,
				DetectionEventID: d.EventID, PTS: d.PTS, OccurredAt: d.WallTimeMS,
				CandidateJSON: string(candidate), CreatedAt: now,
			}, nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}
func runtimeKey(r Rule, d DetectionInput, cal *store.Calibration) string {
	epoch := 0
	if cal != nil && r.Definition.When.ZoneID != "" {
		epoch = cal.Version
	}
	entity := d.SessionID + ":" + d.TrackID
	window := r.Definition.When.Window
	if r.Definition.When.Event == "window.count_reached" && window != nil && window.CountScope != "" {
		if window.CountScope == "camera" {
			entity = "camera"
		}
	} else if !strings.HasPrefix(r.Definition.When.Event, "zone.") {
		switch r.Definition.Then.Deduplication {
		case "rule_camera":
			entity = "camera"
		case "rule_zone":
			entity = "zone:" + r.Definition.When.ZoneID
		}
	}
	kind := "signal"
	if r.Definition.When.ZoneID != "" {
		kind = "spatial"
	}
	return "rule:" + kind + ":" + r.ID + ":" + fmt.Sprint(r.Revision) + ":" + d.StreamID + ":" + hashID(entity, r.Definition.When.ZoneID, fmt.Sprint(epoch))
}
func (e *CustomEvaluator) ResetStream(ctx context.Context, id string) error {
	return e.st.ResetRuleStreamRuntime(ctx, id)
}
func prefilter(def Definition, d DetectionInput) string {
	if !def.Enabled {
		return "rule_disabled"
	}
	if !contains(def.Scope.StreamIDs, d.StreamID) {
		return "outside_scope"
	}
	if d.Type != def.When.Entity.Capability {
		return "capability_mismatch"
	}
	if d.Confidence < def.When.ConfidenceThreshold {
		return "confidence_below_threshold"
	}
	for k, v := range def.When.Entity.Attributes {
		got, ok := d.Payload[k]
		if !ok || fmt.Sprint(got) != v {
			return "attribute_mismatch"
		}
	}
	if d.BBox != nil {
		b := d.BBox
		if !finiteUnit(b.X) || !finiteUnit(b.Y) || !finiteUnit(b.W) || !finiteUnit(b.H) || b.W <= 0 || b.H <= 0 || b.X+b.W > 1.000001 || b.Y+b.H > 1.000001 {
			return "invalid_geometry"
		}
	}
	if strings.HasPrefix(def.When.Event, "zone.") && (d.BBox == nil || d.TrackID == "" || d.SessionID == "") {
		return "no_track_geometry"
	}
	if def.When.Event == "window.count_reached" && def.When.Window != nil && def.When.Window.CountScope == "target" && (d.TrackID == "" || d.SessionID == "") {
		return "no_track_geometry"
	}
	if d.WallTimeMS <= 0 || d.EventID == "" {
		return "invalid_observation"
	}
	return ""
}
func advanceRule(r Rule, s *runtimeState, d DetectionInput, mode string, cal *store.Calibration, lastAlertMS int64) (*Candidate, string) {
	def := r.Definition
	if reason := prefilter(def, d); reason != "" {
		return nil, reason
	}
	if s.LastID == d.EventID || (d.WallTimeMS < s.LastMS || (d.WallTimeMS == s.LastMS && strings.HasPrefix(def.When.Event, "zone."))) {
		return nil, "duplicate_or_out_of_order"
	}
	previousMS := s.LastMS
	s.LastMS = d.WallTimeMS
	s.LastID = d.EventID
	ev := map[string]any{"capability": d.Type, "track_id": d.TrackID, "session_id": d.SessionID, "detection_event_ids": []string{d.EventID}, "confidence": d.Confidence, "trigger": def.When.Event, "calibration_version": d.CalibrationVersion}
	if species, ok := d.Payload["species"].(string); ok {
		ev["species"] = species
	}
	if d.BBox != nil {
		ev["bbox"] = d.BBox
	}
	inside := true
	if def.When.ZoneID != "" {
		points, name := resolveZone(cal, def.When.ZoneID)
		if len(points) < 3 {
			return nil, "zone_unavailable"
		}
		if d.BBox == nil {
			return nil, "no_track_geometry"
		}
		inside = pointInZone(d.BBox.X+d.BBox.W/2, d.BBox.Y+d.BBox.H/2, points)
		ev["zone_id"] = def.When.ZoneID
		ev["zone_name"] = name
	}
	transition := ""
	reason := "condition_not_met"
	switch def.When.Event {
	case "zone.entered", "zone.exited", "zone.dwell_threshold":
		c := def.When.Confirmation
		if c == nil {
			c = DefaultConfirmation()
		}
		if previousMS > 0 && d.WallTimeMS-previousMS > c.LostGraceMS {
			*s = runtimeState{LastMS: d.WallTimeMS, LastID: d.EventID}
		}
		if s.Phase == "" {
			if inside {
				s.Phase = "INSIDE"
				s.EntryMS = d.WallTimeMS
				s.EntryIDs = []string{d.EventID}
				s.VisitID = hashID(d.StreamID, d.SessionID, d.TrackID, def.When.ZoneID, d.EventID)
			} else {
				s.Phase = "OUTSIDE"
			}
			return nil, "history_incomplete"
		}
		if (s.Phase == "PENDING_ENTER" || s.Phase == "PENDING_EXIT") && d.WallTimeMS-previousMS > c.MaxObservationGapMS {
			if s.Phase == "PENDING_ENTER" {
				s.Phase = "OUTSIDE"
			} else {
				s.Phase = "INSIDE"
			}
			s.PendingIDs = nil
		}
		switch s.Phase {
		case "OUTSIDE", "PENDING_ENTER":
			if !inside {
				s.Phase = "OUTSIDE"
				s.PendingIDs = nil
				reason = "outside_selected_zone"
			} else {
				if s.Phase != "PENDING_ENTER" {
					s.Phase = "PENDING_ENTER"
					s.PendingMS = d.WallTimeMS
					s.PendingIDs = nil
				}
				s.PendingIDs = append(s.PendingIDs, d.EventID)
				reason = "transition_not_confirmed"
				if len(s.PendingIDs) >= c.InsideHits {
					s.Phase = "INSIDE"
					s.EntryMS = s.PendingMS
					s.EntryIDs = append([]string{}, s.PendingIDs...)
					s.VisitID = hashID(d.StreamID, d.SessionID, d.TrackID, def.When.ZoneID, s.PendingIDs[0])
					s.PendingIDs = nil
					s.DwellMS = 0
					s.CooldownMS = 0
					transition = "zone.entered"
				}
			}
		case "INSIDE", "PENDING_EXIT":
			if inside {
				s.Phase = "INSIDE"
				s.PendingIDs = nil
			} else {
				if s.Phase != "PENDING_EXIT" {
					s.Phase = "PENDING_EXIT"
					s.PendingMS = d.WallTimeMS
					s.PendingIDs = nil
				}
				s.PendingIDs = append(s.PendingIDs, d.EventID)
				reason = "transition_not_confirmed"
				if len(s.PendingIDs) >= c.OutsideHits {
					s.Phase = "OUTSIDE"
					transition = "zone.exited"
					ev["exit_first_wall_ms"] = s.PendingMS
					ev["exit_confirmed_wall_ms"] = d.WallTimeMS
					ev["exit_detection_event_ids"] = append([]string{}, s.PendingIDs...)
					s.PendingIDs = nil
				}
			}
		}
		ev["visit_id"] = s.VisitID
		ev["entry_wall_ms"] = s.EntryMS
		durationEndMS := d.WallTimeMS
		if transition == "zone.exited" {
			durationEndMS = s.PendingMS
		}
		ev["observed_duration_ms"] = durationEndMS - s.EntryMS
		ev["duration_estimated"] = true
		ev["short_gaps_included"] = true
		ev["entry_detection_event_ids"] = s.EntryIDs
		evidenceIDs := append([]string{}, s.EntryIDs...)
		if exitIDs, ok := ev["exit_detection_event_ids"].([]string); ok {
			evidenceIDs = append(evidenceIDs, exitIDs...)
		} else if !contains(evidenceIDs, d.EventID) {
			evidenceIDs = append(evidenceIDs, d.EventID)
		}
		ev["detection_event_ids"] = evidenceIDs
		ev["state"] = s.Phase
		if def.When.Event == "zone.dwell_threshold" && s.Phase == "INSIDE" && d.WallTimeMS-s.EntryMS >= def.When.DurationMS {
			if s.DwellMS == 0 || (def.Then.RepeatEverySeconds > 0 && d.WallTimeMS-s.DwellMS >= int64(def.Then.RepeatEverySeconds)*1000) {
				transition = "zone.dwell_threshold"
			}
		}
		if transition != def.When.Event {
			return nil, reason
		}
		ev["transition"] = strings.TrimPrefix(transition, "zone.")
	case "detection.match":
		if !inside {
			return nil, "outside_selected_zone"
		}
	case "window.count_reached":
		if !inside {
			return nil, "outside_selected_zone"
		}
		w := def.When.Window
		for _, hit := range s.Window {
			if hit.ID == d.EventID {
				return nil, "duplicate_or_out_of_order"
			}
		}
		next := s.Window[:0]
		for _, hit := range s.Window {
			if hit.Time > d.WallTimeMS-w.WindowMS {
				next = append(next, hit)
			}
		}
		alreadyAboveThreshold := len(next) >= w.MinHits
		s.Window = append(next, windowObservation{d.EventID, d.WallTimeMS})
		if len(s.Window) > 1000 {
			s.Window = s.Window[len(s.Window)-1000:]
		}
		ev["window_hits"] = len(s.Window)
		ev["window_ms"] = w.WindowMS
		if len(s.Window) < w.MinHits {
			return nil, "window_not_reached"
		}
		if w.TriggerMode == "threshold_crossing" && alreadyAboveThreshold {
			return nil, "window_already_reached"
		}
	case "attribute.threshold":
		if !inside {
			return nil, "outside_selected_zone"
		}
		a := def.When.Attribute
		value, ok := numericValue(d.Payload[a.Name])
		if !ok {
			return nil, "attribute_missing"
		}
		match := false
		switch a.Operator {
		case "gte":
			match = value >= a.Value
		case "lte":
			match = value <= a.Value
		case "gt":
			match = value > a.Value
		case "lt":
			match = value < a.Value
		case "eq":
			match = value == a.Value
		}
		if !match {
			return nil, "attribute_below_threshold"
		}
		ev["attribute"] = a.Name
		ev["attribute_value"] = value
	default:
		return nil, "unsupported_trigger"
	}
	if len(def.Scope.Modes) > 0 && !contains(def.Scope.Modes, mode) {
		return nil, "mode_mismatch"
	}
	if sch := def.Scope.Schedule; sch != nil {
		loc, err := time.LoadLocation(sch.Timezone)
		if err != nil {
			return nil, "invalid_schedule"
		}
		clock := time.UnixMilli(d.WallTimeMS).In(loc).Format("15:04")
		within := clock >= sch.Start && clock < sch.End
		if sch.Start > sch.End {
			within = clock >= sch.Start || clock < sch.End
		}
		if !within {
			return nil, "outside_schedule"
		}
		ev["timezone"] = sch.Timezone
		ev["local_time"] = clock
	}
	if def.Then.Deduplication == "once_per_visit" {
		lastAlertMS = s.CooldownMS
	}
	if def.Then.CooldownSeconds > 0 && lastAlertMS > 0 && d.WallTimeMS-lastAlertMS < int64(def.Then.CooldownSeconds)*1000 {
		return nil, "cooldown_active"
	}
	if def.When.Event == "zone.dwell_threshold" {
		s.DwellMS = d.WallTimeMS
	}
	if def.Then.Deduplication == "once_per_visit" && def.Then.CooldownSeconds > 0 {
		s.CooldownMS = d.WallTimeMS
	}
	identity := d.EventID
	if strings.HasPrefix(def.When.Event, "zone.") {
		identity = s.VisitID + ":" + def.When.Event
		if def.Then.RepeatEverySeconds > 0 {
			identity += ":" + fmt.Sprint((d.WallTimeMS-s.EntryMS-def.When.DurationMS)/(int64(def.Then.RepeatEverySeconds)*1000))
		}
	}
	id := "rm_" + hashID(r.ID, fmt.Sprint(r.Revision), d.StreamID, identity)
	return &Candidate{EventType: def.Then.EventType, Severity: def.Then.Severity, Summary: def.Name, RuleID: r.ID, RuleName: def.Name, RuleVersion: r.Revision, Evidence: ev, DedupKey: id, Cell: CellOf(d.BBox), Cooldown: time.Duration(def.Then.CooldownSeconds) * time.Second}, "matched"
}
func contains(items []string, v string) bool {
	for _, item := range items {
		if item == v {
			return true
		}
	}
	return false
}
func numericValue(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, !math.IsNaN(v) && !math.IsInf(v, 0)
	case int:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	}
	return 0, false
}
func resolveZone(cal *store.Calibration, id string) ([][2]float64, string) {
	if cal == nil {
		return nil, ""
	}
	for _, raw := range cal.Polygons {
		zones, ok := raw.([]any)
		if !ok {
			continue
		}
		for _, item := range zones {
			zone, ok := item.(map[string]any)
			if !ok || zone["id"] != id {
				continue
			}
			if enabled, ok := zone["enabled"].(bool); ok && !enabled {
				return nil, ""
			}
			rawPoints, ok := zone["points"].([]any)
			if !ok {
				return nil, ""
			}
			points := [][2]float64{}
			for _, p := range rawPoints {
				pair, ok := p.([]any)
				if !ok || len(pair) != 2 {
					return nil, ""
				}
				x, xok := numericValue(pair[0])
				y, yok := numericValue(pair[1])
				if !xok || !yok || x < 0 || x > 1 || y < 0 || y > 1 {
					return nil, ""
				}
				points = append(points, [2]float64{x, y})
			}
			name, _ := zone["name"].(string)
			if name == "" {
				name = id
			}
			return points, name
		}
	}
	return nil, ""
}
func pointInZone(x, y float64, poly [][2]float64) bool {
	if len(poly) < 3 {
		return false
	}
	for i, a := range poly {
		b := poly[(i+1)%len(poly)]
		cross := (x-a[0])*(b[1]-a[1]) - (y-a[1])*(b[0]-a[0])
		if math.Abs(cross) < 1e-10 && x >= math.Min(a[0], b[0])-1e-10 && x <= math.Max(a[0], b[0])+1e-10 && y >= math.Min(a[1], b[1])-1e-10 && y <= math.Max(a[1], b[1])+1e-10 {
			return true
		}
	}
	return pointInPoly(x, y, poly)
}
func Simulate(def Definition, observations []DetectionInput, mode string, cal *store.Calibration) []SimulationStep {
	states := map[string]*runtimeState{}
	cooldowns := map[string]int64{}
	r := Rule{ID: "simulation", Revision: 1, Definition: def}
	out := make([]SimulationStep, 0, len(observations))
	for _, d := range observations {
		key := runtimeKey(r, d, cal)
		state := states[key]
		if state == nil {
			state = &runtimeState{}
			states[key] = state
		}
		cooldown := cooldownKey(r, d)
		cand, reason := advanceRule(r, state, d, mode, cal, cooldowns[cooldown])
		step := SimulationStep{EventID: d.EventID, WallTimeMS: d.WallTimeMS, Matched: cand != nil, Reason: reason}
		if cand != nil {
			step.Evidence = cand.Evidence
			if cooldown != "" {
				cooldowns[cooldown] = d.WallTimeMS
			}
		}
		out = append(out, step)
	}
	return out
}

func cooldownKey(r Rule, d DetectionInput) string {
	if r.Definition.Then.CooldownSeconds == 0 {
		return ""
	}
	scope := d.StreamID
	switch r.Definition.Then.Deduplication {
	case "rule_entity_session":
		scope += ":" + d.SessionID + ":" + d.TrackID
	case "rule_zone":
		scope += ":" + r.Definition.When.ZoneID
	case "once_per_visit":
		return ""
	}
	return "cooldown:" + r.ID + ":" + fmt.Sprint(r.Revision) + ":" + hashID(scope)
}
