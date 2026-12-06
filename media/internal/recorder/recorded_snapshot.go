package recorder

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/google/uuid"
)

// CaptureRecordedEventSnapshot uses real footage covering the event time.
// It can use an archived segment even after its local copy has been evicted.
func (r *Recorder) CaptureRecordedEventSnapshot(ctx context.Context, streamID string, wallMS int64) (string, error) {
	if !mediapath.ValidStreamID(streamID) || wallMS <= 0 {
		return "", fmt.Errorf("invalid recorded snapshot request")
	}
	if !r.hasFFmpeg {
		return "", fmt.Errorf("ffmpeg is required to extract a recorded snapshot")
	}
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return "", err
	}
	defer finish()
	if err := r.lockRecordingCleanupFiles(ctx, false); err != nil {
		return "", err
	}
	defer r.segmentFilesMu.RUnlock()

	segments, err := r.querySegments(ctx, streamID, wallMS, wallMS)
	if err != nil {
		return "", err
	}
	for _, segment := range segments {
		if segment.Codec != "mjpeg-mock" && wallMS < segment.EndWallMS {
			return r.extractRecordedSnapshot(ctx, segment, wallMS)
		}
	}
	return "", fmt.Errorf("%w: no footage covers the event time", ErrClipRecordingUnavailable)
}

func (r *Recorder) extractRecordedSnapshot(ctx context.Context, segment Segment, wallMS int64) (string, error) {
	dir, err := os.MkdirTemp(r.dataRoot(), "recording-export-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	source, err := r.recordingExportFile(ctx, segment, dir)
	if err != nil {
		return "", fmt.Errorf("read event recording: %w", err)
	}
	offset := float64(wallMS-segment.StartWallMS) / 1000
	tempImage := filepath.Join(dir, "frame.jpg")
	cmd := exec.CommandContext(ctx, r.ffmpegBin, "-y", "-loglevel", "error", "-ss", fmt.Sprintf("%.3f", offset),
		"-i", source, "-map", "0:v:0", "-frames:v", "1", "-q:v", "3", tempImage)
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("extract event frame: %w", err)
	}
	data, err := os.ReadFile(tempImage)
	if err != nil || !validJPEG(data, true) {
		return "", fmt.Errorf("event recording did not yield a valid JPEG")
	}
	wallTime := time.UnixMilli(wallMS)
	name := fmt.Sprintf("snap_recorded_%d_%s.jpg", wallMS, uuid.NewString())
	path := archivedMediaPath("images/events", segment.StreamID, name, wallTime)
	destination := filepath.Join(r.dataRoot(), path)
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return "", err
	}
	if err := os.Chmod(tempImage, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tempImage, destination); err != nil {
		return "", err
	}
	r.mirrorSnapshot(ctx, path, data)
	return path, nil
}
