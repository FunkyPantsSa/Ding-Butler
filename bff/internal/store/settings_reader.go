package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
)

// ReadExistingSetting reads the live database for one-shot commands without
// running migrations or defaults initialization.
func ReadExistingSetting(ctx context.Context, opts Options, key string) (string, error) {
	driver := normalizeDriver(opts.Driver)
	dsn := opts.DatabaseURL
	switch driver {
	case "sqlite":
		if opts.Path == "" || opts.Path == ":memory:" {
			return "", fmt.Errorf("an existing SQLite database file is required")
		}
		path, err := filepath.Abs(opts.Path)
		if err != nil {
			return "", err
		}
		location := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
		dsn = location.String()
	case "postgres":
		if dsn == "" {
			return "", fmt.Errorf("PostgreSQL database URL is required")
		}
	default:
		return "", fmt.Errorf("unsupported database driver")
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return "", err
	}
	defer db.Close()
	st := Store{db: &Database{DB: db, driver: driver}}
	return st.GetSetting(ctx, key)
}
