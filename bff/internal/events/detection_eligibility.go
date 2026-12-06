package events

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

// detectionEligible applies current administrative choices before a queued
// observation can advance either legacy or custom rule state. Already confirmed
// durable matches deliberately finish their materialization independently.
func (c *Consumer) detectionEligible(ctx context.Context, p rawDetectionPayload, stream *store.Stream) (eligible bool, mute bool, err error) {
	if stream == nil || !stream.Enabled {
		return false, false, nil
	}
	raw, err := c.st.GetSetting(ctx, "notifications")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, false, err
	}
	if err == nil {
		var settings map[string]json.RawMessage
		if json.Unmarshal([]byte(raw), &settings) != nil || settings == nil {
			return false, false, fmt.Errorf("detector settings unavailable: invalid configuration")
		}
		if encoded, exists := settings["quiet_hours"]; exists {
			var quiet store.QuietHours
			if err := json.Unmarshal(encoded, &quiet); err != nil {
				return false, false, err
			}
			if quiet.Active(time.UnixMilli(p.WallTimeMS)) {
				if quiet.Mode == "pause_analysis" {
					return false, false, nil
				}
				mute = quiet.Mode == "mute_alerts"
			}
		}
		if encoded, exists := settings["enabled_detectors"]; exists {
			var detectors []string
			if string(encoded) == "null" || json.Unmarshal(encoded, &detectors) != nil {
				return false, false, fmt.Errorf("detector settings unavailable: invalid enabled_detectors")
			}
			source := detectorForObservation(p.Type)
			enabled := false
			for _, detector := range detectors {
				if !validDetector(detector) {
					return false, false, fmt.Errorf("detector settings unavailable: unknown detector")
				}
				if detector == source {
					enabled = true
				}
			}
			if !enabled {
				return false, false, nil
			}
		}
	}
	off, err := c.st.GetSetting(ctx, "stream:analysis:off:"+p.StreamID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, false, err
	}
	if off == "1" {
		return false, false, nil
	}
	if c.rdb != nil {
		// Redis metadata is advisory for this gate: temporary Redis failure must
		// not disable unrelated stateless detections. Spatial state has its own
		// explicit calibration/degradation gate in HandleRawDetection.
		if off, err := c.rdb.Get(ctx, "stream:analysis:off:"+p.StreamID).Result(); err == nil && (off == "1" || off == "true") {
			return false, false, nil
		}
		if active, err := c.rdb.Get(ctx, "stream:session:"+p.StreamID).Result(); err == nil && active != "" && p.SessionID != active {
			return false, false, nil
		}
	}
	return true, mute, nil
}
func detectorForObservation(kind string) string {
	switch kind {
	case "PERSON":
		return "person"
	case "PET":
		return "pet"
	case "POSE":
		return "pose"
	case "FIRE":
		return "fire"
	case "SMOKE":
		return "smoke"
	case "CRY", "SCREAM", "AUDIO_ALARM", "GLASS_BREAK", "PET_VOCAL":
		return "audio"
	}
	return ""
}
func validDetector(detector string) bool {
	switch detector {
	case "person", "pet", "pose", "fire", "smoke", "audio", "stgcn":
		return true
	}
	return false
}
