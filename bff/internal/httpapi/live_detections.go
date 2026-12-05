package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/go-chi/chi/v5"
)

type liveDetectionFrame struct {
	StreamID            string            `json:"stream_id"`
	SessionID           string            `json:"session_id"`
	AnalysisActive      bool              `json:"analysis_active"`
	WallTimeMS          *int64            `json:"wall_time_ms"`
	FrameAgeMS          *int64            `json:"frame_age_ms"`
	FrameWidth          int               `json:"frame_width"`
	FrameHeight         int               `json:"frame_height"`
	ConfidenceThreshold float64           `json:"confidence_threshold"`
	Detections          []json.RawMessage `json:"detections"`
}

// Preview uses the last completed inference frame, including its empty result.
// Alert-history queries deliberately retain their temporal confirmation rules.
func (h *Handler) handleLiveDetections(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	stream, err := h.st.GetStream(r.Context(), id)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, sql.ErrNoRows) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]string{"error": "could not read stream"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if !stream.Enabled || (h.streamMgr != nil && h.streamMgr.IsAnalysisOff(r.Context(), id)) {
		writeJSON(w, http.StatusOK, liveDetectionFrame{StreamID: id,
			ConfidenceThreshold: h.st.ConfidenceThreshold(r.Context()), Detections: []json.RawMessage{}})
		return
	}

	base := strings.TrimRight(h.cfg.AnalyzerHTTP, "/")
	if base == "" {
		base = "http://127.0.0.1:8092"
	}
	target, err := url.Parse(base)
	if err != nil || target.Host == "" || target.User != nil || (target.Scheme != "http" && target.Scheme != "https") {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "invalid analyzer HTTP configuration"})
		return
	}
	target.Path = strings.TrimRight(target.Path, "/") + "/live-detections/" + id
	target.RawPath, target.RawQuery, target.Fragment = "", "", ""
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not prepare live detection request"})
		return
	}
	req.Header.Set("Accept", "application/json")
	if token := h.cfg.AnalyzerServiceTokenValue(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := doServiceRequest(analyzerStatusHTTPClient, req, "analyzer")
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "analyzer live detections unavailable"})
		return
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	var frame liveDetectionFrame
	if err != nil || len(raw) > 1<<20 || resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &frame) != nil ||
		frame.StreamID != id || !store.ValidConfidenceThreshold(frame.ConfidenceThreshold) ||
		frame.FrameWidth < 0 || frame.FrameHeight < 0 || (frame.FrameAgeMS != nil && *frame.FrameAgeMS < 0) ||
		(frame.AnalysisActive && frame.SessionID == "") || frame.Detections == nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "invalid live detection response from analyzer"})
		return
	}
	if !frame.AnalysisActive || frame.FrameAgeMS == nil || *frame.FrameAgeMS > 3000 || frame.WallTimeMS == nil {
		frame.Detections = []json.RawMessage{}
	}
	writeJSON(w, http.StatusOK, frame)
}
