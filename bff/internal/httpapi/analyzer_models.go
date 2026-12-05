package httpapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	analyzerModelRequestLimit = 16 << 10
	analyzerModelReplyLimit   = 2 << 20
)

var analyzerModelHTTPClient = &http.Client{
	Timeout: 12 * time.Second,
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func (h *Handler) handleAnalyzerModels(w http.ResponseWriter, r *http.Request) {
	h.proxyAnalyzerModels(w, r, "/models")
}

func (h *Handler) handleAnalyzerModelDownloads(w http.ResponseWriter, r *http.Request) {
	h.proxyAnalyzerModels(w, r, "/models/downloads")
}

// The destination and paths come from server configuration, never browser input.
// Session cookies and other browser credentials are deliberately not forwarded.
func (h *Handler) proxyAnalyzerModels(w http.ResponseWriter, r *http.Request, path string) {
	base := strings.TrimRight(h.cfg.AnalyzerHTTP, "/")
	if base == "" {
		base = "http://127.0.0.1:8092"
	}
	target, err := url.Parse(base)
	if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") || target.User != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "invalid analyzer HTTP configuration"})
		return
	}
	target.Path = strings.TrimRight(target.Path, "/") + path
	target.RawPath, target.RawQuery, target.Fragment = "", "", ""
	if path == "/models" {
		if profile := r.URL.Query().Get("profile"); profile != "" {
			target.RawQuery = url.Values{"profile": []string{profile}}.Encode()
		}
	}
	var body []byte
	if r.Method == http.MethodPost {
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, analyzerModelRequestLimit))
		if err != nil {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "model request exceeds 16 KiB"})
			return
		}
		if !json.Valid(body) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON model request"})
			return
		}
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), bytes.NewReader(body))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not prepare analyzer request"})
		return
	}
	req.Header.Set("Accept", "application/json")
	if token := h.analyzerModelToken(); token != "" {
		req.Header.Set("X-Analyzer-Model-Token", token)
	}
	if r.Method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := doServiceRequest(analyzerModelHTTPClient, req, "analyzer")
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "analyzer unavailable; check BFF_ANALYZER_HTTP and analyzer service"})
		return
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, analyzerModelReplyLimit+1))
	if err != nil || len(raw) > analyzerModelReplyLimit || !json.Valid(raw) || resp.StatusCode >= 300 && resp.StatusCode < 400 {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "invalid model response from analyzer"})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(raw)
}

// Derive an internal credential without sending the BFF session signing key.
// Dedicated deployments can instead configure the same explicit token on both
// services. Browser-supplied headers are never copied into the upstream request.
func (h *Handler) analyzerModelToken() string {
	if h.cfg.AnalyzerModelToken != "" {
		return h.cfg.AnalyzerModelToken
	}
	if h.cfg.SessionSecret == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(h.cfg.SessionSecret))
	_, _ = mac.Write([]byte("ding-butler/analyzer-models/v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *Handler) handleReloadAnalyzerModels(w http.ResponseWriter, r *http.Request) {
	type failure struct {
		StreamID string `json:"stream_id"`
		Error    string `json:"error"`
	}
	if h.streamMgr == nil || h.analyzerClient == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "reloaded": 0, "failed": []failure{}, "error": "analyzer client unavailable",
		})
		return
	}
	streams, err := h.st.ListStreams(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not list analyzer streams"})
		return
	}
	failed := []failure{}
	reloaded := 0
	// Keep each individual reload bounded without detaching work from the user.
	for _, stream := range streams {
		if !stream.Enabled || !h.streamMgr.AnalysisActive(r.Context(), stream.ID) {
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		err := h.streamMgr.ReloadAnalysis(ctx, stream)
		cancel()
		if err != nil {
			failed = append(failed, failure{StreamID: stream.ID, Error: err.Error()})
		} else {
			reloaded++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": len(failed) == 0, "reloaded": reloaded, "failed": failed})
}
