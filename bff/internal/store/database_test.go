package store

import (
	"strings"
	"testing"

	"github.com/ding-butler/mi-butler/bff/migrations"
)

func TestPostgresBindPreservesSQLLiteralsAndComments(t *testing.T) {
	db := &Database{driver: "postgres"}
	query := "SELECT '?', 'it''s ?', \"why?\", ? -- comment ?\n /* ? */ WHERE value = ?"
	want := "SELECT '?', 'it''s ?', \"why?\", $1 -- comment ?\n /* ? */ WHERE value = $2"
	if got := db.bind(query); got != want {
		t.Fatalf("bound SQL = %q, want %q", got, want)
	}
}

func TestPostgresConnectionErrorsDoNotDiscloseURL(t *testing.T) {
	for _, url := range []string{"postgres://test-user:test-private-password@127.0.0.1:1/db?connect_timeout=1&sslmode=disable", "postgres://test-user:test-private-password@%zz/db"} {
		_, err := OpenWithOptions(Options{Driver: "postgres", DatabaseURL: url}, migrations.Schema)
		if err == nil || strings.Contains(err.Error(), "test-private-password") || strings.Contains(err.Error(), url) {
			t.Fatalf("unsafe connection error: %v", err)
		}
	}
}
