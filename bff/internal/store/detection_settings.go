package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
)

const DefaultConfidenceThreshold = 0.5

// ValidConfidenceThreshold accepts normalized, finite confidence values.
func ValidConfidenceThreshold(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 && value <= 1
}

// ConfidenceThreshold also covers settings written before this option existed.
func (s *Store) ConfidenceThreshold(ctx context.Context) float64 {
	threshold, _ := s.ConfidenceThresholdWithError(ctx)
	return threshold
}

func (s *Store) ConfidenceThresholdWithError(ctx context.Context) (float64, error) {
	raw, err := s.GetSetting(ctx, "notifications")
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultConfidenceThreshold, nil
	}
	if err != nil {
		return DefaultConfidenceThreshold, err
	}
	var cfg struct {
		ConfidenceThreshold *float64 `json:"confidence_threshold"`
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil || cfg.ConfidenceThreshold == nil || !ValidConfidenceThreshold(*cfg.ConfidenceThreshold) {
		return DefaultConfidenceThreshold, nil
	}
	return *cfg.ConfidenceThreshold, nil
}
