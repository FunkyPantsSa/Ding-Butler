package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

func (h *Handler) handleAlertSnapshot(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	settings, err := h.loadMediaAccess(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media access settings unavailable"})
		return
	}
	if !settings.ProxyEnabled {
		if ref, ok := h.alertSnapshots.DirectPageRef(r.Context(), id); ok {
			h.serveMediaRef(w, r, ref, false)
			return
		}
	}
	data := h.alertSnapshots.ReadForPage(r.Context(), id)
	if len(data) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(data))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Media-Delivery", "bff-generated")
	_, _ = w.Write(data)
}
