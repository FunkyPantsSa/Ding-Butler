package recorder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/google/uuid"
)

var ErrAnalysisFrameUnavailable = errors.New("analysis frame unavailable")

func (r *Recorder) CaptureAnalysisSnapshot(ctx context.Context, streamID, eventID string, pts int64) (string, error) {
	if !mediapath.ValidStreamID(streamID) || pts <= 0 || eventID == "" {
		return "", ErrAnalysisFrameUnavailable
	}
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return "", err
	}
	defer finish()
	resp, ok := r.fetchAnalyzerSnapshot(ctx, "/event-frame/", streamID, url.Values{"event_id": {eventID}})
	if !ok {
		return "", ErrAnalysisFrameUnavailable
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSnapshotBytes+1))
	if err != nil || len(data) > maxSnapshotBytes || !validJPEG(data, true) {
		return "", ErrAnalysisFrameUnavailable
	}
	if err := r.lockRecordingCleanupFiles(ctx, false); err != nil {
		return "", err
	}
	defer r.segmentFilesMu.RUnlock()
	path := archivedMediaPath("images/events", streamID, fmt.Sprintf("snap_%d_%s.jpg", pts, uuid.NewString()), time.UnixMilli(pts))
	if err := r.writeMediaBytes(ctx, path, data); err != nil {
		return "", err
	}
	return path, nil
}
