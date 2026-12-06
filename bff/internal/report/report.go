package report

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/redis/go-redis/v9"
)

type DailyReport struct {
	Date            string         `json:"date"`
	TotalEvents     int            `json:"total_events"`
	ByType          map[string]int `json:"by_type"`
	HourlyActive    [24]int        `json:"hourly_active"`
	Heatmap         [8][12]int     `json:"heatmap"`
	RoutineInsights []string       `json:"routine_insights"`
	RecentEvents    []RecentEvent  `json:"recent_events"`
	Markdown        string         `json:"markdown"`
	GeneratedAtMS   int64          `json:"generated_at_ms"`
}

type RecentEvent struct {
	ID          string `json:"id"`
	StreamID    string `json:"stream_id"`
	OccurredAt  int64  `json:"occurred_at"`
	EventType   string `json:"event_type"`
	RuleName    string `json:"rule_name,omitempty"`
	Severity    string `json:"severity"`
	Summary     string `json:"summary"`
	SnapshotURL string `json:"snapshot_url,omitempty"`
}

type Generator struct {
	st  *store.Store
	rdb *redis.Client
}

func NewGenerator(st *store.Store, rdb *redis.Client) *Generator {
	return &Generator{st: st, rdb: rdb}
}

func (g *Generator) RunCron(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			date := time.Now().Format("2006-01-02")
			if g.rdb != nil {
				ok, err := g.rdb.SetNX(ctx, "lock:report:"+date, "1", 10*time.Minute).Result()
				if err == nil && !ok {
					continue
				}
			}
			_, _ = g.Generate(ctx, date)
		}
	}
}

func (g *Generator) Generate(ctx context.Context, dateStr string) (*DailyReport, error) {
	if dateStr == "" {
		dateStr = time.Now().Format("2006-01-02")
	}
	dayStart, err := time.ParseInLocation("2006-01-02", dateStr, time.Local)
	if err != nil {
		return nil, fmt.Errorf("invalid date %q: %w", dateStr, err)
	}
	fromMS := dayStart.UnixMilli()
	toMS := dayStart.AddDate(0, 0, 1).UnixMilli() - 1

	events, err := g.st.ListBusinessEvents(ctx, "", "", fromMS, toMS, 10)
	if err != nil {
		return nil, err
	}
	rep := &DailyReport{
		Date:            dateStr,
		ByType:          make(map[string]int),
		RoutineInsights: []string{},
		RecentEvents:    make([]RecentEvent, 0, len(events)),
		GeneratedAtMS:   time.Now().UnixMilli(),
	}
	counts, err := g.st.DB().QueryContext(ctx,
		`SELECT event_type, COUNT(*) FROM business_events WHERE occurred_at >= ? AND occurred_at <= ? GROUP BY event_type`, fromMS, toMS)
	if err != nil {
		return nil, err
	}
	for counts.Next() {
		var kind string
		var count int
		if err := counts.Scan(&kind, &count); err != nil {
			counts.Close()
			return nil, err
		}
		rep.ByType[kind] = count
		rep.TotalEvents += count
	}
	err = counts.Err()
	counts.Close()
	if err != nil {
		return nil, err
	}
	// Read every detection without the API's row cap, retaining only aggregates.
	dets, err := g.st.DB().QueryContext(ctx,
		`SELECT wall_time_ms, COALESCE(bbox_json,'') FROM detection_events WHERE wall_time_ms >= ? AND wall_time_ms <= ?`, fromMS, toMS)
	if err != nil {
		return nil, err
	}
	detectionCount := 0
	for dets.Next() {
		var wallMS int64
		var bboxJSON string
		if err := dets.Scan(&wallMS, &bboxJSON); err != nil {
			dets.Close()
			return nil, err
		}
		detectionCount++
		t := time.UnixMilli(wallMS).In(time.Local)
		rep.HourlyActive[t.Hour()]++
		var bbox struct {
			X float64 `json:"x"`
			Y float64 `json:"y"`
			W float64 `json:"w"`
			H float64 `json:"h"`
		}
		if json.Unmarshal([]byte(bboxJSON), &bbox) == nil && (bbox.W > 0 || bbox.H > 0) {
			cx := bbox.X + bbox.W/2
			cy := bbox.Y + bbox.H/2
			gx := int(cx * 12)
			gy := int(cy * 8)
			if gx < 0 {
				gx = 0
			} else if gx > 11 {
				gx = 11
			}
			if gy < 0 {
				gy = 0
			} else if gy > 7 {
				gy = 7
			}
			rep.Heatmap[gy][gx]++
		}
	}
	err = dets.Err()
	dets.Close()
	if err != nil {
		return nil, err
	}

	// Compare against trailing 7 days for routine insights
	baselineActive := 0
	histDays := 0
	for d := 1; d <= 7; d++ {
		prevStart := dayStart.AddDate(0, 0, -d)
		var count int
		if err := g.st.DB().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM detection_events WHERE wall_time_ms >= ? AND wall_time_ms <= ?`,
			prevStart.UnixMilli(), prevStart.AddDate(0, 0, 1).UnixMilli()-1).Scan(&count); err != nil {
			return nil, err
		}
		if count > 0 {
			histDays++
			baselineActive += count
		}
	}
	if histDays >= 3 {
		avg := float64(baselineActive) / float64(histDays)
		if avg > 0 && float64(detectionCount) < avg*0.35 {
			rep.RoutineInsights = append(rep.RoutineInsights, fmt.Sprintf("今日活动量（%d）显著低于近 %d 天均值（%.0f）", detectionCount, histDays, avg))
		}
		nightCount := 0
		for h := 0; h < 5; h++ {
			nightCount += rep.HourlyActive[h]
		}
		if nightCount > 15 {
			rep.RoutineInsights = append(rep.RoutineInsights, fmt.Sprintf("凌晨 0:00-05:00 检测到 %d 次活动，夜间活动偏多", nightCount))
		}
	} else {
		rep.RoutineInsights = append(rep.RoutineInsights, fmt.Sprintf("作息基线积累中（已收集 %d/3 天历史数据）", histDays))
	}

	var md strings.Builder
	md.WriteString(fmt.Sprintf("# Ding-Butler 看护日报 · %s\n\n", dateStr))
	md.WriteString(fmt.Sprintf("- 业务事件总数：**%d**\n", rep.TotalEvents))
	md.WriteString(fmt.Sprintf("- 原始感知帧命中：**%d**\n\n", detectionCount))
	if len(rep.RoutineInsights) > 0 {
		md.WriteString("## 作息观察\n")
		for _, ins := range rep.RoutineInsights {
			md.WriteString(fmt.Sprintf("- %s\n", ins))
		}
		md.WriteString("\n")
	}
	if len(events) == 0 {
		md.WriteString("今日无异常告警事件。\n")
	} else {
		md.WriteString("## 事件分布\n")
		for k, v := range rep.ByType {
			md.WriteString(fmt.Sprintf("- `%s`: %d 次\n", k, v))
		}
		md.WriteString("\n## 最近事件\n")
		for _, ev := range events {
			rep.RecentEvents = append(rep.RecentEvents, RecentEvent{
				ID: ev.ID, StreamID: ev.StreamID, OccurredAt: ev.OccurredAt,
				EventType: ev.EventType, RuleName: ev.RuleName, Severity: ev.Severity,
				Summary: ev.Summary, SnapshotURL: ev.SnapshotURL,
			})
			ts := time.UnixMilli(ev.OccurredAt).In(time.Local).Format("15:04:05")
			md.WriteString(fmt.Sprintf("- [%s] **%s** (%s): %s\n", ts, ev.EventType, ev.Severity, ev.Summary))
		}
	}
	rep.Markdown = md.String()

	if raw, err := json.Marshal(rep); err == nil {
		_ = g.st.PutSetting(ctx, "report:"+dateStr, string(raw))
	}
	return rep, nil
}
