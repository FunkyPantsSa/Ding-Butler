package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/patrol"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/go-chi/chi/v5"
)

var patrolRequestKey = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)

func patrolError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"code": code, "error": message})
}

func patrolReadError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		patrolError(w, 404, "not_found", "巡视计划或轮次不存在。")
	case errors.Is(err, store.ErrPatrolConflict):
		patrolError(w, 409, "patrol_conflict", "巡视配置或设备状态已变化，请刷新后重试。")
	default:
		patrolError(w, 500, "patrol_unavailable", "暂时无法读写巡视状态。")
	}
}

func (h *Handler) patrolStream(w http.ResponseWriter, r *http.Request) (*store.Stream, bool) {
	w.Header().Set("Cache-Control", "no-store")
	camera, err := h.st.GetStream(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		patrolReadError(w, err)
		return nil, false
	}
	return camera, true
}

func decodePatrol(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target) == nil && decoder.Decode(&struct{}{}) == io.EOF
}

func (h *Handler) handlePatrolPlan(w http.ResponseWriter, r *http.Request) {
	camera, ok := h.patrolStream(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodGet {
		plan, err := h.st.PatrolPlanWithViews(r.Context(), camera.ID)
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, 200, map[string]any{"plan": nil})
			return
		}
		if err != nil {
			patrolReadError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"plan": plan})
		return
	}
	var p store.PatrolPlan
	if !decodePatrol(w, r, &p) || p.Revision < 0 || p.Interval < 60 || p.Interval > 604800 ||
		p.Settle < 1 || p.Settle > 15 || len(p.Points) < 1 || len(p.Points) > 12 || p.Home.Region != nil || p.Home.Question != "" {
		patrolError(w, 400, "invalid_plan", "请输入 60 秒至 7 天的间隔、1–15 秒的停稳时间和 1–12 个巡视点位。")
		return
	}
	switch p.ComparisonMode {
	case "", "latest":
		p.ComparisonMode = "latest"
	case "fixed":
	default:
		patrolError(w, 400, "invalid_comparison_mode", "请选择标准图或上次有效照片。")
		return
	}
	if p.Revision > 0 && !p.Enabled {
		// Disabling a schedule must remain available while a camera is offline.
		if saved, err := h.st.PatrolPlan(r.Context(), camera.ID); err == nil && saved.Enabled && samePatrolConfig(saved, p) {
			plan, err := h.st.DisablePatrolPlan(r.Context(), camera.ID, p.Revision)
			if err != nil {
				patrolReadError(w, err)
				return
			}
			writeJSON(w, 200, map[string]any{"plan": plan})
			return
		}
	}
	p.StreamID = camera.ID
	p.DeviceKey, p.SourceHash = store.PatrolBinding(camera.InternalRTSPURL)
	if p.DeviceKey == "" || !camera.Enabled {
		patrolError(w, 409, "invalid_source", "请先启用具有米家预置位或设备级 ONVIF 桥的摄像头。")
		return
	}
	catalogue, err := h.patrolPresets(r.Context(), *camera, patrol.PresetAction{Command: "list"}, nil)
	if err != nil || catalogue.Reason != "ready" || !catalogue.CanGoto || catalogue.Binding == "" {
		patrolError(w, 409, "preset_unavailable", "摄像头当前无法读取可转动的预置位。")
		return
	}
	p.ProviderBinding = catalogue.Binding
	seen := make(map[string]bool)
	for i := -1; i < len(p.Points); i++ {
		pos := &p.Home
		if i >= 0 {
			pos = &p.Points[i]
		}
		name, exists := catalogue.Positions[pos.Token]
		if pos.Provider != catalogue.Provider || !exists || (i >= 0 && seen[pos.Token]) {
			patrolError(w, 409, "preset_missing", "预置位不可用或重复，请刷新并重新选择。")
			return
		}
		if !validPatrolRegion(pos.Region) || !validPatrolQuestion(pos.Question) {
			patrolError(w, 400, "invalid_point", "关注区域或复核问题无效。")
			return
		}
		pos.Name = name
		if i >= 0 {
			seen[pos.Token] = true
		}
	}
	plan, err := h.st.SavePatrolPlan(r.Context(), p)
	if err != nil {
		patrolReadError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"plan": plan})
}

func validPatrolRegion(region *store.BBox) bool {
	if region == nil {
		return true
	}
	for _, v := range []float64{region.X, region.Y, region.W, region.H} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
			return false
		}
	}
	return region.W >= .02 && region.H >= .02 && region.X+region.W <= 1.000000001 && region.Y+region.H <= 1.000000001
}

func validPatrolQuestion(question string) bool {
	switch question {
	case "", "new_object", "removed_object", "door_changed":
		return true
	default:
		return false
	}
}

func samePatrolConfig(a, b store.PatrolPlan) bool {
	samePoint := func(x, y store.PatrolPosition) bool {
		sameRegion := x.Region == nil && y.Region == nil || x.Region != nil && y.Region != nil && *x.Region == *y.Region
		return x.Token == y.Token && x.Provider == y.Provider && x.Question == y.Question && sameRegion && !y.Reset
	}
	if a.Interval != b.Interval || a.Settle != b.Settle || a.FixedReference() != b.FixedReference() ||
		!samePoint(a.Home, b.Home) || len(a.Points) != len(b.Points) {
		return false
	}
	for i, point := range a.Points {
		if !samePoint(point, b.Points[i]) {
			return false
		}
	}
	return true
}

func (h *Handler) handlePatrolRuns(w http.ResponseWriter, r *http.Request) {
	camera, ok := h.patrolStream(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodPost {
		key := r.Header.Get("Idempotency-Key")
		if len(r.Header.Values("Idempotency-Key")) != 1 || !patrolRequestKey.MatchString(key) {
			patrolError(w, 400, "invalid_trigger_key", "请提供有效的巡视请求标识。")
			return
		}
		id, err := h.st.QueuePatrol(r.Context(), camera.ID, key, time.Now().UnixMilli())
		if err != nil {
			patrolReadError(w, err)
			return
		}
		writeJSON(w, 202, map[string]string{"run_id": id})
		return
	}
	q := r.URL.Query()
	filter := q.Get("filter")
	switch filter {
	case "", "changed", "failed", "return_pending":
	default:
		patrolError(w, 400, "invalid_filter", "巡视筛选条件无效。")
		return
	}
	cursor := q.Get("cursor")
	limit := 20
	if raw := q.Get("limit"); raw != "" {
		var err error
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 50 {
			patrolError(w, 400, "invalid_limit", "每页需为 1–50 条记录。")
			return
		}
	}
	runs, next, err := h.st.PatrolHistory(r.Context(), camera.ID, cursor, filter, limit)
	if err != nil {
		patrolReadError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"runs": runs, "next_cursor": next})
}

func (h *Handler) handlePatrolRun(w http.ResponseWriter, r *http.Request) {
	camera, ok := h.patrolStream(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "run_id")
	if r.Method == http.MethodPost {
		var err error
		if raw := chi.URLParam(r, "ordinal"); raw != "" {
			var ordinal int
			ordinal, err = strconv.Atoi(raw)
			if err != nil {
				patrolError(w, 400, "invalid_ordinal", "巡视点位序号无效。")
				return
			}
			err = h.st.ConfirmPatrolView(r.Context(), camera.ID, id, ordinal)
		} else {
			err = h.st.StopPatrol(r.Context(), camera.ID, id)
		}
		if err != nil {
			patrolReadError(w, err)
			return
		}
	}
	run, err := h.st.PatrolRun(r.Context(), camera.ID, id)
	if err != nil {
		patrolReadError(w, err)
		return
	}
	writeJSON(w, 200, run)
}
