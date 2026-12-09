package rules

import (
	"fmt"
	"sort"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

const AnalysisFrameKind = "analysis_frame"

type AnalysisFrame struct {
	SourceEpoch        int64             `json:"source_epoch,omitempty"`
	Kind               string            `json:"kind"`
	Version            int               `json:"version"`
	StreamID           string            `json:"stream_id"`
	SessionID          string            `json:"session_id"`
	FrameID            int64             `json:"frame_id"`
	WallTimeMS         int64             `json:"wall_time_ms"`
	PTS                FramePTS          `json:"pts"`
	CalibrationVersion int               `json:"calibration_version"`
	Capabilities       map[string]string `json:"capabilities"`
	Targets            []FrameTarget     `json:"targets"`
}

type FramePTS struct {
	Value    int64  `json:"value"`
	Timebase string `json:"timebase"`
}

type FrameTarget struct {
	Capability       string          `json:"capability"`
	EventID          string          `json:"event_id,omitempty"`
	TrackID          string          `json:"track_id,omitempty"`
	BBox             *BBox           `json:"bbox,omitempty"`
	Confidence       float64         `json:"confidence"`
	RawSpecies       string          `json:"raw_species,omitempty"`
	StableSpecies    string          `json:"stable_species,omitempty"`
	SpeciesConfirmed int64           `json:"species_confirmed_at_ms,omitempty"`
	Attributes       map[string]bool `json:"attributes,omitempty"`
}

// FrameInput captures the eligibility decisions used by live evaluation so
// historical simulation has the same positive and negative evidence.
type FrameInput struct {
	ReceivedAtMS int64 `json:"received_at_ms,omitempty"`
	AnalysisFrame
	Mode        string             `json:"mode"`
	Muted       map[string]bool    `json:"muted,omitempty"`
	Interrupted map[string]bool    `json:"interrupted,omitempty"`
	StaleView   bool               `json:"stale_view,omitempty"`
	Confidence  float64            `json:"confidence_threshold"`
	Calibration *store.Calibration `json:"calibration,omitempty"`
}

func (f FrameInput) id() string { return fmt.Sprintf("%s:%d", f.SessionID, f.FrameID) }

type framePresence int

const (
	frameUnknown framePresence = iota
	framePresent
	frameAbsent
)

type frameObservation struct {
	speciesUncertain bool
	presence         framePresence
	targets          []FrameTarget
}

func classifyFrame(d Definition, f FrameInput, polygon [][2]float64) map[string]frameObservation {
	result := map[string]frameObservation{}
	capability := d.When.Entity.Capability
	if f.Capabilities[capability] != "complete" {
		return result
	}

	overall := frameObservation{presence: frameAbsent}
	for _, target := range f.Targets {
		if target.Capability != capability {
			continue
		}
		presence := targetPresence(d, f, target, polygon)
		speciesUncertain := presence == frameUnknown && d.When.Entity.Attributes["species"] != "" && target.StableSpecies == ""
		overall.speciesUncertain = overall.speciesUncertain || speciesUncertain
		switch presence {
		case framePresent:
			overall.presence = framePresent
			overall.targets = append(overall.targets, target)
		case frameUnknown:
			if overall.presence != framePresent {
				overall.presence = frameUnknown
			}
		}
		if d.When.StatisticsScope == "track" && target.TrackID != "" {
			result[target.TrackID] = frameObservation{presence: presence, targets: []FrameTarget{target}, speciesUncertain: speciesUncertain}
		}
	}
	if d.When.StatisticsScope == "overall" {
		sort.Slice(overall.targets, func(i, j int) bool {
			return overall.targets[i].TrackID < overall.targets[j].TrackID
		})
		result[""] = overall
	}
	return result
}

func targetPresence(d Definition, f FrameInput, t FrameTarget, polygon [][2]float64) framePresence {
	inZone := true
	if len(polygon) > 0 {
		b := t.BBox
		if b == nil || !finiteUnit(b.X) || !finiteUnit(b.Y) || b.W <= 0 || b.H <= 0 ||
			!finiteUnit(b.W) || !finiteUnit(b.H) || b.X+b.W > 1.000001 || b.Y+b.H > 1.000001 {
			return frameUnknown
		}
		inZone = pointInZone(b.X+b.W/2, b.Y+b.H/2, polygon)
		if !inZone && d.When.StatisticsScope == "overall" {
			return frameAbsent
		}
	}
	if t.Confidence < max(d.When.ConfidenceThreshold, f.Confidence) || t.TrackID == "" {
		return frameUnknown
	}
	for key, expected := range d.When.Entity.Attributes {
		if key == "species" {
			if t.StableSpecies == "" {
				return frameUnknown
			}
			if t.StableSpecies != expected {
				return unmatchedTarget(d)
			}
			continue
		}
		if actual, exists := t.Attributes[key]; !exists {
			return frameUnknown
		} else if fmt.Sprint(actual) != expected {
			return unmatchedTarget(d)
		}
	}
	if !inZone {
		return frameAbsent
	}
	return framePresent
}

func unmatchedTarget(d Definition) framePresence {
	if d.When.StatisticsScope == "track" {
		return frameUnknown
	}
	return frameAbsent
}
