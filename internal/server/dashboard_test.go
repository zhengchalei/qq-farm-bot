package server

import (
	"testing"
	"time"

	"qqfarm/internal/farm"
	"qqfarm/internal/gateway"
	"qqfarm/internal/logx"
)

// TestParseDashboardEvent verifies scene routing, title/detail splitting and result extraction.
func TestParseDashboardEvent(t *testing.T) {
	now := time.Date(2027, 1, 1, 3, 59, 0, 0, time.Local)
	event := parseDashboardEvent(logx.Entry{Time: now, Level: "info", Tag: "auto", Message: "餐厅：订单 #137 已结账 → 物品137×140"})
	if event.Scene != "rest" || event.Title != "餐厅" || event.Result != "物品137×140" || event.Tone != "ok" {
		t.Fatalf("unexpected event: %+v", event)
	}
	warn := parseDashboardEvent(logx.Entry{Time: now, Level: "warn", Tag: "auto", Message: "分享活动：雪乡围炉 首次分享失败：code=1034005"})
	if warn.Tone != "warn" || warn.Result != "需关注" || warn.Scene != "farm" {
		t.Fatalf("unexpected warning event: %+v", warn)
	}
}

// TestBuildNextEvents verifies ordering and trimming of the upcoming-event strip.
func TestBuildNextEvents(t *testing.T) {
	nowSec := int64(1000)
	next := &farm.NextMature{LandID: 8, Name: "六月雪", InSec: 300}
	ranch := &farm.RanchStatus{Producing: 8, NextReadyIn: 120}
	rest := &farm.RestaurantStatus{StudyDish: "黟县腊八豆腐", StudyEndAt: nowSec + 600}
	activities := []farm.ActivitySummary{
		{ID: 1, Title: "雪乡围炉", Scene: "farm", EndTime: nowSec + 9000},
		{ID: 2, Title: "已结束", Scene: "farm", EndTime: nowSec - 10},
	}
	events := buildNextEvents(nowSec, next, ranch, rest, activities)
	if len(events) != 4 {
		t.Fatalf("got %d events, want 4: %+v", len(events), events)
	}
	if events[0].Scene != "ranch" || events[0].InSec != 120 {
		t.Fatalf("first event should be the ranch production: %+v", events[0])
	}
	if events[1].Scene != "farm" || events[1].Title != "六月雪 成熟" {
		t.Fatalf("second event should be the farm crop: %+v", events[1])
	}
	if events[2].Scene != "rest" || events[2].Detail != "黟县腊八豆腐" {
		t.Fatalf("third event should be the restaurant study: %+v", events[2])
	}
	if events[3].Scene != "farm" || events[3].Title != "雪乡围炉 结束" {
		t.Fatalf("fourth event should be the nearest activity: %+v", events[3])
	}
}

// TestBuildHealth verifies the headline tone for running, paused and offline accounts.
func TestBuildHealth(t *testing.T) {
	now := time.Now()
	ok := buildHealth(StateRunning, false, "", 0, 12, now.Add(-4*time.Second), now)
	if ok.Tone != "ok" || len(ok.Pills) != 3 {
		t.Fatalf("unexpected healthy status: %+v", ok)
	}
	warn := buildHealth(StateRunning, false, "", 2, 12, now, now)
	if warn.Tone != "warn" {
		t.Fatalf("issues should downgrade the tone: %+v", warn)
	}
	offline := buildHealth(StateWaitingCode, false, "连接已断开", 0, 0, time.Time{}, now)
	if offline.Tone != "danger" || offline.Title == "" {
		t.Fatalf("offline account must be danger: %+v", offline)
	}
}

// TestBuildToday verifies day baselines, deltas and the hourly histogram.
func TestBuildToday(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.Local)
	baseline := todayBaseline{}
	user := &gateway.UserState{Gold: 1000, Coupon: 10, GoldBean: 5}
	logs := []logx.Entry{
		{Time: now.Add(-2 * time.Hour), Level: "info", Tag: "auto", Message: "农场：收获"},
		{Time: now.Add(-1 * time.Hour), Level: "warn", Tag: "auto", Message: "餐厅：补货失败"},
	}
	first := buildToday(logs, &baseline, user, 500, now)
	if first.GoldDelta != 0 || first.Actions != 1 || first.Errors != 1 {
		t.Fatalf("first observation should only seed the baseline: %+v", first)
	}
	user.Gold = 1500
	second := buildToday(logs, &baseline, user, 800, now)
	if second.GoldDelta != 500 || second.FoodCoinDelta != 300 {
		t.Fatalf("deltas should follow the baseline: %+v", second)
	}
	if second.Hourly[10] != 1 || second.Hourly[11] != 1 {
		t.Fatalf("hourly histogram mismatch: %+v", second.Hourly)
	}
}

// TestBuildAttentionDropsPreviousSession verifies warnings from before the current gateway
// session (for example an expired login code) never linger after a successful reconnect.
func TestBuildAttentionDropsPreviousSession(t *testing.T) {
	now := time.Date(2027, 1, 1, 4, 40, 0, 0, time.Local)
	connectedAt := now.Add(-5 * time.Minute)
	logs := []logx.Entry{
		{Time: now.Add(-8 * time.Minute), Level: "warn", Tag: "server", Message: "登录 code 已失效（websocket handshake failed），请重新扫码登录"},
		{Time: now.Add(-2 * time.Minute), Level: "warn", Tag: "auto", Message: "分享活动：雪乡围炉 首次分享失败：code=1034005"},
	}
	items := buildAttention(logs, "", now, connectedAt)
	if len(items) != 1 || items[0].Title != "分享活动" {
		t.Fatalf("stale session warnings must be dropped: %+v", items)
	}
	// Without a known session start every recent warning is still surfaced.
	all := buildAttention(logs, "", now, time.Time{})
	if len(all) != 2 {
		t.Fatalf("expected both warnings without a session start: %+v", all)
	}
}

// TestBuildTodayOfflineKeepsBaseline verifies an offline account never turns its whole balance
// into a fake daily gain when it reconnects later the same day.
func TestBuildTodayOfflineKeepsBaseline(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.Local)
	baseline := todayBaseline{}
	offline := buildToday(nil, &baseline, nil, 0, now)
	if offline.GoldDelta != 0 || offline.FoodCoinDelta != 0 || baseline.Seeded {
		t.Fatalf("offline status must not seed a baseline: %+v / %+v", offline, baseline)
	}
	user := &gateway.UserState{Gold: 5000}
	online := buildToday(nil, &baseline, user, 300, now)
	if online.GoldDelta != 0 || online.FoodCoinDelta != 0 {
		t.Fatalf("first online observation must be the baseline: %+v", online)
	}
	user.Gold = 5200
	later := buildToday(nil, &baseline, user, 400, now.Add(time.Minute))
	if later.GoldDelta != 200 || later.FoodCoinDelta != 100 {
		t.Fatalf("deltas should start after the baseline: %+v", later)
	}
}
