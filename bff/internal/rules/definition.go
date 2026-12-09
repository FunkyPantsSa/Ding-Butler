package rules

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

type Definition struct {
	SchemaVersion int          `json:"schema_version"`
	Name          string       `json:"name"`
	Description   string       `json:"description,omitempty"`
	Enabled       bool         `json:"enabled"`
	Scope         RuleScope    `json:"scope"`
	When          RuleTrigger  `json:"when"`
	Then          RuleAction   `json:"then"`
	Legacy        *RuleOptions `json:"legacy,omitempty"`
}
type RuleScope struct {
	StreamIDs []string      `json:"stream_ids"`
	Modes     []string      `json:"modes,omitempty"`
	Schedule  *RuleSchedule `json:"schedule,omitempty"`
}
type RuleSchedule struct {
	Start    string `json:"start"`
	End      string `json:"end"`
	Timezone string `json:"timezone"`
}
type RuleTrigger struct {
	StatisticsScope      string              `json:"statistics_scope,omitempty"`
	AccumulationWindowMS int64               `json:"accumulation_window_ms,omitempty"`
	Event                string              `json:"event"`
	Entity               RuleEntity          `json:"entity"`
	ZoneID               string              `json:"zone_id,omitempty"`
	ConfidenceThreshold  float64             `json:"confidence_threshold,omitempty"`
	Confirmation         *Confirmation       `json:"confirmation,omitempty"`
	DurationMS           int64               `json:"duration_ms,omitempty"`
	Window               *RuleWindow         `json:"window,omitempty"`
	Attribute            *AttributeThreshold `json:"attribute,omitempty"`
}
type RuleEntity struct {
	Capability string            `json:"capability"`
	Attributes map[string]string `json:"attributes,omitempty"`
}
type Confirmation struct {
	InsideHits          int   `json:"inside_hits"`
	OutsideHits         int   `json:"outside_hits"`
	LostGraceMS         int64 `json:"lost_grace_ms"`
	MaxObservationGapMS int64 `json:"max_observation_gap_ms"`
}
type RuleWindow struct {
	WindowMS    int64  `json:"window_ms"`
	MinHits     int    `json:"min_hits"`
	TriggerMode string `json:"trigger_mode,omitempty"`
	CountScope  string `json:"count_scope,omitempty"`
}

func windowTracksTargets(capability string) bool {
	return capability == "PERSON" || capability == "PET" || capability == "POSE"
}

// NewWindowDefaults is used for new definitions only. Stored windows without
// these fields retain the original per-hit and cooldown-based grouping rules.
func NewWindowDefaults(d Definition) Definition {
	if d.SchemaVersion == 2 {
		return frameRuleDefaults(d)
	}
	if d.When.Event != "window.count_reached" || d.When.Window == nil {
		return d
	}
	w := *d.When.Window
	if w.TriggerMode == "" {
		w.TriggerMode = "threshold_crossing"
	}
	if w.TriggerMode == "threshold_crossing" && w.CountScope == "" {
		w.CountScope = "camera"
		if windowTracksTargets(d.When.Entity.Capability) {
			w.CountScope = "target"
		}
	}
	d.When.Window = &w
	return d
}

type AttributeThreshold struct {
	Name     string  `json:"name"`
	Operator string  `json:"operator"`
	Value    float64 `json:"value"`
}
type RuleAction struct {
	Action             string `json:"action,omitempty"`
	EventType          string `json:"event_type"`
	Severity           string `json:"severity"`
	Channels           string `json:"channels"`
	Deduplication      string `json:"deduplication"`
	CooldownSeconds    int    `json:"cooldown_seconds"`
	RepeatEverySeconds int    `json:"repeat_every_seconds,omitempty"`
}
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}
type DefinitionError struct {
	Errors []FieldError `json:"errors"`
}

func (e *DefinitionError) Error() string { return "rule definition is invalid" }

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
var numericAttributes = map[string]bool{"lying_sec": true, "still_sec": true, "energy": true, "stgcn_prob": true}
var capabilityLabels = map[string]string{"PERSON": "人员", "PET": "宠物", "POSE": "人体姿态", "FIRE": "火焰", "SMOKE": "烟雾", "CRY": "婴儿哭声", "SCREAM": "呼救/尖叫声", "AUDIO_ALARM": "报警器声音", "GLASS_BREAK": "玻璃碎裂声", "PET_VOCAL": "宠物叫声"}

func DecodeDefinition(raw []byte) (Definition, error) {
	var d Definition
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return d, fmt.Errorf("invalid rule definition: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return d, fmt.Errorf("expected one rule definition")
	}
	var tree map[string]any
	if err := json.Unmarshal(raw, &tree); err != nil {
		return d, err
	}
	required := []string{"schema_version", "name", "enabled", "scope", "when", "then", "scope.stream_ids", "when.event", "when.entity", "when.entity.capability"}
	if d.SchemaVersion != 2 {
		required = append(required, "then.event_type", "then.severity", "then.channels", "then.deduplication", "then.cooldown_seconds")
	}
	errors := []FieldError{}
	for _, path := range required {
		var node any = tree
		exists := true
		for _, part := range strings.Split(path, ".") {
			object, ok := node.(map[string]any)
			if !ok {
				exists = false
				break
			}
			node, exists = object[part]
			if !exists {
				break
			}
		}
		if !exists {
			errors = append(errors, FieldError{path, "缺少必填字段"})
		}
	}
	var rejectNull func(any, string)
	rejectNull = func(value any, path string) {
		switch v := value.(type) {
		case nil:
			errors = append(errors, FieldError{path, "字段不能为 null，请填写有效值或省略可选字段"})
		case map[string]any:
			for key, item := range v {
				next := key
				if path != "" {
					next = path + "." + key
				}
				rejectNull(item, next)
			}
		case []any:
			for index, item := range v {
				rejectNull(item, fmt.Sprintf("%s.%d", path, index))
			}
		}
	}
	rejectNull(tree, "")
	if len(errors) > 0 {
		return d, &DefinitionError{errors}
	}
	if c := d.When.Confirmation; c != nil {
		when, _ := tree["when"].(map[string]any)
		confirmation, _ := when["confirmation"].(map[string]any)
		if d.SchemaVersion == 2 {
			defaults := DefaultConfirmation()
			if _, present := confirmation["inside_hits"]; !present {
				c.InsideHits = defaults.InsideHits
			}
			if _, present := confirmation["outside_hits"]; !present {
				c.OutsideHits = defaults.OutsideHits
			}
			if _, present := confirmation["lost_grace_ms"]; !present {
				c.LostGraceMS = defaults.LostGraceMS
			}
			if _, present := confirmation["max_observation_gap_ms"]; !present {
				c.MaxObservationGapMS = defaults.MaxObservationGapMS
			}
		} else if _, present := confirmation["max_observation_gap_ms"]; !present && c.MaxObservationGapMS == 0 {
			c.MaxObservationGapMS = c.LostGraceMS
		}
	}
	if d.SchemaVersion == 2 {
		d = frameRuleDefaults(d)
	}
	if errs := ValidateDefinition(d); len(errs) > 0 {
		return d, &DefinitionError{errs}
	}
	return d, nil
}
func ValidateDefinition(d Definition) []FieldError {
	out := []FieldError{}
	add := func(field, message string) { out = append(out, FieldError{field, message}) }
	if d.SchemaVersion != 1 && d.SchemaVersion != 2 {
		add("schema_version", "仅支持规则定义版本 1 或 2")
	}
	if d.SchemaVersion == 2 {
		d = frameRuleDefaults(d)
		validateFrameRule(d, add)
	} else if d.When.StatisticsScope != "" || d.When.AccumulationWindowMS != 0 || d.Then.Action != "" {
		add("schema_version", "采样帧设置需要规则定义版本 2")
	}
	if strings.TrimSpace(d.Name) == "" || utf8.RuneCountInString(d.Name) > 100 || strings.ContainsRune(d.Name, 0) {
		add("name", "名称应为 1–100 个字符")
	}
	if utf8.RuneCountInString(d.Description) > 1000 || strings.ContainsRune(d.Description, 0) {
		add("description", "描述不可超过 1000 个字符")
	}
	if len(d.Scope.StreamIDs) == 0 && d.Legacy == nil {
		add("scope.stream_ids", "至少选择一个摄像头")
	}
	if len(d.Scope.StreamIDs) > 32 {
		add("scope.stream_ids", "最多支持 32 个摄像头")
	}
	seen := map[string]bool{}
	for _, id := range d.Scope.StreamIDs {
		if !identifier.MatchString(id) || seen[id] {
			add("scope.stream_ids", "摄像头 ID 无效或重复")
		}
		seen[id] = true
	}
	for _, m := range d.Scope.Modes {
		if m != "home" && m != "away" && m != "night" && m != "pet" {
			add("scope.modes", "模式必须为 home、away、night 或 pet")
		}
	}
	if len(d.Scope.Modes) > 3 {
		add("scope.modes", "模式数量超限")
	}
	if s := d.Scope.Schedule; s != nil {
		if _, err := time.LoadLocation(s.Timezone); err != nil || s.Timezone == "" {
			add("scope.schedule.timezone", "时区无效")
		}
		for _, v := range []string{s.Start, s.End} {
			if _, err := time.Parse("15:04", v); err != nil {
				add("scope.schedule", "时间必须使用 HH:MM")
			}
		}
		if s.Start == s.End {
			add("scope.schedule", "开始与结束时间不能相同")
		}
	}
	cap := d.When.Entity.Capability
	if capabilityLabels[cap] == "" {
		add("when.entity.capability", "不支持的检测能力")
	}
	for key, value := range d.When.Entity.Attributes {
		valid := false
		switch key {
		case "species":
			valid = cap == "PET" && (value == "cat" || value == "dog")
		case "posture":
			valid = cap == "POSE" && (value == "stand" || value == "sit" || value == "lie")
		case "fall_candidate", "is_child", "moved":
			valid = (cap == "POSE" || cap == "PERSON") && (value == "true" || value == "false")
		}
		if !valid {
			add("when.entity.attributes."+key, "该能力不支持此属性或值")
		}
	}
	switch d.When.Event {
	case "detection.match", "window.count_reached", "attribute.threshold", "zone.entered", "zone.exited", "zone.dwell_threshold":
	case "presence.started", "zone.visit_recorded", "presence.accumulated_dwell":
		if d.SchemaVersion != 2 {
			add("when.event", "此触发类型需要规则定义版本 2")
		}
	case "legacy.builtin":
		if d.Legacy == nil {
			add("when.event", "内置适配器需要原始参数")
		}
	default:
		add("when.event", "不支持的触发类型")
	}
	if !finiteUnit(d.When.ConfidenceThreshold) {
		add("when.confidence_threshold", "置信度必须在 0–1 之间")
	}
	zone := (strings.HasPrefix(d.When.Event, "zone.") && (d.SchemaVersion == 1 || d.When.Event != "zone.dwell_threshold")) || d.When.ZoneID != ""
	if zone {
		if cap != "PERSON" && cap != "PET" && cap != "POSE" && cap != "FIRE" && cap != "SMOKE" {
			add("when.zone_id", "该能力没有空间坐标，不能使用区域")
		}
		if d.When.ZoneID == "" || !identifier.MatchString(d.When.ZoneID) {
			add("when.zone_id", "请选择有效区域")
		}
		if len(d.Scope.StreamIDs) != 1 {
			add("scope.stream_ids", "区域规则必须选择一个摄像头")
		}
	}
	if strings.HasPrefix(d.When.Event, "zone.") && cap != "PERSON" && cap != "PET" && cap != "POSE" {
		add("when.event", "区域状态触发需要持续跟踪能力")
	}
	if c := d.When.Confirmation; c != nil {
		if c.InsideHits < 1 || c.InsideHits > 20 {
			add("when.confirmation.inside_hits", "进入确认次数应为 1–20")
		}
		if c.OutsideHits < 1 || c.OutsideHits > 20 {
			add("when.confirmation.outside_hits", "离开确认次数应为 1–20")
		}
		if c.LostGraceMS < 100 || c.LostGraceMS > 60000 {
			add("when.confirmation.lost_grace_ms", "遮挡宽限应为 100–60000 毫秒")
		}
		if c.MaxObservationGapMS < 100 || c.MaxObservationGapMS > 60000 {
			add("when.confirmation.max_observation_gap_ms", "最大观测间隔应为 100–60000 毫秒")
		}
	}
	if d.When.Event == "zone.dwell_threshold" && (d.When.DurationMS < 100 || d.When.DurationMS > 86400000) {
		add("when.duration_ms", "驻留阈值应为 100 毫秒至 24 小时")
	}
	if w := d.When.Window; w != nil {
		if w.WindowMS < 100 || w.WindowMS > 3600000 || w.MinHits < 1 || w.MinHits > 1000 {
			add("when.window", "窗口应为 100–3600000 毫秒，命中次数应为 1–1000")
		}
		if w.TriggerMode != "" && w.TriggerMode != "threshold_crossing" && w.TriggerMode != "every_hit" {
			add("when.window.trigger_mode", "请选择首次达标或达标后每次命中")
		}
		if w.CountScope != "" && w.CountScope != "camera" && (w.CountScope != "target" || !windowTracksTargets(cap)) {
			add("when.window.count_scope", "请选择支持的窗口计数范围")
		}
	} else if d.When.Event == "window.count_reached" {
		add("when.window", "请设置窗口与最少命中次数")
	}
	if a := d.When.Attribute; a != nil {
		if cap != "POSE" || !numericAttributes[a.Name] {
			add("when.attribute.name", "不支持该数值属性")
		}
		if a.Operator != "gte" && a.Operator != "lte" && a.Operator != "gt" && a.Operator != "lt" && a.Operator != "eq" {
			add("when.attribute.operator", "不支持的比较操作符")
		}
		if math.IsNaN(a.Value) || math.IsInf(a.Value, 0) || a.Value < 0 || a.Value > 86400 {
			add("when.attribute.value", "数值必须为 0–86400 的有限数")
		}
	} else if d.When.Event == "attribute.threshold" {
		add("when.attribute", "请设置数值属性条件")
	}
	if d.SchemaVersion == 2 && d.Then.Action == "record_only" {
		return out
	}
	if !identifier.MatchString(d.Then.EventType) {
		add("then.event_type", "事件类型无效")
	}
	if d.Then.Severity != "low" && d.Then.Severity != "medium" && d.Then.Severity != "high" {
		add("then.severity", "请选择低、中、高等级")
	}
	if d.Then.Channels != "inherit" {
		add("then.channels", "一期通知渠道使用 inherit")
	}
	if d.Then.Deduplication != "once_per_visit" && d.Then.Deduplication != "rule_camera" && d.Then.Deduplication != "rule_entity_session" && d.Then.Deduplication != "rule_zone" {
		add("then.deduplication", "不支持的冷却范围")
	}
	if d.Then.CooldownSeconds < 0 || d.Then.CooldownSeconds > 86400 {
		add("then.cooldown_seconds", "冷却时间应为 0–86400 秒")
	}
	if d.Then.RepeatEverySeconds < 0 || d.Then.RepeatEverySeconds > 86400 {
		add("then.repeat_every_seconds", "重复提醒间隔应为 0–86400 秒")
	}
	if d.Then.RepeatEverySeconds > 0 && d.When.Event != "zone.dwell_threshold" {
		add("then.repeat_every_seconds", "重复提醒仅适用于区域驻留")
	}
	return out
}
func Summary(d Definition) string { return SummaryForZone(d, d.When.ZoneID) }
func SummaryForZone(d Definition, zoneName string) string {
	label := capabilityLabels[d.When.Entity.Capability]
	if species := d.When.Entity.Attributes["species"]; species == "cat" {
		label = "猫"
	} else if species == "dog" {
		label = "狗"
	}
	if d.SchemaVersion == 2 && d.When.Entity.Capability == "PERSON" && d.When.Entity.Attributes["moved"] == "true" {
		label = "移动人员"
	}
	if d.SchemaVersion == 2 && d.When.ZoneID == "" {
		zoneName = "整个画面"
	} else if zoneName == "" {
		zoneName = "选定区域"
	}
	confirmation := d.When.Confirmation
	if confirmation == nil {
		confirmation = DefaultConfirmation()
	}
	event := ""
	switch d.When.Event {
	case "presence.started":
		event = fmt.Sprintf("首次出现在「%s」", zoneName)
	case "zone.visit_recorded":
		return fmt.Sprintf("「%s」· %s · %s，每次记录停留起止和时长，仅记录", zoneName, label, statisticsLabel(d))
	case "presence.accumulated_dwell":
		event = fmt.Sprintf("在「%s」最近 %.1f 秒累计停留达到 %.1f 秒", zoneName, float64(d.When.AccumulationWindowMS)/1000, float64(d.When.DurationMS)/1000)
	case "detection.match":
		event = "检测命中"
	case "zone.entered":
		event = fmt.Sprintf("进入「%s」并连续 %d 次确认", zoneName, confirmation.InsideHits)
	case "zone.exited":
		event = fmt.Sprintf("离开「%s」并连续 %d 次确认", zoneName, confirmation.OutsideHits)
	case "zone.dwell_threshold":
		event = fmt.Sprintf("在「%s」连续停留达到 %.1f 秒", zoneName, float64(d.When.DurationMS)/1000)
	case "window.count_reached":
		if w := d.When.Window; w != nil {
			event = fmt.Sprintf("在 %.1f 秒内命中至少 %d 次", float64(w.WindowMS)/1000, w.MinHits)
			if d.When.ZoneID != "" {
				event = "在「" + zoneName + "」" + event
			}
			if w.TriggerMode == "threshold_crossing" {
				event += "（首次达标）"
			}
		}
	case "attribute.threshold":
		if a := d.When.Attribute; a != nil {
			event = fmt.Sprintf("属性 %s %s %.2f", a.Name, map[string]string{"gte": "≥", "lte": "≤", "gt": ">", "lt": "<", "eq": "="}[a.Operator], a.Value)
		}
	case "legacy.builtin":
		event = "内置检测条件满足"
	}
	filters := ""
	if d.SchemaVersion == 2 {
		filters = "（" + statisticsLabel(d) + "）"
	}
	if len(d.Scope.Modes) > 0 {
		filters += "，模式为 " + strings.Join(d.Scope.Modes, "/")
	}
	if sch := d.Scope.Schedule; sch != nil {
		filters += fmt.Sprintf("，时段 %s–%s（%s）", sch.Start, sch.End, sch.Timezone)
	}
	result := fmt.Sprintf("当%s%s%s时，产生%s等级告警「%s」", label, event, filters, map[string]string{"low": "低", "medium": "中", "high": "高"}[d.Then.Severity], d.Name)
	if d.Then.CooldownSeconds > 0 {
		scope := map[string]string{"rule_camera": "同一摄像头", "rule_entity_session": "同一跟踪目标", "rule_zone": "同一区域", "once_per_visit": "本次区域访问"}[d.Then.Deduplication]
		result += fmt.Sprintf("，%s冷却 %d 秒", scope, d.Then.CooldownSeconds)
	}
	if d.Then.RepeatEverySeconds > 0 && d.SchemaVersion == 2 {
		result += fmt.Sprintf("，重复提醒间隔 %d 秒", d.Then.RepeatEverySeconds)
	}
	return result
}
func DefaultConfirmation() *Confirmation {
	return &Confirmation{InsideHits: 2, OutsideHits: 2, LostGraceMS: 1500, MaxObservationGapMS: 1500}
}
