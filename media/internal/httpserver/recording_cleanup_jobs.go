package httpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/recorder"
)

func (s *Server) handleRecordingCleanupJobs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		storageJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if s.rec == nil {
		storageJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "recorder unavailable"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if r.Method == http.MethodGet {
		items, err := s.rec.ListRecordingCleanupJobs(ctx)
		if err != nil {
			recordingCleanupError(w, err)
			return
		}
		storageJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	var input struct {
		PreviewToken string `json:"preview_token"`
		Confirm      bool   `json:"confirm"`
	}
	if !storageBody(w, r, &input) {
		return
	}
	job, err := s.rec.StartRecordingCleanupJob(ctx, input.PreviewToken, input.Confirm)
	if err != nil {
		recordingCleanupError(w, err)
		return
	}
	storageJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleRecordingCleanupJob(w http.ResponseWriter, r *http.Request) {
	tail := strings.TrimPrefix(r.URL.Path, "/recordings/cleanup/jobs/")
	id, action, hasAction := strings.Cut(tail, "/")
	if !recorder.ValidRecordingCleanupJobID(id) || r.URL.EscapedPath() != r.URL.Path {
		recordingCleanupError(w, recorder.ErrRecordingCleanupRequest)
		return
	}
	if hasAction && action != "cancel" {
		storageJSON(w, http.StatusNotFound, map[string]string{"error": "recording cleanup endpoint not found"})
		return
	}
	method := http.MethodGet
	if hasAction {
		method = http.MethodPost
	}
	if !storageMethod(w, r, method) {
		return
	}
	if s.rec == nil {
		storageJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "recorder unavailable"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	var job recorder.RecordingCleanupJob
	var err error
	if hasAction {
		// An absent body and an empty JSON object are both valid cancellation
		// requests. Reject unknown fields and trailing JSON as on other APIs.
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if decodeErr := decoder.Decode(&struct{}{}); decodeErr != io.EOF {
			if decodeErr != nil || decoder.Decode(new(any)) != io.EOF {
				storageJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
				return
			}
		}
		job, err = s.rec.CancelRecordingCleanupJob(ctx, id)
	} else {
		job, err = s.rec.GetRecordingCleanupJob(ctx, id)
	}
	if err != nil {
		recordingCleanupError(w, err)
		return
	}
	storageJSON(w, http.StatusOK, job)
}
