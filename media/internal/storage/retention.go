package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
	"time"

	"github.com/minio/minio-go/v7"
)

// RetentionObject is the durable identity of a file or a current S3 object.
// It is kept in an internal cleanup manifest, never returned to the browser.
type RetentionObject struct {
	Key        string
	Size       int64
	ModifiedNS int64
	FileID     string
	ETag       string
	Version    string
}

func (o RetentionObject) ModifiedMS() int64 { return o.ModifiedNS / int64(time.Millisecond) }

func localFileID(info os.FileInfo) string {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
}

func LocalRetentionID(dataRoot string) (string, error) {
	root, err := openDataRoot(dataRoot)
	if err != nil {
		return "", err
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil {
		return "", err
	}
	id := localFileID(info)
	if id == "" {
		return "", ErrAdminUnavailable
	}
	return id, nil
}

func retentionLocalObject(key string, info os.FileInfo) (RetentionObject, error) {
	id := localFileID(info)
	if !info.Mode().IsRegular() || id == "" {
		return RetentionObject{}, ErrObjectChanged
	}
	return RetentionObject{Key: key, Size: info.Size(), ModifiedNS: info.ModTime().UnixNano(), FileID: id}, nil
}

// WalkLocalRetention walks only recorder-owned trees and scratch directories.
// It neither follows symlinks nor treats arbitrary files in the data root as media.
func WalkLocalRetention(ctx context.Context, dataRoot string, visit func(RetentionObject) error) error {
	root, err := openDataRoot(dataRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(key string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil // a working file was already removed by its owner
		}
		if err != nil || key == "." {
			return err
		}
		if entry.IsDir() {
			if !strings.Contains(key, "/") && !retentionLocalTree(key) {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !strings.Contains(key, "/") {
			return nil
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		object, err := retentionLocalObject(key, info)
		if err != nil {
			return err
		}
		return visit(object)
	})
}

func retentionLocalTree(name string) bool {
	for _, tree := range mediaTrees {
		if name == tree {
			return true
		}
	}
	return name == "tmp" || strings.HasPrefix(name, "recording-export-") || strings.HasPrefix(name, "recording-range-export-")
}

func LocalRetentionObject(dataRoot, key string) (RetentionObject, error) {
	root, name, err := openRetentionParent(dataRoot, key)
	if err != nil {
		return RetentionObject{}, err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return RetentionObject{}, err
	}
	return retentionLocalObject(key, info)
}

func RemoveLocalRetentionObject(dataRoot string, expected RetentionObject) error {
	root, name, err := openRetentionParent(dataRoot, expected.Key)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	current, err := retentionLocalObject(expected.Key, info)
	if err != nil || expected != current {
		return ErrObjectChanged
	}
	return root.Remove(name)
}

func openRetentionParent(dataRoot, key string) (*os.Root, string, error) {
	tree, _, ok := strings.Cut(key, "/")
	if !ok || !retentionLocalTree(tree) || path.Clean(key) != key || strings.ContainsAny(key, "\\\x00") {
		return nil, "", ErrObjectChanged
	}
	return openRelativeMediaParent(dataRoot, key)
}

// WalkRetention lists the current objects within recognized project media trees.
func (s *S3Storage) WalkRetention(ctx context.Context, visit func(RetentionObject) error) error {
	for _, tree := range mediaTrees {
		prefix := s.key(tree + "/")
		ctx, cancel := context.WithCancel(ctx)
		err := func() error {
			for info := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true, MaxKeys: 500}) {
				if info.Err != nil {
					return info.Err
				}
				if !strings.HasPrefix(info.Key, prefix) {
					continue
				}
				key := tree + "/" + strings.TrimPrefix(info.Key, prefix)
				if !managedTree(key) {
					continue
				}
				if err := visit(retentionS3Object(key, info)); err != nil {
					return err
				}
			}
			return ctx.Err()
		}()
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

func retentionS3Object(key string, info minio.ObjectInfo) RetentionObject {
	return RetentionObject{Key: key, Size: info.Size, ModifiedNS: info.LastModified.UnixNano(), ETag: info.ETag, Version: info.VersionID}
}

func (s *S3Storage) RetentionObject(ctx context.Context, key string) (RetentionObject, error) {
	if !managedTree(key) {
		return RetentionObject{}, ErrObjectChanged
	}
	info, err := s.client.StatObject(ctx, s.bucket, s.key(key), minio.StatObjectOptions{})
	if err != nil {
		return RetentionObject{}, recordingStorageError(err)
	}
	return retentionS3Object(key, info), nil
}

func (s *S3Storage) RemoveRetentionObject(ctx context.Context, expected RetentionObject) error {
	current, err := s.RetentionObject(ctx, expected.Key)
	if err != nil {
		return err
	}
	if expected != current || current.ETag == "" {
		return ErrObjectChanged
	}
	allowed, err := s.RetentionVersionSafe(ctx, expected.Key, expected.Version)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrObjectChanged
	}
	return recordingStorageError(s.client.RemoveObject(ctx, s.bucket, s.key(expected.Key), minio.RemoveObjectOptions{VersionID: expected.Version}))
}

// RetentionMediaKind shares the existing storage administration classification
// for ordinary media. Export keys are explicitly included in manual retention.
func RetentionMediaKind(key string) string {
	kind, protection := classifyObject(key)
	if protection == "" || kind == "segment" || kind == "recording" {
		return kind
	}
	if managedTree(key) && strings.HasPrefix(key, "videos/exports/") && strings.HasPrefix(path.Base(key), "export_") && path.Ext(key) == ".mp4" {
		return "export"
	}
	return ""
}

// RetentionVersionSafe keeps a previous payload from becoming visible again
// after removing a current version. Historical versions are managed by the
// bucket's lifecycle. Only consult the version listing for versioned keys.
func (s *S3Storage) RetentionVersionSafe(ctx context.Context, key, version string) (bool, error) {
	if version == "" {
		return true, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	fullKey := s.key(key)
	for info := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: fullKey, WithVersions: true, Recursive: true}) {
		if info.Err != nil {
			return false, recordingStorageError(info.Err)
		}
		if info.Key == fullKey && info.VersionID != version && !info.IsDeleteMarker {
			return false, nil
		}
	}
	return ctx.Err() == nil, ctx.Err()
}
