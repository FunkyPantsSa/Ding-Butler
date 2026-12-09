package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/go-chi/chi/v5"
)

type simulationGate struct {
	sync.Mutex
	active bool
	last   time.Time
}

func (g *simulationGate) acquire() bool {
	g.Lock()
	defer g.Unlock()
	if g.active || time.Since(g.last) < time.Second {
		return false
	}
	g.active = true
	g.last = time.Now()
	return true
}
func (g *simulationGate) release() { g.Lock(); g.active = false; g.Unlock() }

var ruleIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

func validRuleID(id string) bool { return ruleIDPattern.MatchString(id) }
func decodeStrictJSON(w http.ResponseWriter, r *http.Request, target any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid request JSON: %v", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("request must contain one JSON object")
	}
	return nil
}
func (h *Handler) ruleActor(r *http.Request) string {
	if h.auth != nil {
		if session, ok := h.auth.RequestSession(r); ok {
			return "web:" + session.Username
		}
	}
	return "web:local"
}

type ruleRequest struct {
	Definition json.RawMessage `json:"definition"`
	Revision   int             `json:"revision,omitempty"`
}
type ruleResponse struct {
	rules.Rule
	Summary       string   `json:"summary"`
	RuntimeStatus string   `json:"runtime_status"`
	Reason        string   `json:"reason,omitempty"`
	Warnings      []string `json:"warnings"`
}

func (h *Handler) ruleResponse(r *http.Request, item rules.Rule, catalog []alertCapability) ruleResponse {
	status, reason := h.ruleRuntime(r.Context(), item.Definition, catalog)
	return ruleResponse{Rule: item, Summary: h.ruleSummary(r, item.Definition), RuntimeStatus: status, Reason: reason, Warnings: []string{"范围重叠的规则会各自产生告警"}}
}
func (h *Handler) ruleSummary(r *http.Request, def rules.Definition) string {
	zoneName := ""
	if def.When.ZoneID != "" && len(def.Scope.StreamIDs) == 1 {
		if cal, err := h.st.GetLatestCalibration(r.Context(), def.Scope.StreamIDs[0]); err == nil {
			for _, raw := range cal.Polygons {
				zones, _ := raw.([]any)
				for _, raw := range zones {
					zone, _ := raw.(map[string]any)
					if zone["id"] == def.When.ZoneID {
						zoneName, _ = zone["name"].(string)
					}
				}
			}
		}
	}
	return rules.SummaryForZone(def, zoneName)
}

func (h *Handler) ruleReferences(r *http.Request, def rules.Definition) []rules.FieldError {
	errs := []rules.FieldError{}
	for _, id := range def.Scope.StreamIDs {
		if _, err := h.st.GetStream(r.Context(), id); err != nil {
			errs = append(errs, rules.FieldError{Field: "scope.stream_ids", Message: "摄像头不存在或不可访问"})
			continue
		}
		if def.When.ZoneID != "" {
			cal, err := h.st.GetLatestCalibration(r.Context(), id)
			if err != nil || !calibrationHasZone(cal, def.When.ZoneID) {
				errs = append(errs, rules.FieldError{Field: "when.zone_id", Message: "区域不存在、已停用或不属于所选摄像头"})
			}
		}
	}
	threshold, err := h.st.ConfidenceThresholdWithError(r.Context())
	if err != nil {
		errs = append(errs, rules.FieldError{Field: "when.confidence_threshold", Message: "无法读取全局置信度设置"})
	} else if def.When.ConfidenceThreshold > 0 && def.When.ConfidenceThreshold < threshold {
		errs = append(errs, rules.FieldError{Field: "when.confidence_threshold", Message: fmt.Sprintf("规则置信度不能低于全局门槛 %.2f", threshold)})
	}
	return errs
}
func writeRuleError(w http.ResponseWriter, err error) {
	var invalid *rules.DefinitionError
	switch {
	case errors.As(err, &invalid):
		writeJSON(w, 400, map[string]any{"error": "rule definition is invalid", "errors": invalid.Errors})
	case errors.Is(err, rules.ErrRevisionConflict):
		writeJSON(w, 409, map[string]string{"error": "规则已被其他操作修改，请刷新后重试", "code": "revision_conflict"})
	case errors.Is(err, rules.ErrLimit):
		writeJSON(w, 400, map[string]string{"error": "规则数量已达到上限", "code": "rule_limit"})
	case errors.Is(err, sql.ErrNoRows):
		writeJSON(w, 404, map[string]string{"error": "rule not found"})
	default:
		writeJSON(w, 500, map[string]string{"error": "could not process alert rule"})
	}
}
func (h *Handler) decodeRule(w http.ResponseWriter, r *http.Request) (rules.Definition, int, error) {
	var body ruleRequest
	if err := decodeStrictJSON(w, r, &body); err != nil {
		return rules.Definition{}, 0, err
	}
	def, err := rules.DecodeDefinition(body.Definition)
	if err != nil {
		return def, body.Revision, err
	}
	if errs := h.ruleReferences(r, def); len(errs) > 0 {
		return def, body.Revision, &rules.DefinitionError{Errors: errs}
	}
	return def, body.Revision, nil
}
func (h *Handler) handleListAlertRules(w http.ResponseWriter, r *http.Request) {
	items, err := rules.ListRules(r.Context(), h.st)
	if err != nil {
		writeRuleError(w, err)
		return
	}
	catalog, err := h.capabilityCatalog(r.Context(), "")
	if err != nil {
		writeRuleError(w, err)
		return
	}
	responses := make([]ruleResponse, 0, len(items))
	for _, item := range items {
		responses = append(responses, h.ruleResponse(r, item, catalog))
	}
	writeJSON(w, 200, map[string]any{"rules": responses, "total": len(responses)})
}
func (h *Handler) handleGetAlertRule(w http.ResponseWriter, r *http.Request) {
	item, err := rules.GetRule(r.Context(), h.st, chi.URLParam(r, "id"))
	if err != nil {
		writeRuleError(w, err)
		return
	}
	catalog, err := h.capabilityCatalog(r.Context(), "")
	if err != nil {
		writeRuleError(w, err)
		return
	}
	writeJSON(w, 200, h.ruleResponse(r, *item, catalog))
}
func (h *Handler) handleCreateAlertRule(w http.ResponseWriter, r *http.Request) {
	def, _, err := h.decodeRule(w, r)
	if err != nil {
		var invalid *rules.DefinitionError
		if errors.As(err, &invalid) {
			writeRuleError(w, err)
		} else {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
		}
		return
	}
	item, err := rules.CreateRule(r.Context(), h.st, def, h.ruleActor(r))
	if err != nil {
		writeRuleError(w, err)
		return
	}
	catalog, _ := h.capabilityCatalog(r.Context(), "")
	writeJSON(w, 201, h.ruleResponse(r, *item, catalog))
}
func (h *Handler) handleUpdateAlertRule(w http.ResponseWriter, r *http.Request) {
	def, revision, err := h.decodeRule(w, r)
	if err != nil {
		var invalid *rules.DefinitionError
		if errors.As(err, &invalid) {
			writeRuleError(w, err)
		} else {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
		}
		return
	}
	if revision < 1 {
		writeJSON(w, 400, map[string]string{"error": "revision is required"})
		return
	}
	item, err := rules.UpdateRule(r.Context(), h.st, chi.URLParam(r, "id"), revision, def, h.ruleActor(r))
	if err != nil {
		writeRuleError(w, err)
		return
	}
	catalog, _ := h.capabilityCatalog(r.Context(), "")
	writeJSON(w, 200, h.ruleResponse(r, *item, catalog))
}
func (h *Handler) handleDeleteAlertRule(w http.ResponseWriter, r *http.Request) {
	revision, err := strconv.Atoi(r.URL.Query().Get("revision"))
	if err != nil || revision < 1 {
		writeJSON(w, 400, map[string]string{"error": "revision query parameter is required"})
		return
	}
	if err := rules.DeleteRule(r.Context(), h.st, chi.URLParam(r, "id"), revision, h.ruleActor(r)); err != nil {
		writeRuleError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"deleted": true})
}
func (h *Handler) handleValidateAlertRule(w http.ResponseWriter, r *http.Request) {
	def, _, err := h.decodeRule(w, r)
	if err != nil {
		var invalid *rules.DefinitionError
		if errors.As(err, &invalid) {
			writeJSON(w, 200, map[string]any{"valid": false, "errors": invalid.Errors, "summary": "", "warnings": []string{}})
		} else {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
		}
		return
	}
	catalog, _ := h.capabilityCatalog(r.Context(), "")
	status, reason := h.ruleRuntime(r.Context(), def, catalog)
	writeJSON(w, 200, map[string]any{"valid": true, "errors": []rules.FieldError{}, "summary": h.ruleSummary(r, def), "runtime_status": status, "reason": reason, "warnings": []string{"范围重叠的规则会各自产生告警"}})
}
func (h *Handler) validateReferencedZones(r *http.Request, streamID string, polygons map[string]any) error {
	items, err := rules.ListRules(r.Context(), h.st)
	if err != nil {
		return fmt.Errorf("无法读取区域引用，请稍后重试")
	}
	cal := &store.Calibration{Polygons: polygons}
	for _, rule := range items {
		if rule.Definition.Enabled && rule.Definition.When.ZoneID != "" && hasString(rule.Definition.Scope.StreamIDs, streamID) && !calibrationHasZone(cal, rule.Definition.When.ZoneID) {
			return fmt.Errorf("区域仍被启用规则「%s」引用，请先停用或重新绑定规则", rule.Definition.Name)
		}
	}
	return nil
}
func (h *Handler) handleSimulateAlertRule(w http.ResponseWriter, r *http.Request) {
	if !h.ruleSimulation.acquire() {
		w.Header().Set("Retry-After", "1")
		writeJSON(w, 429, map[string]string{"error": "simulation rate limit reached; retry shortly"})
		return
	}
	defer h.ruleSimulation.release()
	var body struct {
		From       int64           `json:"from"`
		To         int64           `json:"to"`
		Limit      int             `json:"limit,omitempty"`
		Definition json.RawMessage `json:"definition,omitempty"`
	}
	if err := decodeStrictJSON(w, r, &body); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if body.From <= 0 || body.To < body.From || body.To-body.From > 86400000 || body.To > time.Now().Add(time.Minute).UnixMilli() {
		writeJSON(w, 400, map[string]string{"error": "simulation requires an existing time range of at most 24 hours"})
		return
	}
	if body.Limit == 0 {
		body.Limit = 1000
	}
	if body.Limit < 1 || body.Limit > 5000 {
		writeJSON(w, 400, map[string]string{"error": "limit must be 1–5000"})
		return
	}
	var def rules.Definition
	if id := chi.URLParam(r, "id"); id != "" {
		if len(body.Definition) != 0 {
			writeJSON(w, 400, map[string]string{"error": "请使用草稿试运行接口提交定义"})
			return
		}
		item, err := rules.GetRule(r.Context(), h.st, id)
		if err != nil {
			writeRuleError(w, err)
			return
		}
		def = item.Definition
	} else {
		decoded, err := rules.DecodeDefinition(body.Definition)
		if err != nil {
			var invalid *rules.DefinitionError
			if errors.As(err, &invalid) {
				writeRuleError(w, err)
			} else {
				writeJSON(w, 400, map[string]string{"error": err.Error()})
			}
			return
		}
		def = rules.NewWindowDefaults(decoded)
		if errs := h.ruleReferences(r, def); len(errs) > 0 {
			writeRuleError(w, &rules.DefinitionError{Errors: errs})
			return
		}
	}
	if def.Legacy != nil || def.When.Event == "legacy.builtin" {
		writeJSON(w, 400, map[string]string{"error": "历史试运行仅支持自定义规则"})
		return
	}
	def.Enabled = true // Evaluate the draft as if enabled, without changing the saved rule.
	if def.SchemaVersion == 2 {
		h.simulateAlertFrames(w, r, def, body.From, body.To, body.Limit)
		return
	}
	rows, err := h.st.ListRuleSimulationDetections(r.Context(), def.Scope.StreamIDs, body.From, body.To, body.Limit+1)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "could not read historical observations"})
		return
	}
	allSteps := []rules.SimulationStep{}
	matches := []rules.SimulationStep{}
	count := 0
	confidenceThreshold, err := h.st.ConfidenceThresholdWithError(r.Context())
	if err != nil {
		writeRuleError(w, err)
		return
	}
	truncated := len(rows) > body.Limit
	if truncated {
		rows = rows[:body.Limit]
	}
	for _, streamID := range def.Scope.StreamIDs {
		stream, streamErr := h.st.GetStream(r.Context(), streamID)
		if streamErr != nil {
			continue
		}
		cal, _ := h.st.GetLatestCalibration(r.Context(), streamID)
		observations := []rules.DetectionInput{}
		for _, row := range rows {
			if row.StreamID != streamID {
				continue
			}
			if count >= body.Limit {
				truncated = true
				continue
			}
			count++
			if row.Confidence < confidenceThreshold {
				allSteps = append(allSteps, rules.SimulationStep{EventID: row.EventID, WallTimeMS: row.WallTimeMS, Reason: "confidence_below_threshold"})
				continue
			}
			if def.When.ZoneID != "" && (cal == nil || row.CalibrationVersion != cal.Version || (h.streamMgr != nil && h.streamMgr.IsCalibrationStale(r.Context(), streamID))) {
				allSteps = append(allSteps, rules.SimulationStep{EventID: row.EventID, WallTimeMS: row.WallTimeMS, Reason: "calibration_stale"})
				continue
			}
			var box *rules.BBox
			_ = json.Unmarshal([]byte(row.BBoxJSON), &box)
			var payload map[string]any
			_ = json.Unmarshal([]byte(row.PayloadJSON), &payload)
			observations = append(observations, rules.DetectionInput{EventID: row.EventID, SessionID: row.SessionID, StreamID: row.StreamID, Type: row.Type, Confidence: row.Confidence, BBox: box, TrackID: row.TrackID, PTS: row.PTS, WallTimeMS: row.WallTimeMS, CalibrationVersion: row.CalibrationVersion, ModelVersion: row.ModelVersion, Payload: payload})
		}
		steps := rules.Simulate(def, observations, stream.Mode, cal)
		allSteps = append(allSteps, steps...)
		for _, step := range steps {
			if step.Matched {
				matches = append(matches, step)
			}
		}
	}
	sort.SliceStable(allSteps, func(i, j int) bool {
		if allSteps[i].WallTimeMS != allSteps[j].WallTimeMS {
			return allSteps[i].WallTimeMS < allSteps[j].WallTimeMS
		}
		return allSteps[i].EventID < allSteps[j].EventID
	})
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].WallTimeMS != matches[j].WallTimeMS {
			return matches[i].WallTimeMS < matches[j].WallTimeMS
		}
		return matches[i].EventID < matches[j].EventID
	})
	writeJSON(w, 200, map[string]any{"matches": matches, "steps": allSteps, "history_incomplete": true, "limitations": []string{"仅基于现存的正向检测记录预估，缺少未检测帧与低置信度候选", "采用当前摄像头模式与标定，不能重建历史视角和模式", "首次观测仅建立基线，丢失期间不推断离开"}, "from": body.From, "to": body.To, "observation_count": count, "truncated": truncated})
}

func (h *Handler) handleRetryRuleMatch(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !validRuleID(id) {
		writeJSON(w, 400, map[string]string{"error": "告警交付编号无效"})
		return
	}
	if err := h.st.RetryRuleMatch(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, 404, map[string]string{"error": "没有需要重试的告警交付记录"})
		} else {
			writeJSON(w, 500, map[string]string{"error": "无法安排告警交付重试"})
		}
		return
	}
	writeJSON(w, 202, map[string]bool{"queued": true})
}
