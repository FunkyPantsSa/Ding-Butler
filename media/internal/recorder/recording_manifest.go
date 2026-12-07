package recorder

import (
	"bufio"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/ding-butler/mi-butler/media/internal/observability"
	"github.com/google/uuid"
)

var (
	errRecordingStalled      = errors.New("ffmpeg did not close a recording segment before the deadline")
	errInvalidRecordingEntry = errors.New("invalid or missing closed recording segment")
)

const recordingManifestDir = ".recording-index"

type recordingManifest struct {
	path    string
	session string
	started time.Time
	offset  int64
	codec   string
}

func newRecordingManifest(dir, session string, started time.Time, codec string) recordingManifest {
	name := session + "_" + strconv.FormatInt(started.UnixMilli(), 10)
	if codec == "hevc" || codec == "mp4" {
		name += "_" + codec
	}
	name += ".csv"
	return recordingManifest{codec: codec, path: filepath.Join(dir, name), session: session, started: started}
}

func (r *Recorder) watchRecordingManifest(ctx context.Context, stop context.CancelFunc, cmd *exec.Cmd, streamID string, manifest recordingManifest, seconds int) (int, error) {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	progressAt := time.Now()
	var size int64
	closed := 0
	stalled, indexFailed := false, false
	index := func(indexCtx context.Context) error {
		count, err := r.readRecordingManifest(indexCtx, streamID, &manifest)
		closed += count
		if err != nil && !indexFailed {
			log.Printf("[recorder] segment index failed stream_id=%q reason=%s", streamID, observability.ErrorKind(err))
		}
		indexFailed = err != nil
		return err
	}
	for {
		select {
		case err := <-done:
			// Even on graceful service shutdown FFmpeg can publish a last segment.
			final, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			if index(final) == nil {
				removeRecordingManifest(manifest.path)
			}
			cancel()
			if stalled {
				err = errRecordingStalled
			}
			return closed, err
		case now := <-ticker.C:
			if ctx.Err() != nil || stalled {
				continue
			}
			if info, err := os.Lstat(manifest.path); err == nil && info.Size() > size {
				size, progressAt = info.Size(), now
			}
			if size > manifest.offset {
				read, cancel := context.WithTimeout(ctx, time.Second)
				_ = index(read)
				cancel()
			}
			if now.Sub(progressAt) >= max(20*time.Second, time.Duration(seconds)*2*time.Second+5*time.Second) {
				stalled = true
				stop()
			}
		}
	}
}

// FFmpeg appends a CSV entry after closing the corresponding MP4. Keep that
// ledger until SQL has observed every complete entry, including across restart.
func (r *Recorder) readRecordingManifest(ctx context.Context, streamID string, manifest *recordingManifest) (int, error) {
	file, err := os.Open(manifest.path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer file.Close()
	if _, err := file.Seek(manifest.offset, io.SeekStart); err != nil {
		return 0, err
	}
	reader := bufio.NewReader(file)
	closed := 0
	for ctx.Err() == nil {
		// FFmpeg's generated filenames contain no newlines. A partial line can
		// follow a hard kill and does not establish a closed segment.
		line, err := reader.ReadString('\n')
		if errors.Is(err, io.EOF) {
			return closed, nil
		}
		if err != nil {
			return closed, err
		}
		row := csv.NewReader(strings.NewReader(line))
		row.FieldsPerRecord = 3
		entry, err := row.Read()
		if err == nil && recordingSession(Segment{StreamID: streamID, Path: entry[0], Codec: "h264"}) == streamID+"/"+manifest.session {
			err = r.indexFFmpegSegment(ctx, streamID, filepath.Join(r.recordDir, streamID), manifest.started, entry, manifest.codec)
			if err != nil && !errors.Is(err, errInvalidRecordingEntry) {
				return closed, err
			}
			if err == nil {
				closed++
			}
		}
		manifest.offset += int64(len(line))
	}
	return closed, ctx.Err()
}

func removeRecordingManifest(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("[recorder] recording manifest cleanup failed reason=%s", observability.ErrorKind(err))
	}
}

func (r *Recorder) recoverRecordingManifests(ctx context.Context) error {
	root := filepath.Join(r.recordDir, recordingManifestDir)
	dirs, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var lastErr error
	for _, dir := range dirs {
		if !dir.IsDir() || !mediapath.ValidStreamID(dir.Name()) {
			continue
		}
		path := filepath.Join(root, dir.Name())
		files, err := os.ReadDir(path)
		if err != nil {
			lastErr = err
			continue
		}
		for _, file := range files {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			name := file.Name()
			if !file.Type().IsRegular() || !strings.HasSuffix(name, ".csv") {
				continue
			}
			session, started, ok := strings.Cut(strings.TrimSuffix(name, ".csv"), "_")
			id, idErr := uuid.Parse(session)
			codec := "h264"
			if ms, storedCodec, ok := strings.Cut(started, "_"); ok && (storedCodec == "hevc" || storedCodec == "mp4") {
				started, codec = ms, storedCodec
			}
			ms, msErr := strconv.ParseInt(started, 10, 64)
			if !ok || idErr != nil || id.String() != session || msErr != nil || ms <= 0 {
				continue
			}
			r.mu.Lock()
			_, active := r.activeRecordingSessions[dir.Name()+"/"+session]
			r.mu.Unlock()
			if active {
				continue
			}
			manifest := recordingManifest{codec: codec, path: filepath.Join(path, file.Name()), session: session, started: time.UnixMilli(ms)}
			if _, err := r.readRecordingManifest(ctx, dir.Name(), &manifest); err != nil {
				lastErr = err
				continue
			}
			removeRecordingManifest(manifest.path)
		}
	}
	return lastErr
}
