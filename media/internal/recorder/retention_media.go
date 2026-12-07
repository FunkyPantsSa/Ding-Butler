package recorder

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/ding-butler/mi-butler/media/internal/storage"
	"github.com/google/uuid"
)

type retentionRecording struct {
	Segment Segment
	Archive *segmentArchive
	Local   *storage.RetentionObject
}

type retentionMediaItem struct {
	kind, key, payload string
}

type retentionMediaResult struct {
	state, reason           string
	local, remote           int
	localBytes, remoteBytes int64
}

func (r *Recorder) retentionStorage() (string, *storage.S3Storage, error) {
	localID, err := storage.LocalRetentionID(r.dataRoot())
	if err != nil {
		return "", nil, err
	}
	host, err := os.Hostname()
	if err != nil {
		return "", nil, err
	}
	id := host + "/" + localID
	switch st := r.Storage().(type) {
	case nil, *storage.LocalStorage:
		return id, nil, nil
	case *storage.S3Storage:
		return id + "/" + st.RecordingStorageID(), st, nil
	default:
		return "", nil, storage.ErrAdminUnavailable
	}
}

func (r *Recorder) planRetentionMedia(ctx context.Context, job *RetentionJob, remote *storage.S3Storage) error {
	if err := r.planRetentionRecordings(ctx, job, remote); err != nil {
		return err
	}
	if err := storage.WalkLocalRetention(ctx, r.dataRoot(), func(object storage.RetentionObject) error {
		return r.planRetentionObject(ctx, job, object, false, nil)
	}); err != nil {
		return fmt.Errorf("scan local media: %w", err)
	}
	if remote != nil {
		if err := remote.WalkRetention(ctx, func(object storage.RetentionObject) error {
			return r.planRetentionObject(ctx, job, object, true, remote)
		}); err != nil {
			return fmt.Errorf("scan RustFS: %w", err)
		}
	}
	return nil
}

func (r *Recorder) planRetentionRecordings(ctx context.Context, job *RetentionJob, remote *storage.S3Storage) error {
	candidates, protected, _, err := r.recordingCandidatesProjected(ctx, "", job.BeforeMS, true, job.ID)
	if err != nil {
		return err
	}
	job.Database.Protected += int64(protected)
	for _, c := range candidates {
		if c.archive != nil && remote != nil {
			allowed, err := remote.RetentionVersionSafe(ctx, c.archive.ObjectKey, c.archive.VersionID)
			if err != nil {
				return err
			}
			if !allowed {
				job.Database.Protected++
				job.RustFS.Protected++
				continue
			}
		}
		item := retentionRecording{Segment: c.Segment, Archive: c.archive}
		local, err := storage.LocalRetentionObject(r.dataRoot(), c.Path)
		if err == nil {
			item.Local = &local
			job.Local.Candidates++
			job.Local.Bytes += local.Size
		} else if errors.Is(err, storage.ErrObjectChanged) {
			job.Local.Protected++
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if c.archive != nil {
			job.RustFS.Candidates++
			job.RustFS.Bytes += c.archive.SizeBytes
		}
		job.Database.Candidates++
		if err := r.addRetentionItem(ctx, r.db, job.ID, "recording", c.SegmentID, item); err != nil {
			return err
		}
	}
	return nil
}

func isRetentionScratch(key string) bool {
	parts := strings.Split(key, "/")
	if len(parts) < 2 {
		return false
	}
	if strings.HasPrefix(parts[0], "recording-export-") || strings.HasPrefix(parts[0], "recording-range-export-") {
		return true
	}
	if strings.HasPrefix(key, "tmp/clip-concat/") && strings.HasSuffix(key, "_concat.txt") {
		return true
	}
	name := path.Base(key)
	if strings.HasPrefix(name, ".media-") && strings.HasSuffix(name, ".tmp") &&
		(parts[0] == "images" || parts[0] == "basemaps" || strings.HasPrefix(key, "videos/clips/")) {
		return true
	}
	ext := path.Ext(name)
	stem := strings.TrimSuffix(key, ext)
	if strings.HasSuffix(stem, ".tmp") && storage.IsArchivableMedia(strings.TrimSuffix(stem, ".tmp")+ext) {
		return true
	}
	return len(parts) >= 4 && parts[0] == "segments" && strings.HasPrefix(parts[2], ".consolidate-")
}

func retentionRecordingName(key string) bool {
	base := path.Base(key)
	ext := path.Ext(base)
	if ext != ".mp4" && ext != ".jpg" && ext != ".jpeg" {
		return false
	}
	stem := strings.TrimSuffix(base, ext)
	if _, err := uuid.Parse(stem); err == nil {
		return true
	}
	return recordingSessionPattern.MatchString(base) || strings.HasPrefix(stem, "seg_") && retentionFilenameTime(stem) > 0 || isLegacyRecordingName(stem)
}

func isLegacyRecordingName(stem string) bool {
	if strings.HasPrefix(stem, "recording_") {
		_, err := uuid.Parse(strings.TrimPrefix(stem, "recording_"))
		return err == nil
	}
	parts := strings.Split(stem, "_")
	if len(parts) < 4 || parts[0] != "seg" || len(parts[len(parts)-2]) != 13 {
		return false
	}
	_, err := uuid.Parse(parts[len(parts)-1])
	return err == nil
}

func retentionFilenameTime(key string) int64 {
	parts := strings.SplitN(path.Base(key), "_", 3)
	if len(parts) != 3 || len(parts[1]) != 13 {
		return 0
	}
	switch parts[0] {
	case "snap", "clip", "seg":
		value, _ := strconv.ParseInt(parts[1], 10, 64)
		return value
	}
	return 0
}

func (r *Recorder) retentionActiveSegment(key string) bool {
	if path.Dir(path.Dir(key)) != filepath.Base(r.recordDir) {
		return false
	}
	name := recordingSessionPattern.FindStringSubmatch(path.Base(key))
	if len(name) != 2 {
		return false
	}
	session := path.Base(path.Dir(key)) + "/" + name[1]
	r.mu.Lock()
	defer r.mu.Unlock()
	_, active := r.activeRecordingSessions[session]
	return active
}

func (r *Recorder) planRetentionObject(ctx context.Context, job *RetentionJob, object storage.RetentionObject, s3 bool, remote *storage.S3Storage) error {
	scratch := !s3 && isRetentionScratch(object.Key)
	if !scratch && !mediapath.Valid(object.Key) {
		return nil
	}
	kind := storage.RetentionMediaKind(object.Key)
	if kind == "" && !scratch || !scratch && (kind == "recording" || kind == "segment") && !retentionRecordingName(object.Key) {
		return nil
	}
	// Indexed recordings are handled exactly once by the recording worker.
	// A direct-key legacy reference is also checked before removing an orphan.
	protected, capturedAt, err := r.retentionPathFacts(ctx, r.db, object.Key, job.ID, job.BeforeMS)
	if err != nil {
		return err
	}
	if kind == "recording" || kind == "segment" && !scratch {
		var indexed bool
		err := r.db.QueryRowContext(ctx, r.bind(`SELECT EXISTS (SELECT 1 FROM segments WHERE path=?) OR EXISTS (SELECT 1 FROM segment_archives WHERE object_key=?)`), object.Key, object.Key).Scan(&indexed)
		if err != nil || indexed {
			return err
		}
	}
	if capturedAt == 0 && !scratch && (kind == "snapshot" || kind == "event" || kind == "clip") {
		capturedAt = retentionFilenameTime(object.Key)
	}
	if capturedAt == 0 {
		capturedAt = object.ModifiedMS()
	}
	if capturedAt <= 0 || capturedAt >= job.BeforeMS {
		return nil
	}
	totals, area := &job.Local, "local"
	if s3 {
		totals, area = &job.RustFS, "rustfs"
	}
	if protected || !s3 && kind == "segment" && !scratch && r.retentionActiveSegment(object.Key) {
		totals.Protected++
		return nil
	}
	if s3 {
		// LIST omits the version ID. Capture the current version and verify
		// the key did not change between LIST and HEAD before it can be confirmed.
		// HEAD uses an HTTP date with one-second precision.
		current, err := remote.RetentionObject(ctx, object.Key)
		if errors.Is(err, os.ErrNotExist) || err == nil && (object.ETag != current.ETag || object.Size != current.Size || object.ModifiedMS()/1000 != current.ModifiedMS()/1000) {
			totals.Protected++
			return nil
		}
		if err != nil {
			return err
		}
		allowed, err := remote.RetentionVersionSafe(ctx, current.Key, current.Version)
		if err != nil {
			return err
		}
		if !allowed {
			totals.Protected++
			return nil
		}
		object = current
	}
	totals.Candidates++
	totals.Bytes += object.Size
	return r.addRetentionItem(ctx, r.db, job.ID, area, object.Key, object)
}

func (r *Recorder) runRetentionMedia(ctx context.Context, job RetentionJob) error {
	id, remote, err := r.retentionStorage()
	if err != nil || id != job.storageID {
		return ErrRetentionPreview
	}
	for _, kind := range []string{"recording", "local", "rustfs"} {
		for {
			var item retentionMediaItem
			item.kind = kind
			attempt, cancel := context.WithTimeout(ctx, recordingCleanupJobObjectTime)
			err := r.db.QueryRowContext(attempt, r.bind(`SELECT item_key,payload FROM retention_cleanup_items
 WHERE job_id=? AND kind=? AND status='pending' ORDER BY item_key LIMIT 1`), job.ID, kind).Scan(&item.key, &item.payload)
			if errors.Is(err, sql.ErrNoRows) {
				cancel()
				break
			}
			if err == nil {
				err = r.runRetentionMediaItem(attempt, job, item, remote)
			}
			cancel()
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Recorder) runRetentionMediaItem(ctx context.Context, job RetentionJob, item retentionMediaItem, remote *storage.S3Storage) error {
	if item.kind == "recording" {
		return r.runRetentionRecording(ctx, job, item)
	}
	var object storage.RetentionObject
	if err := json.Unmarshal([]byte(item.payload), &object); err != nil || item.key != object.Key {
		return errors.New("invalid saved retention object")
	}
	if item.kind == "local" {
		if err := r.lockRecordingCleanupFiles(ctx, true); err != nil {
			return err
		}
		defer r.segmentFilesMu.Unlock()
	}
	tx, err := r.beginRetentionBatch(ctx, job.ID, job.owner)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	protected, _, err := r.retentionPathFacts(ctx, tx, object.Key, "", job.BeforeMS)
	if err != nil {
		return err
	}
	result := retentionMediaResult{state: "skipped", reason: "protected"}
	if !protected && !(item.kind == "local" && storage.RetentionMediaKind(object.Key) == "segment" && !isRetentionScratch(object.Key) && r.retentionActiveSegment(object.Key)) {
		result = r.removeRetentionObject(ctx, item.kind, object, remote)
	}
	if err := r.saveRetentionMediaItem(ctx, tx, job.ID, item, result); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Recorder) removeRetentionObject(ctx context.Context, kind string, object storage.RetentionObject, remote *storage.S3Storage) retentionMediaResult {
	var err error
	result := retentionMediaResult{state: "deleted"}
	if kind == "local" {
		err = storage.RemoveLocalRetentionObject(r.dataRoot(), object)
		result.local, result.localBytes = 1, object.Size
	} else if remote != nil {
		objectCtx, cancel := context.WithTimeout(ctx, recordingCleanupObjectTimeout)
		defer cancel()
		err = remote.RemoveRetentionObject(objectCtx, object)
		result.remote, result.remoteBytes = 1, object.Size
	} else {
		err = storage.ErrAdminUnavailable
	}
	switch {
	case err == nil:
		return result
	case errors.Is(err, os.ErrNotExist):
		return retentionMediaResult{state: "skipped", reason: "already_missing"}
	case errors.Is(err, storage.ErrObjectChanged):
		return retentionMediaResult{state: "skipped", reason: "changed"}
	default:
		return retentionMediaResult{state: "failed", reason: "storage_error"}
	}
}

func (r *Recorder) runRetentionRecording(ctx context.Context, job RetentionJob, item retentionMediaItem) error {
	var plan retentionRecording
	if err := json.Unmarshal([]byte(item.payload), &plan); err != nil || plan.Segment.SegmentID != item.key {
		return errors.New("invalid saved recording candidate")
	}
	candidate := recordingCandidate{Segment: plan.Segment, archive: plan.Archive, retentionLocal: plan.Local}
	if a := plan.Archive; a != nil {
		candidate.remote = &storage.RecordingObject{Key: a.ObjectKey, Size: a.SizeBytes, ETag: a.ETag, VersionID: a.VersionID}
	}
	execution := &recordingCleanupJobExecution{id: job.ID, owner: job.owner, retention: true}
	result, err := r.cleanupRecordingBatchForJob(ctx, "", job.BeforeMS, []recordingCandidate{candidate}, time.Time{}, execution)
	if err != nil {
		return err
	}
	outcome := retentionMediaResult{state: "skipped", reason: "protected_or_changed"}
	if result.DeletedCount > 0 {
		outcome = retentionMediaResult{state: "deleted", local: result.localDeleted, remote: result.remoteDeleted, localBytes: result.localBytes, remoteBytes: result.remoteBytes}
	} else if result.FailedCount > 0 {
		outcome = retentionMediaResult{state: "failed", reason: "storage_error"}
	}
	// A crash after the recording transaction leaves the manifest item
	// pending. On resume the index/identity checks make that replay safe.
	tx, err := r.beginRetentionBatch(ctx, job.ID, job.owner)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := r.saveRetentionMediaItem(ctx, tx, job.ID, item, outcome); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Recorder) saveRetentionMediaItem(ctx context.Context, tx *sql.Tx, id string, item retentionMediaItem, result retentionMediaResult) error {
	_, err := tx.ExecContext(ctx, r.bind(`UPDATE retention_cleanup_items SET status=?,reason=?,local_deleted=?,remote_deleted=?,local_bytes=?,remote_bytes=?
 WHERE job_id=? AND kind=? AND item_key=? AND status='pending'`), result.state, result.reason, result.local, result.remote, result.localBytes, result.remoteBytes, id, item.kind, item.key)
	return err
}
