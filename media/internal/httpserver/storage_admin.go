package httpserver

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/ding-butler/mi-butler/media/internal/storage"
)

func storageJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func storageError(w http.ResponseWriter, err error) {
	status := http.StatusServiceUnavailable
	if errors.Is(err, storage.ErrInvalidRetention) || errors.Is(err, storage.ErrConfirmationRequired) || errors.Is(err, storage.ErrInvalidCursor) || errors.Is(err, storage.ErrInvalidDirectory) {
		status = http.StatusBadRequest
	}
	if errors.Is(err, storage.ErrInvalidPreview) {
		status = http.StatusConflict
	}
	storageJSON(w, status, map[string]string{"error": err.Error()})
}

func storageMethod(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	if slices.Contains(methods, r.Method) {
		return true
	}
	w.Header().Set("Allow", strings.Join(methods, ", "))
	storageJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	return false
}

func storageBody(w http.ResponseWriter, r *http.Request, value any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		storageJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		storageJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return false
	}
	return true
}

func (s *Server) handleStorageOverview(w http.ResponseWriter, r *http.Request) {
	if !storageMethod(w, r, http.MethodGet) {
		return
	}
	if s.storageAdmin == nil {
		storageError(w, storage.ErrAdminUnavailable)
		return
	}
	result, err := s.storageAdmin.Overview(r.Context())
	if err != nil {
		storageError(w, err)
		return
	}
	storageJSON(w, http.StatusOK, result)
}

func (s *Server) handleStorageObjects(w http.ResponseWriter, r *http.Request) {
	if !storageMethod(w, r, http.MethodGet) {
		return
	}
	if s.storageAdmin == nil {
		storageError(w, storage.ErrAdminUnavailable)
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 200 {
			storageJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be between 1 and 200"})
			return
		}
		limit = parsed
	}
	// Presence selects directory browsing, including an explicit empty root.
	// Calls without directory retain the flat-list compatibility contract.
	if r.URL.Query().Has("directory") {
		result, err := s.storageAdmin.Browse(r.Context(), r.URL.Query().Get("directory"), r.URL.Query().Get("cursor"), limit)
		if err != nil {
			storageError(w, err)
			return
		}
		storageJSON(w, http.StatusOK, result)
		return
	}
	result, err := s.storageAdmin.List(r.Context(), r.URL.Query().Get("cursor"), limit)
	if err != nil {
		storageError(w, err)
		return
	}
	storageJSON(w, http.StatusOK, result)
}

func (s *Server) handleStorageCleanupPreview(w http.ResponseWriter, r *http.Request) {
	if !storageMethod(w, r, http.MethodPost) {
		return
	}
	if s.storageAdmin == nil {
		storageError(w, storage.ErrAdminUnavailable)
		return
	}
	var input struct {
		RetainDays int    `json:"retain_days"`
		Cursor     string `json:"cursor,omitempty"`
	}
	if !storageBody(w, r, &input) {
		return
	}
	result, err := s.storageAdmin.Preview(r.Context(), input.RetainDays, input.Cursor)
	if err != nil {
		storageError(w, err)
		return
	}
	storageJSON(w, http.StatusOK, result)
}

func (s *Server) handleStorageCleanup(w http.ResponseWriter, r *http.Request) {
	if !storageMethod(w, r, http.MethodPost) {
		return
	}
	if s.storageAdmin == nil {
		storageError(w, storage.ErrAdminUnavailable)
		return
	}
	var input struct {
		PreviewToken string `json:"preview_token"`
		Confirm      bool   `json:"confirm"`
	}
	if !storageBody(w, r, &input) {
		return
	}
	result, err := s.storageAdmin.Cleanup(r.Context(), input.PreviewToken, input.Confirm)
	if err != nil {
		storageError(w, err)
		return
	}
	storageJSON(w, http.StatusOK, result)
}
