package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// handleAnalyzerStatus returns the analyzer's detailed, per-stream runtime
// telemetry through the authenticated BFF. The browser never talks to the
// analyzer's internal health endpoint directly.
func (h *Handler) handleAnalyzerStatus(w http.ResponseWriter, r *http.Request) {
	target := h.internalAnalyzerURL("/healthz")
	if target == nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "invalid analyzer HTTP configuration"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not prepare analyzer status request"})
		return
	}
	req.Header.Set("Accept", "application/json")
	resp, err := doServiceRequest(analyzerStatusHTTPClient, req, "analyzer")
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "analyzer unavailable; check BFF_ANALYZER_HTTP and analyzer service"})
		return
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	var status map[string]any
	if err != nil || len(raw) > 1<<20 || !json.Valid(raw) || json.Unmarshal(raw, &status) != nil || status == nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "invalid status response from analyzer"})
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "analyzer returned an unsuccessful status response"})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, status)
}

var analyzerStatusHTTPClient = serviceHTTPClient(4 * time.Second)
