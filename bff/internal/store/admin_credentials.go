package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrAdminCredentialChanged = errors.New("administrator credential changed concurrently")

type AdminCredential struct {
	Username           string
	PasswordHash       string
	MustChangePassword bool
	Version            int64
}

// EnsureAdminCredential initializes the singleton credential once. Existing
// database credentials are never replaced during startup.
func (s *Store) EnsureAdminCredential(ctx context.Context, username, passwordHash string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO admin_credentials (id, username, password_hash, must_change_password, version, updated_at)
		VALUES (1, ?, ?, 1, 1, ?)
		ON CONFLICT (id) DO NOTHING`, username, passwordHash, time.Now().UnixMilli())
	return err
}

func (s *Store) AdminCredential(ctx context.Context) (AdminCredential, error) {
	var credential AdminCredential
	var mustChange int
	err := s.db.QueryRowContext(ctx, `
		SELECT username, password_hash, must_change_password, version
		FROM admin_credentials WHERE id = 1`).Scan(
		&credential.Username, &credential.PasswordHash, &mustChange, &credential.Version)
	credential.MustChangePassword = mustChange != 0
	return credential, err
}

// ChangeAdminPassword uses the previously-read hash as a compare-and-swap
// guard so simultaneous password changes cannot overwrite one another.
func (s *Store) ChangeAdminPassword(ctx context.Context, username, expectedHash, newHash string) (int64, error) {
	var version int64
	err := s.db.QueryRowContext(ctx, `
		UPDATE admin_credentials
		SET password_hash = ?, must_change_password = 0, version = version + 1, updated_at = ?
		WHERE id = 1 AND username = ? AND password_hash = ?
		RETURNING version`, newHash, time.Now().UnixMilli(), username, expectedHash).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrAdminCredentialChanged
	}
	if err != nil {
		return 0, err
	}
	return version, nil
}
