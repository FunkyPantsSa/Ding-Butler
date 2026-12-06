package storage

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/minio/minio-go/v7"
)

type localAdmin struct{ storage *LocalStorage }

func (l *localAdmin) info() StorageInfo {
	return StorageInfo{Driver: "local", Scope: "configured media trees only", CleanupSupported: true}
}

func (l *localAdmin) list(ctx context.Context, cursor string, limit int) ([]Object, string, bool, error) {
	root, err := openDataRoot(l.storage.dataRoot)
	if err != nil {
		return nil, "", false, err
	}
	defer root.Close()
	objects := make([]Object, 0)
	visited := 0
	last := cursor
	partial := false
	stop := errors.New("listing bound reached")
	for _, tree := range mediaTrees {
		err = fs.WalkDir(root.FS(), tree, func(key string, entry fs.DirEntry, walkErr error) error {
			if ctx.Err() != nil {
				partial = true
				return stop
			}
			if walkErr != nil {
				if errors.Is(walkErr, os.ErrNotExist) && key == tree {
					return nil
				}
				partial = true
				return nil
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if entry.IsDir() {
				if compareLocalWalkPaths(key, cursor) < 0 && !strings.HasPrefix(cursor, key+"/") {
					return fs.SkipDir
				}
				return nil
			}
			if compareLocalWalkPaths(key, cursor) <= 0 {
				return nil
			}
			visited++
			if visited > adminScanLimit {
				partial = true
				return stop
			}
			if !entry.Type().IsRegular() {
				last = key
				return nil
			}
			object, statErr := l.stat(ctx, key)
			if statErr != nil {
				partial = true
				last = key
				return nil
			}
			if len(objects) >= limit {
				return stop
			}
			objects = append(objects, object)
			last = key
			return nil
		})
		if errors.Is(err, stop) {
			return objects, last, true, nil
		}
		if err != nil {
			return nil, "", true, err
		}
	}
	return objects, "", partial, nil
}

// WalkDir sorts sibling basenames before visiting a directory's entire subtree.
// Comparing whole keys instead would order "a.jpg" before "a/file.jpg" even
// though WalkDir visits the latter first, permanently skipping the sibling on
// the next page. Component ordering also works after the cursor object (or its
// directory) has been removed; resumption never requires finding it on disk.
func compareLocalWalkPaths(left, right string) int {
	leftParts, rightParts := strings.Split(left, "/"), strings.Split(right, "/")
	for i := 0; i < len(leftParts) && i < len(rightParts); i++ {
		if comparison := strings.Compare(leftParts[i], rightParts[i]); comparison != 0 {
			return comparison
		}
	}
	if len(leftParts) < len(rightParts) {
		return -1
	}
	if len(leftParts) > len(rightParts) {
		return 1
	}
	return 0
}

// openMediaParent anchors each directory handle and rejects symlinks, including
// replacement between Lstat and OpenRoot. Operations stay inside the data root.
func openDataRoot(dataRoot string) (*os.Root, error) {
	info, err := os.Lstat(dataRoot)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrObjectChanged
	}
	root, err := os.OpenRoot(dataRoot)
	if err != nil {
		return nil, err
	}
	actual, err := root.Stat(".")
	if err != nil || !os.SameFile(info, actual) {
		root.Close()
		return nil, ErrObjectChanged
	}
	return root, nil
}

func openMediaParent(dataRoot, key string) (*os.Root, string, error) {
	if !managedTree(key) {
		return nil, "", ErrObjectChanged
	}
	return openRelativeMediaParent(dataRoot, key)
}

func openRelativeMediaParent(dataRoot, key string) (*os.Root, string, error) {
	root, err := openDataRoot(dataRoot)
	if err != nil {
		return nil, "", err
	}
	parts := strings.Split(key, "/")
	for _, component := range parts[:len(parts)-1] {
		info, err := root.Lstat(component)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			root.Close()
			return nil, "", ErrObjectChanged
		}
		child, err := root.OpenRoot(component)
		if err != nil {
			root.Close()
			return nil, "", err
		}
		actual, err := child.Stat(".")
		root.Close()
		if err != nil || !os.SameFile(info, actual) {
			child.Close()
			return nil, "", ErrObjectChanged
		}
		root = child
	}
	return root, parts[len(parts)-1], nil
}

func (l *localAdmin) stat(ctx context.Context, key string) (Object, error) {
	if err := ctx.Err(); err != nil {
		return Object{}, err
	}
	root, name, err := openMediaParent(l.storage.dataRoot, key)
	if err != nil {
		return Object{}, err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return Object{}, err
	}
	if !info.Mode().IsRegular() {
		return Object{}, ErrObjectChanged
	}
	return Object{Key: key, SizeBytes: info.Size(), LastModified: info.ModTime().UnixMilli(), identity: info}, nil
}

func (l *localAdmin) remove(ctx context.Context, expected Object) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, protected := classifyObject(expected.Key)
	if protected != "" {
		return ErrObjectChanged
	}
	root, name, err := openMediaParent(l.storage.dataRoot, expected.Key)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	current := Object{Key: expected.Key, SizeBytes: info.Size(), LastModified: info.ModTime().UnixMilli(), identity: info}
	if !info.Mode().IsRegular() || !sameObject(expected, current) {
		return ErrObjectChanged
	}
	return root.Remove(name)
}

type s3Admin struct{ storage *S3Storage }

func (s *s3Admin) info() StorageInfo {
	return StorageInfo{Driver: "s3", Bucket: s.storage.bucket, Prefix: s.storage.prefix, Scope: "configured bucket/prefix media trees only", CleanupSupported: true}
}

func (s *s3Admin) list(ctx context.Context, cursor string, limit int) ([]Object, string, bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	objects := make([]Object, 0)
	last := cursor
	visited := 0
	for _, tree := range mediaTrees {
		if tree < cursor && !strings.HasPrefix(cursor, tree+"/") {
			continue
		}
		prefix := s.storage.key(tree + "/")
		start := ""
		if cursor != "" {
			start = s.storage.key(cursor)
		}
		for info := range s.storage.client.ListObjects(ctx, s.storage.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true, StartAfter: start, MaxKeys: 200}) {
			if info.Err != nil {
				if ctx.Err() != nil {
					return objects, last, true, nil
				}
				return nil, "", true, ErrAdminUnavailable
			}
			visited++
			if visited > adminScanLimit {
				return objects, last, true, nil
			}
			key := info.Key
			if s.storage.prefix != "" {
				expectedPrefix := s.storage.prefix + "/"
				if !strings.HasPrefix(key, expectedPrefix) {
					continue
				}
				key = strings.TrimPrefix(key, expectedPrefix)
			}
			if !strings.HasPrefix(info.Key, prefix) || !managedTree(key) || key <= cursor {
				continue
			}
			if len(objects) >= limit {
				return objects, last, true, nil
			}
			objects = append(objects, Object{Key: key, SizeBytes: info.Size, LastModified: info.LastModified.UnixMilli(), etag: info.ETag, version: info.VersionID})
			last = key
		}
		if ctx.Err() != nil {
			return objects, last, true, nil
		}
	}
	return objects, "", false, nil
}

func (s *s3Admin) stat(ctx context.Context, key string) (Object, error) {
	if !managedTree(key) || path.Clean(key) != key {
		return Object{}, ErrObjectChanged
	}
	info, err := s.storage.client.StatObject(ctx, s.storage.bucket, s.storage.key(key), minio.StatObjectOptions{})
	if err != nil {
		response := minio.ToErrorResponse(err)
		if response.Code == "NoSuchKey" || response.Code == "NoSuchVersion" || response.Code == "NotFound" {
			return Object{}, os.ErrNotExist
		}
		return Object{}, err
	}
	return Object{Key: key, SizeBytes: info.Size, LastModified: info.LastModified.UnixMilli(), etag: info.ETag, version: info.VersionID}, nil
}

func (s *s3Admin) remove(ctx context.Context, expected Object) error {
	_, protected := classifyObject(expected.Key)
	if protected != "" {
		return ErrObjectChanged
	}
	current, err := s.stat(ctx, expected.Key)
	if err != nil {
		return err
	}
	if !sameObject(expected, current) {
		return ErrObjectChanged
	}
	// Delete exactly the previewed version when versioning is enabled. Older
	// versions can become current afterwards; this is not a purge of key history.
	// This SDK has no conditional DELETE for unversioned keys, so cooperating
	// writers must avoid overwriting an archived key between this HEAD and DELETE.
	return s.storage.client.RemoveObject(ctx, s.storage.bucket, s.storage.key(expected.Key), minio.RemoveObjectOptions{VersionID: current.version})
}
