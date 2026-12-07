package recorder

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"
)

const segmentSchema = `CREATE TABLE IF NOT EXISTS segments (
	segment_id TEXT PRIMARY KEY,
	stream_id TEXT NOT NULL,
	path TEXT NOT NULL,
	start_pts INTEGER NOT NULL,
	end_pts INTEGER NOT NULL,
	start_wall_ms INTEGER NOT NULL,
	end_wall_ms INTEGER NOT NULL,
	codec TEXT DEFAULT 'h264',
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_seg_stream_time ON segments(stream_id, start_pts);
CREATE INDEX IF NOT EXISTS idx_seg_stream_wall_time ON segments(stream_id, start_wall_ms, end_wall_ms);
CREATE INDEX IF NOT EXISTS idx_seg_end_wall_time ON segments(end_wall_ms);
CREATE INDEX IF NOT EXISTS idx_seg_path ON segments(path);
CREATE TABLE IF NOT EXISTS segment_archives (
 segment_id TEXT PRIMARY KEY,
 storage_id TEXT NOT NULL,
 object_key TEXT NOT NULL,
 size_bytes INTEGER NOT NULL,
 etag TEXT NOT NULL DEFAULT '',
 version_id TEXT NOT NULL DEFAULT '',
 archived_at INTEGER NOT NULL,
 cache_evicted_at INTEGER NOT NULL DEFAULT 0,
 cache_checked_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_segment_archive_key ON segment_archives(object_key);
CREATE TABLE IF NOT EXISTS segment_archive_attempts (
 segment_id TEXT PRIMARY KEY,
 attempted_at INTEGER NOT NULL,
 last_error TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS segment_compaction_sources (
 source_id TEXT PRIMARY KEY,
 target_id TEXT NOT NULL,
 retired_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_segment_compaction_target ON segment_compaction_sources(target_id);
CREATE INDEX IF NOT EXISTS idx_segment_compaction_retired ON segment_compaction_sources(retired_at);
CREATE TABLE IF NOT EXISTS recording_cache_policy (
 id INTEGER PRIMARY KEY CHECK(id=1),
 retain_minutes INTEGER NOT NULL CHECK(retain_minutes BETWEEN 10 AND 525600)
);`

func openDatabase(opts DatabaseOptions) (*sql.DB, string, error) {
	driver := strings.ToLower(strings.TrimSpace(opts.Driver))
	switch driver {
	case "", "sqlite", "sqlite3":
		driver = "sqlite"
	case "postgres", "postgresql", "pgsql":
		driver = "postgres"
	default:
		return nil, "", fmt.Errorf("unsupported database driver")
	}
	dsn := opts.DatabaseURL
	if driver == "sqlite" {
		if opts.Path == "" {
			return nil, "", fmt.Errorf("SQLite database path is required")
		}
		if opts.Path != ":memory:" {
			if err := os.MkdirAll(filepath.Dir(opts.Path), 0o755); err != nil {
				return nil, "", err
			}
		}
		dsn = opts.Path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	} else if strings.TrimSpace(dsn) == "" {
		return nil, "", fmt.Errorf("PostgreSQL database URL is required")
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		if driver == "postgres" {
			err = fmt.Errorf("invalid PostgreSQL connection configuration")
		}
		return nil, "", err
	}
	if driver == "sqlite" && opts.Path == ":memory:" {
		db.SetMaxOpenConns(1)
	}
	if driver == "postgres" {
		db.SetMaxOpenConns(10)
		db.SetMaxIdleConns(5)
		db.SetConnMaxLifetime(30 * time.Minute)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err = db.PingContext(ctx); err != nil {
		_ = db.Close()
		if driver == "postgres" {
			err = fmt.Errorf("cannot connect to PostgreSQL; check database URL and server availability")
		}
		return nil, "", err
	}
	schema := segmentSchema + "\n" + recordingCleanupJobSchema + "\n" + retentionCleanupSchema + "\n" + retentionScheduleSchema + "\n" + mediaArchiveSchema + "\n" + recordingProcessingSchema + "\n" + patrolControlSchema
	if driver == "postgres" {
		var tx *sql.Tx
		tx, err = db.BeginTx(ctx, nil)
		if err == nil {
			defer tx.Rollback()
			_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(196322551)`)
			if err == nil {
				_, err = tx.ExecContext(ctx, strings.ReplaceAll(schema, "INTEGER", "BIGINT"))
			}
			if err == nil {
				err = tx.Commit()
			}
		}
	} else {
		_, err = db.ExecContext(ctx, schema)
	}
	if err != nil {
		_ = db.Close()
		return nil, "", fmt.Errorf("segment database migration failed: %w", err)
	}
	return db, driver, nil
}

// Recorder queries contain placeholders only outside SQL string literals.
func (r *Recorder) bind(query string) string {
	if r.dbDriver != "postgres" {
		return query
	}
	index := 0
	var out strings.Builder
	for _, char := range query {
		if char == '?' {
			index++
			out.WriteByte('$')
			out.WriteString(strconv.Itoa(index))
		} else {
			out.WriteRune(char)
		}
	}
	return out.String()
}
func (r *Recorder) exec(query string, args ...any) (sql.Result, error) {
	return r.db.Exec(r.bind(query), args...)
}
func (r *Recorder) query(query string, args ...any) (*sql.Rows, error) {
	return r.db.Query(r.bind(query), args...)
}
