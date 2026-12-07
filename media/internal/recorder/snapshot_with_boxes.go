package recorder

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/google/uuid"
)

// CaptureEventSnapshotWithBoxes archives two renderings of the same analyzed frame.
func (r *Recorder) CaptureEventSnapshotWithBoxes(ctx context.Context, streamID string) (rawPath, annotatedPath string, wallMS int64, err error) {
	if !mediapath.ValidStreamID(streamID) {
		return "", "", 0, fmt.Errorf("invalid stream ID")
	}
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return "", "", 0, err
	}
	defer finish()
	if err := r.lockRecordingCleanupFiles(ctx, false); err != nil {
		return "", "", 0, err
	}
	defer r.segmentFilesMu.RUnlock()

	resp, ok := r.fetchAnalyzerSnapshot(ctx, "/snapshot-with-boxes/", streamID, nil)
	if !ok {
		return "", "", 0, fmt.Errorf("no analyzed snapshot available")
	}
	defer resp.Body.Close()
	var frame struct {
		Raw       []byte `json:"jpeg"`
		Annotated []byte `json:"annotated_jpeg"`
		WallMS    int64  `json:"wall_time_ms"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 12<<20)).Decode(&frame); err != nil || frame.WallMS <= 0 ||
		!validJPEG(frame.Raw, true) || !validJPEG(frame.Annotated, true) {
		return "", "", 0, fmt.Errorf("invalid analyzed snapshot")
	}

	capturedAt := time.UnixMilli(frame.WallMS)
	fileSuffix := fmt.Sprintf("%d_%s.jpg", frame.WallMS, uuid.NewString())
	rawPath = archivedMediaPath("images/events", streamID, "snap_"+fileSuffix, capturedAt)
	annotatedPath = archivedMediaPath("images/events", streamID, "snap_boxed_"+fileSuffix, capturedAt)
	if err := r.writeMediaBytes(ctx, rawPath, frame.Raw); err != nil {
		return "", "", 0, err
	}
	if err := r.writeMediaBytes(ctx, annotatedPath, frame.Annotated); err != nil {
		// Keep the successfully staged raw image if writing the overlay fails.
		return rawPath, "", frame.WallMS, nil
	}
	return rawPath, annotatedPath, frame.WallMS, nil
}
