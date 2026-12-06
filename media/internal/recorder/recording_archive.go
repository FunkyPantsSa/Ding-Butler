package recorder

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"path/filepath"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/observability"
	"github.com/ding-butler/mi-butler/media/internal/storage"
)

var ErrRecordingArchiveUnavailable = errors.New("recording object storage is not configured")
var ErrRecordingArchiveBusy = errors.New("recording archive batch is already running")

type segmentArchive struct {
	SegmentID, StorageID, ObjectKey string
	SizeBytes                       int64
	ETag, VersionID                 string
	ArchivedAt                      int64
}

type RecordingStorageStatus struct {
	StorageMode          string `json:"storage_mode"`
	ArchiveRetentionDays int    `json:"archive_retention_days"`
	RecordingCachePolicy
	ArchivedCount    int64  `json:"archived_count"`
	PendingCount     int64  `json:"pending_count"`
	UnavailableCount int64  `json:"unavailable_count"`
	ArchivedBytes    int64  `json:"archived_bytes"`
	LastUploadError  string `json:"last_upload_error,omitempty"`
}

type RecordingArchiveResult struct {
	UploadedCount int   `json:"uploaded_count"`
	FailedCount   int   `json:"failed_count"`
	PendingCount  int64 `json:"pending_count"`
	Partial       bool  `json:"partial"`
}

func (r *Recorder) SetArchiveRetainDays(days int) {
	if days < 1 || days > 3650 {
		days = 7
	}
	r.mu.Lock()
	r.archiveRetainDays = days
	r.mu.Unlock()
}

func (r *Recorder) recordingArchive(ctx context.Context, id string) (*segmentArchive, error) {
	var a segmentArchive
	err := r.db.QueryRowContext(ctx, r.bind(`SELECT segment_id, storage_id, object_key, size_bytes, etag, version_id, archived_at FROM segment_archives WHERE segment_id = ?`), id).Scan(&a.SegmentID, &a.StorageID, &a.ObjectKey, &a.SizeBytes, &a.ETag, &a.VersionID, &a.ArchivedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &a, err
}

func (r *Recorder) RecordingStorageStatus(ctx context.Context) (RecordingStorageStatus, error) {
	r.mu.Lock()
	days := r.archiveRetainDays
	r.mu.Unlock()
	result := RecordingStorageStatus{StorageMode: "local", ArchiveRetentionDays: days}
	minutes, err := r.recordingCacheMinutes(ctx, r.db)
	if err != nil {
		return result, err
	}
	policy, err := r.RetentionPolicy(ctx)
	if err != nil {
		return result, err
	}
	result.RecordingCachePolicy = RecordingCachePolicy{LocalCacheMinutes: minutes, ManagedByUnified: policy.Enabled}
	identity := ""
	if st, ok := r.Storage().(storage.RecordingStorage); ok {
		result.StorageMode = "s3"
		identity = st.RecordingStorageID()
	}
	err = r.db.QueryRowContext(ctx, r.bind(`SELECT
 COALESCE(SUM(CASE WHEN a.storage_id = ? THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN a.segment_id IS NULL THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN a.segment_id IS NOT NULL AND a.storage_id <> ? THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN a.storage_id = ? THEN a.size_bytes ELSE 0 END),0)
 FROM segments g LEFT JOIN segment_archives a ON a.segment_id = g.segment_id
 WHERE NOT EXISTS (SELECT 1 FROM segment_compaction_sources c WHERE c.source_id = g.segment_id)`), identity, identity, identity).Scan(&result.ArchivedCount, &result.PendingCount, &result.UnavailableCount, &result.ArchivedBytes)
	if err != nil {
		return result, err
	}
	var message string
	err = r.db.QueryRowContext(ctx, `SELECT last_error FROM segment_archive_attempts ORDER BY attempted_at DESC LIMIT 1`).Scan(&message)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return result, err
	}
	if message != "" {
		result.LastUploadError = message
	}
	return result, nil
}

func (r *Recorder) wakeRecordingArchiver() {
	if r.archiveWake != nil {
		select {
		case r.archiveWake <- struct{}{}:
		default:
		}
	}
}

// A persisted pending segment is the upload queue, including recordings made
// before S3 was enabled. A failed upload never makes its local source expendable.
func (r *Recorder) StartRecordingArchiver(ctx context.Context) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.workers.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.workers.Done()
		_, remote := r.Storage().(storage.RecordingStorage)
		r.mu.Lock()
		days := r.archiveRetainDays
		r.mu.Unlock()
		log.Printf("[recorder] archiver started remote_storage=%t archive_retain_days=%d", remote, days)
		defer log.Printf("[recorder] archiver stopped")
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		var lastRecovery time.Time
		for {
			// Keep fresh short segments playable, then consolidate closed groups
			// before uploading. Stream-copying never adds a second video encoder.
			batchCtx, cancel := context.WithTimeout(r.shutdownCtx, 55*time.Second)
			stop := context.AfterFunc(ctx, cancel)
			now := time.Now()
			if now.Sub(lastRecovery) >= 15*time.Second {
				lastRecovery = now
				if err := r.recoverRecordingManifests(batchCtx); err != nil && batchCtx.Err() == nil {
					log.Printf("[recorder] recording index recovery failed reason=%s", observability.ErrorKind(err))
				}
			}
			if _, err := r.compactRecordingBatch(batchCtx, time.Now()); err != nil && batchCtx.Err() == nil {
				log.Printf("[recorder] recording consolidation failed reason=%s", observability.ErrorKind(err))
			}
			if err := r.cleanupCompactedSources(batchCtx, time.Now()); err != nil && batchCtx.Err() == nil {
				log.Printf("[recorder] consolidated source cleanup failed reason=%s", observability.ErrorKind(err))
			}
			stop()
			cancel()
			if _, ok := r.Storage().(storage.RecordingStorage); ok {
				batchCtx, cancel := context.WithTimeout(r.shutdownCtx, 55*time.Second)
				stop := context.AfterFunc(ctx, cancel)
				result, err := r.ArchivePendingRecordings(batchCtx, 100)
				stop()
				cancel()
				if err != nil && !errors.Is(err, ErrRecordingArchiveBusy) && ctx.Err() == nil && r.shutdownCtx.Err() == nil {
					log.Printf("[recorder] recording archive batch failed reason=%s", observability.ErrorKind(err))
				}
				if result.FailedCount > 0 {
					log.Printf("[recorder] %d recordings could not be archived; local copies retained", result.FailedCount)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-r.shutdownCtx.Done():
				return
			case <-ticker.C:
			case <-r.archiveWake:
			}
		}
	}()
}

func (r *Recorder) ArchivePendingRecordings(ctx context.Context, limit int) (RecordingArchiveResult, error) {
	result := RecordingArchiveResult{}
	st, ok := r.Storage().(storage.RecordingStorage)
	if !ok {
		return result, ErrRecordingArchiveUnavailable
	}
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return result, err
	}
	defer finish()
	if !r.archiveMu.TryLock() {
		return result, ErrRecordingArchiveBusy
	}
	defer r.archiveMu.Unlock()
	if limit < 1 || limit > 100 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, r.bind(`SELECT g.segment_id,g.stream_id,g.path,g.start_pts,g.end_pts,g.start_wall_ms,g.end_wall_ms,g.codec
 FROM segments g LEFT JOIN segment_archives a ON a.segment_id=g.segment_id LEFT JOIN segment_archive_attempts f ON f.segment_id=g.segment_id
 WHERE a.segment_id IS NULL AND NOT EXISTS (SELECT 1 FROM segment_compaction_sources c WHERE c.source_id=g.segment_id)
 ORDER BY COALESCE(f.attempted_at,0),g.end_wall_ms,g.segment_id LIMIT 4096`))
	if err != nil {
		return result, err
	}
	var pending []Segment
	now := time.Now()
	for rows.Next() {
		var s Segment
		if err = rows.Scan(&s.SegmentID, &s.StreamID, &s.Path, &s.StartPTS, &s.EndPTS, &s.StartWallMS, &s.EndWallMS, &s.Codec); err != nil {
			rows.Close()
			return result, err
		}
		// Waiting fresh segments must not consume the upload batch and starve
		// a completed recording from another stream behind them in the queue.
		if !r.deferShortRecordingArchive(s, now) {
			pending = append(pending, s)
			if len(pending) >= limit {
				break
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return result, err
	}
	for _, seg := range pending {
		if ctx.Err() != nil {
			result.Partial = true
			break
		}
		if err := r.archiveRecording(ctx, st, seg); err != nil {
			result.FailedCount++
			if result.FailedCount == 1 && ctx.Err() == nil {
				log.Printf("[recorder] recording archive failed stream_id=%q reason=%s local_copy_retained=true", seg.StreamID, observability.ErrorKind(err))
			}
			// Error text exposed by status is deliberately independent of SDK errors,
			// which may contain private bucket endpoints or signed request details.
			_, _ = r.db.ExecContext(ctx, r.bind(`INSERT INTO segment_archive_attempts(segment_id,attempted_at,last_error) SELECT ?,?,? WHERE EXISTS(SELECT 1 FROM segments WHERE segment_id=?) ON CONFLICT(segment_id) DO UPDATE SET attempted_at=excluded.attempted_at,last_error=excluded.last_error`), seg.SegmentID, time.Now().UnixMilli(), "录像归档失败；本地文件仍保留，请检查对象存储连接、权限及文件后重试。", seg.SegmentID)
		} else {
			result.UploadedCount++
			_, _ = r.db.ExecContext(ctx, r.bind(`DELETE FROM segment_archive_attempts WHERE segment_id=?`), seg.SegmentID)
		}
	}
	status, statusErr := r.RecordingStorageStatus(ctx)
	if statusErr != nil {
		if ctx.Err() != nil {
			result.Partial = true
			return result, nil
		}
		return result, statusErr
	}
	result.PendingCount = status.PendingCount
	result.Partial = result.Partial || result.PendingCount > 0 || result.FailedCount > 0
	return result, nil
}

func (r *Recorder) archiveRecording(ctx context.Context, st storage.RecordingStorage, seg Segment) error {
	r.segmentFilesMu.RLock()
	defer r.segmentFilesMu.RUnlock()
	if !r.validRecordingPath(seg) {
		return fmt.Errorf("invalid recording path")
	}
	key := archivedMediaPath("videos/recordings", seg.StreamID, path.Base(seg.Path), time.UnixMilli(seg.StartWallMS))
	root, err := os.OpenRoot(r.dataRoot())
	if err != nil {
		return err
	}
	defer root.Close()
	file, err := root.Open(seg.Path)
	if err != nil {
		return err
	}
	defer file.Close()
	before, err := file.Stat()
	if err != nil {
		return err
	}
	if !before.Mode().IsRegular() || before.Size() <= 0 {
		return fmt.Errorf("recording is not a closed regular file")
	}
	object, err := st.StatRecording(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		object, err = st.PutRecording(ctx, key, file, before.Size())
	}
	if err != nil {
		return err
	}
	if object.Key != key || object.Size != before.Size() || object.ETag == "" {
		return fmt.Errorf("recording archive size or identity mismatch")
	}
	after, err := file.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return fmt.Errorf("recording changed during upload")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	source := `SELECT segment_id FROM segments WHERE segment_id=? AND path=? AND start_wall_ms=? AND end_wall_ms=?`
	if r.dbDriver == "postgres" {
		source += ` FOR KEY SHARE`
	}
	var id string
	if err := tx.QueryRowContext(ctx, r.bind(source), seg.SegmentID, seg.Path, seg.StartWallMS, seg.EndWallMS).Scan(&id); err != nil {
		return err
	}
	inserted, err := tx.ExecContext(ctx, r.bind(`INSERT INTO segment_archives(segment_id,storage_id,object_key,size_bytes,etag,version_id,archived_at) VALUES(?,?,?,?,?,?,?) ON CONFLICT(segment_id) DO NOTHING`), id, st.RecordingStorageID(), key, object.Size, object.ETag, object.VersionID, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	count, err := inserted.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("recording archive already exists")
	}
	return tx.Commit()
}

// Only successfully archived local copies are evicted by the short cache TTL.
// The remote index/object live until their independent archive retention period.
func (r *Recorder) evictArchivedRecordingCache(ctx context.Context, cutoff int64) error {
	st, ok := r.Storage().(storage.RecordingStorage)
	if !ok {
		return nil
	}
	r.segmentFilesMu.Lock()
	defer r.segmentFilesMu.Unlock()
	rows, err := r.db.QueryContext(ctx, r.bind(`SELECT g.segment_id,g.stream_id,g.path,g.start_wall_ms,a.object_key,a.size_bytes,a.etag,a.version_id FROM segments g JOIN segment_archives a ON a.segment_id=g.segment_id WHERE a.storage_id=? AND g.end_wall_ms<? AND a.cache_evicted_at=0 ORDER BY a.cache_checked_at,g.end_wall_ms LIMIT 100`), st.RecordingStorageID(), cutoff)
	if err != nil {
		return err
	}
	type cachedRecording struct {
		segment Segment
		archive segmentArchive
	}
	var segments []cachedRecording
	for rows.Next() {
		var candidate cachedRecording
		seg, a := &candidate.segment, &candidate.archive
		if err = rows.Scan(&seg.SegmentID, &seg.StreamID, &seg.Path, &seg.StartWallMS, &a.ObjectKey, &a.SizeBytes, &a.ETag, &a.VersionID); err != nil {
			rows.Close()
			return err
		}
		a.SegmentID = seg.SegmentID
		a.StorageID = st.RecordingStorageID()
		segments = append(segments, candidate)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(r.dataRoot())
	if err != nil {
		return err
	}
	defer root.Close()
	var lastErr error
	for _, candidate := range segments {
		seg, a := candidate.segment, &candidate.archive
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_, _ = r.db.ExecContext(ctx, r.bind(`UPDATE segment_archives SET cache_checked_at=? WHERE segment_id=?`), time.Now().UnixMilli(), seg.SegmentID)
		if !r.validRecordingArchive(seg, a) {
			lastErr = fmt.Errorf("invalid recording archive")
			continue
		}
		object, statErr := st.StatRecording(ctx, a.ObjectKey)
		if statErr != nil || !archiveMatchesRecordingObject(a, object) {
			lastErr = fmt.Errorf("recording archive could not be verified; local cache retained")
			continue
		}
		allowed, err := r.evictVerifiedCache(ctx, root, seg)
		if err != nil {
			lastErr = err
		} else if !allowed {
			return lastErr
		}
	}
	return lastErr
}

// Take the policy lock after the remote check, and keep it through the local
// removal so enabling unified retention cannot race a shorter cache TTL.
func (r *Recorder) evictVerifiedCache(ctx context.Context, root *os.Root, seg Segment) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	allowed, err := r.legacyRetentionAllowed(ctx, tx)
	if err != nil || !allowed {
		return allowed, err
	}
	minutes, err := r.recordingCacheMinutes(ctx, tx)
	if err != nil || seg.EndWallMS >= cacheCutoff(time.Now(), minutes) {
		return true, err
	}
	if err := root.Remove(seg.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, err
	}
	if _, err := tx.ExecContext(ctx, r.bind(`UPDATE segment_archives SET cache_evicted_at=? WHERE segment_id=?`), time.Now().UnixMilli(), seg.SegmentID); err != nil {
		return true, err
	}
	return true, tx.Commit()
}

// RecordingURL prevents unuploaded spool files from receiving broken S3 URLs,
// and maps logical segment paths to the dated archive object key after eviction.
func (r *Recorder) RecordingURL(ctx context.Context, localPath string, ttl int64) (string, int64, bool, error) {
	var seg Segment
	err := r.db.QueryRowContext(ctx, r.bind(`SELECT segment_id,stream_id,path,start_wall_ms FROM segments WHERE path=? LIMIT 1`), localPath).Scan(&seg.SegmentID, &seg.StreamID, &seg.Path, &seg.StartWallMS)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	a, err := r.recordingArchive(ctx, seg.SegmentID)
	if err != nil {
		return "", 0, true, err
	}
	if a == nil {
		return "", 0, true, nil
	}
	if !r.validRecordingArchive(seg, a) {
		return "", 0, true, fmt.Errorf("invalid recording archive")
	}
	st, ok := r.Storage().(storage.RecordingStorage)
	if !ok || a.StorageID != st.RecordingStorageID() {
		return "", 0, true, ErrRecordingArchiveUnavailable
	}
	object, err := st.StatRecording(ctx, a.ObjectKey)
	if err != nil {
		return "", 0, true, err
	}
	if !archiveMatchesRecordingObject(a, object) {
		return "", 0, true, fmt.Errorf("recording archive changed")
	}
	u, exp, ok := st.SignURL(a.ObjectKey, ttl)
	if !ok {
		return "", 0, true, fmt.Errorf("cannot sign recording archive")
	}
	return u, exp, true, nil
}

// Export works after the local cache expires too. Downloads are scoped to a
// single export operation, and never silently replace missing real video.
func (r *Recorder) recordingExportFile(ctx context.Context, seg Segment, dir string) (string, error) {
	if !r.validRecordingPath(seg) {
		return "", fmt.Errorf("invalid recording path")
	}
	local := filepath.Join(r.dataRoot(), filepath.FromSlash(seg.Path))
	if info, err := os.Lstat(local); err == nil && info.Mode().IsRegular() {
		return filepath.Abs(local)
	}
	a, err := r.recordingArchive(ctx, seg.SegmentID)
	if err != nil {
		return "", err
	}
	if a == nil {
		return "", os.ErrNotExist
	}
	st, ok := r.Storage().(storage.RecordingStorage)
	if !ok || a.StorageID != st.RecordingStorageID() {
		return "", ErrRecordingArchiveUnavailable
	}
	if !r.validRecordingArchive(seg, a) {
		return "", fmt.Errorf("invalid archived recording key")
	}
	object, err := st.StatRecording(ctx, a.ObjectKey)
	if err != nil {
		return "", err
	}
	if !archiveMatchesRecordingObject(a, object) {
		return "", fmt.Errorf("archived recording changed")
	}
	source, err := st.OpenRecording(ctx, a.ObjectKey)
	if err != nil {
		return "", err
	}
	defer source.Close()
	file, err := os.CreateTemp(dir, "recording-*"+path.Ext(seg.Path))
	if err != nil {
		return "", err
	}
	name := file.Name()
	size, copyErr := io.Copy(file, io.LimitReader(source, a.SizeBytes+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || size != a.SizeBytes {
		os.Remove(name)
		return "", fmt.Errorf("cannot restore complete archived recording")
	}
	return name, nil
}
