package store

import (
	"encoding/json"
	"testing"
)

func TestLegacyZoneIDsDeterministicAndPreservedWhenEditing(t *testing.T) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(`{"custom_zones":[{"name":"阳台","points":[[0,0],[1,0],[1,1]]}]}`), &raw); err != nil {
		t.Fatal(err)
	}
	cal := &Calibration{StreamID: "camera", Version: 7, Polygons: raw}
	normalizeLegacyZones(cal)
	id := raw["custom_zones"].([]any)[0].(map[string]any)["id"]
	if id != LegacyZoneID("camera", 7, "custom_zones", 0) {
		t.Fatal("legacy ID is not deterministic")
	}
	zone := raw["custom_zones"].([]any)[0].(map[string]any)
	zone["name"] = "阳台改名"
	next, err := PrepareCalibrationZones("camera", 8, raw, cal)
	if err != nil {
		t.Fatal(err)
	}
	if next["custom_zones"].([]any)[0].(map[string]any)["id"] != id {
		t.Fatal("edit changed stable ID")
	}
	delete(zone, "id")
	next, err = PrepareCalibrationZones("camera", 9, raw, cal)
	if err != nil {
		t.Fatal(err)
	}
	if next["custom_zones"].([]any)[0].(map[string]any)["id"] == nil {
		t.Fatal("missing zone ID")
	}
}
func TestZoneValidationRejectsInvalidGeometry(t *testing.T) {
	for _, points := range []string{`[[0,0],[1,1]]`, `[[0,0],[1,1],[2,0]]`, `[[0,0],[0.5,0],[1,0]]`, `[[0,0],null,[1,1]]`, `[[0,0],[1,1],[0,0.7],[1,0]]`, `[[0,0],[1,0],[1,0],[1,1]]`} {
		var raw map[string]any
		_ = json.Unmarshal([]byte(`{"custom":[{"name":"区域","points":`+points+`}]}`), &raw)
		if _, err := PrepareCalibrationZones("camera", 1, raw, nil); err == nil {
			t.Fatalf("invalid geometry accepted: %s", points)
		}
	}
}
