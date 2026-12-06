package recorder

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

	resp, ok := r.fetchAnalyzerSnapshot(ctx, "/snapshot-with-boxes/", streamID)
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
	root := r.dataRoot()
	rawFile, boxedFile := filepath.Join(root, rawPath), filepath.Join(root, annotatedPath)
	if err := os.MkdirAll(filepath.Dir(rawFile), 0o755); err != nil {
		return "", "", 0, err
	}
	if err := os.WriteFile(rawFile, frame.Raw, 0o644); err != nil {
		_ = os.Remove(rawFile)
		return "", "", 0, err
	}
	if err := os.WriteFile(boxedFile, frame.Annotated, 0o644); err != nil {
		_ = os.Remove(boxedFile)
		_ = os.Remove(rawFile)
		return "", "", 0, err
	}
	r.mirrorSnapshot(ctx, rawPath, frame.Raw)
	r.mirrorSnapshot(ctx, annotatedPath, frame.Annotated)
	return rawPath, annotatedPath, frame.WallMS, nil
}
