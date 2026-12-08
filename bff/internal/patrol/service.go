package patrol

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/google/uuid"
)

type CalibrationManager interface {
	IsCalibrationStale(context.Context, string) bool
	IsAnalysisOff(context.Context, string) bool
	InvalidateCalibrationAfterPTZ(context.Context, string)
	RestorePatrolCalibration(context.Context, string, int) (bool, error)
}

type Service struct {
	Store       *store.Store
	IO          Transport
	Calibration CalibrationManager
}

func (s *Service) Schedule(ctx context.Context) {
	s.loop(ctx, "schedule", time.Second, func(ctx context.Context) error {
		now := time.Now().UnixMilli()
		due, err := s.Store.DuePatrols(ctx, now)
		if err != nil {
			return err
		}
		for _, id := range due {
			if _, err := s.Store.QueuePatrol(ctx, id, "", now); err != nil && !errors.Is(err, sql.ErrNoRows) {
				log.Printf("[patrol] schedule failed stream_id=%q reason=%T", id, err)
			}
		}
		return nil
	})
}

func (s *Service) Capture(ctx context.Context) {
	s.loop(ctx, "capture", time.Second, func(ctx context.Context) error {
		run, err := s.Store.ClaimPatrol(ctx, uuid.NewString(), time.Now().UnixMilli())
		if err != nil {
			return err
		}
		return s.execute(ctx, run)
	})
}

func (s *Service) Compare(ctx context.Context) {
	s.analysisLoop(ctx, false)
}

func (s *Service) Review(ctx context.Context) {
	s.analysisLoop(ctx, true)
}

func (s *Service) loop(ctx context.Context, job string, interval time.Duration, work func(context.Context) error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		err := work(ctx)
		if err != nil && !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
			log.Printf("[patrol] worker=%s reason=%T", job, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func sleep(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (s *Service) camera(ctx context.Context, r store.PatrolRun) (store.Stream, bool) {
	camera, err := s.Store.GetStream(ctx, r.StreamID)
	if err != nil || !camera.Enabled {
		return store.Stream{}, false
	}
	device, binding := store.PatrolBinding(camera.InternalRTSPURL)
	return *camera, device == r.Plan.DeviceKey && binding == r.Plan.SourceHash
}

func (s *Service) ownership(ctx context.Context, r store.PatrolRun) (owned, stop bool, err error) {
	return s.Store.PatrolOwnership(ctx, r, time.Now().UnixMilli())
}

func (s *Service) execute(ctx context.Context, run store.PatrolRun) error {
	if run.Phase != "queued" {
		// A write may have committed in media immediately before BFF exited.
		// Recover it by task ID and proceed straight to return verification.
		for ordinal := range run.Plan.Points {
			point, err := s.Store.PatrolCapture(ctx, run, ordinal)
			if err == nil {
				if err := s.Store.SavePatrolCapture(ctx, run, point); err != nil {
					return err
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		return s.returnHome(ctx, run, "interrupted", true)
	}
	owned, stop, err := s.ownership(ctx, run)
	if err != nil {
		return err
	}
	if !owned {
		return s.Store.FinishPatrol(ctx, run, "not_required", "", "manual_takeover")
	}
	if stop {
		return s.Store.FinishPatrol(ctx, run, "not_required", "", "stopped")
	}
	if _, bound := s.camera(ctx, run); !bound {
		return s.Store.FinishPatrol(ctx, run, "not_required", "", "binding_changed")
	}
	// Preflight the watch position before making the first move.
	if _, _, reason := s.preset(ctx, run, -1); reason != "" {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return s.Store.FinishPatrol(ctx, run, "not_required", "", reason)
	}
	windows, err := s.departureWindows(ctx, run)
	if err != nil {
		return err
	}
	departed := false
	reason := ""
	for ordinal := range run.Plan.Points {
		owned, stop, err := s.ownership(ctx, run)
		if err != nil {
			return err
		}
		if !owned || stop {
			reason = "stopped"
			if !owned {
				reason = "manual_takeover"
			}
			break
		}
		camera, presets, failure := s.preset(ctx, run, ordinal)
		if failure != "" {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := s.Store.SavePatrolCapture(ctx, run, failed(ordinal, failure)); err != nil {
				return err
			}
			continue
		}
		if err := s.Store.PatrolStep(ctx, run, "capturing", ordinal, windows); err != nil {
			if !errors.Is(err, store.ErrPatrolConflict) {
				return err
			}
			reason = "stopped"
			break
		}
		if !departed {
			s.invalidate(ctx, windows)
			departed, windows = true, nil
		}
		point := s.visit(ctx, run, ordinal, camera, presets, false)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.Store.SavePatrolCapture(ctx, run, point); err != nil {
			return err
		}
	}
	if !departed {
		return s.Store.FinishPatrol(ctx, run, "not_required", "", reason)
	}
	return s.returnHome(ctx, run, reason, false)
}

func (s *Service) departureWindows(ctx context.Context, r store.PatrolRun) ([]store.PatrolWindow, error) {
	cameras, err := s.Store.ListStreams(ctx)
	if err != nil {
		return nil, err
	}
	var windows []store.PatrolWindow
	for _, camera := range cameras {
		key, _ := store.PatrolBinding(camera.InternalRTSPURL)
		if !camera.Enabled || key != r.Plan.DeviceKey {
			continue
		}
		prior, err := s.Store.OriginalPatrolWindow(ctx, camera.ID, key)
		if err == nil {
			windows = append(windows, prior)
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		window := store.PatrolWindow{StreamID: camera.ID}
		cal, err := s.Store.GetLatestCalibration(ctx, camera.ID)
		if err == nil {
			window.Version = cal.Version
			window.Eligible = cal.SnapshotRef != "" && s.Calibration != nil &&
				!s.Calibration.IsCalibrationStale(ctx, camera.ID) && !s.Calibration.IsAnalysisOff(ctx, camera.ID)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		windows = append(windows, window)
	}
	return windows, nil
}

func (s *Service) invalidate(ctx context.Context, windows []store.PatrolWindow) {
	if s.Calibration == nil {
		return
	}
	for _, w := range windows {
		if w.Version > 0 && ctx.Err() == nil {
			s.Calibration.InvalidateCalibrationAfterPTZ(ctx, w.StreamID)
		}
	}
}

func (s *Service) preset(ctx context.Context, run store.PatrolRun, ordinal int) (store.Stream, Presets, string) {
	camera, bound := s.camera(ctx, run)
	if !bound {
		return camera, Presets{}, "binding_changed"
	}
	list, err := s.IO.Presets(ctx, camera, PresetAction{Command: "list"}, nil)
	if err != nil {
		return camera, list, "preset_unavailable"
	}
	if list.Reason != "ready" || !list.CanGoto {
		return camera, list, "preset_unavailable"
	}
	position := run.Position(ordinal)
	if list.Provider != position.Provider || list.Binding == "" || list.Binding != run.Plan.ProviderBinding {
		return camera, list, "binding_changed"
	}
	if _, exists := list.Positions[position.Token]; !exists {
		return camera, list, "preset_missing"
	}
	return camera, list, ""
}

func failed(ordinal int, reason string) store.PatrolPoint {
	return store.PatrolPoint{Ordinal: ordinal, Capture: "failed", Vision: "skipped", ModelState: "off", Reason: reason}
}

func (s *Service) visit(ctx context.Context, run store.PatrolRun, ordinal int, camera store.Stream, list Presets, observeOnly bool) store.PatrolPoint {
	position := run.Position(ordinal)
	reference, err := s.Store.PatrolReference(ctx, run.StreamID, position.Version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return failed(ordinal, "reference_unavailable")
	}
	if observeOnly && reference.View == "" {
		return failed(ordinal, "position_unconfirmed")
	}
	if err := s.Store.RenewPatrol(ctx, run); err != nil {
		return failed(ordinal, "control_lost")
	}
	boundary := time.Now().UnixMilli()
	if !observeOnly {
		response, err := s.IO.Presets(ctx, camera, PresetAction{
			Command: "goto", Token: position.Token, Revision: list.Revision, Binding: list.Binding,
		}, &Fence{run.ID, run.Epoch, ordinal})
		if err != nil {
			return failed(ordinal, "movement_unconfirmed")
		}
		if response.Reason != "accepted" && response.Reason != "action_unconfirmed" {
			if response.Reason == "position_missing" {
				return failed(ordinal, "preset_missing")
			}
			if response.Reason == "configuration_changed" {
				return failed(ordinal, "binding_changed")
			}
			return failed(ordinal, response.Reason)
		}
		if response.Reason == "action_unconfirmed" && reference.View == "" {
			return failed(ordinal, "movement_unconfirmed")
		}
	}
	if !sleep(ctx, time.Duration(run.Plan.Settle)*time.Second) {
		return failed(ordinal, "interrupted")
	}
	frames, failure := s.stableFrames(ctx, run, ordinal, boundary)
	if failure != "" {
		return failed(ordinal, failure)
	}
	frame := frames[2]
	p := store.PatrolPoint{Ordinal: ordinal, Capture: "captured", Vision: "pending", ModelState: "off", Frame: frame}
	p.Frame.JPEG = nil
	switch {
	case reference.View == "":
		p.Vision, p.Reason = "awaiting_confirmation", "position_unconfirmed"
	default:
		image, err := s.IO.image(ctx, run.StreamID, reference.View)
		if err != nil {
			return failed(ordinal, "reference_unavailable")
		}
		mode := "view"
		if ordinal >= 0 {
			mode = "point_view"
		}
		view, err := s.IO.compare(ctx, compareRequest{Mode: mode, Before: image, After: frame.JPEG})
		if err != nil {
			return failed(ordinal, "analyzer_unavailable")
		}
		if view.Status != "verified" && reference.Alternate != "" {
			if alternate, err := s.IO.image(ctx, run.StreamID, reference.Alternate); err == nil {
				match, err := s.IO.compare(ctx, compareRequest{Mode: mode, Before: alternate, After: frame.JPEG})
				if err != nil {
					return failed(ordinal, "analyzer_unavailable")
				}
				if match.Status == "verified" {
					view = match
				}
			}
		}
		if view.Status != "verified" {
			if observeOnly {
				return failed(ordinal, "position_unconfirmed")
			}
			// Keep stable evidence for investigation without queuing a
			// comparison or changing the last confirmed reference.
			p.Vision, p.Reason, p.Comparison = "unclear", "position_unconfirmed", view
			p.PreviousRef, p.PreviousAt = reference.View, reference.ViewCapturedAt
		} else if ordinal == -1 {
			p.Vision = "verified"
		}
	}
	if observeOnly {
		if saved, err := s.Store.PatrolCapture(ctx, run, ordinal); err == nil && saved.Vision == "verified" {
			return saved
		}
	}
	if err := s.Store.RenewPatrol(ctx, run); err != nil {
		return failed(ordinal, "control_lost")
	}
	if err := s.IO.save(ctx, run, p, frame); err != nil {
		// The response can fail after the media service commits.
		if saved, readErr := s.Store.PatrolCapture(ctx, run, ordinal); readErr == nil {
			return saved
		}
		return failed(ordinal, "archive_unavailable")
	}
	p.ImageRef = store.PatrolFrameRef(run.ID, ordinal)
	return p
}

func (s *Service) stableFrames(ctx context.Context, run store.PatrolRun, ordinal int, boundary int64) ([]store.PatrolFrame, string) {
	reason := "frame_timeout"
	retryDelays := [...]time.Duration{500 * time.Millisecond, 1500 * time.Millisecond}
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return nil, "interrupted"
		}
		if err := s.Store.RenewPatrol(ctx, run); err != nil {
			return nil, "control_lost"
		}
		frames, err := s.IO.frames(ctx, run, ordinal)
		switch {
		case errors.Is(err, requestError{Status: http.StatusConflict}):
			return nil, "control_lost"
		case err != nil || !fresh(frames, boundary):
			// Never mix samples across decoder sessions. Start a new window
			// after a dropped relay connection or incomplete sample.
		default:
			stable, err := s.IO.compare(ctx, compareRequest{Mode: "stable", Samples: [][]byte{frames[0].JPEG, frames[1].JPEG, frames[2].JPEG}})
			if err != nil {
				return nil, "analyzer_unavailable"
			}
			if stable.Status == "verified" {
				return frames, ""
			}
			reason = nonempty(stable.Reason, "frame_unstable")
		}
		if attempt == len(retryDelays) {
			return nil, reason
		}
		if !sleep(ctx, retryDelays[attempt]) {
			return nil, "interrupted"
		}
	}
}

func nonempty(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func fresh(frames []store.PatrolFrame, boundary int64) bool {
	if len(frames) != 3 {
		return false
	}
	var priorSequence, priorAt int64
	for _, frame := range frames {
		if frame.Session == "" || frame.Session != frames[0].Session || frame.Source != "relay_ffmpeg" || frame.TimeSource != "decoder_receive" ||
			frame.Sequence <= priorSequence || frame.CapturedAt <= boundary || frame.CapturedAt <= priorAt || len(frame.JPEG) == 0 {
			return false
		}
		priorSequence, priorAt = frame.Sequence, frame.CapturedAt
	}
	return frames[2].CapturedAt-frames[0].CapturedAt >= 650
}

func (s *Service) returnHome(ctx context.Context, r store.PatrolRun, reason string, recovering bool) error {
	owned, stop, err := s.ownership(ctx, r)
	if err != nil {
		return err
	}
	if !owned {
		return s.Store.FinishPatrol(ctx, r, "manual_override", "view_stale", "manual_takeover")
	}
	if stop && reason == "" {
		reason = "stopped"
	}
	if err := s.Store.PatrolStep(ctx, r, "returning", -1, nil); err != nil {
		return err
	}
	camera, list, failure := s.preset(ctx, r, -1)
	point := failed(-1, failure)
	if failure == "" {
		if recovering {
			point = s.visit(ctx, r, -1, camera, list, true)
		}
		if point.Vision != "verified" {
			point = s.visit(ctx, r, -1, camera, list, false)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	owned, _, err = s.ownership(ctx, r)
	if err != nil {
		return err
	}
	if !owned {
		return s.Store.FinishPatrol(ctx, r, "manual_override", "view_stale", "manual_takeover")
	}
	if point.ImageRef == "" {
		if saved, err := s.Store.PatrolCapture(ctx, r, -1); err == nil && saved.Vision == point.Vision {
			point = saved
		}
	}
	if err := s.Store.SavePatrolCapture(ctx, r, point); err != nil {
		return err
	}
	switch point.Vision {
	case "verified":
		calibration := s.restore(ctx, r, point)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		owned, _, err := s.ownership(ctx, r)
		if err != nil {
			return err
		}
		if !owned {
			return s.Store.FinishPatrol(ctx, r, "manual_override", "view_stale", "manual_takeover")
		}
		return s.Store.FinishPatrol(ctx, r, "verified", calibration, reason)
	case "awaiting_confirmation":
		return s.Store.FinishPatrol(ctx, r, "awaiting_confirmation", "view_stale", reason)
	default:
		return s.Store.FinishPatrol(ctx, r, "unconfirmed", "view_stale", nonempty(reason, "return_unconfirmed"))
	}
}

func (s *Service) restore(ctx context.Context, run store.PatrolRun, home store.PatrolPoint) string {
	windows, err := s.Store.PatrolWindows(ctx, run)
	if err != nil {
		return "calibration_pending"
	}
	state := "not_configured"
	for _, window := range windows {
		if window.EndedAt != 0 {
			if window.Version > 0 && state == "not_configured" {
				state = "restored"
			}
			continue
		}
		if window.Version == 0 {
			if err := s.Store.ClosePatrolWindow(ctx, run, window.StreamID, 0); err != nil {
				return "calibration_pending"
			}
			continue
		}
		result := s.restoreStream(ctx, run, window, home)
		if state == "not_configured" || state == "restored" {
			state = result
		}
	}
	return state
}

func (s *Service) restoreStream(ctx context.Context, r store.PatrolRun, w store.PatrolWindow, home store.PatrolPoint) string {
	if s.Calibration == nil || s.Calibration.IsAnalysisOff(ctx, w.StreamID) {
		return "calibration_analysis_off"
	}
	cal, err := s.Store.GetLatestCalibration(ctx, w.StreamID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && cal.Version != w.Version {
		return "calibration_changed"
	}
	if err != nil {
		return "calibration_pending"
	}
	if !w.Eligible || cal.SnapshotRef == "" {
		return "calibration_was_stale"
	}
	base := strings.TrimPrefix(cal.SnapshotRef, "/api/media/")
	before, err := s.IO.image(ctx, w.StreamID, base)
	if err != nil || home.ImageRef == "" {
		return "calibration_pending"
	}
	after, err := s.IO.image(ctx, r.StreamID, home.ImageRef)
	if err != nil {
		return "calibration_pending"
	}
	match, err := s.IO.compare(ctx, compareRequest{Mode: "view", Before: before, After: after})
	if err != nil {
		return "calibration_pending"
	}
	if match.Status != "verified" {
		return "calibration_view_mismatch"
	}
	if s.Store.RenewPatrol(ctx, r) != nil {
		return "calibration_pending"
	}
	pending, err := s.Calibration.RestorePatrolCalibration(ctx, w.StreamID, w.Version)
	if err != nil || pending {
		return "calibration_pending"
	}
	if err := s.Store.ClosePatrolWindow(ctx, r, w.StreamID, w.Version); err != nil {
		return "calibration_pending"
	}
	return "restored"
}
