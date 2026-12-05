package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/ding-butler/mi-butler/bff/migrations"
)

func TestRuleEvidenceUpgradeKeepsLegacyEventsAndStoresSnapshots(t *testing.T) {
	// Model an older installation that already has a business alert.
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	schema := regexp.MustCompile(`(?m)^\s*(rule_id|rule_name|rule_version|trigger_evidence_json)\s+[^\n]+\n`).ReplaceAllString(migrations.Schema, "")
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO business_events (id,stream_id,event_type,severity,dedup_key,detection_event_ids_json,status,occurred_at,created_at) VALUES ('legacy','cam1','cry','medium','old','[]','open',100,100)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	st, err := Open(path, migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	legacy, err := st.GetBusinessEvent(ctx, "legacy")
	if err != nil || legacy.RuleID != "" || legacy.RuleVersion != 0 {
		t.Fatalf("legacy alert changed: %+v %v", legacy, err)
	}
	current := *legacy
	current.ID, current.DedupKey = "current", "current"
	current.RuleID, current.RuleName, current.RuleVersion = "ar_cat", "猫离开阳台", 3
	current.TriggerEvidence = map[string]any{"zone_id": "balcony", "observed_duration_ms": 4200, "species": "cat"}
	if _, err := st.InsertBusinessEvent(ctx, current); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetBusinessEvent(ctx, current.ID)
	if err != nil || got.RuleName != current.RuleName || got.RuleVersion != 3 || got.TriggerEvidence["observed_duration_ms"] != float64(4200) {
		t.Fatalf("rule evidence lost: %+v %v", got, err)
	}
	list, err := st.ListBusinessEvents(ctx, "cam1", "", 0, 0, 100)
	if err != nil || len(list) != 2 || list[0].RuleID == "" && list[1].RuleID == "" {
		t.Fatalf("list dropped evidence: %+v %v", list, err)
	}
}
