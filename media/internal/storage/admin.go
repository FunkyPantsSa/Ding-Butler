package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	adminScanLimit    = 5000
	adminPreviewLimit = 1000
	adminTimeout      = 10 * time.Second
	previewTTL        = 5 * time.Minute
)

var (
	ErrAdminUnavailable     = errors.New("storage administration unavailable")
	ErrInvalidRetention     = errors.New("retain_days must be between 1 and 3650")
	ErrInvalidPreview       = errors.New("preview expired, already used, or invalid; preview again")
	ErrConfirmationRequired = errors.New("confirm must be true")
	ErrObjectChanged        = errors.New("object changed since preview")
	ErrInvalidCursor        = errors.New("invalid cursor")
)

// Object exposes metadata only. Neither credentials nor download URLs are returned.
type Object struct {
	Key              string `json:"key"`
	SizeBytes        int64  `json:"size_bytes"`
	LastModified     int64  `json:"last_modified"`
	Kind             string `json:"kind"`
	Protected        bool   `json:"protected"`
	Referenced       bool   `json:"referenced"`
	ProtectionReason string `json:"protection_reason,omitempty"`
	etag             string
	version          string
	identity         os.FileInfo
}

type StorageInfo struct {
	Driver           string `json:"driver"`
	Bucket           string `json:"bucket"`
	Prefix           string `json:"prefix"`
	Scope            string `json:"scope"`
	CleanupSupported bool   `json:"cleanup_supported"`
}

type ObjectPage struct {
	StorageInfo
	Objects    []Object `json:"objects"`
	NextCursor string   `json:"next_cursor"`
	Partial    bool     `json:"partial"`
}

type Overview struct {
	StorageInfo
	ObjectsCount    int                  `json:"objects_count"`
	SizeBytes       int64                `json:"size_bytes"`
	ProtectedCount  int                  `json:"protected_count"`
	ReferencedCount int                  `json:"referenced_count"`
	ScannedCount    int                  `json:"scanned_count"`
	Partial         bool                 `json:"partial"`
	ScanLimited     bool                 `json:"scan_limited"`
	UnverifiedCount int                  `json:"unverified_count"`
	Kinds           []ObjectKindOverview `json:"kinds"`
}

type ObjectKindOverview struct {
	Kind            string `json:"kind"`
	ObjectsCount    int    `json:"objects_count"`
	SizeBytes       int64  `json:"size_bytes"`
	ProtectedCount  int    `json:"protected_count"`
	ReferencedCount int    `json:"referenced_count"`
	NewestAt        int64  `json:"newest_at"`
}

type CleanupPreview struct {
	PreviewToken    string   `json:"preview_token"`
	ExpiresAt       int64    `json:"expires_at"`
	RetainDays      int      `json:"retain_days"`
	Cutoff          int64    `json:"cutoff"`
	CandidatesCount int      `json:"candidates_count"`
	SizeBytes       int64    `json:"size_bytes"`
	ProtectedCount  int      `json:"protected_count"`
	ReferencedCount int      `json:"referenced_count"`
	ScannedCount    int      `json:"scanned_count"`
	Partial         bool     `json:"partial"`
	NextCursor      string   `json:"next_cursor"`
	Objects         []Object `json:"objects"`
}

type CleanupResult struct {
	DeletedCount int   `json:"deleted_count"`
	SkippedCount int   `json:"skipped_count"`
	FailedCount  int   `json:"failed_count"`
	FreedBytes   int64 `json:"freed_bytes"`
	Partial      bool  `json:"partial"`
}

type adminBackend interface {
	info() StorageInfo
	list(context.Context, string, int) ([]Object, string, bool, error)
	stat(context.Context, string) (Object, error)
	remove(context.Context, Object) error
}

type cleanupPlan struct {
	expires time.Time
	cutoff  int64
	objects []Object
	partial bool
}

// ReferenceChecker must fail closed if the shared reference database is unavailable.
type ReferenceChecker func(context.Context, string) (bool, error)

type Admin struct {
	backend      adminBackend
	referenced   ReferenceChecker
	mu           sync.Mutex
	plans        map[string]cleanupPlan
	now          func() time.Time
	browseSizeMu sync.Mutex
	browseSizes  map[string]directorySizeProgress
}

func NewAdmin(st Storage, referenced ReferenceChecker) *Admin {
	a := &Admin{referenced: referenced, plans: make(map[string]cleanupPlan), now: time.Now}
	switch backend := st.(type) {
	case *LocalStorage:
		a.backend = &localAdmin{storage: backend}
	case *S3Storage:
		a.backend = &s3Admin{storage: backend}
	}
	return a
}

func (a *Admin) Info() (StorageInfo, error) {
	if a == nil || a.backend == nil {
		return StorageInfo{}, ErrAdminUnavailable
	}
	return a.backend.info(), nil
}

func (a *Admin) decorate(ctx context.Context, object Object) (Object, bool) {
	object.Kind, object.ProtectionReason = classifyObject(object.Key)
	object.Protected = object.ProtectionReason != ""
	if object.Protected {
		return object, false
	}
	if a.referenced == nil {
		object.Protected, object.ProtectionReason = true, "reference_check_unavailable"
		return object, true
	}
	referenced, err := a.referenced(ctx, object.Key)
	if err != nil {
		object.Protected, object.ProtectionReason = true, "reference_check_unavailable"
		return object, true
	}
	object.Referenced = referenced
	if referenced {
		object.Protected, object.ProtectionReason = true, "database_reference"
	}
	return object, false
}

func (a *Admin) List(ctx context.Context, cursor string, limit int) (ObjectPage, error) {
	info, err := a.Info()
	if err != nil {
		return ObjectPage{}, err
	}
	if !validAdminCursor(cursor) {
		return ObjectPage{}, ErrInvalidCursor
	}
	if limit < 1 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	ctx, cancel := context.WithTimeout(ctx, adminTimeout)
	defer cancel()
	objects, next, partial, err := a.backend.list(ctx, cursor, limit)
	if err != nil {
		return ObjectPage{}, ErrAdminUnavailable
	}
	page := ObjectPage{StorageInfo: info, Objects: make([]Object, 0, len(objects)), NextCursor: next, Partial: partial}
	for _, object := range objects {
		object, unavailable := a.decorate(ctx, object)
		page.Partial = page.Partial || unavailable
		page.Objects = append(page.Objects, object)
	}
	return page, nil
}

func (a *Admin) Overview(ctx context.Context) (Overview, error) {
	info, err := a.Info()
	if err != nil {
		return Overview{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, adminTimeout)
	defer cancel()
	objects, next, partial, err := a.backend.list(ctx, "", adminScanLimit)
	if err != nil {
		return Overview{}, ErrAdminUnavailable
	}
	limited := partial || next != ""
	result := Overview{StorageInfo: info, ScannedCount: len(objects), Partial: limited, ScanLimited: limited}
	kinds := make(map[string]*ObjectKindOverview)
	for _, object := range objects {
		object, unavailable := a.decorate(ctx, object)
		if unavailable {
			result.Partial = true
			result.UnverifiedCount++
		}
		kind := kinds[object.Kind]
		if kind == nil {
			kind = &ObjectKindOverview{Kind: object.Kind}
			kinds[object.Kind] = kind
		}
		result.ObjectsCount++
		result.SizeBytes += object.SizeBytes
		kind.ObjectsCount++
		kind.SizeBytes += object.SizeBytes
		kind.NewestAt = max(kind.NewestAt, object.LastModified)
		if object.Protected {
			result.ProtectedCount++
			kind.ProtectedCount++
		}
		if object.Referenced {
			result.ReferencedCount++
			kind.ReferencedCount++
		}
	}
	result.Kinds = make([]ObjectKindOverview, 0, len(kinds))
	for _, kind := range kinds {
		result.Kinds = append(result.Kinds, *kind)
	}
	sort.Slice(result.Kinds, func(i, j int) bool {
		if result.Kinds[i].SizeBytes == result.Kinds[j].SizeBytes {
			return result.Kinds[i].Kind < result.Kinds[j].Kind
		}
		return result.Kinds[i].SizeBytes > result.Kinds[j].SizeBytes
	})
	return result, nil
}

func (a *Admin) Preview(ctx context.Context, days int, cursors ...string) (CleanupPreview, error) {
	if days < 1 || days > 3650 {
		return CleanupPreview{}, ErrInvalidRetention
	}
	if _, err := a.Info(); err != nil {
		return CleanupPreview{}, err
	}
	cursor := ""
	if len(cursors) > 0 {
		cursor = cursors[0]
	}
	if !validAdminCursor(cursor) {
		return CleanupPreview{}, ErrInvalidCursor
	}
	parentCtx := ctx
	ctx, cancel := context.WithTimeout(parentCtx, adminTimeout)
	defer cancel()
	if ctx.Err() != nil {
		return CleanupPreview{}, ErrAdminUnavailable
	}
	// Stop remote listing/HEAD work before the request deadline. This leaves
	// time to issue a usable partial preview rather than discarding every
	// successfully verified candidate when a later object is slow.
	deadline, _ := ctx.Deadline()
	margin := time.Until(deadline) / 5
	if margin > 250*time.Millisecond {
		margin = 250 * time.Millisecond
	}
	workCtx, cancelWork := context.WithDeadline(ctx, deadline.Add(-margin))
	defer cancelWork()
	objects, next, partial, err := a.backend.list(workCtx, cursor, adminPreviewLimit)
	if parentCtx.Err() != nil || (err != nil && workCtx.Err() == nil) {
		return CleanupPreview{}, ErrAdminUnavailable
	}
	partial = partial || err != nil
	now := a.now()
	expires := now.Add(previewTTL)
	result := CleanupPreview{RetainDays: days, Cutoff: now.Add(-time.Duration(days) * 24 * time.Hour).UnixMilli(), ExpiresAt: expires.UnixMilli(), Objects: []Object{}, Partial: partial || next != "", NextCursor: next}
	candidates := make([]Object, 0)
	lastProcessed := cursor
	markProcessed := func(key string) { lastProcessed = key; result.ScannedCount++ }
	pause := func() { result.Partial = true; result.NextCursor = lastProcessed }
	for _, object := range objects {
		if parentCtx.Err() != nil {
			return CleanupPreview{}, ErrAdminUnavailable
		}
		if workCtx.Err() != nil {
			pause()
			break
		}
		// Reference failures remain fail-closed for the whole preview. They use
		// the request context, not the earlier remote-work deadline, so a budget
		// pause is never mistaken for a successful reference check.
		object, unavailable := a.decorate(ctx, object)
		if unavailable {
			return CleanupPreview{}, ErrAdminUnavailable
		}
		if object.Referenced {
			result.ReferencedCount++
		}
		if object.Protected {
			result.ProtectedCount++
			markProcessed(object.Key)
			continue
		}
		if object.LastModified <= 0 || object.LastModified >= result.Cutoff {
			markProcessed(object.Key)
			continue
		}
		if len(candidates) >= adminPreviewLimit {
			pause()
			break
		}
		// HEAD/stat captures an S3 version ID when supported and avoids planning
		// a deletion from stale listing metadata.
		fresh, statErr := a.backend.stat(workCtx, object.Key)
		if statErr != nil || !sameObject(object, fresh) {
			if parentCtx.Err() != nil {
				return CleanupPreview{}, ErrAdminUnavailable
			}
			if workCtx.Err() != nil {
				// Keep the cursor before this unverified object. A subsequent
				// preview must be able to retry it with a fresh time budget.
				pause()
				break
			}
			result.Partial = true
			markProcessed(object.Key)
			continue
		}
		fresh.Kind, fresh.ProtectionReason = object.Kind, object.ProtectionReason
		object = fresh
		candidates = append(candidates, object)
		result.SizeBytes += object.SizeBytes
		if len(result.Objects) < 100 {
			result.Objects = append(result.Objects, object)
		}
		markProcessed(object.Key)
	}
	if workCtx.Err() != nil && result.ScannedCount == 0 {
		pause()
	}
	if parentCtx.Err() != nil {
		return CleanupPreview{}, ErrAdminUnavailable
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return CleanupPreview{}, ErrAdminUnavailable
	}
	result.PreviewToken = hex.EncodeToString(raw)
	result.CandidatesCount = len(candidates)
	a.mu.Lock()
	defer a.mu.Unlock()
	for token, plan := range a.plans {
		if !now.Before(plan.expires) {
			delete(a.plans, token)
		}
	}
	// Bound server-side plan memory even when clients repeatedly preview.
	if len(a.plans) >= 16 {
		for token := range a.plans {
			delete(a.plans, token)
			break
		}
	}
	a.plans[result.PreviewToken] = cleanupPlan{expires: expires, cutoff: result.Cutoff, objects: candidates, partial: result.Partial}
	return result, nil
}

func (a *Admin) Cleanup(ctx context.Context, token string, confirm bool) (CleanupResult, error) {
	if !confirm {
		return CleanupResult{}, ErrConfirmationRequired
	}
	if _, err := a.Info(); err != nil {
		return CleanupResult{}, err
	}
	a.mu.Lock()
	plan, ok := a.plans[token]
	if ok {
		delete(a.plans, token)
	}
	a.mu.Unlock()
	if !ok || !a.now().Before(plan.expires) {
		return CleanupResult{}, ErrInvalidPreview
	}
	ctx, cancel := context.WithTimeout(ctx, adminTimeout)
	defer cancel()
	result := CleanupResult{Partial: plan.partial}
	for i, expected := range plan.objects {
		if ctx.Err() != nil {
			result.SkippedCount += len(plan.objects) - i
			result.Partial = true
			break
		}
		current, err := a.backend.stat(ctx, expected.Key)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				result.SkippedCount++
			} else {
				result.FailedCount++
				result.Partial = true
			}
			continue
		}
		if !sameObject(expected, current) {
			result.SkippedCount++
			continue
		}
		current, unavailable := a.decorate(ctx, current)
		if unavailable {
			result.FailedCount++
			result.Partial = true
			continue
		}
		if current.Protected || current.LastModified <= 0 || current.LastModified >= plan.cutoff {
			result.SkippedCount++
			continue
		}
		if err := a.backend.remove(ctx, expected); err != nil {
			if errors.Is(err, ErrObjectChanged) || errors.Is(err, os.ErrNotExist) {
				result.SkippedCount++
			} else {
				result.FailedCount++
			}
			result.Partial = true
			continue
		}
		result.DeletedCount++
		result.FreedBytes += current.SizeBytes
	}
	return result, nil
}

func sameObject(expected, current Object) bool {
	if expected.Key != current.Key || expected.SizeBytes != current.SizeBytes || expected.LastModified != current.LastModified || expected.etag != current.etag || (expected.version != "" && expected.version != current.version) {
		return false
	}
	return expected.identity == nil || (current.identity != nil && os.SameFile(expected.identity, current.identity) && expected.identity.ModTime().Equal(current.identity.ModTime()))
}

var mediaTrees = []string{"basemaps", "clips", "images", "segments", "snapshots", "videos"}

func validAdminCursor(cursor string) bool {
	return cursor == "" || (len(cursor) <= 2048 && managedTree(cursor))
}

func managedTree(key string) bool {
	if key == "" || strings.ContainsAny(key, "\\\x00") || path.IsAbs(key) || path.Clean(key) != key {
		return false
	}
	for _, tree := range mediaTrees {
		if strings.HasPrefix(key, tree+"/") {
			return true
		}
	}
	return false
}

func classifyObject(key string) (string, string) {
	if !managedTree(key) {
		return "unknown", "unknown_object"
	}
	if strings.HasPrefix(key, "basemaps/") {
		return "basemap", "calibration_basemap"
	}
	if strings.HasPrefix(key, "segments/") {
		return "segment", "recording_ring"
	}
	if strings.HasPrefix(key, "videos/recordings/") {
		return "recording", "recording_archive"
	}
	ext := strings.ToLower(path.Ext(key))
	image := ext == ".jpg" || ext == ".jpeg" || ext == ".png"
	name := path.Base(key)
	if image && strings.HasPrefix(key, "images/patrol/") && strings.HasPrefix(name, "patrol_") {
		return "patrol", ""
	}
	snapshot := strings.HasPrefix(name, "snap_")
	clip := strings.HasPrefix(name, "clip_")
	if image && snapshot && strings.HasPrefix(key, "images/events/") {
		return "event", ""
	}
	if image && snapshot && (strings.HasPrefix(key, "images/snapshots/") || strings.HasPrefix(key, "snapshots/")) {
		return "snapshot", ""
	}
	if clip && ((image && strings.HasPrefix(key, "images/clip-previews/")) || (ext == ".mp4" && (strings.HasPrefix(key, "videos/clips/") || strings.HasPrefix(key, "clips/")))) {
		return "clip", ""
	}
	return "unknown", "unknown_object"
}
