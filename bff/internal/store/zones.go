package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
)

var zoneIdentifier = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// LegacyZoneID makes the old calibration/index mapping repeatable. Once a
// calibration is edited the returned IDs travel with its polygons.
func LegacyZoneID(streamID string, version int, zoneType string, index int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%s:%d", streamID, version, zoneType, index)))
	return "zone_" + hex.EncodeToString(sum[:12])
}

func normalizeLegacyZones(c *Calibration) {
	for key, value := range c.Polygons {
		zones, ok := value.([]any)
		if !ok {
			continue
		}
		for i, value := range zones {
			zone, ok := value.(map[string]any)
			if !ok {
				continue
			}
			if id, _ := zone["id"].(string); id == "" {
				zone["id"] = LegacyZoneID(c.StreamID, c.Version, key, i)
			}
			if _, ok := zone["enabled"]; !ok {
				zone["enabled"] = true
			}
		}
	}
}

// PrepareCalibrationZones validates and copies user input. For old clients
// without IDs, only a uniquely identical existing polygon retains its identity.
func PrepareCalibrationZones(streamID string, version int, polygons map[string]any, previous *Calibration) (map[string]any, error) {
	raw, err := json.Marshal(polygons)
	if err != nil {
		return nil, fmt.Errorf("invalid polygons")
	}
	var result map[string]any
	if err = json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("invalid polygons")
	}
	if result == nil {
		result = map[string]any{}
	}
	if len(result) > 64 {
		return nil, fmt.Errorf("at most 64 zone types are supported")
	}
	seen, total := map[string]bool{}, 0
	for key, value := range result {
		if !zoneIdentifier.MatchString(key) {
			return nil, fmt.Errorf("invalid zone type")
		}
		zones, ok := value.([]any)
		if !ok {
			return nil, fmt.Errorf("polygons.%s must be an array", key)
		}
		total += len(zones)
		if total > 128 {
			return nil, fmt.Errorf("at most 128 zones are supported per camera")
		}
		for i, value := range zones {
			zone, ok := value.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("polygons.%s.%d must be an object", key, i)
			}
			name, ok := zone["name"].(string)
			if !ok || strings.TrimSpace(name) == "" || len([]rune(name)) > 100 {
				return nil, fmt.Errorf("polygons.%s.%d.name must contain 1–100 characters", key, i)
			}
			zone["name"] = strings.TrimSpace(name)
			points, ok := zone["points"].([]any)
			if !ok || len(points) < 3 || len(points) > 128 {
				return nil, fmt.Errorf("polygons.%s.%d.points must contain 3–128 points", key, i)
			}
			var twiceArea float64
			coords := make([][2]float64, len(points))
			for j, point := range points {
				pair, ok := point.([]any)
				if !ok || len(pair) != 2 {
					return nil, fmt.Errorf("zone points must be coordinate pairs")
				}
				for k := 0; k < 2; k++ {
					v, ok := pair[k].(float64)
					if !ok || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
						return nil, fmt.Errorf("zone coordinates must be finite numbers between 0 and 1")
					}
					coords[j][k] = v
				}
			}
			for j, p := range coords {
				q := coords[(j+1)%len(coords)]
				twiceArea += p[0]*q[1] - q[0]*p[1]
			}
			for j, a := range coords {
				b := coords[(j+1)%len(coords)]
				if math.Hypot(a[0]-b[0], a[1]-b[1]) < 1e-10 {
					return nil, fmt.Errorf("zone polygon contains repeated adjacent points")
				}
				for k := j + 1; k < len(coords); k++ {
					if k == j+1 || (j == 0 && k == len(coords)-1) {
						continue
					}
					if zoneEdgesIntersect(a, b, coords[k], coords[(k+1)%len(coords)]) {
						return nil, fmt.Errorf("zone polygon must not intersect itself")
					}
				}
			}
			if math.Abs(twiceArea) < 1e-10 {
				return nil, fmt.Errorf("zone polygon must have nonzero area")
			}
			if rawID, exists := zone["id"]; exists {
				if _, ok := rawID.(string); !ok {
					return nil, fmt.Errorf("zone id must be a string")
				}
			}
			if rawType, exists := zone["type"]; exists {
				if value, ok := rawType.(string); !ok || !zoneIdentifier.MatchString(value) {
					return nil, fmt.Errorf("zone type must be a valid string")
				}
			}
			id, _ := zone["id"].(string)
			if id == "" && previous != nil {
				matches := []string{}
				oldZones, _ := previous.Polygons[key].([]any)
				signature := zoneSignature(zone)
				for _, old := range oldZones {
					if m, ok := old.(map[string]any); ok && zoneSignature(m) == signature {
						if oldID, ok := m["id"].(string); ok {
							matches = append(matches, oldID)
						}
					}
				}
				if len(matches) == 1 {
					id = matches[0]
				}
			}
			if id == "" {
				id = LegacyZoneID(streamID, version, key, i)
			}
			if !zoneIdentifier.MatchString(id) || seen[id] {
				return nil, fmt.Errorf("zone IDs must be valid and unique within a camera")
			}
			seen[id] = true
			zone["id"] = id
			if enabled, ok := zone["enabled"]; ok {
				if _, ok = enabled.(bool); !ok {
					return nil, fmt.Errorf("zone enabled must be boolean")
				}
			} else {
				zone["enabled"] = true
			}
			for field := range zone {
				if field != "id" && field != "name" && field != "points" && field != "enabled" && field != "type" {
					return nil, fmt.Errorf("unknown zone field %s", field)
				}
			}
		}
	}
	return result, nil
}

func zoneSignature(zone map[string]any) string {
	raw, _ := json.Marshal([]any{zone["name"], zone["points"]})
	return string(raw)
}

func zoneEdgesIntersect(a, b, c, d [2]float64) bool {
	cross := func(a, b, c [2]float64) float64 { return (b[0]-a[0])*(c[1]-a[1]) - (b[1]-a[1])*(c[0]-a[0]) }
	on := func(a, b, p [2]float64) bool {
		return p[0] >= math.Min(a[0], b[0])-1e-10 && p[0] <= math.Max(a[0], b[0])+1e-10 && p[1] >= math.Min(a[1], b[1])-1e-10 && p[1] <= math.Max(a[1], b[1])+1e-10
	}
	abC, abD, cdA, cdB := cross(a, b, c), cross(a, b, d), cross(c, d, a), cross(c, d, b)
	if math.Abs(abC) < 1e-10 && on(a, b, c) || math.Abs(abD) < 1e-10 && on(a, b, d) || math.Abs(cdA) < 1e-10 && on(c, d, a) || math.Abs(cdB) < 1e-10 && on(c, d, b) {
		return true
	}
	return (abC > 0) != (abD > 0) && (cdA > 0) != (cdB > 0)
}
