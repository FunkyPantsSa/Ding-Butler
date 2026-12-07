package recorder

import (
	"bytes"
	"context"
	"crypto/md5"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/storage"
)

type mediaArchiveTestBucket struct {
	mu      sync.Mutex
	objects map[string][]byte
	refuse  bool
	puts    int
}

func (b *mediaArchiveTestBucket) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := strings.TrimPrefix(req.URL.Path, "/bucket/")
	if req.URL.Path == "/bucket/" || req.URL.Path == "/bucket" {
		w.WriteHeader(http.StatusOK)
		return
	}
	data, exists := b.objects[key]
	if req.Method == http.MethodPut {
		b.puts++
		if b.refuse {
			http.Error(w, "write refused", http.StatusForbidden)
			return
		}
		if req.Header.Get("If-None-Match") != "*" {
			http.Error(w, "missing immutable write condition", http.StatusBadRequest)
			return
		}
		if exists {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		var body io.Reader = req.Body
		if req.Header.Get("X-Amz-Decoded-Content-Length") != "" {
			body = httputil.NewChunkedReader(body)
		}
		var err error
		data, err = io.ReadAll(body)
		if err != nil {
			http.Error(w, "invalid upload body", http.StatusBadRequest)
			return
		}
		b.objects[key] = data
	} else if !exists {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("ETag", fmt.Sprintf(`"%x"`, md5.Sum(data)))
	w.Header().Set("Last-Modified", "Mon, 07 Dec 2026 01:00:00 GMT")
	if req.Method != http.MethodPut {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	}
	if req.Method == http.MethodGet {
		_, _ = w.Write(data)
	}
}

func TestMediaArchiveRetriesAfterRestartAndProtectsPendingFiles(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	r, _ := newTestRecorderAt(t, root)
	installRetentionTestSchema(t, r)
	bucket := &mediaArchiveTestBucket{objects: make(map[string][]byte), refuse: true}
	server := httptest.NewServer(bucket)
	t.Cleanup(server.Close)
	backend, err := storage.FromConfig(r.recordDir, "test-secret", "s3", storage.S3Config{
		Endpoint: server.URL, Bucket: "bucket", AccessKey: "test-key", SecretKey: "test-secret", Region: "us-east-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	r.SetStorage(backend)
	key, _, err := r.GetSnapshotForPurpose(ctx, "cam1", 0, SnapshotEvent)
	if err != nil || !r.HasLocalMedia(key) || bucket.puts != 0 {
		t.Fatalf("capture must persist locally without calling S3: %q %v", key, err)
	}
	staged, err := os.ReadFile(filepath.Join(root, key))
	if err != nil {
		t.Fatal(err)
	}
	st := backend.(*storage.S3Storage)
	if err := r.processMediaArchives(ctx, st, time.Now()); err != nil {
		t.Fatal(err)
	}
	var failures int
	var next int64
	var receipt string
	if err := r.db.QueryRow(`SELECT failures,next_attempt_at,receipt FROM media_archive_jobs WHERE path=?`, key).Scan(&failures, &next, &receipt); err != nil || failures != 1 || next <= time.Now().UnixMilli() || receipt != "" {
		t.Fatalf("upload failure was not queued for retry: %d %d %q %v", failures, next, receipt, err)
	}
	if referenced, err := r.MediaReferenced(ctx, key); err != nil || !referenced {
		t.Fatalf("storage cleanup did not protect the last copy: %t %v", referenced, err)
	}
	if protected, _, err := r.retentionPathFacts(ctx, r.db, key, "", time.Now().UnixMilli()); err != nil || !protected {
		t.Fatalf("unified retention did not protect the last copy: %t %v", protected, err)
	}
	const old = "snapshots/cam1/snap_old.jpg"
	const temp = "videos/clips/cam1/clip_interrupted.tmp.mp4"
	for _, file := range []string{old, temp} {
		retentionTestFile(t, r, file, time.Now().Add(-24*time.Hour))
	}
	oldData, err := os.ReadFile(filepath.Join(root, old))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, _ := newTestRecorderAt(t, root)
	reopened.SetStorage(st)
	bucket.mu.Lock()
	bucket.refuse = false
	bucket.objects[old] = oldData
	bucket.mu.Unlock()
	retentionExec(t, reopened, `UPDATE media_archive_jobs SET next_attempt_at=0 WHERE path=?`, key)
	worker, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := reopened.StartMediaArchiver(worker); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var confirmed int
		err := reopened.db.QueryRow(`SELECT COUNT(*) FROM media_archive_jobs WHERE receipt<>''`).Scan(&confirmed)
		if err == nil && confirmed == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending and legacy files did not archive: confirmed=%d err=%v", confirmed, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	bucket.mu.Lock()
	uploaded := bytes.Clone(bucket.objects[key])
	_, tempArchived := bucket.objects[temp]
	puts := bucket.puts
	bucket.mu.Unlock()
	if !bytes.Equal(staged, uploaded) || tempArchived || !reopened.HasLocalMedia(key) || puts != 2 {
		t.Fatal("retry should archive the original bytes, reuse an identical object, skip working files and keep the staging grace period")
	}

	// The RustFS object may disappear after confirmation. Eviction must verify
	// it again, retain the local copy and schedule that copy for a fresh upload.
	bucket.mu.Lock()
	delete(bucket.objects, key)
	bucket.mu.Unlock()
	retentionExec(t, reopened, `UPDATE media_archive_jobs SET next_attempt_at=0 WHERE path=?`, key)
	if err := reopened.processMediaArchives(ctx, st, time.Now()); err != nil {
		t.Fatal(err)
	}
	if tracked, confirmed, err := reopened.StagedMediaState(ctx, key, st.RecordingStorageID()); err != nil || !tracked || confirmed || !reopened.HasLocalMedia(key) {
		t.Fatalf("missing archive did not return to pending: %t %t %v", tracked, confirmed, err)
	}
	if err := reopened.processMediaArchives(ctx, st, time.Now()); err != nil {
		t.Fatal(err)
	}
	retentionExec(t, reopened, `UPDATE media_archive_jobs SET next_attempt_at=0 WHERE path=?`, key)
	if err := reopened.processMediaArchives(ctx, st, time.Now()); err != nil {
		t.Fatal(err)
	}
	if reopened.HasLocalMedia(key) || reopened.db.QueryRow(`SELECT receipt FROM media_archive_jobs WHERE path=?`, key).Scan(&receipt) != sql.ErrNoRows {
		t.Fatal("confirmed archive did not release its local cache")
	}
	if remote, err := st.RetentionObject(ctx, key); err != nil || remote.Size != int64(len(staged)) {
		t.Fatalf("canonical object is missing after cache eviction: %+v %v", remote, err)
	}
}
