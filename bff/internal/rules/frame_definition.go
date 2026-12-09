package rules

func frameRuleDefaults(d Definition) Definition {
	if d.When.StatisticsScope == "" && d.When.Window != nil {
		switch d.When.Window.CountScope {
		case "camera":
			d.When.StatisticsScope = "overall"
		case "target":
			d.When.StatisticsScope = "track"
		}
	}
	if d.When.StatisticsScope == "" {
		d.When.StatisticsScope = "overall"
		if d.When.Entity.Attributes["species"] != "" {
			d.When.StatisticsScope = "track"
		}
	}
	if d.When.Window != nil {
		w := *d.When.Window
		if w.TriggerMode == "" {
			w.TriggerMode = "threshold_crossing"
		}
		d.When.Window = &w
	}
	if d.Then.Action == "" {
		d.Then.Action = "record_and_alert"
		if d.When.Event == "zone.visit_recorded" {
			d.Then.Action = "record_only"
		}
	}
	if d.Then.Action == "record_and_alert" {
		if d.Then.Deduplication == "" {
			d.Then.Deduplication = "rule_camera"
			if d.When.StatisticsScope == "track" {
				d.Then.Deduplication = "rule_entity_session"
			} else if d.When.ZoneID != "" {
				d.Then.Deduplication = "rule_zone"
			}
		}
		if d.Then.Severity == "" {
			d.Then.Severity = "medium"
		}
		if d.Then.Channels == "" {
			d.Then.Channels = "inherit"
		}
	}
	return d
}

func validateFrameRule(d Definition, add func(string, string)) {
	w, a := d.When, d.Then
	if d.Legacy != nil || (w.Entity.Capability != "PET" && w.Entity.Capability != "PERSON") {
		add("when.entity.capability", "采样帧规则支持宠物与人员")
	}
	if w.StatisticsScope != "overall" && w.StatisticsScope != "track" {
		add("when.statistics_scope", "请选择整体或单轨迹统计")
	}
	if w.Window != nil {
		if w.Event != "window.count_reached" {
			add("when.window", "命中窗口仅适用于窗口命中规则")
		}
		if (w.Window.CountScope == "camera" && w.StatisticsScope != "overall") || (w.Window.CountScope == "target" && w.StatisticsScope != "track") {
			add("when.window.count_scope", "窗口计数范围与统计范围冲突")
		}
	}
	if w.Event == "presence.accumulated_dwell" {
		if w.AccumulationWindowMS < 100 || w.AccumulationWindowMS > 3600000 {
			add("when.accumulation_window_ms", "累计窗口应为 100–3600000 毫秒")
		}
		if w.DurationMS <= 0 || w.DurationMS > w.AccumulationWindowMS {
			add("when.duration_ms", "累计停留阈值须大于零且不超过窗口")
		}
	} else if w.AccumulationWindowMS != 0 {
		add("when.accumulation_window_ms", "累计窗口仅适用于累计停留")
	}
	if w.DurationMS != 0 && w.Event != "zone.dwell_threshold" && w.Event != "presence.accumulated_dwell" {
		add("when.duration_ms", "停留阈值仅适用于连续或累计停留")
	}
	if a.Action == "record_only" {
		if w.Event != "zone.visit_recorded" {
			add("then.action", "仅记录需选择区域访问触发")
		}
		if a.EventType != "" || a.Severity != "" || a.Channels != "" || a.Deduplication != "" || a.CooldownSeconds != 0 || a.RepeatEverySeconds != 0 {
			add("then.action", "仅记录时请省略告警类型、等级、渠道、冷却与重复间隔")
		}
	} else if a.Action != "record_and_alert" || w.Event == "zone.visit_recorded" {
		add("then.action", "动作与触发条件不兼容")
	}
	if a.Deduplication == "once_per_visit" || (w.StatisticsScope == "overall" && a.Deduplication == "rule_entity_session") {
		add("then.deduplication", "整体统计使用共享冷却，单轨迹可使用共享或按轨迹冷却")
	}
}

func statisticsLabel(d Definition) string {
	if d.When.StatisticsScope == "overall" {
		return "按整体"
	}
	if d.When.Entity.Capability == "PERSON" {
		return "按单人"
	}
	return "按单只"
}
