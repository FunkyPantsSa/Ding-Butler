package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Recreate the queue rows written by releases before timestamp playback.
func seedLegacyClipJobs(t *testing.T, st *store.Store) {
	t.Helper()
	_, err := st.DB().Exec(`CREATE TRIGGER legacy_clip_queue AFTER INSERT ON business_events BEGIN
 INSERT INTO event_clip_jobs(business_event_id,stream_id,occurred_at,next_attempt_at)
 VALUES(NEW.id,NEW.stream_id,NEW.occurred_at,NEW.occurred_at+25000); END`)
	if err != nil {
		t.Fatal(err)
	}
}

func TestClipArchiveLogsFailureContextWithoutUpstreamSecrets(t *testing.T) {
	c, st, _ := setupConsumer(t)
	seedLegacyClipJobs(t, st)
	c.mediaClient = &archiveMediaClient{export: func(context.Context, *mediav1.ExportClipRequest) (*mediav1.ClipAck, error) {
		return nil, status.Error(codes.Unavailable, "https://test-private-user:test-private-password@example.test/clip?token=test-private-token")
	}}
	ctx := context.Background()
	if err := c.MaterializeBusinessEvent(ctx, "cam1", &rules.Candidate{EventType: "cry", Severity: "high", DedupKey: "private_archive_error"}, "det_private_archive", 1234, time.Now().Add(-time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	job, err := st.ClaimClipJob(ctx, now.UnixMilli(), now.Add(100*time.Second).UnixMilli())
	if err != nil || job == nil {
		t.Fatalf("claim job: job=%v err=%v", job, err)
	}
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	c.archiveClip(ctx, job)
	for _, field := range []string{`stream_id="cam1"`, "attempt=1", "code=Unavailable", "retry_ms=", "elapsed_ms="} {
		if !strings.Contains(output.String(), field) {
			t.Errorf("missing %s in log %s", field, output.String())
		}
	}
	for _, secret := range []string{"test-private-user", "test-private-password", "test-private-token", "example.test"} {
		if strings.Contains(output.String(), secret) {
			t.Fatalf("archive log exposed upstream secret: %s", output.String())
		}
	}
}

type archiveMediaClient struct {
	mediav1.MediaServiceClient
	export   func(context.Context, *mediav1.ExportClipRequest) (*mediav1.ClipAck, error)
	snapshot func(context.Context, *mediav1.GetSnapshotRequest) (*mediav1.SnapshotAck, error)
}

func (m *archiveMediaClient) GetSnapshot(ctx context.Context, req *mediav1.GetSnapshotRequest, _ ...grpc.CallOption) (*mediav1.SnapshotAck, error) {
	if m.snapshot != nil {
		return m.snapshot(ctx, req)
	}
	return &mediav1.SnapshotAck{Path: "images/events/cam1/snapshot.jpg"}, nil
}

func (m *archiveMediaClient) ExportClip(ctx context.Context, req *mediav1.ExportClipRequest, _ ...grpc.CallOption) (*mediav1.ClipAck, error) {
	return m.export(ctx, req)
}

func TestQQBoxedSnapshotUsesOriginalEventPicture(t *testing.T) {
	c, st, _ := setupDurableConsumer(t)
	ctx := context.Background()
	if err := st.PutSetting(ctx, "notifications", `{"channels":["qq"],"qq_bot":{"include_snapshot":true,"include_detection_boxes":true}}`); err != nil {
		t.Fatal(err)
	}
	const rawPath = "images/events/cam1/snap_original.jpg"
	c.mediaClient = &archiveMediaClient{snapshot: func(_ context.Context, req *mediav1.GetSnapshotRequest) (*mediav1.SnapshotAck, error) {
		if req.GetIncludeDetectionBoxes() {
			t.Error("QQ delivery should annotate the original event image using the event's stored detection")
		}
		return &mediav1.SnapshotAck{Path: rawPath}, nil
	}}
	now := time.Now().UnixMilli()
	if err := c.MaterializeBusinessEvent(ctx, "cam1", &rules.Candidate{EventType: "fire", Severity: "high", DedupKey: "qq_boxes"}, "det_boxes", now, now); err != nil {
		t.Fatal(err)
	}
	events, err := st.ListBusinessEvents(ctx, "cam1", "fire", 0, 0, 1)
	if err != nil || len(events) != 1 || events[0].SnapshotURL != "/api/media/ref_snap_"+events[0].ID {
		t.Fatalf("timeline did not keep the original snapshot: %+v %v", events, err)
	}
	if events[0].OccurredAt != now || events[0].ClipStatus != "" {
		t.Fatalf("unexpected timestamp or clip job: %+v", events[0])
	}
	ref, err := st.GetMediaRef(ctx, "ref_snap_"+events[0].ID)
	if err != nil || ref.Kind != "snapshot" || ref.Path != rawPath {
		t.Fatalf("original snapshot was not persisted for delivery: %+v %v", ref, err)
	}
}

func TestAlertUsesTriggerDetectionGeometryAndExactFrame(t *testing.T) {
	c, st, _ := setupDurableConsumer(t)
	ctx := context.Background()
	now := time.Now().UnixMilli()
	for _, detection := range []store.DetectionEventRow{
		{EventID: "earlier", StreamID: "cam1", Type: "PET", BBoxJSON: `{"x":0.1,"y":0.2,"w":0.2,"h":0.3}`, WallTimeMS: now - 500},
		{EventID: "trigger", StreamID: "cam1", Type: "PET", BBoxJSON: `{"x":0.6,"y":0.2,"w":0.2,"h":0.3}`, WallTimeMS: now},
	} {
		if err := st.InsertDetectionEvent(ctx, detection); err != nil {
			t.Fatal(err)
		}
	}
	for _, exact := range []bool{true, false} {
		c.mediaClient = &archiveMediaClient{snapshot: func(_ context.Context, request *mediav1.GetSnapshotRequest) (*mediav1.SnapshotAck, error) {
			if request.GetAnalysisEventId() != "trigger" || request.GetPts() != now {
				t.Errorf("wrong snapshot source: %v", request)
			}
			return &mediav1.SnapshotAck{Path: "images/events/cam1/frame.jpg", AnalysisFrame: exact}, nil
		}}
		kind := "test_fallback"
		if exact {
			kind = "test_exact"
		}
		candidate := &rules.Candidate{EventType: kind, Severity: "high", DedupKey: kind,
			Evidence: map[string]any{"detection_event_ids": []string{"earlier", "trigger"}}}
		if err := c.MaterializeBusinessEvent(ctx, "cam1", candidate, "trigger", now, now); err != nil {
			t.Fatal(err)
		}
		alerts, err := st.ListBusinessEvents(ctx, "cam1", kind, 0, 0, 1)
		if err != nil || len(alerts) != 1 {
			t.Fatalf("list alert: %v %v", alerts, err)
		}
		got := alerts[0]
		if exact && (got.BBox == nil || got.BBox.X != 0.6) {
			t.Fatalf("snapshot used earlier observation: %+v", got.BBox)
		}
		if !exact && got.BBox != nil {
			t.Fatalf("unmatched snapshot received a box: %+v", got.BBox)
		}
	}
}

func TestSlowSnapshotCannotRegressArchivedClipOrDuplicateNotifications(t *testing.T) {
	c, st, _ := setupDurableConsumer(t)
	seedLegacyClipJobs(t, st)
	ctx := context.Background()
	snapshotStarted := make(chan struct{})
	finishSnapshot := make(chan struct{})
	c.mediaClient = &archiveMediaClient{
		snapshot: func(ctx context.Context, req *mediav1.GetSnapshotRequest) (*mediav1.SnapshotAck, error) {
			if req.GetRecordedWallTimeMs() > 0 {
				return nil, status.Error(codes.NotFound, "recording unavailable")
			}
			close(snapshotStarted)
			select {
			case <-finishSnapshot:
				return &mediav1.SnapshotAck{Path: "images/events/cam1/snapshot.jpg"}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		export: func(context.Context, *mediav1.ExportClipRequest) (*mediav1.ClipAck, error) {
			return &mediav1.ClipAck{Path: "videos/clips/cam1/clip.mp4"}, nil
		},
	}
	ch := c.sse.Subscribe()
	defer c.sse.Unsubscribe(ch)
	materialized := make(chan error, 1)
	go func() {
		materialized <- c.MaterializeBusinessEvent(ctx, "cam1", &rules.Candidate{EventType: "cry", Severity: "high", DedupKey: "slow_snapshot"}, "det_slow_snapshot", 1234, time.Now().Add(-time.Minute).UnixMilli())
	}()
	select {
	case <-snapshotStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("snapshot did not start after event persistence")
	}
	now := time.Now()
	job, err := st.ClaimClipJob(ctx, now.UnixMilli(), now.Add(100*time.Second).UnixMilli())
	if err != nil || job == nil {
		t.Fatalf("claim while snapshot is in flight: job=%v err=%v", job, err)
	}
	if err := st.UpdateBusinessEventStatus(ctx, job.BusinessEventID, "acked"); err != nil {
		t.Fatal(err)
	}
	c.archiveClip(ctx, job)
	close(finishSnapshot)
	if err := <-materialized; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case rec := <-ch:
			var event SSEMessage
			if err := json.Unmarshal(rec.Raw, &event); err != nil || event.ClipStatus != "ready" || event.Status != "acked" {
				t.Fatalf("concurrent publication regressed current state: %s err=%v", rec.Raw, err)
			}
		default:
			t.Fatal("missing archive or materialization update")
		}
	}
	assertAlertCount(t, st, 1)
}

func TestClipWorkerRecoversMissingSnapshotEvenWhenClipExportFails(t *testing.T) {
	c, st, _ := setupDurableConsumer(t)
	seedLegacyClipJobs(t, st)
	ctx := context.Background()
	eventTime := time.Now().Add(-time.Minute).UnixMilli()
	const framePath = "images/events/cam1/recorded.jpg"
	c.mediaClient = &archiveMediaClient{
		snapshot: func(_ context.Context, req *mediav1.GetSnapshotRequest) (*mediav1.SnapshotAck, error) {
			if req.GetRecordedWallTimeMs() == 0 {
				return nil, status.Error(codes.DeadlineExceeded, "live snapshot timed out")
			}
			if req.GetStreamId() != "cam1" || req.GetRecordedWallTimeMs() != eventTime {
				t.Fatalf("snapshot must use the original event time and camera: %+v", req)
			}
			return &mediav1.SnapshotAck{Path: framePath, WallTimeMs: eventTime}, nil
		},
		export: func(context.Context, *mediav1.ExportClipRequest) (*mediav1.ClipAck, error) {
			return nil, status.Error(codes.FailedPrecondition, "post-event recordings are missing")
		},
	}
	if err := c.MaterializeBusinessEvent(ctx, "cam1", &rules.Candidate{EventType: "cat_zone", Severity: "low", DedupKey: "snapshot_recovery"}, "det_recovery", 123, eventTime); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	job, err := st.ClaimClipJob(ctx, now.UnixMilli(), now.Add(time.Minute).UnixMilli())
	if err != nil || job == nil {
		t.Fatalf("claim job: %v, %v", job, err)
	}
	c.archiveClip(ctx, job)
	ref, err := st.GetMediaRef(ctx, "ref_snap_"+job.BusinessEventID)
	if err != nil || ref.Path != framePath {
		t.Fatalf("missing recorded snapshot: %+v, %v", ref, err)
	}
	event, err := st.GetBusinessEvent(ctx, job.BusinessEventID)
	if err != nil || event.SnapshotURL == "" || event.ClipStatus != "failed" {
		t.Fatalf("incorrect event media state: %+v, %v", event, err)
	}
}

func TestClipArchiveIsDurableIndependentOfDetectionRequestAndUsesWallTime(t *testing.T) {
	c, st, _ := setupDurableConsumer(t)
	seedLegacyClipJobs(t, st)
	occurredAt := time.Now().Add(-time.Minute).UnixMilli()
	calls := 0
	c.mediaClient = &archiveMediaClient{export: func(ctx context.Context, req *mediav1.ExportClipRequest) (*mediav1.ClipAck, error) {
		calls++
		if req.StartPts != occurredAt || req.EndPts != occurredAt || req.PreMs != 25000 || req.PostMs != 25000 {
			t.Fatalf("clip request uses incorrect time window: %+v", req)
		}
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) < 80*time.Second {
			t.Fatal("clip export must have its own deadline sufficient for the post window")
		}
		return &mediav1.ClipAck{Path: "videos/clips/cam1/clip.mp4", StartWallMs: occurredAt - 12000, EndWallMs: occurredAt + 25000}, nil
	}}
	ch := c.sse.Subscribe()
	defer c.sse.Unsubscribe(ch)
	requestCtx, cancelRequest := context.WithCancel(context.Background())
	if err := c.MaterializeBusinessEvent(requestCtx, "cam1", &rules.Candidate{EventType: "cry", Severity: "high", DedupKey: "archive_test"}, "det_archive", 1234, occurredAt); err != nil {
		t.Fatal(err)
	}
	cancelRequest()
	if calls != 0 {
		t.Fatal("detection handling waited for video export")
	}
	var first SSEMessage
	select {
	case msg := <-ch:
		if err := json.Unmarshal(msg.Raw, &first); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("new alert was not broadcast before clip archiving")
	}
	if first.ClipStatus != "pending" || first.SnapshotURL == "" || first.ClipURL != "" {
		t.Fatalf("immediate alert media = %+v", first)
	}
	if err := st.UpdateBusinessEventStatus(context.Background(), first.ID, "acked"); err != nil {
		t.Fatal(err)
	}
	// A newly constructed consumer recovers the durable job after the request
	// (and the original consumer instance) no longer exists.
	restarted := NewConsumer(st, nil, nil, c.mediaClient, c.sse)
	job, err := st.ClaimClipJob(context.Background(), time.Now().UnixMilli(), time.Now().Add(100*time.Second).UnixMilli())
	if err != nil || job == nil {
		t.Fatalf("recover pending clip: job=%v err=%v", job, err)
	}
	restarted.archiveClip(context.Background(), job)
	if calls != 1 {
		t.Fatalf("export called %d times", calls)
	}
	be, err := st.GetBusinessEvent(context.Background(), first.ID)
	if err != nil || be.ClipStatus != "ready" || be.ClipMIMEType != "video/mp4" || be.Status != "acked" {
		t.Fatalf("archived event=%+v err=%v", be, err)
	}
	if be.ClipStartWallMS != occurredAt-12000 || be.ClipEndWallMS != occurredAt+25000 {
		t.Fatalf("actual exported interval lost or replaced by requested pre-roll: %+v", be)
	}
	var ready SSEMessage
	select {
	case msg := <-ch:
		_ = json.Unmarshal(msg.Raw, &ready)
	default:
		t.Fatal("ready clip was not broadcast")
	}
	if ready.Status != "acked" || ready.ClipStatus != "ready" || ready.ClipMIMEType != "video/mp4" {
		t.Fatalf("archive update lost current state: %+v", ready)
	}
	if ready.ClipStartWallMS != be.ClipStartWallMS || ready.ClipEndWallMS != be.ClipEndWallMS {
		t.Fatalf("SSE lost exported video interval: %+v", ready)
	}
	var jobs int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM event_clip_jobs`).Scan(&jobs); err != nil || jobs != 0 {
		t.Fatalf("completed jobs=%d err=%v", jobs, err)
	}
}

func TestClipArchiveRetriesAreBoundedAndExposeFailure(t *testing.T) {
	c, st, _ := setupConsumer(t)
	seedLegacyClipJobs(t, st)
	calls := 0
	c.mediaClient = &archiveMediaClient{export: func(context.Context, *mediav1.ExportClipRequest) (*mediav1.ClipAck, error) {
		calls++
		return nil, errors.New("recorder unavailable")
	}}
	ctx := context.Background()
	if err := c.MaterializeBusinessEvent(ctx, "cam1", &rules.Candidate{EventType: "cry", Severity: "high", DedupKey: "retry_test"}, "det_retry", 1234, time.Now().Add(-time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		now := time.Now().Add(time.Hour)
		job, err := st.ClaimClipJob(ctx, now.UnixMilli(), now.Add(100*time.Second).UnixMilli())
		if err != nil || job == nil {
			t.Fatalf("claim retry: job=%v err=%v", job, err)
		}
		c.archiveClip(ctx, job)
	}
	job, err := st.ClaimClipJob(ctx, time.Now().Add(2*time.Hour).UnixMilli(), time.Now().Add(3*time.Hour).UnixMilli())
	if err != nil || job != nil || calls != 5 {
		t.Fatalf("retries not bounded: job=%v calls=%d err=%v", job, calls, err)
	}
	events, err := st.ListBusinessEvents(ctx, "cam1", "", 0, 0, 10)
	if err != nil || len(events) != 1 || events[0].ClipStatus != "failed" || events[0].ClipURL != "" {
		t.Fatalf("failed archive state: events=%+v err=%v", events, err)
	}
}

func TestClipArchiveUnavailableRecordingFailsImmediatelyAndBroadcasts(t *testing.T) {
	c, st, _ := setupConsumer(t)
	seedLegacyClipJobs(t, st)
	calls := 0
	c.mediaClient = &archiveMediaClient{export: func(context.Context, *mediav1.ExportClipRequest) (*mediav1.ClipAck, error) {
		calls++
		return nil, status.Error(codes.FailedPrecondition, "recordings do not cover the requested event window")
	}}
	ctx := context.Background()
	occurredAt := time.Now().Add(-4 * time.Minute).UnixMilli()
	if err := c.MaterializeBusinessEvent(ctx, "cam1", &rules.Candidate{EventType: "cry", Severity: "high", DedupKey: "missing_recording"}, "det_missing_recording", 1234, occurredAt); err != nil {
		t.Fatal(err)
	}
	ch := c.sse.Subscribe()
	defer c.sse.Unsubscribe(ch)
	now := time.Now()
	job, err := st.ClaimClipJob(ctx, now.UnixMilli(), now.Add(100*time.Second).UnixMilli())
	if err != nil || job == nil {
		t.Fatalf("claim job: job=%+v err=%v", job, err)
	}
	c.archiveClip(ctx, job)
	if next, err := st.ClaimClipJob(ctx, now.Add(2*time.Hour).UnixMilli(), now.Add(3*time.Hour).UnixMilli()); err != nil || next != nil || calls != 1 {
		t.Fatalf("unavailable recording retried: job=%+v calls=%d err=%v", next, calls, err)
	}
	var attempts int
	if err := st.DB().QueryRow(`SELECT attempts FROM event_clip_jobs WHERE business_event_id = ?`, job.BusinessEventID).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("actual attempt count lost: attempts=%d err=%v", attempts, err)
	}
	event, err := st.GetBusinessEvent(ctx, job.BusinessEventID)
	if err != nil || event.ClipStatus != "failed" || event.ClipURL != "" || event.OccurredAt != occurredAt {
		t.Fatalf("historical event lost failed clip state: event=%+v err=%v", event, err)
	}
	select {
	case msg := <-ch:
		var update SSEMessage
		if err := json.Unmarshal(msg.Raw, &update); err != nil {
			t.Fatal(err)
		}
		if update.ID != job.BusinessEventID || update.ClipStatus != "failed" {
			t.Fatalf("incorrect terminal update: %+v", update)
		}
	default:
		t.Fatal("permanent clip failure was not broadcast immediately")
	}
}

func TestClipArchiveOtherRPCErrorsRemainRetryable(t *testing.T) {
	for _, code := range []codes.Code{codes.Unknown, codes.Unavailable, codes.DeadlineExceeded, codes.NotFound} {
		t.Run(code.String(), func(t *testing.T) {
			c, st, _ := setupConsumer(t)
			seedLegacyClipJobs(t, st)
			c.mediaClient = &archiveMediaClient{export: func(context.Context, *mediav1.ExportClipRequest) (*mediav1.ClipAck, error) {
				return nil, status.Error(code, "temporary export failure")
			}}
			ctx := context.Background()
			if err := c.MaterializeBusinessEvent(ctx, "cam1", &rules.Candidate{EventType: "cry", Severity: "high", DedupKey: "retry_rpc"}, "det_retry_rpc", 1234, time.Now().Add(-time.Minute).UnixMilli()); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			job, err := st.ClaimClipJob(ctx, now.UnixMilli(), now.Add(100*time.Second).UnixMilli())
			if err != nil || job == nil {
				t.Fatalf("claim job: job=%+v err=%v", job, err)
			}
			c.archiveClip(ctx, job)
			event, err := st.GetBusinessEvent(ctx, job.BusinessEventID)
			if err != nil || event.ClipStatus != "pending" {
				t.Fatalf("temporary error marked terminal: event=%+v err=%v", event, err)
			}
			if next, err := st.ClaimClipJob(ctx, now.Add(time.Hour).UnixMilli(), now.Add(2*time.Hour).UnixMilli()); err != nil || next == nil || next.Attempts != 2 {
				t.Fatalf("temporary error was not retried: job=%+v err=%v", next, err)
			}
		})
	}
}

func TestClipArchiverCancelsInFlightExportAndRetainsDurableJob(t *testing.T) {
	c, st, _ := setupDurableConsumer(t)
	seedLegacyClipJobs(t, st)
	started := make(chan struct{}, 2)
	c.mediaClient = &archiveMediaClient{export: func(ctx context.Context, _ *mediav1.ExportClipRequest) (*mediav1.ClipAck, error) {
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	if err := c.MaterializeBusinessEvent(context.Background(), "cam1", &rules.Candidate{EventType: "cry", Severity: "high", DedupKey: "shutdown_test"}, "det_shutdown", 1, time.Now().Add(-time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); c.RunClipArchiver(ctx) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not recover due job")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("archiver did not cancel its in-flight export")
	}
	var status string
	var attempts int
	if err := st.DB().QueryRow(`SELECT status, attempts FROM event_clip_jobs`).Scan(&status, &attempts); err != nil || status != "pending" || attempts != 1 {
		t.Fatalf("shutdown lost durable work: status=%s attempts=%d err=%v", status, attempts, err)
	}
}
