package recorder

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/google/uuid"
)

const patrolControlSchema = `CREATE TABLE IF NOT EXISTS patrol_control (
 device_key TEXT PRIMARY KEY, owner TEXT NOT NULL DEFAULT '', epoch INTEGER NOT NULL DEFAULT 0,
 lease_until INTEGER NOT NULL DEFAULT 0, manual_at INTEGER NOT NULL DEFAULT 0
);`

type PatrolCommand struct {
	RunID   string `json:"run_id,omitempty"`
	Epoch   int64  `json:"epoch,omitempty"`
	Ordinal int    `json:"ordinal"`
}

func (r *Recorder) PatrolCommandAllowed(ctx context.Context, device, streamID string, command PatrolCommand, capture bool) bool {
	var allowed bool
	err := r.db.QueryRowContext(ctx, r.bind(`SELECT EXISTS(
	 SELECT 1 FROM patrol_control c JOIN patrol_runs r ON r.id=c.owner
	 WHERE c.device_key=? AND c.owner=? AND c.epoch=? AND c.lease_until>? AND r.stream_id=? AND r.epoch=c.epoch
	  AND r.current_ordinal=? AND (r.phase='returning' AND r.current_ordinal=-1 OR
	   r.phase='capturing' AND (r.stop_requested=0 OR ?=1)))`),
		device, command.RunID, command.Epoch, time.Now().UnixMilli(), streamID, command.Ordinal, patrolFlag(capture)).Scan(&allowed)
	return err == nil && allowed
}

func patrolFlag(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (r *Recorder) TakeOverPatrol(ctx context.Context, device string) (int64, error) {
	now := time.Now()
	var epoch int64
	err := r.db.QueryRowContext(ctx, r.bind(`INSERT INTO patrol_control(device_key,owner,epoch,lease_until,manual_at)
	 VALUES(?,'manual',1,?,?) ON CONFLICT(device_key) DO UPDATE SET owner='manual',epoch=patrol_control.epoch+1,
	 lease_until=excluded.lease_until,manual_at=excluded.manual_at RETURNING epoch`),
		device, now.Add(30*time.Second).UnixMilli(), now.UnixMilli()).Scan(&epoch)
	return epoch, err
}

func (r *Recorder) ManualPatrolAllowed(ctx context.Context, device string, epoch int64) bool {
	var allowed bool
	err := r.db.QueryRowContext(ctx, r.bind(`SELECT EXISTS(SELECT 1 FROM patrol_control WHERE device_key=? AND owner='manual' AND epoch=? AND lease_until>?)`),
		device, epoch, time.Now().UnixMilli()).Scan(&allowed)
	return err == nil && allowed
}

type PatrolFrame struct {
	Source     string `json:"source"`
	Session    string `json:"session"`
	Sequence   int64  `json:"sequence"`
	CapturedAt int64  `json:"captured_at"`
	TimeSource string `json:"time_source"`
	JPEG       []byte `json:"jpeg,omitempty"`
}

var ErrNoPatrolFrames = errors.New("no fresh patrol frames")

// Track the first decoded keyframe explicitly. FFmpeg 6 can initialize
// prev_selected_n to zero before any output, letting inter frames through.
const patrolKeyframeFilter = `select=st(0\,max(eq(key\,1)\,if(n\,ld(0)\,0)))`

// Each attempt opens a new relay decoder after settling and waits for a
// keyframe before starting the sampling window.
func (r *Recorder) PatrolFrames(ctx context.Context, source string) ([]PatrolFrame, error) {
	if !r.hasFFmpeg || !(strings.HasPrefix(source, "rtsp://") || strings.HasPrefix(source, "rtsps://")) {
		return nil, ErrNoPatrolFrames
	}
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	ctx, cancel := context.WithTimeout(ctx, 14*time.Second)
	defer cancel()

	// A new RTSP subscriber can receive HEVC inter frames before their
	// references. FFmpeg can conceal those as gray blocks and still encode
	// a valid JPEG. Keep probe packets and open the output at a decoded
	// keyframe, then let the sampler observe later frames in that GOP.
	cmd := exec.CommandContext(ctx, r.ffmpegBin, "-nostdin", "-hide_banner", "-loglevel", "error",
		"-rtsp_transport", "tcp", "-fflags", "+discardcorrupt", "-err_detect", "explode", "-analyzeduration", "1000000",
		"-probesize", "524288", "-threads", "1", "-i", source,
		"-map", "0:v:0", "-an", "-sn", "-dn", "-vf", patrolKeyframeFilter,
		"-fps_mode", "passthrough", "-threads", "1", "-c:v", "mjpeg", "-q:v", "3",
		"-f", "mpjpeg", "-boundary_tag", "patrolframe", "pipe:1")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, ErrNoPatrolFrames
	}
	if err := cmd.Start(); err != nil {
		return nil, ErrNoPatrolFrames
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	return readPatrolFrames(multipart.NewReader(pipe, "patrolframe"), time.Now)
}

func readPatrolFrames(reader *multipart.Reader, now func() time.Time) ([]PatrolFrame, error) {
	var frames []PatrolFrame
	var last time.Time
	session := uuid.NewString()
	for seq := int64(1); len(frames) < 3; seq++ {
		part, err := reader.NextPart()
		if err != nil {
			return nil, ErrNoPatrolFrames
		}
		data, err := io.ReadAll(io.LimitReader(part, maxSnapshotBytes+1))
		if err != nil || len(data) > maxSnapshotBytes {
			return nil, ErrNoPatrolFrames
		}
		at := now()
		if seq == 1 {
			last = at
			continue
		}
		if at.Sub(last) < 350*time.Millisecond || !validJPEG(data, false) {
			continue
		}
		last = at
		frames = append(frames, PatrolFrame{
			Source: "relay_ffmpeg", Session: session, Sequence: seq,
			CapturedAt: at.UnixMilli(), TimeSource: "decoder_receive", JPEG: data,
		})
	}
	return frames, nil
}

func (r *Recorder) SavePatrolFrame(ctx context.Context, device, streamID string, command PatrolCommand, started int64, frame PatrolFrame, metadata json.RawMessage) error {
	if !mediapath.ValidStreamID(streamID) || !strings.HasPrefix(command.RunID, "patrol_") || command.Ordinal < -1 || command.Ordinal > 31 ||
		frame.Source != "relay_ffmpeg" || frame.TimeSource != "decoder_receive" || frame.Sequence < 4 || frame.CapturedAt < started ||
		frame.CapturedAt > time.Now().UnixMilli() || len(frame.JPEG) > maxSnapshotBytes || !validJPEG(frame.JPEG, true) ||
		!json.Valid(metadata) || len(metadata) > 8192 {
		return errors.New("invalid patrol frame")
	}
	if _, err := uuid.Parse(strings.TrimPrefix(command.RunID, "patrol_")); err != nil {
		return err
	}
	if _, err := uuid.Parse(frame.Session); err != nil {
		return err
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

	ref := fmt.Sprintf("%s_%d", command.RunID, command.Ordinal+1)
	var exists bool
	if err := r.db.QueryRowContext(ctx, r.bind(`SELECT EXISTS(SELECT 1 FROM patrol_captures WHERE ref_id=?)`), ref).Scan(&exists); err != nil || exists {
		return err
	}
	if !r.PatrolCommandAllowed(ctx, device, streamID, command, true) {
		return errors.New("patrol control lost")
	}
	key := archivedMediaPath("images/patrol", streamID, ref+".jpg", time.UnixMilli(started))
	// A file may survive a crash before its SQL commit. Replace only an
	// unpublished local file when a retry has a different capture.
	if err := r.writeMediaBytes(ctx, key, frame.JPEG); err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Lock the ownership row in the commit transaction. An archive that
	// arrives after stop recovery/manual takeover is an unreferenced file.
	res, err := tx.ExecContext(ctx, r.bind(`UPDATE patrol_control SET epoch=epoch WHERE device_key=?
	 AND owner=? AND epoch=? AND lease_until>? AND EXISTS(SELECT 1 FROM patrol_runs
	  WHERE id=? AND stream_id=? AND phase IN ('capturing','returning') AND current_ordinal=?)`),
		device, command.RunID, command.Epoch, time.Now().UnixMilli(), command.RunID, streamID, command.Ordinal)
	if err != nil {
		return err
	}
	if count, err := res.RowsAffected(); err != nil || count != 1 {
		return errors.New("patrol control lost before archive commit")
	}
	if _, err := tx.ExecContext(ctx, r.bind(`INSERT INTO media_refs(ref_id,stream_id,kind,path,start_wall_ms,end_wall_ms,created_at)
	 VALUES(?,?,'patrol_protected',?,?,?,?) ON CONFLICT(ref_id) DO NOTHING`),
		ref, streamID, key, frame.CapturedAt, frame.CapturedAt, frame.CapturedAt); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, r.bind(`INSERT INTO patrol_captures(ref_id,metadata) VALUES(?,?) ON CONFLICT(ref_id) DO NOTHING`), ref, string(metadata)); err != nil {
		return err
	}
	return tx.Commit()
}

// ReadPatrolImage only resolves a durable reference. The archive implementation
// can stage the same path in local storage and in the configured remote bucket.
func (r *Recorder) ReadPatrolImage(ctx context.Context, stream, ref string) ([]byte, error) {
	var key string
	err := r.db.QueryRowContext(ctx, r.bind(`SELECT path FROM media_refs WHERE ref_id=? AND stream_id=? AND kind IN
	 ('patrol','patrol_protected','calibration','snapshot')`), ref, stream).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, os.ErrNotExist
	}
	if err != nil || !mediapath.Valid(key) {
		return nil, errors.New("invalid patrol media reference")
	}
	if ext := strings.ToLower(path.Ext(key)); ext != ".jpg" && ext != ".jpeg" && ext != ".png" {
		return nil, errors.New("invalid patrol image type")
	}
	root, err := os.OpenRoot(r.dataRoot())
	if err == nil {
		defer root.Close()
		if file, err := root.Open(key); err == nil {
			defer file.Close()
			return readPatrolImageBytes(file)
		}
	}
	st := r.Storage()
	if st == nil {
		return nil, os.ErrNotExist
	}
	link, _, ok := st.SignURL(key, 30)
	if !ok {
		return nil, os.ErrNotExist
	}
	return fetchPatrolImage(ctx, link)
}

func readPatrolImageBytes(reader io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maxSnapshotBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxSnapshotBytes {
		return nil, errors.New("invalid patrol image size")
	}
	return data, nil
}

func (r *Recorder) ReleaseManualPatrol(ctx context.Context, device string, epoch int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_, _ = r.db.ExecContext(ctx, r.bind(`UPDATE patrol_control SET owner='',lease_until=0 WHERE device_key=? AND owner='manual' AND epoch=?`), device, epoch)
}

func fetchPatrolImage(ctx context.Context, link string) ([]byte, error) {
	target, err := url.Parse(link)
	if err != nil || target.Host == "" || target.User != nil || (target.Scheme != "http" && target.Scheme != "https") {
		return nil, os.ErrNotExist
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, os.ErrNotExist
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("patrol media unavailable")
	}
	return readPatrolImageBytes(resp.Body)
}
