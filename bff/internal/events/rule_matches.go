package events

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
)

// RunRuleMaterializer continues persisted work even when Redis ingestion is down.
func (c *Consumer) RunRuleMaterializer(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var prunedAt time.Time
	for ctx.Err() == nil {
		if time.Since(prunedAt) >= time.Minute {
			if err := c.st.PruneRuleRuntime(ctx, time.Now().UnixMilli()); err != nil && ctx.Err() == nil {
				log.Printf("[events] prune rule runtime failed error_type=%T reason=%q", err, store.ConnectionFailureReason(err))
			}
			prunedAt = time.Now()
		}
		if err := c.ProcessPendingRuleMatches(ctx); err != nil && ctx.Err() == nil {
			log.Printf("[events] materialize rule matches failed error_type=%T reason=%q", err, store.ConnectionFailureReason(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// ProcessPendingRuleMatches materializes the durable SQL handoff. A crash after
// the alert/outbox commit is safe: materialization uses deterministic identities
// and the existing unique dedup constraint before marking the match complete.
func (c *Consumer) ProcessPendingRuleMatches(ctx context.Context) error {
	if c.st == nil {
		return nil
	}
	matches, err := c.st.ListPendingRuleMatches(ctx, 100)
	if err != nil {
		return err
	}
	for _, match := range matches {
		var candidate rules.Candidate
		if err := json.Unmarshal([]byte(match.CandidateJSON), &candidate); err != nil {
			return fmt.Errorf("decode persisted rule match: %w", err)
		}
		if err := c.MaterializeBusinessEvent(ctx, match.StreamID, &candidate, match.DetectionEventID, match.PTS, match.OccurredAt); err != nil {
			return err
		}
		if err := c.st.MarkRuleMatchDone(ctx, match.ID); err != nil {
			return err
		}
	}
	return nil
}
