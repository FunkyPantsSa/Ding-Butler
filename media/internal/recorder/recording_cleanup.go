package recorder

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/ding-butler/mi-butler/media/internal/storage"
	"github.com/google/uuid"
)

const recordingCleanupLimit = 1000

// These are execution chunk sizes, not limits on a confirmed cleanup operation.
// S3 recordings are checked and deleted individually, not with DeleteObjects.
const recordingRemoteCleanupLimit = 500

const recordingCleanupBatchBudget = 20 * time.Second
const recordingCleanupObjectTimeout = 10 * time.Second

var ErrRecordingCleanupRequest = errors.New("invalid recording cleanup request")
var ErrRecordingCleanupPreview = errors.New("recording preview expired, already used, or invalid; preview again")

type RecordingCleanupPreview struct {
	PreviewToken         string `json:"preview_token"`
	ExpiresAt            int64  `json:"expires_at"`
	RetainHours          int    `json:"retain_hours"`
	RetainDays           int    `json:"retain_days,omitempty"`
	StreamID             string `json:"stream_id"`
	BeforeMS             int64  `json:"before_ms"`
	CandidatesCount      int    `json:"candidates_count"`
	ProtectedCount       int    `json:"protected_count"`
	SizeBytes            int64  `json:"size_bytes"`
	TotalCandidatesCount int    `json:"total_candidates_count,omitempty"`
	TotalSizeBytes       int64  `json:"total_size_bytes,omitempty"`
	Partial              bool   `json:"partial"`
	AllBatches           bool   `json:"all_batches,omitempty"`
}
type RecordingCleanupResult struct {
	DeletedCount     int `json:"deleted_count"`
	localBytes       int64
	remoteBytes      int64
	localDeleted     int
	remoteDeleted    int
	DeletedRefs      int64  `json:"deleted_refs"`
	SkippedCount     int    `json:"skipped_count"`
	FailedCount      int    `json:"failed_count"`
	FreedBytes       int64  `json:"freed_bytes"`
	Partial          bool   `json:"partial"`
	NextPreviewToken string `json:"next_preview_token,omitempty"`
	RemainingCount   int    `json:"remaining_count"`
	processedCount   int
}
type recordingCandidate struct {
	Segment
	info           os.FileInfo
	archive        *segmentArchive
	remote         *storage.RecordingObject
	retentionLocal *storage.RetentionObject
}
type recordingCleanupPlan struct {
	expires     time.Time
	cutoff      int64
	streamID    string
	retainHours int
	candidates  []recordingCandidate
	partial     bool
	allBatches  bool
	batchLimit  int
}
type recordingProtection struct{ refs, calibrations, jobs bool }

// Caller holds recordingCleanupMu. Abandoned full snapshots must also expire
// when no browser asks for another preview.
func (r *Recorder) expireRecordingCleanupPlansLocked(now time.Time) {
	for token, plan := range r.recordingCleanupPlans {
		if !now.Before(plan.expires) {
			delete(r.recordingCleanupPlans, token)
		}
	}
}

// Export/compaction can hold this lock across slow I/O. Do not let a canceled
// cleanup or preview keep waiting past its HTTP deadline (or block shutdown).
func (r *Recorder) lockRecordingCleanupFiles(ctx context.Context, exclusive bool) error {
	tryLock := r.segmentFilesMu.TryRLock
	if exclusive {
		tryLock = r.segmentFilesMu.TryLock
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if tryLock() {
		return nil
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if tryLock() {
				return nil
			}
		}
	}
}

// The media process also works without the BFF. Missing business tables mean
// there cannot be business references; errors inspecting present tables fail closed.
func (r *Recorder) recordingProtection(ctx context.Context) (recordingProtection, error) {
	query := `SELECT name FROM sqlite_master WHERE type = 'table' AND name IN ('media_refs','calibrations','event_clip_jobs')`
	if r.dbDriver == "postgres" {
		query = `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_name IN ('media_refs','calibrations','event_clip_jobs')`
	}
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return recordingProtection{}, err
	}
	defer rows.Close()
	var out recordingProtection
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return out, err
		}
		switch name {
		case "media_refs":
			out.refs = true
		case "calibrations":
			out.calibrations = true
		case "event_clip_jobs":
			out.jobs = true
		}
	}
	return out, rows.Err()
}

// References normally use the logical segment path; legacy/imported records
// may point directly at the archived object key. Protect both identities.
// Keep each reference set independent of the segment row so PostgreSQL can
// hash it once, instead of rescanning all references and looking up the archive
// for every reference on every segment. Exclude NULLs to preserve EXISTS
// semantics: a missing calibration snapshot must not protect unrelated rows.
func recordingReferencedPaths(query string) string {
	return "(g.path IN (" + query + ") OR EXISTS (SELECT 1 FROM segment_archives a WHERE a.segment_id = g.segment_id AND a.object_key IN (" + query + ")))"
}
func (p recordingProtection) predicate() string { return p.predicateWithRefFilter("") }

func (p recordingProtection) predicateWithRefFilter(filter string) string {
	parts := []string{"0 = 1"}
	if p.refs {
		parts = append(parts, recordingReferencedPaths(`SELECT m.path FROM media_refs m WHERE m.path IS NOT NULL AND (m.kind <> 'segment' OR COALESCE(m.business_event_id, '') <> '')`+filter))
	}
	if p.calibrations {
		parts = append(parts, recordingReferencedPaths(`SELECT c.snapshot_ref FROM calibrations c WHERE c.snapshot_ref IS NOT NULL`))
		if p.refs {
			parts = append(parts, recordingReferencedPaths(`SELECT m.path FROM calibrations c JOIN media_refs m ON c.snapshot_ref = m.ref_id OR c.snapshot_ref = '/api/media/' || m.ref_id WHERE m.path IS NOT NULL`))
		}
	}
	if p.jobs {
		parts = append(parts, `EXISTS (SELECT 1 FROM event_clip_jobs j WHERE j.stream_id = g.stream_id AND j.status = 'pending' AND g.end_wall_ms >= j.occurred_at - 25000 AND g.start_wall_ms <= j.occurred_at + 25000)`)
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

func (r *Recorder) validRecordingPath(s Segment) bool {
	return mediapath.ValidStreamID(s.StreamID) && mediapath.Valid(s.Path) && path.Dir(s.Path) == filepath.ToSlash(filepath.Join(filepath.Base(r.recordDir), s.StreamID)) && (path.Ext(s.Path) == ".mp4" || path.Ext(s.Path) == ".jpg" || path.Ext(s.Path) == ".jpeg")
}

// Keep the archive lookup inside an existing cleanup transaction. Calling the
// recorder's DB-level lookup while a one-connection SQLite transaction is open
// would deadlock, and a second connection would not share its row lock.
func (r *Recorder) cleanupArchiveInTx(ctx context.Context, tx *sql.Tx, id string) (*segmentArchive, error) {
	var a segmentArchive
	err := tx.QueryRowContext(ctx, r.bind(`SELECT segment_id, storage_id, object_key, size_bytes, etag, version_id, archived_at FROM segment_archives WHERE segment_id = ?`), id).Scan(&a.SegmentID, &a.StorageID, &a.ObjectKey, &a.SizeBytes, &a.ETag, &a.VersionID, &a.ArchivedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}
func sameCleanupArchive(a, b *segmentArchive) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.SegmentID == b.SegmentID && a.StorageID == b.StorageID && a.ObjectKey == b.ObjectKey && a.SizeBytes == b.SizeBytes && a.ETag == b.ETag && a.VersionID == b.VersionID && a.ArchivedAt == b.ArchivedAt
}
func (r *Recorder) validRecordingArchive(seg Segment, a *segmentArchive) bool {
	if !r.validRecordingPath(seg) || a == nil || a.StorageID == "" || a.ETag == "" || a.SizeBytes < 0 || !mediapath.Valid(a.ObjectKey) {
		return false
	}
	// Bind the ledger to this camera and immutable filename too. A corrupted
	// archive row must never delete another recording or event-media object.
	expected := archivedMediaPath("videos/recordings", seg.StreamID, path.Base(seg.Path), time.UnixMilli(seg.StartWallMS))
	return a.ObjectKey == expected || a.ObjectKey == seg.Path
}
func archiveMatchesRecordingObject(a *segmentArchive, o storage.RecordingObject) bool {
	return a.ObjectKey == o.Key && a.SizeBytes == o.Size && a.ETag == o.ETag && a.VersionID == o.VersionID
}
func sameCleanupObject(a, b storage.RecordingObject) bool {
	return a.Key == b.Key && a.Size == b.Size && a.ETag == b.ETag && a.VersionID == b.VersionID && (b.LastModified.IsZero() || a.LastModified.Equal(b.LastModified))
}
func (c recordingCandidate) cleanupSizeBytes() int64 {
	if c.archive != nil {
		if c.remote != nil {
			return c.remote.Size
		}
		return 0
	}
	if c.info != nil {
		return c.info.Size()
	}
	return 0
}

func (r *Recorder) recordingCandidates(ctx context.Context, streamID string, cutoff int64) ([]recordingCandidate, int, bool, error) {
	return r.recordingCandidatesForPreview(ctx, streamID, cutoff, false)
}

func (r *Recorder) recordingCandidatesForPreview(ctx context.Context, streamID string, cutoff int64, allBatches bool) ([]recordingCandidate, int, bool, error) {
	return r.recordingCandidatesProjected(ctx, streamID, cutoff, allBatches, "")
}

func (r *Recorder) recordingCandidatesProjected(ctx context.Context, streamID string, cutoff int64, allBatches bool, retentionID string) ([]recordingCandidate, int, bool, error) {
	protection, err := r.recordingProtection(ctx)
	if err != nil {
		return nil, 0, false, err
	}
	where := `g.end_wall_ms < ? AND (? = '' OR g.stream_id = ?) AND NOT EXISTS (SELECT 1 FROM segment_compaction_sources c WHERE c.source_id = g.segment_id)`
	args := []any{cutoff, streamID, streamID}
	remoteStore, objectMode := r.Storage().(storage.RecordingStorage)
	archiveProtected := `EXISTS (SELECT 1 FROM segment_archives a WHERE a.segment_id = g.segment_id)`
	if objectMode {
		if remoteStore.RecordingStorageID() == "" {
			return nil, 0, false, fmt.Errorf("recording object storage identity unavailable")
		}
		archiveProtected = `NOT EXISTS (SELECT 1 FROM segment_archives a WHERE a.segment_id = g.segment_id AND a.storage_id = ?)`
		if retentionID != "" {
			archiveProtected = `EXISTS (SELECT 1 FROM segment_archives a WHERE a.segment_id = g.segment_id AND a.storage_id <> ?)`
		}
		args = append(args, remoteStore.RecordingStorageID())
	}
	// A newly consolidated recording is the recovery copy for its retired
	// sources. Reclaim those sources before allowing retention to remove it.
	compactionProtected := `EXISTS (SELECT 1 FROM segment_compaction_sources c WHERE c.target_id = g.segment_id)`
	references := protection.predicate()
	if retentionID != "" && protection.refs {
		references = protection.predicateWithRefFilter(" AND " + retentionProjectedRefs)
		// The reference path set appears once for the local path and once for
		// the archive key. Their placeholders precede the storage identity.
		args = append(append([]any{cutoff, streamID, streamID}, retentionID, retentionID), args[3:]...)
	}
	protectedPredicate := "(" + references + " OR " + archiveProtected + " OR " + compactionProtected + ")"
	batchLimit := recordingCleanupLimit
	if objectMode {
		batchLimit = recordingRemoteCleanupLimit
	}
	var protected int
	if err := r.db.QueryRowContext(ctx, r.bind(`SELECT COUNT(*) FROM segments g WHERE `+where+` AND `+protectedPredicate), args...).Scan(&protected); err != nil {
		return nil, 0, false, err
	}
	orderLimit := ` ORDER BY g.end_wall_ms, g.segment_id`
	if !allBatches {
		orderLimit += fmt.Sprintf(` LIMIT %d`, batchLimit+1)
	}
	rows, err := r.db.QueryContext(ctx, r.bind(`SELECT g.segment_id, g.stream_id, g.path, g.start_pts, g.end_pts, g.start_wall_ms, g.end_wall_ms, g.codec,
 a.segment_id, a.storage_id, a.object_key, a.size_bytes, a.etag, a.version_id, a.archived_at
 FROM segments g LEFT JOIN segment_archives a ON a.segment_id = g.segment_id
 WHERE `+where+` AND NOT `+protectedPredicate+orderLimit), args...)
	if err != nil {
		return nil, 0, false, err
	}
	var out []recordingCandidate
	for rows.Next() {
		var c recordingCandidate
		var archiveID, storageID, objectKey, etag, versionID sql.NullString
		var archiveSize, archivedAt sql.NullInt64
		if err := rows.Scan(&c.SegmentID, &c.StreamID, &c.Path, &c.StartPTS, &c.EndPTS, &c.StartWallMS, &c.EndWallMS, &c.Codec,
			&archiveID, &storageID, &objectKey, &archiveSize, &etag, &versionID, &archivedAt); err != nil {
			rows.Close()
			return nil, 0, false, err
		}
		if archiveID.Valid {
			c.archive = &segmentArchive{SegmentID: archiveID.String, StorageID: storageID.String, ObjectKey: objectKey.String, SizeBytes: archiveSize.Int64, ETag: etag.String, VersionID: versionID.String, ArchivedAt: archivedAt.Int64}
			if objectMode {
				c.remote = &storage.RecordingObject{Key: objectKey.String, Size: archiveSize.Int64, ETag: etag.String, VersionID: versionID.String}
			}
		}
		out = append(out, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, 0, false, err
	}
	partial := !allBatches && len(out) > batchLimit
	if partial {
		out = out[:batchLimit]
	}
	root, err := os.OpenRoot(r.dataRoot())
	if err != nil {
		return nil, 0, false, err
	}
	defer root.Close()
	eligible := make([]recordingCandidate, 0, len(out))
	for _, c := range out {
		if err := ctx.Err(); err != nil {
			return nil, 0, false, err
		}
		if !r.validRecordingPath(c.Segment) {
			protected++
			continue
		}
		if objectMode && (retentionID == "" || c.archive != nil) {
			if !r.validRecordingArchive(c.Segment, c.archive) || c.archive.StorageID != remoteStore.RecordingStorageID() {
				protected++
				continue
			}
		} else if c.archive != nil {
			protected++
			continue
		}
		f, err := root.Open(c.Path)
		if errors.Is(err, os.ErrNotExist) {
			eligible = append(eligible, c)
			continue
		}
		if err != nil {
			return nil, 0, false, err
		}
		c.info, err = f.Stat()
		f.Close()
		if err != nil {
			return nil, 0, false, err
		}
		if !c.info.Mode().IsRegular() {
			protected++
			continue
		}
		eligible = append(eligible, c)
	}
	return eligible, protected, partial, nil
}

func (r *Recorder) recordingCleanupEstimate(ctx context.Context, streamID string, cutoff int64) (int, int64, error) {
	remoteStore, objectMode := r.Storage().(storage.RecordingStorage)
	if !objectMode {
		return 0, 0, nil
	}
	if remoteStore.RecordingStorageID() == "" {
		return 0, 0, fmt.Errorf("recording object storage identity unavailable")
	}
	protection, err := r.recordingProtection(ctx)
	if err != nil {
		return 0, 0, err
	}
	where := `g.end_wall_ms < ? AND (? = '' OR g.stream_id = ?) AND NOT EXISTS (SELECT 1 FROM segment_compaction_sources c WHERE c.source_id = g.segment_id)`
	args := []any{cutoff, streamID, streamID, remoteStore.RecordingStorageID()}
	archiveProtected := `NOT EXISTS (SELECT 1 FROM segment_archives a WHERE a.segment_id = g.segment_id AND a.storage_id = ?)`
	compactionProtected := `EXISTS (SELECT 1 FROM segment_compaction_sources c WHERE c.target_id = g.segment_id)`
	protectedPredicate := "(" + protection.predicate() + " OR " + archiveProtected + " OR " + compactionProtected + ")"
	var count int
	var size int64
	err = r.db.QueryRowContext(ctx, r.bind(`SELECT COUNT(*), COALESCE(SUM(archive_total.size_bytes), 0)
 FROM segments g JOIN segment_archives archive_total ON archive_total.segment_id = g.segment_id
 WHERE `+where+` AND NOT `+protectedPredicate), args...).Scan(&count, &size)
	return count, size, err
}
func (r *Recorder) PreviewRecordingCleanup(ctx context.Context, retainDays int, streamID string) (RecordingCleanupPreview, error) {
	if retainDays < 1 || retainDays > 3650 {
		return RecordingCleanupPreview{}, ErrRecordingCleanupRequest
	}
	result, err := r.PreviewRecordingCleanupHours(ctx, retainDays*24, streamID)
	if err == nil {
		result.RetainDays = retainDays
	}
	return result, err
}

func (r *Recorder) PreviewRecordingCleanupHours(ctx context.Context, retainHours int, streamID string) (RecordingCleanupPreview, error) {
	return r.previewRecordingCleanupHours(ctx, retainHours, streamID, false)
}

// PreviewAllRecordingCleanupHours freezes the entire eligible list, including
// file and archive identities. Continuations consume only this snapshot; they
// never rerun a moving retention query or add newly unprotected recordings.
func (r *Recorder) PreviewAllRecordingCleanupHours(ctx context.Context, retainHours int, streamID string) (RecordingCleanupPreview, error) {
	return r.previewRecordingCleanupHours(ctx, retainHours, streamID, true)
}

func (r *Recorder) previewRecordingCleanupHours(ctx context.Context, retainHours int, streamID string, allBatches bool) (RecordingCleanupPreview, error) {
	if retainHours < 1 || retainHours > 87600 || (streamID != "" && !mediapath.ValidStreamID(streamID)) {
		return RecordingCleanupPreview{}, ErrRecordingCleanupRequest
	}
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return RecordingCleanupPreview{}, err
	}
	defer finish()
	if err := r.lockRecordingCleanupFiles(ctx, false); err != nil {
		return RecordingCleanupPreview{}, err
	}
	defer r.segmentFilesMu.RUnlock()
	r.recordingCleanupMu.Lock()
	r.expireRecordingCleanupPlansLocked(time.Now())
	if len(r.recordingCleanupPlans)+r.recordingCleanupInFlight >= 64 {
		r.recordingCleanupMu.Unlock()
		return RecordingCleanupPreview{}, fmt.Errorf("too many pending recording previews; retry after five minutes")
	}
	// Reserve capacity while scanning without holding the plan mutex across
	// database/filesystem I/O, so other tokens can still progress or expire.
	r.recordingCleanupInFlight++
	r.recordingCleanupMu.Unlock()
	defer func() {
		r.recordingCleanupMu.Lock()
		r.recordingCleanupInFlight--
		r.recordingCleanupMu.Unlock()
	}()
	now := time.Now()
	cutoff := now.Add(-time.Duration(retainHours) * time.Hour).UnixMilli()
	candidates, protected, partial, err := r.recordingCandidatesForPreview(ctx, streamID, cutoff, allBatches)
	if err != nil {
		return RecordingCleanupPreview{}, err
	}
	totalCount, totalSize, err := r.recordingCleanupEstimate(ctx, streamID, cutoff)
	if err != nil {
		return RecordingCleanupPreview{}, err
	}
	r.recordingCleanupMu.Lock()
	defer r.recordingCleanupMu.Unlock()
	if r.recordingCleanupPlans == nil {
		r.recordingCleanupPlans = map[string]recordingCleanupPlan{}
	}
	result := RecordingCleanupPreview{PreviewToken: uuid.NewString(), ExpiresAt: time.Now().Add(5 * time.Minute).UnixMilli(), RetainHours: retainHours, StreamID: streamID, BeforeMS: cutoff, CandidatesCount: len(candidates), ProtectedCount: protected, TotalCandidatesCount: totalCount, TotalSizeBytes: totalSize, Partial: partial, AllBatches: allBatches}
	for _, c := range candidates {
		result.SizeBytes += c.cleanupSizeBytes()
	}
	batchLimit := recordingCleanupLimit
	if _, remote := r.Storage().(storage.RecordingStorage); remote {
		batchLimit = recordingRemoteCleanupLimit
	}
	r.recordingCleanupPlans[result.PreviewToken] = recordingCleanupPlan{expires: time.UnixMilli(result.ExpiresAt), cutoff: cutoff, streamID: streamID, retainHours: retainHours, candidates: candidates, partial: partial, allBatches: allBatches, batchLimit: batchLimit}
	return result, nil
}
func (r *Recorder) CleanupRecordings(ctx context.Context, token string, confirm bool) (RecordingCleanupResult, error) {
	if !confirm {
		return RecordingCleanupResult{}, ErrRecordingCleanupRequest
	}
	ctx, finish, err := r.beginOperation(ctx)
	if err != nil {
		return RecordingCleanupResult{}, err
	}
	defer finish()
	r.recordingCleanupMu.Lock()
	plan, ok := r.recordingCleanupPlans[token]
	if !ok || !time.Now().Before(plan.expires) {
		delete(r.recordingCleanupPlans, token)
		r.recordingCleanupMu.Unlock()
		return RecordingCleanupResult{}, ErrRecordingCleanupPreview
	}
	active, activeErr := r.recordingCleanupJobActive(ctx)
	if activeErr != nil || active {
		r.recordingCleanupMu.Unlock()
		if activeErr != nil {
			return RecordingCleanupResult{}, activeErr
		}
		return RecordingCleanupResult{}, ErrRecordingCleanupConflict
	}
	delete(r.recordingCleanupPlans, token)
	r.recordingCleanupInFlight++
	r.recordingCleanupMu.Unlock()
	defer func() {
		r.recordingCleanupMu.Lock()
		r.recordingCleanupInFlight--
		r.recordingCleanupMu.Unlock()
	}()
	if !plan.allBatches {
		result, err := r.cleanupRecordingBatch(ctx, plan.streamID, plan.cutoff, plan.candidates)
		r.restoreRecordingCleanupPlanOnConflict(token, plan, result, err)
		result.Partial = result.Partial || plan.partial
		return result, err
	}
	end := min(len(plan.candidates), plan.batchLimit)
	result, err := r.cleanupRecordingBatchUntil(ctx, plan.streamID, plan.cutoff, plan.candidates[:end], time.Now().Add(recordingCleanupBatchBudget))
	if err != nil {
		r.restoreRecordingCleanupPlanOnConflict(token, plan, result, err)
		return result, err
	}
	// A failed or skipped item has still been attempted. Advance past it so it
	// cannot starve the remaining snapshot or enter an automatic retry loop.
	clear(plan.candidates[:result.processedCount])
	plan.candidates = plan.candidates[result.processedCount:]
	result.RemainingCount = len(plan.candidates)
	if result.RemainingCount > 0 {
		plan.expires = time.Now().Add(5 * time.Minute)
		result.NextPreviewToken = uuid.NewString()
		r.recordingCleanupMu.Lock()
		r.recordingCleanupPlans[result.NextPreviewToken] = plan
		r.recordingCleanupMu.Unlock()
		result.Partial = true
	}
	result.Partial = result.Partial || plan.partial
	return result, err
}
func (r *Recorder) restoreRecordingCleanupPlanOnConflict(token string, plan recordingCleanupPlan, result RecordingCleanupResult, err error) {
	// A job may be admitted after the synchronous API's first active check,
	// while it waits for the file/SQL lock. Preserve an unattempted preview in
	// that race too; processedCount may already be 1 on this early error path.
	if !errors.Is(err, ErrRecordingCleanupConflict) || result.DeletedCount+result.SkippedCount+result.FailedCount != 0 {
		return
	}
	r.recordingCleanupMu.Lock()
	defer r.recordingCleanupMu.Unlock()
	if time.Now().Before(plan.expires) {
		r.recordingCleanupPlans[token] = plan
	}
}

func (r *Recorder) cleanupRecordingBatch(ctx context.Context, streamID string, cutoff int64, candidates []recordingCandidate) (RecordingCleanupResult, error) {
	return r.cleanupRecordingBatchUntil(ctx, streamID, cutoff, candidates, time.Time{})
}

func (r *Recorder) cleanupRecordingBatchUntil(ctx context.Context, streamID string, cutoff int64, candidates []recordingCandidate, yieldAt time.Time) (RecordingCleanupResult, error) {
	return r.cleanupRecordingBatchForJob(ctx, streamID, cutoff, candidates, yieldAt, nil)
}

func (r *Recorder) cleanupRecordingBatchForJob(ctx context.Context, streamID string, cutoff int64, candidates []recordingCandidate, yieldAt time.Time, execution *recordingCleanupJobExecution) (RecordingCleanupResult, error) {
	lockStarted := time.Now()
	var lockErr error
	if execution == nil || execution.retention {
		lockErr = r.lockRecordingCleanupFiles(ctx, true)
	} else {
		lockErr = r.lockRecordingCleanupJobFiles(ctx, execution)
	}
	if lockErr != nil {
		return RecordingCleanupResult{}, lockErr
	}
	defer r.segmentFilesMu.Unlock()
	if execution != nil && r.shutdownCtx.Err() != nil {
		return RecordingCleanupResult{}, errRecordingCleanupShutdown
	}
	if !yieldAt.IsZero() {
		yieldAt = yieldAt.Add(time.Since(lockStarted))
	}
	result := RecordingCleanupResult{}
	legacyAutomatic := candidates == nil && execution == nil
	if candidates == nil {
		var err error
		candidates, _, result.Partial, err = r.recordingCandidates(ctx, streamID, cutoff)
		if err != nil {
			return result, err
		}
	}
	protection, err := r.recordingProtection(ctx)
	if err != nil {
		return result, err
	}
	root, err := os.OpenRoot(r.dataRoot())
	if err != nil {
		return result, err
	}
	defer root.Close()
	for i, c := range candidates {
		// Let other recorder work acquire the file lock between chunks. An
		// individual remote request is also bounded so a slow store can yield.
		if i > 0 && !yieldAt.IsZero() && !time.Now().Before(yieldAt) {
			break
		}
		if ctx.Err() != nil {
			if !yieldAt.IsZero() {
				return result, ctx.Err()
			}
			result.FailedCount += len(candidates) - i
			result.processedCount = len(candidates)
			result.Partial = true
			break
		}
		result.processedCount = i + 1
		if !r.validRecordingPath(c.Segment) {
			result.SkippedCount++
			continue
		}
		// Recheck both row identity and all current business dependencies after the
		// preview. Do not remove index/reference rows on any filesystem failure.
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return result, err
		}
		if err := r.lockRecordingCleanupClaim(ctx, tx); err != nil {
			tx.Rollback()
			return result, err
		}
		if legacyAutomatic {
			policy, err := readRetentionPolicy(ctx, tx)
			if err != nil || policy.Enabled {
				tx.Rollback()
				return result, err
			}
			if _, remote := r.Storage().(storage.RecordingStorage); !remote {
				minutes, err := r.recordingCacheMinutes(ctx, tx)
				if err != nil {
					tx.Rollback()
					return result, err
				}
				if c.EndWallMS >= cacheCutoff(time.Now(), minutes) {
					tx.Rollback()
					result.SkippedCount++
					continue
				}
			}
		}
		if execution == nil {
			var active bool
			err := tx.QueryRowContext(ctx, r.recordingOrRetentionActiveSQL()).Scan(&active)
			if err != nil || active {
				tx.Rollback()
				if err != nil {
					return result, err
				}
				return result, ErrRecordingCleanupConflict
			}
		}
		if execution != nil {
			lock := r.lockRecordingCleanupJobObject
			if execution.retention {
				lock = r.lockRetentionJob
			}
			if err := lock(ctx, tx, execution); err != nil {
				tx.Rollback()
				return result, err
			}
		}
		// Pair this lock with the BFF's FOR KEY SHARE when publishing a
		// playback reference. SQLite's single writer lock gives the same order.
		if r.dbDriver == "postgres" {
			var lockedID string
			err = tx.QueryRowContext(ctx, r.bind(`SELECT segment_id FROM segments WHERE segment_id = ? FOR UPDATE`), c.SegmentID).Scan(&lockedID)
			if errors.Is(err, sql.ErrNoRows) {
				tx.Rollback()
				result.SkippedCount++
				continue
			}
		} else {
			var locked sql.Result
			locked, err = tx.ExecContext(ctx, r.bind(`UPDATE segments SET path = path WHERE segment_id = ?`), c.SegmentID)
			if err == nil {
				var count int64
				count, err = locked.RowsAffected()
				if err == nil && count == 0 {
					tx.Rollback()
					result.SkippedCount++
					continue
				}
			}
		}
		if err != nil {
			tx.Rollback()
			return result, err
		}
		var eligible bool
		err = tx.QueryRowContext(ctx, r.bind(`SELECT EXISTS (SELECT 1 FROM segments g WHERE g.segment_id = ? AND g.path = ? AND g.stream_id = ? AND g.start_wall_ms = ? AND g.end_wall_ms = ? AND g.end_wall_ms < ? AND NOT `+protection.predicate()+`
 AND NOT EXISTS(SELECT 1 FROM segment_compaction_sources c WHERE c.source_id=g.segment_id OR c.target_id=g.segment_id))`), c.SegmentID, c.Path, c.StreamID, c.StartWallMS, c.EndWallMS, cutoff).Scan(&eligible)
		if err != nil {
			tx.Rollback()
			return result, err
		}
		if !eligible {
			tx.Rollback()
			result.SkippedCount++
			continue
		}
		archive, archiveErr := r.cleanupArchiveInTx(ctx, tx, c.SegmentID)
		if archiveErr != nil {
			tx.Rollback()
			return result, archiveErr
		}
		if !sameCleanupArchive(c.archive, archive) {
			tx.Rollback()
			result.SkippedCount++
			continue
		}
		remoteStore, objectMode := r.Storage().(storage.RecordingStorage)
		var remoteCurrent *storage.RecordingObject
		if archive != nil {
			if !objectMode || !r.validRecordingArchive(c.Segment, archive) || archive.StorageID != remoteStore.RecordingStorageID() {
				tx.Rollback()
				result.SkippedCount++
				continue
			}
			if c.remote == nil || c.remote.Key != archive.ObjectKey || c.remote.Size != archive.SizeBytes || c.remote.ETag != archive.ETag || c.remote.VersionID != archive.VersionID {
				tx.Rollback()
				result.SkippedCount++
				continue
			}
			// RemoveRecording performs one current HEAD and rejects a changed
			// object. The preview uses the persisted immutable upload identity.
			remoteCurrent = c.remote
			if execution != nil && execution.retention && remoteCurrent.VersionID != "" {
				versioned, ok := remoteStore.(*storage.S3Storage)
				if !ok {
					tx.Rollback()
					result.FailedCount++
					continue
				}
				versionCtx, cancel := context.WithTimeout(ctx, recordingCleanupObjectTimeout)
				allowed, err := versioned.RetentionVersionSafe(versionCtx, remoteCurrent.Key, remoteCurrent.VersionID)
				cancel()
				if err != nil || !allowed {
					tx.Rollback()
					if err != nil {
						result.FailedCount++
					} else {
						result.SkippedCount++
					}
					continue
				}
			}
		} else if objectMode && (execution == nil || !execution.retention) {
			tx.Rollback()
			result.SkippedCount++
			continue
		}
		var current os.FileInfo
		f, fileErr := root.Open(c.Path)
		if fileErr == nil {
			current, fileErr = f.Stat()
			f.Close()
		}
		missing := errors.Is(fileErr, os.ErrNotExist)
		if fileErr != nil && !missing {
			tx.Rollback()
			result.FailedCount++
			continue
		}
		changed := (c.info == nil && !missing) || (c.info != nil && !missing && (!current.Mode().IsRegular() || !os.SameFile(c.info, current) || c.info.Size() != current.Size() || !c.info.ModTime().Equal(current.ModTime())))
		if execution != nil && execution.retention && !missing {
			local, err := storage.LocalRetentionObject(r.dataRoot(), c.Path)
			changed = err != nil || c.retentionLocal == nil || *c.retentionLocal != local
		}
		if changed {
			tx.Rollback()
			result.SkippedCount++
			continue
		}
		var refs int64
		if protection.refs {
			objectKey := ""
			if archive != nil {
				objectKey = archive.ObjectKey
			}
			deleted, err := tx.ExecContext(ctx, r.bind(`DELETE FROM media_refs WHERE (path = ? OR (? <> '' AND path = ?)) AND kind = 'segment' AND COALESCE(business_event_id, '') = ''`), c.Path, objectKey, objectKey)
			if err != nil {
				tx.Rollback()
				return result, err
			}
			refs, _ = deleted.RowsAffected()
		}
		if _, err := tx.ExecContext(ctx, r.bind(`DELETE FROM segment_archive_attempts WHERE segment_id = ?`), c.SegmentID); err != nil {
			tx.Rollback()
			return result, err
		}
		if archive != nil {
			if _, err := tx.ExecContext(ctx, r.bind(`DELETE FROM segment_archives WHERE segment_id = ?`), c.SegmentID); err != nil {
				tx.Rollback()
				return result, err
			}
		}
		if _, err := tx.ExecContext(ctx, r.bind(`DELETE FROM segments WHERE segment_id = ?`), c.SegmentID); err != nil {
			tx.Rollback()
			return result, err
		}
		// An object-store failure must preserve ledger, index, playback refs
		// and local cache. Conditional deletion protects a replaced object.
		remoteDeleted := false
		if remoteCurrent != nil {
			objectCtx, cancel := context.WithTimeout(ctx, recordingCleanupObjectTimeout)
			removeErr := remoteStore.RemoveRecording(objectCtx, *remoteCurrent)
			cancel()
			if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				tx.Rollback()
				if errors.Is(removeErr, storage.ErrObjectChanged) {
					result.SkippedCount++
				} else {
					result.FailedCount++
				}
				continue
			}
			remoteDeleted = removeErr == nil
		}

		if !missing {
			if err := root.Remove(c.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				tx.Rollback()
				result.FailedCount++
				continue
			}
		}
		if err := tx.Commit(); err != nil {
			result.FailedCount++
			continue
		}
		result.DeletedCount++
		result.DeletedRefs += refs
		if !missing && current != nil {
			result.localDeleted++
			result.localBytes += current.Size()
		}
		if remoteDeleted {
			result.remoteDeleted++
			result.remoteBytes += remoteCurrent.Size
		}
		if archive != nil {
			if remoteDeleted {
				result.FreedBytes += remoteCurrent.Size
			}
		} else if !missing && current != nil {
			result.FreedBytes += current.Size()
		}
	}
	return result, nil
}
