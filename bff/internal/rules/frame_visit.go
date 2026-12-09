package rules

import (
	"encoding/json"
	"strconv"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

type observationCounts struct {
	Frames  int `json:"frames"`
	Cat     int `json:"cat"`
	Dog     int `json:"dog"`
	Unknown int `json:"unknown"`
}

func (c *observationCounts) add(other observationCounts) {
	c.Frames += other.Frames
	c.Cat += other.Cat
	c.Dog += other.Dog
	c.Unknown += other.Unknown
}

func countTargets(targets []FrameTarget) observationCounts {
	counts := observationCounts{Frames: 1}
	for _, target := range targets {
		switch target.RawSpecies {
		case "cat":
			counts.Cat++
		case "dog":
			counts.Dog++
		default:
			if target.Capability == "PET" {
				counts.Unknown++
			}
		}
	}
	return counts
}

type frameReference struct {
	ID     string   `json:"frame_id"`
	TimeMS int64    `json:"wall_time_ms"`
	PTS    FramePTS `json:"pts"`
}

func (f FrameInput) reference() frameReference { return frameReference{f.id(), f.WallTimeMS, f.PTS} }

type visitTrack struct {
	First      frameReference    `json:"first"`
	Last       frameReference    `json:"last"`
	Counts     observationCounts `json:"counts"`
	LastTarget FrameTarget       `json:"target"`
}

type visitDecision struct {
	TimeMS       int64  `json:"wall_time_ms"`
	Reason       string `json:"reason"`
	MatchID      string `json:"match_id,omitempty"`
	SuppressedBy string `json:"suppressed_by,omitempty"`
	UntilMS      int64  `json:"cooldown_until_ms,omitempty"`
}

type frameVisit struct {
	SourceEpoch            int64 `json:"source_epoch,omitempty"`
	TrackEvidenceTruncated bool  `json:"track_evidence_truncated,omitempty"`
	LastReceiptMS          int64 `json:"last_receipt_ms,omitempty"`
	suppressedBy           string
	ZoneName               string                `json:"zone_name,omitempty"`
	Samples                []frameWindowHit      `json:"samples,omitempty"`
	ID                     string                `json:"id"`
	Scope                  string                `json:"scope"`
	Session                string                `json:"session_id"`
	Start                  frameReference        `json:"start"`
	Last                   frameReference        `json:"last"`
	Confirmed              frameReference        `json:"confirmed"`
	End                    frameReference        `json:"end"`
	ExitConfirmed          frameReference        `json:"exit_confirmed"`
	EndReason              string                `json:"end_reason,omitempty"`
	StartReason            string                `json:"start_reason"`
	Counts                 observationCounts     `json:"counts"`
	Tracks                 map[string]visitTrack `json:"tracks"`
	Concurrent             []FrameTarget         `json:"same_frame_targets,omitempty"`
	ConcurrentAt           *frameReference       `json:"same_frame,omitempty"`
	FirstTargets           []FrameTarget         `json:"first_targets"`
	ShortOcclusion         bool                  `json:"short_occlusion,omitempty"`
	Decisions              []visitDecision       `json:"decisions,omitempty"`
}

func newFrameVisit(f FrameInput, scope, reason string, targets []FrameTarget) *frameVisit {
	ref := f.reference()
	return &frameVisit{
		ID: "rv_" + hashID(scope, f.id()), Scope: scope, Session: f.SessionID, SourceEpoch: f.SourceEpoch,
		Start: ref, StartReason: reason, FirstTargets: targets,
		Tracks: make(map[string]visitTrack),
	}
}

func (v *frameVisit) observe(f FrameInput, targets []FrameTarget, bridged bool, sampleWindow int64) {
	v.Last = f.reference()
	v.LastReceiptMS = f.ReceivedAtMS
	v.ShortOcclusion = v.ShortOcclusion || bridged
	counts := countTargets(targets)
	v.Counts.add(counts)
	if sampleWindow > 0 {
		cutoff := f.WallTimeMS - sampleWindow
		first := 0
		for first < len(v.Samples) && v.Samples[first].timeMS() <= cutoff {
			first++
		}
		v.Samples = append(v.Samples[first:], newFrameWindowHit(f.WallTimeMS, counts))
	}
	for _, target := range targets {
		info, exists := v.Tracks[target.TrackID]
		if !exists {
			if len(v.Tracks) >= 128 {
				v.TrackEvidenceTruncated = true
				continue
			}
			info.First = v.Last
		}
		info.Last = v.Last
		info.LastTarget = target
		info.Counts.add(countTargets([]FrameTarget{target}))
		v.Tracks[target.TrackID] = info
	}
	if len(targets) > 1 && len(targets) >= len(v.Concurrent) {
		v.Concurrent = targets
		ref := v.Last
		v.ConcurrentAt = &ref
	}
}

func (v *frameVisit) end(reason string, end, confirmed frameReference) {
	v.EndReason = reason
	v.End = end
	v.ExitConfirmed = confirmed
}

func (v *frameVisit) record(d visitDecision) {
	// Preserve the initial decision and the most recent decisions for long dwell.
	if len(v.Decisions) >= 32 {
		v.Decisions = append(v.Decisions[:1], v.Decisions[2:]...)
	}
	v.Decisions = append(v.Decisions, d)
	v.suppressedBy = d.SuppressedBy
}

func (v *frameVisit) row(r Rule, f FrameInput, graceMS int64) (store.RuleVisit, error) {
	raw, err := json.Marshal(v)
	var suppressions []string
	if v.suppressedBy != "" {
		suppressions = []string{v.suppressedBy}
	}
	return store.RuleVisit{
		SuppressedBy: suppressions,
		ID:           v.ID, RuleID: r.ID, Revision: r.Revision, StreamID: f.StreamID,
		ZoneID: r.Definition.When.ZoneID, RuleName: r.Definition.Name, ZoneName: v.ZoneName, ScopeKey: v.Scope, SessionID: v.Session,
		StartMS: v.Start.TimeMS, LastMS: v.Last.TimeMS, EndMS: v.End.TimeMS,
		ConfirmedMS: v.Confirmed.TimeMS, EndReason: v.EndReason,
		ExpiresAt: max(v.LastReceiptMS, v.Last.TimeMS) + graceMS + 5000, JSON: string(raw),
	}, err
}

type frameTrackState struct {
	LastObservedMS int64            `json:"last_observed_ms"`
	Visit          *frameVisit      `json:"visit,omitempty"`
	PendingVisit   *frameVisit      `json:"pending_visit,omitempty"`
	ExitStart      frameReference   `json:"exit_start"`
	InHits         int              `json:"in_hits"`
	OutHits        int              `json:"out_hits"`
	Outside        bool             `json:"outside"`
	LastKnown      int64            `json:"last_known"`
	LastKind       framePresence    `json:"last_kind"`
	VisitReminder  int64            `json:"visit_reminder"`
	Window         []frameWindowHit `json:"window,omitempty"`
	CumulativeSent bool             `json:"cumulative_sent"`
	CumulativeHeld bool             `json:"cumulative_held"`
	Accepted       acceptedFrame    `json:"accepted"`
}

func (s *frameTrackState) clearPending() {
	s.PendingVisit = nil
	s.ExitStart = frameReference{}
	s.InHits = 0
	s.OutHits = 0
}

func (s *frameTrackState) interrupt() *frameVisit {
	visit := s.Visit
	if visit != nil {
		visit.end("observation_interrupted", visit.Last, frameReference{})
	}
	s.Visit = nil
	s.Outside = false
	s.LastKnown = 0
	s.LastKind = frameUnknown
	s.VisitReminder = 0
	s.clearPending()
	return visit
}

func advanceVisit(r Rule, f FrameInput, s *frameTrackState, scope string, obs frameObservation,
	c Confirmation, gap, resumed bool) (current, ended *frameVisit, transition, reason string) {
	at := f.WallTimeMS
	if gap || s.LastKnown > 0 && at-s.LastKnown > c.MaxObservationGapMS {
		s.clearPending()
	}
	// A completed exit has a timestamp anchored by its first valid outside sample.
	confirmingExit := obs.presence == frameAbsent && s.OutHits > 0 && s.OutHits+1 >= c.OutsideHits
	receiptExpired := s.Visit != nil && s.Visit.LastReceiptMS > 0 &&
		f.ReceivedAtMS-s.Visit.LastReceiptMS > c.LostGraceMS+5000
	if s.Visit != nil && (receiptExpired || at-s.Visit.Last.TimeMS > c.LostGraceMS && !confirmingExit) {
		ended = s.interrupt()
		resumed = true
	} else if s.Visit == nil && s.LastKnown > 0 && at-s.LastKnown > c.LostGraceMS {
		s.interrupt()
		resumed = true
	}

	previous := s.LastKind
	s.LastKind = obs.presence
	switch obs.presence {
	case frameUnknown:
		s.clearPending()
		if obs.speciesUncertain && s.Visit == nil {
			s.Outside = false // Confirming a species already in the zone does not establish entry.
		}
		return nil, ended, "", "waiting_for_valid_observation"
	case frameAbsent:
		s.LastKnown = at
		s.LastObservedMS = at
		s.PendingVisit, s.InHits = nil, 0
		if s.OutHits == 0 {
			s.ExitStart = f.reference()
		}
		s.OutHits++
		hits := c.OutsideHits
		if s.Visit == nil && r.Definition.When.StatisticsScope == "track" {
			hits = 1 // A known position outside the zone establishes a track baseline.
		}
		if s.OutHits < hits {
			return nil, ended, "", "waiting_for_exit_" + strconv.Itoa(s.OutHits) + "_of_" + strconv.Itoa(hits)
		}
		s.OutHits = hits
		s.Outside = true
		if s.Visit == nil {
			return nil, ended, "", "outside_scope"
		}
		ended = s.Visit
		endReason := "confirmed_exit"
		if r.Definition.When.StatisticsScope == "overall" {
			endReason = "confirmed_empty"
			if len(r.Definition.When.Entity.Attributes) > 0 {
				endReason = "confirmed_match_absent"
			}
		}
		ended.end(endReason, s.ExitStart, f.reference())
		s.Visit, s.VisitReminder = nil, 0
		return nil, ended, "exit", "visit_ended"
	case framePresent:
		s.LastKnown = at
		s.LastObservedMS = at
		s.OutHits, s.ExitStart = 0, frameReference{}
		if s.Visit != nil {
			s.Visit.observe(f, obs.targets, gap || previous != framePresent, r.Definition.When.AccumulationWindowMS)
			return s.Visit, ended, "", "present"
		}
		if s.PendingVisit == nil {
			start := "first_seen_inside"
			if s.Outside {
				start = "observed_entry"
			} else if resumed {
				start = "resumed_inside"
			}
			s.PendingVisit = newFrameVisit(f, scope, start, obs.targets)
		}
		s.PendingVisit.observe(f, obs.targets, false, r.Definition.When.AccumulationWindowMS)
		s.InHits++
		confirmEntry := r.Definition.When.Event != "presence.started" &&
			r.Definition.When.Event != "detection.match" && r.Definition.When.Event != "window.count_reached"
		if s.Outside && confirmEntry && s.InHits < c.InsideHits {
			return nil, ended, "", "waiting_for_entry_" + strconv.Itoa(s.InHits) + "_of_" + strconv.Itoa(c.InsideHits)
		}
		s.Visit, s.PendingVisit, s.InHits = s.PendingVisit, nil, 0
		s.Visit.Confirmed = f.reference()
		s.VisitReminder = 0
		transition = "baseline"
		if s.Outside && confirmEntry {
			transition = "entry"
		}
		s.Outside = false
		return s.Visit, ended, transition, "visit_started"
	}
	panic("invalid frame presence")
}
