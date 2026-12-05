package miaccount

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testCredentialEncryptionKey = "test-cccccccccccccccccccccccccccccccc"

func credentialDatabaseOptions(t *testing.T) DatabaseOptions {
	t.Helper()
	return DatabaseOptions{
		Driver: "sqlite", Path: filepath.Join(t.TempDir(), "nested", "credentials.db"),
		EncryptionKey: testCredentialEncryptionKey,
	}
}

func openCredentialManager(t *testing.T, opts DatabaseOptions) *Manager {
	t.Helper()
	m, err := NewDatabaseManager(opts)
	if err != nil {
		t.Fatalf("open credential manager: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func credentialFixture() Creds {
	return Creds{
		UserID: "test-xiaomi-user", ServiceToken: "test-service-token-private",
		Ssecurity: "test-ssecurity-private", PassToken: "test-pass-token-private",
	}
}

func readCredentialDatabase(t *testing.T, opts DatabaseOptions) *sql.DB {
	t.Helper()
	driver, dsn := "sqlite", opts.Path
	if opts.Driver == "postgres" || opts.Driver == "pgsql" {
		driver, dsn = "postgres", opts.DatabaseURL
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestDatabaseCredentialsPersistEncryptedAndClear(t *testing.T) {
	opts := credentialDatabaseOptions(t)
	m := openCredentialManager(t, opts)
	if c, err := m.LoadCreds(); !os.IsNotExist(err) || c != nil {
		t.Fatalf("empty credentials: c=%v err=%v", c != nil, err)
	}
	want := credentialFixture()
	before := time.Now().UnixMilli()
	if err := m.SaveCreds(want); err != nil {
		t.Fatal(err)
	}
	got, err := m.LoadCreds()
	if err != nil {
		t.Fatal(err)
	}
	if got.UpdatedAt < before || got.UpdatedAt > time.Now().UnixMilli() {
		t.Fatal("saved credentials do not have a current update timestamp")
	}
	want.UpdatedAt = got.UpdatedAt
	if *got != want {
		t.Fatal("saved credentials changed")
	}
	got.ServiceToken = "caller-must-not-mutate-cache"
	gotAgain, err := m.LoadCreds()
	if err != nil || *gotAgain != want {
		t.Fatal("LoadCreds returned a mutable cached credential pointer")
	}
	db := readCredentialDatabase(t, opts)
	var payload string
	var updatedAt int64
	if err := db.QueryRow(`SELECT encrypted_payload, updated_at FROM mi_account_credentials WHERE id = 1`).Scan(&payload, &updatedAt); err != nil {
		t.Fatal(err)
	}
	if payload == "" || updatedAt != want.UpdatedAt {
		t.Fatal("credential database payload or timestamp missing")
	}
	for _, secret := range []string{want.UserID, want.ServiceToken, want.Ssecurity, want.PassToken} {
		if strings.Contains(payload, secret) {
			t.Fatal("plaintext account credential is visible in database payload")
		}
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m = openCredentialManager(t, opts)
	got, err = m.LoadCreds()
	if err != nil || *got != want {
		t.Fatal("credentials did not survive manager restart")
	}
	want.PassToken = "replacement-pass-token"
	if err := m.SaveCreds(want); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM mi_account_credentials`).Scan(&count); err != nil || count != 1 {
		t.Fatal("saving credentials must update the singleton row")
	}
	if err := m.ClearCreds(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.LoadCreds(); !os.IsNotExist(err) {
		t.Fatalf("cleared credentials still in memory: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m = openCredentialManager(t, opts)
	if _, err := m.LoadCreds(); !os.IsNotExist(err) {
		t.Fatalf("cleared credentials reappeared after restart: %v", err)
	}
	if err := m.ClearCreds(); err != nil {
		t.Fatalf("clearing an empty store should succeed: %v", err)
	}
}

func writeLegacyCredentials(t *testing.T, path string, c Creds) {
	t.Helper()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseCredentialsImportLegacyFile(t *testing.T) {
	for _, timestamp := range []int64{0, 1730000000123} {
		t.Run(fmt.Sprint(timestamp), func(t *testing.T) {
			opts := credentialDatabaseOptions(t)
			opts.LegacyPath = filepath.Join(t.TempDir(), "mi_creds.json")
			want := credentialFixture()
			want.UpdatedAt = timestamp
			writeLegacyCredentials(t, opts.LegacyPath, want)
			m := openCredentialManager(t, opts)
			got, err := m.LoadCreds()
			if err != nil {
				t.Fatal(err)
			}
			if timestamp == 0 {
				if got.UpdatedAt <= 0 {
					t.Fatal("legacy credentials without timestamp were not stamped")
				}
				want.UpdatedAt = got.UpdatedAt
			}
			if *got != want {
				t.Fatal("legacy credentials changed during migration")
			}
			if _, err := os.Stat(opts.LegacyPath); !os.IsNotExist(err) {
				t.Fatalf("successfully migrated plaintext file remains: %v", err)
			}
			if err := m.Close(); err != nil {
				t.Fatal(err)
			}
			m = openCredentialManager(t, opts)
			got, err = m.LoadCreds()
			if err != nil || *got != want {
				t.Fatal("imported credentials were not durably saved")
			}
			if err := m.SaveCreds(want); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(opts.LegacyPath); !os.IsNotExist(err) {
				t.Fatal("database save recreated a plaintext credential file")
			}
		})
	}
}

func TestDatabaseCredentialsTakePrecedenceOverLegacyFile(t *testing.T) {
	opts := credentialDatabaseOptions(t)
	m := openCredentialManager(t, opts)
	want := credentialFixture()
	if err := m.SaveCreds(want); err != nil {
		t.Fatal(err)
	}
	wantSaved, err := m.LoadCreds()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	opts.LegacyPath = filepath.Join(t.TempDir(), "mi_creds.json")
	stale := credentialFixture()
	stale.PassToken = "stale-legacy-pass-token"
	writeLegacyCredentials(t, opts.LegacyPath, stale)
	m = openCredentialManager(t, opts)
	got, err := m.LoadCreds()
	if err != nil || *got != *wantSaved {
		t.Fatal("stale legacy credentials overwrote the database")
	}
	if _, err := os.Stat(opts.LegacyPath); !os.IsNotExist(err) {
		t.Fatal("stale plaintext credential file was not removed")
	}
	if err := m.ClearCreds(); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m = openCredentialManager(t, opts)
	if _, err := m.LoadCreds(); !os.IsNotExist(err) {
		t.Fatal("logout allowed the legacy file to restore old credentials")
	}
}

func TestDatabaseCredentialMigrationRejectsDatabaseFileAsLegacy(t *testing.T) {
	for _, hardLink := range []bool{false, true} {
		t.Run(fmt.Sprint(hardLink), func(t *testing.T) {
			opts := credentialDatabaseOptions(t)
			m := openCredentialManager(t, opts)
			if err := m.SaveCreds(credentialFixture()); err != nil {
				t.Fatal(err)
			}
			want, err := m.LoadCreds()
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Close(); err != nil {
				t.Fatal(err)
			}
			opts.LegacyPath = opts.Path
			if hardLink {
				opts.LegacyPath = filepath.Join(t.TempDir(), "legacy-hardlink.json")
				if err := os.Link(opts.Path, opts.LegacyPath); err != nil {
					t.Skipf("hard links are unavailable: %v", err)
				}
			}
			m, err = NewDatabaseManager(opts)
			if err == nil {
				_ = m.Close()
				t.Fatal("database file accepted as removable legacy credentials")
			}
			if _, err := os.Stat(opts.Path); err != nil {
				t.Fatal("database was removed by rejected legacy import")
			}
			if _, err := os.Stat(opts.LegacyPath); err != nil {
				t.Fatal("rejected legacy database path was removed")
			}
			opts.LegacyPath = ""
			m = openCredentialManager(t, opts)
			if got, err := m.LoadCreds(); err != nil || *got != *want {
				t.Fatal("rejected legacy database path changed persisted credentials")
			}
		})
	}
}

func TestDatabaseCredentialMigrationPreservesLegacyDirectory(t *testing.T) {
	opts := credentialDatabaseOptions(t)
	m := openCredentialManager(t, opts)
	if err := m.SaveCreds(credentialFixture()); err != nil {
		t.Fatal(err)
	}
	want, err := m.LoadCreds()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	opts.LegacyPath = filepath.Join(t.TempDir(), "legacy-directory")
	if err := os.Mkdir(opts.LegacyPath, 0o700); err != nil {
		t.Fatal(err)
	}
	m, err = NewDatabaseManager(opts)
	if err == nil {
		_ = m.Close()
		t.Fatal("directory accepted as removable legacy credentials")
	}
	info, err := os.Stat(opts.LegacyPath)
	if err != nil || !info.IsDir() {
		t.Fatal("rejected legacy directory was removed")
	}
	opts.LegacyPath = ""
	m = openCredentialManager(t, opts)
	if got, err := m.LoadCreds(); err != nil || *got != *want {
		t.Fatal("rejected legacy directory changed persisted credentials")
	}
}

func TestDatabaseCredentialMigrationPreservesUnrelatedLegacyFile(t *testing.T) {
	for _, raw := range []string{"TEST_CONFIG=value\n", `{"unrelated":"configuration"}`} {
		t.Run(raw, func(t *testing.T) {
			opts := credentialDatabaseOptions(t)
			m := openCredentialManager(t, opts)
			if err := m.SaveCreds(credentialFixture()); err != nil {
				t.Fatal(err)
			}
			want, err := m.LoadCreds()
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Close(); err != nil {
				t.Fatal(err)
			}
			opts.LegacyPath = filepath.Join(t.TempDir(), "unrelated-config")
			if err := os.WriteFile(opts.LegacyPath, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			m, err = NewDatabaseManager(opts)
			if err == nil {
				_ = m.Close()
				t.Fatal("unrelated file accepted as removable legacy credentials")
			}
			got, err := os.ReadFile(opts.LegacyPath)
			if err != nil || string(got) != raw {
				t.Fatal("unrelated legacy-path file was removed or modified")
			}
			opts.LegacyPath = ""
			m = openCredentialManager(t, opts)
			if got, err := m.LoadCreds(); err != nil || *got != *want {
				t.Fatal("rejected unrelated file changed persisted credentials")
			}
			db := readCredentialDatabase(t, opts)
			var count int
			if err := db.QueryRow(`SELECT COUNT(*) FROM mi_account_credentials WHERE id = 1`).Scan(&count); err != nil || count != 1 {
				t.Fatal("rejected unrelated file removed the database credential row")
			}
		})
	}
}

func TestDatabaseCredentialMigrationFailurePreservesLegacy(t *testing.T) {
	for _, raw := range []string{"not-json", `{}`, `{"userId":"only-user"}`} {
		t.Run(raw, func(t *testing.T) {
			opts := credentialDatabaseOptions(t)
			opts.LegacyPath = filepath.Join(t.TempDir(), "mi_creds.json")
			if err := os.WriteFile(opts.LegacyPath, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			m, err := NewDatabaseManager(opts)
			if err == nil {
				_ = m.Close()
				t.Fatal("invalid legacy credentials were imported")
			}
			got, readErr := os.ReadFile(opts.LegacyPath)
			if readErr != nil || string(got) != raw {
				t.Fatal("failed migration removed or modified legacy credentials")
			}
		})
	}
}

func TestDatabaseCredentialWrongKeyAndCorruptionFailClosed(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		t.Run(fmt.Sprint(corrupt), func(t *testing.T) {
			opts := credentialDatabaseOptions(t)
			m := openCredentialManager(t, opts)
			if err := m.SaveCreds(credentialFixture()); err != nil {
				t.Fatal(err)
			}
			if err := m.Close(); err != nil {
				t.Fatal(err)
			}
			if corrupt {
				db := readCredentialDatabase(t, opts)
				if _, err := db.Exec(`UPDATE mi_account_credentials SET encrypted_payload = 'invalid-ciphertext' WHERE id = 1`); err != nil {
					t.Fatal(err)
				}
			} else {
				opts.EncryptionKey = "different-test-encryption-key-0123456789abcdef"
			}
			opts.LegacyPath = filepath.Join(t.TempDir(), "mi_creds.json")
			writeLegacyCredentials(t, opts.LegacyPath, credentialFixture())
			m, err := NewDatabaseManager(opts)
			if err == nil {
				_ = m.Close()
				t.Fatal("unreadable database credentials must fail startup")
			}
			if strings.Contains(err.Error(), opts.EncryptionKey) {
				t.Fatal("credential error disclosed the encryption key")
			}
			if _, err := os.Stat(opts.LegacyPath); err != nil {
				t.Fatal("unreadable database credentials caused legacy file deletion")
			}
			var count int
			db := readCredentialDatabase(t, opts)
			if err := db.QueryRow(`SELECT COUNT(*) FROM mi_account_credentials`).Scan(&count); err != nil || count != 1 {
				t.Fatal("unreadable database credential row was removed")
			}
		})
	}
}

func TestDatabaseCredentialFailedWritesPreserveCachedState(t *testing.T) {
	opts := credentialDatabaseOptions(t)
	m := openCredentialManager(t, opts)
	if err := m.SaveCreds(credentialFixture()); err != nil {
		t.Fatal(err)
	}
	want, err := m.LoadCreds()
	if err != nil {
		t.Fatal(err)
	}
	db := readCredentialDatabase(t, opts)
	if _, err := db.Exec(`DROP TABLE mi_account_credentials`); err != nil {
		t.Fatal(err)
	}
	replacement := credentialFixture()
	replacement.UserID = "must-not-be-cached-on-failure"
	if err := m.SaveCreds(replacement); err == nil {
		t.Fatal("save unexpectedly succeeded after credential table was removed")
	}
	if got, err := m.LoadCreds(); err != nil || *got != *want {
		t.Fatal("failed save changed the cached account")
	}
	if err := m.ClearCreds(); err == nil {
		t.Fatal("clear unexpectedly succeeded after credential table was removed")
	}
	if got, err := m.LoadCreds(); err != nil || *got != *want {
		t.Fatal("failed clear discarded the cached account")
	}
}

func TestDatabaseCredentialOptionsRejectUnsafeConfiguration(t *testing.T) {
	for _, key := range []string{"", "short-test-key", strings.Repeat("x", 31)} {
		opts := credentialDatabaseOptions(t)
		opts.EncryptionKey = key
		m, err := NewDatabaseManager(opts)
		if err == nil {
			_ = m.Close()
			t.Fatal("weak credential encryption key accepted")
		}
		if key != "" && strings.Contains(err.Error(), key) {
			t.Fatal("configuration error disclosed the encryption key")
		}
	}
	opts := credentialDatabaseOptions(t)
	opts.Driver = "unknown"
	if m, err := NewDatabaseManager(opts); err == nil {
		_ = m.Close()
		t.Fatal("unsupported credential database driver accepted")
	}
}

func TestPostgresCredentialsPersistAndClear(t *testing.T) {
	dsn := os.Getenv("TEST_POSTGRES_URL")
	if dsn == "" {
		t.Skip("TEST_POSTGRES_URL is not configured")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid test PostgreSQL URL")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal("open test PostgreSQL")
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	schema := fmt.Sprintf("mi_credentials_test_%d", time.Now().UnixNano())
	if _, err := db.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DROP SCHEMA ` + schema + ` CASCADE`) })
	params := u.Query()
	params.Set("search_path", schema)
	u.RawQuery = params.Encode()
	opts := DatabaseOptions{Driver: "pgsql", DatabaseURL: u.String(), EncryptionKey: testCredentialEncryptionKey}
	m := openCredentialManager(t, opts)
	if err := m.SaveCreds(credentialFixture()); err != nil {
		t.Fatal(err)
	}
	want, err := m.LoadCreds()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m = openCredentialManager(t, opts)
	if got, err := m.LoadCreds(); err != nil || *got != *want {
		t.Fatal("PostgreSQL credentials did not survive restart")
	}
	if err := m.ClearCreds(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.LoadCreds(); !os.IsNotExist(err) {
		t.Fatal("PostgreSQL credentials were not cleared")
	}
}
