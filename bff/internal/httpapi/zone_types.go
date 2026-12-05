package httpapi

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"
)

type zoneType struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Builtin bool   `json:"builtin"`
}

var defaultZoneTypes = []zoneType{{"rest_zones", "休息区", true}, {"danger_zones", "危险区/禁区", true}, {"cat_zones", "宠物禁区", true}, {"bathroom_zones", "卫生间区域", true}, {"bedroom_zones", "卧室区域", true}, {"entry_zones", "大门区域", true}}

func (h *Handler) readZoneTypes(r *http.Request) ([]zoneType, error) {
	result := append([]zoneType{}, defaultZoneTypes...)
	raw, err := h.st.GetSetting(r.Context(), "zone_types")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil {
		var saved struct {
			Types []zoneType `json:"types"`
		}
		if err = json.Unmarshal([]byte(raw), &saved); err != nil {
			return nil, err
		}
		if len(saved.Types) < len(defaultZoneTypes) || len(saved.Types) > 64 {
			return nil, fmt.Errorf("invalid stored zone types")
		}
		result = saved.Types
	}
	return result, nil
}
func (h *Handler) handleGetZoneTypes(w http.ResponseWriter, r *http.Request) {
	types, err := h.readZoneTypes(r)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "could not read zone types"})
		return
	}
	writeJSON(w, 200, map[string]any{"types": types})
}
func (h *Handler) handlePutZoneTypes(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Types []zoneType `json:"types"`
	}
	if err := decodeRuleRequest(w, r, &body); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if len(body.Types) < len(defaultZoneTypes) || len(body.Types) > 64 {
		writeJSON(w, 400, map[string]string{"error": "zone types must contain all builtin types and at most 64 entries"})
		return
	}
	builtin := map[string]bool{}
	for _, item := range defaultZoneTypes {
		builtin[item.Key] = true
	}
	keys, labels := map[string]bool{}, map[string]bool{}
	for i := range body.Types {
		item := &body.Types[i]
		item.Label = strings.TrimSpace(item.Label)
		label := strings.ToLower(item.Label)
		if !validRuleID(item.Key) || keys[item.Key] || labels[label] || !utf8.ValidString(item.Label) || len([]rune(item.Label)) < 1 || len([]rune(item.Label)) > 60 {
			writeJSON(w, 400, map[string]string{"error": "zone type keys and names must be valid and unique"})
			return
		}
		keys[item.Key] = true
		labels[label] = true
		item.Builtin = builtin[item.Key]
	}
	for key := range builtin {
		if !keys[key] {
			writeJSON(w, 400, map[string]string{"error": "builtin zone types cannot be removed"})
			return
		}
	}
	streams, err := h.st.ListStreams(r.Context())
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "could not inspect zone references"})
		return
	}
	for _, stream := range streams {
		cal, err := h.st.GetLatestCalibration(r.Context(), stream.ID)
		if err != nil {
			continue
		}
		for key, raw := range cal.Polygons {
			if zones, ok := raw.([]any); ok && len(zones) > 0 && !keys[key] {
				writeJSON(w, 409, map[string]string{"error": "zone type is still used by a camera"})
				return
			}
		}
	}
	raw, _ := json.Marshal(body)
	if err := h.st.PutSetting(r.Context(), "zone_types", string(raw)); err != nil {
		writeJSON(w, 500, map[string]string{"error": "could not save zone types"})
		return
	}
	writeJSON(w, 200, body)
}
