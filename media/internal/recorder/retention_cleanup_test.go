package recorder

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/storage"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func installRetentionTestSchema(t *testing.T, r *Recorder) {
	t.Helper()
	schema, err := os.ReadFile("../../../bff/migrations/001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	businessSchema := string(schema)
	const matches = `CREATE TABLE rule_matches (id TEXT PRIMARY KEY, detection_event_id TEXT NOT NULL, occurred_at INTEGER NOT NULL, completed_at INTEGER NOT NULL);`
	businessSchema += matches
	if r.dbDriver == "postgres" {
		businessSchema = strings.ReplaceAll(businessSchema, "INTEGER PRIMARY KEY AUTOINCREMENT", "BIGSERIAL PRIMARY KEY")
		businessSchema = strings.ReplaceAll(businessSchema, "INTEGER", "BIGINT")
	}
	if _, err := r.db.Exec(businessSchema); err != nil {
		t.Fatal(err)
	}
}

func sqliteRetentionRecorder(t *testing.T) *Recorder {
	t.Helper()
	root := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	r, err := New(filepath.Join(root, "test.db"), filepath.Join(root, "segments"), filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 120, false, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	installRetentionTestSchema(t, r)
	return r
}

func retentionExec(t *testing.T, r *Recorder, sql string, args ...any) {
	t.Helper()
	if _, err := r.exec(sql, args...); err != nil {
		t.Fatal(err)
	}
}

func retentionTestFile(t *testing.T, r *Recorder, key string, ts time.Time) {
	t.Helper()
	file := filepath.Join(r.dataRoot(), filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("isolated fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, ts, ts); err != nil {
		t.Fatal(err)
	}
}

func retentionTestDetection(t *testing.T, r *Recorder, id string, at int64) {
	t.Helper()
	retentionExec(t, r, `INSERT INTO detection_events(event_id,session_id,stream_id,type,confidence,pts,wall_time_ms,calibration_version,created_at)
 VALUES (?,'test-session','cam1','person',1,1,?,1,?)`, id, at, at)
}

func retentionTestSegment(t *testing.T, r *Recorder, id string, start, end time.Time) Segment {
	t.Helper()
	seg := Segment{SegmentID: id, StreamID: "cam1", Path: "segments/cam1/" + id + ".mp4", StartWallMS: start.UnixMilli(), EndWallMS: end.UnixMilli(), Codec: "h264"}
	retentionTestFile(t, r, seg.Path, end)
	retentionExec(t, r, `INSERT INTO segments(segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,codec,created_at)
 VALUES (?,?,?,1,2,?,?,?,?)`, seg.SegmentID, seg.StreamID, seg.Path, seg.StartWallMS, seg.EndWallMS, seg.Codec, seg.EndWallMS)
	return seg
}

func retentionWantRow(t *testing.T, r *Recorder, table, column, key string, want bool) {
	t.Helper()
	var found bool
	err := r.db.QueryRow(r.bind(`SELECT EXISTS(SELECT 1 FROM `+table+` WHERE `+column+`=?)`), key).Scan(&found)
	if err != nil || found != want {
		t.Fatalf("%s %q exists=%v, want %v, err=%v", table, key, found, want, err)
	}
}

func retentionWantFile(t *testing.T, r *Recorder, key string, want bool) {
	t.Helper()
	_, err := os.Stat(filepath.Join(r.dataRoot(), filepath.FromSlash(key)))
	if want && err != nil || !want && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file %s exists want=%v, err=%v", key, want, err)
	}
}

func waitRetentionJob(t *testing.T, r *Recorder, id string) RetentionJob {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for {
		job, err := r.GetRetention(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if job.State != "running" {
			return job
		}
		select {
		case <-ctx.Done():
			t.Fatalf("job did not finish: %+v", job)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestUnifiedRetentionSQLiteFrozenThreeHourPlan(t *testing.T) {
	r := sqliteRetentionRecorder(t)
	ctx := context.Background()
	now := time.Now()
	old, recent := now.Add(-4*time.Hour), now.Add(-2*time.Hour)
	retentionTestDetection(t, r, "old", old.UnixMilli())
	retentionTestDetection(t, r, "recent", recent.UnixMilli())
	retentionTestDetection(t, r, "moves-to-cutoff", old.UnixMilli())
	oldSeg := retentionTestSegment(t, r, "closed-old", old.Add(-time.Minute), old)
	crossing := retentionTestSegment(t, r, "crossing", old, recent)
	scratch := "tmp/clip-concat/clip_stale_concat.txt"
	freshScratch := "recording-export-sample/recording-fresh.mp4"
	base := "basemaps/cam1/base_keep.jpg"
	orphan := "segments/cam1/seg_cam1_" + fmt.Sprint(old.UnixMilli()) + "_" + uuid.NewString() + ".jpg"
	activeSession := uuid.NewString()
	activeMP4 := "segments/cam1/seg_" + activeSession + "_000001.mp4"
	r.mu.Lock()
	r.activeRecordingSessions["cam1/"+activeSession] = struct{}{}
	r.mu.Unlock()
	for _, key := range []string{scratch, base, orphan, activeMP4, "recording-range-export-crash/recordings.txt", "segments/cam1/.consolidate-crash/complete.mp4"} {
		retentionTestFile(t, r, key, old)
	}
	retentionTestFile(t, r, freshScratch, recent)
	preview, err := r.PreviewRetention(ctx, 3)
	if err != nil || preview.BeforeMS < now.Add(-3*time.Hour).UnixMilli() || preview.BeforeMS > time.Now().Add(-3*time.Hour).UnixMilli() || preview.Database.Candidates != 3 || preview.Local.Candidates != 5 || preview.Local.Protected != 1 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	retentionWantRow(t, r, "detection_events", "event_id", "old", true)
	retentionWantFile(t, r, scratch, true)
	if _, err := r.StartRetention(ctx, preview.ID, false, false); !errors.Is(err, ErrRetentionRequest) {
		t.Fatalf("unconfirmed start err=%v", err)
	}
	retentionTestDetection(t, r, "backfilled-after-preview", old.UnixMilli())
	retentionExec(t, r, `UPDATE detection_events SET wall_time_ms=? WHERE event_id='moves-to-cutoff'`, preview.BeforeMS)
	job, err := r.StartRetention(ctx, preview.ID, true, false)
	if err != nil || job.BeforeMS != preview.BeforeMS {
		t.Fatalf("start=%+v err=%v", job, err)
	}
	job = waitRetentionJob(t, r, job.ID)
	if job.State != "completed" || job.Database.Deleted != 2 || job.Local.Deleted != 5 || job.Skipped != 1 || job.Remaining != 0 {
		t.Fatalf("job=%+v", job)
	}
	for _, id := range []string{"recent", "moves-to-cutoff", "backfilled-after-preview"} {
		retentionWantRow(t, r, "detection_events", "event_id", id, true)
	}
	retentionWantRow(t, r, "detection_events", "event_id", "old", false)
	retentionWantRow(t, r, "segments", "segment_id", oldSeg.SegmentID, false)
	retentionWantRow(t, r, "segments", "segment_id", crossing.SegmentID, true)
	retentionWantFile(t, r, crossing.Path, true)
	retentionWantFile(t, r, oldSeg.Path, false)
	retentionWantFile(t, r, base, true)
	retentionWantFile(t, r, freshScratch, true)
	retentionWantFile(t, r, scratch, false)
	retentionWantFile(t, r, orphan, false)
	retentionWantFile(t, r, activeMP4, true)
	idempotent, err := r.StartRetention(ctx, preview.ID, true, false)
	if err != nil || idempotent.ID != job.ID || idempotent.State != "completed" {
		t.Fatalf("repeated confirmation=%+v err=%v", idempotent, err)
	}
}

func TestUnifiedRetentionThreeHoursPostgresRustFS(t *testing.T) {
	endpoint := os.Getenv("TEST_RETENTION_RUSTFS_URL")
	if endpoint == "" {
		t.Skip("TEST_RETENTION_RUSTFS_URL is not configured for a disposable RustFS instance")
	}
	factory := cleanupJobPostgresFactory(t)
	r := factory()
	installRetentionTestSchema(t, r)
	ctx := context.Background()
	target, err := url.Parse(endpoint)
	if err != nil || target.Host == "" {
		t.Fatal("invalid disposable RustFS address")
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var refuseDelete atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodDelete && refuseDelete.Load() && strings.Contains(req.URL.Path, "/snap_retry.jpg") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<Error><Code>AccessDenied</Code></Error>`))
			return
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	st, err := storage.NewS3(storage.S3Config{
		Endpoint: server.URL, AccessKey: "test-retention-access-key", SecretKey: "test-retention-secret-key",
		Region: "us-east-1", Bucket: "retention-" + uuid.NewString(), Prefix: "fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	r.SetStorage(st)
	now := time.Now()
	old, recent := now.Add(-4*time.Hour), now.Add(-2*time.Hour)
	retentionTestDetection(t, r, "old", old.UnixMilli())
	retentionTestDetection(t, r, "new", recent.UnixMilli())
	archived := retentionTestSegment(t, r, "archived-old", old.Add(-time.Minute), old)
	unarchived := retentionTestSegment(t, r, "unarchived-old", old.Add(-time.Minute), old)
	crossing := retentionTestSegment(t, r, "crossing", old, recent)
	archiveKey := archivedMediaPath("videos/recordings", archived.StreamID, "archived-old.mp4", time.UnixMilli(archived.StartWallMS))
	source := []byte("test footage")
	obj, err := st.PutRecording(ctx, archiveKey, bytes.NewReader(source), int64(len(source)))
	if err != nil {
		t.Fatal(err)
	}
	retentionExec(t, r, `INSERT INTO segment_archives(segment_id,storage_id,object_key,size_bytes,etag,version_id,archived_at) VALUES (?,?,?,?,?,?,?)`, archived.SegmentID, st.RecordingStorageID(), archiveKey, obj.Size, obj.ETag, obj.VersionID, now.UnixMilli())

	oldImage := "images/events/cam1/snap_old.jpg"
	retryImage := "images/events/cam1/snap_retry.jpg"
	newImage := "images/events/cam1/snap_new.jpg"
	protectedImage := "images/events/cam1/snap_protected.jpg"
	for _, row := range []struct {
		id, status, key string
		at              time.Time
	}{
		{"done", "notified", oldImage, old}, {"retry", "confirmed", retryImage, old},
		{"current", "notified", newImage, recent}, {"pending", "notified", protectedImage, old},
	} {
		retentionExec(t, r, `INSERT INTO business_events(id,stream_id,event_type,severity,dedup_key,detection_event_ids_json,status,occurred_at,created_at)
 VALUES (?,'cam1','test','info',?,'[]',?,?,?)`, row.id, row.id, row.status, row.at.UnixMilli(), row.at.UnixMilli())
		retentionExec(t, r, `INSERT INTO media_refs(ref_id,business_event_id,stream_id,kind,path,created_at) VALUES (?,?,'cam1','snapshot',?,?)`, row.id, row.id, row.key, row.at.UnixMilli())
		retentionTestFile(t, r, row.key, now) // late copy; the captured time lives in SQL
		if err := st.Put(row.key, []byte("test image")); err != nil {
			t.Fatal(err)
		}
	}
	retentionExec(t, r, `INSERT INTO notification_outbox(id,business_event_id,channel,payload_json,status,created_at) VALUES ('pending-msg','pending','test','{}','pending',?)`, old.UnixMilli())
	overview, err := storage.NewAdmin(st, r.MediaReferenced).Overview(ctx)
	if err != nil || overview.Partial || overview.ObjectsCount != 5 || overview.ReferencedCount != 4 || len(overview.Kinds) != 2 || overview.Kinds[0].Kind != "event" || overview.Kinds[1].Kind != "recording" {
		t.Fatalf("RustFS overview: %+v err=%v", overview, err)
	}
	scratch := "recording-export-interrupted/recording-restored.mp4"
	retentionTestFile(t, r, scratch, old)
	preview, err := r.PreviewRetention(ctx, 3)
	if err != nil || !preview.RustFSActive || preview.RustFS.Candidates != 3 || preview.Local.Candidates != 5 || preview.Database.Candidates != 5 || preview.Database.Protected != 1 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	refuseDelete.Store(true)
	job, err := r.StartRetention(ctx, preview.ID, true, false)
	if err != nil || job.BeforeMS != preview.BeforeMS {
		t.Fatalf("start=%+v err=%v", job, err)
	}
	job = waitRetentionJob(t, r, job.ID)
	if job.State != "completed_with_errors" || job.Failed != 1 || job.Local.Deleted != 5 || job.Database.Deleted != 5 || job.RustFS.Deleted != 2 {
		t.Fatalf("after simulated RustFS denial: %+v", job)
	}
	retentionWantRow(t, r, "business_events", "id", "done", false)
	retentionWantRow(t, r, "business_events", "id", "pending", true)
	retentionWantRow(t, r, "business_events", "id", "current", true)
	retentionWantRow(t, r, "detection_events", "event_id", "old", false)
	retentionWantRow(t, r, "detection_events", "event_id", "new", true)
	retentionWantFile(t, r, oldImage, false)
	retentionWantFile(t, r, scratch, false)
	retentionWantFile(t, r, archived.Path, false)
	retentionWantFile(t, r, unarchived.Path, false)
	retentionWantFile(t, r, crossing.Path, true)
	retentionWantRow(t, r, "segments", "segment_id", crossing.SegmentID, true)
	retentionWantRow(t, r, "segment_archives", "segment_id", archived.SegmentID, false)
	for _, key := range []string{oldImage, archiveKey} {
		if _, err := st.RetentionObject(ctx, key); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("RustFS object %s should have been removed: %v", key, err)
		}
	}
	for _, key := range []string{newImage, protectedImage, retryImage} {
		if _, err := st.RetentionObject(ctx, key); err != nil {
			t.Fatalf("RustFS object %s should still exist: %v", key, err)
		}
	}

	// Reopen the recorder on the same isolated stores. The retry still uses the
	// original cutoff and the persisted RustFS candidate, even after its SQL
	// reference was successfully removed by the first attempt.
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	resumer := factory()
	resumer.SetStorage(st)
	refuseDelete.Store(false)
	resumed, err := resumer.StartRetention(ctx, job.ID, true, true)
	if err != nil || resumed.BeforeMS != preview.BeforeMS {
		t.Fatalf("resume=%+v err=%v", resumed, err)
	}
	resumed = waitRetentionJob(t, resumer, resumed.ID)
	if resumed.State != "completed" || resumed.RustFS.Deleted != 3 || resumed.Failed != 0 {
		t.Fatalf("resumed=%+v", resumed)
	}
	if _, err := st.RetentionObject(ctx, retryImage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("RustFS retry image should have been removed: %v", err)
	}
}

func TestUnifiedRetentionRustFSProtectsKeysWithHistoricalVersions(t *testing.T) {
	endpoint := os.Getenv("TEST_RETENTION_RUSTFS_URL")
	if endpoint == "" {
		t.Skip("TEST_RETENTION_RUSTFS_URL is not configured for a disposable RustFS instance")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		t.Fatal("invalid disposable RustFS address")
	}
	ctx := context.Background()
	bucket := "retention-versioned-" + uuid.NewString()
	const access, secret = "test-retention-access-key", "test-retention-secret-key"
	client, err := minio.New(u.Host, &minio.Options{Creds: credentials.NewStaticV4(access, secret, ""), Region: "us-east-1", Secure: u.Scheme == "https"})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.MakeBucket(ctx, bucket, minio.MakeBucketOptions{Region: "us-east-1"}); err != nil {
		t.Fatal(err)
	}
	if err := client.EnableVersioning(ctx, bucket); err != nil {
		t.Fatal(err)
	}
	r := sqliteRetentionRecorder(t)
	remote, err := storage.NewS3(storage.S3Config{Endpoint: endpoint, AccessKey: access, SecretKey: secret, Bucket: bucket, Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	r.SetStorage(remote)
	old := time.Now().Add(-4 * time.Hour)
	key := fmt.Sprintf("images/snapshots/cam1/snap_%d_%s.jpg", old.UnixMilli(), uuid.NewString())
	for _, body := range []string{"history", "current"} {
		if err := remote.Put(key, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	object, err := remote.RetentionObject(ctx, key)
	if err != nil || object.Version == "" {
		t.Fatalf("expected RustFS versioning, object=%+v err=%v", object, err)
	}
	scratch := "recording-export-test/recording-old.mp4"
	retentionTestFile(t, r, scratch, old)
	preview, err := r.PreviewRetention(ctx, 3)
	if err != nil || preview.RustFS.Protected != 1 || preview.RustFS.Candidates != 0 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	job, err := r.StartRetention(ctx, preview.ID, true, false)
	if err != nil {
		t.Fatal(err)
	}
	job = waitRetentionJob(t, r, job.ID)
	if job.State != "completed" || job.Local.Deleted != 1 {
		t.Fatalf("job=%+v", job)
	}
	current, err := remote.RetentionObject(ctx, key)
	if err != nil || current.Version != object.Version {
		t.Fatalf("current version should remain visible, object=%+v err=%v", current, err)
	}
}

func TestUnifiedRetentionHonorsChangedReferencesAndFiles(t *testing.T) {
	r := sqliteRetentionRecorder(t)
	ctx := context.Background()
	old := time.Now().Add(-4 * time.Hour)
	referenced := "images/snapshots/cam1/snap_calibration.jpg"
	replaced := "images/snapshots/cam1/snap_replaced.jpg"
	for _, key := range []string{referenced, replaced} {
		retentionTestFile(t, r, key, old)
	}
	longer, err := r.PreviewRetention(ctx, 5)
	if err != nil || longer.Local.Candidates != 0 {
		t.Fatalf("5 hour preview=%+v err=%v", longer, err)
	}
	preview, err := r.PreviewRetention(ctx, 3)
	if err != nil || preview.Local.Candidates != 2 {
		t.Fatalf("3 hour preview=%+v err=%v", preview, err)
	}
	retentionExec(t, r, `INSERT INTO calibrations(stream_id,version,resolution_w,resolution_h,polygons_json,snapshot_ref,created_at)
 VALUES ('cam1',1,32,32,'{}',?,?)`, referenced, time.Now().UnixMilli())
	file := filepath.Join(r.dataRoot(), replaced)
	if err := os.Rename(file, file+".old"); err != nil {
		t.Fatal(err)
	}
	retentionTestFile(t, r, replaced, old)
	job, err := r.StartRetention(ctx, preview.ID, true, false)
	if err != nil {
		t.Fatal(err)
	}
	job = waitRetentionJob(t, r, job.ID)
	if job.State != "completed" || job.Skipped != 2 || job.Local.Deleted != 0 {
		t.Fatalf("job=%+v", job)
	}
	retentionWantFile(t, r, referenced, true)
	retentionWantFile(t, r, replaced, true)
}
