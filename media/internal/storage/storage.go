// Package storage abstracts media file storage: either plain local disk
// (LocalStorage) or an S3-compatible object store (S3Storage). The caller
// decides which driver to use based on configuration.
package storage

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// Storage stores media data under a data-root-relative path and can produce a
// retrievable URL for previously stored data.
type Storage interface {
	// Put stores media data at its already classified, data-root-relative path
	// (e.g. "images/events/2026/12/04/21/cam1/snap_123.jpg").
	Put(relPath string, data []byte) error
	// SignURL returns a retrievable URL for relPath.
	// ok=false means this storage does not manage that path (caller falls back to local signing).
	SignURL(relPath string, ttlSec int64) (url string, expiresAtMS int64, ok bool)
}

// LocalStorage keeps media under a local dataRoot directory and signs
// /files/... URLs with its own HMAC secret (same algorithm as media/internal/signer).
type LocalStorage struct {
	dataRoot string
	secret   []byte
}

// NewLocal builds a LocalStorage rooted at dataRoot. secret is the HMAC key
// used to sign /files/ URLs (pass cfg.SignSecret so the /files/ handler can verify).
func NewLocal(dataRoot, secret string) *LocalStorage {
	return &LocalStorage{dataRoot: dataRoot, secret: []byte(secret)}
}

// Put writes data to dataRoot/relPath, creating parent directories as needed.
func (l *LocalStorage) Put(relPath string, data []byte) error {
	abs := filepath.Join(l.dataRoot, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	return os.WriteFile(abs, data, 0o644)
}

// SignURL returns a relative signed URL "/files/{relPath}?expires=..&sig=..".
// It manages every path, so ok is always true.
func (l *LocalStorage) SignURL(relPath string, ttlSec int64) (string, int64, bool) {
	if ttlSec <= 0 {
		ttlSec = 300
	}
	clean := strings.TrimPrefix(relPath, "/")
	exp := time.Now().Add(time.Duration(ttlSec) * time.Second).UnixMilli()
	sig := l.compute(fmt.Sprintf("%s:%d", clean, exp))
	q := url.Values{}
	q.Set("expires", strconv.FormatInt(exp, 10))
	q.Set("sig", sig)
	return fmt.Sprintf("/files/%s?%s", clean, q.Encode()), exp, true
}

// compute mirrors media/internal/signer's HMAC-SHA256 hex signature over
// "{path}:{expiresMilli}" using the injected secret.
func (l *LocalStorage) compute(msg string) string {
	mac := hmac.New(sha256.New, l.secret)
	mac.Write([]byte(msg))
	return hex.EncodeToString(mac.Sum(nil))
}

// S3Config holds the settings needed to connect to an S3-compatible endpoint.
type S3Config struct {
	Endpoint  string
	AccessKey string
	SecretKey string
	Bucket    string
	Region    string
	Prefix    string
	Secure    bool
}

// S3Storage stores media in an S3-compatible object store. relPath is used as
// the object key (prefixed with Prefix when configured).
type S3Storage struct {
	client *minio.Client
	bucket string
	prefix string
}

// NewS3 builds an S3Storage client and ensures the bucket exists
// (creating it when missing; already-exists errors are ignored).
func NewS3(cfg S3Config) (*S3Storage, error) {
	s, err := newS3Storage(cfg)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.EnsureBucket(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func newS3Storage(cfg S3Config) (*S3Storage, error) {
	// minio-go (go<=1.24 compatible versions) prepends the transport scheme
	// itself, so strip an optional "http://"/"https://" from the endpoint and
	// derive the secure flag from it. Scheme-less endpoints keep cfg.Secure.
	endpoint, secure := normalizeEndpoint(cfg.Endpoint, cfg.Secure)
	client, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: secure,
		Region: cfg.Region,
	})
	if err != nil {
		return nil, err
	}
	return &S3Storage{client: client, bucket: cfg.Bucket, prefix: strings.Trim(cfg.Prefix, "/")}, nil
}

// EnsureBucket is retried by the media archiver so local staging still works
// if RustFS is down when the media service starts.
func (s *S3Storage) EnsureBucket(ctx context.Context) error {
	exists, err := s.client.BucketExists(ctx, s.bucket)
	if err != nil {
		return err
	}
	if !exists {
		if err := s.client.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{}); err != nil {
			if !isBucketExistsErr(err) {
				return err
			}
		}
	}
	return nil
}

// normalizeEndpoint accepts both "https://s3.example.com" and "s3.example.com"
// forms. It returns the scheme-less host and the effective secure flag: when a
// scheme is present it is authoritative, otherwise the given flag is kept.
func normalizeEndpoint(endpoint string, secure bool) (string, bool) {
	if !strings.Contains(endpoint, "://") {
		return endpoint, secure
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return endpoint, secure
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		return u.Host, false
	case "https":
		return u.Host, true
	}
	return endpoint, secure
}

// Put uploads data to bucket with key prefix+relPath.
func (s *S3Storage) Put(relPath string, data []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return s.PutContext(ctx, relPath, data)
}

func (s *S3Storage) PutContext(ctx context.Context, relPath string, data []byte) error {
	_, err := s.client.PutObject(ctx, s.bucket, s.key(relPath), bytes.NewReader(data), int64(len(data)), minio.PutObjectOptions{
		ContentType: contentTypeFor(relPath),
	})
	return err
}

// SignExistingURL verifies the mirror before redirecting a caller away from a
// usable local copy. Presigning alone does not check that the upload succeeded.
func (s *S3Storage) SignExistingURL(ctx context.Context, key string, ttlSec int64) (string, int64, bool) {
	if object, err := s.client.StatObject(ctx, s.bucket, s.key(key), minio.StatObjectOptions{}); err != nil || object.Size <= 0 {
		return "", 0, false
	}
	return s.signURL(ctx, key, ttlSec)
}

// SignURL presigns a GET URL for archived media, including uploaded recordings.
// The caller must check its upload ledger before signing a recording path:
// an older local-only segment may not exist in the object store.
func (s *S3Storage) SignURL(relPath string, ttlSec int64) (string, int64, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return s.signURL(ctx, relPath, ttlSec)
}

func (s *S3Storage) signURL(ctx context.Context, relPath string, ttlSec int64) (string, int64, bool) {
	if ttlSec <= 0 {
		ttlSec = 300
	}
	u, err := s.client.PresignedGetObject(ctx, s.bucket, s.key(relPath), time.Duration(ttlSec)*time.Second, nil)
	if err != nil {
		return "", 0, false
	}
	exp := time.Now().Add(time.Duration(ttlSec) * time.Second).UnixMilli()
	return u.String(), exp, true
}

// key joins the configured prefix and relPath into an object key.
func (s *S3Storage) key(relPath string) string {
	if s.prefix == "" {
		return relPath
	}
	return s.prefix + "/" + relPath
}

func isBucketExistsErr(err error) bool {
	if err == nil {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "BucketAlreadyOwnedByYou") ||
		strings.Contains(msg, "BucketAlreadyExists")
}

func contentTypeFor(relPath string) string {
	switch {
	case strings.HasSuffix(relPath, ".jpg"), strings.HasSuffix(relPath, ".jpeg"):
		return "image/jpeg"
	case strings.HasSuffix(relPath, ".mp4"):
		return "video/mp4"
	case strings.HasSuffix(relPath, ".png"):
		return "image/png"
	}
	return "application/octet-stream"
}

// FromConfig picks the storage driver. driver is one of "local", "s3" or ""
// (empty means auto-detect: a non-empty bucket implies S3). The decision rules:
//
//	driver == "s3"                                  -> S3 (requires bucket and endpoint)
//	driver == ""   && bucket != ""                   -> S3
//	otherwise                                        -> Local
//
// storage deliberately does not import media/internal/config; callers pass the
// resolved values explicitly.
func FromConfig(recordDir, secret, driver string, s3cfg S3Config) (Storage, error) {
	if driver == "s3" {
		if strings.TrimSpace(s3cfg.Bucket) == "" || strings.TrimSpace(s3cfg.Endpoint) == "" {
			return nil, fmt.Errorf("MEDIA_STORAGE=s3 requires MEDIA_S3_BUCKET and MEDIA_S3_ENDPOINT")
		}
		return newS3Storage(s3cfg)
	}
	if driver == "" && s3cfg.Bucket != "" {
		return newS3Storage(s3cfg)
	}
	return NewLocal(filepath.Dir(recordDir), secret), nil
}
