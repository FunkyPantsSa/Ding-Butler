package storage

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func TestLocalPutAndSign(t *testing.T) {
	dir := t.TempDir()
	ls := NewLocal(dir, "test-secret")

	rel := "snapshots/cam1/snap_123.jpg"
	if err := ls.Put(rel, []byte("fake-jpeg-data")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	b, err := os.ReadFile(abs)
	if err != nil {
		t.Fatalf("file not written: %v", err)
	}
	if string(b) != "fake-jpeg-data" {
		t.Fatalf("content mismatch: got %q", b)
	}

	u, exp, ok := ls.SignURL(rel, 300)
	if !ok {
		t.Fatalf("SignURL ok=false")
	}
	if !strings.HasPrefix(u, "/files/") {
		t.Fatalf("url does not start with /files/: %s", u)
	}
	if !strings.Contains(u, "expires=") || !strings.Contains(u, "sig=") {
		t.Fatalf("url missing expires/sig params: %s", u)
	}
	if exp <= 0 {
		t.Fatalf("expiresAtMS <= 0: %d", exp)
	}
}

func TestLocalSignURLMatchesSignerAlgorithm(t *testing.T) {
	// Regression: the URL must be verifiable by media/internal/signer.VerifyPath,
	// which uses the same "{path}:{expires}" HMAC-SHA256 hex scheme.
	dir := t.TempDir()
	ls := NewLocal(dir, "change-me-media-secret")
	u, exp, ok := ls.SignURL("clips/cam1/clip_x.mp4", 60)
	if !ok {
		t.Fatalf("SignURL ok=false")
	}
	q := strings.SplitN(u, "?", 2)
	if len(q) != 2 {
		t.Fatalf("bad url: %s", u)
	}
	sig := ""
	for _, kv := range strings.Split(q[1], "&") {
		parts := strings.SplitN(kv, "=", 2)
		if len(parts) == 2 && parts[0] == "sig" {
			sig = parts[1]
		}
	}
	if sig == "" {
		t.Fatalf("no sig param in url: %s", u)
	}
	expected := ls.compute("clips/cam1/clip_x.mp4:" + strconv.FormatInt(exp, 10))
	if sig != expected {
		t.Fatalf("sig %q != expected %q", sig, expected)
	}
}

func TestS3SignURL(t *testing.T) {
	// Offline test: minio.New only builds the client locally (no network),
	// and PresignedGetObject computes the signature in-process.
	client, err := minio.New("127.0.0.1:19000", &minio.Options{
		Creds:  credentials.NewStaticV4("test-key", "test-secret", ""),
		Secure: false,
		Region: "us-east-1",
	})
	if err != nil {
		t.Fatalf("minio client: %v", err)
	}
	st := &S3Storage{client: client, bucket: "test-bucket", prefix: ""}

	u, exp, ok := st.SignURL("snapshots/cam1/a.jpg", 300)
	if !ok {
		t.Fatalf("SignURL snapshot ok=false")
	}
	if !strings.Contains(u, "X-Amz-Signature") {
		t.Fatalf("url missing X-Amz-Signature: %s", u)
	}
	if !strings.Contains(u, "snapshots/cam1/a.jpg") {
		t.Fatalf("url missing object key: %s", u)
	}
	if exp <= 0 {
		t.Fatalf("expiresAtMS <= 0: %d", exp)
	}

	// Uploaded recording segments can be signed once their upload ledger says
	// they are stored here; local-only legacy segments are filtered by callers.
	u, _, ok = st.SignURL("segments/cam1/s.mp4", 300)
	if !ok || !strings.Contains(u, "segments/cam1/s.mp4") {
		t.Fatalf("SignURL uploaded recording failed")
	}
	filename := "export_20261205_120000_12345678.mp4"
	u, exp, ok = st.SignDownloadURL("videos/exports/2026/12/05/20/cam1/"+filename, filename, 600)
	parsed, err := url.Parse(u)
	if !ok || err != nil || exp <= 0 || parsed.Query().Get("X-Amz-Signature") == "" || parsed.Query().Get("response-content-disposition") != `attachment; filename="`+filename+`"` {
		t.Fatalf("export URL does not request an attachment: %q %d %v", u, exp, err)
	}
	if _, _, ok := st.SignDownloadURL("videos/exports/cam1/export.mp4", `bad"\r\nfile.mp4`, 60); ok {
		t.Fatal("unsafe download filename accepted")
	}
}

func TestS3PrefixKey(t *testing.T) {
	client, err := minio.New("127.0.0.1:19000", &minio.Options{
		Creds:  credentials.NewStaticV4("k", "s", ""),
		Secure: false,
	})
	if err != nil {
		t.Fatalf("minio client: %v", err)
	}
	st := &S3Storage{client: client, bucket: "b", prefix: "media"}
	if got := st.key("snapshots/cam1/a.jpg"); got != "media/snapshots/cam1/a.jpg" {
		t.Fatalf("key with prefix: got %q", got)
	}
	stNoPrefix := &S3Storage{client: client, bucket: "b", prefix: ""}
	if got := stNoPrefix.key("snapshots/cam1/a.jpg"); got != "snapshots/cam1/a.jpg" {
		t.Fatalf("key without prefix: got %q", got)
	}
}

func TestS3ArchivedPathsUploadAndSignTheSameKey(t *testing.T) {
	type upload struct{ path, contentType string }
	uploads := make(chan upload, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("unexpected S3 request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		uploads <- upload{r.URL.Path, r.Header.Get("Content-Type")}
		w.Header().Set("ETag", `"test-etag"`)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	client, err := minio.New(strings.TrimPrefix(srv.URL, "http://"), &minio.Options{
		Creds: credentials.NewStaticV4("test-key", "test-secret", ""), Region: "us-east-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	st := &S3Storage{client: client, bucket: "test-bucket", prefix: "media"}
	for _, tc := range []struct {
		key         string
		contentType string
	}{
		{"basemaps/2026/12/04/21/cam1/base.jpg", "image/jpeg"},
		{"images/snapshots/2026/12/04/21/cam1/snap.jpg", "image/jpeg"},
		{"images/events/2026/12/04/21/cam1/snap.jpg", "image/jpeg"},
		{"images/clip-previews/2026/12/04/21/cam1/clip.jpg", "image/jpeg"},
		{"videos/clips/2026/12/04/21/cam1/clip.mp4", "video/mp4"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			if err := st.Put(tc.key, []byte("media-content")); err != nil {
				t.Fatal(err)
			}
			uploaded := <-uploads
			wantPath := "/test-bucket/media/" + tc.key
			if uploaded.path != wantPath || uploaded.contentType != tc.contentType {
				t.Fatalf("uploaded %q (%s), want %q (%s)", uploaded.path, uploaded.contentType, wantPath, tc.contentType)
			}
			signed, _, ok := st.SignURL(tc.key, 300)
			if !ok {
				t.Fatal("archived path was not signed")
			}
			u, err := url.Parse(signed)
			if err != nil {
				t.Fatal(err)
			}
			if u.Path != wantPath || u.Query().Get("X-Amz-Signature") == "" {
				t.Fatalf("signed URL does not address uploaded object: %s", signed)
			}
		})
	}
}

func TestNormalizeEndpoint(t *testing.T) {
	cases := []struct {
		endpoint string
		secure   bool
		wantHost string
		wantSec  bool
	}{
		{"https://s3.cn-north-1.amazonaws.com.cn", true, "s3.cn-north-1.amazonaws.com.cn", true},
		{"http://127.0.0.1:9000", true, "127.0.0.1:9000", false},
		{"127.0.0.1:9000", false, "127.0.0.1:9000", false},
		{"play.min.io", true, "play.min.io", true},
	}
	for _, c := range cases {
		host, sec := normalizeEndpoint(c.endpoint, c.secure)
		if host != c.wantHost || sec != c.wantSec {
			t.Fatalf("normalizeEndpoint(%q, %v) = (%q, %v), want (%q, %v)", c.endpoint, c.secure, host, sec, c.wantHost, c.wantSec)
		}
	}
}

func TestFromConfigDriverSelection(t *testing.T) {
	recordDir := filepath.Join(t.TempDir(), "data", "segments")

	// Local paths (no network):
	st, err := FromConfig(recordDir, "secret", "", S3Config{})
	if err != nil {
		t.Fatalf("FromConfig(local): %v", err)
	}
	if _, isLocal := st.(*LocalStorage); !isLocal {
		t.Fatalf("empty driver without bucket should build LocalStorage, got %T", st)
	}

	// driver=s3 but bucket missing -> Local fallback (no network).
	st, err = FromConfig(recordDir, "secret", "s3", S3Config{Endpoint: "http://127.0.0.1:19000"})
	if err != nil {
		t.Fatalf("FromConfig(s3-no-bucket): %v", err)
	}
	if _, isLocal := st.(*LocalStorage); !isLocal {
		t.Fatalf("driver=s3 without bucket should fall back to LocalStorage, got %T", st)
	}

	// driver=s3 but endpoint missing -> Local fallback (no network).
	st, err = FromConfig(recordDir, "secret", "s3", S3Config{Bucket: "test-bucket"})
	if err != nil {
		t.Fatalf("FromConfig(s3-no-endpoint): %v", err)
	}
	if _, isLocal := st.(*LocalStorage); !isLocal {
		t.Fatalf("driver=s3 without endpoint should fall back to LocalStorage, got %T", st)
	}

	// S3 paths: answer the bucket HEAD check in-process so no real network is touched.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	full := S3Config{Endpoint: srv.URL, Bucket: "test-bucket", Region: "us-east-1", Secure: false}

	// Explicit s3 driver with bucket+endpoint -> S3.
	st, err = FromConfig(recordDir, "secret", "s3", full)
	if err != nil {
		t.Fatalf("FromConfig(s3): %v", err)
	}
	if _, isS3 := st.(*S3Storage); !isS3 {
		t.Fatalf("driver=s3 with bucket+endpoint should build S3Storage, got %T", st)
	}

	// Empty driver with non-empty bucket -> auto S3.
	st, err = FromConfig(recordDir, "secret", "", full)
	if err != nil {
		t.Fatalf("FromConfig(auto): %v", err)
	}
	if _, isS3 := st.(*S3Storage); !isS3 {
		t.Fatalf("empty driver with bucket should auto-select S3, got %T", st)
	}
}
