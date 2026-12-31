package server

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"qqfarm/internal/farm"
	"qqfarm/internal/gateway"
	"qqfarm/internal/logx"
)

// Dashboard view models for the status-first console. They are derived from structured scene
// snapshots plus the account log ring, so the web UI never has to parse log text itself.

// TodayStatus summarizes the current day for the "今日战果" hero section.
type TodayStatus struct {
	Day           string  `json:"day"`
	GoldDelta     int64   `json:"goldDelta"`
	CouponDelta   int64   `json:"couponDelta"`
	GoldBeanDelta int64   `json:"goldBeanDelta"`
	FoodCoinDelta int64   `json:"foodCoinDelta"`
	Actions       int     `json:"actions"`
	Errors        int     `json:"errors"`
	Hourly        [24]int `json:"hourly"`
	Since         string  `json:"since,omitempty"`
}

// NextEvent is one upcoming event shown in the "接下来" strip.
type NextEvent struct {
	Scene  string `json:"scene"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	InSec  int64  `json:"inSec"`
}

// HealthPill is one compact status chip under the health headline.
type HealthPill struct {
	Tone string `json:"tone"`
	Text string `json:"text"`
}

// HealthStatus is the single-glance account health summary.
type HealthStatus struct {
	Tone   string       `json:"tone"`
	Title  string       `json:"title"`
	Detail string       `json:"detail"`
	Pills  []HealthPill `json:"pills"`
}

// AttentionItem is one issue that may need manual action.
type AttentionItem struct {
	Tone   string `json:"tone"`
	Icon   string `json:"icon"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Time   string `json:"time"`
}

// DashboardEvent is one structured entry of the "最近做了什么" stream.
type DashboardEvent struct {
	Time   string `json:"time"`
	Scene  string `json:"scene"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Result string `json:"result"`
	Tone   string `json:"tone"`
}

// todayBaseline remembers the first observed asset values of the current day so the console can
// show deltas without persisting a separate ledger.
type todayBaseline struct {
	Day      string
	Seeded   bool
	Gold     int64
	Coupon   int64
	GoldBean int64
	FoodCoin int64
	Since    time.Time
}

// ensure seeds the baseline once per day, and only while a live player profile is available so
// an offline account never turns its whole balance into a fake daily gain.
func (b *todayBaseline) ensure(day string, user *gateway.UserState, foodCoin int64, now time.Time) {
	if user == nil {
		return
	}
	if b.Day == day && b.Seeded {
		return
	}
	b.Day = day
	b.Seeded = true
	b.Since = now
	b.FoodCoin = foodCoin
	b.Gold = user.Gold
	b.Coupon = user.Coupon
	b.GoldBean = user.GoldBean
}

// buildToday derives daily deltas and the hourly action histogram from the log ring.
func buildToday(logs []logx.Entry, baseline *todayBaseline, user *gateway.UserState, foodCoin int64, now time.Time) TodayStatus {
	day := now.Format("2006-01-02")
	baseline.ensure(day, user, foodCoin, now)
	status := TodayStatus{Day: day}
	if !baseline.Since.IsZero() {
		status.Since = baseline.Since.Format("15:04")
	}
	if user != nil && baseline.Seeded {
		status.GoldDelta = user.Gold - baseline.Gold
		status.CouponDelta = user.Coupon - baseline.Coupon
		status.GoldBeanDelta = user.GoldBean - baseline.GoldBean
		status.FoodCoinDelta = foodCoin - baseline.FoodCoin
	}
	for _, entry := range logs {
		if entry.Time.Format("2006-01-02") != day {
			continue
		}
		hour := entry.Time.Hour()
		if hour < 0 || hour > 23 {
			continue
		}
		switch entry.Level {
		case "warn", "error":
			status.Errors++
			status.Hourly[hour]++
		case "info":
			status.Actions++
			status.Hourly[hour]++
		}
	}
	return status
}

// buildNextEvents merges farm, ranch, restaurant and activity deadlines into one sorted list.
func buildNextEvents(nowSec int64, next *farm.NextMature, ranch *farm.RanchStatus, rest *farm.RestaurantStatus, activities []farm.ActivitySummary) []NextEvent {
	events := make([]NextEvent, 0, 8)
	if next != nil && next.InSec > 0 {
		events = append(events, NextEvent{
			Scene: "farm", Title: next.Name + " 成熟",
			Detail: fmt.Sprintf("%d 号地", next.LandID), InSec: next.InSec,
		})
	}
	if ranch != nil && ranch.NextReadyIn > 0 {
		events = append(events, NextEvent{
			Scene: "ranch", Title: "动物产出完成",
			Detail: fmt.Sprintf("%d 只动物生产中", ranch.Producing), InSec: ranch.NextReadyIn,
		})
	}
	if rest != nil && rest.StudyEndAt > nowSec {
		detail := rest.StudyDish
		if detail == "" {
			detail = "偷师任务"
		}
		events = append(events, NextEvent{Scene: "rest", Title: "偷师结束", Detail: detail, InSec: rest.StudyEndAt - nowSec})
	}
	var nearest *farm.ActivitySummary
	for i := range activities {
		activity := activities[i]
		if activity.EndTime <= nowSec {
			continue
		}
		if nearest == nil || activity.EndTime < nearest.EndTime {
			copied := activity
			nearest = &copied
		}
	}
	if nearest != nil {
		scene := nearest.Scene
		if scene == "" {
			scene = nearest.Category
		}
		events = append(events, NextEvent{
			Scene: scene, Title: nearest.Title + " 结束", Detail: "活动奖励", InSec: nearest.EndTime - nowSec,
		})
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].InSec < events[j].InSec })
	if len(events) > 4 {
		events = events[:4]
	}
	return events
}

// buildHealth summarizes connection, automation and pending issues in one headline.
func buildHealth(state string, paused bool, lastError string, issues int, patrolCount int64, lastPatrolAt, now time.Time) HealthStatus {
	connected := state == StateRunning
	tone := "ok"
	title := "一切正常，全自动运行中"
	switch {
	case state == StateWaitingCode:
		tone = "danger"
		title = "账号已离线，等待重新登录"
	case !connected:
		tone = "warn"
		title = "正在连接游戏服务"
	case paused:
		tone = "warn"
		title = "自动化已暂停"
	case issues > 0 || lastError != "":
		tone = "warn"
		title = fmt.Sprintf("运行正常，有 %d 项需要关注", issues)
	}
	detail := fmt.Sprintf("已巡田 %d 轮", patrolCount)
	if !lastPatrolAt.IsZero() {
		detail = fmt.Sprintf("最近巡检 %s · %s", humanAge(now.Sub(lastPatrolAt)), detail)
	}
	if lastError != "" {
		detail = lastError
	}
	pills := []HealthPill{
		{Tone: boolTone(connected), Text: map[bool]string{true: "连接正常", false: "连接断开"}[connected]},
		{Tone: boolTone(connected && !paused), Text: map[bool]string{true: "自动化运行中", false: "自动化已暂停"}[connected && !paused]},
		{Tone: boolTone(issues == 0 && lastError == ""), Text: map[bool]string{true: "无需处理", false: fmt.Sprintf("%d 项待处理", issues)}[issues == 0 && lastError == ""]},
	}
	return HealthStatus{Tone: tone, Title: title, Detail: detail, Pills: pills}
}

func boolTone(ok bool) string {
	if ok {
		return "ok"
	}
	return "warn"
}

// humanAge renders a compact relative age such as "4 秒前".
func humanAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d 秒前", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d.Minutes()))
	default:
		return fmt.Sprintf("%d 小时前", int(d.Hours()))
	}
}

// buildAttention collects recent warnings and errors that may need manual action. Entries from
// before the current gateway session are dropped so a resolved login failure never lingers.
func buildAttention(logs []logx.Entry, lastError string, now, connectedAt time.Time) []AttentionItem {
	items := make([]AttentionItem, 0, 6)
	seen := map[string]bool{}
	for i := len(logs) - 1; i >= 0 && len(items) < 5; i-- {
		entry := logs[i]
		if entry.Level != "warn" && entry.Level != "error" {
			continue
		}
		if now.Sub(entry.Time) > 30*time.Minute {
			continue
		}
		if !connectedAt.IsZero() && entry.Time.Before(connectedAt) {
			continue
		}
		title, detail := splitEventText(entry.Message)
		if seen[title] {
			continue
		}
		seen[title] = true
		tone := "warn"
		iconName := "alert"
		if entry.Level == "error" {
			tone = "danger"
		}
		items = append(items, AttentionItem{
			Tone: tone, Icon: iconName, Title: title, Detail: detail, Time: entry.Time.Format("15:04"),
		})
	}
	if lastError != "" {
		title, detail := splitEventText(lastError)
		if !seen[title] {
			items = append([]AttentionItem{{Tone: "danger", Icon: "alert", Title: title, Detail: detail, Time: "现在"}}, items...)
		}
	}
	return items
}

// buildEvents converts the log ring into a structured action stream, newest first.
func buildEvents(logs []logx.Entry) []DashboardEvent {
	events := make([]DashboardEvent, 0, len(logs))
	for i := len(logs) - 1; i >= 0 && len(events) < 40; i-- {
		entry := logs[i]
		if entry.Level == "debug" {
			continue
		}
		events = append(events, parseDashboardEvent(entry))
	}
	return events
}

// parseDashboardEvent turns one log line into a scene/title/detail/result tuple.
func parseDashboardEvent(entry logx.Entry) DashboardEvent {
	message := strings.TrimSpace(entry.Message)
	title, detail := splitEventText(message)
	result, tone := eventResult(message, entry.Level)
	return DashboardEvent{
		Time: entry.Time.Format("15:04"), Scene: eventScene(message),
		Title: title, Detail: detail, Result: result, Tone: tone,
	}
}

// eventScene maps a log message to the scene that owns it.
func eventScene(message string) string {
	switch {
	case strings.Contains(message, "餐厅"):
		return "rest"
	case strings.Contains(message, "牧场"):
		return "ranch"
	default:
		return "farm"
	}
}

// splitEventText splits "标题：详情", "标题 → 结果" or "标题（详情）" into a title and detail.
func splitEventText(message string) (string, string) {
	message = strings.TrimSpace(message)
	if idx := strings.Index(message, "："); idx > 0 && idx < 24 {
		return message[:idx], strings.TrimSpace(message[idx+len("："):])
	}
	if idx := strings.Index(message, " → "); idx > 0 && idx < 24 {
		return message[:idx], strings.TrimSpace(message[idx+len(" → "):])
	}
	if idx := strings.Index(message, "（"); idx > 0 && idx < 24 {
		return message[:idx], strings.TrimSpace(message[idx:])
	}
	if idx := strings.Index(message, "，"); idx > 0 && idx < 24 {
		return message[:idx], strings.TrimSpace(message[idx+len("，"):])
	}
	if utf8.RuneCountInString(message) <= 16 {
		return message, ""
	}
	runes := []rune(message)
	return string(runes[:16]), strings.TrimSpace(string(runes[16:]))
}

// eventResult extracts the outcome of one action for the right-hand result column.
func eventResult(message, level string) (string, string) {
	if level == "error" || strings.Contains(message, "失败") || strings.Contains(message, "错误") {
		return "需关注", "warn"
	}
	if idx := strings.Index(message, "→ "); idx >= 0 {
		result := strings.TrimSpace(message[idx+len("→ "):])
		if utf8.RuneCountInString(result) > 18 {
			runes := []rune(result)
			result = string(runes[:18])
		}
		return result, "ok"
	}
	return "完成", "ok"
}
