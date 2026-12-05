package miaccount

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"
)

// DatabaseOptions uses the same database configuration as the media recorder.
// EncryptionKey must be retained with database backups, outside the database.
// LegacyPath is read only for the initial import and removed after persistence.
type DatabaseOptions struct {
	Driver        string
	Path          string
	DatabaseURL   string
	EncryptionKey string
	LegacyPath    string
}

const credentialsSchema = `CREATE TABLE IF NOT EXISTS mi_account_credentials (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	encrypted_payload TEXT NOT NULL,
	updated_at BIGINT NOT NULL
);`

const credentialsAAD = "ding-butler/mi-account-credentials/v1"

type databaseCredentialStore struct {
	db         *sql.DB
	driver     string
	aead       cipher.AEAD
	legacyPath string
}

// NewDatabaseManager opens encrypted persistent storage and imports legacy JSON
// when the database has no credentials. Existing database credentials take
// precedence; a decryption or persistence error never falls back to JSON.
func NewDatabaseManager(opts DatabaseOptions) (*Manager, error) {
	store, err := openCredentialDatabase(opts)
	if err != nil {
		return nil, err
	}
	if err := store.migrateLegacy(); err != nil {
		_ = store.Close()
		return nil, err
	}
	return &Manager{store: store, keyCache: make(map[string]cachedKey)}, nil
}

func openCredentialDatabase(opts DatabaseOptions) (*databaseCredentialStore, error) {
	if len(strings.TrimSpace(opts.EncryptionKey)) < 32 {
		return nil, fmt.Errorf("Xiaomi credential encryption key must contain at least 32 characters")
	}
	// Domain separation keeps this key distinct when the signing secret is used
	// as the compatibility default. AES-GCM authenticates both nonce and payload.
	key := sha256.Sum256([]byte(credentialsAAD + "\x00" + opts.EncryptionKey))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, fmt.Errorf("cannot initialize Xiaomi credential encryption")
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("cannot initialize Xiaomi credential encryption")
	}

	driver := strings.ToLower(strings.TrimSpace(opts.Driver))
	switch driver {
	case "", "sqlite", "sqlite3":
		driver = "sqlite"
	case "postgres", "postgresql", "pgsql":
		driver = "postgres"
	default:
		return nil, fmt.Errorf("unsupported Xiaomi credential database driver")
	}
	dsn := opts.DatabaseURL
	if driver == "sqlite" {
		if opts.Path == "" {
			return nil, fmt.Errorf("SQLite database path is required for Xiaomi credentials")
		}
		if opts.LegacyPath != "" && opts.Path != ":memory:" {
			dbPath, dbErr := filepath.Abs(opts.Path)
			legacyPath, legacyErr := filepath.Abs(opts.LegacyPath)
			if dbErr != nil || legacyErr != nil || dbPath == legacyPath {
				return nil, fmt.Errorf("legacy Xiaomi credential path must differ from the database path")
			}
			dbInfo, dbErr := os.Stat(opts.Path)
			legacyInfo, legacyErr := os.Stat(opts.LegacyPath)
			if dbErr == nil && legacyErr == nil && os.SameFile(dbInfo, legacyInfo) {
				return nil, fmt.Errorf("legacy Xiaomi credential path must differ from the database path")
			}
		}
		if opts.Path != ":memory:" {
			if err := os.MkdirAll(filepath.Dir(opts.Path), 0o700); err != nil {
				return nil, fmt.Errorf("cannot create Xiaomi credential database directory")
			}
		}
		dsn = opts.Path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	} else if strings.TrimSpace(dsn) == "" {
		return nil, fmt.Errorf("PostgreSQL database URL is required for Xiaomi credentials")
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, fmt.Errorf("invalid Xiaomi credential database configuration")
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if driver == "postgres" {
		db.SetConnMaxLifetime(30 * time.Minute)
	}
	store := &databaseCredentialStore{db: db, driver: driver, aead: aead, legacyPath: opts.LegacyPath}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("cannot connect to Xiaomi credential database; check media database configuration")
	}
	if driver == "postgres" {
		var tx *sql.Tx
		tx, err = db.BeginTx(ctx, nil)
		if err == nil {
			defer tx.Rollback()
			_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(196322551)`)
			if err == nil {
				_, err = tx.ExecContext(ctx, credentialsSchema)
			}
			if err == nil {
				err = tx.Commit()
			}
		}
	} else {
		_, err = db.ExecContext(ctx, credentialsSchema)
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("cannot initialize Xiaomi credential database table")
	}
	return store, nil
}

func (s *databaseCredentialStore) Load() (*Creds, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var payload string
	err := s.db.QueryRowContext(ctx, `SELECT encrypted_payload FROM mi_account_credentials WHERE id = 1`).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, fmt.Errorf("cannot load Xiaomi credentials from database")
	}
	if !strings.HasPrefix(payload, "v1:") {
		return nil, fmt.Errorf("unsupported Xiaomi credential encryption version")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(payload, "v1:"))
	if err != nil || len(raw) < s.aead.NonceSize()+s.aead.Overhead() {
		return nil, fmt.Errorf("invalid encrypted Xiaomi credentials")
	}
	plaintext, err := s.aead.Open(nil, raw[:s.aead.NonceSize()], raw[s.aead.NonceSize():], []byte(credentialsAAD))
	if err != nil {
		return nil, fmt.Errorf("cannot decrypt Xiaomi credentials; restore the original credential encryption key")
	}
	var creds Creds
	if err := json.Unmarshal(plaintext, &creds); err != nil {
		return nil, fmt.Errorf("invalid Xiaomi credential payload")
	}
	return &creds, nil
}

func (s *databaseCredentialStore) Save(c Creds) error {
	return s.save(c, false)
}

func (s *databaseCredentialStore) save(c Creds, importOnly bool) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("cannot encode Xiaomi credentials")
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return fmt.Errorf("cannot encrypt Xiaomi credentials")
	}
	payload := "v1:" + base64.StdEncoding.EncodeToString(s.aead.Seal(nonce, nonce, raw, []byte(credentialsAAD)))
	query := `INSERT INTO mi_account_credentials (id, encrypted_payload, updated_at) VALUES (1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET encrypted_payload = excluded.encrypted_payload, updated_at = excluded.updated_at`
	if importOnly {
		query = `INSERT INTO mi_account_credentials (id, encrypted_payload, updated_at) VALUES (1, ?, ?) ON CONFLICT(id) DO NOTHING`
	}
	if s.driver == "postgres" {
		query = strings.Replace(query, "?", "$1", 1)
		query = strings.Replace(query, "?", "$2", 1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.db.ExecContext(ctx, query, payload, c.UpdatedAt); err != nil {
		return fmt.Errorf("cannot save Xiaomi credentials to database")
	}
	return nil
}

func (s *databaseCredentialStore) migrateLegacy() error {
	_, err := s.Load()
	if err == nil {
		return s.removeLegacy()
	}
	if !os.IsNotExist(err) {
		return err
	}
	if s.legacyPath == "" {
		return nil
	}
	legacy := &fileCredentialStore{path: s.legacyPath}
	c, err := legacy.Load()
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || c.UserID == "" || (c.PassToken == "" && c.ServiceToken == "") {
		return fmt.Errorf("cannot import legacy Xiaomi credentials; original file has been retained")
	}
	if c.UpdatedAt == 0 {
		c.UpdatedAt = time.Now().UnixMilli()
	}
	// Concurrent startup must never overwrite credentials already saved by
	// another process. Verify persistence before removing the legacy file.
	if err := s.save(*c, true); err != nil {
		return err
	}
	if _, err := s.Load(); err != nil {
		return err
	}
	return s.removeLegacy()
}

func (s *databaseCredentialStore) removeLegacy() error {
	if s.legacyPath != "" {
		info, err := os.Lstat(s.legacyPath)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil || (!info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0) {
			return fmt.Errorf("legacy Xiaomi credential path must identify a file")
		}
		legacy := &fileCredentialStore{path: s.legacyPath}
		c, err := legacy.Load()
		if err != nil || c.UserID == "" || (c.PassToken == "" && c.ServiceToken == "") {
			return fmt.Errorf("legacy Xiaomi credential file is not recognized; original file has been retained")
		}
		if err := os.Remove(s.legacyPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("cannot remove legacy Xiaomi credential file")
		}
	}
	return nil
}

func (s *databaseCredentialStore) Clear() error {
	// Remove any leftover file first, so a successful logout cannot be undone
	// by importing stale credentials on the next startup.
	if err := s.removeLegacy(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM mi_account_credentials WHERE id = 1`); err != nil {
		return fmt.Errorf("cannot clear Xiaomi credentials from database")
	}
	return nil
}

func (s *databaseCredentialStore) Close() error { return s.db.Close() }
