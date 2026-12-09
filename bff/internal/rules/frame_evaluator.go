package rules

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

type acceptedFrame struct {
	At int64  `json:"at"`
	ID string `json:"id"`
}

// The frame samples are stored in rolling windows and active visit snapshots.
// Keep the persisted representation compact at higher sampling rates.
type frameWindowHit [5]int64

func newFrameWindowHit(at int64, counts observationCounts) frameWindowHit {
	return frameWindowHit{at, int64(counts.Frames), int64(counts.Cat), int64(counts.Dog), int64(counts.Unknown)}
}

func (h frameWindowHit) timeMS() int64 { return h[0] }

func (h frameWindowHit) counts() observationCounts {
	return observationCounts{Frames: int(h[1]), Cat: int(h[2]), Dog: int(h[3]), Unknown: int(h[4])}
}

type frameRuntime struct {
	ViewBlocked     bool                        `json:"view_blocked"`
	RetiredSessions []string                    `json:"retired_sessions,omitempty"`
	SourceEpoch     int64                       `json:"source_epoch"`
	Session         string                      `json:"session"`
	Frame           int64                       `json:"frame"`
	TimeMS          int64                       `json:"time_ms"`
	View            string                      `json:"view"`
	Epoch           int64                       `json:"epoch"`
	Blocked         bool                        `json:"blocked"`
	Shared          acceptedFrame               `json:"shared"`
	Tracks          map[string]*frameTrackState `json:"tracks"`
}

type frameDecision struct {
	Candidate *Candidate
	Step      SimulationStep
	EventID   string
}

func (e *CustomEvaluator) EvaluateFrame(ctx context.Context, frame FrameInput) error {
	rows, err := e.st.ListEnabledFrameRuleRows(ctx)
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	for _, row := range rows {
		if frame.WallTimeMS < row.UpdatedAt {
			continue
		}
		rule, err := ruleFromRow(row)
		if err != nil {
			return err
		}
		if !contains(rule.Definition.Scope.StreamIDs, frame.StreamID) {
			continue
		}
		key := "frame:" + hashID(rule.ID, fmt.Sprint(rule.Revision), frame.StreamID)
		err = e.st.AdvanceRuleFrame(ctx, key, rule.ID, rule.Revision, now+86400000, func(raw string, history store.RuleVisitHistory) (store.RuleFrameAdvance, error) {
			var state frameRuntime
			if raw != "" {
				if err := json.Unmarshal([]byte(raw), &state); err != nil {
					return store.RuleFrameAdvance{}, err
				}
			}
			visits, decisions, err := advanceFrame(*rule, &state, frame, history)
			if err != nil {
				return store.RuleFrameAdvance{}, err
			}
			result := store.RuleFrameAdvance{Visits: visits}
			for _, decision := range decisions {
				cand := decision.Candidate
				if cand == nil {
					continue
				}
				candidate, err := json.Marshal(cand)
				if err != nil {
					return store.RuleFrameAdvance{}, err
				}
				result.Matches = append(result.Matches, store.RuleMatchRow{
					ID: cand.DedupKey, RuleID: rule.ID, StreamID: frame.StreamID, OccurredAt: frame.WallTimeMS,
					DetectionEventID: decision.EventID, PTS: frame.PTS.Value, CandidateJSON: string(candidate), CreatedAt: now,
				})
			}
			encoded, err := json.Marshal(state)
			result.State = string(encoded)
			return result, err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func advanceFrame(r Rule, s *frameRuntime, f FrameInput, history store.RuleVisitHistory) ([]store.RuleVisit, []frameDecision, error) {
	step := SimulationStep{EventID: f.id(), WallTimeMS: f.WallTimeMS}
	if contains(s.RetiredSessions, f.SessionID) || (s.Session == f.SessionID && (s.Frame >= f.FrameID || f.SourceEpoch < s.SourceEpoch)) ||
		(s.TimeMS > 0 && (f.WallTimeMS < s.TimeMS || s.Session != f.SessionID && f.WallTimeMS == s.TimeMS)) {
		step.Reason = "duplicate_or_out_of_order"
		return nil, []frameDecision{{Step: step}}, nil
	}
	d := r.Definition
	conf := d.When.Confirmation
	if conf == nil {
		conf = DefaultConfirmation()
	}
	poly, zoneName := resolveZone(f.Calibration, d.When.ZoneID)
	view := fmt.Sprint(f.CalibrationVersion)
	if d.When.ZoneID != "" && len(poly) > 0 {
		encoded, _ := json.Marshal(poly)
		view = hashID(view, string(encoded))
	}
	capability := d.When.Entity.Capability
	viewBlocked := f.StaleView || d.When.ZoneID != "" && len(poly) < 3
	modeReason := ruleTimeScope(d.Scope, f.Mode, f.WallTimeMS)
	interrupted := viewBlocked || f.Interrupted[capability] || modeReason != "" || f.Capabilities[capability] == "synthetic"
	viewChanged := s.View != "" && view != s.View
	sessionChanged := s.Session != "" && (s.Session != f.SessionID || s.SourceEpoch != f.SourceEpoch)
	gap := s.Frame > 0 && s.Session == f.SessionID && s.Frame+1 != f.FrameID
	resumed := s.Blocked || sessionChanged || viewChanged
	visits := []store.RuleVisit{}
	appendVisit := func(v *frameVisit) error {
		row, err := v.row(r, f, conf.LostGraceMS)
		if err == nil {
			visits = append(visits, row)
		}
		return err
	}
	if viewChanged || viewBlocked && !s.ViewBlocked {
		s.Epoch = f.WallTimeMS
		s.Shared = acceptedFrame{}
	}
	if viewChanged || sessionChanged || interrupted {
		for _, state := range s.Tracks {
			if ended := state.interrupt(); ended != nil {
				if err := appendVisit(ended); err != nil {
					return nil, nil, err
				}
			}
		}
		if viewChanged || d.When.StatisticsScope == "track" && sessionChanged {
			s.Tracks = nil
		}
	}
	if s.Session != "" && s.Session != f.SessionID {
		s.RetiredSessions = append(s.RetiredSessions, s.Session)
		if len(s.RetiredSessions) > 32 {
			s.RetiredSessions = s.RetiredSessions[1:]
		}
	}
	s.ViewBlocked = viewBlocked
	s.Session, s.SourceEpoch, s.Frame, s.TimeMS, s.View, s.Blocked = f.SessionID, f.SourceEpoch, f.FrameID, f.WallTimeMS, view, interrupted
	if interrupted {
		step.Reason = modeReason
		if step.Reason == "" {
			step.Reason = "observation_interrupted"
		}
		return visits, []frameDecision{{Step: step}}, nil
	}
	observations := classifyFrame(d, f, poly)
	keys := make([]string, 0, len(observations)+len(s.Tracks))
	for key := range observations {
		keys = append(keys, key)
	}
	for key := range s.Tracks {
		if _, found := observations[key]; !found {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys) // Simultaneous targets compete for shared cooldown deterministically.
	if s.Tracks == nil {
		s.Tracks = make(map[string]*frameTrackState)
	}
	var decisions []frameDecision
	for _, track := range keys {
		obs := observations[track]
		state := s.Tracks[track]
		if state == nil {
			if obs.presence == frameUnknown {
				continue
			}
			state = &frameTrackState{}
			s.Tracks[track] = state
		}
		scope := hashID(r.ID, fmt.Sprint(r.Revision), f.StreamID, d.When.ZoneID, view, fmt.Sprint(s.Epoch))
		if track != "" {
			scope = hashID(scope, f.SessionID, fmt.Sprint(f.SourceEpoch), track)
		}
		current, ended, transition, reason := advanceVisit(r, f, state, scope, obs, *conf, gap, resumed)
		accepted := &s.Shared
		if d.Then.Deduplication == "rule_entity_session" {
			accepted = &state.Accepted
		}
		decision, err := decideFrame(r, f, state, accepted, track, scope, zoneName,
			obs, current, ended, transition, reason, visits, history)
		if err != nil {
			return nil, nil, err
		}
		if ended != nil {
			if err := appendVisit(ended); err != nil {
				return nil, nil, err
			}
		}
		if current != nil {
			current.ZoneName = zoneName
			if err := appendVisit(current); err != nil {
				return nil, nil, err
			}
		}
		retainMS := max(conf.LostGraceMS, int64(d.Then.CooldownSeconds)*1000, d.When.AccumulationWindowMS)
		if track != "" && state.Visit == nil && state.PendingVisit == nil && len(state.Window) == 0 &&
			f.WallTimeMS-max(state.LastObservedMS, state.Accepted.At) > retainMS {
			delete(s.Tracks, track)
		}
		decisions = append(decisions, decision)
	}
	if len(decisions) == 0 {
		step.Reason = "waiting_for_valid_observation"
		decisions = append(decisions, frameDecision{Step: step})
	}
	return visits, decisions, nil
}

// SimulateFrames runs the same state machine with an isolated history adapter.
func SimulateFrames(d Definition, observations []FrameInput) ([]SimulationStep, error) {
	d = frameRuleDefaults(d)
	rule := Rule{ID: "simulation", Revision: 1, Definition: d}
	states := map[string]*frameRuntime{}
	closed := map[string][]store.RuleVisit{}
	steps := []SimulationStep{}
	for _, f := range observations {
		f.ReceivedAtMS = 0
		state := states[f.StreamID]
		if state == nil {
			state = &frameRuntime{}
			states[f.StreamID] = state
		}
		visits, decisions, err := advanceFrame(rule, state, f, func(scope string, after int64) ([]store.RuleVisit, error) {
			list := closed[scope]
			for len(list) > 0 && list[0].EndMS <= after {
				list = list[1:]
			}
			closed[scope] = list
			return list, nil
		})
		if err != nil {
			return nil, err
		}
		for _, v := range visits {
			if v.EndReason != "" {
				closed[v.ScopeKey] = append(closed[v.ScopeKey], v)
			}
		}
		for _, decision := range decisions {
			steps = append(steps, decision.Step)
		}
	}
	return steps, nil
}

func ruleTimeScope(scope RuleScope, mode string, at int64) string {
	if len(scope.Modes) > 0 && !contains(scope.Modes, mode) {
		return "mode_mismatch"
	}
	if sch := scope.Schedule; sch != nil {
		loc, err := time.LoadLocation(sch.Timezone)
		if err != nil {
			return "invalid_schedule"
		}
		clock := time.UnixMilli(at).In(loc).Format("15:04")
		within := clock >= sch.Start && clock < sch.End
		if strings.Compare(sch.Start, sch.End) > 0 {
			within = clock >= sch.Start || clock < sch.End
		}
		if !within {
			return "outside_schedule"
		}
	}
	return ""
}
