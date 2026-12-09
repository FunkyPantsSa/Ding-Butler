package rules

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func decideFrame(r Rule, f FrameInput, s *frameTrackState, last *acceptedFrame,
	track, scope, zoneName string, obs frameObservation, visit, ended *frameVisit,
	transition, reason string, changes []store.RuleVisit, history store.RuleVisitHistory) (frameDecision, error) {
	d := r.Definition
	at := f.WallTimeMS
	ev := map[string]any{
		"schema_version": d.SchemaVersion, "capability": d.When.Entity.Capability,
		"trigger": d.When.Event, "statistics_scope": d.When.StatisticsScope,
		"frame": f.reference(), "session_id": f.SessionID, "source_epoch": f.SourceEpoch, "calibration_version": f.CalibrationVersion,
		"cooldown_seconds": d.Then.CooldownSeconds, "cooldown_scope": d.Then.Deduplication,
	}
	if species := d.When.Entity.Attributes["species"]; species != "" {
		ev["species"] = species
	}
	if d.When.ZoneID != "" {
		ev["zone_id"], ev["zone_name"] = d.When.ZoneID, zoneName
	}
	if track != "" {
		ev["track_id"] = track
	}
	present := obs.presence == framePresent
	confirmedExit := transition == "exit"
	counts := observationCounts{}
	if present {
		counts = countTargets(obs.targets)
	}
	validTargets := obs.targets
	if !present && !confirmedExit {
		validTargets = nil
	}
	ev["frame_targets"] = validTargets
	if transition != "" {
		ev["transition"] = transition
	}
	evidenceVisit := visit
	if evidenceVisit == nil {
		evidenceVisit = ended
	}
	if evidenceVisit != nil {
		ev["visit_id"] = evidenceVisit.ID
		ev["entry_wall_ms"] = evidenceVisit.Start.TimeMS
		ev["start_reason"] = evidenceVisit.StartReason
		ev["entry_frame"] = evidenceVisit.Start
		ev["entry_confirmed_frame"] = evidenceVisit.Confirmed
		ev["short_occlusion"] = evidenceVisit.ShortOcclusion
		ev["observed_duration_ms"] = evidenceVisit.Last.TimeMS - evidenceVisit.Start.TimeMS
		if evidenceVisit.EndReason != "" {
			ev["end_reason"] = evidenceVisit.EndReason
			ev["observed_duration_ms"] = evidenceVisit.End.TimeMS - evidenceVisit.Start.TimeMS
			ev["exit_wall_ms"] = evidenceVisit.End.TimeMS
			if confirmedExit {
				ev["exit_confirmed_wall_ms"] = evidenceVisit.ExitConfirmed.TimeMS
			}
		}
	}

	triggers := false
	switch d.When.Event {
	case "detection.match":
		triggers = present
	case "presence.started":
		triggers = visit != nil && (transition == "baseline" || transition == "entry")
	case "zone.entered":
		triggers = transition == "entry"
		if visit != nil {
			counts = visit.Counts
		}
	case "zone.exited":
		triggers = confirmedExit
		if ended != nil {
			counts = ended.Counts
		}
	case "zone.visit_recorded":
		// Visit updates are persisted alongside evaluation even without a match.
	case "zone.dwell_threshold":
		if visit != nil {
			counts = visit.Counts
			if present && visit.Last.TimeMS-visit.Start.TimeMS >= d.When.DurationMS {
				repeat := int64(d.Then.RepeatEverySeconds) * 1000
				triggers = s.VisitReminder == 0 || repeat > 0 && at-s.VisitReminder >= repeat
				if !triggers {
					reason = "visit_already_reminded"
				}
			}
		}
		ev["minimum_duration_ms"] = d.When.DurationMS
	case "window.count_reached":
		window := d.When.Window
		cutoff := at - window.WindowMS
		start := sort.Search(len(s.Window), func(i int) bool { return s.Window[i].timeMS() > cutoff })
		s.Window = s.Window[start:]
		reachedBefore := len(s.Window) >= window.MinHits
		if present {
			s.Window = append(s.Window, newFrameWindowHit(at, counts))
		}
		triggers = present && len(s.Window) >= window.MinHits && (!reachedBefore || window.TriggerMode == "every_hit")
		counts = observationCounts{}
		for _, hit := range s.Window {
			counts.add(hit.counts())
		}
		ev["window_ms"], ev["min_hits"], ev["hit_count"] = window.WindowMS, window.MinHits, len(s.Window)
		if present && !triggers {
			reason = "window_not_reached"
			if reachedBefore {
				reason = "window_already_reached"
			}
		}
	case "presence.accumulated_dwell":
		// Keep the threshold state while the current visit is waiting for a
		// confirmed exit. Dropping the open span here would rearm the alert
		// before the same span returns as a completed visit.
		if visit == nil && ended == nil && s.Visit != nil {
			break
		}
		if obs.presence != frameUnknown && (present || s.CumulativeHeld || s.CumulativeSent) || ended != nil {
			duration, spans, tally, err := accumulatedDwell(scope, at, d.When.AccumulationWindowMS, visit, ended, changes, history)
			if err != nil {
				return frameDecision{}, err
			}
			ev["observed_duration_ms"], ev["accumulation_window_ms"] = duration, d.When.AccumulationWindowMS
			ev["minimum_duration_ms"], ev["segments"] = d.When.DurationMS, spans
			counts = tally
			if visit != nil && transition != "" && s.CumulativeSent {
				// During an absence the rolling window may have dropped below
				// threshold between two samples. The new visit can rearm it.
				before, _, _, err := accumulatedDwell(scope, visit.Start.TimeMS, d.When.AccumulationWindowMS, nil, ended, changes, history)
				if err != nil {
					return frameDecision{}, err
				}
				if before < d.When.DurationMS {
					s.CumulativeSent = false
				}
			}
			if duration < d.When.DurationMS {
				s.CumulativeSent, s.CumulativeHeld = false, false
			} else if present || confirmedExit || s.CumulativeHeld && obs.presence == frameAbsent {
				triggers = !s.CumulativeSent
				if evidenceVisit == nil && len(spans) > 0 {
					ev["visit_id"] = spans[len(spans)-1].VisitID
				}
				if !triggers {
					reason = "cumulative_already_reminded"
				}
			}
		}
	}
	ev["observation_counts"] = counts
	for _, target := range obs.targets {
		if present && track != "" {
			ev["stable_species"] = target.StableSpecies
			ev["species_confirmed_at_ms"] = target.SpeciesConfirmed
		}
	}
	step := SimulationStep{EventID: f.id(), WallTimeMS: at, Reason: reason, Evidence: ev}
	result := frameDecision{Step: step}
	if !triggers {
		return result, nil
	}
	decision := visitDecision{TimeMS: at, Reason: "matched"}
	until := last.At + int64(d.Then.CooldownSeconds)*1000
	if f.Muted[d.When.Entity.Capability] {
		decision.Reason = "alerts_muted"
	} else if last.At > 0 && at < until {
		decision.Reason, decision.SuppressedBy, decision.UntilMS = "cooldown_active", last.ID, until
	}
	result.Step.Reason = decision.Reason
	if decision.UntilMS > 0 {
		ev["cooldown_until_ms"], ev["suppressed_by"] = decision.UntilMS, decision.SuppressedBy
	}
	if decision.Reason == "matched" {
		id := "rm_" + hashID(scope, f.id(), d.When.Event)
		decision.MatchID = id
		ev["match_id"] = id
		ev["definition"] = d
		ev["cooldown_until_ms"] = at + int64(d.Then.CooldownSeconds)*1000
		ids := []string{}
		for _, target := range validTargets {
			if target.EventID != "" {
				ids = append(ids, target.EventID)
			}
		}
		if len(ids) > 0 {
			result.EventID = ids[0]
			ev["detection_event_ids"] = ids
		}
		result.Step.Matched = true
		result.Candidate = &Candidate{
			RuleID: r.ID, RuleName: d.Name, RuleVersion: r.Revision, MatchIdentity: true,
			EventType: d.Then.EventType, Severity: d.Then.Severity, Summary: d.Name, DedupKey: id, Evidence: ev,
		}
		*last = acceptedFrame{At: at, ID: id}
		if d.When.Event == "zone.dwell_threshold" {
			s.VisitReminder = at
		}
		if d.When.Event == "presence.accumulated_dwell" {
			s.CumulativeSent, s.CumulativeHeld = true, false
		}
	} else if d.When.Event == "presence.accumulated_dwell" {
		s.CumulativeHeld = true
	}
	if evidenceVisit != nil {
		evidenceVisit.record(decision)
	}
	return result, nil
}

type dwellContribution struct {
	VisitID string `json:"visit_id"`
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	TimeMS  int64  `json:"duration_ms"`
}

func accumulatedDwell(scope string, at, window int64, current, ended *frameVisit,
	changes []store.RuleVisit, history store.RuleVisitHistory) (int64, []dwellContribution, observationCounts, error) {
	cutoff := at - window
	saved, err := history(scope, cutoff)
	if err != nil {
		return 0, nil, observationCounts{}, err
	}
	var spans []dwellContribution
	counts := observationCounts{}
	seen := map[string]bool{}
	add := func(visit *frameVisit, start, end int64) {
		if seen[visit.ID] || visit.Scope != scope {
			return
		}
		seen[visit.ID] = true
		start, end = max(start, cutoff), min(end, at)
		if start < end {
			spans = append(spans, dwellContribution{VisitID: visit.ID, StartMS: start, EndMS: end})
		}
		for _, sample := range visit.Samples {
			if sample.timeMS() > cutoff && sample.timeMS() <= end {
				counts.add(sample.counts())
			}
		}
	}
	for _, v := range []*frameVisit{ended, current} {
		if v != nil {
			end := v.Last.TimeMS
			if v.EndReason != "" {
				end = v.End.TimeMS
			}
			add(v, v.Start.TimeMS, end)
		}
	}
	for _, rows := range [][]store.RuleVisit{changes, saved} {
		for _, row := range rows {
			if row.ScopeKey != scope || row.EndMS <= cutoff || seen[row.ID] {
				continue
			}
			var visit frameVisit
			if err := json.Unmarshal([]byte(row.JSON), &visit); err != nil {
				return 0, nil, observationCounts{}, fmt.Errorf("read visit %s: %w", row.ID, err)
			}
			add(&visit, row.StartMS, row.EndMS)
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].StartMS < spans[j].StartMS })
	var total, lastEnd int64
	for i := range spans {
		span := &spans[i]
		span.TimeMS = max(0, span.EndMS-max(span.StartMS, lastEnd))
		total += span.TimeMS
		lastEnd = max(lastEnd, span.EndMS)
	}
	return total, spans, counts, nil
}
