package rules

import (
	"context"
	"encoding/json"
	"fmt"
	"math"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

const alertSettingsKey = "alert_rules"

// RuleOptions controls whether a business rule may alert and how sensitive or
// noisy its rule-specific time windows are. Zero values for optional fields
// mean that the field is not used by that rule.
type RuleOptions struct {
	Enabled         bool    `json:"enabled"`
	Severity        string  `json:"severity"`
	CooldownSeconds int     `json:"cooldown_seconds"`
	WindowSeconds   int     `json:"window_seconds"`
	MinHits         int     `json:"min_hits"`
	DurationSeconds int     `json:"duration_seconds"`
	StillSeconds    int     `json:"still_seconds"`
	LyingSeconds    int     `json:"lying_seconds"`
	MinSignals      int     `json:"min_signals"`
	EnergyThreshold float64 `json:"energy_threshold"`
	STGCNThreshold  float64 `json:"stgcn_threshold"`
}

type AlertSettings struct {
	Rules map[string]RuleOptions `json:"rules"`
}

var ruleDefaults = map[string]RuleOptions{
	"fall":           {Enabled: true, Severity: "high", CooldownSeconds: 60, STGCNThreshold: 0.55},
	"fall_suspect":   {Enabled: true, Severity: "medium", CooldownSeconds: 60},
	"lying_long":     {Enabled: true, Severity: "high", CooldownSeconds: 300, DurationSeconds: 30},
	"illness":        {Enabled: true, Severity: "high", CooldownSeconds: 300, StillSeconds: 120, LyingSeconds: 60, MinSignals: 2, EnergyThreshold: 0.12},
	"inactive":       {Enabled: true, Severity: "medium", CooldownSeconds: 1800, DurationSeconds: 5400},
	"zone_dwell":     {Enabled: true, Severity: "high", CooldownSeconds: 300, WindowSeconds: 1200, MinHits: 60},
	"night_wander":   {Enabled: true, Severity: "medium", CooldownSeconds: 300},
	"child_danger":   {Enabled: true, Severity: "high", CooldownSeconds: 60},
	"intrusion":      {Enabled: true, Severity: "medium", CooldownSeconds: 120},
	"intrusion_away": {Enabled: true, Severity: "high", CooldownSeconds: 120},
	"fire":           {Enabled: true, Severity: "high", CooldownSeconds: 30, WindowSeconds: 6, MinHits: 2},
	"smoke":          {Enabled: true, Severity: "medium", CooldownSeconds: 60, WindowSeconds: 6, MinHits: 2},
	"cry":            {Enabled: true, Severity: "medium", CooldownSeconds: 120},
	"scream":         {Enabled: true, Severity: "high", CooldownSeconds: 60},
	"audio_alarm":    {Enabled: true, Severity: "high", CooldownSeconds: 30},
	"glass_break":    {Enabled: true, Severity: "high", CooldownSeconds: 60},
	"pet_distress":   {Enabled: true, Severity: "low", CooldownSeconds: 300},
	"cat_zone":       {Enabled: true, Severity: "low", CooldownSeconds: 120},
}

func DefaultAlertSettings() AlertSettings {
	settings := AlertSettings{Rules: make(map[string]RuleOptions, len(ruleDefaults))}
	for key, value := range ruleDefaults {
		settings.Rules[key] = value
	}
	return settings
}

// CurrentAlertSettings merges stored partial settings over defaults, so adding
// a new rule in a later version does not break older user configuration.
func CurrentAlertSettings(ctx context.Context, st *store.Store) AlertSettings {
	settings := DefaultAlertSettings()
	if st == nil {
		return settings
	}
	raw, err := st.GetSetting(ctx, alertSettingsKey)
	if err != nil {
		return settings
	}
	var saved struct {
		Rules map[string]json.RawMessage `json:"rules"`
	}
	if json.Unmarshal([]byte(raw), &saved) != nil {
		return settings
	}
	for key, value := range saved.Rules {
		defaults, ok := settings.Rules[key]
		if !ok {
			continue
		}
		if json.Unmarshal(value, &defaults) == nil && validRuleOptions(key, defaults) {
			settings.Rules[key] = defaults
		}
	}
	return settings
}

// MergeAlertSettings overlays a partial update on the current values and
// rejects unknown rule names or out-of-range settings.
func MergeAlertSettings(current AlertSettings, raw json.RawMessage) (AlertSettings, error) {
	var input struct {
		Rules map[string]json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return AlertSettings{}, fmt.Errorf("invalid alert settings JSON")
	}
	if input.Rules == nil {
		return AlertSettings{}, fmt.Errorf("rules must be an object")
	}
	for key, value := range input.Rules {
		options, ok := current.Rules[key]
		if !ok {
			return AlertSettings{}, fmt.Errorf("unknown alert rule %q", key)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(value, &fields); err != nil || fields == nil {
			return AlertSettings{}, fmt.Errorf("settings for %q must be an object", key)
		}
		if err := json.Unmarshal(value, &options); err != nil {
			return AlertSettings{}, fmt.Errorf("invalid settings for %q", key)
		}
		if !validRuleOptions(key, options) {
			return AlertSettings{}, fmt.Errorf("settings for %q are outside the supported range", key)
		}
		current.Rules[key] = options
	}
	return current, nil
}

func validRuleOptions(key string, options RuleOptions) bool {
	if options.Severity != "low" && options.Severity != "medium" && options.Severity != "high" {
		return false
	}
	if options.CooldownSeconds < 1 || options.CooldownSeconds > 86400 {
		return false
	}
	if options.WindowSeconds < 0 || options.WindowSeconds > 3600 || options.MinHits < 0 || options.MinHits > 1000 {
		return false
	}
	if options.DurationSeconds < 0 || options.DurationSeconds > 86400 || options.StillSeconds < 0 || options.StillSeconds > 86400 || options.LyingSeconds < 0 || options.LyingSeconds > 86400 {
		return false
	}
	if options.MinSignals < 0 || options.MinSignals > 6 {
		return false
	}
	if !finiteUnit(options.EnergyThreshold) || !finiteUnit(options.STGCNThreshold) {
		return false
	}
	switch key {
	case "fall":
		return true
	case "lying_long", "inactive":
		return options.DurationSeconds > 0
	case "illness":
		return options.LyingSeconds > 0 && options.StillSeconds > 0 && options.MinSignals >= 1
	case "zone_dwell", "fire", "smoke":
		return options.WindowSeconds > 0 && options.MinHits > 0
	default:
		return true
	}
}

func finiteUnit(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 && value <= 1
}
