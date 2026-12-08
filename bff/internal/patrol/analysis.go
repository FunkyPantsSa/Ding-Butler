package patrol

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/google/uuid"
)

func (s *Service) analysisLoop(ctx context.Context, model bool) {
	job := "compare"
	if model {
		job = "review"
	}
	s.loop(ctx, job, time.Second, func(ctx context.Context) error {
		worker := uuid.NewString()
		task, err := s.Store.ClaimPatrolAnalysis(ctx, worker, model)
		if err != nil {
			return err
		}
		advance := false
		if model {
			s.review(ctx, &task)
		} else {
			advance = s.compare(ctx, &task)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return s.Store.CompletePatrolAnalysis(ctx, task, worker, advance, model)
	})
}

func (s *Service) compare(ctx context.Context, task *store.PatrolTask) bool {
	r, p := task.Run, &task.Point
	position := r.Position(p.Ordinal)
	reference, err := s.Store.PatrolReference(ctx, r.StreamID, position.Version)
	if err != nil {
		p.Vision, p.Reason = "unclear", "reference_unavailable"
		if errors.Is(err, sql.ErrNoRows) {
			p.Vision, p.Reason = "awaiting_confirmation", "position_unconfirmed"
		}
		return false
	}
	baseline, baselineAt := reference.Latest, reference.CapturedAt
	if r.Plan.FixedReference() {
		baseline, baselineAt = reference.View, reference.ViewCapturedAt
	}
	if baseline == "" {
		p.Vision, p.Reason = "reference", ""
		if position.Question != "" {
			p.ModelState, p.Model = "skipped", store.PatrolModel{State: "skipped", Reason: "no_reference"}
		}
		return true
	}
	if baselineAt >= p.Frame.CapturedAt {
		p.Vision, p.Reason = "unclear", "reference_newer"
		return false
	}
	p.PreviousRef, p.PreviousAt = baseline, baselineAt
	before, after, reason := s.evidence(ctx, r.StreamID, *p)
	if reason != "" {
		p.Vision, p.Reason = "unclear", reason
		return false
	}
	comparison, err := s.IO.compare(ctx, compareRequest{Mode: "compare", Before: before, After: after, Region: position.Region})
	if err != nil {
		p.Vision, p.Reason = "unclear", "analyzer_unavailable"
		return false
	}
	p.Comparison = comparison
	p.Vision, p.Reason = comparison.Status, comparison.Reason
	switch p.Vision {
	case "changed", "unchanged":
		if position.Question != "" {
			if p.Vision == "changed" && len(comparison.Boxes) > 0 {
				p.ModelState, p.ModelQueuedAt = "pending", time.Now().UnixMilli()
			} else {
				p.ModelState, p.Model = "skipped", store.PatrolModel{State: "skipped", Reason: "no_change"}
			}
		}
		return true
	default:
		p.Vision = "unclear"
		if position.Question != "" {
			p.ModelState, p.Model = "skipped", store.PatrolModel{State: "skipped", Reason: nonempty(p.Reason, "incomparable")}
		}
		return !r.Plan.FixedReference() && comparison.Reason == "infrared_switch"
	}
}

func (s *Service) review(ctx context.Context, task *store.PatrolTask) {
	r, p := task.Run, &task.Point
	started := time.Now()
	before, after, reason := s.evidence(ctx, r.StreamID, *p)
	result := store.PatrolModel{State: "failed", Reason: reason}
	if reason == "" {
		var err error
		result, err = s.IO.review(ctx, before, after, p.Comparison, r.Position(p.Ordinal).Question)
		switch {
		case errors.Is(err, requestError{Status: http.StatusTooManyRequests}):
			result = store.PatrolModel{State: "skipped", Reason: "model_queue_full"}
		case err != nil:
			result = store.PatrolModel{State: "failed", Reason: "model_unavailable"}
		case result.State == "done" && result.Answer != "yes" && result.Answer != "no" && result.Answer != "unclear":
			result = store.PatrolModel{State: "failed", Reason: "model_invalid_output"}
		case result.State != "done" && result.State != "failed" && result.State != "skipped":
			result = store.PatrolModel{State: "failed", Reason: "model_invalid_output"}
		}
	}
	result.QueueMS = max(0, started.UnixMilli()-p.ModelQueuedAt)
	p.ModelState, p.Model = result.State, result
}

func (s *Service) evidence(ctx context.Context, streamID string, p store.PatrolPoint) ([]byte, []byte, string) {
	before, err := s.IO.image(ctx, streamID, p.PreviousRef)
	if err != nil {
		return nil, nil, "reference_unavailable"
	}
	after, err := s.IO.image(ctx, streamID, p.ImageRef)
	if err != nil {
		return nil, nil, "image_unavailable"
	}
	return before, after, ""
}
