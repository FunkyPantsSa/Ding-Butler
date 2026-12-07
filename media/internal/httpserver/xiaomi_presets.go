package httpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/ding-butler/mi-butler/media/internal/miaccount"
	"github.com/ding-butler/mi-butler/media/internal/onvif"
	"github.com/ding-butler/mi-butler/media/internal/ptzcontrol"
	"github.com/ding-butler/mi-butler/media/internal/recorder"
)

type xiaomiPresetDevices struct {
	mu      sync.Mutex
	active  map[string]bool
	bridges map[string]*onvif.PresetBridge
}

func newXiaomiPresetDevices(raw string) *xiaomiPresetDevices {
	devices := &xiaomiPresetDevices{
		active: make(map[string]bool), bridges: make(map[string]*onvif.PresetBridge),
	}
	if raw == "" {
		return devices
	}
	var bindings map[string]struct {
		URL     string `json:"url"`
		Profile string `json:"profile"`
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&bindings) != nil || decoder.Decode(&struct{}{}) != io.EOF || len(bindings) > 256 {
		log.Print("[media] invalid MEDIA_XIAOMI_PRESET_ONVIF bindings")
		return devices
	}
	for did, binding := range bindings {
		if len(did) == 0 || len(did) > 128 || strings.TrimSpace(did) != did || len(binding.Profile) > 256 {
			log.Print("[media] ignored invalid camera identity in MEDIA_XIAOMI_PRESET_ONVIF")
			continue
		}
		bridge, err := onvif.NewPresetBridge(binding.URL, binding.Profile)
		if err != nil {
			log.Print("[media] ignored invalid bridge in MEDIA_XIAOMI_PRESET_ONVIF")
			continue
		}
		devices.bridges[did] = bridge
	}
	return devices
}

func (d *xiaomiPresetDevices) acquire(did string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.active[did] || len(d.active) >= 8 {
		return false
	}
	d.active[did] = true
	return true
}

func (d *xiaomiPresetDevices) release(did string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.active, did)
}

func (s *Server) handleXiaomiPresets(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	respond := func(reason string) {
		_ = json.NewEncoder(w).Encode(miaccount.NewPresetManagement("", reason))
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		StreamID   string `json:"stream_id"`
		SourceHash string `json:"source_hash"`
		miaccount.PresetAction
		Patrol *recorder.PatrolCommand `json:"patrol,omitempty"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.Decode(&struct{}{}) != io.EOF ||
		!mediapath.ValidStreamID(body.StreamID) || !body.PresetAction.Valid() || len(body.SourceHash) != sha256.Size*2 {
		respond("invalid_request")
		return
	}
	if s.rtc == nil {
		respond("media_unavailable")
		return
	}
	spec, ok := s.rtc.RegisteredStream(body.StreamID)
	if !ok {
		respond("stream_not_registered")
		return
	}
	source := spec.RequestedSource
	hash := sha256.Sum256([]byte(source))
	if spec.MockMode || body.SourceHash != hex.EncodeToString(hash[:]) {
		respond("configuration_changed")
		return
	}
	did, ok := miaccount.PresetDevice(source)
	if !ok {
		respond("invalid_source")
		return
	}
	if body.Patrol != nil && (body.Command != "goto" || s.rec == nil || len(body.Binding) != sha256.Size*2) {
		respond("invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 24*time.Second)
	defer cancel()
	device := ptzcontrol.Device(source, body.StreamID)
	var manualEpoch int64
	if body.Patrol == nil && s.rec != nil {
		switch body.Command {
		case "goto", "up", "down", "left", "right", "stop", "save", "remove":
			var err error
			manualEpoch, err = s.rec.TakeOverPatrol(ctx, device)
			if err != nil {
				respond("control_lost")
				return
			}
			defer s.rec.ReleaseManualPatrol(ctx, device, manualEpoch)
		}
	}
	unlock, err := ptzcontrol.Lock(ctx, device)
	if err != nil {
		respond("device_busy")
		return
	}
	defer unlock()
	if !s.xiaomiPresets.acquire(did) {
		respond("device_busy")
		return
	}
	defer s.xiaomiPresets.release(did)
	rejected := false
	stillBound := func() bool {
		current, exists := s.rtc.RegisteredStream(body.StreamID)
		return exists && !current.MockMode && current.RequestedSource == source
	}
	beforeSend := func() bool {
		if !stillBound() {
			return false
		}
		if body.Patrol != nil {
			rejected = !s.rec.PatrolCommandAllowed(ctx, device, body.StreamID, *body.Patrol, false)
			return !rejected
		}
		if manualEpoch != 0 {
			rejected = !s.rec.ManualPatrolAllowed(ctx, device, manualEpoch)
		}
		return !rejected
	}

	var result miaccount.PresetManagement
	if bridge := s.xiaomiPresets.bridges[did]; bridge != nil {
		result = manageBridgePresets(ctx, bridge, source, body.PresetAction, beforeSend)
	} else {
		result = s.mi.ManagePresets(ctx, source, body.PresetAction, beforeSend)
	}
	if rejected {
		respond("control_lost")
		return
	}
	if body.Command == "list" && !stillBound() {
		respond("configuration_changed")
		return
	}
	_ = json.NewEncoder(w).Encode(result)
}

func manageBridgePresets(ctx context.Context, bridge *onvif.PresetBridge, source string, action miaccount.PresetAction, stillBound func() bool) miaccount.PresetManagement {
	const provider = "onvif"
	fail := func(reason string) miaccount.PresetManagement { return miaccount.NewPresetManagement(provider, reason) }
	profile, err := bridge.Profile(ctx)
	if err != nil {
		return fail("bridge_unavailable")
	}
	presets, err := bridge.List(ctx, profile)
	if err != nil {
		return fail("bridge_unavailable")
	}
	slices.SortFunc(presets, func(a, b onvif.Preset) int { return strings.Compare(a.Token, b.Token) })
	result := miaccount.NewPresetManagement(provider, "ready")
	for _, p := range presets {
		if p.Token == "" || len(p.Token) > 256 || !utf8.ValidString(p.Token) || strings.IndexFunc(p.Token, unicode.IsControl) >= 0 ||
			(len(result.Presets) > 0 && result.Presets[len(result.Presets)-1].Token == p.Token) {
			return fail("invalid_response")
		}
		name := strings.TrimSpace(p.Name)
		if name == "" || len(name) > 512 || !utf8.ValidString(name) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			name = "位置 " + p.Token
		}
		result.Presets = append(result.Presets, miaccount.PresetProbeItem{Token: p.Token, Name: name})
	}
	snapshot, _ := json.Marshal(struct {
		Profile string
		Presets []miaccount.PresetProbeItem
	}{profile, result.Presets})
	result.Revision = miaccount.PresetRevision(source, provider, snapshot)
	result.Binding = miaccount.PresetRevision(source, provider, []byte(bridge.Identity(profile)))
	result.CanGoto, result.CanSave, result.CanRemove, result.CanMove = true, true, true, true
	if action.Command == "list" {
		return result
	}
	if action.Revision != result.Revision || action.Binding != "" && action.Binding != result.Binding {
		return fail("configuration_changed")
	}
	switch action.Command {
	case "goto", "remove":
		if !slices.ContainsFunc(result.Presets, func(p miaccount.PresetProbeItem) bool { return p.Token == action.Token }) {
			return fail("position_missing")
		}
		fallthrough
	case "save":
		if !stillBound() {
			return fail("configuration_changed")
		}
		err = bridge.Apply(ctx, profile, action.Command, action.Token, action.Name)
	case "up", "down", "left", "right", "stop":
		if !stillBound() {
			return fail("configuration_changed")
		}
		err = bridge.Move(ctx, profile, action.Command)
	default:
		return fail("operation_unavailable")
	}
	if err != nil {
		return fail("action_unconfirmed")
	}
	return fail("accepted")
}
