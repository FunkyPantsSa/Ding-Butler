package grpcserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/media/internal/config"
	"github.com/ding-butler/mi-butler/media/internal/recorder"
	"github.com/ding-butler/mi-butler/media/internal/signer"
	"github.com/ding-butler/mi-butler/media/internal/storage"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type signingArchiveStorage struct {
	id         string
	host       string
	objects    map[string]storage.RecordingObject
	data       map[string][]byte
	uploads    []string
	signedKeys []string
}

var _ storage.RecordingStorage = (*signingArchiveStorage)(nil)

func (s *signingArchiveStorage) Put(key string, data []byte) error {
	s.data[key] = append([]byte(nil), data...)
	return nil
}
func (s *signingArchiveStorage) SignURL(key string, ttl int64) (string, int64, bool) {
	s.signedKeys = append(s.signedKeys, key)
	if ttl <= 0 {
		ttl = 300
	}
	return "https://" + s.host + "/test-bucket/media/" + key + "?signature=test-signature", time.Now().Add(time.Duration(ttl) * time.Second).UnixMilli(), true
}
func (s *signingArchiveStorage) RecordingStorageID() string { return s.id }
func (s *signingArchiveStorage) PutRecording(ctx context.Context, key string, source io.Reader, size int64) (storage.RecordingObject, error) {
	if err := ctx.Err(); err != nil {
		return storage.RecordingObject{}, err
	}
	data, err := io.ReadAll(source)
	if err != nil {
		return storage.RecordingObject{}, err
	}
	if int64(len(data)) != size {
		return storage.RecordingObject{}, fmt.Errorf("incomplete test recording")
	}
	object := storage.RecordingObject{Key: key, Size: size, ETag: fmt.Sprintf("%x", sha256.Sum256(data)), VersionID: "archive-version-1", LastModified: time.Now().UTC()}
	s.data[key], s.objects[key] = data, object
	s.uploads = append(s.uploads, key)
	return object, nil
}
func (s *signingArchiveStorage) StatRecording(ctx context.Context, key string) (storage.RecordingObject, error) {
	if err := ctx.Err(); err != nil {
		return storage.RecordingObject{}, err
	}
	object, ok := s.objects[key]
	if !ok {
		return storage.RecordingObject{}, os.ErrNotExist
	}
	return object, nil
}
func (s *signingArchiveStorage) OpenRecording(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, ok := s.data[key]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}
func (s *signingArchiveStorage) RemoveRecording(ctx context.Context, expected storage.RecordingObject) error {
	current, err := s.StatRecording(ctx, expected.Key)
	if err != nil {
		return err
	}
	if current.Size != expected.Size || current.ETag != expected.ETag || current.VersionID != expected.VersionID {
		return storage.ErrObjectChanged
	}
	delete(s.objects, expected.Key)
	delete(s.data, expected.Key)
	return nil
}

func newSigningArchiveFixture(t *testing.T) (*Server, *recorder.Recorder, *sql.DB, *signingArchiveStorage, string, string) {
	t.Helper()
	t.Setenv("PATH", "")
	root := t.TempDir()
	dbPath := filepath.Join(root, "media.db")
	rec, err := recorder.New(dbPath, filepath.Join(root, "segments"), filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 10, true, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rec.Close() })
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	const logicalPath = "segments/cam1/seg-original.mp4"
	abs := filepath.Join(root, filepath.FromSlash(logicalPath))
	if err = os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(abs, []byte("closed-recording-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	// This UTC evening belongs to the following Beijing date/hour.
	start := time.Date(2026, 12, 4, 18, 3, 4, 0, time.UTC).UnixMilli()
	if _, err = db.Exec(`INSERT INTO segments(segment_id,stream_id,path,start_pts,end_pts,start_wall_ms,end_wall_ms,codec,created_at) VALUES(?,?,?,?,?,?,?,?,?)`, "recording-sign-test", "cam1", logicalPath, start, start+5000, start, start+5000, "h264", start+5000); err != nil {
		t.Fatal(err)
	}
	objectStore := &signingArchiveStorage{id: "s3:test-original-bucket", host: "recordings.example.invalid", objects: map[string]storage.RecordingObject{}, data: map[string][]byte{}}
	rec.SetStorage(objectStore)
	sig := signer.New("test-local-signing-secret", "test-live-token-secret")
	server := &Server{rec: rec, cfg: config.Config{PublicBaseURL: "https://media.example.invalid"}, sig: sig}
	return server, rec, db, objectStore, logicalPath, abs
}

func TestRecordingSignURLUsesLocalPendingThenDatedArchiveAfterCacheRemoval(t *testing.T) {
	s, rec, _, objectStore, logicalPath, localPath := newSigningArchiveFixture(t)
	ctx := context.Background()
	request := &mediav1.SignMediaURLRequest{Path: logicalPath, TtlSeconds: 120}
	pending, err := s.SignMediaURL(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(pending.Url)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "media.example.invalid" || u.Path != "/files/"+logicalPath || !s.sig.VerifyPath(logicalPath, u.Query().Get("expires"), u.Query().Get("sig")) || pending.ExpiresAtMs <= time.Now().UnixMilli() {
		t.Fatalf("pending recording has no valid local signature: %+v", pending)
	}
	if len(objectStore.signedKeys) != 0 {
		t.Fatal("pending local recording was signed for object storage")
	}
	result, err := rec.ArchivePendingRecordings(ctx, 100)
	if err != nil || result.UploadedCount != 1 || result.FailedCount != 0 || result.PendingCount != 0 {
		t.Fatalf("archive=%+v err=%v", result, err)
	}
	const archiveKey = "videos/recordings/2026/12/05/02/cam1/seg-original.mp4"
	if len(objectStore.uploads) != 1 || objectStore.uploads[0] != archiveKey {
		t.Fatalf("archive key does not follow Beijing time: %v", objectStore.uploads)
	}
	assertArchiveURL := func(label string) {
		t.Helper()
		ack, err := s.SignMediaURL(ctx, request)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		u, err := url.Parse(ack.Url)
		if err != nil || u.Host != objectStore.host || u.Path != "/test-bucket/media/"+archiveKey || u.Query().Get("signature") != "test-signature" || ack.ExpiresAtMs <= time.Now().UnixMilli() {
			t.Fatalf("%s: wrong archive URL %+v (%v)", label, ack, err)
		}
	}
	assertArchiveURL("uploaded, cache still present")
	if err := os.Remove(localPath); err != nil {
		t.Fatal(err)
	}
	assertArchiveURL("uploaded, local cache removed")
}

func TestSignMediaURLFallsBackWhenAnS3MirrorIsMissing(t *testing.T) {
	s, rec, _, _, _, recordingPath := newSigningArchiveFixture(t)
	root := filepath.Dir(filepath.Dir(filepath.Dir(recordingPath)))
	const snapshot = "images/events/cam1/event.jpg"
	const clip = "videos/clips/cam1/event.mp4"
	for _, key := range []string{snapshot, clip} {
		filename := filepath.Join(root, filepath.FromSlash(key))
		if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte("local media"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	objectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("unexpected S3 request: %s %s", r.Method, r.URL.Path)
		}
		if r.URL.Path == "/bucket/"+snapshot {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", "11")
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
	}))
	defer objectServer.Close()
	objectStore, err := storage.NewS3(storage.S3Config{
		Endpoint: objectServer.URL, Bucket: "bucket", AccessKey: "test-key", SecretKey: "test-secret", Region: "us-east-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec.SetStorage(objectStore)
	snapshotAck, err := s.SignMediaURL(context.Background(), &mediav1.SignMediaURLRequest{Path: snapshot})
	if err != nil {
		t.Fatal(err)
	}
	snapshotURL, err := url.Parse(snapshotAck.GetUrl())
	if err != nil || snapshotURL.Path != "/files/"+snapshot || !s.sig.VerifyPath(snapshot, snapshotURL.Query().Get("expires"), snapshotURL.Query().Get("sig")) {
		t.Fatalf("snapshot should use a valid local signed URL: %v, %v", snapshotAck, err)
	}
	clipAck, err := s.SignMediaURL(context.Background(), &mediav1.SignMediaURLRequest{Path: clip})
	if err != nil || !strings.Contains(clipAck.GetUrl(), "X-Amz-Signature") {
		t.Fatalf("an existing S3 mirror should keep its S3 URL: %v, %v", clipAck, err)
	}
}

func TestRecordingSignURLRejectsChangedStorageAndCorruptArchiveLedger(t *testing.T) {
	s, rec, db, original, logicalPath, _ := newSigningArchiveFixture(t)
	ctx := context.Background()
	result, err := rec.ArchivePendingRecordings(ctx, 100)
	if err != nil || result.UploadedCount != 1 {
		t.Fatalf("archive=%+v %v", result, err)
	}
	replacement := &signingArchiveStorage{id: "s3:another-bucket", host: "wrong-bucket.example.invalid", objects: map[string]storage.RecordingObject{}, data: map[string][]byte{}}
	rec.SetStorage(replacement)
	ack, err := s.SignMediaURL(ctx, &mediav1.SignMediaURLRequest{Path: logicalPath, TtlSeconds: 120})
	if status.Code(err) != codes.Unavailable || ack != nil || len(replacement.signedKeys) != 0 {
		t.Fatalf("changed storage produced a wrong-bucket URL: %+v %v", ack, err)
	}
	rec.SetStorage(original)
	for _, key := range []string{"videos/recordings/2026/12/05/02/another-camera/seg-original.mp4", "videos/recordings/2026/12/04/02/cam1/seg-original.mp4", "images/events/cam1/snap-private.jpg", "segments/another-camera/seg-original.mp4", ""} {
		t.Run(key, func(t *testing.T) {
			if _, err := db.Exec(`UPDATE segment_archives SET object_key=? WHERE segment_id=?`, key, "recording-sign-test"); err != nil {
				t.Fatal(err)
			}
			before := len(original.signedKeys)
			ack, err := s.SignMediaURL(ctx, &mediav1.SignMediaURLRequest{Path: logicalPath, TtlSeconds: 120})
			if status.Code(err) != codes.Unavailable || ack != nil || len(original.signedKeys) != before {
				t.Fatalf("corrupt archive ledger was signed: %+v %v", ack, err)
			}
		})
	}
}

func TestNonRecordingMediaRetainsExistingStorageAndLocalSigning(t *testing.T) {
	s, rec, _, objectStore, _, _ := newSigningArchiveFixture(t)
	const snapshot = "images/snapshots/2026/12/05/02/cam1/snap-original.jpg"
	ack, err := s.SignMediaURL(context.Background(), &mediav1.SignMediaURLRequest{Path: snapshot, TtlSeconds: 120})
	if err != nil || !strings.HasPrefix(ack.GetUrl(), "https://recordings.example.invalid/test-bucket/media/"+snapshot+"?") || len(objectStore.signedKeys) != 1 || objectStore.signedKeys[0] != snapshot {
		t.Fatalf("snapshot object-store signing changed: %+v %v", ack, err)
	}
	rec.SetStorage(storage.NewLocal(t.TempDir(), "test-local-signing-secret"))
	ack, err = s.SignMediaURL(context.Background(), &mediav1.SignMediaURLRequest{Path: snapshot, TtlSeconds: 120})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(ack.Url)
	if err != nil || u.Host != "media.example.invalid" || u.Path != "/files/"+snapshot || !s.sig.VerifyPath(snapshot, u.Query().Get("expires"), u.Query().Get("sig")) {
		t.Fatalf("snapshot local signing changed: %+v %v", ack, err)
	}
}
