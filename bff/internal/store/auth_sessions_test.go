package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/auth"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
)

func verifyAuthSessionPersistence(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	hash, _ := auth.HashPassword("test-admin-password")
	if err := st.EnsureAdminCredential(ctx, "admin", hash); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	old := auth.Session{Username: "admin", CredentialVersion: 1, CreatedAt: now, ExpiresAt: now + 30*time.Minute.Milliseconds()}
	if err := st.SaveAuthSession(ctx, "test-old-hash", old); err != nil {
		t.Fatal(err)
	}
	version, err := st.ChangeAdminPassword(ctx, "admin", hash, hash)
	if err != nil {
		t.Fatal(err)
	}
	current := old
	current.CredentialVersion = version
	if err := st.SaveAuthSession(ctx, "test-current-hash", current); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveAuthSession(ctx, "test-stale-login-hash", old); !errors.Is(err, auth.ErrCredentialChanged) {
		t.Fatalf("stale password verification created a session: %v", err)
	}
	if _, err := st.FindAuthSession(ctx, "test-old-hash"); err == nil {
		t.Fatal("password change did not reject old persisted session")
	}
	if _, err := st.FindAuthSession(ctx, "test-current-hash"); err != nil {
		t.Fatal("stale login removed current session", err)
	}
	if err := st.PutSecuritySettings(ctx, 1); err != nil {
		t.Fatal(err)
	}
	// Simulate a login that copied the old TTL before the policy transaction.
	if err := st.SaveAuthSession(ctx, "test-old-policy-hash", current); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSecuritySettings(ctx, 1440); err != nil {
		t.Fatal(err)
	}
	clamped, err := st.FindAuthSession(ctx, "test-old-policy-hash")
	if err != nil || clamped.ExpiresAt != now+time.Minute.Milliseconds() {
		t.Fatalf("stale policy escaped persisted clamp: %+v %v", clamped, err)
	}
	if err := st.DeleteAuthSession(ctx, "test-current-hash"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FindAuthSession(ctx, "test-current-hash"); err == nil {
		t.Fatal("revoked session remained queryable")
	}
}

func TestAuthSessionPersistence(t *testing.T) {
	st, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	verifyAuthSessionPersistence(t, st)
}

func TestPostgresAuthSessionPersistence(t *testing.T) {
	verifyAuthSessionPersistence(t, postgresStore(t))
}
