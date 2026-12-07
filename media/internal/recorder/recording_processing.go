package recorder

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"sort"
	"strings"
	"time"
)

const recordingProcessingSchema = `CREATE TABLE IF NOT EXISTS recording_processing (
 id INTEGER PRIMARY KEY CHECK(id=1),
 segment_seconds INTEGER NOT NULL CHECK(segment_seconds BETWEEN 5 AND 120),
 video_mode TEXT NOT NULL CHECK(video_mode IN ('original','h264'))
);`

var ErrRecordingProcessing = errors.New("invalid recording processing settings")

type RecordingProcessing struct {
	SegmentSeconds int    `json:"segment_seconds"`
	VideoMode      string `json:"video_mode"`
}

type RecordingWorkerStatus struct {
	StreamID       string `json:"stream_id"`
	Mode           string `json:"mode"`
	Video          string `json:"video"`
	Audio          string `json:"audio"`
	SegmentSeconds int    `json:"segment_seconds"`
	LastClosedMS   int64  `json:"last_closed_ms,omitempty"`
}

func (r *Recorder) loadRecordingProcessing(ctx context.Context) error {
	err := r.db.QueryRowContext(ctx, `SELECT segment_seconds,video_mode FROM recording_processing WHERE id=1`).Scan(
		&r.processing.SegmentSeconds, &r.processing.VideoMode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func (r *Recorder) RecordingProcessing() RecordingProcessing {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.processing
}

func (r *Recorder) SetRecordingProcessing(ctx context.Context, settings RecordingProcessing) error {
	if settings.SegmentSeconds < 5 || settings.SegmentSeconds > 120 ||
		(settings.VideoMode != "original" && settings.VideoMode != "h264") {
		return ErrRecordingProcessing
	}
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return err
	}
	defer finish()
	r.processingMu.Lock()
	defer r.processingMu.Unlock()
	if _, err := r.db.ExecContext(ctx, r.bind(`INSERT INTO recording_processing (id,segment_seconds,video_mode)
 VALUES (1,?,?) ON CONFLICT(id) DO UPDATE SET segment_seconds=excluded.segment_seconds,video_mode=excluded.video_mode`),
		settings.SegmentSeconds, settings.VideoMode); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.processing == settings {
		return nil
	}
	r.processing = settings
	for id, worker := range r.streamState {
		if !r.closed && worker.ctx != nil && worker.ctx.Err() == nil && worker.parent != nil && worker.parent.Err() == nil {
			r.ensureStreamLocked(worker.parent, id, worker.rtspURL, worker.mockMode, true)
		}
	}
	return nil
}

func (r *Recorder) RecordingWorkers() []RecordingWorkerStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	workers := make([]RecordingWorkerStatus, 0, len(r.streamState))
	for id := range r.streamState {
		worker, ok := r.recordingWorkers[id]
		if !ok {
			worker = RecordingWorkerStatus{Mode: "starting", SegmentSeconds: r.processing.SegmentSeconds}
		}
		worker.StreamID = id
		workers = append(workers, worker)
	}
	sort.Slice(workers, func(i, j int) bool { return workers[i].StreamID < workers[j].StreamID })
	return workers
}

func (r *Recorder) setRecordingWorker(id string, status RecordingWorkerStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	previous := r.recordingWorkers[id]
	status.LastClosedMS = previous.LastClosedMS
	if status.Mode == "retrying" {
		status.Video = previous.Video
		status.Audio = previous.Audio
	}
	r.recordingWorkers[id] = status
}

func (r *Recorder) noteRecordingClosed(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if status, ok := r.recordingWorkers[id]; ok {
		status.LastClosedMS = time.Now().UnixMilli()
		r.recordingWorkers[id] = status
	}
}

func initialRecordingProcessing(seconds int) RecordingProcessing {
	if seconds <= 0 {
		seconds = 60
	}
	mode := "original"
	if strings.EqualFold(os.Getenv("MEDIA_RECORD_REQUIRE_H264"), "true") {
		mode = "h264"
	}
	return RecordingProcessing{SegmentSeconds: min(maxInt(seconds, 5), 120), VideoMode: mode}
}
