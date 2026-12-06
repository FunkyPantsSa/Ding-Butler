package store

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
)

type PostgresDatabaseStats struct {
	Version      string `json:"version"`
	Connections  int64  `json:"connections"`
	Committed    int64  `json:"committed"`
	RolledBack   int64  `json:"rolled_back"`
	BlocksRead   int64  `json:"blocks_read"`
	BlocksHit    int64  `json:"blocks_hit"`
	Deadlocks    int64  `json:"deadlocks"`
	TempBytes    int64  `json:"temp_bytes"`
	StatsResetAt *int64 `json:"stats_reset_at,omitempty"`
}

type SQLiteDatabaseStats struct {
	PageSize  int64 `json:"page_size"`
	PageCount int64 `json:"page_count"`
	FreeBytes int64 `json:"free_bytes"`
}

type DatabaseTableStorage struct {
	TableBytes       int64  `json:"table_bytes"`
	IndexBytes       int64  `json:"index_bytes"`
	TotalBytes       int64  `json:"total_bytes"`
	DeadRowsEstimate int64  `json:"dead_rows_estimate"`
	LastAutovacuumAt *int64 `json:"last_autovacuum_at,omitempty"`
}

func (s *Store) addPostgresDatabaseStats(ctx context.Context, overview *DatabaseOverview) {
	var stats PostgresDatabaseStats
	var reset sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT current_setting('server_version'), numbackends,
		xact_commit, xact_rollback, blks_read, blks_hit, deadlocks, temp_bytes, stats_reset
		FROM pg_stat_database WHERE datname = current_database()`).Scan(&stats.Version, &stats.Connections, &stats.Committed,
		&stats.RolledBack, &stats.BlocksRead, &stats.BlocksHit, &stats.Deadlocks, &stats.TempBytes, &reset)
	if err == nil {
		if reset.Valid {
			ms := reset.Time.UnixMilli()
			stats.StatsResetAt = &ms
		}
		overview.Postgres = &stats
	}

	names := make([]string, 0, len(overview.Tables))
	for _, table := range overview.Tables {
		names = append(names, table.Name)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT relname, pg_table_size(relid), pg_indexes_size(relid),
		pg_total_relation_size(relid), n_dead_tup, last_autovacuum
		FROM pg_stat_all_tables WHERE relname = ANY(?::name[]) AND pg_table_is_visible(relid)`, pq.Array(names))
	if err != nil {
		return
	}
	defer rows.Close()
	byName := make(map[string]*DatabaseTableStorage, len(names))
	for rows.Next() {
		var name string
		var lastAutovacuum sql.NullTime
		stats := new(DatabaseTableStorage)
		if err := rows.Scan(&name, &stats.TableBytes, &stats.IndexBytes, &stats.TotalBytes, &stats.DeadRowsEstimate, &lastAutovacuum); err != nil {
			return
		}
		if lastAutovacuum.Valid {
			ms := lastAutovacuum.Time.UnixMilli()
			stats.LastAutovacuumAt = &ms
		}
		byName[name] = stats
	}
	if rows.Err() != nil {
		return
	}
	for i := range overview.Tables {
		overview.Tables[i].Storage = byName[overview.Tables[i].Name]
	}
}
