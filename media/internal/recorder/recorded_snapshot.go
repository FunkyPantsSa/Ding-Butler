package recorder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/google/uuid"
)

// CaptureRecordedEventSnapshot uses real footage covering the event time.
// It can use an archived segment even after its local copy has been evicted.
func (r *Recorder) CaptureRecordedEventSnapshot(ctx context.Context, streamID string, wallMS int64) (string, error) {
	var path string
	err := r.withRecordedFrame(ctx, streamID, wallMS, false, func(ctx context.Context, data []byte) error {
		name := fmt.Sprintf("snap_recorded_%d_%s.jpg", wallMS, uuid.NewString())
		path = archivedMediaPath("images/events", streamID, name, time.UnixMilli(wallMS))
		return r.writeMediaBytes(ctx, path, data)
	})
	if err != nil {
		return "", err
	}
	return path, nil
}

// Keep thumbnail extraction from contending with live capture and alert jobs.
var recordedPreviewSlots = make(chan struct{}, 2)

func (r *Recorder) RecordedSnapshotPreview(ctx context.Context, streamID string, wallMS int64) ([]byte, error) {
	select {
	case recordedPreviewSlots <- struct{}{}:
		defer func() { <-recordedPreviewSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var jpeg []byte
	err := r.withRecordedFrame(ctx, streamID, wallMS, true, func(_ context.Context, data []byte) error {
		jpeg = data
		return nil
	})
	return jpeg, err
}

func (r *Recorder) withRecordedFrame(ctx context.Context, streamID string, wallMS int64, preview bool,
	consume func(context.Context, []byte) error) error {
	if !mediapath.ValidStreamID(streamID) || wallMS <= 0 {
		return fmt.Errorf("invalid recorded snapshot request")
	}
	if !r.hasFFmpeg {
		return fmt.Errorf("ffmpeg is required to extract a recorded snapshot")
	}
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return err
	}
	defer finish()
	if err := r.lockRecordingCleanupFiles(ctx, false); err != nil {
		return err
	}
	defer r.segmentFilesMu.RUnlock()

	segments, err := r.querySegments(ctx, streamID, wallMS, wallMS)
	if err != nil {
		return err
	}
	for _, segment := range segments {
		if segment.Codec == "mjpeg-mock" || wallMS >= segment.EndWallMS {
			continue
		}
		data, err := r.extractRecordedSnapshot(ctx, segment, wallMS, preview)
		if err != nil {
			return err
		}
		return consume(ctx, data)
	}
	return fmt.Errorf("%w: no footage covers the event time", ErrClipRecordingUnavailable)
}

func (r *Recorder) extractRecordedSnapshot(ctx context.Context, segment Segment, wallMS int64, preview bool) ([]byte, error) {
	source, cleanup, err := r.recordingSnapshotSource(ctx, segment)
	if err != nil {
		return nil, fmt.Errorf("read event recording: %w", err)
	}
	defer cleanup()
	offset := float64(wallMS-segment.StartWallMS) / 1000
	args := []string{"-ss", fmt.Sprintf("%.3f", offset), "-i", source, "-map", "0:v:0"}
	if preview {
		args = append(args, "-vf", "scale=640:480:force_original_aspect_ratio=decrease")
	}
	data, err := r.ffmpegSnapshotJPEG(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("extract event frame: %w", err)
	}
	return data, nil
}

func (r *Recorder) recordingSnapshotSource(ctx context.Context, segment Segment) (string, func(), error) {
	local, err := r.localRecordingExportFile(segment)
	if local != "" || err != nil {
		return local, func() {}, err
	}
	dir, err := os.MkdirTemp(r.dataRoot(), "recording-export-")
	if err != nil {
		return "", nil, err
	}
	source, err := r.recordingExportFile(ctx, segment, dir)
	if err != nil {
		os.RemoveAll(dir)
		return "", nil, err
	}
	return source, func() { os.RemoveAll(dir) }, nil
}

// Read one JPEG directly from FFmpeg and cap the buffer even on malformed input.
func (r *Recorder) ffmpegSnapshotJPEG(ctx context.Context, inputArgs ...string) ([]byte, error) {
	args := append([]string{"-nostdin", "-loglevel", "error"}, inputArgs...)
	args = append(args, "-frames:v", "1", "-q:v", "3", "-c:v", "mjpeg", "-f", "image2pipe", "pipe:1")
	cmd := exec.CommandContext(ctx, r.ffmpegBin, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, maxSnapshotBytes+1))
	// On overflow, close the pipe before waiting so FFmpeg cannot block writing.
	_ = stdout.Close()
	if err := errors.Join(readErr, cmd.Wait()); err != nil {
		return nil, err
	}
	if len(data) > maxSnapshotBytes || !validJPEG(data, true) {
		return nil, fmt.Errorf("FFmpeg did not produce a valid JPEG within the size limit")
	}
	return data, nil
}
