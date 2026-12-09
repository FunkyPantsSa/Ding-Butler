package rules

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/diagnostics"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/redis/go-redis/v9"
)

type BBox struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type DetectionInput struct {
	CalibrationStale   bool           `json:"-"`
	EventID            string         `json:"event_id"`
	SessionID          string         `json:"session_id"`
	StreamID           string         `json:"stream_id"`
	Type               string         `json:"type"`
	Confidence         float64        `json:"confidence"`
	BBox               *BBox          `json:"bbox,omitempty"`
	TrackID            string         `json:"track_id"`
	PTS                int64          `json:"pts_ms"`
	WallTimeMS         int64          `json:"wall_time_ms"`
	CalibrationVersion int            `json:"calibration_version"`
	ModelVersion       string         `json:"model_version"`
	Payload            map[string]any `json:"payload"`
}

type Candidate struct {
	MatchIdentity bool `json:",omitempty"`
	RuleID        string
	RuleName      string
	RuleVersion   int
	Evidence      map[string]any
	EventType     string
	Severity      string
	Summary       string
	DedupKey      string
	Cell          string
	Cooldown      time.Duration
}

type Engine interface {
	Evaluate(ctx context.Context, det DetectionInput, mode string, cal *store.Calibration) (*Candidate, error)
}

type DefaultEngine struct {
	rdb      *redis.Client
	st       *store.Store
	failures *diagnostics.FailureLog
}

func NewDefaultEngine(rdb *redis.Client, st ...*store.Store) *DefaultEngine {
	var storeRef *store.Store
	if len(st) > 0 {
		storeRef = st[0]
	}
	return &DefaultEngine{rdb: rdb, st: storeRef, failures: diagnostics.NewFailureLog(log.Default())}
}

var neverDowngrade = map[string]bool{
	"fire":        true,
	"smoke":       true,
	"audio_alarm": true,
}

func (e *DefaultEngine) Evaluate(ctx context.Context, det DetectionInput, mode string, cal *store.Calibration) (*Candidate, error) {
	alertSettings, err := LoadAlertSettings(ctx, e.st)
	if err != nil {
		return nil, err
	}
	rule := func(key string) RuleOptions { return alertSettings.Rules[key] }
	enabled := func(key string) bool {
		return rule(key).Enabled && (!det.CalibrationStale || !legacyRuleUsesZones(key))
	}
	nowMS := det.WallTimeMS
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}

	// Track last seen timestamps for absence / pet_unseen / illness cross-signal fusion
	if e.rdb != nil {
		if det.Type == "PERSON" || det.Type == "POSE" {
			e.redisSet(ctx, "last_seen_person", det.StreamID, "last_seen:PERSON:"+det.StreamID, fmt.Sprintf("%d", nowMS), 24*time.Hour)
		} else if det.Type == "PET" {
			e.redisSet(ctx, "last_seen_pet", det.StreamID, "last_seen:PET:"+det.StreamID, fmt.Sprintf("%d", nowMS), 24*time.Hour)
		} else if (det.Type == "SCREAM" || det.Type == "CRY") && (enabled("illness") || (det.Type == "SCREAM" && enabled("scream")) || (det.Type == "CRY" && enabled("cry"))) {
			e.redisSet(ctx, "recent_audio_distress", det.StreamID, "recent_audio:distress:"+det.StreamID, "1", 30*time.Second)
		}
	}

	var cand *Candidate
	switch det.Type {
	case "POSE":
		fallCand, _ := det.Payload["fall_candidate"].(bool)
		posture, _ := det.Payload["posture"].(string)
		lyingSec := toFloat(det.Payload["lying_sec"])
		stillSec := toFloat(det.Payload["still_sec"])
		energy := toFloat(det.Payload["energy"])
		stgcnProb := toFloat(det.Payload["stgcn_prob"])
		isChild, _ := det.Payload["is_child"].(bool)

		fallRule := "fall"
		if stgcnProb > 0 && stgcnProb < rule("fall").STGCNThreshold {
			fallRule = "fall_suspect"
		}
		if fallCand && enabled(fallRule) {
			evType := "fall"
			sev := "high"
			summary := fmt.Sprintf("检测到疑似跌倒（跟踪 #%s）", det.TrackID)
			if fallRule == "fall_suspect" {
				evType = "fall_suspect"
				sev = "medium"
			} else if stgcnProb >= rule("fall").STGCNThreshold {
				summary = fmt.Sprintf("检测到跌倒（ST-GCN 复核 %.0f%%）", stgcnProb*100)
			}
			if e.rdb != nil {
				e.redisSet(ctx, "recent_fall", det.StreamID, "recent_fall:"+det.StreamID, "1", 10*time.Minute)
			}
			cand = &Candidate{EventType: evType, Severity: sev, Summary: summary}
		} else if isChild && inNamedZone(det.BBox, cal, "danger_zones") && enabled("child_danger") {
			cand = &Candidate{
				EventType: "child_danger",
				Severity:  "high",
				Summary:   fmt.Sprintf("检测到儿童靠近危险区/禁区（#%s）", det.TrackID),
			}
		} else {
			// Multi-signal illness fusion (mirrors caregiving-eye/abilities/illness.py)
			onRest := inNamedZone(det.BBox, cal, "rest_zones")
			inBath := inNamedZone(det.BBox, cal, "bathroom_zones")
			var reasons []string
			if posture == "lie" && !onRest && lyingSec >= float64(rule("illness").LyingSeconds) {
				reasons = append(reasons, fmt.Sprintf("休息区外躺倒 %.0f 秒", lyingSec))
			}
			if (posture == "lie" || posture == "sit") && !onRest && stillSec >= float64(rule("illness").StillSeconds) {
				reasons = append(reasons, fmt.Sprintf("%.0f 秒几乎无动作", stillSec))
			}
			if posture == "lie" && energy > rule("illness").EnergyThreshold {
				reasons = append(reasons, "倒卧时持续剧烈抖动")
			}
			if posture == "lie" && inBath {
				reasons = append(reasons, "卫生间倒卧")
			}
			if e.rdb != nil && e.redisExists(ctx, "recent_fall_probe", det.StreamID, "recent_fall:"+det.StreamID) {
				reasons = append(reasons, "10 分钟内有跌倒记录")
			}
			if e.rdb != nil && e.redisExists(ctx, "recent_audio_probe", det.StreamID, "recent_audio:distress:"+det.StreamID) {
				reasons = append(reasons, "伴随呼救/呻吟声")
			}

			if enabled("illness") && len(reasons) >= rule("illness").MinSignals {
				cand = &Candidate{
					EventType: "illness",
					Severity:  "high",
					Summary:   "疑似突发不适：" + strings.Join(reasons, "，"),
				}
			} else if enabled("lying_long") && posture == "lie" && lyingSec >= float64(rule("lying_long").DurationSeconds) && !onRest {
				cand = &Candidate{
					EventType: "lying_long",
					Severity:  "high",
					Summary:   fmt.Sprintf("检测到地面久卧 %.0f 秒（非休息区）", lyingSec),
				}
			} else if enabled("inactive") && mode != "night" && !onRest && stillSec >= float64(rule("inactive").DurationSeconds) {
				cand = &Candidate{
					EventType: "inactive",
					Severity:  "medium",
					Summary:   fmt.Sprintf("已 %.0f 分钟无明显动作，请确认状态", stillSec/60),
				}
			}
		}

	case "PERSON":
		moved, _ := det.Payload["moved"].(bool)
		isChild, _ := det.Payload["is_child"].(bool)
		if !moved {
			return nil, nil
		}
		if mode == "away" && enabled("intrusion_away") {
			cand = &Candidate{
				EventType: "intrusion",
				Severity:  "high",
				Summary:   fmt.Sprintf("无人值守模式下检测到移动人员（#%s）", det.TrackID),
			}
		} else if isChild && inNamedZone(det.BBox, cal, "danger_zones") && enabled("child_danger") {
			cand = &Candidate{
				EventType: "child_danger",
				Severity:  "high",
				Summary:   "检测到儿童进入标定危险区/禁区",
			}
		} else if mode != "away" && enabled("intrusion") && inNamedZone(det.BBox, cal, "danger_zones") {
			cand = &Candidate{
				EventType: "intrusion",
				Severity:  "medium",
				Summary:   "检测到人员进入标定危险区/禁区",
			}
		} else if enabled("zone_dwell") && inNamedZone(det.BBox, cal, "bathroom_zones") && e.windowHits(ctx, "zone_dwell", det.StreamID, det.EventID, nowMS, int64(rule("zone_dwell").WindowSeconds)*1000) >= int64(rule("zone_dwell").MinHits) {
			cand = &Candidate{
				EventType: "zone_dwell",
				Severity:  "high",
				Summary:   "检测到在卫生间区域长时间停留",
			}
		} else if enabled("night_wander") && mode == "night" && hasZone(cal, "bedroom_zones") && !inNamedZone(det.BBox, cal, "bedroom_zones") {
			cand = &Candidate{
				EventType: "night_wander",
				Severity:  "medium",
				Summary:   "夜间检测到人员离开卧室区域活动",
			}
		}

	case "PET":
		// Confidence is filtered centrally before rule evaluation; the global
		// user threshold replaces the former PET-specific threshold.
		if enabled("cat_zone") && (inNamedZone(det.BBox, cal, "cat_zones") || inNamedZone(det.BBox, cal, "danger_zones")) {
			cand = &Candidate{
				EventType: "cat_zone",
				Severity:  "low",
				Summary:   "宠物进入标定禁区",
			}
		}
	case "FIRE":
		if enabled("fire") && e.windowHits(ctx, "fire", det.StreamID, det.EventID, nowMS, int64(rule("fire").WindowSeconds)*1000) >= int64(rule("fire").MinHits) {
			cand = &Candidate{
				EventType: "fire",
				Severity:  "high",
				Summary:   fmt.Sprintf("检测到明火（置信度 %.0f%%）", det.Confidence*100),
			}
		}
	case "SMOKE":
		if enabled("smoke") && e.windowHits(ctx, "smoke", det.StreamID, det.EventID, nowMS, int64(rule("smoke").WindowSeconds)*1000) >= int64(rule("smoke").MinHits) {
			cand = &Candidate{
				EventType: "smoke",
				Severity:  "medium",
				Summary:   fmt.Sprintf("检测到烟雾（置信度 %.0f%%）", det.Confidence*100),
			}
		}
	case "CRY":
		cand = &Candidate{EventType: "cry", Severity: "medium", Summary: "检测到婴儿哭声"}
	case "SCREAM":
		cand = &Candidate{EventType: "scream", Severity: "high", Summary: "检测到呼救/尖叫声"}
	case "AUDIO_ALARM":
		cand = &Candidate{EventType: "audio_alarm", Severity: "high", Summary: "检测到烟雾/火警报警器声"}
	case "GLASS_BREAK":
		cand = &Candidate{EventType: "glass_break", Severity: "high", Summary: "检测到玻璃碎裂声"}
	case "PET_VOCAL":
		cand = &Candidate{EventType: "pet_distress", Severity: "low", Summary: "检测到宠物异常嘶叫/哀鸣"}
	}

	if cand == nil {
		return nil, nil
	}

	ruleKey := cand.EventType
	if cand.EventType == "intrusion" && mode == "away" {
		ruleKey = "intrusion_away"
	}
	ruleOptions := rule(ruleKey)
	if !ruleOptions.Enabled {
		return nil, nil
	}
	cand.Severity = ruleOptions.Severity
	if e.st != nil {
		if r, err := GetRule(ctx, e.st, "builtin_"+ruleKey); err == nil {
			cand.RuleID = r.ID
			cand.RuleName = r.Definition.Name
			cand.RuleVersion = r.Revision
			cand.Evidence = map[string]any{"capability": det.Type, "session_id": det.SessionID, "track_id": det.TrackID, "detection_event_ids": []string{det.EventID}, "trigger": "legacy.builtin"}
		}
	}

	cand.Cell = CellOf(det.BBox)

	// False-positive learning: >= 3 false positives in 14d at the same 6x4 cell downgrades severity (fire excluded)
	if e.st != nil && !neverDowngrade[cand.EventType] && cand.Cell != "" {
		since14d := time.Now().Add(-14 * 24 * time.Hour).UnixMilli()
		if e.st.CountRecentFalsePositives(ctx, det.StreamID, cand.EventType, cand.Cell, since14d) >= 3 {
			if cand.Severity == "high" {
				cand.Severity = "medium"
			} else if cand.Severity == "medium" {
				cand.Severity = "low"
			}
			cand.Summary += "（此处曾多次误报，已降一级）"
		}
	}

	cd := time.Duration(ruleOptions.CooldownSeconds) * time.Second
	cand.Cooldown = cd

	if e.rdb != nil {
		cdKey := fmt.Sprintf("rules:cooldown:%s:%s:%d", ruleKey, det.StreamID, ruleOptions.CooldownSeconds)
		ok, err := e.rdb.SetNX(ctx, cdKey, det.EventID, cd).Result()
		e.logRedisResult(ctx, "cooldown_claim", det.StreamID, err)
		if err == nil && !ok {
			owner, err := e.rdb.Get(ctx, cdKey).Result()
			e.logRedisResult(ctx, "cooldown_owner_probe", det.StreamID, err)
			if err != nil || det.EventID == "" || owner != det.EventID {
				return nil, nil
			}
		}
	}

	bucket := (nowMS / 1000) / int64(cd.Seconds())
	cand.DedupKey = dedupHash(cand.EventType, det.StreamID, det.TrackID, bucket)
	return cand, nil
}

// CellOf maps normalized bbox center into a 6x4 grid cell ("c{x}_{y}") for false-positive learning.
func CellOf(bbox *BBox) string {
	if bbox == nil {
		return "c0_0"
	}
	cx := bbox.X + bbox.W/2
	cy := bbox.Y + bbox.H/2
	gx := int(cx * 6)
	gy := int(cy * 4)
	if gx < 0 {
		gx = 0
	} else if gx > 5 {
		gx = 5
	}
	if gy < 0 {
		gy = 0
	} else if gy > 3 {
		gy = 3
	}
	return fmt.Sprintf("c%d_%d", gx, gy)
}

func (e *DefaultEngine) windowHits(ctx context.Context, rule, streamID, eventID string, nowMS, winMS int64) int64 {
	if e.rdb == nil {
		return 1
	}
	key := fmt.Sprintf("rules:window:%s:%s", rule, streamID)
	e.logRedisResult(ctx, "window_add", streamID, e.rdb.ZAdd(ctx, key, redis.Z{Score: float64(nowMS), Member: eventID}).Err())
	e.logRedisResult(ctx, "window_prune", streamID, e.rdb.ZRemRangeByScore(ctx, key, "-inf", fmt.Sprintf("%d", nowMS-winMS)).Err())
	n, err := e.rdb.ZCard(ctx, key).Result()
	e.logRedisResult(ctx, "window_count", streamID, err)
	if err != nil {
		return 1
	}
	return n
}

func (e *DefaultEngine) redisSet(ctx context.Context, operation, streamID, key, value string, ttl time.Duration) {
	if e.rdb == nil {
		return
	}
	e.logRedisResult(ctx, operation, streamID, e.rdb.Set(ctx, key, value, ttl).Err())
}

func (e *DefaultEngine) redisExists(ctx context.Context, operation, streamID, key string) bool {
	n, err := e.rdb.Exists(ctx, key).Result()
	e.logRedisResult(ctx, operation, streamID, err)
	return err == nil && n > 0
}

func (e *DefaultEngine) logRedisResult(ctx context.Context, operation, streamID string, err error) {
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		return
	}
	key := "rules." + operation
	fields := fmt.Sprintf("[rules] operation=%s stream_id=%q", operation, safeRuleStreamID(streamID))
	if err != nil {
		e.failures.Failed(key, fields, store.ConnectionFailureReason(err))
		return
	}
	e.failures.Recovered(key, fields)
}

func safeRuleStreamID(streamID string) string {
	if len(streamID) == 0 || len(streamID) > 128 {
		return "<redacted>"
	}
	for _, c := range streamID {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return "<redacted>"
		}
	}
	return streamID
}

func dedupHash(rule, streamID, trackID string, bucket int64) string {
	raw := fmt.Sprintf("%s:%s:%s:%d", rule, streamID, trackID, bucket)
	sum := sha1.Sum([]byte(raw))
	return hex.EncodeToString(sum[:12])
}

func toFloat(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case json.Number:
		f, _ := t.Float64()
		return f
	default:
		return 0
	}
}

func hasZone(cal *store.Calibration, zoneKey string) bool {
	if cal == nil || cal.Polygons == nil {
		return false
	}
	rawZones, ok := cal.Polygons[zoneKey].([]any)
	if !ok {
		return false
	}
	for _, item := range rawZones {
		zone, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if enabled, ok := zone["enabled"].(bool); ok && !enabled {
			continue
		}
		if points, ok := zone["points"].([]any); ok && len(points) >= 3 {
			return true
		}
	}
	return false
}

func inNamedZone(bbox *BBox, cal *store.Calibration, zoneKey string) bool {
	if bbox == nil || cal == nil || cal.Polygons == nil {
		return false
	}
	cx := bbox.X + bbox.W/2
	cy := bbox.Y + bbox.H/2
	rawZones, ok := cal.Polygons[zoneKey].([]any)
	if !ok {
		return false
	}
	for _, item := range rawZones {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if enabled, ok := m["enabled"].(bool); ok && !enabled {
			continue
		}
		ptsRaw, ok := m["points"].([]any)
		if !ok || len(ptsRaw) < 3 {
			continue
		}
		poly := make([][2]float64, 0, len(ptsRaw))
		for _, p := range ptsRaw {
			pair, ok := p.([]any)
			if !ok || len(pair) < 2 {
				continue
			}
			poly = append(poly, [2]float64{toFloat(pair[0]), toFloat(pair[1])})
		}
		if pointInZone(cx, cy, poly) {
			return true
		}
	}
	return false
}

func pointInPoly(x, y float64, poly [][2]float64) bool {
	inside := false
	j := len(poly) - 1
	for i := 0; i < len(poly); i++ {
		xi, yi := poly[i][0], poly[i][1]
		xj, yj := poly[j][0], poly[j][1]
		if ((yi > y) != (yj > y)) && (x < (xj-xi)*(y-yi)/(yj-yi+1e-12)+xi) {
			inside = !inside
		}
		j = i
	}
	return inside
}

func legacyRuleUsesZones(key string) bool {
	switch key {
	case "illness", "lying_long", "inactive", "zone_dwell", "night_wander", "child_danger", "cat_zone", "intrusion":
		return true
	}
	return false
}
