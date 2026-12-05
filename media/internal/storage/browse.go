package storage

import (
	"context"
	"errors"
	"path"
	"strings"
	"time"
)

var ErrInvalidDirectory = errors.New("invalid storage directory")

// Directory sizes include descendants, and are lower bounds when SizePartial is
// true. No descendant names are returned until that directory is opened.
type Directory struct {
	Key          string `json:"key"`
	Name         string `json:"name"`
	SizeBytes    int64  `json:"size_bytes"`
	ObjectsCount int    `json:"objects_count"`
	LastModified int64  `json:"last_modified"`
	SizePartial  bool   `json:"size_partial"`
	SizeError    bool   `json:"size_error"`
}

type DirectoryPage struct {
	StorageInfo
	Directory   string      `json:"directory"`
	Directories []Directory `json:"directories"`
	Objects     []Object    `json:"objects"`
	NextCursor  string      `json:"next_cursor"`
	Partial     bool        `json:"partial"`
}

// directorySizeProgress makes recursive folder totals resumable across
// requests. The cursor is backend-specific and never leaves the server.
type directorySizeProgress struct {
	Cursor       string
	SizeBytes    int64
	ObjectsCount int
	LastModified int64
	UpdatedAt    time.Time
	Complete     bool
	Failed       bool
}

type browseSizeBackend interface {
	advanceDirectorySize(context.Context, *Directory, *int, *directorySizeProgress) (bool, bool)
}

const (
	browseProgressTTL        = 10 * time.Minute
	browseCompletedSizeTTL   = time.Minute
	browseProgressMaxEntries = 512
)

type browseBackend interface {
	browse(context.Context, string, string, int) ([]Directory, []Object, string, bool, error)
}

func validDirectory(directory string) bool {
	if directory == "" {
		return true
	}
	if len(directory) > 2048 || !strings.HasSuffix(directory, "/") {
		return false
	}
	key := strings.TrimSuffix(directory, "/")
	if key == "" || strings.ContainsAny(key, "\\\x00") || path.IsAbs(key) || path.Clean(key) != key {
		return false
	}
	for _, tree := range mediaTrees {
		if key == tree || strings.HasPrefix(key, tree+"/") {
			return true
		}
	}
	return false
}

func validBrowseCursor(directory, cursor string) bool {
	if cursor == "" {
		return true
	}
	// A zero-byte S3 directory marker may itself be the last scanned key.
	if cursor == directory {
		return true
	}
	if !strings.HasPrefix(cursor, directory) || len(cursor) > 2048 {
		return false
	}
	if strings.Contains(strings.TrimSuffix(strings.TrimPrefix(cursor, directory), "/"), "/") {
		return false
	}
	if strings.HasSuffix(cursor, "/") {
		return validDirectory(cursor)
	}
	return directory != "" && managedTree(cursor)
}

// Browse lists only the requested directory. Recursive scans are restricted to
// size summaries for the visible child folders; cleanup continues to use List.
func (a *Admin) Browse(ctx context.Context, directory, cursor string, limit int) (DirectoryPage, error) {
	info, err := a.Info()
	if err != nil {
		return DirectoryPage{}, err
	}
	if !validDirectory(directory) {
		return DirectoryPage{}, ErrInvalidDirectory
	}
	if !validBrowseCursor(directory, cursor) {
		return DirectoryPage{}, ErrInvalidCursor
	}
	backend, ok := a.backend.(browseBackend)
	if !ok {
		return DirectoryPage{}, ErrAdminUnavailable
	}
	if limit < 1 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	ctx, cancel := context.WithTimeout(ctx, adminTimeout)
	defer cancel()
	directories, objects, next, partial, err := backend.browse(ctx, directory, cursor, limit)
	if err != nil {
		return DirectoryPage{}, ErrAdminUnavailable
	}
	page := DirectoryPage{StorageInfo: info, Directory: directory, Directories: directories, Objects: make([]Object, 0, len(objects)), NextCursor: next, Partial: partial}
	if sizeBackend, ok := a.backend.(browseSizeBackend); ok {
		a.browseSizeMu.Lock()
		now := time.Now()
		if a.browseSizes == nil {
			a.browseSizes = make(map[string]directorySizeProgress)
		}
		for key, progress := range a.browseSizes {
			ttl := browseProgressTTL
			if progress.Complete {
				ttl = browseCompletedSizeTTL
			}
			if now.Sub(progress.UpdatedAt) > ttl {
				delete(a.browseSizes, key)
			}
		}
		budget := adminScanLimit
		sizeCtx, cancel := browseSizeContext(ctx)
		defer cancel()
		for index := range page.Directories {
			folder := &page.Directories[index]
			progress := a.browseSizes[folder.Key]
			ttl := browseProgressTTL
			if progress.Complete {
				ttl = browseCompletedSizeTTL
			}
			if progress.UpdatedAt.IsZero() || now.Sub(progress.UpdatedAt) > ttl {
				progress = directorySizeProgress{}
			}
			if !progress.Complete {
				progress.Complete, progress.Failed = sizeBackend.advanceDirectorySize(sizeCtx, folder, &budget, &progress)
			}
			progress.UpdatedAt = now
			folder.SizeBytes = progress.SizeBytes
			folder.ObjectsCount = progress.ObjectsCount
			folder.LastModified = progress.LastModified
			folder.SizePartial = !progress.Complete
			folder.SizeError = progress.Failed
			a.browseSizes[folder.Key] = progress
			page.Partial = page.Partial || folder.SizePartial
		}
		for len(a.browseSizes) > browseProgressMaxEntries {
			var oldestKey string
			var oldest time.Time
			for key, progress := range a.browseSizes {
				if oldest.IsZero() || progress.UpdatedAt.Before(oldest) {
					oldestKey, oldest = key, progress.UpdatedAt
				}
			}
			delete(a.browseSizes, oldestKey)
		}
		cancel()
		a.browseSizeMu.Unlock()
	} else {
		for _, folder := range directories {
			page.Partial = page.Partial || folder.SizePartial
		}
	}
	for _, object := range objects {
		object, unavailable := a.decorate(ctx, object)
		page.Partial = page.Partial || unavailable
		page.Objects = append(page.Objects, object)
	}
	return page, nil
}
