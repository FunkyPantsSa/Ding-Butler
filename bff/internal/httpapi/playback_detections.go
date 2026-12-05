package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
)

type detectionCursor struct {
	WallTimeMS int64  `json:"time"`
	EventID    string `json:"id"`
}

// Historical detections use wall time, matching recordings even when detector
// PTS is relative to a session. The compound cursor keeps simultaneous tracks
// intact across page boundaries.
func (h *Handler) handleHistoricalDetections(w http.ResponseWriter, r *http.Request, streamID string) {
	query := r.URL.Query()
	var fromMS, toMS int64
	for name, target := range map[string]*int64{"from": &fromMS, "to": &toMS} {
		raw := query.Get(name)
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": name + " must be a non-negative Unix timestamp in milliseconds"})
			return
		}
		*target = parsed
	}
	if fromMS > toMS {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "from must not be after to"})
		return
	}
	limit := 10000
	if raw := query.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be a positive integer"})
			return
		}
		limit = min(parsed, 10000)
	}
	var cursor detectionCursor
	if raw := query.Get("cursor"); raw != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil || json.Unmarshal(decoded, &cursor) != nil || cursor.EventID == "" || cursor.WallTimeMS < fromMS || cursor.WallTimeMS > toMS {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid detection cursor"})
			return
		}
	}
	confidenceThreshold := h.st.ConfidenceThreshold(r.Context())
	rows, err := h.st.ListStreamDetectionsBetween(r.Context(), streamID, query.Get("type"), fromMS, toMS, cursor.WallTimeMS, cursor.EventID, limit+1, confidenceThreshold)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	hasMore := len(rows) > limit
	nextCursor := ""
	if hasMore {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		encoded, _ := json.Marshal(detectionCursor{WallTimeMS: last.WallTimeMS, EventID: last.EventID})
		nextCursor = base64.RawURLEncoding.EncodeToString(encoded)
	}
	h.writeStreamDetections(w, r, streamID, rows, confidenceThreshold, map[string]any{"has_more": hasMore, "next_cursor": nextCursor})
}
