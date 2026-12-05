package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/auth"
)

func (s *Store) SaveAuthSession(ctx context.Context, tokenHash string, session auth.Session) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.lockSessionPolicy(ctx, tx); err != nil {
		return err
	}
	if err := s.insertAuthSession(ctx, tx, tokenHash, tokenHash, session); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) sessionPolicy(ctx context.Context, tx *Transaction) (int, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key = 'security'`).Scan(&raw)
	policy := struct {
		Minutes int `json:"session_timeout_minutes"`
	}{auth.DefaultSessionTimeoutMinutes}
	if err == nil {
		if err := json.Unmarshal([]byte(raw), &policy); err != nil {
			return 0, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if policy.Minutes < 1 || policy.Minutes > auth.MaxSessionTimeoutMinutes {
		return 0, fmt.Errorf("invalid session timeout")
	}
	return policy.Minutes, nil
}

func (s *Store) insertAuthSession(ctx context.Context, tx *Transaction, tokenHash, familyHash string, session auth.Session) error {
	minutes, err := s.sessionPolicy(ctx, tx)
	if err != nil {
		return err
	}
	if limit := session.CreatedAt + int64(minutes)*time.Minute.Milliseconds(); session.ExpiresAt > limit {
		session.ExpiresAt = limit
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_sessions WHERE expires_at <= ?`, time.Now().UnixMilli()); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO auth_sessions (token_hash, family_hash, active, username, credential_version, created_at, expires_at)
 SELECT ?, ?, 1, ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM admin_credentials)
 OR EXISTS (SELECT 1 FROM admin_credentials WHERE username = ? AND version = ?)`,
		tokenHash, familyHash, session.Username, session.CredentialVersion, session.CreatedAt, session.ExpiresAt, session.Username, session.CredentialVersion)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count != 1 {
		return auth.ErrCredentialChanged
	}
	return nil
}

func (s *Store) FindAuthSession(ctx context.Context, tokenHash string) (auth.Session, error) {
	var session auth.Session
	err := s.db.QueryRowContext(ctx, `SELECT username, credential_version, created_at, expires_at FROM auth_sessions s WHERE token_hash = ? AND active = 1
 AND (NOT EXISTS (SELECT 1 FROM admin_credentials) OR EXISTS (SELECT 1 FROM admin_credentials a WHERE a.username = s.username AND a.version = s.credential_version))`, tokenHash).
		Scan(&session.Username, &session.CredentialVersion, &session.CreatedAt, &session.ExpiresAt)
	return session, err
}

func (s *Store) DeleteAuthSession(ctx context.Context, tokenHash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.lockSessionPolicy(ctx, tx); err != nil {
		return err
	}
	// Rotated tokens retain a hash-only tombstone. A delayed logout using the
	// previous cookie must also revoke its replacement, regardless of commit order.
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_sessions WHERE family_hash = (SELECT family_hash FROM auth_sessions WHERE token_hash = ?)`, tokenHash); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RotateAuthSession(ctx context.Context, oldHash, newHash string, session auth.Session, minutes *int) (auth.Session, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return auth.Session{}, err
	}
	defer tx.Rollback()
	if err := s.lockSessionPolicy(ctx, tx); err != nil {
		return auth.Session{}, err
	}
	var family, user string
	var expires int64
	err = tx.QueryRowContext(ctx, `SELECT family_hash, username, expires_at FROM auth_sessions WHERE token_hash = ? AND active = 1`, oldHash).Scan(&family, &user, &expires)
	if err != nil || user != session.Username || expires <= time.Now().UnixMilli() {
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return auth.Session{}, err
		}
		return auth.Session{}, auth.ErrSessionRevoked
	}
	if minutes != nil {
		if err := s.putSecuritySettings(ctx, tx, *minutes); err != nil {
			return auth.Session{}, err
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET active = 0 WHERE token_hash = ? AND active = 1`, oldHash)
	if err != nil {
		return auth.Session{}, err
	}
	if count, err := result.RowsAffected(); err != nil {
		return auth.Session{}, err
	} else if count != 1 {
		return auth.Session{}, auth.ErrSessionRevoked
	}
	// Keep all ancestors available to a concurrent logout until this family ends.
	if _, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET expires_at = ? WHERE family_hash = ? AND active = 0 AND expires_at < ?`, session.ExpiresAt, family, session.ExpiresAt); err != nil {
		return auth.Session{}, err
	}
	if err := s.insertAuthSession(ctx, tx, newHash, family, session); err != nil {
		return auth.Session{}, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT expires_at FROM auth_sessions WHERE token_hash = ?`, newHash).Scan(&session.ExpiresAt); err != nil {
		return auth.Session{}, err
	}
	if err := tx.Commit(); err != nil {
		return auth.Session{}, err
	}
	return session, nil
}

// Policy changes and session issuance share a transaction lock. Shortening a
// policy persists expiry on each active row, so lengthening cannot revive it.
func (s *Store) PutSecuritySettings(ctx context.Context, minutes int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.lockSessionPolicy(ctx, tx); err != nil {
		return err
	}
	if err := s.putSecuritySettings(ctx, tx, minutes); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) putSecuritySettings(ctx context.Context, tx *Transaction, minutes int) error {
	if minutes < 1 || minutes > auth.MaxSessionTimeoutMinutes {
		return fmt.Errorf("invalid session timeout")
	}
	raw, _ := json.Marshal(map[string]int{"session_timeout_minutes": minutes})
	if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value_json, updated_at) VALUES ('security', ?, ?)
 ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json, updated_at=excluded.updated_at`, string(raw), time.Now().UnixMilli()); err != nil {
		return err
	}
	limit := int64(minutes) * time.Minute.Milliseconds()
	_, err := tx.ExecContext(ctx, `UPDATE auth_sessions SET expires_at = created_at + ? WHERE active = 1 AND expires_at > created_at + ?`, limit, limit)
	return err
}

func (s *Store) lockSessionPolicy(ctx context.Context, tx *Transaction) error {
	if s.Driver() == "postgres" {
		_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(196322552)`)
		return err
	}
	// SQLite serializes writers; conflicting snapshots abort without committing.
	return nil
}
