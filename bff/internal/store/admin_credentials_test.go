package store

import (
	"context"
	"errors"
	"testing"

	"github.com/ding-butler/mi-butler/bff/migrations"
)

func TestAdminCredentialSeedIsOneTimeAndPasswordChangeIsVersioned(t *testing.T) {
	s, err := Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.EnsureAdminCredential(ctx, "admin", "first-hash"); err != nil {
		t.Fatal(err)
	}
	first, err := s.AdminCredential(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first.Username != "admin" || first.PasswordHash != "first-hash" || !first.MustChangePassword || first.Version != 1 {
		t.Fatalf("unexpected initial credential: %+v", first)
	}
	if err := s.EnsureAdminCredential(ctx, "another-admin", "second-hash"); err != nil {
		t.Fatal(err)
	}
	stored, err := s.AdminCredential(ctx)
	if err != nil || stored.PasswordHash != "first-hash" || stored.Username != "admin" {
		t.Fatalf("startup reseeded the existing credential: %+v, %v", stored, err)
	}
	if _, err := s.ChangeAdminPassword(ctx, "admin", "wrong-hash", "new-hash"); !errors.Is(err, ErrAdminCredentialChanged) {
		t.Fatalf("stale password update error = %v", err)
	}
	version, err := s.ChangeAdminPassword(ctx, "admin", "first-hash", "new-hash")
	if err != nil || version != 2 {
		t.Fatalf("password update version = %d, err = %v", version, err)
	}
	updated, err := s.AdminCredential(ctx)
	if err != nil || updated.PasswordHash != "new-hash" || updated.MustChangePassword || updated.Version != 2 {
		t.Fatalf("unexpected updated credential: %+v, %v", updated, err)
	}
}
