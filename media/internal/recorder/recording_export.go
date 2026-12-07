package recorder

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/ding-butler/mi-butler/media/internal/observability"
	"github.com/ding-butler/mi-butler/media/internal/storage"
	"github.com/google/uuid"
)

var (
	ErrRecordingExportRequest     = errors.New("invalid recording export request")
	ErrRecordingExportUnavailable = errors.New("recording export requires configured RustFS/S3 storage and ffmpeg")
	ErrRecordingExportCoverage    = errors.New("selected time range is not fully covered by retained video recordings")
)

const recordingExportMaxRangeMS = int64(24 * time.Hour / time.Millisecond)
const recordingExportURLTTLSeconds = int64(7 * 24 * 60 * 60)

// RecordingExport describes an independently stored video assembled from the
// selected range of closed recordings.
type RecordingExport struct {
	ExportID    string `json:"export_id"`
	StreamID    string `json:"stream_id"`
	StartWallMS int64  `json:"start_wall_ms"`
	EndWallMS   int64  `json:"end_wall_ms"`
	Filename    string `json:"filename"`
	SizeBytes   int64  `json:"size_bytes"`
	DownloadURL string `json:"download_url"`
	ExpiresAt   int64  `json:"expires_at"`
}

// ExportRecordingRange concatenates completed MP4 segments covering the full
// requested wall-clock interval and uploads a separate MP4 object to S3/RustFS.
// The selected interval must be no longer than 24 hours and may not cross a
// material recording gap.
func (r *Recorder) ExportRecordingRange(ctx context.Context, streamID string, startWallMS, endWallMS int64) (result RecordingExport, err error) {
	started := time.Now()
	callerCtx := ctx
	operationCanceled := false
	stage := "validate_request"
	segmentCount := 0
	logStreamID := streamID
	if !mediapath.ValidStreamID(logStreamID) {
		logStreamID = "<invalid>"
	}
	defer func() {
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(callerCtx.Err(), context.Canceled) && !operationCanceled {
			log.Printf("[recorder] operation=recording_export status=failed stream_id=%q stage=%s segment_count=%d elapsed_ms=%d reason=%s",
				logStreamID, stage, segmentCount, time.Since(started).Milliseconds(), observability.ErrorKind(err))
		}
	}()
	if !mediapath.ValidStreamID(streamID) || startWallMS <= 0 || endWallMS <= startWallMS || endWallMS-startWallMS > recordingExportMaxRangeMS || endWallMS > time.Now().Add(time.Minute).UnixMilli() {
		return RecordingExport{}, ErrRecordingExportRequest
	}
	stage = "check_availability"
	if !r.hasFFmpeg {
		return RecordingExport{}, ErrRecordingExportUnavailable
	}
	st, hasStorage := r.Storage().(storage.RecordingStorage)
	if !hasStorage || st.RecordingStorageID() == "" {
		return RecordingExport{}, ErrRecordingExportUnavailable
	}
	stage = "begin_operation"
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return RecordingExport{}, err
	}
	operationCtx := ctx
	defer func() {
		operationCanceled = errors.Is(operationCtx.Err(), context.Canceled)
		finish()
	}()

	// Serialize against retention cleanup so the chosen local/archive source
	// cannot disappear between indexing and being copied to the working folder.
	r.segmentFilesMu.RLock()
	defer r.segmentFilesMu.RUnlock()

	stage = "query_segments"
	segments, err := r.QuerySegments(streamID, startWallMS, endWallMS)
	if err != nil {
		return RecordingExport{}, fmt.Errorf("query recordings: %w", err)
	}
	segmentCount = len(segments)
	stage = "validate_coverage"
	videos := make([]Segment, 0, len(segments))
	for _, segment := range segments {
		if segment.Codec == "mjpeg-mock" || strings.EqualFold(filepath.Ext(segment.Path), ".jpg") || strings.EqualFold(filepath.Ext(segment.Path), ".jpeg") {
			continue
		}
		if !strings.EqualFold(filepath.Ext(segment.Path), ".mp4") {
			return RecordingExport{}, ErrRecordingExportCoverage
		}
		videos = append(videos, segment)
	}
	segmentCount = len(videos)
	sort.Slice(videos, func(i, j int) bool {
		if videos[i].StartWallMS == videos[j].StartWallMS {
			return videos[i].SegmentID < videos[j].SegmentID
		}
		return videos[i].StartWallMS < videos[j].StartWallMS
	})
	if len(videos) == 0 || videos[0].StartWallMS > startWallMS || videos[len(videos)-1].EndWallMS < endWallMS {
		return RecordingExport{}, ErrRecordingExportCoverage
	}
	cursor := startWallMS
	for _, segment := range videos {
		if segment.EndWallMS < cursor {
			continue
		}
		if segment.StartWallMS > cursor+1000 {
			return RecordingExport{}, ErrRecordingExportCoverage
		}
		if segment.EndWallMS > cursor {
			cursor = segment.EndWallMS
		}
	}
	if cursor < endWallMS {
		return RecordingExport{}, ErrRecordingExportCoverage
	}
	if err := ctx.Err(); err != nil {
		return RecordingExport{}, err
	}
	stage = "create_workspace"
	workDir, err := os.MkdirTemp(r.dataRoot(), "recording-range-export-")
	if err != nil {
		return RecordingExport{}, err
	}
	defer os.RemoveAll(workDir)

	stage = "read_recordings"
	var concatList strings.Builder
	for _, segment := range videos {
		if err := ctx.Err(); err != nil {
			return RecordingExport{}, err
		}
		filename, err := r.recordingExportFile(ctx, segment, workDir)
		if err != nil {
			return RecordingExport{}, fmt.Errorf("could not read a retained recording: %w", err)
		}
		writeRecordingConcatEntry(&concatList, filename)
	}
	outputFile := filepath.Join(workDir, "export.mp4")
	startOffset := float64(startWallMS-videos[0].StartWallMS) / 1000
	duration := float64(endWallMS-startWallMS) / 1000
	args := []string{"-y", "-loglevel", "error", "-f", "concat", "-safe", "0", "-protocol_whitelist", "pipe,file", "-i", "pipe:0",
		"-ss", fmt.Sprintf("%.3f", startOffset), "-t", fmt.Sprintf("%.3f", duration)}
	args = append(args, r.h264EncodingArgs()...)
	args = append(args, "-pix_fmt", "yuv420p", "-force_key_frames", "expr:gte(t,n_forced*2)",
		"-c:a", "aac", "-ac", "1", "-b:a", "96k", "-movflags", "+faststart", outputFile)
	stage = "assemble_video"
	cmd := exec.CommandContext(ctx, r.ffmpegBin, args...)
	cmd.Stdin = strings.NewReader(concatList.String())
	if err := cmd.Run(); err != nil {
		return RecordingExport{}, fmt.Errorf("could not assemble the selected recordings: %w", err)
	}
	stage = "open_output"
	output, err := os.Open(outputFile)
	if err != nil {
		return RecordingExport{}, err
	}
	defer output.Close()
	stage = "validate_output"
	info, err := output.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return RecordingExport{}, fmt.Errorf("assembled video is empty")
	}
	now := time.Now()
	exportID := uuid.NewString()
	filename := "export_" + now.Format("20060102_150405") + "_" + exportID[:8] + ".mp4"
	key := archivedMediaPath("videos/exports", streamID, filename, now)
	stage = "upload_export"
	object, err := st.PutRecording(ctx, key, output, info.Size())
	if err != nil || object.Key != key || object.Size != info.Size() || object.ETag == "" {
		if err != nil {
			return RecordingExport{}, fmt.Errorf("could not save export to RustFS/S3: %w", err)
		}
		return RecordingExport{}, fmt.Errorf("RustFS/S3 did not confirm the saved export")
	}
	var downloadURL string
	var expiresAt int64
	var ok bool
	stage = "sign_download_url"
	if signer, supportsDownload := st.(storage.DownloadURLSigner); supportsDownload {
		downloadURL, expiresAt, ok = signer.SignDownloadURL(key, filename, recordingExportURLTTLSeconds)
	} else {
		downloadURL, expiresAt, ok = st.SignURL(key, recordingExportURLTTLSeconds)
	}
	if !ok || downloadURL == "" {
		return RecordingExport{}, fmt.Errorf("could not create a RustFS/S3 download link")
	}
	return RecordingExport{ExportID: exportID, StreamID: streamID, StartWallMS: startWallMS, EndWallMS: endWallMS,
		Filename: path.Base(key), SizeBytes: info.Size(), DownloadURL: downloadURL, ExpiresAt: expiresAt}, nil
}

func writeRecordingConcatEntry(list *strings.Builder, filename string) {
	// A pipe has no parent directory. Use an explicit file protocol and quote
	// the absolute path using FFmpeg's concat escaping rules.
	list.WriteString("file 'file:")
	list.WriteString(strings.ReplaceAll(filepath.ToSlash(filename), "'", "'\\''"))
	list.WriteString("'\n")
}
