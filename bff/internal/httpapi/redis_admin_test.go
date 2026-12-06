package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/miniredis"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
	"github.com/go-chi/chi/v5"
	"github.com/redis/go-redis/v9"
)

type redisAdminFixture struct {
	admin  *redisAdmin
	router http.Handler
	client *redis.Client
	store  *store.Store
	cookie *http.Cookie
}

func newRedisAdminFixture(t *testing.T) *redisAdminFixture {
	t.Helper()
	mini, err := miniredis.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	s, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	manager := auth.New("test-redis-session", "test-redis-live", "admin", "test-password", false)
	h := &Handler{cfg: config.Config{EmbeddedRedis: true}, st: s, rdb: client, auth: manager}
	a := &redisAdmin{h: h, previews: make(map[string]redisAdminPreview)}
	router := chi.NewRouter()
	router.Use(h.requireAuth)
	a.registerRoutes(router)
	response := httptest.NewRecorder()
	manager.IssueSessionCookie(response, "admin")
	t.Cleanup(func() { client.Close(); mini.Close(); s.Close() })
	return &redisAdminFixture{a, router, client, s, response.Result().Cookies()[0]}
}

func (f *redisAdminFixture) request(t *testing.T, method, path string, body any, authenticated bool) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	if authenticated {
		r.AddCookie(f.cookie)
	}
	response := httptest.NewRecorder()
	f.router.ServeHTTP(response, r)
	return response
}

func redisAdminJSON(t *testing.T, response *httptest.ResponseRecorder, code int) map[string]any {
	t.Helper()
	if response.Code != code {
		t.Fatalf("HTTP %d want %d: %s", response.Code, code, response.Body.String())
	}
	if code != http.StatusUnauthorized && response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("Redis management response can be cached")
	}
	var result map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestRedisAdminProtectsStateAndAtomicallySkipsChangedCaches(t *testing.T) {
	f := newRedisAdminFixture(t)
	ctx := context.Background()
	values := map[string]string{
		"rules:cooldown:fall:cam1:60": "synthetic-event", "last_seen:PERSON:cam1": "1000", "recent_fall:cam1": "1",
		"stream:lease:cam1": "synthetic-secret-value", "stream:session:cam1": "synthetic-secret-value",
		"stream:analysis:off:cam1": "1", "lock:lease_patrol": "1", "external:key": "private external data",
		"rules:cooldown:unknown:cam1:60": "unrecognized rule", "rules:cooldown:fall:external:60": "other application",
	}
	for key, value := range values {
		if err := f.client.Set(ctx, key, value, 10*time.Minute).Err(); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.client.ZAdd(ctx, "rules:window:fire:cam1", redis.Z{Score: 1, Member: "event-1"}).Err(); err != nil {
		t.Fatal(err)
	}
	if err := f.client.XGroupCreateMkStream(ctx, "detection.events", "bff", "0").Err(); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"pending", "undelivered"} {
		if err := f.client.XAdd(ctx, &redis.XAddArgs{Stream: "detection.events", Values: map[string]any{"data": value}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	read := func(id string) []redis.XStream {
		t.Helper()
		messages, err := f.client.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "bff", Consumer: "reader", Streams: []string{"detection.events", id}, Count: 1, Block: -1}).Result()
		if err != nil {
			t.Fatal(err)
		}
		return messages
	}
	read(">")
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/redis"}, {http.MethodGet, "/redis/keys"}, {http.MethodGet, "/redis/key?key=stream:session:cam1"},
		{http.MethodPost, "/redis/cleanup/preview"}, {http.MethodPost, "/redis/cleanup"},
	} {
		redisAdminJSON(t, f.request(t, route.method, route.path, nil, false), http.StatusUnauthorized)
	}
	overview := redisAdminJSON(t, f.request(t, http.MethodGet, "/redis", nil, true), http.StatusOK)
	if overview["available"] != true || overview["mode"] != "embedded" || overview["total_keys"] != float64(12) {
		t.Fatalf("overview: %+v", overview)
	}
	seen := map[string]map[string]any{}
	cursor := "0"
	for pages := 0; pages < 20; pages++ {
		page := redisAdminJSON(t, f.request(t, http.MethodGet, "/redis/keys?limit=2&cursor="+url.QueryEscape(cursor), nil, true), http.StatusOK)
		items := page["items"].([]any)
		if len(items) > 2 {
			t.Fatal("page exceeds requested limit")
		}
		for _, raw := range items {
			item := raw.(map[string]any)
			seen[item["key"].(string)] = item
		}
		cursor = page["next_cursor"].(string)
		if cursor == "0" {
			break
		}
	}
	if _, ok := seen["external:key"]; ok {
		t.Fatal("external namespace was exposed")
	}
	if len(seen) != 11 || seen["stream:session:cam1"]["protected"] != true || seen["rules:window:fire:cam1"]["protected"] != false || seen["rules:cooldown:fall:external:60"]["protected"] != true {
		t.Fatalf("incorrect namespace/protection/page traversal: %+v", seen)
	}
	detailResponse := f.request(t, http.MethodGet, "/redis/key?key=stream:session:cam1", nil, true)
	detail := redisAdminJSON(t, detailResponse, http.StatusOK)
	if detail["redacted"] != true || detail["value_preview"] != "[redacted]" || strings.Contains(detailResponse.Body.String(), "synthetic-secret-value") {
		t.Fatal("key detail exposed a value")
	}
	preview := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache"}, true), http.StatusOK)
	if preview["count"] != float64(4) || preview["truncated"] != false {
		t.Fatalf("preview: %+v", preview)
	}
	if err := f.client.Set(ctx, "last_seen:PERSON:cam1", "new-value", time.Hour).Err(); err != nil {
		t.Fatal(err)
	}
	// Same value, renewed expiration: also must be skipped.
	if err := f.client.Set(ctx, "recent_fall:cam1", "1", time.Hour).Err(); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"preview_token": preview["preview_token"], "confirm": false}
	redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup", body, true), http.StatusBadRequest)
	body["confirm"] = true
	result := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup", body, true), http.StatusOK)
	if result["deleted"] != float64(2) || result["skipped"] != float64(2) || result["error_count"] != float64(0) {
		t.Fatalf("cleanup result: %+v", result)
	}
	redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup", body, true), http.StatusBadRequest)
	for key := range values {
		if key == "rules:cooldown:fall:cam1:60" {
			continue
		}
		if n, err := f.client.Exists(ctx, key).Result(); err != nil || n != 1 {
			t.Fatalf("protected or changed key %s deleted: n=%d err=%v", key, n, err)
		}
	}
	if n, err := f.client.Exists(ctx, "rules:window:fire:cam1", "rules:cooldown:fall:cam1:60").Result(); err != nil || n != 0 {
		t.Fatalf("previewed caches remain: n=%d err=%v", n, err)
	}
	if n, err := f.client.XLen(ctx, "detection.events").Result(); err != nil || n != 2 {
		t.Fatalf("event stream was trimmed: n=%d err=%v", n, err)
	}
	if len(read("0")[0].Messages) != 1 || len(read(">")[0].Messages) != 1 {
		t.Fatal("pending or undelivered event was lost")
	}
}

func TestRedisAdminBoundedPreviewLiteralPrefixAndValidation(t *testing.T) {
	f := newRedisAdminFixture(t)
	ctx := context.Background()
	for i := 1; i <= 205; i++ {
		if err := f.client.Set(ctx, "rules:cooldown:fall:cam1:"+strconv.Itoa(i), "event", 0).Err(); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"/redis/keys?limit=0", "/redis/keys?limit=101", "/redis/keys?cursor=bad:1", "/redis/keys?cursor=0:100001", "/redis/keys?prefix=%0A&limit=1"} {
		redisAdminJSON(t, f.request(t, http.MethodGet, path, nil, true), http.StatusBadRequest)
	}
	page := redisAdminJSON(t, f.request(t, http.MethodGet, "/redis/keys?prefix=*", nil, true), http.StatusOK)
	if len(page["items"].([]any)) != 0 {
		t.Fatal("prefix wildcard was interpreted as an unrestricted glob")
	}
	for _, body := range []any{map[string]any{"scope": "all"}, map[string]any{"scope": "cache", "keys": []string{"external:key"}}, map[string]any{"scope": "stream"}} {
		redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", body, true), http.StatusBadRequest)
	}
	preview := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache"}, true), http.StatusOK)
	if preview["count"] != float64(200) || len(preview["keys"].([]any)) != 200 || preview["truncated"] != true {
		t.Fatalf("unbounded/incorrect preview: %+v", preview)
	}
	result := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup", map[string]any{"preview_token": preview["preview_token"], "confirm": true}, true), http.StatusOK)
	if result["deleted"] != float64(200) {
		t.Fatalf("bounded batch failed: %+v", result)
	}
	if n := f.client.DBSize(ctx).Val(); n != 5 {
		t.Fatalf("cleanup exceeded displayed preview: remaining=%d", n)
	}
	// Continue after actually deleting the first batch: a shifting numeric
	// array index must not hide the five surviving keys after the SCAN boundary.
	second := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache", "cursor": preview["next_cursor"]}, true), http.StatusOK)
	if second["count"] != float64(5) || second["next_cursor"] != "0" {
		t.Fatalf("continuation skipped surviving keys: %+v", second)
	}
	redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup", map[string]any{"preview_token": second["preview_token"], "confirm": true}, true), http.StatusOK)
	if n := f.client.DBSize(ctx).Val(); n != 0 {
		t.Fatalf("continuation did not clear all displayed keys: %d", n)
	}
}

func TestRedisAdminExpiresPreviewAndPreservesOversizedOrRemovedStreamCaches(t *testing.T) {
	f := newRedisAdminFixture(t)
	ctx := context.Background()
	f.client.Set(ctx, "last_seen:PERSON:cam1", "1000", 0)
	f.client.Set(ctx, "recent_fall:cam1", strings.Repeat("x", 16385), 0)
	preview := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache"}, true), http.StatusOK)
	if preview["count"] != float64(1) || preview["truncated"] != true {
		t.Fatalf("oversized cache included: %+v", preview)
	}
	token := preview["preview_token"].(string)
	f.admin.mu.Lock()
	stored := f.admin.previews[token]
	stored.expiresAt = time.Now().Add(-time.Second)
	f.admin.previews[token] = stored
	f.admin.mu.Unlock()
	redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup", map[string]any{"preview_token": token, "confirm": true}, true), http.StatusBadRequest)
	preview = redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache"}, true), http.StatusOK)
	if err := f.store.DeleteStream(ctx, "cam1"); err != nil {
		t.Fatal(err)
	}
	result := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup", map[string]any{"preview_token": preview["preview_token"], "confirm": true}, true), http.StatusOK)
	if result["deleted"] != float64(0) || result["skipped"] != float64(1) {
		t.Fatalf("removed-stream cache deleted: %+v", result)
	}
	if n := f.client.Exists(ctx, "last_seen:PERSON:cam1", "recent_fall:cam1").Val(); n != 2 {
		t.Fatal("protected cache was deleted")
	}
}

func TestRedisAdminMissingClientAndUnknownKeyFailClosed(t *testing.T) {
	f := newRedisAdminFixture(t)
	redisAdminJSON(t, f.request(t, http.MethodGet, "/redis/key?key=external:key", nil, true), http.StatusNotFound)
	redisAdminJSON(t, f.request(t, http.MethodGet, "/redis/key?key=recent_fall:cam1", nil, true), http.StatusNotFound)
	f.admin.h.rdb = nil
	redisAdminJSON(t, f.request(t, http.MethodGet, "/redis", nil, true), http.StatusServiceUnavailable)
}

func TestRedisAdminSkipsMillisecondRenewalAndTypeChange(t *testing.T) {
	f := newRedisAdminFixture(t)
	ctx := context.Background()
	for _, key := range []string{"recent_fall:cam1", "last_seen:PERSON:cam1"} {
		if err := f.client.Set(ctx, key, "1", 10*time.Minute).Err(); err != nil {
			t.Fatal(err)
		}
	}
	preview := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache"}, true), http.StatusOK)
	expiry, err := f.client.Do(ctx, "PEXPIRETIME", "recent_fall:cam1").Int64()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.PExpireAt(ctx, "recent_fall:cam1", time.UnixMilli(expiry+1)).Err(); err != nil {
		t.Fatal(err)
	}
	if got := f.client.Do(ctx, "PEXPIRETIME", "recent_fall:cam1").Val(); got != expiry+1 {
		t.Fatalf("millisecond expiry not preserved: %v", got)
	}
	if err := f.client.Del(ctx, "last_seen:PERSON:cam1").Err(); err != nil {
		t.Fatal(err)
	}
	if err := f.client.ZAdd(ctx, "last_seen:PERSON:cam1", redis.Z{Score: 1, Member: "1"}).Err(); err != nil {
		t.Fatal(err)
	}
	result := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup", map[string]any{"preview_token": preview["preview_token"], "confirm": true}, true), http.StatusOK)
	if result["deleted"] != float64(0) || result["skipped"] != float64(2) {
		t.Fatalf("changed caches were removed: %+v", result)
	}
	if n := f.client.Exists(ctx, "recent_fall:cam1", "last_seen:PERSON:cam1").Val(); n != 2 {
		t.Fatal("renewed/replaced key was deleted")
	}
}

func TestRedisAdminPreviewContinuesAfterEntireProtectedScanBudget(t *testing.T) {
	f := newRedisAdminFixture(t)
	ctx := context.Background()
	pipe := f.client.Pipeline()
	for i := 0; i < 2050; i++ {
		pipe.Set(ctx, "lock:protected-"+strconv.Itoa(i), "1", 0)
	}
	pipe.Set(ctx, "recent_fall:cam1", "1", 0)
	if _, err := pipe.Exec(ctx); err != nil {
		t.Fatal(err)
	}
	first := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache"}, true), http.StatusOK)
	if first["count"] != float64(0) || first["next_cursor"] == "0" || first["truncated"] != true {
		t.Fatalf("protected scan budget did not yield a continuation: %+v", first)
	}
	second := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache", "cursor": first["next_cursor"]}, true), http.StatusOK)
	if second["count"] != float64(1) || second["next_cursor"] != "0" {
		t.Fatalf("cache beyond protected pages was unreachable: %+v", second)
	}
	result := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup", map[string]any{"preview_token": second["preview_token"], "confirm": true}, true), http.StatusOK)
	if result["deleted"] != float64(1) || f.client.DBSize(ctx).Val() != 2050 {
		t.Fatalf("protected state changed: %+v", result)
	}
}

func TestRedisAdminPreviewPassesOversizedCachesAndResumesMemoryLimitedPage(t *testing.T) {
	t.Run("oversized first 200 caches", func(t *testing.T) {
		f := newRedisAdminFixture(t)
		ctx := context.Background()
		pipe := f.client.Pipeline()
		for i := 1000; i < 1200; i++ {
			pipe.Set(ctx, "rules:cooldown:fall:cam1:"+strconv.Itoa(i), strings.Repeat("x", 16385), 0)
		}
		pipe.Set(ctx, "rules:cooldown:fall:cam1:1200", "event", 0)
		if _, err := pipe.Exec(ctx); err != nil {
			t.Fatal(err)
		}
		preview := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache"}, true), http.StatusOK)
		if preview["count"] != float64(1) || preview["truncated"] != true {
			t.Fatalf("first 200 oversized caches hid a valid later cache: %+v", preview)
		}
		result := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup", map[string]any{"preview_token": preview["preview_token"], "confirm": true}, true), http.StatusOK)
		if result["deleted"] != float64(1) || f.client.DBSize(ctx).Val() != 200 {
			t.Fatalf("oversized caches were not preserved: %+v", result)
		}
	})
	t.Run("delete batch then resume pending raw page", func(t *testing.T) {
		f := newRedisAdminFixture(t)
		ctx := context.Background()
		pipe := f.client.Pipeline()
		for i := 1000; i < 1080; i++ {
			pipe.Set(ctx, "rules:cooldown:fall:cam1:"+strconv.Itoa(i), strings.Repeat("x", 16384), 0)
		}
		if _, err := pipe.Exec(ctx); err != nil {
			t.Fatal(err)
		}
		cursor := "0"
		seen := map[string]bool{}
		batches := 0
		for ; batches < 10; batches++ {
			preview := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache", "cursor": cursor}, true), http.StatusOK)
			for _, raw := range preview["keys"].([]any) {
				key := raw.(map[string]any)["key"].(string)
				if seen[key] {
					t.Fatalf("cache was repeated after deleting the previous batch: %s", key)
				}
				seen[key] = true
			}
			result := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup", map[string]any{"preview_token": preview["preview_token"], "confirm": true}, true), http.StatusOK)
			if result["deleted"] != preview["count"] || result["skipped"] != float64(0) {
				t.Fatalf("batch mismatch: %+v", result)
			}
			cursor = preview["next_cursor"].(string)
			if cursor == "0" {
				break
			}
		}
		if batches == 0 || batches >= 10 || len(seen) != 80 || f.client.DBSize(ctx).Val() != 0 {
			t.Fatalf("memory-limited continuation lost caches: batches=%d seen=%d remaining=%d", batches+1, len(seen), f.client.DBSize(ctx).Val())
		}
	})
}

func TestRedisAdminContinuationBindsOwnerPrefixExpiryAndCleanupRemainsSingleUse(t *testing.T) {
	f := newRedisAdminFixture(t)
	ctx := context.Background()
	pipe := f.client.Pipeline()
	for i := 1000; i < 1080; i++ {
		pipe.Set(ctx, "rules:cooldown:fall:cam1:"+strconv.Itoa(i), strings.Repeat("x", 16384), 0)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		t.Fatal(err)
	}
	preview := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache"}, true), http.StatusOK)
	cursor := preview["next_cursor"].(string)
	if cursor == "0" {
		t.Fatal("fixture did not cross memory budget")
	}
	redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache", "prefix": "recent_", "cursor": cursor}, true), http.StatusConflict)
	adminCookie := f.cookie
	other := httptest.NewRecorder()
	f.admin.h.auth.IssueSessionCookie(other, "other-user")
	f.cookie = other.Result().Cookies()[0]
	redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache", "cursor": cursor}, true), http.StatusConflict)
	confirmation := map[string]any{"preview_token": preview["preview_token"], "confirm": true}
	redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup", confirmation, true), http.StatusBadRequest)
	f.cookie = adminCookie
	f.admin.mu.Lock()
	state := f.admin.continuations[cursor]
	state.expiresAt = time.Now().Add(-time.Second)
	f.admin.continuations[cursor] = state
	f.admin.mu.Unlock()
	redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache", "cursor": cursor}, true), http.StatusConflict)
	result := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup", confirmation, true), http.StatusOK)
	if result["deleted"] != preview["count"] {
		t.Fatalf("another owner consumed the confirmation: %+v", result)
	}
	redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup", confirmation, true), http.StatusBadRequest)
}

type redisAdminCommandRecorder struct {
	mu    sync.Mutex
	names []string
}

func (h *redisAdminCommandRecorder) DialHook(next redis.DialHook) redis.DialHook {
	return next
}

func (h *redisAdminCommandRecorder) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		h.mu.Lock()
		h.names = append(h.names, strings.ToLower(cmd.Name()))
		h.mu.Unlock()
		return next(ctx, cmd)
	}
}

func (h *redisAdminCommandRecorder) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func TestRedisAdminOverviewAvoidsPerKeyRoundTrips(t *testing.T) {
	f := newRedisAdminFixture(t)
	if err := f.client.Set(context.Background(), "recent_fall:cam1", "1", 0).Err(); err != nil {
		t.Fatal(err)
	}
	recorder := &redisAdminCommandRecorder{}
	f.client.AddHook(recorder)
	overview := redisAdminJSON(t, f.request(t, http.MethodGet, "/redis", nil, true), http.StatusOK)
	if overview["scan_complete"] != true || len(overview["categories"].([]any)) != 1 {
		t.Fatalf("overview categories: %+v", overview)
	}
	runtime, ok := overview["runtime"].(map[string]any)
	if !ok || runtime["redis_version"] != "7.0.0-embedded" || runtime["ping_ms"] == nil || runtime["used_memory"] != nil {
		t.Fatalf("embedded runtime must expose only available fields: %+v", runtime)
	}
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	seenScan := false
	for _, name := range recorder.names {
		if name == "scan" {
			seenScan = true
		}
		switch name {
		case "type", "pttl", "strlen", "zcard", "xlen", "get", "eval":
			t.Fatalf("overview made an avoidable per-key round trip: %s", name)
		}
	}
	if !seenScan {
		t.Fatal("overview did not inspect key namespaces")
	}
}

func TestRedisRuntimeFieldsAllowlist(t *testing.T) {
	got := redisRuntimeFields("# Server\r\nredis_version:7.2.1\r\nconfig_file:/private/redis.conf\r\nmaster_host:private-host\r\nused_memory:1048576\r\nmaxmemory:0\r\nkeyspace_misses:-1\r\nmaxmemory_policy:allkeys-lru\r\n")
	if len(got) != 4 || got["redis_version"] != "7.2.1" || got["used_memory"] != uint64(1048576) || got["maxmemory_policy"] != "allkeys-lru" || got["maxmemory"] != uint64(0) {
		t.Fatalf("unexpected runtime fields: %+v", got)
	}
}

func TestRedisAdminPreviewYieldsBeforeDeadlineAndCanContinue(t *testing.T) {
	f := newRedisAdminFixture(t)
	if err := f.client.Set(context.Background(), "recent_fall:cam1", "1", 0).Err(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	r := httptest.NewRequest(http.MethodPost, "/redis/cleanup/preview", bytes.NewBufferString(`{"scope":"cache"}`)).WithContext(ctx)
	r.AddCookie(f.cookie)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	preview := redisAdminJSON(t, w, http.StatusOK)
	if preview["count"] != float64(0) || preview["next_cursor"] == "0" || preview["truncated"] != true {
		t.Fatalf("deadline reserve did not yield a resumable batch: %+v", preview)
	}
	continued := redisAdminJSON(t, f.request(t, http.MethodPost, "/redis/cleanup/preview", map[string]any{"scope": "cache", "cursor": preview["next_cursor"]}, true), http.StatusOK)
	if continued["count"] != float64(1) || continued["next_cursor"] != "0" {
		t.Fatalf("deadline-limited batch lost the cache: %+v", continued)
	}
}
