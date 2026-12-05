package storage

import (
	"context"
	"encoding/xml"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func TestBrowseLocalLoadsOnlyImmediateChildrenAndFolderSizes(t *testing.T) {
	root := t.TempDir()
	for _, key := range []string{"images/events/2026/12/cam/snap_1.jpg", "images/events/2026/12/cam/snap_2.jpg", "videos/recordings/2026/cam/a.mp4", "mi_creds.json"} {
		adminFile(t, root, key, time.Hour)
	}
	if err := os.MkdirAll(filepath.Join(root, "snapshots", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	checks := 0
	a := NewAdmin(NewLocal(root, "test"), func(context.Context, string) (bool, error) { checks++; return false, nil })
	page, err := a.Browse(context.Background(), "", "", 50)
	if err != nil || page.Partial || page.NextCursor != "" || len(page.Objects) != 0 || len(page.Directories) != 3 || checks != 0 {
		t.Fatalf("root=%+v checks=%d err=%v", page, checks, err)
	}
	if page.Directories[0].Key != "images/" || page.Directories[0].SizeBytes != 10 || page.Directories[0].ObjectsCount != 2 || page.Directories[0].SizePartial {
		t.Fatalf("folder aggregate=%+v", page.Directories)
	}
	if page.Directories[1].Key != "snapshots/" || page.Directories[1].ObjectsCount != 0 || page.Directories[1].SizePartial {
		t.Fatalf("empty folder=%+v", page.Directories[1])
	}
	page, err = a.Browse(context.Background(), "images/", "", 50)
	if err != nil || len(page.Directories) != 1 || page.Directories[0].Key != "images/events/" || len(page.Objects) != 0 || checks != 0 {
		t.Fatalf("images=%+v checks=%d err=%v", page, checks, err)
	}
	page, err = a.Browse(context.Background(), "images/events/2026/12/cam/", "", 50)
	if err != nil || len(page.Directories) != 0 || len(page.Objects) != 2 || checks != 2 || page.Objects[0].Kind != "event" {
		t.Fatalf("files=%+v checks=%d err=%v", page, checks, err)
	}
}

func TestBrowseLocalMixedPaginationDoesNotSkipSiblings(t *testing.T) {
	root := t.TempDir()
	for _, key := range []string{"images/snapshots/snap_a/snap_1.jpg", "images/snapshots/snap_a.jpg", "images/snapshots/snap_a.dir/snap_2.jpg", "images/snapshots/snap_b.jpg"} {
		adminFile(t, root, key, time.Hour)
	}
	a := NewAdmin(NewLocal(root, "test"), func(context.Context, string) (bool, error) { return false, nil })
	want := []string{"images/snapshots/snap_a.dir/", "images/snapshots/snap_a.jpg", "images/snapshots/snap_a/", "images/snapshots/snap_b.jpg"}
	var got []string
	cursor := ""
	for range 8 {
		page, err := a.Browse(context.Background(), "images/snapshots/", cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, directory := range page.Directories {
			got = append(got, directory.Key)
		}
		for _, object := range page.Objects {
			got = append(got, object.Key)
		}
		if page.NextCursor == "" {
			break
		}
		if page.NextCursor == cursor {
			t.Fatal("cursor did not advance")
		}
		cursor = page.NextCursor
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got=%v want=%v", got, want)
	}
}

func TestBrowseRejectsUnsafeDirectoriesAndSymlinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	adminFile(t, root, "images/snapshots/snap_real.jpg", time.Hour)
	adminFile(t, outside, "snap_secret.jpg", time.Hour)
	if err := os.Symlink(outside, filepath.Join(root, "images", "escape")); err != nil {
		t.Skip(err)
	}
	a := NewAdmin(NewLocal(root, "test"), func(context.Context, string) (bool, error) { return false, nil })
	for _, directory := range []string{"images", "../images/", "images/../snapshots/", "/images/", "images\\private/", "private/", "images//"} {
		if _, err := a.Browse(context.Background(), directory, "", 50); !errors.Is(err, ErrInvalidDirectory) {
			t.Fatalf("accepted directory=%q err=%v", directory, err)
		}
	}
	for _, cursor := range []string{"videos/", "images/snapshots/sub/snap_1.jpg", "images/../videos/", "images/snapshots//"} {
		if _, err := a.Browse(context.Background(), "images/snapshots/", cursor, 50); !errors.Is(err, ErrInvalidCursor) {
			t.Fatalf("accepted cursor=%q err=%v", cursor, err)
		}
	}
	page, err := a.Browse(context.Background(), "images/", "", 50)
	if err != nil || len(page.Directories) != 1 || page.Directories[0].Key != "images/snapshots/" || page.Directories[0].SizeBytes != 5 {
		t.Fatalf("symlink leaked in listing=%+v err=%v", page, err)
	}
	if _, err := a.Browse(context.Background(), "images/escape/", "", 50); !errors.Is(err, ErrAdminUnavailable) {
		t.Fatalf("symlink directory accepted: %v", err)
	}
}

func TestBrowseLocalFolderSizeMarksBoundedScans(t *testing.T) {
	root := t.TempDir()
	for index := range adminScanLimit + 1 {
		adminFile(t, root, "images/events/snap_"+strconv.Itoa(index)+".jpg", time.Hour)
	}
	a := NewAdmin(NewLocal(root, "test"), nil)
	page, err := a.Browse(context.Background(), "", "", 50)
	if err != nil || len(page.Directories) != 1 || !page.Directories[0].SizePartial || page.Directories[0].SizeBytes <= 0 || page.Directories[0].ObjectsCount >= adminScanLimit+1 {
		t.Fatalf("bounded size=%+v err=%v", page, err)
	}
	page, err = a.Browse(context.Background(), "", "", 50)
	if err != nil || len(page.Directories) != 1 || page.Directories[0].SizePartial || page.Directories[0].ObjectsCount != adminScanLimit+1 {
		t.Fatalf("resumed size=%+v err=%v", page, err)
	}
}

type browseS3Content struct {
	Key          string
	LastModified time.Time
	ETag         string
	Size         int64
}

type browseS3Result struct {
	XMLName               xml.Name `xml:"ListBucketResult"`
	Name                  string
	Prefix                string
	IsTruncated           bool
	NextContinuationToken string
	Contents              []browseS3Content
	CommonPrefixes        []minio.CommonPrefix
}

func browseS3Fixture(t *testing.T, objects map[string]int64) (*Admin, *sync.Mutex, *[]string) {
	t.Helper()
	var mu sync.Mutex
	queries := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || strings.TrimSuffix(r.URL.Path, "/") != "/media" || r.URL.Query().Get("list-type") != "2" {
			http.Error(w, "unexpected operation", http.StatusBadRequest)
			return
		}
		query := r.URL.Query()
		prefix, delimiter := query.Get("prefix"), query.Get("delimiter")
		if !strings.HasPrefix(prefix, "tenant/") || prefix == "tenant/" {
			t.Errorf("unscoped storage listing %q", prefix)
		}
		mu.Lock()
		queries = append(queries, prefix+"|"+delimiter)
		mu.Unlock()
		start := query.Get("start-after")
		if token := query.Get("continuation-token"); token != "" {
			start = token
		}
		children := map[string]bool{}
		for key := range objects {
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			if delimiter != "" {
				if index := strings.Index(strings.TrimPrefix(key, prefix), delimiter); index >= 0 {
					key = prefix + strings.TrimPrefix(key, prefix)[:index+1]
					if key > start {
						children[key] = true
					}
					continue
				}
			}
			if key > start {
				children[key] = false
			}
		}
		keys := make([]string, 0, len(children))
		for key := range children {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		limit, _ := strconv.Atoi(query.Get("max-keys"))
		if limit < 1 {
			limit = 1000
		}
		result := browseS3Result{Name: "media", Prefix: prefix, IsTruncated: len(keys) > limit}
		if len(keys) > limit {
			keys = keys[:limit]
			result.NextContinuationToken = keys[len(keys)-1]
		}
		for _, key := range keys {
			if children[key] {
				result.CommonPrefixes = append(result.CommonPrefixes, minio.CommonPrefix{Prefix: key})
			} else {
				result.Contents = append(result.Contents, browseS3Content{Key: key, Size: objects[key], ETag: "\"etag\"", LastModified: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)})
			}
		}
		w.Header().Set("Content-Type", "application/xml")
		if err := xml.NewEncoder(w).Encode(result); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	client, err := minio.New(strings.TrimPrefix(server.URL, "http://"), &minio.Options{Creds: credentials.NewStaticV4("test-key", "test-secret", ""), Secure: false, Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	a := NewAdmin(&S3Storage{client: client, bucket: "media", prefix: "tenant"}, func(context.Context, string) (bool, error) { return false, nil })
	return a, &mu, &queries
}

func TestBrowseS3UsesActualDelimitedDirectoriesAndAggregatesSizes(t *testing.T) {
	a, mu, queries := browseS3Fixture(t, map[string]int64{
		"tenant/images/events/2026/cam/snap_1.jpg": 7,
		"tenant/images/events/2026/cam/snap_2.jpg": 11,
		"tenant/videos/recordings/2026/cam/a.mp4":  30,
		"tenant/mi_creds.json":                     99,
		"tenant-other/images/events/private.jpg":   90,
		"outside/images/events/private.jpg":        91,
	})
	page, err := a.Browse(context.Background(), "", "", 50)
	if err != nil || len(page.Directories) != 2 || len(page.Objects) != 0 || page.Partial {
		t.Fatalf("root=%+v err=%v", page, err)
	}
	if page.Directories[0].Key != "images/" || page.Directories[0].SizeBytes != 18 || page.Directories[0].ObjectsCount != 2 || page.Directories[0].SizePartial {
		t.Fatalf("size=%+v", page.Directories)
	}
	mu.Lock()
	*queries = nil
	mu.Unlock()
	page, err = a.Browse(context.Background(), "images/", "", 50)
	if err != nil || len(page.Directories) != 1 || page.Directories[0].Key != "images/events/" || page.Directories[0].SizeBytes != 18 || len(page.Objects) != 0 {
		t.Fatalf("images=%+v err=%v", page, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*queries) != 2 || (*queries)[0] != "tenant/images/|/" || (*queries)[1] != "tenant/images/events/|" {
		t.Fatalf("listing did not stay in opened directory: %v", *queries)
	}
}

func TestBrowseS3MixedFileFolderPagesAndDirectoryMarkers(t *testing.T) {
	a, _, _ := browseS3Fixture(t, map[string]int64{
		"tenant/images/snapshots/":                      0,
		"tenant/images/snapshots/snap_a/snap_1.jpg":     7,
		"tenant/images/snapshots/snap_a.jpg":            11,
		"tenant/images/snapshots/snap_a.dir/snap_2.jpg": 13,
		"tenant/images/snapshots/snap_b.jpg":            17,
	})
	want := []string{"images/snapshots/snap_a.dir/", "images/snapshots/snap_a.jpg", "images/snapshots/snap_a/", "images/snapshots/snap_b.jpg"}
	var got []string
	cursor := ""
	for range 8 {
		page, err := a.Browse(context.Background(), "images/snapshots/", cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, directory := range page.Directories {
			got = append(got, directory.Key)
		}
		for _, object := range page.Objects {
			got = append(got, object.Key)
		}
		if page.NextCursor == "" {
			break
		}
		if page.NextCursor == cursor {
			t.Fatal("cursor did not advance")
		}
		cursor = page.NextCursor
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got=%v want=%v", got, want)
	}
}

func TestBrowseS3FolderSizeMarksPartialScans(t *testing.T) {
	objects := map[string]int64{}
	for index := range adminScanLimit + 1 {
		objects["tenant/images/events/snap_"+strconv.Itoa(index)+".jpg"] = 5
	}
	a, _, _ := browseS3Fixture(t, objects)
	page, err := a.Browse(context.Background(), "", "", 50)
	if err != nil || len(page.Directories) != 1 || !page.Directories[0].SizePartial || page.Directories[0].SizeBytes != adminScanLimit*5 || page.Directories[0].ObjectsCount != adminScanLimit {
		t.Fatalf("bounded size=%+v err=%v", page, err)
	}
	page, err = a.Browse(context.Background(), "", "", 50)
	if err != nil || len(page.Directories) != 1 || page.Directories[0].SizePartial || page.Directories[0].SizeBytes != (adminScanLimit+1)*5 || page.Directories[0].ObjectsCount != adminScanLimit+1 {
		t.Fatalf("resumed size=%+v err=%v", page, err)
	}
}
