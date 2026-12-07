package httpserver

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/ding-butler/mi-butler/media/internal/miaccount"
	"github.com/ding-butler/mi-butler/media/internal/ptzcontrol"
	"github.com/ding-butler/mi-butler/media/internal/recorder"
)

func (s *Server) handlePatrolFrames(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if s.rtc == nil || s.rec == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	var body struct {
		StreamID   string                 `json:"stream_id"`
		SourceHash string                 `json:"source_hash"`
		Command    recorder.PatrolCommand `json:"patrol"`
		Started    int64                  `json:"started_at,omitempty"`
		Save       *recorder.PatrolFrame  `json:"save,omitempty"`
		Metadata   json.RawMessage        `json:"metadata,omitempty"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 12<<20))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.Decode(&struct{}{}) != io.EOF || !mediapath.ValidStreamID(body.StreamID) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	spec, ok := s.rtc.RegisteredStream(body.StreamID)
	hash := sha256.Sum256([]byte(spec.RequestedSource))
	if !ok || spec.MockMode || body.SourceHash != hex.EncodeToString(hash[:]) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	device := ptzcontrol.Device(spec.RequestedSource, body.StreamID)
	if !s.rec.PatrolCommandAllowed(r.Context(), device, body.StreamID, body.Command, true) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if body.Save != nil {
		unlock, err := ptzcontrol.Lock(r.Context(), device)
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		defer unlock()
		if err := s.rec.SavePatrolFrame(r.Context(), device, body.StreamID, body.Command, body.Started, *body.Save, body.Metadata); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if did, ok := miaccount.PresetDevice(spec.RequestedSource); ok {
		if bridge := s.xiaomiPresets.bridges[did]; bridge != nil {
			if profile, err := bridge.Profile(r.Context()); err == nil && !bridge.WaitIdle(r.Context(), profile) {
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
		}
	}
	frames, err := s.rec.PatrolFrames(r.Context(), s.rtc.InternalRTSPURL(body.StreamID))
	current, registered := s.rtc.RegisteredStream(body.StreamID)
	if err != nil {
		w.WriteHeader(http.StatusGatewayTimeout)
		return
	}
	if !registered || current != spec || !s.rec.PatrolCommandAllowed(r.Context(), device, body.StreamID, body.Command, true) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(frames)
}

func (s *Server) handlePatrolImage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if s.rec == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	stream, ref := r.URL.Query().Get("stream_id"), r.URL.Query().Get("ref")
	if !mediapath.ValidStreamID(stream) || ref == "" || len(ref) > 128 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	data, err := s.rec.ReadPatrolImage(r.Context(), stream, ref)
	if errors.Is(err, os.ErrNotExist) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(data))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}
