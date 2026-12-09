package rules

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
)

var ErrRevisionConflict = store.ErrRuleRevisionConflict
var ErrLimit = store.ErrRuleLimit

type Rule struct {
	ID         string     `json:"id"`
	Revision   int        `json:"revision"`
	BuiltinKey string     `json:"builtin_key,omitempty"`
	CreatedAt  int64      `json:"created_at"`
	UpdatedAt  int64      `json:"updated_at"`
	Definition Definition `json:"definition"`
}

func ruleFromRow(row store.AlertRuleRow) (*Rule, error) {
	var d Definition
	if err := json.Unmarshal([]byte(row.DefinitionJSON), &d); err != nil {
		return nil, err
	}
	return &Rule{ID: row.ID, Revision: row.Revision, BuiltinKey: row.BuiltinKey, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt, Definition: d}, nil
}

var builtinNames = map[string]string{"fall": "跌倒", "fall_suspect": "疑似跌倒", "lying_long": "非休息区久卧", "illness": "疑似突发不适", "inactive": "长时间无明显动作", "zone_dwell": "卫生间窗口停留", "night_wander": "夜间离开卧室", "child_danger": "儿童靠近危险区", "intrusion": "人员进入危险区", "intrusion_away": "无人值守移动人员", "fire": "明火", "smoke": "烟雾", "cry": "婴儿哭声", "scream": "呼救 / 尖叫", "audio_alarm": "报警器声音", "glass_break": "玻璃碎裂声", "pet_distress": "宠物异常叫声", "cat_zone": "宠物进入区域"}

func builtinDefinition(key string, o RuleOptions) Definition {
	cap := map[string]string{"fire": "FIRE", "smoke": "SMOKE", "cry": "CRY", "scream": "SCREAM", "audio_alarm": "AUDIO_ALARM", "glass_break": "GLASS_BREAK", "pet_distress": "PET_VOCAL", "cat_zone": "PET", "intrusion": "PERSON", "intrusion_away": "PERSON", "zone_dwell": "PERSON", "night_wander": "PERSON"}[key]
	if cap == "" {
		cap = "POSE"
	}
	return Definition{SchemaVersion: 1, Name: builtinNames[key], Description: "兼容已有告警语义的内置模板", Enabled: o.Enabled, Scope: RuleScope{StreamIDs: []string{}}, When: RuleTrigger{Event: "legacy.builtin", Entity: RuleEntity{Capability: cap}}, Then: RuleAction{EventType: key, Severity: o.Severity, Channels: "inherit", Deduplication: "rule_camera", CooldownSeconds: o.CooldownSeconds}, Legacy: &o}
}
func EnsureBuiltins(ctx context.Context, st *store.Store) error {
	if st == nil {
		return nil
	}
	existing, err := st.ListAlertRuleRows(ctx)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, row := range existing {
		known[row.BuiltinKey] = true
	}
	if len(known) == len(ruleDefaults) {
		return nil
	}
	current, err := loadLegacyAlertSettings(ctx, st)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(ruleDefaults))
	for k := range ruleDefaults {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if known[k] {
			continue
		}
		d := builtinDefinition(k, current.Rules[k])
		raw, _ := json.Marshal(d)
		now := time.Now().UnixMilli()
		if _, err := st.InsertAlertRuleRow(ctx, store.AlertRuleRow{ID: "builtin_" + k, Name: d.Name, Enabled: d.Enabled, DefinitionJSON: string(raw), SchemaVersion: 1, Revision: 1, BuiltinKey: k, CreatedAt: now, UpdatedAt: now}, "legacy_migration", true); err != nil {
			return err
		}
	}
	return nil
}
func ListRules(ctx context.Context, st *store.Store) ([]Rule, error) {
	if err := EnsureBuiltins(ctx, st); err != nil {
		return nil, err
	}
	rows, err := st.ListAlertRuleRows(ctx)
	if err != nil {
		return nil, err
	}
	out := []Rule{}
	for _, row := range rows {
		r, err := ruleFromRow(row)
		if err != nil {
			return nil, fmt.Errorf("invalid stored rule %s", row.ID)
		}
		out = append(out, *r)
	}
	return out, nil
}
func GetRule(ctx context.Context, st *store.Store, id string) (*Rule, error) {
	row, err := st.GetAlertRuleRow(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		if migrateErr := EnsureBuiltins(ctx, st); migrateErr != nil {
			return nil, migrateErr
		}
		row, err = st.GetAlertRuleRow(ctx, id)
	}
	if err != nil {
		return nil, err
	}
	return ruleFromRow(*row)
}
func CreateRule(ctx context.Context, st *store.Store, d Definition, source string) (*Rule, error) {
	if d.Legacy != nil || d.When.Event == "legacy.builtin" {
		return nil, &DefinitionError{[]FieldError{{"when.event", "内置规则请编辑原模板；自定义规则请选择检测或区域触发"}}}
	}
	d = NewWindowDefaults(d)
	if errs := ValidateDefinition(d); len(errs) > 0 {
		return nil, &DefinitionError{errs}
	}
	if err := EnsureBuiltins(ctx, st); err != nil {
		return nil, err
	}
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	raw, _ := json.Marshal(d)
	row := store.AlertRuleRow{ID: "ar_" + hex.EncodeToString(token), Name: d.Name, Enabled: d.Enabled, DefinitionJSON: string(raw), SchemaVersion: d.SchemaVersion, Revision: 1, CreatedAt: now, UpdatedAt: now}
	if _, err := st.InsertAlertRuleRow(ctx, row, source, false); err != nil {
		return nil, err
	}
	return ruleFromRow(row)
}
func UpdateRule(ctx context.Context, st *store.Store, id string, expected int, d Definition, source string) (*Rule, error) {
	if d.SchemaVersion == 2 {
		d = frameRuleDefaults(d)
	}
	if errs := ValidateDefinition(d); len(errs) > 0 {
		return nil, &DefinitionError{errs}
	}
	row, err := st.GetAlertRuleRow(ctx, id)
	if err != nil {
		return nil, err
	}
	if expected != row.Revision {
		return nil, ErrRevisionConflict
	}
	if d.SchemaVersion < row.SchemaVersion {
		return nil, &DefinitionError{[]FieldError{{"schema_version", "当前规则需要支持其定义版本的编辑器"}}}
	}
	if d.SchemaVersion == 1 && d.When.Event == "window.count_reached" && d.When.Window != nil {
		original, err := ruleFromRow(*row)
		if err != nil {
			return nil, err
		}
		if old := original.Definition.When.Window; original.Definition.When.Event == d.When.Event && old != nil {
			window := *d.When.Window
			if window.TriggerMode == "" {
				window.TriggerMode = old.TriggerMode
			}
			if window.CountScope == "" && (old.CountScope != "target" || windowTracksTargets(d.When.Entity.Capability)) {
				window.CountScope = old.CountScope
			}
			d.When.Window = &window
			if window.TriggerMode == "threshold_crossing" {
				d = NewWindowDefaults(d)
			}
		} else {
			d = NewWindowDefaults(d)
		}
	}
	if row.BuiltinKey != "" {
		original, err := ruleFromRow(*row)
		if err != nil {
			return nil, err
		}
		oldStructure, _ := json.Marshal(struct {
			Scope     RuleScope
			When      RuleTrigger
			EventType string
			Channels  string
			Dedup     string
			Repeat    int
		}{original.Definition.Scope, original.Definition.When, original.Definition.Then.EventType, original.Definition.Then.Channels, original.Definition.Then.Deduplication, original.Definition.Then.RepeatEverySeconds})
		newStructure, _ := json.Marshal(struct {
			Scope     RuleScope
			When      RuleTrigger
			EventType string
			Channels  string
			Dedup     string
			Repeat    int
		}{d.Scope, d.When, d.Then.EventType, d.Then.Channels, d.Then.Deduplication, d.Then.RepeatEverySeconds})
		if string(oldStructure) != string(newStructure) {
			return nil, &DefinitionError{[]FieldError{{"when", "内置规则仅支持名称、开关、等级、冷却和原有阈值；请新建自定义规则以组合条件"}}}
		}
		if d.Legacy == nil || d.When.Event != "legacy.builtin" || !validRuleOptions(row.BuiltinKey, *d.Legacy) {
			return nil, &DefinitionError{[]FieldError{{"legacy", "内置规则参数无效"}}}
		}
		d.Legacy.Enabled = d.Enabled
		d.Legacy.Severity = d.Then.Severity
		d.Legacy.CooldownSeconds = d.Then.CooldownSeconds
		if !validRuleOptions(row.BuiltinKey, *d.Legacy) {
			return nil, &DefinitionError{[]FieldError{{"legacy", "内置规则参数无效"}}}
		}
	} else if d.Legacy != nil || d.When.Event == "legacy.builtin" {
		return nil, &DefinitionError{[]FieldError{{"legacy", "自定义规则不能执行内置适配器"}}}
	}
	raw, _ := json.Marshal(d)
	row.Name = d.Name
	row.Enabled = d.Enabled
	row.DefinitionJSON = string(raw)
	row.SchemaVersion = d.SchemaVersion
	row.UpdatedAt = time.Now().UnixMilli()
	if err := st.UpdateAlertRuleRow(ctx, *row, expected, source); err != nil {
		return nil, err
	}
	row.Revision++
	return ruleFromRow(*row)
}
func DeleteRule(ctx context.Context, st *store.Store, id string, expected int, source string) error {
	row, err := st.GetAlertRuleRow(ctx, id)
	if err != nil {
		return err
	}
	if expected != row.Revision {
		return ErrRevisionConflict
	}
	r, err := ruleFromRow(*row)
	if err != nil {
		return err
	}
	if row.BuiltinKey != "" {
		r.Definition.Enabled = false
		_, err = UpdateRule(ctx, st, id, expected, r.Definition, source)
		return err
	}
	row.DeletedAt = time.Now().UnixMilli()
	row.UpdatedAt = row.DeletedAt
	row.Enabled = false
	r.Definition.Enabled = false
	raw, err := json.Marshal(r.Definition)
	if err != nil {
		return err
	}
	row.DefinitionJSON = string(raw)
	return st.UpdateAlertRuleRow(ctx, *row, expected, source+":archive")
}

// SaveAlertSettings is the compatibility write adapter. Builtin definitions are
// authoritative; the original settings blob is retained for rollback only.
func SaveAlertSettings(ctx context.Context, st *store.Store, settings AlertSettings, source string) error {
	if err := EnsureBuiltins(ctx, st); err != nil {
		return err
	}
	rows := []store.AlertRuleRow{}
	for key, o := range settings.Rules {
		if _, known := ruleDefaults[key]; !known || !validRuleOptions(key, o) {
			return fmt.Errorf("invalid builtin options")
		}
		row, err := st.GetAlertRuleRow(ctx, "builtin_"+key)
		if err != nil {
			return err
		}
		r, err := ruleFromRow(*row)
		if err != nil {
			return err
		}
		if r.Definition.Legacy != nil && *r.Definition.Legacy == o {
			continue
		}
		d := r.Definition
		d.Enabled = o.Enabled
		d.Then.Severity = o.Severity
		d.Then.CooldownSeconds = o.CooldownSeconds
		d.Legacy = &o
		raw, _ := json.Marshal(d)
		row.DefinitionJSON = string(raw)
		row.Enabled = o.Enabled
		row.UpdatedAt = time.Now().UnixMilli()
		rows = append(rows, *row)
	}
	raw, _ := json.Marshal(settings)
	return st.SaveBuiltinAlertRuleRows(ctx, rows, source, string(raw))
}
