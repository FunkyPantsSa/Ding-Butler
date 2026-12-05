package httpapi

import (
	"github.com/go-chi/chi/v5"
	"net/http"
)

// Reuse the bounded, authenticated media administration proxy. A browser never
// chooses a media host or receives the internal media service credential.
func (h *Handler) registerRecordingCleanupRoutes(priv chi.Router) {
	priv.Get("/recordings/storage", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/storage") })
	priv.Post("/recordings/archive", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/archive") })
	priv.Post("/recordings/exports", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/exports") })
	priv.Post("/recordings/cleanup/preview", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/cleanup/preview") })
	priv.Post("/recordings/cleanup", func(w http.ResponseWriter, r *http.Request) { h.proxyStorageAdmin(w, r, "/recordings/cleanup") })
}
