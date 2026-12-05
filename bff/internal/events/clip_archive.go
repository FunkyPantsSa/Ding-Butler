package events

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/store"
)

const clipArchiveTimeout = 90 * time.Second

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
			for ctx.Err() == nil {
				now := time.Now()
				job, err := c.st.ClaimClipJob(ctx, now.UnixMilli(), now.Add(clipArchiveTimeout+10*time.Second).UnixMilli())
				if err != nil {
					log.Printf("[events] claim clip archive: %v", err)
				}
				if err == nil && job != nil {
					c.archiveClip(ctx, job)
					continue
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
			}
		}()
	}
	workers.Wait()
}

func (c *Consumer) archiveClip(ctx context.Context, job *store.ClipJob) {
	var archiveErr error
	if job.Attempts > 5 {
		archiveErr = fmt.Errorf("archive interrupted on final attempt")
	} else {
		exportCtx, cancel := context.WithTimeout(ctx, clipArchiveTimeout)
		// Detector PTS can be relative to a session. Recordings are indexed by
		// wall clock, so using occurred_at is required for the correct window.
		clip, err := c.mediaClient.ExportClip(exportCtx, &mediav1.ExportClipRequest{
			StreamId: job.StreamID, StartPts: job.OccurredAt, EndPts: job.OccurredAt,
			PreMs: 25000, PostMs: 25000,
		})
		cancel()
		archiveErr = err
		if err == nil {
			if clip == nil || clip.Path == "" {
				archiveErr = fmt.Errorf("media returned an empty clip")
			} else {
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
					return
				}
			}
		}
	}
	if ctx.Err() != nil {
		return // The persistent lease makes shutdown safe to retry after restart.
	}
	backoff := time.Duration(5*(1<<min(job.Attempts-1, 4))) * time.Second
	if err := c.st.RetryClipJob(ctx, job, time.Now().Add(backoff).UnixMilli(), archiveErr.Error()); err != nil {
		log.Printf("[events] reschedule clip %s: %v", job.BusinessEventID, err)
	}
	log.Printf("[events] clip %s attempt %d: %v", job.BusinessEventID, job.Attempts, archiveErr)
	if job.Attempts >= 5 {
		c.broadcastArchivedEvent(ctx, job.BusinessEventID)
	}
}

func (c *Consumer) broadcastArchivedEvent(ctx context.Context, id string) {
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
		})
	}
}
