package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
)

// RecordingObject identifies one uploaded recording under a data-root-relative
// key (without the configured S3 prefix). ETag is an opaque identity token; it
// need not be an MD5 checksum, especially for multipart or encrypted objects.
type RecordingObject struct {
	Key          string
	Size         int64
	ETag         string
	VersionID    string
	LastModified time.Time
}

// RecordingStorage is optional: ordinary Storage implementations and local
// storage retain their existing behavior. Callers stream closed recordings to
// this interface and persist the returned identity in their upload ledger.
type RecordingStorage interface {
	Storage
	RecordingStorageID() string
	PutRecording(ctx context.Context, key string, source io.Reader, size int64) (RecordingObject, error)
	StatRecording(ctx context.Context, key string) (RecordingObject, error)
	OpenRecording(ctx context.Context, key string) (io.ReadCloser, error)
	RemoveRecording(ctx context.Context, expected RecordingObject) error
}

var _ RecordingStorage = (*S3Storage)(nil)

// DownloadURLSigner optionally creates browser-download URLs for standalone
// exports. The filename is restricted to a basename to prevent response header
// injection through S3 response overrides.
type DownloadURLSigner interface {
	SignDownloadURL(key, filename string, ttlSec int64) (url string, expiresAtMS int64, ok bool)
}

func (s *S3Storage) SignDownloadURL(key, filename string, ttlSec int64) (string, int64, bool) {
	if !strings.HasPrefix(key, "videos/exports/") || path.Base(key) != filename || strings.ContainsAny(filename, "\r\n\"\\") {
		return "", 0, false
	}
	if ttlSec <= 0 {
		ttlSec = 300
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	params := url.Values{}
	params.Set("response-content-disposition", `attachment; filename="`+filename+`"`)
	u, err := s.client.PresignedGetObject(ctx, s.bucket, s.key(key), time.Duration(ttlSec)*time.Second, params)
	if err != nil {
		return "", 0, false
	}
	return u.String(), time.Now().Add(time.Duration(ttlSec) * time.Second).UnixMilli(), true
}

// RecordingStorageID binds the upload ledger to the endpoint, bucket and
// namespace, independently of credential rotations. No credentials are included.
func (s *S3Storage) RecordingStorageID() string {
	u := *s.client.EndpointURL()
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	identity := strings.TrimRight(u.String(), "/") + "\x00" + s.bucket + "\x00" + strings.Trim(s.prefix, "/")
	digest := sha256.Sum256([]byte(identity))
	return "s3:" + hex.EncodeToString(digest[:])
}

func validRecordingKey(key string) bool {
	return (strings.HasPrefix(key, "segments/") || strings.HasPrefix(key, "videos/recordings/") || strings.HasPrefix(key, "videos/exports/")) && managedTree(key)
}

// PutRecording uses the SDK's streaming/multipart uploader with a known size.
// It does not load an entire recording into memory and obeys caller cancellation.
func (s *S3Storage) PutRecording(ctx context.Context, key string, source io.Reader, size int64) (RecordingObject, error) {
	if !validRecordingKey(key) || size < 0 || source == nil {
		return RecordingObject{}, fmt.Errorf("invalid recording upload")
	}
	if err := ctx.Err(); err != nil {
		return RecordingObject{}, err
	}
	info, err := s.client.PutObject(ctx, s.bucket, s.key(key), source, size, minio.PutObjectOptions{ContentType: contentTypeFor(key)})
	if err != nil {
		return RecordingObject{}, err
	}
	if info.Size != size || info.ETag == "" {
		return RecordingObject{}, fmt.Errorf("recording upload returned an incomplete object identity")
	}
	return RecordingObject{Key: key, Size: info.Size, ETag: info.ETag, VersionID: info.VersionID, LastModified: info.LastModified}, nil
}

func recordingStorageError(err error) error {
	if err == nil {
		return nil
	}
	response := minio.ToErrorResponse(err)
	switch response.Code {
	case "NoSuchKey", "NoSuchVersion", "NotFound":
		return fmt.Errorf("recording object: %w", os.ErrNotExist)
	}
	return err
}

func recordingObject(key string, info minio.ObjectInfo) RecordingObject {
	return RecordingObject{Key: key, Size: info.Size, ETag: info.ETag, VersionID: info.VersionID, LastModified: info.LastModified}
}

func (s *S3Storage) StatRecording(ctx context.Context, key string) (RecordingObject, error) {
	if !validRecordingKey(key) {
		return RecordingObject{}, ErrObjectChanged
	}
	if err := ctx.Err(); err != nil {
		return RecordingObject{}, err
	}
	info, err := s.client.StatObject(ctx, s.bucket, s.key(key), minio.StatObjectOptions{})
	if err != nil {
		return RecordingObject{}, recordingStorageError(err)
	}
	return recordingObject(key, info), nil
}

// OpenRecording starts an SDK GET now, rather than returning minio.Object's
// lazy reader, so missing objects and access errors are reported by this call.
// The caller must close the returned body, and keep ctx alive until it is read.
func (s *S3Storage) OpenRecording(ctx context.Context, key string) (io.ReadCloser, error) {
	if !validRecordingKey(key) {
		return nil, ErrObjectChanged
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	body, _, _, err := (minio.Core{Client: s.client}).GetObject(ctx, s.bucket, s.key(key), minio.GetObjectOptions{})
	if err != nil {
		return nil, recordingStorageError(err)
	}
	return body, nil
}

// RemoveRecording rechecks the current identity before deleting. A versioned
// bucket deletes exactly the confirmed version, never a replacement version.
// Unversioned recording keys must be unique and immutable: this SDK does not
// expose conditional DELETE, so external overwrites during HEAD/DELETE cannot
// be guarded atomically. Caller-owned locks should serialize local writers.
func (s *S3Storage) RemoveRecording(ctx context.Context, expected RecordingObject) error {
	if !validRecordingKey(expected.Key) || expected.Size < 0 || expected.ETag == "" {
		return ErrObjectChanged
	}
	current, err := s.StatRecording(ctx, expected.Key)
	if err != nil {
		return err
	}
	if current.Size != expected.Size || current.ETag != expected.ETag || current.VersionID != expected.VersionID || (!expected.LastModified.IsZero() && expected.LastModified.UnixMilli() != current.LastModified.UnixMilli()) {
		return ErrObjectChanged
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err = s.client.RemoveObject(ctx, s.bucket, s.key(expected.Key), minio.RemoveObjectOptions{VersionID: expected.VersionID})
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return recordingStorageError(err)
}
