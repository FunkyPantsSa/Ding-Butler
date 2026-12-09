package events

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/redis/go-redis/v9"
)

func (c *Consumer) handleAnalysisFrame(ctx context.Context, raw string) error {
	var frame rules.AnalysisFrame
	if err := json.Unmarshal([]byte(raw), &frame); err != nil {
		return permanentDetectionError{err}
	}
	now := time.Now()
	if frame.Version != 1 || frame.StreamID == "" || frame.SessionID == "" || frame.FrameID <= 0 ||
		frame.WallTimeMS <= 0 || frame.WallTimeMS > now.Add(time.Minute).UnixMilli() ||
		frame.PTS.Timebase != "1/1000" || frame.CalibrationVersion < 0 || frame.SourceEpoch < 0 ||
		frame.Targets == nil || len(frame.Targets) > 1000 || len(raw) > 512*1024 {
		return permanentDetectionError{errors.New("invalid analysis frame")}
	}
	if frame.WallTimeMS < now.Add(-24*time.Hour).UnixMilli() {
		return nil
	}
	for _, capability := range []string{"PERSON", "PET"} {
		switch frame.Capabilities[capability] {
		case "complete", "not_run", "failed", "synthetic":
		default:
			return permanentDetectionError{errors.New("invalid frame capability state")}
		}
	}
	seen := map[[2]string]bool{}
	for _, target := range frame.Targets {
		if (target.Capability != "PERSON" && target.Capability != "PET") ||
			frame.Capabilities[target.Capability] != "complete" || !store.ValidConfidenceThreshold(target.Confidence) {
			return permanentDetectionError{errors.New("invalid analysis frame target")}
		}
		key := [2]string{target.Capability, target.TrackID}
		if target.TrackID != "" && seen[key] {
			return permanentDetectionError{errors.New("duplicate analysis frame track")}
		}
		seen[key] = true
	}
	stream, err := c.st.GetStream(ctx, frame.StreamID)
	if errors.Is(err, sql.ErrNoRows) {
		return permanentDetectionError{err}
	}
	if err != nil {
		return err
	}
	if c.rdb != nil {
		active, err := c.rdb.Get(ctx, "stream:session:"+frame.StreamID).Result()
		if err != nil && err != redis.Nil {
			return err
		}
		if active != "" && frame.SessionID != active {
			return nil
		}
	}
	current := rules.FrameInput{AnalysisFrame: frame, ReceivedAtMS: now.UnixMilli(), Mode: stream.Mode, Muted: map[string]bool{}, Interrupted: map[string]bool{}}
	current.Confidence, err = c.st.ConfidenceThresholdWithError(ctx)
	if err != nil {
		return err
	}
	for _, capability := range []string{"PERSON", "PET"} {
		eligible, mute, err := c.detectionEligible(ctx, rawDetectionPayload{
			StreamID: frame.StreamID, SessionID: frame.SessionID, Type: capability, WallTimeMS: frame.WallTimeMS,
		}, stream)
		if err != nil {
			return err
		}
		if !eligible {
			current.Interrupted[capability] = true
		}
		if mute {
			current.Muted[capability] = true
		}
	}
	cal, err := c.st.GetLatestCalibration(ctx, frame.StreamID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if cal != nil && frame.CalibrationVersion < cal.Version {
		return nil // A queued frame cannot move a rule back to an older view.
	}
	stale, err := c.calibrationViewBlocked(ctx, frame.StreamID, frame.WallTimeMS, cal != nil)
	if err != nil {
		return err
	}
	current.StaleView = stale || cal != nil && frame.CalibrationVersion != cal.Version
	encoded, err := json.Marshal(current)
	if err != nil {
		return err
	}
	canonical, err := c.st.SaveRuleAnalysisFrame(ctx, store.RuleAnalysisFrame{
		StreamID: frame.StreamID, SessionID: frame.SessionID, FrameID: frame.FrameID,
		TimeMS: frame.WallTimeMS, JSON: string(encoded),
	})
	if err != nil {
		return err
	}
	var input rules.FrameInput
	if err := json.Unmarshal([]byte(canonical), &input); err != nil {
		return fmt.Errorf("read accepted analysis frame: %w", err)
	}
	input.ReceivedAtMS = current.ReceivedAtMS
	input.StaleView = input.StaleView || current.StaleView
	input.Confidence = max(input.Confidence, current.Confidence)
	for _, cap := range []string{"PERSON", "PET"} {
		if current.Muted[cap] {
			if input.Muted == nil {
				input.Muted = make(map[string]bool)
			}
			input.Muted[cap] = true
		}
		if current.Interrupted[cap] {
			if input.Interrupted == nil {
				input.Interrupted = make(map[string]bool)
			}
			input.Interrupted[cap] = true
		}
	}
	if cal != nil && cal.Version == input.CalibrationVersion {
		input.Calibration = cal
	}
	return c.customRules.EvaluateFrame(ctx, input)
}

func (c *Consumer) calibrationViewBlocked(ctx context.Context, streamID string, at int64, hasCalibration bool) (bool, error) {
	pending, err := c.st.CalibrationPending(ctx, streamID)
	if err != nil {
		return false, err
	}
	patrolAway, err := c.st.PatrolViewBlocked(ctx, streamID, at)
	if err != nil {
		return false, err
	}
	if pending || patrolAway {
		return true, nil
	}
	if c.rdb != nil && hasCalibration {
		value, err := c.rdb.Get(ctx, "stream:calibration:stale:"+streamID).Result()
		return value == "1" || err != nil && err != redis.Nil, nil
	}
	return false, nil
}
