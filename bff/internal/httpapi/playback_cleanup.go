package httpapi

import (
	"bytes"
	"io"
	"net/http"
	"regexp"

	"github.com/go-chi/chi/v5"
)

// Reuse the bounded, authenticated media administration proxy. A browser never
// chooses a media host or receives the internal media service credential.
func (h *Handler) registerRecordingCleanupRoutes(priv chi.Router) {
	priv.Get("/recordings/storage", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/storage") })
	priv.Post("/recordings/storage/cache", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/storage/cache") })
	priv.Get("/recordings/processing", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/processing") })
	priv.Post("/recordings/processing", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/processing") })
	priv.Post("/recordings/archive", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/archive") })
	priv.Post("/recordings/exports", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/exports") })
	priv.Post("/recordings/cleanup/preview", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/cleanup/preview") })
	priv.Post("/recordings/cleanup", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/cleanup") })
	priv.Get("/recordings/cleanup/jobs", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/cleanup/jobs") })
	priv.Post("/recordings/cleanup/jobs", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/cleanup/jobs") })
	priv.Get("/recordings/cleanup/jobs/{job_id}", h.proxyRecordingCleanupJob)
	priv.Post("/recordings/cleanup/jobs/{job_id}/cancel", h.proxyRecordingCleanupJob)
}

var recordingCleanupJobID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (h *Handler) proxyRecordingCleanupJob(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "job_id")
	if !recordingCleanupJobID.MatchString(id) || r.URL.EscapedPath() != r.URL.Path {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid recording cleanup job ID"})
		return
	}
	path := "/recordings/cleanup/jobs/" + id
	if r.Method == http.MethodPost {
		path += "/cancel"
		// The shared proxy requires JSON for POST. Normalize an optional empty
		// cancel body here, leaving its bounds and strict media validation intact.
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, storageAdminRequestLimit))
		if err != nil {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "cleanup request exceeds 4 KiB"})
			return
		}
		if len(bytes.TrimSpace(body)) == 0 {
			body = []byte(`{}`)
		}
		r = r.Clone(r.Context())
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
	}
	h.proxyStorageAdmin(w, r, path)
}
