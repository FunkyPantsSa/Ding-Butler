package httpapi

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

func (h *Handler) registerStreamDiagnosticRoutes(priv chi.Router) {
	priv.Post("/streams/{id}/preset-probe", h.handlePresetProbe)
	priv.Get("/streams/{id}/diagnostics", h.handleStreamDiagnostics)
	priv.Post("/streams/{id}/quality", h.handleStreamQuality)
	priv.Post("/streams/{id}/quality-probes", h.handleStartQualityProbe)
	priv.Get("/streams/{id}/quality-probes/{probe_id}", h.handleGetQualityProbe)
	priv.Delete("/streams/{id}/quality-probes/{probe_id}", h.handleCancelQualityProbe)
}

func (h *Handler) handleStreamDiagnostics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := chi.URLParam(r, "id")
	if _, err := h.st.GetStream(r.Context(), id); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, sql.ErrNoRows) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]string{"error": "stream unavailable"})
		return
	}
	base := strings.TrimRight(h.cfg.MediaInternalBase, "/")
	if base == "" {
		base = "http://127.0.0.1:8091"
	}
	target, err := url.Parse(base)
	if err != nil || target.Host == "" || target.User != nil || (target.Scheme != "http" && target.Scheme != "https") || h.cfg.MediaServiceTokenValue() == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media service is not configured"})
		return
	}
	target.Path = strings.TrimRight(target.Path, "/") + "/streams/diagnostics"
	target.RawPath, target.Fragment = "", ""
	target.RawQuery = url.Values{"stream_id": {id}}.Encode()
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target.String(), nil)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not prepare diagnostic request"})
		return
	}
	req.Header.Set("Authorization", "Bearer "+h.cfg.MediaServiceTokenValue())
	client := &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := doServiceRequest(client, req, "media")
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "media stream diagnostics unavailable"})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "media service authentication failed"})
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (256<<10)+1))
	if err != nil || len(raw) > 256<<10 || !json.Valid(raw) || resp.StatusCode >= 300 && resp.StatusCode < 400 {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "invalid media diagnostic response"})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(raw)
}

func (h *Handler) handleStreamQuality(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	current, err := h.st.GetStream(r.Context(), id)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, sql.ErrNoRows) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]string{"error": "stream unavailable"})
		return
	}
	var body struct {
		Subtype *string `json:"subtype"`
		Channel *string `json:"channel"`
		Subdid  *string `json:"subdid"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err != nil || !json.Valid(raw) || decoder.Decode(&body) != nil || body.Subtype == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "subtype is required"})
		return
	}
	validSubtype := *body.Subtype == "" || *body.Subtype == "hd" || *body.Subtype == "sd" || *body.Subtype == "auto"
	if !validSubtype {
		if len(*body.Subtype) != 1 || (*body.Subtype)[0] < '0' || (*body.Subtype)[0] > '5' {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "subtype must be empty, hd, sd, auto or 0..5"})
			return
		}
	}
	for _, value := range []*string{body.Channel, body.Subdid} {
		if value != nil && (len(*value) > 128 || strings.ContainsAny(*value, "\r\n\x00")) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "channel and subdid must be at most 128 characters"})
			return
		}
	}
	if !json.Valid(raw) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	source, err := url.Parse(current.InternalRTSPURL)
	if err != nil || source.Scheme != "xiaomi" || source.Host == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "quality selection requires a Xiaomi source"})
		return
	}
	query := source.Query()
	if *body.Subtype == "" {
		query.Del("subtype")
	} else {
		query.Set("subtype", *body.Subtype)
	}
	if body.Channel != nil {
		if *body.Channel == "" {
			query.Del("channel")
		} else {
			query.Set("channel", *body.Channel)
		}
	}
	if body.Subdid != nil {
		if *body.Subdid == "" {
			query.Del("subdid")
		} else {
			query.Set("subdid", *body.Subdid)
		}
	}
	source.RawQuery = query.Encode()
	current.InternalRTSPURL = source.String()
	if err := h.st.UpsertStream(r.Context(), *current); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save stream quality"})
		return
	}
	if current.Enabled {
		if h.streamMgr == nil || h.mediaClient == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "清晰度配置已保存，但媒体服务未连接；请恢复服务后重连摄像头。", "configuration_saved": true})
			return
		}
		if err := h.streamMgr.StartStream(r.Context(), *current); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "清晰度配置已保存，但媒体或分析重连失败；请检查服务后重新连接，并刷新探测确认实际清晰度。", "configuration_saved": true})
			return
		}
	}
	query = source.Query()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stream_id": id, "subtype": query.Get("subtype"), "channel": query.Get("channel"), "subdid": query.Get("subdid"), "reconnected": current.Enabled})
}
