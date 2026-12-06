package events

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const clipArchiveTimeout = 90 * time.Second
const recordedSnapshotTimeout = 15 * time.Second

// RunClipArchiver is independent of detection ingestion and notification
// delivery. SQLite leases retain unfinished jobs across service restarts.
func (c *Consumer) RunClipArchiver(ctx context.Context) {
	if c.mediaClient == nil {
		return
	}
	var workers sync.WaitGroup
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			var claimFailedAt time.Time
			for ctx.Err() == nil {
				now := time.Now()
				job, err := c.st.ClaimClipJob(ctx, now.UnixMilli(), now.Add(clipArchiveTimeout+recordedSnapshotTimeout+10*time.Second).UnixMilli())
				if err != nil && ctx.Err() == nil && claimFailedAt.IsZero() {
					claimFailedAt = time.Now()
					log.Printf("[events] claim clip archive failed reason=%q", store.ConnectionFailureReason(err))
				} else if err == nil && !claimFailedAt.IsZero() {
					log.Printf("[events] claim clip archive recovered outage_ms=%d", time.Since(claimFailedAt).Milliseconds())
					claimFailedAt = time.Time{}
				}
				if err == nil && job != nil {
					c.archiveClip(ctx, job)
					continue
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(30 * time.Second):
				}
			}
		}()
	}
	workers.Wait()
}

func (c *Consumer) archiveClip(ctx context.Context, job *store.ClipJob) {
	started := time.Now()
	log.Printf("[events] clip archive started event_id=%q stream_id=%q attempt=%d", job.BusinessEventID, job.StreamID, job.Attempts)
	var archiveErr error
	var clip *mediav1.ClipAck
	stage := "export"
	if job.Attempts > 5 {
		archiveErr = fmt.Errorf("archive interrupted on final attempt")
	} else {
		exportCtx, cancel := context.WithTimeout(ctx, clipArchiveTimeout)
		// Detector PTS can be relative to a session. Recordings are indexed by
		// wall clock, so using occurred_at is required for the correct window.
		clip, archiveErr = c.mediaClient.ExportClip(exportCtx, &mediav1.ExportClipRequest{
			StreamId: job.StreamID, StartPts: job.OccurredAt, EndPts: job.OccurredAt,
			PreMs: 25000, PostMs: 25000,
		})
		cancel()
	}
	c.recoverRecordedSnapshot(ctx, job)
	if archiveErr == nil {
		if clip.GetPath() == "" {
			archiveErr = fmt.Errorf("media returned an empty clip")
		} else {
			stage = "attach_reference"
			attached, err := c.st.CompleteClipJob(ctx, job, store.MediaRef{
				RefID: "ref_clip_" + job.BusinessEventID, Path: clip.Path,
				StartPTS: job.OccurredAt - 25000, EndPTS: job.OccurredAt + 25000,
				StartWallMS: clip.StartWallMs, EndWallMS: clip.EndWallMs,
				CreatedAt: time.Now().UnixMilli(),
			})
			archiveErr = err
			if err == nil {
				if attached {
					c.broadcastArchivedEvent(ctx, job.BusinessEventID)
				}
				log.Printf("[events] clip archive completed event_id=%q stream_id=%q attempt=%d attached=%t elapsed_ms=%d", job.BusinessEventID, job.StreamID, job.Attempts, attached, time.Since(started).Milliseconds())
				return
			}
		}
	}
	if ctx.Err() != nil {
		log.Printf("[events] clip archive interrupted event_id=%q stream_id=%q attempt=%d elapsed_ms=%d", job.BusinessEventID, job.StreamID, job.Attempts, time.Since(started).Milliseconds())
		return // The persistent lease makes shutdown safe to retry after restart.
	}
	if status.Code(archiveErr) == codes.FailedPrecondition {
		if err := c.st.FailClipJob(ctx, job, archiveErr.Error()); err != nil {
			log.Printf("[events] mark clip failed event_id=%q stream_id=%q error_type=%T", job.BusinessEventID, job.StreamID, err)
			return
		}
		log.Printf("[events] clip archive failed event_id=%q stream_id=%q stage=%s attempt=%d terminal=true code=%s elapsed_ms=%d", job.BusinessEventID, job.StreamID, stage, job.Attempts, status.Code(archiveErr), time.Since(started).Milliseconds())
		c.broadcastArchivedEvent(ctx, job.BusinessEventID)
		return
	}
	backoff := time.Duration(5*(1<<min(job.Attempts-1, 4))) * time.Second
	if err := c.st.RetryClipJob(ctx, job, time.Now().Add(backoff).UnixMilli(), archiveErr.Error()); err != nil {
		log.Printf("[events] reschedule clip failed event_id=%q stream_id=%q error_type=%T", job.BusinessEventID, job.StreamID, err)
	}
	retryMS := backoff.Milliseconds()
	if job.Attempts >= 5 {
		retryMS = 0
	}
	log.Printf("[events] clip archive failed event_id=%q stream_id=%q stage=%s attempt=%d terminal=%t retry_ms=%d code=%s elapsed_ms=%d", job.BusinessEventID, job.StreamID, stage, job.Attempts, job.Attempts >= 5, retryMS, status.Code(archiveErr), time.Since(started).Milliseconds())
	if job.Attempts >= 5 {
		c.broadcastArchivedEvent(ctx, job.BusinessEventID)
	}
}

func (c *Consumer) recoverRecordedSnapshot(ctx context.Context, job *store.ClipJob) {
	if ctx.Err() != nil {
		return
	}
	refID := "ref_snap_" + job.BusinessEventID
	if _, err := c.st.GetMediaRef(ctx, refID); !errors.Is(err, sql.ErrNoRows) {
		if err != nil && ctx.Err() == nil {
			log.Printf("[events] check snapshot reference failed event_id=%q error_type=%T", job.BusinessEventID, err)
		}
		return
	}
	frameCtx, cancel := context.WithTimeout(ctx, recordedSnapshotTimeout)
	defer cancel()
	snap, err := c.mediaClient.GetSnapshot(frameCtx, &mediav1.GetSnapshotRequest{
		StreamId: job.StreamID, Purpose: mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_EVENT,
		RecordedWallTimeMs: job.OccurredAt,
	})
	if err != nil {
		log.Printf("[events] recorded snapshot unavailable event_id=%q stream_id=%q code=%s", job.BusinessEventID, job.StreamID, status.Code(err))
		return
	}
	if snap.GetPath() == "" || snap.GetWallTimeMs() != job.OccurredAt {
		log.Printf("[events] recorded snapshot unavailable event_id=%q stream_id=%q reason=invalid_response", job.BusinessEventID, job.StreamID)
		return
	}
	attached, err := c.st.InsertEventSnapshotRef(ctx, store.MediaRef{
		RefID: refID, BusinessEventID: job.BusinessEventID, StreamID: job.StreamID,
		Kind: "snapshot", Path: snap.GetPath(), CreatedAt: time.Now().UnixMilli(),
	})
	if err != nil {
		log.Printf("[events] recorded snapshot reference failed event_id=%q error_type=%T", job.BusinessEventID, err)
	}
	if attached {
		c.broadcastArchivedEvent(ctx, job.BusinessEventID)
	}
}

func (c *Consumer) broadcastArchivedEvent(ctx context.Context, id string) {
	// The first snapshot and the clip workers can finish concurrently. Keep
	// reloading and publishing together so a delayed pending read cannot be
	// published after the ready/failed update for the same event.
	c.broadcastMu.Lock()
	defer c.broadcastMu.Unlock()
	if be, err := c.st.GetBusinessEvent(ctx, id); err == nil {
		c.broadcastBusinessEvent(be)
	}
}

func (c *Consumer) broadcastBusinessEvent(be *store.BusinessEvent) {
	if c.sse != nil {
		c.sse.Broadcast(SSEMessage{
			Type: "business_event", ID: be.ID, EventType: be.EventType,
			Severity: be.Severity, StreamID: be.StreamID, OccurredAt: be.OccurredAt,
			SnapshotURL: be.SnapshotURL, ClipURL: be.ClipURL, ClipMIMEType: be.ClipMIMEType,
			ClipStatus: be.ClipStatus, Status: be.Status, Summary: be.Summary,
			ClipStartWallMS: be.ClipStartWallMS, ClipEndWallMS: be.ClipEndWallMS,
			RuleID: be.RuleID, RuleName: be.RuleName, RuleVersion: be.RuleVersion,
			TriggerEvidence: be.TriggerEvidence,
		})
	}
}
