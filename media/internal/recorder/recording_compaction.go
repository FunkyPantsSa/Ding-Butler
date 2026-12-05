package recorder

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/storage"
	"github.com/google/uuid"
)

const recordingCompactDurationMS int64 = 10 * 60 * 1000
const recordingSourceGrace = 10 * time.Minute

var errRecordingCompactionStale = errors.New("source recording changed or became protected")

// A single encoder invocation has fixed codec parameters and contiguous CSV
// timestamps. Never concatenate unrelated sessions, synthetic frames or legacy
// files whose codec compatibility is unknown.
var recordingSessionPattern = regexp.MustCompile(`^seg_([0-9a-fA-F-]{36})_[0-9]{6,}\.mp4$`)

func recordingSession(s Segment) string {
	match := recordingSessionPattern.FindStringSubmatch(filepath.Base(s.Path))
	if len(match) != 2 || s.Codec != "h264" {
		return ""
	}
	return s.StreamID + "/" + match[1]
}

// Give the newest closed segments time to form a ten-minute recording. If the
// encoder is unavailable, merging fails repeatedly, or the stream stops, short
// recordings still follow the ordinary durable upload path.
func (r *Recorder) deferShortRecordingArchive(s Segment, now time.Time) bool {
	if !r.hasFFmpeg || recordingSession(s) == "" || s.EndWallMS-s.StartWallMS >= recordingCompactDurationMS {
		return false
	}
	// A stopped/reconnected session needs the same quiet window as the
	// consolidator. Uploading its freshly closed tail immediately would make
	// those files ineligible before a short final recording can be assembled.
	if s.EndWallMS > now.Add(-30*time.Second).UnixMilli() {
		return true
	}
	return s.EndWallMS > now.Add(-11*time.Minute).UnixMilli() && r.isRecordingRealStream(s.StreamID)
}

func (r *Recorder) compactRecordingBatch(ctx context.Context, now time.Time) (int, error) {
	if !r.hasFFmpeg || !r.compactionMu.TryLock() {
		return 0, nil
	}
	defer r.compactionMu.Unlock()
	// Archive rows cannot be created between candidate selection and commit.
	if !r.archiveMu.TryLock() {
		return 0, nil
	}
	defer r.archiveMu.Unlock()
	r.segmentFilesMu.Lock()
	defer r.segmentFilesMu.Unlock()
	p, err := r.recordingProtection(ctx)
	if err != nil {
		return 0, err
	}
	rows, err := r.db.QueryContext(ctx, `SELECT g.segment_id,g.stream_id,g.path,g.start_pts,g.end_pts,g.start_wall_ms,g.end_wall_ms,g.codec
 FROM segments g WHERE g.codec='h264' AND g.path LIKE '%/seg_%' AND g.path LIKE '%.mp4'
 AND NOT EXISTS(SELECT 1 FROM segment_archives a WHERE a.segment_id=g.segment_id)
 AND NOT EXISTS(SELECT 1 FROM segment_compaction_sources c WHERE c.source_id=g.segment_id)
 AND NOT `+p.predicate()+` ORDER BY g.start_wall_ms DESC LIMIT 4096`)
	if err != nil {
		return 0, err
	}
	var candidates []Segment
	for rows.Next() {
		var s Segment
		if err := rows.Scan(&s.SegmentID, &s.StreamID, &s.Path, &s.StartPTS, &s.EndPTS, &s.StartWallMS, &s.EndWallMS, &s.Codec); err != nil {
			rows.Close()
			return 0, err
		}
		if recordingSession(s) != "" && r.validRecordingPath(s) && s.EndWallMS > s.StartWallMS {
			candidates = append(candidates, s)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := recordingSession(candidates[i]), recordingSession(candidates[j])
		if a == b {
			return candidates[i].StartWallMS < candidates[j].StartWallMS
		}
		return a < b
	})
	var group []Segment
	completed, attempted := 0, 0
	var lastErr error
	flush := func() {
		if len(group) < 2 || attempted >= 4 || ctx.Err() != nil {
			group = nil
			return
		}
		first, last := group[0], group[len(group)-1]
		if last.EndWallMS-first.StartWallMS < recordingCompactDurationMS && last.EndWallMS > now.Add(-30*time.Second).UnixMilli() {
			group = nil
			return
		}
		attempted++
		if err := r.compactRecordingGroup(ctx, group, now, p); err != nil {
			// A new event can protect a source while FFmpeg is copying it.
			// The group rolls back safely and can be reconsidered next time.
			if !errors.Is(err, errRecordingCompactionStale) {
				lastErr = err
			}
		} else {
			completed++
		}
		group = nil
	}
	for _, s := range candidates {
		if len(group) > 0 {
			previous := group[len(group)-1]
			// CSV times round to milliseconds; do not collapse real missing time
			// or concatenate overlapping media into a misleading wall-clock span.
			if recordingSession(previous) != recordingSession(s) || s.StartWallMS != previous.EndWallMS || s.StartPTS != previous.EndPTS {
				flush()
			}
		}
		group = append(group, s)
		if s.EndWallMS-group[0].StartWallMS >= recordingCompactDurationMS {
			flush()
		}
	}
	flush()
	return completed, lastErr
}

func (r *Recorder) compactRecordingGroup(ctx context.Context, segments []Segment, now time.Time, p recordingProtection) error {
	first, last := segments[0], segments[len(segments)-1]
	workDir, err := os.MkdirTemp(filepath.Dir(filepath.Join(r.dataRoot(), filepath.FromSlash(first.Path))), ".consolidate-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(workDir)
	var list strings.Builder
	for _, s := range segments {
		filename := filepath.Join(r.dataRoot(), filepath.FromSlash(s.Path))
		info, err := os.Lstat(filename)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("source recording unavailable")
		}
		filename, err = filepath.Abs(filename)
		if err != nil {
			return err
		}
		fmt.Fprintf(&list, "file '%s'\nduration %.6f\n", strings.ReplaceAll(filename, "'", "'\\''"), float64(s.EndWallMS-s.StartWallMS)/1000)
	}
	listPath := filepath.Join(workDir, "recordings.txt")
	if err := os.WriteFile(listPath, []byte(list.String()), 0o600); err != nil {
		return err
	}
	output := filepath.Join(workDir, "complete.mp4")
	args := []string{"-y", "-loglevel", "error", "-f", "concat", "-safe", "0", "-i", listPath,
		"-map", "0:v:0", "-map", "0:a?", "-c", "copy", "-t", fmt.Sprintf("%.6f", float64(last.EndWallMS-first.StartWallMS)/1000), "-movflags", "+faststart", "-progress", "pipe:1", output}
	progress, err := exec.CommandContext(ctx, r.ffmpegBin, args...).Output()
	if err != nil {
		return fmt.Errorf("stream-copy recording consolidation failed: %w", err)
	}
	// A zero exit status alone is insufficient: ffmpeg can accept a truncated
	// source and successfully write a much shorter file. Verify copied packet
	// time before publishing or making any source eligible for reclamation.
	var copiedUS int64
	for _, line := range strings.Split(string(progress), "\n") {
		if value, ok := strings.CutPrefix(line, "out_time_us="); ok {
			if us, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil && us > copiedUS {
				copiedUS = us
			}
		}
	}
	expectedMS := last.EndWallMS - first.StartWallMS
	if copiedUS == 0 || copiedUS/1000 < expectedMS-1000 || copiedUS/1000 > expectedMS+1000 {
		return fmt.Errorf("consolidated packet duration does not match recording coverage")
	}
	info, err := os.Stat(output)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("consolidated recording is empty")
	}
	file, err := os.OpenFile(output, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	err = file.Sync()
	file.Close()
	if err != nil {
		return err
	}
	id := "recording_" + uuid.NewString()
	targetPath := filepath.ToSlash(filepath.Join(filepath.Dir(first.Path), id+".mp4"))
	target := filepath.Join(r.dataRoot(), filepath.FromSlash(targetPath))
	if err := os.Rename(output, target); err != nil {
		return err
	}
	if dir, err := os.Open(filepath.Dir(target)); err == nil {
		err = dir.Sync()
		dir.Close()
		if err != nil {
			os.Remove(target)
			return err
		}
	} else {
		os.Remove(target)
		return err
	}
	published := false
	defer func() {
		if !published {
			os.Remove(target)
		}
	}()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, s := range segments {
		if err := r.lockRecordingRow(ctx, tx, s.SegmentID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errRecordingCompactionStale
			}
			return err
		}
		var eligible bool
		err := tx.QueryRowContext(ctx, r.bind(`SELECT EXISTS(SELECT 1 FROM segments g WHERE g.segment_id=? AND g.path=?
 AND g.stream_id=? AND g.start_wall_ms=? AND g.end_wall_ms=?
 AND NOT EXISTS(SELECT 1 FROM segment_archives a WHERE a.segment_id=g.segment_id)
 AND NOT EXISTS(SELECT 1 FROM segment_compaction_sources c WHERE c.source_id=g.segment_id)
 AND NOT `+p.predicate()+`)`), s.SegmentID, s.Path, s.StreamID, s.StartWallMS, s.EndWallMS).Scan(&eligible)
		if err != nil {
			return err
		}
		if !eligible {
			return errRecordingCompactionStale
		}
	}
	_, err = tx.ExecContext(ctx, r.bind(`INSERT INTO segments(segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,codec,created_at)
 VALUES(?,?,?,?,?,?,?,?,?)`), id, first.StreamID, targetPath, first.StartPTS, last.EndPTS, first.StartWallMS, last.EndWallMS, first.Codec, now.UnixMilli())
	if err != nil {
		return err
	}
	for _, s := range segments {
		if _, err := tx.ExecContext(ctx, r.bind(`INSERT INTO segment_compaction_sources(source_id,target_id,retired_at) VALUES(?,?,?)`), s.SegmentID, id, now.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, r.bind(`DELETE FROM segment_archive_attempts WHERE segment_id=?`), s.SegmentID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	published = true
	return nil
}

func (r *Recorder) lockRecordingRow(ctx context.Context, tx *sql.Tx, id string) error {
	if r.dbDriver == "postgres" {
		var locked string
		return tx.QueryRowContext(ctx, r.bind(`SELECT segment_id FROM segments WHERE segment_id=? FOR UPDATE`), id).Scan(&locked)
	}
	result, err := tx.ExecContext(ctx, r.bind(`UPDATE segments SET path=path WHERE segment_id=?`), id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return sql.ErrNoRows
	}
	return err
}

// Retain old paths briefly so a page that already fetched short segments can
// finish playing them. Only redundant local sources are reclaimed here; cloud
// recordings and business-linked media continue using their retention policy.
func (r *Recorder) cleanupCompactedSources(ctx context.Context, now time.Time) error {
	r.segmentFilesMu.Lock()
	defer r.segmentFilesMu.Unlock()
	p, err := r.recordingProtection(ctx)
	if err != nil {
		return err
	}
	rows, err := r.db.QueryContext(ctx, r.bind(`SELECT g.segment_id,g.stream_id,g.path,g.start_pts,g.end_pts,g.start_wall_ms,g.end_wall_ms,g.codec,c.target_id
 FROM segment_compaction_sources c JOIN segments g ON g.segment_id=c.source_id
 WHERE c.retired_at<? AND NOT `+p.predicate()+` ORDER BY c.retired_at LIMIT 1000`), now.Add(-recordingSourceGrace).UnixMilli())
	if err != nil {
		return err
	}
	type retired struct {
		Segment
		targetID string
	}
	var pending []retired
	for rows.Next() {
		var s retired
		if err := rows.Scan(&s.SegmentID, &s.StreamID, &s.Path, &s.StartPTS, &s.EndPTS, &s.StartWallMS, &s.EndWallMS, &s.Codec, &s.targetID); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, s)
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
	for _, source := range pending {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !r.validRecordingPath(source.Segment) {
			continue
		}
		if !r.compactedSourceRedundant(ctx, source.Segment, source.targetID) {
			continue
		}
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if err := r.lockRecordingRow(ctx, tx, source.SegmentID); err != nil {
			tx.Rollback()
			continue
		}
		var eligible bool
		err = tx.QueryRowContext(ctx, r.bind(`SELECT EXISTS(SELECT 1 FROM segments g JOIN segment_compaction_sources c ON c.source_id=g.segment_id
 WHERE g.segment_id=? AND g.path=? AND c.target_id=? AND c.retired_at<?
 AND NOT EXISTS(SELECT 1 FROM segment_archives a WHERE a.segment_id=g.segment_id)
 AND NOT `+p.predicate()+`)`), source.SegmentID, source.Path, source.targetID, now.Add(-recordingSourceGrace).UnixMilli()).Scan(&eligible)
		if err != nil || !eligible {
			tx.Rollback()
			if err != nil {
				return err
			}
			continue
		}
		if p.refs {
			_, err = tx.ExecContext(ctx, r.bind(`DELETE FROM media_refs WHERE path=? AND kind='segment' AND COALESCE(business_event_id,'')=''`), source.Path)
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, r.bind(`DELETE FROM segments WHERE segment_id=?`), source.SegmentID)
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, r.bind(`DELETE FROM segment_compaction_sources WHERE source_id=?`), source.SegmentID)
		}
		if err != nil {
			tx.Rollback()
			return err
		}
		// Keep every source and its reference if the redundant file cannot be
		// removed. The consolidated target remains the canonical recording.
		err = root.Remove(source.Path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			tx.Rollback()
			continue
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (r *Recorder) compactedSourceRedundant(ctx context.Context, source Segment, targetID string) bool {
	var target Segment
	err := r.db.QueryRowContext(ctx, r.bind(`SELECT segment_id,stream_id,path,start_wall_ms,end_wall_ms FROM segments WHERE segment_id=?`), targetID).
		Scan(&target.SegmentID, &target.StreamID, &target.Path, &target.StartWallMS, &target.EndWallMS)
	if err != nil || !r.validRecordingPath(target) || target.StreamID != source.StreamID || target.StartWallMS > source.StartWallMS || target.EndWallMS < source.EndWallMS {
		return false
	}
	if file, err := os.Lstat(filepath.Join(r.dataRoot(), filepath.FromSlash(target.Path))); err == nil && file.Mode().IsRegular() && file.Size() > 0 {
		return true
	}
	a, err := r.recordingArchive(ctx, targetID)
	st, ok := r.Storage().(storage.RecordingStorage)
	if err != nil || !ok || !r.validRecordingArchive(target, a) || a.StorageID != st.RecordingStorageID() {
		return false
	}
	o, err := st.StatRecording(ctx, a.ObjectKey)
	return err == nil && archiveMatchesRecordingObject(a, o)
}
