package storage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func adminFile(t *testing.T, root, key string, age time.Duration) {
	t.Helper()
	name := filepath.Join(root, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-age)
	if err := os.Chtimes(name, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

func TestAdminLocalListsPaginatesAndCleansOnlyUnreferencedExpiredMedia(t *testing.T) {
	root := t.TempDir()
	old := 40 * 24 * time.Hour
	for _, key := range []string{"basemaps/cam/base_old.jpg", "segments/cam/segment.mp4", "images/events/cam/snap_referenced.jpg", "images/snapshots/cam/snap_old.jpg", "videos/clips/cam/clip_old.mp4", "images/snapshots/cam/private.json", "images/snapshots/cam/unknown.jpg", "mi_creds.json"} {
		adminFile(t, root, key, old)
	}
	adminFile(t, root, "images/snapshots/cam/snap_new.jpg", time.Hour)
	a := NewAdmin(NewLocal(root, "test-secret"), func(_ context.Context, key string) (bool, error) { return strings.Contains(key, "referenced"), nil })
	ctx := context.Background()
	overview, err := a.Overview(ctx)
	if err != nil || overview.ObjectsCount != 8 || overview.ProtectedCount != 5 || overview.ReferencedCount != 1 || overview.Partial {
		t.Fatalf("overview=%+v err=%v", overview, err)
	}
	var objects, protected, referenced int
	var bytes int64
	for _, kind := range overview.Kinds {
		objects += kind.ObjectsCount
		protected += kind.ProtectedCount
		referenced += kind.ReferencedCount
		bytes += kind.SizeBytes
		if kind.NewestAt <= 0 || (kind.Kind == "snapshot" && (kind.ObjectsCount != 2 || kind.SizeBytes != 10)) {
			t.Fatalf("unexpected kind stats: %+v", kind)
		}
	}
	if objects != overview.ObjectsCount || protected != overview.ProtectedCount || referenced != overview.ReferencedCount || bytes != overview.SizeBytes {
		t.Fatalf("kind breakdown does not reconcile: %+v", overview)
	}
	keys := make(map[string]bool)
	cursor := ""
	for pageIndex := 0; pageIndex < 10; pageIndex++ {
		page, err := a.List(ctx, cursor, 2)
		if err != nil {
			t.Fatal(err)
		}
		for _, object := range page.Objects {
			if keys[object.Key] {
				t.Fatalf("duplicate key %s", object.Key)
			}
			keys[object.Key] = true
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if len(keys) != 8 || keys["mi_creds.json"] {
		t.Fatalf("listed unexpected metadata: %+v", keys)
	}
	preview, err := a.Preview(ctx, 30)
	if err != nil || preview.CandidatesCount != 2 || preview.SizeBytes != 10 {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	if _, err := a.Cleanup(ctx, preview.PreviewToken, false); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("confirmation: %v", err)
	}
	result, err := a.Cleanup(ctx, preview.PreviewToken, true)
	if err != nil || result.DeletedCount != 2 || result.FreedBytes != 10 || result.SkippedCount != 0 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if _, err := a.Cleanup(ctx, preview.PreviewToken, true); !errors.Is(err, ErrInvalidPreview) {
		t.Fatalf("replay: %v", err)
	}
	for key := range keys {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(key)))
		wantDeleted := key == "images/snapshots/cam/snap_old.jpg" || key == "videos/clips/cam/clip_old.mp4"
		if wantDeleted != errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s deletion mismatch: %v", key, err)
		}
	}
}

func TestAdminOverviewSeparatesScanAndReferenceLimits(t *testing.T) {
	key := "images/snapshots/cam/snap_old.jpg"
	a := NewAdmin(nil, func(context.Context, string) (bool, error) { return false, errors.New("database unavailable") })
	a.backend = &fakeAdminBackend{objects: map[string]Object{key: {Key: key, SizeBytes: 2}}}
	result, err := a.Overview(context.Background())
	if err != nil || !result.Partial || result.ScanLimited || result.UnverifiedCount != 1 || result.ProtectedCount != 1 {
		t.Fatalf("reference verification failure should preserve counts: %+v %v", result, err)
	}
}

func TestAdminExecutionRechecksReferencesMetadataAndExpiry(t *testing.T) {
	root := t.TempDir()
	key := "images/events/cam/snap_old.jpg"
	adminFile(t, root, key, 40*24*time.Hour)
	referenced := false
	a := NewAdmin(NewLocal(root, "test-secret"), func(context.Context, string) (bool, error) { return referenced, nil })
	ctx := context.Background()
	preview, err := a.Preview(ctx, 30)
	if err != nil {
		t.Fatal(err)
	}
	referenced = true
	result, err := a.Cleanup(ctx, preview.PreviewToken, true)
	if err != nil || result.DeletedCount != 0 || result.SkippedCount != 1 {
		t.Fatalf("reference recheck=%+v %v", result, err)
	}
	referenced = false
	preview, err = a.Preview(ctx, 30)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(key)), []byte("replacement media"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err = a.Cleanup(ctx, preview.PreviewToken, true)
	if err != nil || result.DeletedCount != 0 || result.SkippedCount != 1 {
		t.Fatalf("metadata recheck=%+v %v", result, err)
	}
	adminFile(t, root, key, 40*24*time.Hour)
	preview, err = a.Preview(ctx, 30)
	if err != nil {
		t.Fatal(err)
	}
	a.now = func() time.Time { return time.Now().Add(previewTTL + time.Second) }
	if _, err := a.Cleanup(ctx, preview.PreviewToken, true); !errors.Is(err, ErrInvalidPreview) {
		t.Fatalf("expired token=%v", err)
	}
}

func TestAdminRejectsSymlinksTraversalAndUnknownObjects(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	adminFile(t, outside, "snap_secret.jpg", 40*24*time.Hour)
	if err := os.MkdirAll(filepath.Join(root, "images", "snapshots"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "images", "snapshots", "escape")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink(filepath.Join(outside, "snap_secret.jpg"), filepath.Join(root, "images", "snapshots", "snap_link.jpg")); err != nil {
		t.Fatal(err)
	}
	a := NewAdmin(NewLocal(root, "test-secret"), func(context.Context, string) (bool, error) { return false, nil })
	page, err := a.List(context.Background(), "", 50)
	if err != nil || len(page.Objects) != 0 {
		t.Fatalf("symlink listing=%+v %v", page, err)
	}
	for _, key := range []string{"../snap_secret.jpg", "images/../snap_secret.jpg", "images/snapshots/escape/snap_secret.jpg", "images/snapshots/snap_link.jpg", "mi_creds.json"} {
		if _, err := a.backend.stat(context.Background(), key); err == nil {
			t.Fatalf("stat accepted %s", key)
		}
	}
	for _, cursor := range []string{"../images/a", "/images/a", "images\\a"} {
		if _, err := a.List(context.Background(), cursor, 50); !errors.Is(err, ErrInvalidCursor) {
			t.Fatalf("cursor accepted %q", cursor)
		}
	}
	preview, err := a.Preview(context.Background(), 30)
	if err != nil || preview.CandidatesCount != 0 {
		t.Fatalf("preview=%+v %v", preview, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "snap_secret.jpg")); err != nil {
		t.Fatal("outside file affected")
	}
}

func TestAdminReferenceFailureFailsClosedAndRetentionIsBounded(t *testing.T) {
	root := t.TempDir()
	adminFile(t, root, "images/events/cam/snap_old.jpg", 40*24*time.Hour)
	a := NewAdmin(NewLocal(root, "test-secret"), func(context.Context, string) (bool, error) { return false, errors.New("private database connection") })
	page, err := a.List(context.Background(), "", 50)
	if err != nil || !page.Partial || len(page.Objects) != 1 || !page.Objects[0].Protected {
		t.Fatalf("page=%+v %v", page, err)
	}
	if _, err := a.Preview(context.Background(), 30); !errors.Is(err, ErrAdminUnavailable) {
		t.Fatalf("preview accepted unavailable reference protection: %v", err)
	}
	for _, days := range []int{-1, 0, 3651} {
		if _, err := a.Preview(context.Background(), days); !errors.Is(err, ErrInvalidRetention) {
			t.Fatalf("retention %d accepted", days)
		}
	}
}

func TestAdminS3UsesConfiguredPrefixAndNeverDeletesProtectedTrees(t *testing.T) {
	var mu sync.Mutex
	deleted := []string{}
	prefixes := []string{}
	stamp := time.Now().Add(-40 * 24 * time.Hour).UTC().Truncate(time.Second)
	objects := map[string]string{"tenant/images/events/cam/snap_old.jpg": "old-event", "tenant/basemaps/cam/base_old.jpg": "base", "tenant/segments/cam/segment.mp4": "ring", "tenant/images/unknown/private.json": "private", "outside/images/events/cam/snap_old.jpg": "outside", "tenant-other/images/events/cam/snap_old.jpg": "similar prefix", "tenant/mi_creds.json": "private configuration"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet && strings.TrimSuffix(r.URL.Path, "/") == "/media" {
			prefix := r.URL.Query().Get("prefix")
			prefixes = append(prefixes, prefix)
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, `<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>media</Name><IsTruncated>false</IsTruncated>`)
			for key, value := range objects {
				if strings.HasPrefix(key, prefix) {
					fmt.Fprintf(w, "<Contents><Key>%s</Key><LastModified>%s</LastModified><ETag>\"etag\"</ETag><Size>%d</Size><StorageClass>STANDARD</StorageClass></Contents>", key, stamp.Format(time.RFC3339), len(value))
				}
			}
			fmt.Fprint(w, "</ListBucketResult>")
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/media/")
		value, ok := objects[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", fmt.Sprint(len(value)))
			w.Header().Set("Last-Modified", stamp.Format(http.TimeFormat))
			w.Header().Set("ETag", `"etag"`)
			w.Header().Set("x-amz-version-id", "version-2")
			return
		}
		if r.Method == http.MethodDelete {
			if r.URL.Query().Get("versionId") != "version-2" {
				t.Errorf("delete did not target the previewed version")
			}
			deleted = append(deleted, key)
			delete(objects, key)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Error(w, "unexpected operation", http.StatusBadRequest)
	}))
	defer server.Close()
	client, err := minio.New(strings.TrimPrefix(server.URL, "http://"), &minio.Options{Creds: credentials.NewStaticV4("test-key", "test-secret", ""), Secure: false, Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	a := NewAdmin(&S3Storage{client: client, bucket: "media", prefix: "tenant"}, func(context.Context, string) (bool, error) { return false, nil })
	preview, err := a.Preview(context.Background(), 30)
	if err != nil || preview.CandidatesCount != 1 {
		t.Fatalf("s3 preview=%+v %v", preview, err)
	}
	result, err := a.Cleanup(context.Background(), preview.PreviewToken, true)
	if err != nil || result.DeletedCount != 1 {
		t.Fatalf("s3 cleanup=%+v %v", result, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(deleted) != 1 || deleted[0] != "tenant/images/events/cam/snap_old.jpg" {
		t.Fatalf("deleted=%v", deleted)
	}
	for _, prefix := range prefixes {
		if !strings.HasPrefix(prefix, "tenant/") || prefix == "tenant/" {
			t.Fatalf("unbounded s3 listing %q", prefix)
		}
	}
	for _, key := range []string{"outside/images/events/cam/snap_old.jpg", "tenant-other/images/events/cam/snap_old.jpg", "tenant/mi_creds.json"} {
		if _, ok := objects[key]; !ok {
			t.Fatalf("object outside managed media scope removed: %s", key)
		}
	}
}

type fakeAdminBackend struct{ objects map[string]Object }

func (f *fakeAdminBackend) info() StorageInfo {
	return StorageInfo{Driver: "local", CleanupSupported: true}
}
func (f *fakeAdminBackend) list(ctx context.Context, cursor string, limit int) ([]Object, string, bool, error) {
	keys := make([]string, 0, len(f.objects))
	for key := range f.objects {
		if key > cursor {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	objects := make([]Object, 0)
	for _, key := range keys {
		if len(objects) == limit {
			return objects, objects[len(objects)-1].Key, true, nil
		}
		objects = append(objects, f.objects[key])
	}
	return objects, "", false, nil
}
func (f *fakeAdminBackend) stat(_ context.Context, key string) (Object, error) {
	object, ok := f.objects[key]
	if !ok {
		return Object{}, os.ErrNotExist
	}
	return object, nil
}
func (f *fakeAdminBackend) remove(_ context.Context, object Object) error {
	current, ok := f.objects[object.Key]
	if !ok {
		return os.ErrNotExist
	}
	if !sameObject(object, current) {
		return ErrObjectChanged
	}
	delete(f.objects, object.Key)
	return nil
}

func TestAdminPreviewCursorReachesExpiredMediaAfterProtectedBatch(t *testing.T) {
	stamp := time.Now().Add(-40 * 24 * time.Hour).UnixMilli()
	backend := &fakeAdminBackend{objects: make(map[string]Object)}
	for i := 0; i < adminPreviewLimit+1; i++ {
		key := fmt.Sprintf("basemaps/cam/base_%04d.jpg", i)
		backend.objects[key] = Object{Key: key, SizeBytes: 5, LastModified: stamp}
	}
	key := "videos/clips/cam/clip_old.mp4"
	backend.objects[key] = Object{Key: key, SizeBytes: 9, LastModified: stamp}
	a := NewAdmin(nil, func(context.Context, string) (bool, error) { return false, nil })
	a.backend = backend
	first, err := a.Preview(context.Background(), 30)
	if err != nil || !first.Partial || first.NextCursor == "" || first.CandidatesCount != 0 {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	second, err := a.Preview(context.Background(), 30, first.NextCursor)
	if err != nil || second.NextCursor != "" || second.CandidatesCount != 1 {
		t.Fatalf("second=%+v err=%v", second, err)
	}
	result, err := a.Cleanup(context.Background(), second.PreviewToken, true)
	if err != nil || result.DeletedCount != 1 || result.FreedBytes != 9 {
		t.Fatalf("cleanup=%+v err=%v", result, err)
	}
	if len(backend.objects) != adminPreviewLimit+1 {
		t.Fatalf("protected objects changed: %d", len(backend.objects))
	}
}

func TestAdminLocalPaginationMatchesWalkOrderAfterCursorDeletion(t *testing.T) {
	root := t.TempDir()
	keys := []string{
		"images/snapshots/snap_a/snap_old.jpg",
		"images/snapshots/snap_a-branch/snap_old.jpg",
		"images/snapshots/snap_a.dir/snap_old.jpg",
		"images/snapshots/snap_a.jpg",
	}
	for _, key := range keys {
		adminFile(t, root, key, 40*24*time.Hour)
	}
	a := NewAdmin(NewLocal(root, "test-secret"), func(context.Context, string) (bool, error) { return false, nil })
	cursor := ""
	for i, key := range keys {
		page, err := a.List(context.Background(), cursor, 1)
		if err != nil || len(page.Objects) != 1 || page.Objects[0].Key != key {
			t.Fatalf("page %d: got=%+v err=%v; want %s", i, page, err, key)
		}
		if i < len(keys)-1 && page.NextCursor != key {
			t.Fatalf("page %d lost its continuation: %+v", i, page)
		}
		if i == len(keys)-1 && page.NextCursor != "" {
			t.Fatalf("last page unexpectedly continues: %+v", page)
		}
		cursor = page.NextCursor
		// A cleanup can remove the cursor file and its now-empty directory before
		// the user advances. Continuation must still reach every sibling.
		name := filepath.Join(root, filepath.FromSlash(key))
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
		if i < len(keys)-1 {
			if err := os.Remove(filepath.Dir(name)); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestAdminLocalPreviewPaginationDoesNotSkipMixedDirectorySiblings(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < adminPreviewLimit-1; i++ {
		adminFile(t, root, fmt.Sprintf("basemaps/cam/base_%04d.jpg", i), 40*24*time.Hour)
	}
	firstKey := "images/snapshots/snap_a/snap_old.jpg"
	remaining := []string{"images/snapshots/snap_a.dir/snap_old.jpg", "images/snapshots/snap_a.jpg"}
	for _, key := range append([]string{firstKey}, remaining...) {
		adminFile(t, root, key, 40*24*time.Hour)
	}
	a := NewAdmin(NewLocal(root, "test-secret"), func(context.Context, string) (bool, error) { return false, nil })
	first, err := a.Preview(context.Background(), 30)
	if err != nil || first.ScannedCount != adminPreviewLimit || first.CandidatesCount != 1 || first.NextCursor != firstKey || !first.Partial {
		t.Fatalf("first mixed preview=%+v err=%v", first, err)
	}
	result, err := a.Cleanup(context.Background(), first.PreviewToken, true)
	if err != nil || result.DeletedCount != 1 {
		t.Fatalf("first cleanup=%+v err=%v", result, err)
	}
	if err := os.Remove(filepath.Join(root, "images", "snapshots", "snap_a")); err != nil {
		t.Fatal(err)
	}
	second, err := a.Preview(context.Background(), 30, first.NextCursor)
	if err != nil || second.CandidatesCount != len(remaining) || second.NextCursor != "" || second.Partial {
		t.Fatalf("continued mixed preview=%+v err=%v", second, err)
	}
	for i, key := range remaining {
		if second.Objects[i].Key != key {
			t.Fatalf("continued object %d=%s want %s", i, second.Objects[i].Key, key)
		}
	}
	result, err = a.Cleanup(context.Background(), second.PreviewToken, true)
	if err != nil || result.DeletedCount != len(remaining) {
		t.Fatalf("continued cleanup=%+v err=%v", result, err)
	}
}

type budgetAdminBackend struct {
	*fakeAdminBackend
	blockKey string
	blocked  bool
	statHook func(context.Context, string) error
}

func (f *budgetAdminBackend) stat(ctx context.Context, key string) (Object, error) {
	if f.statHook != nil {
		if err := f.statHook(ctx, key); err != nil {
			return Object{}, err
		}
	}
	if key == f.blockKey && !f.blocked {
		f.blocked = true
		<-ctx.Done()
		return Object{}, ctx.Err()
	}
	return f.fakeAdminBackend.stat(ctx, key)
}

func budgetAdminFixture() (*Admin, *budgetAdminBackend, []string) {
	keys := []string{"images/events/cam/snap_1.jpg", "images/events/cam/snap_2.jpg", "images/events/cam/snap_3.jpg", "images/events/cam/snap_4.jpg"}
	backend := &budgetAdminBackend{fakeAdminBackend: &fakeAdminBackend{objects: make(map[string]Object)}}
	for _, key := range keys {
		backend.objects[key] = Object{Key: key, SizeBytes: 5, LastModified: time.Now().Add(-40 * 24 * time.Hour).UnixMilli()}
	}
	a := NewAdmin(nil, func(context.Context, string) (bool, error) { return false, nil })
	a.backend = backend
	return a, backend, keys
}

func TestAdminPreviewTimeBudgetPreservesVerifiedCandidatesAndContinuation(t *testing.T) {
	a, backend, keys := budgetAdminFixture()
	backend.blockKey = keys[2]
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	first, err := a.Preview(ctx, 30)
	if err != nil || first.CandidatesCount != 2 || first.ScannedCount != 2 || first.SizeBytes != 10 || first.NextCursor != keys[1] || !first.Partial {
		t.Fatalf("budget preview=%+v err=%v", first, err)
	}
	if ctx.Err() != nil {
		t.Fatal("preview consumed the response safety margin")
	}
	result, err := a.Cleanup(context.Background(), first.PreviewToken, true)
	if err != nil || result.DeletedCount != 2 {
		t.Fatalf("verified cleanup=%+v err=%v", result, err)
	}
	if _, ok := backend.objects[keys[2]]; !ok {
		t.Fatal("unverified object was deleted")
	}
	second, err := a.Preview(context.Background(), 30, first.NextCursor)
	if err != nil || second.CandidatesCount != 2 || second.NextCursor != "" || second.Partial || second.Objects[0].Key != keys[2] {
		t.Fatalf("continuation lost unverified object: preview=%+v err=%v", second, err)
	}
}

func TestAdminPreviewCancellationAndReferenceErrorsStillFailClosed(t *testing.T) {
	t.Run("parent cancellation", func(t *testing.T) {
		a, backend, keys := budgetAdminFixture()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		backend.statHook = func(ctx context.Context, key string) error {
			if key == keys[1] {
				cancel()
				return ctx.Err()
			}
			return nil
		}
		if _, err := a.Preview(ctx, 30); !errors.Is(err, ErrAdminUnavailable) {
			t.Fatalf("cancelled preview succeeded: %v", err)
		}
		if len(a.plans) != 0 || len(backend.objects) != len(keys) {
			t.Fatal("cancelled preview issued a plan or changed objects")
		}
	})
	t.Run("database failure after verified candidate", func(t *testing.T) {
		a, backend, keys := budgetAdminFixture()
		a.referenced = func(_ context.Context, key string) (bool, error) {
			if key == keys[1] {
				return false, errors.New("database unavailable")
			}
			return false, nil
		}
		if _, err := a.Preview(context.Background(), 30); !errors.Is(err, ErrAdminUnavailable) {
			t.Fatalf("database failure accepted: %v", err)
		}
		if len(a.plans) != 0 || len(backend.objects) != len(keys) {
			t.Fatal("failed reference check issued a plan or changed objects")
		}
	})
}

func TestAdminPreviewMetadataFailurePreservesObjectAndOtherVerifiedCandidates(t *testing.T) {
	a, backend, keys := budgetAdminFixture()
	backend.statHook = func(_ context.Context, key string) error {
		if key == keys[1] {
			return errors.New("object metadata unavailable")
		}
		return nil
	}
	preview, err := a.Preview(context.Background(), 30)
	if err != nil || preview.CandidatesCount != 3 || !preview.Partial {
		t.Fatalf("metadata failure preview=%+v err=%v", preview, err)
	}
	result, err := a.Cleanup(context.Background(), preview.PreviewToken, true)
	if err != nil || result.DeletedCount != 3 {
		t.Fatalf("metadata failure cleanup=%+v err=%v", result, err)
	}
	if _, ok := backend.objects[keys[1]]; !ok {
		t.Fatal("object with failed metadata verification was deleted")
	}
}

func TestAdminCleanupReportsMetadataAndReferenceFailuresForRetry(t *testing.T) {
	for _, failure := range []string{"metadata", "reference", "missing", "protected"} {
		t.Run(failure, func(t *testing.T) {
			a, backend, keys := budgetAdminFixture()
			preview, err := a.Preview(context.Background(), 30)
			if err != nil {
				t.Fatal(err)
			}
			switch failure {
			case "metadata":
				backend.statHook = func(_ context.Context, key string) error {
					if key == keys[0] {
						return errors.New("RustFS metadata unavailable")
					}
					return nil
				}
			case "reference":
				a.referenced = func(_ context.Context, key string) (bool, error) {
					if key == keys[0] {
						return false, errors.New("database unavailable")
					}
					return false, nil
				}
			case "missing":
				delete(backend.objects, keys[0])
			case "protected":
				a.referenced = func(_ context.Context, key string) (bool, error) { return key == keys[0], nil }
			}
			result, err := a.Cleanup(context.Background(), preview.PreviewToken, true)
			if err != nil || result.DeletedCount != len(keys)-1 {
				t.Fatalf("cleanup=%+v err=%v", result, err)
			}
			if failure == "metadata" || failure == "reference" {
				if result.FailedCount != 1 || result.SkippedCount != 0 || !result.Partial {
					t.Fatalf("retryable failure was reported as a successful skip: %+v", result)
				}
			} else if result.FailedCount != 0 || result.SkippedCount != 1 || result.Partial {
				t.Fatalf("expected safe skip: %+v", result)
			}
			if failure != "missing" {
				if _, ok := backend.objects[keys[0]]; !ok {
					t.Fatal("unverified or protected object was removed")
				}
			}
		})
	}
}

func TestAdminS3MetadataDistinguishesMissingObjectFromStorageFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "snap_missing.jpg") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	client, err := minio.New(strings.TrimPrefix(server.URL, "http://"), &minio.Options{Creds: credentials.NewStaticV4("test-key", "test-secret", ""), Secure: false, Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	backend := &s3Admin{storage: &S3Storage{client: client, bucket: "media", prefix: "tenant"}}
	if _, err := backend.stat(context.Background(), "images/events/cam/snap_missing.jpg"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing RustFS/S3 object must be safely skipped: %v", err)
	}
	if _, err := backend.stat(context.Background(), "images/events/cam/snap_denied.jpg"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("RustFS/S3 access failure must remain retryable: %v", err)
	}
}
