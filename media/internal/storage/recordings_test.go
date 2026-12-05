package storage

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func recordingTestS3(t *testing.T, endpoint, access, secret string) *S3Storage {
	t.Helper()
	client, err := minio.New(strings.TrimPrefix(endpoint, "http://"), &minio.Options{Creds: credentials.NewStaticV4(access, secret, ""), Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	return &S3Storage{client: client, bucket: "test-bucket", prefix: "media"}
}

// Decode the SDK's real AWS streaming signature framing for an HTTP fixture;
// a TLS endpoint may use the ordinary unsigned-payload body instead.
func recordingRequestPayload(r *http.Request) (io.Reader, error) {
	if !strings.Contains(r.Header.Get("Content-Encoding"), "aws-chunked") && !strings.Contains(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		return r.Body, nil
	}
	reader := bufio.NewReader(r.Body)
	var decoded bytes.Buffer
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		hexSize := strings.SplitN(strings.TrimSpace(line), ";", 2)[0]
		size, err := strconv.ParseInt(hexSize, 16, 64)
		if err != nil {
			return nil, err
		}
		if size == 0 {
			return &decoded, nil
		}
		if _, err = io.CopyN(&decoded, reader, size); err != nil {
			return nil, err
		}
		if _, err = reader.ReadString('\n'); err != nil {
			return nil, err
		}
	}
}

func TestRecordingStorageStreamsUploadReadStatAndVersionedDelete(t *testing.T) {
	const key = "videos/recordings/2026/12/05/10/cam1/recording.mp4"
	modified := time.Date(2026, 12, 5, 1, 2, 3, 0, time.UTC)
	var stored []byte
	var deletedVersion, uploadedType string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/test-bucket/media/"+key {
			t.Errorf("wrong object key: %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.Method {
		case http.MethodPut:
			payload, err := recordingRequestPayload(r)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			stored, err = io.ReadAll(payload)
			if err != nil {
				t.Error(err)
			}
			uploadedType = r.Header.Get("Content-Type")
			w.Header().Set("ETag", `"recording-etag"`)
			w.Header().Set("x-amz-version-id", "version-1")
			w.WriteHeader(http.StatusOK)
		case http.MethodHead, http.MethodGet:
			w.Header().Set("ETag", `"recording-etag"`)
			w.Header().Set("x-amz-version-id", "version-1")
			w.Header().Set("Last-Modified", modified.Format(http.TimeFormat))
			w.Header().Set("Content-Length", strconv.Itoa(len(stored)))
			w.Header().Set("Content-Type", "video/mp4")
			if r.Method == http.MethodGet {
				_, _ = w.Write(stored)
			}
		case http.MethodDelete:
			deletedVersion = r.URL.Query().Get("versionId")
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()
	s := recordingTestS3(t, server.URL, "test-access", "test-secret")
	data := strings.Repeat("recorded-video-bytes", 20000)
	// Hide ReaderAt/Seeker: the API must accept an ordinary streaming reader.
	uploaded, err := s.PutRecording(context.Background(), key, io.LimitReader(strings.NewReader(data), int64(len(data))), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if uploaded.Key != key || uploaded.Size != int64(len(data)) || uploaded.ETag != "recording-etag" || uploaded.VersionID != "version-1" || uploadedType != "video/mp4" {
		t.Fatalf("wrong upload identity/type: %+v %s", uploaded, uploadedType)
	}
	stat, err := s.StatRecording(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if stat.ETag != uploaded.ETag || stat.Size != uploaded.Size || !stat.LastModified.Equal(modified) {
		t.Fatalf("wrong stat: %+v", stat)
	}
	body, err := s.OpenRecording(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	read, err := io.ReadAll(body)
	closeErr := body.Close()
	if err != nil || closeErr != nil || string(read) != data {
		t.Fatalf("recording read failed: %v %v", err, closeErr)
	}
	if err := s.RemoveRecording(context.Background(), stat); err != nil {
		t.Fatal(err)
	}
	if deletedVersion != "version-1" {
		t.Fatalf("versioned delete targeted %q", deletedVersion)
	}
	if _, ok := Storage(NewLocal(t.TempDir(), "test-secret")).(RecordingStorage); ok {
		t.Fatal("local storage must not opt into remote recording storage")
	}
}

type recordingZeroReader struct{}

func (recordingZeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestRecordingStorageMultipartUploadUsesSDKStreamingAndContext(t *testing.T) {
	const size = int64(17 << 20)
	var total int64
	parts := 0
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && q.Has("uploads"):
			if r.Header.Get("Content-Type") != "video/mp4" {
				t.Error("multipart content type lost")
			}
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><Bucket>test-bucket</Bucket><Key>media/segments/cam1/large.mp4</Key><UploadId>recording-upload</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut && q.Get("uploadId") == "recording-upload":
			payload, err := recordingRequestPayload(r)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			n, err := io.Copy(io.Discard, payload)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			total += n
			parts++
			mu.Unlock()
			w.Header().Set("ETag", fmt.Sprintf(`"part-%s"`, q.Get("partNumber")))
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && q.Get("uploadId") == "recording-upload":
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("x-amz-version-id", "large-version")
			_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><Location>http://example.invalid/video</Location><Bucket>test-bucket</Bucket><Key>media/segments/cam1/large.mp4</Key><ETag>"large-etag-2"</ETag></CompleteMultipartUploadResult>`)
		default:
			t.Errorf("unexpected multipart request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	s := recordingTestS3(t, server.URL, "test-access", "test-secret")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	obj, err := s.PutRecording(ctx, "segments/cam1/large.mp4", io.LimitReader(recordingZeroReader{}, size), size)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Size != size || obj.VersionID != "large-version" || obj.ETag != "large-etag-2" || total != size || parts < 2 {
		t.Fatalf("multipart upload incorrect: %+v total=%d parts=%d", obj, total, parts)
	}
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if _, err = s.PutRecording(cancelled, "segments/cam1/cancelled.mp4", strings.NewReader("x"), 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("upload ignored cancellation: %v", err)
	}
}

func TestRecordingStorageMissingDeniedAndChangedObjects(t *testing.T) {
	mode := "missing"
	deletes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "missing":
			w.WriteHeader(http.StatusNotFound)
			if r.Method != http.MethodHead {
				_, _ = io.WriteString(w, `<Error><Code>NoSuchKey</Code><Message>missing</Message></Error>`)
			}
		case "denied":
			w.WriteHeader(http.StatusForbidden)
			if r.Method != http.MethodHead {
				_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code><Message>permission denied</Message></Error>`)
			}
		case "changed":
			if r.Method == http.MethodDelete {
				deletes++
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("ETag", `"new-etag"`)
			w.Header().Set("x-amz-version-id", "new-version")
			w.Header().Set("Content-Length", "20")
			w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		}
	}))
	defer server.Close()
	s := recordingTestS3(t, server.URL, "test-access", "test-secret")
	for _, operation := range []func() error{func() error { _, err := s.StatRecording(context.Background(), "segments/cam1/missing.mp4"); return err }, func() error {
		body, err := s.OpenRecording(context.Background(), "segments/cam1/missing.mp4")
		if body != nil {
			body.Close()
		}
		return err
	}} {
		if err := operation(); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing object not mapped: %v", err)
		}
		mode = "denied"
		if err := operation(); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("permission failure hidden as missing: %v", err)
		}
		mode = "missing"
	}
	mode = "changed"
	for _, expected := range []RecordingObject{{Key: "segments/cam1/changed.mp4", Size: 20, ETag: "old-etag", VersionID: "new-version"}, {Key: "segments/cam1/changed.mp4", Size: 19, ETag: "new-etag", VersionID: "new-version"}, {Key: "segments/cam1/changed.mp4", Size: 20, ETag: "new-etag", VersionID: "old-version"}} {
		if err := s.RemoveRecording(context.Background(), expected); !errors.Is(err, ErrObjectChanged) {
			t.Fatalf("changed object deletion allowed: %+v %v", expected, err)
		}
	}
	if deletes != 0 {
		t.Fatal("changed recording was deleted")
	}
	for _, key := range []string{"segments/../basemaps/private.jpg", "/segments/cam1/a.mp4", "basemaps/private.jpg", "segments/cam1/../../secret"} {
		if _, err := s.StatRecording(context.Background(), key); !errors.Is(err, ErrObjectChanged) {
			t.Fatalf("unsafe key allowed: %q", key)
		}
	}
}

func TestRecordingStorageIDIsStableAcrossCredentialsAndChangesWithNamespace(t *testing.T) {
	first := recordingTestS3(t, "http://127.0.0.1:19000", "one", "secret-one")
	rotated := recordingTestS3(t, "http://127.0.0.1:19000", "two", "secret-two")
	if first.RecordingStorageID() != rotated.RecordingStorageID() {
		t.Fatal("credential rotation changed recording storage identity")
	}
	id := first.RecordingStorageID()
	if len(id) != 67 || strings.Contains(id, "secret") || strings.Contains(id, "127.0.0.1") {
		t.Fatalf("storage ID is not an opaque hash: %q", id)
	}
	rotated.prefix = "another"
	if id == rotated.RecordingStorageID() {
		t.Fatal("prefix change did not change recording namespace")
	}
	rotated.prefix = first.prefix
	rotated.bucket = "another-bucket"
	if id == rotated.RecordingStorageID() {
		t.Fatal("bucket change did not change recording namespace")
	}
	other := recordingTestS3(t, "http://127.0.0.1:19001", "one", "secret-one")
	if id == other.RecordingStorageID() {
		t.Fatal("endpoint change did not change recording namespace")
	}
}

func TestRecordingArchivesAndExportsAreProtectedFromGenericMediaCleanup(t *testing.T) {
	for _, key := range []string{"videos/recordings/2026/12/05/10/cam1/recording.mp4", "videos/exports/2026/12/05/10/cam1/export.mp4", "segments/cam1/legacy.mp4"} {
		if !validRecordingKey(key) {
			t.Fatalf("recording key rejected: %s", key)
		}
		_, protected := classifyObject(key)
		if protected == "" {
			t.Fatalf("recording can bypass indexed cleanup: %s", key)
		}
	}
	for _, key := range []string{"videos/clips/cam1/clip.mp4", "images/events/cam1/snap.jpg", "videos/recordings/../../clips/clip.mp4"} {
		if validRecordingKey(key) {
			t.Fatalf("non-recording key accepted: %s", key)
		}
	}
}

func TestRecordingStorageNetworkErrorsAreNotReportedAsMissing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("closed server was reached") }))
	s := recordingTestS3(t, server.URL, "test-access", "test-secret")
	server.Close()
	for _, operation := range []func(context.Context) error{
		func(ctx context.Context) error {
			_, err := s.StatRecording(ctx, "videos/recordings/cam1/recording.mp4")
			return err
		},
		func(ctx context.Context) error {
			body, err := s.OpenRecording(ctx, "videos/recordings/cam1/recording.mp4")
			if body != nil {
				body.Close()
			}
			return err
		},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		err := operation(ctx)
		cancel()
		if err == nil || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("network error was hidden as absent object: %v", err)
		}
	}
}
