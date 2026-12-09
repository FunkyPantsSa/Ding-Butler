package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrDatabaseTable = errors.New("unknown database table")
var ErrCleanupRequest = errors.New("invalid cleanup request")
var ErrRetentionPolicy = errors.New("invalid retention policy")

// databaseTables is intentionally explicit: a database browser must never turn
// a URL parameter into an arbitrary SQL identifier or expose connection secrets.
type databaseTable struct {
	name, label, description, timeColumn, order string
	columns                                     []string
}

var databaseTables = []databaseTable{
	{"alert_rules", "告警规则", "内置与自定义规则的当前修订；完整定义通过规则管理接口读取。配置受到清理保护。", "updated_at", "updated_at DESC, id ASC", []string{"id", "name", "enabled", "schema_version", "revision", "builtin_key", "created_at", "updated_at", "deleted_at"}},
	{"alert_rule_revisions", "规则修订", "保留规则变更审计与历史版本；定义内容通过规则接口管理，历史受到清理保护。", "changed_at", "changed_at DESC, rule_id ASC, revision DESC", []string{"rule_id", "revision", "changed_at", "change_source"}},
	{"rule_analysis_frames", "完整分析采样帧", "供新版告警规则试运行读取，最多保留 24 小时。目标与检测详情已隐藏。", "wall_time_ms", "wall_time_ms DESC, frame_id DESC", []string{"stream_id", "session_id", "frame_id", "wall_time_ms"}},
	{"rule_visits", "停留记录", "新版规则的观察访问。已结束访问可随手动事件清理删除。", "start_ms", "start_ms DESC, id DESC", []string{"id", "rule_id", "revision", "stream_id", "zone_id", "start_ms", "last_ms", "end_ms", "end_reason"}},
	{"rule_runtime_state", "规则临时状态", "区域访问、确认、窗口与冷却的临时进度；过期状态由后台清理。内容隐藏。", "expires_at", "expires_at ASC, state_key ASC", []string{"expires_at"}},
	{"rule_matches", "待物化告警", "与状态变化在同一事务保存的确认结果；待处理结果受到清理保护，完成记录保留七天。", "created_at", "created_at DESC, id ASC", []string{"id", "rule_id", "stream_id", "detection_event_id", "occurred_at", "created_at", "completed_at"}},
	{"rule_match_failures", "告警交付故障", "正在退避重试或已隔离的告警。原始告警内容已隐藏。", "updated_at", "updated_at DESC, match_id ASC", []string{"match_id", "attempts", "reason", "updated_at", "next_attempt_at", "failed_at"}},
	{"detection_events", "原始检测", "每个检测结果均会写入，用于检测框和历史回放；高频采样会持续增加记录。原始 payload 已隐藏。", "wall_time_ms", "wall_time_ms DESC, event_id DESC", []string{"event_id", "session_id", "stream_id", "type", "confidence", "bbox_json", "track_id", "pts", "wall_time_ms", "calibration_version", "model_version", "created_at"}},
	{"business_events", "业务告警", "由检测结果触发的告警与处理状态；自动清理保留这些记录。", "occurred_at", "occurred_at DESC, id DESC", []string{"id", "stream_id", "event_type", "severity", "status", "occurred_at", "created_at"}},
	{"notification_outbox", "通知队列", "通知投递状态、重试次数；通知正文和错误内容已隐藏。", "created_at", "created_at DESC, id DESC", []string{"id", "business_event_id", "channel", "status", "attempts", "next_attempt_at", "created_at"}},
	{"media_refs", "媒体引用", "快照、回放、标定底图的索引；图片和视频文件存放在本地或对象存储。路径已隐藏。", "created_at", "created_at DESC, ref_id DESC", []string{"ref_id", "business_event_id", "stream_id", "kind", "start_pts", "end_pts", "start_wall_ms", "end_wall_ms", "expires_at", "created_at"}},
	{"segments", "录像分段", "环形录像索引，由媒体服务按录像保留时间管理；文件路径已隐藏。", "start_wall_ms", "start_wall_ms DESC, segment_id DESC", []string{"segment_id", "stream_id", "start_pts", "end_pts", "start_wall_ms", "end_wall_ms", "codec", "created_at"}},
	{"event_clip_jobs", "事件剪辑任务", "事件片段生成与重试任务；待处理任务受到清理保护。错误内容已隐藏。", "occurred_at", "occurred_at DESC, business_event_id DESC", []string{"business_event_id", "stream_id", "occurred_at", "status", "attempts", "next_attempt_at"}},
	{"false_positive_feedback", "误报反馈", "用于规则调整的误报反馈；历史清理会随已删除告警清除关联反馈。", "created_at", "created_at DESC, id DESC", []string{"id", "stream_id", "event_type", "cell", "business_event_id", "created_at"}},
	{"streams", "摄像头配置", "摄像头与工作模式；设备标识和 RTSP 连接地址已隐藏。配置受到清理保护。", "created_at", "created_at DESC, id DESC", []string{"id", "name", "mode", "enabled", "created_at", "updated_at"}},
	{"calibrations", "区域标定", "每次保存产生一个新版本；所有标定版本及底图引用受到清理保护。", "created_at", "created_at DESC, id DESC", []string{"id", "stream_id", "version", "preset_id", "resolution_w", "resolution_h", "created_at"}},
	{"stream_presets", "云台预设", "摄像头云台预设配置，受到清理保护。", "created_at", "created_at DESC, id DESC", []string{"id", "stream_id", "preset_id", "name", "created_at"}},
	{"settings", "系统设置", "仅展示设置名称和更新时间；通知地址、认证信息等设置值已隐藏。", "updated_at", "updated_at DESC, key ASC", []string{"key", "updated_at"}},
	{"model_versions", "模型版本", "模型版本登记；模型文件路径已隐藏。配置受到清理保护。", "created_at", "created_at DESC, id DESC", []string{"id", "name", "version", "loaded_by", "created_at"}},
}

type DatabaseTableInfo struct {
	Name        string                `json:"name"`
	Label       string                `json:"label"`
	Description string                `json:"description"`
	RowCount    int64                 `json:"row_count"`
	OldestAt    *int64                `json:"oldest_at"`
	NewestAt    *int64                `json:"newest_at"`
	Storage     *DatabaseTableStorage `json:"storage,omitempty"`
}

type DatabaseOverview struct {
	Driver     string                 `json:"driver"`
	SizeBytes  int64                  `json:"size_bytes"`
	SizeKind   string                 `json:"size_kind"`
	Tables     []DatabaseTableInfo    `json:"tables"`
	RetainDays int                    `json:"retain_days"`
	Notes      []string               `json:"notes"`
	Postgres   *PostgresDatabaseStats `json:"postgres,omitempty"`
	SQLite     *SQLiteDatabaseStats   `json:"sqlite,omitempty"`
}

func (s *Store) RetentionDays(ctx context.Context) int {
	var cfg struct {
		RetainDays int `json:"retain_days"`
	}
	raw, err := s.GetSetting(ctx, "notifications")
	if err == nil && json.Unmarshal([]byte(raw), &cfg) == nil && cfg.RetainDays >= 1 && cfg.RetainDays <= 3650 {
		return cfg.RetainDays
	}
	return 7
}

// RetentionDaysStrict is the automatic deletion policy. Only an absent setting
// uses the default; an unreadable or invalid policy must never shorten retention.
func (s *Store) RetentionDaysStrict(ctx context.Context) (int, error) {
	raw, err := s.GetSetting(ctx, "notifications")
	if errors.Is(err, sql.ErrNoRows) {
		return 7, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read retention policy: %w", err)
	}
	var cfg struct {
		RetainDays int `json:"retain_days"`
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil || cfg.RetainDays < 1 || cfg.RetainDays > 3650 {
		// Do not include the JSON or decoder error: notification settings may
		// also contain webhook credentials and other private values.
		return 0, ErrRetentionPolicy
	}
	return cfg.RetainDays, nil
}

func (s *Store) DatabaseOverview(ctx context.Context) (*DatabaseOverview, error) {
	result := &DatabaseOverview{
		Driver: s.Driver(), RetainDays: s.RetentionDays(ctx), Tables: []DatabaseTableInfo{},
		Notes: []string{
			"原始检测逐条保存，抓拍和回放会生成媒体引用，通知和标定也会保留历史记录。",
			"自动清理每小时运行：清除超过保留天数的原始检测、已发送通知，以及不再被标定或录像使用的已过期临时媒体引用。",
			"历史清理保留未处理告警、待通知、通知失败或待剪辑的告警；摄像头、设置、标定、预设与模型配置始终保留。",
			"清理只删除数据库记录，不删除本地或对象存储中的图片、视频；环形录像由媒体服务独立管理。",
			"数据库大小包含已分配空间，删除记录后可能不会立即缩小；未设置过期时间的媒体引用会保留。连接地址、路径、设置值与原始通知内容不会在浏览器中显示。",
		},
	}
	if s.Driver() == "postgres" {
		result.SizeKind = "database"
		if err := s.db.QueryRowContext(ctx, `SELECT pg_database_size(current_database())`).Scan(&result.SizeBytes); err != nil {
			return nil, err
		}
	} else {
		result.SizeKind = "sqlite_allocated_pages"
		var pages, pageSize int64
		if err := s.db.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&pages); err != nil {
			return nil, err
		}
		if err := s.db.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&pageSize); err != nil {
			return nil, err
		}
		result.SizeBytes = pages * pageSize
		var freelist int64
		if err := s.db.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&freelist); err == nil {
			result.SQLite = &SQLiteDatabaseStats{PageSize: pageSize, PageCount: pages, FreeBytes: freelist * pageSize}
		}
	}
	for _, table := range databaseTables {
		info := DatabaseTableInfo{Name: table.name, Label: table.label, Description: table.description}
		var oldest, newest sql.NullInt64
		query := fmt.Sprintf("SELECT COUNT(*), MIN(%s), MAX(%s) FROM %s", table.timeColumn, table.timeColumn, table.name)
		if err := s.db.QueryRowContext(ctx, query).Scan(&info.RowCount, &oldest, &newest); err != nil {
			return nil, err
		}
		if oldest.Valid {
			info.OldestAt = &oldest.Int64
		}
		if newest.Valid {
			info.NewestAt = &newest.Int64
		}
		result.Tables = append(result.Tables, info)
	}
	if s.Driver() == "postgres" {
		s.addPostgresDatabaseStats(ctx, result)
	}
	return result, nil
}

type DatabaseRows struct {
	Table    string           `json:"table"`
	Columns  []string         `json:"columns"`
	Rows     []map[string]any `json:"rows"`
	Total    int64            `json:"total"`
	Page     int              `json:"page"`
	PageSize int              `json:"page_size"`
}

func (s *Store) BrowseDatabase(ctx context.Context, name string, page, pageSize int) (*DatabaseRows, error) {
	var selected *databaseTable
	for i := range databaseTables {
		if databaseTables[i].name == name {
			selected = &databaseTables[i]
			break
		}
	}
	if selected == nil {
		return nil, ErrDatabaseTable
	}
	if page < 1 || page > 1000000 || pageSize < 1 || pageSize > 100 {
		return nil, fmt.Errorf("%w: page must be 1..1000000 and page_size 1..100", ErrCleanupRequest)
	}
	result := &DatabaseRows{Table: name, Columns: selected.columns, Rows: []map[string]any{}, Page: page, PageSize: pageSize}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+selected.name).Scan(&result.Total); err != nil {
		return nil, err
	}
	query := "SELECT " + strings.Join(selected.columns, ", ") + " FROM " + selected.name + " ORDER BY " + selected.order + " LIMIT ? OFFSET ?"
	rows, err := s.db.QueryContext(ctx, query, pageSize, int64(page-1)*int64(pageSize))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		values := make([]any, len(selected.columns))
		dest := make([]any, len(values))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(values))
		for i, value := range values {
			if data, ok := value.([]byte); ok {
				value = string(data)
			}
			row[selected.columns[i]] = value
		}
		result.Rows = append(result.Rows, row)
	}
	return result, rows.Err()
}

type CleanupRequest struct {
	Scope       string `json:"scope"`
	RetainHours int    `json:"retain_hours"`
	BeforeMS    int64  `json:"before_ms,omitempty"`
	Confirm     bool   `json:"confirm,omitempty"`
}

type CleanupPreview struct {
	Scope       string           `json:"scope"`
	RetainHours int              `json:"retain_hours"`
	BeforeMS    int64            `json:"before_ms"`
	Counts      map[string]int64 `json:"counts"`
}

type cleanupOperation struct {
	table, where string
	args         []any
}

// A snapshot may have been promoted to a calibration base map while retaining
// its original kind/path. Legacy calibrations also stored a URL or direct path.
// Keep these references (and any owning alert) so later object GC cannot break
// saved calibration images. Aliases are internal constants, never user input.
func protectedMediaReference(alias string) string {
	return fmt.Sprintf(`(%[1]s.kind = 'calibration'
		OR EXISTS (SELECT 1 FROM calibrations c WHERE c.snapshot_ref = %[1]s.ref_id
			OR c.snapshot_ref = '/api/media/' || %[1]s.ref_id
			OR (COALESCE(%[1]s.path, '') <> '' AND c.snapshot_ref = %[1]s.path))
		OR EXISTS (SELECT 1 FROM segments g WHERE g.path = %[1]s.path)
		OR EXISTS (SELECT 1 FROM media_archive_jobs j WHERE j.path = %[1]s.path))`, alias)
}

func expiredTemporaryMediaReferences() string {
	return `created_at < ? AND COALESCE(business_event_id, '') = ''
		AND (expires_at > 0 AND expires_at < ?)
		AND NOT ` + protectedMediaReference("media_refs")
}

func validateCleanupRequest(request CleanupRequest) error {
	if request.Scope != "detections" && request.Scope != "history" {
		return fmt.Errorf("%w: scope must be detections or history", ErrCleanupRequest)
	}
	if request.RetainHours < 1 || request.RetainHours > 3650*24 {
		return fmt.Errorf("%w: retain_hours must be 1..87600", ErrCleanupRequest)
	}
	return nil
}

// The same predicates drive preview and execution. Dependencies are removed
// before their parent alert; only terminal alerts without pending work qualify.
func cleanupOperations(scope string, beforeMS, nowMS int64) []cleanupOperation {
	ops := []cleanupOperation{
		{"detection_events", "wall_time_ms < ?", []any{beforeMS}},
		{"rule_analysis_frames", "wall_time_ms < ?", []any{beforeMS}},
	}
	if scope == "detections" {
		return ops
	}
	targetEvents := `SELECT b.id FROM business_events b
		WHERE b.occurred_at < ? AND b.status IN ('acked', 'confirmed', 'false_positive')
		AND NOT EXISTS (SELECT 1 FROM notification_outbox n WHERE n.business_event_id = b.id AND n.status IN ('pending', 'failed'))
		AND NOT EXISTS (SELECT 1 FROM event_clip_jobs j WHERE j.business_event_id = b.id AND j.status = 'pending')
		AND NOT EXISTS (SELECT 1 FROM media_refs m WHERE m.business_event_id = b.id AND ` + protectedMediaReference("m") + `)`
	oldTemporaryRefs := expiredTemporaryMediaReferences()
	return append(ops,
		cleanupOperation{"rule_visits", "end_reason<>'' AND end_ms < ?", []any{beforeMS}},
		cleanupOperation{"media_refs", "business_event_id IN (" + targetEvents + ") OR (" + oldTemporaryRefs + ")", []any{beforeMS, beforeMS, nowMS}},
		cleanupOperation{"false_positive_feedback", "business_event_id IN (" + targetEvents + ")", []any{beforeMS}},
		cleanupOperation{"event_clip_jobs", "business_event_id IN (" + targetEvents + ")", []any{beforeMS}},
		cleanupOperation{"notification_outbox", "business_event_id IN (" + targetEvents + ") OR (created_at < ? AND status = 'sent')", []any{beforeMS, beforeMS}},
		cleanupOperation{"business_events", "id IN (" + targetEvents + ")", []any{beforeMS}},
	)
}

func (s *Store) PreviewDatabaseCleanup(ctx context.Context, request CleanupRequest) (*CleanupPreview, error) {
	if err := validateCleanupRequest(request); err != nil {
		return nil, err
	}
	now := time.Now()
	result := &CleanupPreview{Scope: request.Scope, RetainHours: request.RetainHours,
		BeforeMS: now.Add(-time.Duration(request.RetainHours) * time.Hour).UnixMilli(), Counts: map[string]int64{}}
	for _, op := range cleanupOperations(request.Scope, result.BeforeMS, now.UnixMilli()) {
		var count int64
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+op.table+" WHERE "+op.where, op.args...).Scan(&count); err != nil {
			return nil, err
		}
		result.Counts[op.table] = count
	}
	return result, nil
}

func (s *Store) CleanupDatabase(ctx context.Context, request CleanupRequest) (map[string]int64, error) {
	if err := validateCleanupRequest(request); err != nil {
		return nil, err
	}
	now := time.Now()
	latestCutoff := now.Add(-time.Duration(request.RetainHours) * time.Hour).UnixMilli()
	if !request.Confirm || request.BeforeMS <= 0 || request.BeforeMS > latestCutoff || request.BeforeMS < latestCutoff-(15*time.Minute).Milliseconds() {
		return nil, fmt.Errorf("%w: confirm is required and before_ms must be from a preview made within the last 15 minutes", ErrCleanupRequest)
	}
	previewedAt := request.BeforeMS + (time.Duration(request.RetainHours) * time.Hour).Milliseconds()
	return s.runCleanupOperations(ctx, cleanupOperations(request.Scope, request.BeforeMS, previewedAt))
}

func (s *Store) runCleanupOperations(ctx context.Context, operations []cleanupOperation) (map[string]int64, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return deleteCleanupRows(ctx, tx, operations)
}

func deleteCleanupRows(ctx context.Context, tx *Transaction, operations []cleanupOperation) (map[string]int64, error) {
	deleted := make(map[string]int64, len(operations))
	for _, op := range operations {
		result, err := tx.ExecContext(ctx, "DELETE FROM "+op.table+" WHERE "+op.where, op.args...)
		if err != nil {
			return nil, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return nil, err
		}
		deleted[op.table] = count
	}
	return deleted, tx.Commit()
}

// PurgeRetentionData is the conservative automatic policy: alert history,
// feedback, calibration versions, and all configuration remain untouched.
func (s *Store) PurgeRetentionData(ctx context.Context, beforeMS int64) (map[string]int64, error) {
	if beforeMS <= 0 || beforeMS >= time.Now().UnixMilli() {
		return nil, fmt.Errorf("%w: cutoff must be in the past", ErrCleanupRequest)
	}
	tx, err := s.beginLegacyRetention(ctx)
	if err != nil || tx == nil {
		return nil, err
	}
	defer tx.Rollback()
	return deleteCleanupRows(ctx, tx, []cleanupOperation{
		{"detection_events", "wall_time_ms < ?", []any{beforeMS}},
		{"notification_outbox", "created_at < ? AND status = 'sent'", []any{beforeMS}},
		{"media_refs", expiredTemporaryMediaReferences(), []any{beforeMS, time.Now().UnixMilli()}},
	})
}

// The policy table belongs to media. A BFF-only installation can keep its
// existing policy. Once the table exists, read it while holding the same
// transaction lock media takes when saving an automatic retention policy.
func (s *Store) beginLegacyRetention(ctx context.Context) (*Transaction, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	lock := `UPDATE settings SET key=key WHERE 1=0`
	policyExists := `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='retention_cleanup_policy')`
	if s.Driver() == "postgres" {
		lock = `SELECT pg_advisory_xact_lock(196322552)`
		policyExists = `SELECT to_regclass('retention_cleanup_policy') IS NOT NULL`
	}
	if _, err := tx.ExecContext(ctx, lock); err != nil {
		tx.Rollback()
		return nil, err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, policyExists).Scan(&exists); err != nil {
		tx.Rollback()
		return nil, err
	}
	if exists {
		var enabled int
		if err := tx.QueryRowContext(ctx, `SELECT enabled FROM retention_cleanup_policy WHERE id=1`).Scan(&enabled); err != nil || enabled != 0 {
			tx.Rollback()
			return nil, err
		}
	}
	return tx, nil
}
