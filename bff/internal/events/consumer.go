package events

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/notify"
	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/redis/go-redis/v9"
)

type Consumer struct {
	st          *store.Store
	rdb         *redis.Client
	engine      rules.Engine
	mediaClient mediav1.MediaServiceClient
	sse         *SSEHub
}

func NewConsumer(st *store.Store, rdb *redis.Client, engine rules.Engine, mediaClient mediav1.MediaServiceClient, sse *SSEHub) *Consumer {
	return &Consumer{
		st:          st,
		rdb:         rdb,
		engine:      engine,
		mediaClient: mediaClient,
		sse:         sse,
	}
}

func (c *Consumer) Run(ctx context.Context) {
	if c.rdb == nil {
		return
	}
	for ctx.Err() == nil {
		err := c.rdb.XGroupCreateMkStream(ctx, "detection.events", "bff", "0").Err()
		if err == nil || strings.HasPrefix(err.Error(), "BUSYGROUP") {
			break
		}
		if !waitForRetry(ctx) {
			return
		}
	}

	for ctx.Err() == nil {
		// Recover this consumer's unacknowledged messages on startup and retry
		// transient failures while still allowing new detections to progress.
		for _, id := range []string{"0", ">"} {
			if ctx.Err() != nil {
				return
			}
			block := time.Duration(-1)
			if id == ">" {
				block = time.Second
			}
			res, err := c.rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
				Group: "bff", Consumer: "bff-1", Streams: []string{"detection.events", id},
				Count: 32, Block: block,
			}).Result()
			if err != nil {
				if err != redis.Nil && !waitForRetry(ctx) {
					return
				}
				continue
			}
			for _, strm := range res {
				for _, msg := range strm.Messages {
					c.handleMessage(ctx, msg)
				}
			}
		}
	}
}

func waitForRetry(ctx context.Context) bool {
	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

type permanentDetectionError struct{ error }

func (c *Consumer) handleMessage(ctx context.Context, msg redis.XMessage) {
	if ctx.Err() != nil {
		return
	}
	raw, ok := msg.Values["data"].(string)
	var err error
	if !ok {
		err = permanentDetectionError{errors.New("missing detection data")}
	} else {
		err = c.HandleRawDetection(ctx, raw)
	}
	var permanent permanentDetectionError
	if err != nil {
		if !errors.As(err, &permanent) || ctx.Err() != nil {
			log.Printf("[events] detection %s remains pending: %v", msg.ID, err)
			return
		}
		log.Printf("[events] discarding invalid detection %s: %v", msg.ID, err)
	}
	if ctx.Err() == nil {
		if err := c.rdb.XAck(ctx, "detection.events", "bff", msg.ID).Err(); err != nil {
			log.Printf("[events] acknowledge detection %s: %v", msg.ID, err)
		}
	}
}

type rawDetectionPayload struct {
	EventID    string      `json:"event_id"`
	SessionID  string      `json:"session_id"`
	StreamID   string      `json:"stream_id"`
	Type       string      `json:"type"`
	Confidence float64     `json:"confidence"`
	BBox       *rules.BBox `json:"bbox"`
	TrackID    string      `json:"track_id"`
	PTS        struct {
		Value    int64  `json:"value"`
		Timebase string `json:"timebase"`
	} `json:"pts"`
	WallTimeMS         int64          `json:"wall_time_ms"`
	CalibrationVersion int            `json:"calibration_version"`
	ModelVersion       string         `json:"model_version"`
	Payload            map[string]any `json:"payload"`
}

func (c *Consumer) HandleRawDetection(ctx context.Context, rawJSON string) error {
	var p rawDetectionPayload
	if err := json.Unmarshal([]byte(rawJSON), &p); err != nil {
		return permanentDetectionError{err}
	}
	if p.StreamID == "" || p.Type == "" {
		return permanentDetectionError{errors.New("stream_id and type are required")}
	}
	// Apply the current setting before persistence or any rule/fusion state updates.
	// This also rejects queued detections from sessions using an older threshold.
	if !store.ValidConfidenceThreshold(p.Confidence) {
		return nil
	}
	threshold, err := c.st.ConfidenceThresholdWithError(ctx)
	if err != nil {
		return err
	}
	if p.Confidence < threshold {
		return nil
	}
	if p.EventID == "" {
		sum := sha256.Sum256([]byte(rawJSON))
		p.EventID = "de_" + hex.EncodeToString(sum[:16])
	}
	if p.WallTimeMS <= 0 {
		p.WallTimeMS = time.Now().UnixMilli()
	}

	streamObj, err := c.st.GetStream(ctx, p.StreamID)
	if errors.Is(err, sql.ErrNoRows) {
		return permanentDetectionError{err} // The stream was deleted before consumption.
	}
	if err != nil {
		return err
	}
	cal, err := c.st.GetLatestCalibration(ctx, p.StreamID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if cal != nil && p.CalibrationVersion > 0 && p.CalibrationVersion < cal.Version {
		// Filter stale calibration events per architecture contract
		return nil
	}

	bboxRaw, _ := json.Marshal(p.BBox)
	payRaw, _ := json.Marshal(p.Payload)
	if err := c.st.InsertDetectionEvent(ctx, store.DetectionEventRow{
		EventID:            p.EventID,
		SessionID:          p.SessionID,
		StreamID:           p.StreamID,
		Type:               p.Type,
		Confidence:         p.Confidence,
		BBoxJSON:           string(bboxRaw),
		TrackID:            p.TrackID,
		PTS:                p.PTS.Value,
		WallTimeMS:         p.WallTimeMS,
		CalibrationVersion: p.CalibrationVersion,
		ModelVersion:       p.ModelVersion,
		PayloadJSON:        string(payRaw),
		CreatedAt:          time.Now().UnixMilli(),
	}); err != nil {
		return err
	}

	detInput := rules.DetectionInput{
		EventID:            p.EventID,
		SessionID:          p.SessionID,
		StreamID:           p.StreamID,
		Type:               p.Type,
		Confidence:         p.Confidence,
		BBox:               p.BBox,
		TrackID:            p.TrackID,
		PTS:                p.PTS.Value,
		WallTimeMS:         p.WallTimeMS,
		CalibrationVersion: p.CalibrationVersion,
		ModelVersion:       p.ModelVersion,
		Payload:            p.Payload,
	}
	cand, err := c.engine.Evaluate(ctx, detInput, streamObj.Mode, cal)
	if err != nil || cand == nil {
		return err
	}

	return c.MaterializeBusinessEvent(ctx, streamObj.ID, cand, p.EventID, p.PTS.Value, p.WallTimeMS)
}

func (c *Consumer) MaterializeBusinessEvent(ctx context.Context, streamID string, cand *rules.Candidate, detEventID string, pts, occurredAt int64) error {
	now := time.Now().UnixMilli()
	identity := sha256.Sum256([]byte(streamID + ":" + detEventID + ":" + cand.EventType))
	beID := "be_" + hex.EncodeToString(identity[:16])
	be := store.BusinessEvent{
		ID:                beID,
		StreamID:          streamID,
		EventType:         cand.EventType,
		Severity:          cand.Severity,
		DedupKey:          cand.DedupKey,
		DetectionEventIDs: []string{detEventID},
		Summary:           cand.Summary,
		Status:            "open",
		OccurredAt:        occurredAt,
		CreatedAt:         now,
	}
	channels := c.configuredChannels(ctx)
	outPayload, _ := json.Marshal(map[string]any{
		"business_event_id": be.ID, "stream_id": be.StreamID, "event_type": be.EventType,
		"severity": be.Severity, "summary": be.Summary, "occurred_at": be.OccurredAt,
	})
	items := make([]store.OutboxItem, 0, len(channels))
	for _, ch := range channels {
		items = append(items, store.OutboxItem{
			ID: "ob_" + randHex(6), BusinessEventID: be.ID, Channel: ch,
			PayloadJSON: string(outPayload), Status: "pending", CreatedAt: now,
		})
	}
	inserted, err := c.st.InsertBusinessEventWithOutboxAndClip(ctx, be, items, c.mediaClient != nil)
	if err != nil || !inserted {
		return err
	}

	// Capture the immediate snapshot. The durable archive worker exports the
	// video after its post-event window has actually been recorded.
	if c.mediaClient != nil {
		be.ClipStatus = "pending"
		mCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if snap, err := c.mediaClient.GetSnapshot(mCtx, &mediav1.GetSnapshotRequest{
			StreamId: streamID,
			Pts:      pts,
			Purpose:  mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_EVENT,
		}); err == nil && snap.Path != "" {
			refID := "ref_snap_" + beID
			attached, refErr := c.st.InsertEventSnapshotRef(ctx, store.MediaRef{
				RefID:           refID,
				BusinessEventID: beID,
				StreamID:        streamID,
				Kind:            "snapshot",
				Path:            snap.Path,
				StartPTS:        pts,
				EndPTS:          pts,
				CreatedAt:       now,
			})
			if refErr == nil && attached {
				be.SnapshotURL = "/api/media/" + refID
			}
		}
		cancel()
	}

	// Broadcast to SSE subscribers
	// Reload current state: archiving, acknowledgement, or clearing may have
	// completed while the immediate snapshot request was in flight.
	c.broadcastArchivedEvent(ctx, beID)
	log.Printf("[events] business_event id=%s type=%s stream=%s", be.ID, be.EventType, be.StreamID)
	return nil
}

func (c *Consumer) configuredChannels(ctx context.Context) []string {
	raw, err := c.st.GetSetting(ctx, "notifications")
	if err != nil {
		return []string{"console"}
	}
	var s notify.Settings
	if err := json.Unmarshal([]byte(raw), &s); err != nil || len(s.Channels) == 0 {
		return []string{"console"}
	}
	return s.Channels
}

func randHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func BuildSimulatedDetectionJSON(streamID, kind string, calVersion int) (string, error) {
	now := time.Now().UnixMilli()
	ev := map[string]any{
		"event_id":            fmt.Sprintf("de_sim_%d_%s", now, randHex(8)),
		"session_id":          "sim_sess",
		"stream_id":           streamID,
		"confidence":          0.92,
		"bbox":                map[string]float64{"x": 0.4, "y": 0.45, "w": 0.2, "h": 0.25},
		"track_id":            "t_sim",
		"pts":                 map[string]any{"value": now, "timebase": "1/1000"},
		"wall_time_ms":        now,
		"calibration_version": calVersion,
		"model_version":       "sim-v1",
	}
	switch kind {
	case "fall":
		ev["type"] = "POSE"
		ev["payload"] = map[string]any{"posture": "lie", "fall_candidate": true, "stgcn_prob": 0.86}
	case "intrusion":
		ev["type"] = "PERSON"
		ev["bbox"] = map[string]float64{"x": 0.78, "y": 0.55, "w": 0.14, "h": 0.25}
		ev["payload"] = map[string]any{"moved": true}
	case "fire":
		ev["type"] = "FIRE"
		ev["payload"] = map[string]any{"label": "fire"}
	case "cry":
		ev["type"] = "CRY"
		ev["payload"] = map[string]any{}
	default:
		ev["type"] = "PERSON"
		ev["payload"] = map[string]any{"moved": true}
	}
	raw, err := json.Marshal(ev)
	return string(raw), err
}
