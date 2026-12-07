package recorder

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/observability"
	"github.com/ding-butler/mi-butler/media/internal/storage"
)

const mediaArchiveSchema = `CREATE TABLE IF NOT EXISTS media_archive_jobs (
 path TEXT PRIMARY KEY,
 next_attempt_at INTEGER NOT NULL DEFAULT 0,
 failures INTEGER NOT NULL DEFAULT 0,
 receipt TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_media_archive_jobs_due ON media_archive_jobs(next_attempt_at, path);`

const (
	MediaStagingLinkTTLSeconds = 300
	mediaArchiveCacheGrace     = 10 * time.Minute
	mediaArchivePoll           = 5 * time.Second
)

type mediaArchiveJob struct {
	path, receipt string
	failures      int
}

type mediaArchiveReceipt struct {
	StorageID string
	Local     storage.RetentionObject
	Remote    storage.RetentionObject
}

func (r *Recorder) writeMediaBytes(ctx context.Context, key string, data []byte) error {
	dir := filepath.Dir(filepath.Join(r.dataRoot(), key))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".media-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return r.commitMediaFile(ctx, key, file.Name())
}

// Publish only a complete file. In S3 mode acknowledge it only after the
// staging bytes and the pending job survive a service restart.
func (r *Recorder) commitMediaFile(ctx context.Context, key, source string) error {
	if !storage.IsArchivableMedia(key) {
		return storage.ErrObjectChanged
	}
	target := filepath.Join(r.dataRoot(), key)
	st := r.Storage()
	_, remote := st.(*storage.S3Storage)
	file, err := os.OpenFile(source, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		_ = file.Close()
		return errors.Join(err, fmt.Errorf("could not stage an empty or invalid media file"))
	}
	err = file.Chmod(0o644)
	if err == nil && remote {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := os.Rename(source, target); err != nil {
		return err
	}
	if !remote {
		if _, alreadyLocal := st.(*storage.LocalStorage); st != nil && !alreadyLocal {
			data, err := os.ReadFile(target)
			if err == nil {
				err = st.Put(key, data)
			}
			return err
		}
		return nil
	}
	// Newly created date directories must survive a restart along with the file.
	root := filepath.Clean(r.dataRoot())
	for dir := filepath.Dir(target); ; dir = filepath.Dir(dir) {
		handle, err := os.Open(dir)
		if err != nil {
			return err
		}
		if err := errors.Join(handle.Sync(), handle.Close()); err != nil {
			return err
		}
		if dir == root {
			break
		}
	}
	if _, err := r.db.ExecContext(ctx, r.bind(insertMediaArchiveJob), key, time.Now().UnixMilli()); err != nil {
		// A published file without a job is recovered by the local scan.
		r.mediaArchiveRescan.Store(true)
		return err
	}
	select {
	case r.mediaArchiveWake <- struct{}{}:
	default:
	}
	return nil
}

const insertMediaArchiveJob = `INSERT INTO media_archive_jobs(path,next_attempt_at) VALUES (?,?) ON CONFLICT(path) DO NOTHING`

// Recover legacy snapshots and the file/SQL gap before accepting cleanup or
// capture requests. The scan does local I/O only, even during a RustFS outage.
func (r *Recorder) recoverMediaArchives(ctx context.Context) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, r.bind(insertMediaArchiveJob))
	if err != nil {
		return err
	}
	defer stmt.Close()
	now := time.Now().UnixMilli()
	err = storage.WalkLocalRetention(ctx, r.dataRoot(), func(object storage.RetentionObject) error {
		if object.Size <= 0 || !storage.IsArchivableMedia(object.Key) {
			return nil
		}
		_, err := stmt.ExecContext(ctx, object.Key, now)
		return err
	})
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Recorder) StartMediaArchiver(ctx context.Context) error {
	st, ok := r.Storage().(*storage.S3Storage)
	if !ok {
		return nil
	}
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return err
	}
	if err := r.recoverMediaArchives(ctx); err != nil {
		finish()
		return err
	}
	go func() {
		defer finish()
		ticker := time.NewTicker(mediaArchivePoll)
		defer ticker.Stop()
		ready := false
		for ctx.Err() == nil {
			if r.mediaArchiveRescan.Swap(false) {
				if err := r.recoverMediaArchives(ctx); err != nil {
					r.mediaArchiveRescan.Store(true)
					log.Printf("[recorder] could not recover staged media reason=%s", observability.ErrorKind(err))
				}
			}
			if !ready {
				check, cancel := context.WithTimeout(ctx, 10*time.Second)
				err := st.EnsureBucket(check)
				cancel()
				ready = err == nil
				if !ready && ctx.Err() == nil {
					log.Printf("[recorder] media archive storage unavailable reason=%s staged_files_retained=true", observability.ErrorKind(err))
				}
			}
			if ready {
				if err := r.processMediaArchives(ctx, st, time.Now()); err != nil && ctx.Err() == nil {
					log.Printf("[recorder] media archive batch failed reason=%s", observability.ErrorKind(err))
				}
			}
			select {
			case <-ctx.Done():
			case <-r.mediaArchiveWake:
			case <-ticker.C:
			}
		}
	}()
	return nil
}

func (r *Recorder) processMediaArchives(ctx context.Context, st *storage.S3Storage, now time.Time) error {
	rows, err := r.db.QueryContext(ctx, r.bind(`SELECT path, receipt, failures FROM media_archive_jobs
 WHERE next_attempt_at<=? ORDER BY next_attempt_at,path LIMIT 32`), now.UnixMilli())
	if err != nil {
		return err
	}
	var jobs []mediaArchiveJob
	for rows.Next() {
		var job mediaArchiveJob
		if err := rows.Scan(&job.path, &job.receipt, &job.failures); err != nil {
			rows.Close()
			return err
		}
		jobs = append(jobs, job)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := r.processMediaArchive(attempt, st, job)
		cancel()
		if err == nil || ctx.Err() != nil {
			continue
		}
		failures := min(job.failures+1, 7)
		delay := min(mediaArchivePoll*time.Duration(1<<(failures-1)), 5*time.Minute)
		if job.failures == 0 || failures == 7 && job.failures < 7 {
			log.Printf("[recorder] media archive deferred reason=%s staged_file_retained=true", observability.ErrorKind(err))
		}
		if _, err := r.db.ExecContext(ctx, r.bind(`UPDATE media_archive_jobs SET next_attempt_at=?,failures=?
 WHERE path=? AND receipt=?`), time.Now().Add(delay).UnixMilli(), failures, job.path, job.receipt); err != nil {
			return err
		}
	}
	return nil
}

func (r *Recorder) processMediaArchive(ctx context.Context, st *storage.S3Storage, job mediaArchiveJob) error {
	if !storage.IsArchivableMedia(job.path) {
		return storage.ErrObjectChanged
	}
	if err := r.lockRecordingCleanupFiles(ctx, false); err != nil {
		return err
	}
	defer r.segmentFilesMu.RUnlock()
	var receipt mediaArchiveReceipt
	if job.receipt != "" {
		if err := json.Unmarshal([]byte(job.receipt), &receipt); err != nil {
			return err
		}
		if receipt.StorageID == st.RecordingStorageID() {
			return r.evictStagedMedia(ctx, st, job, receipt)
		}
	}
	local, err := storage.LocalRetentionObject(r.dataRoot(), job.path)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(r.dataRoot())
	if err != nil {
		return err
	}
	defer root.Close()
	file, err := root.Open(filepath.FromSlash(job.path))
	if err != nil {
		return err
	}
	defer file.Close()
	remote, err := st.ArchiveMedia(ctx, job.path, file, local.Size)
	if err != nil {
		return err
	}
	current, err := storage.LocalRetentionObject(r.dataRoot(), job.path)
	if err != nil || current != local {
		return storage.ErrObjectChanged
	}
	payload, err := json.Marshal(mediaArchiveReceipt{StorageID: st.RecordingStorageID(), Local: local, Remote: remote})
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, r.bind(`UPDATE media_archive_jobs SET receipt=?,next_attempt_at=?,failures=0
 WHERE path=? AND receipt=?`), string(payload), time.Now().Add(mediaArchiveCacheGrace).UnixMilli(), job.path, job.receipt)
	return err
}

func (r *Recorder) evictStagedMedia(ctx context.Context, st *storage.S3Storage, job mediaArchiveJob, receipt mediaArchiveReceipt) error {
	if receipt.Local.Key != job.path || receipt.Remote.Key != job.path || receipt.Remote.ETag == "" {
		return storage.ErrObjectChanged
	}
	remote, err := st.RetentionObject(ctx, job.path)
	if errors.Is(err, os.ErrNotExist) || err == nil && remote != receipt.Remote {
		// Recheck the source against RustFS on the next attempt. A missing
		// object is uploaded again while its last local copy is still present.
		_, err := r.db.ExecContext(ctx, r.bind(`UPDATE media_archive_jobs SET receipt='',next_attempt_at=0,failures=0
 WHERE path=? AND receipt=?`), job.path, job.receipt)
		return err
	}
	if err != nil {
		return err
	}
	if err := storage.RemoveLocalRetentionObject(r.dataRoot(), receipt.Local); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err = r.db.ExecContext(ctx, r.bind(`DELETE FROM media_archive_jobs WHERE path=? AND receipt=?`), job.path, job.receipt)
	return err
}

// StagedMediaState selects the canonical source without waiting for RustFS for
// a pending upload. Once confirmed, new links use RustFS while prior local
// links can finish during the staging grace period.
func (r *Recorder) StagedMediaState(ctx context.Context, key, storageID string) (tracked, confirmed bool, err error) {
	if !storage.IsArchivableMedia(key) {
		return false, false, nil
	}
	var payload string
	err = r.db.QueryRowContext(ctx, r.bind(`SELECT receipt FROM media_archive_jobs WHERE path=?`), key).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil || payload == "" {
		return true, false, err
	}
	var receipt mediaArchiveReceipt
	err = json.Unmarshal([]byte(payload), &receipt)
	return true, receipt.StorageID == storageID, err
}
