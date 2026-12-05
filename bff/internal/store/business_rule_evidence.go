package store

import (
	"context"
	"fmt"
)

// Upgrade existing installations without rewriting historical alert rows.
func (s *Store) ensureBusinessEventRuleEvidence(ctx context.Context) error {
	columns := map[string]string{
		"rule_id": "TEXT DEFAULT ''", "rule_name": "TEXT DEFAULT ''",
		"rule_version": "INTEGER DEFAULT 0", "trigger_evidence_json": "TEXT DEFAULT '{}'",
	}
	if s.Driver() == "postgres" {
		for name, kind := range columns {
			if _, err := s.db.ExecContext(ctx, "ALTER TABLE business_events ADD COLUMN IF NOT EXISTS "+name+" "+kind); err != nil {
				return fmt.Errorf("upgrade alert evidence: %w", err)
			}
		}
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(business_events)`)
	if err != nil {
		return err
	}
	existing := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, kind string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &kind, &notnull, &defaultValue, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		existing[name] = true
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	// Several tests open a deliberately minimal schema without business_events.
	if len(existing) == 0 {
		return nil
	}
	for name, kind := range columns {
		if !existing[name] {
			if _, err := s.db.ExecContext(ctx, "ALTER TABLE business_events ADD COLUMN "+name+" "+kind); err != nil {
				return fmt.Errorf("upgrade alert evidence: %w", err)
			}
		}
	}
	return nil
}
