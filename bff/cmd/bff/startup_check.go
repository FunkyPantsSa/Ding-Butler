package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/config"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/redis/go-redis/v9"
)

// checkStartup authenticates to dependencies without migrations, seeding,
// listeners or background jobs. It is safe to invoke before starting the stack.
func checkStartup(cfg config.Config) error {
	if err := checkDatabase(cfg); err != nil {
		return err
	}
	if cfg.EmbeddedRedis {
		log.Printf("[bff] startup check Redis DEFERRED target=%q db=%d: embedded Redis is checked after it starts", config.SafeLogValue("BFF_REDIS_ADDR", cfg.RedisAddr), cfg.RedisDB)
		return nil
	}
	started := time.Now()
	rdb := redis.NewClient(&redis.Options{
		Addr: cfg.RedisAddr, Password: cfg.RedisPassword, DB: cfg.RedisDB,
		DialTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second,
		WriteTimeout: 5 * time.Second, MaxRetries: -1, ContextTimeoutEnabled: true,
	})
	defer rdb.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("startup check Redis FAILED target=%q db=%d elapsed=%s: %s", config.SafeLogValue("BFF_REDIS_ADDR", cfg.RedisAddr), cfg.RedisDB, time.Since(started).Round(time.Millisecond), store.ConnectionFailureReason(err))
	}
	log.Printf("[bff] startup check Redis OK target=%q db=%d elapsed=%s", config.SafeLogValue("BFF_REDIS_ADDR", cfg.RedisAddr), cfg.RedisDB, time.Since(started).Round(time.Millisecond))
	return nil
}

func checkDatabase(cfg config.Config) error {
	driver, dsn := strings.ToLower(strings.TrimSpace(cfg.DBDriver)), cfg.DatabaseURL
	switch driver {
	case "postgres", "postgresql", "pgsql":
		driver = "postgres"
	default:
		driver = "sqlite"
		if cfg.DBPath == ":memory:" {
			log.Printf("[bff] startup check database DEFERRED driver=sqlite target=%q: in-memory database is created at service startup", databaseLogTarget(cfg))
			return nil
		}
		if _, err := os.Stat(cfg.DBPath); os.IsNotExist(err) {
			log.Printf("[bff] startup check database DEFERRED driver=sqlite target=%q: database file does not exist; service startup will create and migrate it", databaseLogTarget(cfg))
			return nil
		} else if err != nil {
			return fmt.Errorf("startup check database FAILED driver=sqlite target=%q: cannot access database file", databaseLogTarget(cfg))
		}
		absolute, err := filepath.Abs(cfg.DBPath)
		if err != nil {
			return fmt.Errorf("startup check database FAILED driver=sqlite target=%q: invalid database path", databaseLogTarget(cfg))
		}
		uriPath := filepath.ToSlash(absolute)
		if !strings.HasPrefix(uriPath, "/") {
			uriPath = "/" + uriPath // Windows drive letter: file:///C:/...
		}
		dsn = (&url.URL{Scheme: "file", Path: uriPath, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}).String()
	}
	started := time.Now()
	db, err := sql.Open(driver, dsn)
	if err == nil {
		defer db.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = db.PingContext(ctx)
		if err == nil && driver == "sqlite" {
			var version int
			err = db.QueryRowContext(ctx, "PRAGMA schema_version").Scan(&version)
		}
	}
	if err != nil {
		return fmt.Errorf("startup check database FAILED driver=%s target=%q elapsed=%s: %s", driver, databaseLogTarget(cfg), time.Since(started).Round(time.Millisecond), store.ConnectionFailureReason(err))
	}
	log.Printf("[bff] startup check database OK driver=%s target=%q elapsed=%s (read-only connectivity/authentication; migrations run at service startup)", driver, databaseLogTarget(cfg), time.Since(started).Round(time.Millisecond))
	return nil
}

func databaseLogTarget(cfg config.Config) string {
	switch strings.ToLower(strings.TrimSpace(cfg.DBDriver)) {
	case "postgres", "postgresql", "pgsql":
		return config.SafeLogValue("BFF_DATABASE_URL", cfg.DatabaseURL)
	default:
		return config.SafeLogValue("BFF_DB_PATH", cfg.DBPath)
	}
}
