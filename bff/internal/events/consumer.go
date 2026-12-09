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
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/notify"
	"github.com/ding-butler/mi-butler/bff/internal/rules"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc/status"
)

type Consumer struct {
	st          *store.Store
	rdb         *redis.Client
	engine      rules.Engine
	customRules *rules.CustomEvaluator
	mediaClient mediav1.MediaServiceClient
	sse         *SSEHub
	broadcastMu sync.Mutex
}

func NewConsumer(st *store.Store, rdb *redis.Client, engine rules.Engine, mediaClient mediav1.MediaServiceClient, sse *SSEHub) *Consumer {
	return &Consumer{
		st:          st,
		rdb:         rdb,
		engine:      engine,
		customRules: rules.NewCustomEvaluator(st),
		mediaClient: mediaClient,
		sse:         sse,
	}
}

func (c *Consumer) Run(ctx context.Context) {
	if c.rdb == nil {
		return
	}
	groupStarted := time.Now()
	groupFailed := false
	for ctx.Err() == nil {
		err := c.rdb.XGroupCreateMkStream(ctx, "detection.events", "bff", "0").Err()
		if err == nil || strings.HasPrefix(err.Error(), "BUSYGROUP") {
			log.Printf("[events] consumer ready stream=detection.events group=bff consumer=bff-1 recovered=%t elapsed_ms=%d", groupFailed, time.Since(groupStarted).Milliseconds())
			break
		}
		if !groupFailed && ctx.Err() == nil {
			log.Printf("[events] consumer group unavailable stream=detection.events group=bff reason=%q", store.ConnectionFailureReason(err))
			groupFailed = true
		}
		if !waitForRetry(ctx) {
			return
		}
	}

	var readFailedAt time.Time
	for ctx.Err() == nil {
		err := c.processDetectionCycle(ctx)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			if !readFailedAt.IsZero() {
				log.Printf("[events] Redis consumption recovered stream=detection.events group=bff outage_ms=%d", time.Since(readFailedAt).Milliseconds())
				readFailedAt = time.Time{}
			}
			continue
		}
		if readFailedAt.IsZero() {
			readFailedAt = time.Now()
			log.Printf("[events] Redis consumption failed stream=detection.events group=bff reason=%q", store.ConnectionFailureReason(err))
		}
		if !waitForRetry(ctx) {
			return
		}
	}
}

// Walk the complete pending list in Redis stream order before reading new work.
// Once an observation fails, later observations for its camera stay pending.
// Other cameras can progress, including when a single camera spans many pages.
func (c *Consumer) processDetectionCycle(ctx context.Context) error {
	const batchSize = 32
	blocked := make(map[string]bool)
	for cursor := "0"; ctx.Err() == nil; {
		block := time.Duration(-1)
		if cursor == ">" {
			block = time.Second
		}
		streams, err := c.rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
			Group: "bff", Consumer: "bff-1", Streams: []string{"detection.events", cursor}, Count: batchSize, Block: block,
		}).Result()
		if err != nil && err != redis.Nil {
			return err
		}
		count := 0
		lastID := cursor
		for _, stream := range streams {
			for _, message := range stream.Messages {
				count++
				lastID = message.ID
				var header struct {
					StreamID string `json:"stream_id"`
				}
				if raw, ok := message.Values["data"].(string); ok {
					_ = json.Unmarshal([]byte(raw), &header)
				}
				if !blocked[header.StreamID] && !c.handleMessage(ctx, message) && header.StreamID != "" {
					blocked[header.StreamID] = true
				}
			}
		}
		if cursor == ">" {
			return nil
		}
		cursor = lastID
		if count < batchSize {
			cursor = ">"
		}
	}
	return ctx.Err()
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

func (c *Consumer) handleMessage(ctx context.Context, msg redis.XMessage) bool {
	if ctx.Err() != nil {
		return false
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
		if ctx.Err() != nil {
			return false // Cancellation deliberately leaves work pending for the next run.
		}
		if !errors.As(err, &permanent) {
			log.Printf("[events] detection remains pending message_id=%q error_type=%T reason=%q", msg.ID, err, store.ConnectionFailureReason(err))
			return false
		}
		log.Printf("[events] discarding invalid detection message_id=%q error_type=%T", msg.ID, permanent.error)
	}
	if ctx.Err() != nil {
		return false
	}
	if err := c.rdb.XAck(ctx, "detection.events", "bff", msg.ID).Err(); err != nil {
		log.Printf("[events] acknowledge detection failed message_id=%q reason=%q", msg.ID, store.ConnectionFailureReason(err))
		return false
	}
	return true
}

type rawDetectionPayload struct {
	Kind       string      `json:"kind"`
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
	if p.Kind == rules.AnalysisFrameKind {
		return c.handleAnalysisFrame(ctx, rawJSON)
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
	// Apply current administrative choices (enabled detectors, analysis state,
	// active session) before this observation can advance legacy or custom rule
	// state or seed a spatial baseline. Ineligible observations are dropped like
	// confidence-rejected ones; already confirmed durable matches still finish
	// materialization independently in ProcessPendingRuleMatches.
	eligible, muted, err := c.detectionEligible(ctx, p, streamObj)
	if err != nil {
		return err
	}
	if !eligible {
		return nil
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

	if muted {
		return nil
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
	customCalibration := cal
	stale, err := c.calibrationViewBlocked(ctx, p.StreamID, p.WallTimeMS, cal != nil)
	if err != nil {
		return err
	}
	if stale {
		// Durable pending work also invalidates the spatial baseline when Redis
		// is empty. Unavailable markers must never be treated as a valid view.
		customCalibration = nil
		detInput.CalibrationStale = true
		if c.customRules != nil {
			if err := c.customRules.ResetStream(ctx, p.StreamID); err != nil {
				return err
			}
		}
	}
	if c.customRules != nil {
		if err := c.customRules.Evaluate(ctx, detInput, streamObj.Mode, customCalibration); err != nil {
			return err
		}
	}
	if c.engine == nil {
		return nil
	}
	cand, err := c.engine.Evaluate(ctx, detInput, streamObj.Mode, customCalibration)
	if err != nil || cand == nil {
		return err
	}

	return c.MaterializeBusinessEvent(ctx, streamObj.ID, cand, p.EventID, p.PTS.Value, p.WallTimeMS)
}

func (c *Consumer) MaterializeBusinessEvent(ctx context.Context, streamID string, cand *rules.Candidate, detEventID string, pts, occurredAt int64) error {
	started := time.Now()
	now := time.Now().UnixMilli()
	identityInput := streamID + ":" + detEventID + ":" + cand.EventType
	if cand.RuleID != "" {
		identityInput += ":" + cand.RuleID
	}
	if cand.MatchIdentity {
		identityInput = "match:" + cand.DedupKey
	}
	identity := sha256.Sum256([]byte(identityInput))
	beID := "be_" + hex.EncodeToString(identity[:16])
	be := store.BusinessEvent{
		ID:                beID,
		StreamID:          streamID,
		EventType:         cand.EventType,
		Severity:          cand.Severity,
		DedupKey:          cand.DedupKey,
		DetectionEventIDs: []string{},
		Summary:           cand.Summary,
		Status:            "open",
		OccurredAt:        occurredAt,
		CreatedAt:         now,
		RuleID:            cand.RuleID,
		RuleName:          cand.RuleName,
		RuleVersion:       cand.RuleVersion,
		TriggerEvidence:   maps.Clone(cand.Evidence),
	}
	if detEventID != "" {
		be.DetectionEventIDs = append(be.DetectionEventIDs, detEventID)
	}
	if ids, ok := cand.Evidence["detection_event_ids"].([]string); ok && len(ids) > 0 {
		be.DetectionEventIDs = ids
	} else if ids, ok := cand.Evidence["detection_event_ids"].([]any); ok && len(ids) > 0 {
		be.DetectionEventIDs = nil
		for _, id := range ids {
			if value, ok := id.(string); ok {
				be.DetectionEventIDs = append(be.DetectionEventIDs, value)
			}
		}
	}
	settings := c.notificationSettings(ctx)
	if be.TriggerEvidence == nil {
		be.TriggerEvidence = make(map[string]any)
	}
	var geometry *store.BBox
	var detectionType string
	if detEventID != "" {
		var err error
		geometry, detectionType, err = c.st.AlertDetectionGeometry(ctx, streamID, detEventID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	evidence := store.AlertSnapshotEvidence{
		DetectionID: detEventID, BBox: geometry, Type: detectionType,
		WithBox: !slices.Contains(settings.Channels, notify.QQChannel) || !settings.QQBot.IncludeSnapshot || settings.QQBot.IncludeDetectionBoxes,
	}
	be.TriggerEvidence["snapshot"] = evidence
	payload := map[string]any{
		"business_event_id": be.ID, "stream_id": be.StreamID, "event_type": be.EventType,
		"severity": be.Severity, "summary": be.Summary, "occurred_at": be.OccurredAt,
		"rule_id": be.RuleID, "rule_name": be.RuleName, "rule_version": be.RuleVersion,
		"trigger_evidence": be.TriggerEvidence,
	}
	outPayload, _ := json.Marshal(payload)
	items := make([]store.OutboxItem, 0, len(settings.Channels))
	for _, ch := range settings.Channels {
		item := store.OutboxItem{
			ID: "ob_" + randHex(6), BusinessEventID: be.ID, Channel: ch,
			PayloadJSON: string(outPayload), Status: "pending", CreatedAt: now,
		}
		if ch == notify.QQChannel && settings.QQBot.IncludeSnapshot &&
			(c.mediaClient != nil || settings.QQBot.WaitForSnapshot) && be.EventType != "test_alert" {
			payload["qq_snapshot_target"] = settings.QQBot.TargetFingerprint()
			withSnapshot, _ := json.Marshal(payload)
			item.PayloadJSON = string(withSnapshot)
			// The snapshot RPC below can run for five seconds after the event commits.
			item.NextAttemptAt = now + (7 * time.Second).Milliseconds()
		}
		items = append(items, item)
	}
	inserted, err := c.st.InsertBusinessEventWithOutbox(ctx, be, items)
	if err != nil || !inserted {
		return err
	}

	// Continuous playback uses the persisted stream ID and occurrence time.
	if c.mediaClient != nil {
		snapshotStarted := time.Now()
		mCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		request := &mediav1.GetSnapshotRequest{
			StreamId: streamID,
			Pts:      pts,
			Purpose:  mediav1.SnapshotPurpose_SNAPSHOT_PURPOSE_EVENT,
		}
		if geometry != nil {
			request.AnalysisEventId = detEventID
		}
		snap, snapshotErr := c.mediaClient.GetSnapshot(mCtx, request)
		if snapshotErr != nil {
			log.Printf("[events] snapshot failed event_id=%q stream_id=%q code=%s elapsed_ms=%d", beID, streamID, status.Code(snapshotErr), time.Since(snapshotStarted).Milliseconds())
		} else if snap == nil || snap.Path == "" {
			log.Printf("[events] snapshot unavailable event_id=%q stream_id=%q reason=empty_response elapsed_ms=%d", beID, streamID, time.Since(snapshotStarted).Milliseconds())
		} else {
			kind := "snapshot"
			if request.AnalysisEventId != "" && snap.GetAnalysisFrame() {
				kind = store.MatchedSnapshotKind
			}
			ref := store.MediaRef{
				RefID:           "ref_snap_" + beID,
				BusinessEventID: beID,
				StreamID:        streamID,
				Kind:            kind,
				Path:            snap.Path,
				StartPTS:        pts,
				EndPTS:          pts,
				CreatedAt:       time.Now().UnixMilli(),
			}
			attached, refErr := c.st.InsertEventSnapshotRef(ctx, ref)
			if refErr == nil && attached {
				be.SnapshotURL = "/api/media/" + ref.RefID
			}
			if refErr != nil {
				log.Printf("[events] snapshot reference failed event_id=%q stream_id=%q error_type=%T", beID, streamID, refErr)
			}
		}
		cancel()
	}

	// Broadcast to SSE subscribers
	// Reload current state: archiving, acknowledgement, or clearing may have
	// completed while the immediate snapshot request was in flight.
	c.broadcastArchivedEvent(ctx, beID)
	log.Printf("[events] business_event id=%q type=%q stream_id=%q rule_id=%q notifications=%d snapshot_ready=%t elapsed_ms=%d", be.ID, be.EventType, be.StreamID, be.RuleID, len(items), be.SnapshotURL != "", time.Since(started).Milliseconds())
	return nil
}

func (c *Consumer) notificationSettings(ctx context.Context) notify.Settings {
	raw, err := c.st.GetSetting(ctx, "notifications")
	if err != nil {
		return notify.Settings{Channels: []string{"console"}}
	}
	var s notify.Settings
	if err := json.Unmarshal([]byte(raw), &s); err != nil || len(s.Channels) == 0 {
		return notify.Settings{Channels: []string{"console"}}
	}
	return s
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
