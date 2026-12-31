package farm

import (
	"sort"
	"strings"
	"time"

	"qqfarm/internal/pb"
)

// ActivitySummary is the dashboard view of one currently active activity group from
// ActivityService.List. The console splits entries by Category so the farm and ranch activity
// areas always reflect what the server offers without hard-coding every event.
type ActivitySummary struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Type      int32  `json:"type"`
	Category  string `json:"category"` // legacy bucket: "farm" or "ranch"
	Scene     string `json:"scene"`    // "farm", "ranch" or "restaurant"
	StartTime int64  `json:"startTime,omitempty"`
	EndTime   int64  `json:"endTime,omitempty"`
	Automated bool   `json:"automated,omitempty"`
}

const (
	// activityStatusRefresh throttles the dashboard activity refresh RPC.
	activityStatusRefresh = 15 * time.Minute
	// activityStatusBackoff waits before retrying a failed activity refresh.
	activityStatusBackoff = 5 * time.Minute
)

// ranchActivityHints identifies activities handled on the ranch/pet/travel side.
var ranchActivityHints = []string{"川蜀", "纪行", "宠物", "牧场", "狗狗", "travel", "pet", "dog"}

// restaurantActivityHints identifies activities handled by the restaurant scene automation.
var restaurantActivityHints = []string{"餐厅", "开业大吉", "爆单", "restaurant"}

// maybeRefreshActiveActivities refreshes the cached active activity list every 15 minutes so
// the console can show current events in the farm and ranch activity sections.
func (a *Automation) maybeRefreshActiveActivities() {
	if a.client == nil {
		return
	}
	now := time.Now()
	if now.Before(a.activityStatusBackoff) {
		return
	}
	if !a.lastActivityStatus.IsZero() && now.Sub(a.lastActivityStatus) < activityStatusRefresh {
		return
	}
	a.lastActivityStatus = now
	list, err := ListActivities(a.client)
	if err != nil {
		a.activityStatusBackoff = now.Add(activityStatusBackoff)
		a.logger.Debugf("活动：读取活动列表失败，稍后重试：%v", err)
		return
	}
	items := summarizeActiveActivities(list.GetGroups(), a.client.ServerNowSec())
	a.activityMu.Lock()
	a.activeActivities = items
	a.activityMu.Unlock()
}

// ActiveActivities returns a snapshot of the cached active activity list for status responses.
func (a *Automation) ActiveActivities() []ActivitySummary {
	a.activityMu.RLock()
	defer a.activityMu.RUnlock()
	if len(a.activeActivities) == 0 {
		return nil
	}
	return append([]ActivitySummary(nil), a.activeActivities...)
}

// summarizeActiveActivities filters top-level activity groups to those active at nowSec and
// classifies each group for the farm or ranch section of the console.
func summarizeActiveActivities(groups []*pb.ActivityNode, nowSec int64) []ActivitySummary {
	items := make([]ActivitySummary, 0, len(groups))
	for _, group := range groups {
		if group == nil || group.GetActivity() == nil {
			continue
		}
		info := group.GetActivity()
		if !activityNodeActive(info, nowSec) {
			continue
		}
		title := strings.TrimSpace(info.GetTitle())
		if title == "" {
			continue
		}
		scene := classifyActivityScene(group)
		items = append(items, ActivitySummary{
			ID:        info.GetId(),
			Title:     title,
			Type:      activityMainType(group),
			Category:  classifyActivity(group),
			Scene:     scene,
			StartTime: NormalizeTimeSec(info.GetStartTime()),
			EndTime:   NormalizeTimeSec(info.GetEndTime()),
			Automated: activityNodeAutomated(group) || scene == "restaurant",
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items
}

// activityNodeAutomated reports whether the current bot already automates this activity
// (QingMei daily seed/wine, 川蜀纪行 travel battle pass or a ShareReward activity).
func activityNodeAutomated(group *pb.ActivityNode) bool {
	if subtreeMatchesQingmei(group) {
		return true
	}
	var hasTravelPassOrShare func(node *pb.ActivityNode) bool
	hasTravelPassOrShare = func(node *pb.ActivityNode) bool {
		if node == nil {
			return false
		}
		if node.GetShareReward() != nil {
			return true
		}
		if info := node.GetActivity(); info != nil && info.GetId() == travelPassActivityID {
			return true
		}
		for _, child := range node.GetChildren() {
			if hasTravelPassOrShare(child) {
				return true
			}
		}
		return false
	}
	return hasTravelPassOrShare(group)
}

// activityMainType returns the first child's activity type (the playable node) or the root type.
func activityMainType(group *pb.ActivityNode) int32 {
	for _, child := range group.GetChildren() {
		if child != nil && child.GetActivity() != nil && child.GetActivity().GetType() > 0 {
			return child.GetActivity().GetType()
		}
	}
	if group.GetActivity() != nil {
		return group.GetActivity().GetType()
	}
	return 0
}

// classifyActivityScene returns the scene that owns one activity group.
func classifyActivityScene(group *pb.ActivityNode) string {
	text := strings.ToLower(activityGroupText(group))
	for _, hint := range restaurantActivityHints {
		if strings.Contains(text, hint) {
			return "restaurant"
		}
	}
	for _, hint := range ranchActivityHints {
		if strings.Contains(text, hint) {
			return "ranch"
		}
	}
	return "farm"
}

// classifyActivity keeps the legacy farm/ranch bucket used by older console builds.
func classifyActivity(group *pb.ActivityNode) string {
	if scene := classifyActivityScene(group); scene == "ranch" {
		return "ranch"
	}
	return "farm"
}

// activityGroupText concatenates titles and payloads of a group and its descendants.
func activityGroupText(group *pb.ActivityNode) string {
	if group == nil {
		return ""
	}
	var b strings.Builder
	var walk func(node *pb.ActivityNode)
	walk = func(node *pb.ActivityNode) {
		if node == nil {
			return
		}
		if info := node.GetActivity(); info != nil {
			b.WriteString(info.GetTitle())
			b.WriteByte(' ')
			b.WriteString(info.GetPayload())
			b.WriteByte(' ')
		}
		for _, child := range node.GetChildren() {
			walk(child)
		}
	}
	walk(group)
	return b.String()
}
