package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/recorder"
)

func recordingCleanupError(w http.ResponseWriter, err error) {
	status := http.StatusServiceUnavailable
	if errors.Is(err, recorder.ErrRecordingCleanupRequest) {
		status = http.StatusBadRequest
	}
	if errors.Is(err, recorder.ErrRecordingCleanupPreview) || errors.Is(err, recorder.ErrRecordingCleanupConflict) {
		status = http.StatusConflict
	}
	if errors.Is(err, recorder.ErrRecordingCleanupJob) {
		status = http.StatusNotFound
	}
	message := "recording cleanup unavailable; check media storage and shared database"
	if status != http.StatusServiceUnavailable {
		message = err.Error()
	}
	storageJSON(w, status, map[string]string{"error": message})
}
func (s *Server) handleRecordingCleanupPreview(w http.ResponseWriter, r *http.Request) {
	if !storageMethod(w, r, http.MethodPost) {
		return
	}
	if s.rec == nil {
		storageJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "recorder unavailable"})
		return
	}
	var input struct {
		RetainHours json.RawMessage `json:"retain_hours"`
		RetainDays  json.RawMessage `json:"retain_days"`
		StreamID    string          `json:"stream_id"`
		AllBatches  bool            `json:"all_batches"`
	}
	if !storageBody(w, r, &input) {
		return
	}
	// Preserve old day-based clients while requiring one explicit unit. Raw
	// messages distinguish an absent field from null or two supplied units.
	if (len(input.RetainHours) == 0) == (len(input.RetainDays) == 0) {
		recordingCleanupError(w, recorder.ErrRecordingCleanupRequest)
		return
	}
	retention := input.RetainHours
	if len(input.RetainDays) > 0 {
		retention = input.RetainDays
	}
	var retain int
	if err := json.Unmarshal(retention, &retain); err != nil || retain < 1 {
		recordingCleanupError(w, recorder.ErrRecordingCleanupRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var result recorder.RecordingCleanupPreview
	var err error
	if input.AllBatches {
		if len(input.RetainDays) > 0 {
			if retain > 3650 {
				recordingCleanupError(w, recorder.ErrRecordingCleanupRequest)
				return
			}
			retain *= 24
		}
		result, err = s.rec.PreviewAllRecordingCleanupHours(ctx, retain, input.StreamID)
		if err == nil && len(input.RetainDays) > 0 {
			result.RetainDays = retain / 24
		}
	} else if len(input.RetainDays) > 0 {
		result, err = s.rec.PreviewRecordingCleanup(ctx, retain, input.StreamID)
	} else {
		result, err = s.rec.PreviewRecordingCleanupHours(ctx, retain, input.StreamID)
	}
	if err != nil {
		recordingCleanupError(w, err)
		return
	}
	storageJSON(w, http.StatusOK, result)
}
func (s *Server) handleRecordingCleanup(w http.ResponseWriter, r *http.Request) {
	if !storageMethod(w, r, http.MethodPost) {
		return
	}
	if s.rec == nil {
		storageJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "recorder unavailable"})
		return
	}
	var input struct {
		PreviewToken string `json:"preview_token"`
		Confirm      bool   `json:"confirm"`
	}
	if !storageBody(w, r, &input) {
		return
	}
	// Full-scope plans yield between execution chunks. Leave room for the last
	// bounded object request and serialize a result before proxy timeouts.
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	result, err := s.rec.CleanupRecordings(ctx, input.PreviewToken, input.Confirm)
	if err != nil {
		recordingCleanupError(w, err)
		return
	}
	storageJSON(w, http.StatusOK, result)
}
