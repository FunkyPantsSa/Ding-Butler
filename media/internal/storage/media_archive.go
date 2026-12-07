package storage

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/ding-butler/mi-butler/media/internal/mediapath"
	"github.com/minio/minio-go/v7"
)

// IsArchivableMedia includes current and legacy snapshots and event clips.
// Continuous recordings have their own upload ledger.
func IsArchivableMedia(key string) bool {
	if !mediapath.Valid(key) {
		return false
	}
	ext := strings.ToLower(path.Ext(key))
	name := path.Base(key)
	if strings.HasSuffix(strings.TrimSuffix(strings.ToLower(name), ext), ".tmp") {
		return false
	}
	if strings.HasPrefix(key, "basemaps/") {
		return ext != ".mp4"
	}
	kind, _ := classifyObject(key)
	return kind == "patrol" || kind == "snapshot" || kind == "event" || kind == "clip" ||
		(strings.HasPrefix(key, "clips/") && strings.HasPrefix(name, "clip_") && ext != ".mp4")
}

// ArchiveMedia creates an immutable object or verifies a previous upload of
// exactly the same bytes. A timeout after a successful PUT is safe to retry.
func (s *S3Storage) ArchiveMedia(ctx context.Context, key string, file *os.File, size int64) (RetentionObject, error) {
	if !IsArchivableMedia(key) || size <= 0 {
		return RetentionObject{}, ErrObjectChanged
	}
	object, err := s.RetentionObject(ctx, key)
	if err == nil {
		if object.Size != size || object.ETag == "" {
			return RetentionObject{}, ErrObjectChanged
		}
		if err := s.verifyArchivedMedia(ctx, object, file); err != nil {
			return RetentionObject{}, err
		}
		return object, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return RetentionObject{}, err
	}
	opts := minio.PutObjectOptions{ContentType: contentTypeFor(key), SendContentMd5: true}
	opts.SetMatchETagExcept("*")
	info, err := s.client.PutObject(ctx, s.bucket, s.key(key), file, size, opts)
	if err != nil {
		return RetentionObject{}, err
	}
	object, err = s.RetentionObject(ctx, key)
	if err != nil {
		return RetentionObject{}, err
	}
	if info.Size != size || info.ETag == "" || object.ETag != info.ETag || object.Version != info.VersionID || object.Size != size {
		return RetentionObject{}, ErrObjectChanged
	}
	return object, nil
}

func (s *S3Storage) verifyArchivedMedia(ctx context.Context, object RetentionObject, file *os.File) error {
	// Old single-part uploads normally carry the content MD5 as their ETag.
	// For an opaque or multipart ETag, verify the actual bytes instead.
	localMD5, localSHA := md5.New(), sha256.New()
	if _, err := io.Copy(io.MultiWriter(localMD5, localSHA), file); err != nil {
		return err
	}
	if hex.EncodeToString(localMD5.Sum(nil)) == object.ETag {
		return nil
	}
	opts := minio.GetObjectOptions{VersionID: object.Version}
	if err := opts.SetMatchETag(object.ETag); err != nil {
		return err
	}
	remote, _, _, err := (minio.Core{Client: s.client}).GetObject(ctx, s.bucket, s.key(object.Key), opts)
	if err != nil {
		return err
	}
	defer remote.Close()
	remoteSHA := sha256.New()
	read, err := io.Copy(remoteSHA, io.LimitReader(remote, object.Size+1))
	if err != nil {
		return err
	}
	if read != object.Size || !bytes.Equal(localSHA.Sum(nil), remoteSHA.Sum(nil)) {
		return fmt.Errorf("archived media differs from the local source: %w", ErrObjectChanged)
	}
	return nil
}
