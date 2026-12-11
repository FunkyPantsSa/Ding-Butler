package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/go-chi/chi/v5"
)

func (h *Handler) handleAlertSnapshot(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if strings.HasPrefix(id, "rv_") {
		h.serveVisitPreview(w, r, id)
		return
	}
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

func (h *Handler) serveVisitPreview(w http.ResponseWriter, r *http.Request, id string) {
	w.Header().Set("Cache-Control", "private, no-store")
	visit, err := h.st.GetRuleVisit(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil || h.mediaClient == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "recorded preview unavailable"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	frame, err := h.mediaClient.GetSnapshot(ctx, &mediav1.GetSnapshotRequest{
		StreamId: visit.StreamID, RecordedWallTimeMs: visit.StartMS,
		Purpose: mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_RECORDED_PREVIEW,
	})
	if status.Code(err) == codes.NotFound {
		http.NotFound(w, r)
		return
	}
	data := frame.GetPreviewJpeg()
	if err != nil || frame.GetWallTimeMs() != visit.StartMS || http.DetectContentType(data) != "image/jpeg" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "recorded preview unavailable"})
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	_, _ = w.Write(data)
}
