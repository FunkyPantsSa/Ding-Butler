package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/go-chi/chi/v5"
)

type databasePreviewKey struct {
	scope  string
	hours  int
	before int64
}

type databasePreviewRegistry struct {
	mu     sync.Mutex
	issued map[databasePreviewKey]time.Time
}

func (p *databasePreviewRegistry) register(preview *store.CleanupPreview) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if p.issued == nil {
		p.issued = make(map[databasePreviewKey]time.Time)
	}
	for key, issued := range p.issued {
		if now.Sub(issued) > 15*time.Minute {
			delete(p.issued, key)
		}
	}
	// A bounded registry makes confirmation independent of browser storage
	// without retaining an unlimited number of abandoned previews.
	if len(p.issued) >= 256 {
		var oldestKey databasePreviewKey
		oldest := now
		for key, issued := range p.issued {
			if issued.Before(oldest) {
				oldestKey, oldest = key, issued
			}
		}
		delete(p.issued, oldestKey)
	}
	p.issued[databasePreviewKey{preview.Scope, preview.RetainHours, preview.BeforeMS}] = now
}

func (p *databasePreviewRegistry) consume(request store.CleanupRequest) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := databasePreviewKey{request.Scope, request.RetainHours, request.BeforeMS}
	issued, ok := p.issued[key]
	if !request.Confirm || !ok || time.Since(issued) > 15*time.Minute {
		return false
	}
	delete(p.issued, key)
	return true
}

func (h *Handler) handleDatabaseOverview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	result, err := h.st.DatabaseOverview(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load database overview"})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) handleDatabaseRows(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	page, pageSize := 1, 25
	for key, target := range map[string]*int{"page": &page, "page_size": &pageSize} {
		if value := r.URL.Query().Get(key); value != "" {
			n, err := strconv.Atoi(value)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": key + " must be an integer"})
				return
			}
			*target = n
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	result, err := h.st.BrowseDatabase(ctx, chi.URLParam(r, "table"), page, pageSize)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrDatabaseTable):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown database table"})
		case errors.Is(err, store.ErrCleanupRequest):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load database rows"})
		}
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func decodeCleanupRequest(w http.ResponseWriter, r *http.Request) (store.CleanupRequest, bool) {
	var request store.CleanupRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid cleanup request"})
		return request, false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request must contain exactly one JSON object"})
		return request, false
	}
	return request, true
}

func (h *Handler) handleDatabaseCleanupPreview(w http.ResponseWriter, r *http.Request) {
	request, ok := decodeCleanupRequest(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	result, err := h.st.PreviewDatabaseCleanup(ctx, request)
	if err != nil {
		writeDatabaseCleanupError(w, err)
		return
	}
	h.databasePreviews.register(result)
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) handleDatabaseCleanup(w http.ResponseWriter, r *http.Request) {
	request, ok := decodeCleanupRequest(w, r)
	if !ok {
		return
	}
	if !h.databasePreviews.consume(request) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "confirm is required; preview this scope and retain_hours again before cleanup"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	deleted, err := h.st.CleanupDatabase(ctx, request)
	if err != nil {
		writeDatabaseCleanupError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"scope": request.Scope, "before_ms": request.BeforeMS, "deleted": deleted})
}

func writeDatabaseCleanupError(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrCleanupRequest) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not complete database cleanup"})
}
