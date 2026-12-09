package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
)

func (h *Handler) simulateAlertFrames(w http.ResponseWriter, r *http.Request, d rules.Definition, from, to int64, limit int) {
	ctx := r.Context()
	raw, err := h.st.ListRuleAnalysisFrames(ctx, d.Scope.StreamIDs, from, to, limit+1)
	if err != nil {
		writeRuleError(w, err)
		return
	}
	truncated := len(raw) > limit
	if truncated {
		raw = raw[:limit]
	}
	type calibrationKey struct {
		stream  string
		version int
	}
	calibrations := map[calibrationKey]*store.Calibration{}
	inputs := make([]rules.FrameInput, 0, len(raw))
	missing := len(raw) == 0 || from < time.Now().Add(-24*time.Hour).UnixMilli()
	previous := make(map[string]rules.FrameInput)
	var evidenceBudget int
	for _, encoded := range raw {
		var f rules.FrameInput
		if err := json.Unmarshal([]byte(encoded), &f); err != nil {
			writeRuleError(w, err)
			return
		}
		evidenceBudget += 1 + len(f.Targets)
		if evidenceBudget > 20000 {
			truncated = true
			break
		}
		if last, ok := previous[f.StreamID]; !ok {
			missing = missing || f.WallTimeMS-from > 1500
		} else if last.SessionID == f.SessionID && f.FrameID != last.FrameID+1 {
			missing = true
		}
		previous[f.StreamID] = f
		missing = missing || f.Capabilities[d.When.Entity.Capability] != "complete"
		if d.When.ZoneID != "" {
			key := calibrationKey{f.StreamID, f.CalibrationVersion}
			cal, found := calibrations[key]
			if !found && f.CalibrationVersion > 0 {
				cal, err = h.st.GetCalibrationVersion(ctx, f.StreamID, f.CalibrationVersion)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					writeRuleError(w, err)
					return
				}
				calibrations[key] = cal
			}
			f.Calibration = cal
			missing = missing || cal == nil
		}
		inputs = append(inputs, f)
	}
	for _, stream := range d.Scope.StreamIDs {
		last, found := previous[stream]
		missing = missing || !found || to-last.WallTimeMS > 1500
	}
	steps, err := rules.SimulateFrames(d, inputs)
	if err != nil {
		writeRuleError(w, err)
		return
	}
	matches := make([]rules.SimulationStep, 0)
	for _, step := range steps {
		if step.Matched {
			matches = append(matches, step)
		}
	}
	limitations := []string{"以所选时段的第一帧为基线，时段之前的访问、累计停留和冷却不参与预估"}
	if missing {
		limitations = append(limitations, "所选时段存在缺失采样帧、未完成的检测或不可用的历史标定；旧的逐条检测无法提供空置或稳定物种证据")
	}
	if truncated {
		limitations = append(limitations, "采样数量超过试运行上限，仅评估了前面的帧")
	}
	known := []map[string]any{}
	if missing {
		rows, err := h.st.ListRuleSimulationDetections(ctx, d.Scope.StreamIDs, from, to, min(limit, 1000))
		if err != nil {
			writeRuleError(w, err)
			return
		}
		for _, row := range rows {
			if row.Type != d.When.Entity.Capability {
				continue
			}
			var payload struct {
				Species string `json:"species"`
			}
			_ = json.Unmarshal([]byte(row.PayloadJSON), &payload)
			known = append(known, map[string]any{"event_id": row.EventID, "stream_id": row.StreamID,
				"session_id": row.SessionID, "track_id": row.TrackID, "wall_time_ms": row.WallTimeMS, "raw_species": payload.Species})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"matches": matches, "steps": steps, "known_detections": known, "history_incomplete": missing || truncated,
		"limitations": limitations, "from": from, "to": to, "observation_count": len(inputs), "truncated": truncated,
	})
}
