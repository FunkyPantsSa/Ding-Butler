package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const (
	storageAdminRequestLimit = 4 << 10
	storageAdminReplyLimit   = 2 << 20
)

var storageAdminHTTPClient = &http.Client{
	Timeout: 90 * time.Second,
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

var recordingExportHTTPClient = &http.Client{
	Timeout: 12 * time.Minute,
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func (h *Handler) registerStorageAdminRoutes(priv chi.Router) {
	forward := func(path string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, path) }
	}
	priv.Get("/storage", forward("/storage"))
	priv.Get("/storage/objects", forward("/storage/objects"))
	priv.Post("/storage/cleanup/preview", forward("/storage/cleanup/preview"))
	priv.Post("/storage/cleanup", forward("/storage/cleanup"))
	priv.Get("/storage/retention/policy", forward("/storage/retention/policy"))
	priv.Post("/storage/retention/policy", forward("/storage/retention/policy"))
	priv.Post("/storage/retention/preview", forward("/storage/retention/preview"))
	priv.Get("/storage/retention/jobs", forward("/storage/retention/jobs"))
	priv.Post("/storage/retention/jobs", forward("/storage/retention/jobs"))
	priv.Get("/storage/retention/jobs/{job_id}", h.proxyRetentionJob)
	priv.Post("/storage/retention/jobs/{job_id}/resume", h.proxyRetentionJob)
}

func (h *Handler) proxyRetentionJob(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "job_id")
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.String() != id {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "cleanup job not found"})
		return
	}
	path := "/storage/retention/jobs/" + id
	if r.Method == http.MethodPost {
		path += "/resume"
	}
	h.proxyStorageAdmin(w, r, path)
}

// Only the configured media service receives the internal credential. Browser
// cookies, authorization headers, arbitrary destinations and redirects are excluded.
func (h *Handler) proxyStorageAdmin(w http.ResponseWriter, r *http.Request, path string) {
	w.Header().Set("Cache-Control", "no-store")
	serviceToken := h.cfg.MediaServiceTokenValue()
	if serviceToken == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media service authentication is not configured"})
		return
	}
	base := strings.TrimRight(h.cfg.MediaInternalBase, "/")
	if base == "" {
		base = "http://127.0.0.1:8091"
	}
	target, err := url.Parse(base)
	if err != nil || target.Host == "" || target.User != nil || (target.Scheme != "http" && target.Scheme != "https") {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "invalid media HTTP configuration"})
		return
	}
	target.Path = strings.TrimRight(target.Path, "/") + path
	target.RawPath, target.RawQuery, target.Fragment = "", "", ""
	if path == "/storage/objects" {
		query := url.Values{}
		for _, key := range []string{"directory", "cursor", "limit"} {
			if r.URL.Query().Has(key) {
				query.Set(key, r.URL.Query().Get(key))
			}
		}
		target.RawQuery = query.Encode()
	}
	var body []byte
	if r.Method == http.MethodPost {
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, storageAdminRequestLimit))
		if err != nil {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "storage request exceeds 4 KiB"})
			return
		}
		if !json.Valid(body) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON storage request"})
			return
		}
	}
	upstream, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), bytes.NewReader(body))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not prepare storage request"})
		return
	}
	upstream.Header.Set("Authorization", "Bearer "+serviceToken)
	upstream.Header.Set("Accept", "application/json")
	if r.Method == http.MethodPost {
		upstream.Header.Set("Content-Type", "application/json")
	}
	client := storageAdminHTTPClient
	if path == "/recordings/exports" {
		client = recordingExportHTTPClient
	}
	response, err := doServiceRequest(client, upstream, "media")
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "media storage unavailable; check media service and BFF_MEDIA_INTERNAL_BASE"})
		return
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "media storage access denied; check matching BFF and media service credentials"})
		return
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, storageAdminReplyLimit+1))
	if err != nil || len(raw) > storageAdminReplyLimit || !json.Valid(raw) || response.StatusCode >= 300 && response.StatusCode < 400 {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "invalid storage response from media service"})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(raw)
}
