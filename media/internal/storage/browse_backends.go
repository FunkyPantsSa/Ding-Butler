package storage

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
)

type browseEntry struct {
	key       string
	directory bool
	object    Object
}

func splitBrowseEntries(entries []browseEntry, limit int, more bool) ([]Directory, []Object, string, bool) {
	sort.Slice(entries, func(i, j int) bool { return entries[i].key < entries[j].key })
	if len(entries) > limit {
		more = true
		entries = entries[:limit]
	}
	directories, objects := []Directory{}, []Object{}
	for _, entry := range entries {
		if entry.directory {
			directories = append(directories, Directory{Key: entry.key, Name: path.Base(strings.TrimSuffix(entry.key, "/"))})
		} else {
			objects = append(objects, entry.object)
		}
	}
	next := ""
	if more && len(entries) > 0 {
		next = entries[len(entries)-1].key
	}
	return directories, objects, next, more
}

func browseSizeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	margin := time.Until(deadline) / 5
	if margin > 250*time.Millisecond {
		margin = 250 * time.Millisecond
	}
	return context.WithDeadline(ctx, deadline.Add(-margin))
}

func (l *localAdmin) browse(ctx context.Context, directory, cursor string, limit int) ([]Directory, []Object, string, bool, error) {
	var root *os.Root
	var err error
	if directory == "" {
		root, err = openDataRoot(l.storage.dataRoot)
	} else {
		root, _, err = openMediaParent(l.storage.dataRoot, directory+"__browse__")
	}
	if err != nil {
		return nil, nil, "", false, err
	}
	defer root.Close()
	file, err := root.Open(".")
	if err != nil {
		return nil, nil, "", false, err
	}
	defer file.Close()
	entries := make([]browseEntry, 0, limit+1)
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, "", false, err
		}
		children, err := file.ReadDir(256)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, nil, "", false, err
		}
		for _, child := range children {
			if child.Type()&os.ModeSymlink != 0 {
				continue
			}
			key := directory + child.Name()
			if child.IsDir() {
				key += "/"
				if !validDirectory(key) {
					continue
				}
			} else if directory == "" || !child.Type().IsRegular() || !managedTree(key) {
				continue
			}
			if key <= cursor {
				continue
			}
			entry := browseEntry{key: key, directory: child.IsDir()}
			if !entry.directory {
				info, statErr := child.Info()
				if statErr != nil || !info.Mode().IsRegular() {
					return nil, nil, "", false, ErrAdminUnavailable
				}
				entry.object = Object{Key: key, SizeBytes: info.Size(), LastModified: info.ModTime().UnixMilli(), identity: info}
			}
			// Keep only the next page while reading this directory's names. No
			// descendant inventory is materialized to discover direct children.
			index := sort.Search(len(entries), func(i int) bool { return entries[i].key >= key })
			if index > limit {
				continue
			}
			entries = append(entries, browseEntry{})
			copy(entries[index+1:], entries[index:])
			entries[index] = entry
			if len(entries) > limit+1 {
				entries = entries[:limit+1]
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	directories, objects, next, partial := splitBrowseEntries(entries, limit, false)
	return directories, objects, next, partial, nil
}

func (l *localAdmin) advanceDirectorySize(ctx context.Context, directory *Directory, budget *int, progress *directorySizeProgress) (bool, bool) {
	root, _, err := openMediaParent(l.storage.dataRoot, directory.Key+"__browse__")
	if err != nil {
		return false, true
	}
	defer root.Close()
	stop := errors.New("size scan complete")
	failed := false
	walkErr := fs.WalkDir(root.FS(), ".", func(key string, entry fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return stop
		}
		if walkErr != nil {
			failed = true
			return stop
		}
		if entry.IsDir() {
			if key != "." && progress.Cursor != "" && compareLocalWalkPaths(key, progress.Cursor) < 0 && !strings.HasPrefix(progress.Cursor, key+"/") {
				return fs.SkipDir
			}
			return nil
		}
		if progress.Cursor != "" && compareLocalWalkPaths(key, progress.Cursor) <= 0 {
			return nil
		}
		if *budget <= 0 {
			return stop
		}
		*budget--
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			progress.Cursor = key
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			failed = true
			return stop
		}
		progress.Cursor = key
		progress.SizeBytes += info.Size()
		progress.ObjectsCount++
		if modified := info.ModTime().UnixMilli(); modified > progress.LastModified {
			progress.LastModified = modified
		}
		return nil
	})
	return walkErr == nil && ctx.Err() == nil, failed
}

var browseHTTPClient = &http.Client{
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
}

// The SDK's channel iterator emits files and then prefixes for each S3 page.
// Read one delimited page directly so sorting and StartAfter pagination cannot
// skip folders when files and prefixes are mixed. The SDK signs this internal
// request; the URL and credentials are never included in an admin response.
func (s *s3Admin) directoryList(ctx context.Context, prefix, cursor string, limit int) (minio.ListBucketV2Result, error) {
	query := url.Values{"list-type": {"2"}, "prefix": {s.storage.key(prefix)}, "delimiter": {"/"}, "max-keys": {strconv.Itoa(limit)}}
	if cursor != "" {
		query.Set("start-after", s.storage.key(cursor))
	}
	target, err := s.storage.client.Presign(ctx, http.MethodGet, s.storage.bucket, "", time.Minute, query)
	if err != nil {
		return minio.ListBucketV2Result{}, ErrAdminUnavailable
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return minio.ListBucketV2Result{}, ErrAdminUnavailable
	}
	reply, err := browseHTTPClient.Do(request)
	if err != nil {
		return minio.ListBucketV2Result{}, ErrAdminUnavailable
	}
	defer reply.Body.Close()
	if reply.StatusCode != http.StatusOK {
		return minio.ListBucketV2Result{}, ErrAdminUnavailable
	}
	var result struct {
		XMLName xml.Name `xml:"ListBucketResult"`
		minio.ListBucketV2Result
	}
	if err := xml.NewDecoder(io.LimitReader(reply.Body, 2<<20)).Decode(&result); err != nil {
		return minio.ListBucketV2Result{}, ErrAdminUnavailable
	}
	return result.ListBucketV2Result, nil
}

func (s *s3Admin) relativeBrowseKey(key string) (string, bool) {
	if s.storage.prefix != "" {
		prefix := s.storage.prefix + "/"
		if !strings.HasPrefix(key, prefix) {
			return "", false
		}
		key = strings.TrimPrefix(key, prefix)
	}
	return key, true
}

func (s *s3Admin) browse(ctx context.Context, directory, cursor string, limit int) ([]Directory, []Object, string, bool, error) {
	entries := []browseEntry{}
	more := false
	markerSeen := false
	if directory == "" {
		// Check each managed tree rather than scanning unrelated bucket data.
		for _, tree := range mediaTrees {
			key := tree + "/"
			if key <= cursor {
				continue
			}
			page, err := s.directoryList(ctx, key, "", 1)
			if err != nil {
				return nil, nil, "", false, err
			}
			if len(page.Contents)+len(page.CommonPrefixes) > 0 {
				entries = append(entries, browseEntry{key: key, directory: true})
			}
		}
	} else {
		page, err := s.directoryList(ctx, directory, cursor, limit+2)
		if err != nil {
			return nil, nil, "", false, err
		}
		more = page.IsTruncated
		seen := make(map[string]bool)
		for _, child := range page.CommonPrefixes {
			key, ok := s.relativeBrowseKey(child.Prefix)
			if !ok || key == directory || !validDirectory(key) || !validBrowseCursor(directory, key) {
				return nil, nil, "", false, ErrAdminUnavailable
			}
			if key > cursor && !seen[key] {
				entries = append(entries, browseEntry{key: key, directory: true})
				seen[key] = true
			}
		}
		for _, child := range page.Contents {
			key, ok := s.relativeBrowseKey(child.Key)
			if ok && key == directory { // optional zero-byte folder marker
				markerSeen = true
				continue
			}
			if !ok || !managedTree(key) || !validBrowseCursor(directory, key) || strings.HasSuffix(key, "/") {
				return nil, nil, "", false, ErrAdminUnavailable
			}
			if key > cursor && !seen[key] {
				entries = append(entries, browseEntry{key: key, object: Object{Key: key, SizeBytes: child.Size, LastModified: child.LastModified.UnixMilli(), etag: strings.Trim(child.ETag, "\""), version: child.VersionID}})
				seen[key] = true
			}
		}
	}
	directories, objects, next, partial := splitBrowseEntries(entries, limit, more)
	if partial && next == "" {
		// S3 may return fewer than max-keys. Continue beyond a page that
		// contains only the directory's own marker instead of getting stuck.
		if markerSeen && cursor < directory {
			next = directory
		} else {
			return nil, nil, "", false, ErrAdminUnavailable
		}
	}
	return directories, objects, next, partial, nil
}

func (s *s3Admin) advanceDirectorySize(ctx context.Context, directory *Directory, budget *int, progress *directorySizeProgress) (bool, bool) {
	if ctx.Err() != nil || *budget <= 0 {
		return false, false
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	prefix := s.storage.key(directory.Key)
	options := minio.ListObjectsOptions{Prefix: prefix, Recursive: true, MaxKeys: 200}
	if progress.Cursor != "" {
		options.StartAfter = s.storage.key(progress.Cursor)
	}
	for object := range s.storage.client.ListObjects(ctx, s.storage.bucket, options) {
		if object.Err != nil || ctx.Err() != nil {
			return false, ctx.Err() == nil
		}
		if *budget <= 0 {
			return false, false
		}
		*budget--
		key, ok := s.relativeBrowseKey(object.Key)
		if !ok || !strings.HasPrefix(key, directory.Key) || (!managedTree(key) && key != directory.Key) {
			return false, true
		}
		progress.Cursor = key
		if strings.HasSuffix(key, "/") && object.Size == 0 {
			continue
		}
		progress.SizeBytes += object.Size
		progress.ObjectsCount++
		if modified := object.LastModified.UnixMilli(); modified > progress.LastModified {
			progress.LastModified = modified
		}
	}
	return ctx.Err() == nil, false
}
