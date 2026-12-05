package rules

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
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

// loadLegacyAlertSettings merges old partial configuration during migration.
func loadLegacyAlertSettings(ctx context.Context, st *store.Store) (AlertSettings, error) {
	settings := DefaultAlertSettings()
	if st == nil {
		return settings, nil
	}
	raw, err := st.GetSetting(ctx, alertSettingsKey)
	if errors.Is(err, sql.ErrNoRows) {
		return settings, nil
	}
	if err != nil {
		return AlertSettings{}, err
	}
	var saved struct {
		Rules map[string]json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal([]byte(raw), &saved); err != nil {
		return AlertSettings{}, fmt.Errorf("invalid legacy alert settings")
	}
	if saved.Rules == nil {
		return AlertSettings{}, fmt.Errorf("legacy alert settings has no rules object")
	}
	for key, value := range saved.Rules {
		defaults, known := settings.Rules[key]
		if !known {
			continue
		}
		if err := json.Unmarshal(value, &defaults); err != nil || !validRuleOptions(key, defaults) {
			return AlertSettings{}, fmt.Errorf("invalid legacy rule %s", key)
		}
		settings.Rules[key] = defaults
	}
	return settings, nil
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

// LoadAlertSettings reads the authoritative builtin definitions. Failure pauses
// evaluation and leaves observations pending, rather than enabling defaults.
func LoadAlertSettings(ctx context.Context, st *store.Store) (AlertSettings, error) {
	settings := DefaultAlertSettings()
	if st == nil {
		return settings, nil
	}
	if err := EnsureBuiltins(ctx, st); err != nil {
		return AlertSettings{}, err
	}
	rows, err := st.ListAlertRuleRows(ctx)
	if err != nil {
		return AlertSettings{}, err
	}
	seen := map[string]bool{}
	for _, row := range rows {
		if row.BuiltinKey == "" {
			continue
		}
		if _, known := ruleDefaults[row.BuiltinKey]; !known {
			return AlertSettings{}, fmt.Errorf("unknown stored builtin rule")
		}
		var d Definition
		if json.Unmarshal([]byte(row.DefinitionJSON), &d) != nil || d.Legacy == nil || !validRuleOptions(row.BuiltinKey, *d.Legacy) || d.Enabled != d.Legacy.Enabled || row.Enabled != d.Enabled {
			return AlertSettings{}, fmt.Errorf("invalid stored builtin rule %s", row.BuiltinKey)
		}
		settings.Rules[row.BuiltinKey] = *d.Legacy
		seen[row.BuiltinKey] = true
	}
	if len(seen) != len(ruleDefaults) {
		return AlertSettings{}, fmt.Errorf("incomplete builtin rule repository")
	}
	return settings, nil
}

// CurrentAlertSettings remains a compatibility helper. Callers that execute
// rules or serve configuration use LoadAlertSettings so errors are explicit.
func CurrentAlertSettings(ctx context.Context, st *store.Store) AlertSettings {
	settings, err := LoadAlertSettings(ctx, st)
	if err == nil {
		return settings
	}
	log.Printf("[rules] operation=load_alert_settings status=failed error_type=%T", err)
	settings = DefaultAlertSettings()
	for key, options := range settings.Rules {
		options.Enabled = false
		settings.Rules[key] = options
	}
	return settings
}
