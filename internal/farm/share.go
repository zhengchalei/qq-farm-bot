package farm

import (
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
)

// Daily share rewards and the ShareReward activity ("快乐不独享" / "有福同享").
//
// ShareService handles three related flows:
//   - Farm daily gift share: CheckCanShare -> ReportShare(1, 42) -> ClaimShareReward(true).
//   - Ranch daily share: share_id=102, doc_id=2101, with RanchReportShare and
//     RanchClaimShareReward carrying map<int64, RanchShareInfo> status.
//   - ShareReward activity: Operate cmds 70 (share), 74 (claim daily), 71 (claim milestones).
//     The activity node is discovered from ActivityService.List instead of hardcoding a rerun id.

const (
	dailyShareSource int32 = 1
	dailyShareScene  int32 = 42

	ranchShareID    int64 = 102
	ranchShareDocID int64 = 2101

	shareRewardShareCmd      int64 = 70
	shareRewardMilestonesCmd int64 = 71
	shareRewardDailyCmd      int64 = 74
	// winterWishShareActivityID is the "有福同享" node for 雪乡围炉 (1.18.3.29+). Its share
	// operation requires an item_uid/item_id gift link; sending an empty share body returns
	// 1034005 活动参数错误.
	winterWishShareActivityID int64 = 2026122204

	shareCheckRetryInterval = 10 * time.Minute
	shareRewardCheckGap     = 5 * time.Minute
	shareRewardBackoff      = 10 * time.Minute
)

// CheckCanShare returns whether the daily share entry is currently available.
func CheckCanShare(c *gateway.Client) (*pb.CheckCanShareReply, error) {
	reply := &pb.CheckCanShareReply{}
	if err := call(c, ShareService, "CheckCanShare", &pb.CheckCanShareRequest{}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// ReportDailyShare reports the farm daily gift share (source=1, scene=42).
func ReportDailyShare(c *gateway.Client) (*pb.ReportShareReply, error) {
	req := &pb.ReportShareRequest{Field_1: dailyShareSource, Field_4: dailyShareScene}
	reply := &pb.ReportShareReply{}
	if err := call(c, ShareService, "ReportShare", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// ClaimDailyShareReward claims the farm daily share gift.
func ClaimDailyShareReward(c *gateway.Client) (*pb.ClaimShareRewardReply, error) {
	reply := &pb.ClaimShareRewardReply{}
	req := &pb.ClaimShareRewardRequest{Field_1: true}
	if err := call(c, ShareService, "ClaimShareReward", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// ReportRanchShare reports the ranch daily share (share_id=102, doc_id=2101).
func ReportRanchShare(c *gateway.Client, shareID int64) (*pb.RanchReportShareReply, error) {
	req := &pb.RanchReportShareRequest{ShareId: shareID, DocId: ranchShareDocID}
	reply := &pb.RanchReportShareReply{}
	if err := call(c, ShareService, "ReportShare", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// ClaimRanchShareReward claims the ranch daily share reward.
func ClaimRanchShareReward(c *gateway.Client, shareID int64) (*pb.RanchClaimShareRewardReply, error) {
	req := &pb.RanchClaimShareRewardRequest{ShareId: shareID}
	reply := &pb.RanchClaimShareRewardReply{}
	if err := call(c, ShareService, "ClaimShareReward", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// maybeClaimDailyShare runs the farm daily share claim once per day with retry backoff.
func (a *Automation) maybeClaimDailyShare() {
	if !a.opts.DoDailyShare || a.client == nil {
		return
	}
	now := time.Now()
	day := activityDayKey(a.client.ServerNowSec())
	if a.dailyShareDay == day || (!a.dailyShareNext.IsZero() && now.Before(a.dailyShareNext)) {
		return
	}
	check, err := CheckCanShare(a.client)
	if err != nil {
		a.dailyShareNext = now.Add(shareCheckRetryInterval)
		a.logger.Debugf("每日分享：检查分享入口失败，稍后重试：%v", err)
		return
	}
	if !check.GetCanShare() {
		a.dailyShareNext = now.Add(shareCheckRetryInterval)
		a.logger.Debugf("每日分享：分享入口暂不可用")
		return
	}
	if _, err := ReportDailyShare(a.client); err != nil {
		a.dailyShareNext = now.Add(shareCheckRetryInterval)
		a.logger.Warnf("每日分享：上报分享失败，稍后重试：%v", err)
		return
	}
	reply, err := ClaimDailyShareReward(a.client)
	if err != nil {
		if isAlreadyClaimedErr(err) {
			a.dailyShareDay = day
			a.dailyShareNext = time.Time{}
			a.logger.Debugf("每日分享：今日分享礼包已领取")
			return
		}
		a.dailyShareNext = now.Add(shareCheckRetryInterval)
		a.logger.Warnf("每日分享：领取分享礼包失败，稍后重试：%v", err)
		return
	}
	a.dailyShareDay = day
	a.dailyShareNext = time.Time{}
	if text := a.formatTravelRewards(reply.GetItems()); text != "" {
		a.logger.Infof("每日分享：领取分享礼包 → %s", text)
	} else {
		a.logger.Infof("每日分享：领取分享礼包")
	}
}

// maybeClaimRanchShare runs the ranch daily share claim inside the ranch scene.
func (a *Automation) maybeClaimRanchShare() {
	if !a.opts.DoRanchShare || a.client == nil {
		return
	}
	now := time.Now()
	day := activityDayKey(a.client.ServerNowSec())
	if a.ranchShareDay == day || (!a.ranchShareNext.IsZero() && now.Before(a.ranchShareNext)) {
		return
	}
	check, err := CheckCanShare(a.client)
	if err != nil {
		a.ranchShareNext = now.Add(shareCheckRetryInterval)
		a.logger.Debugf("牧场分享：检查分享入口失败，稍后重试：%v", err)
		return
	}
	if !check.GetCanShare() {
		a.ranchShareNext = now.Add(shareCheckRetryInterval)
		a.logger.Debugf("牧场分享：分享入口暂不可用")
		return
	}
	report, err := ReportRanchShare(a.client, ranchShareID)
	if err != nil {
		a.ranchShareNext = now.Add(shareCheckRetryInterval)
		a.logger.Warnf("牧场分享：上报分享失败，稍后重试：%v", err)
		return
	}
	if info := report.GetShareInfos()[ranchShareID]; info != nil {
		if info.GetIsClaimed() {
			a.ranchShareDay = day
			a.ranchShareNext = time.Time{}
			a.logger.Debugf("牧场分享：今日分享礼包已领取")
			return
		}
		if info.GetShareCount() <= 0 {
			a.ranchShareNext = now.Add(shareCheckRetryInterval)
			a.logger.Debugf("牧场分享：服务端未确认分享状态，稍后重试")
			return
		}
	}
	reply, err := ClaimRanchShareReward(a.client, ranchShareID)
	if err != nil {
		if isAlreadyClaimedErr(err) {
			a.ranchShareDay = day
			a.ranchShareNext = time.Time{}
			a.logger.Debugf("牧场分享：今日分享礼包已领取")
			return
		}
		a.ranchShareNext = now.Add(shareCheckRetryInterval)
		a.logger.Warnf("牧场分享：领取分享礼包失败，稍后重试：%v", err)
		return
	}
	claimed := false
	if info := reply.GetShareInfos()[ranchShareID]; info != nil && info.GetIsClaimed() {
		claimed = true
	}
	if len(reply.GetRewards()) > 0 {
		claimed = true
	}
	if !claimed {
		a.ranchShareNext = now.Add(shareCheckRetryInterval)
		a.logger.Debugf("牧场分享：领取回包未确认，稍后重试")
		return
	}
	a.ranchShareDay = day
	a.ranchShareNext = time.Time{}
	if text := a.formatTravelRewards(reply.GetRewards()); text != "" {
		a.logger.Infof("牧场分享：领取分享礼包 → %s", text)
	} else {
		a.logger.Infof("牧场分享：领取分享礼包")
	}
}

// findShareRewardNode walks an activity tree for a ShareReward node, preferring an active
// window. It returns the matching node and the top-level group root id.
func findShareRewardNode(groups []*pb.ActivityNode, nowSec int64) (*pb.ActivityNode, int64) {
	var walk func(nodes []*pb.ActivityNode, rootID int64, activeMatch, anyMatch **pb.ActivityNode, activeRoot, anyRoot *int64)
	walk = func(nodes []*pb.ActivityNode, rootID int64, activeMatch, anyMatch **pb.ActivityNode, activeRoot, anyRoot *int64) {
		for _, node := range nodes {
			if node == nil {
				continue
			}
			rid := rootID
			if rid <= 0 && node.GetActivity() != nil {
				rid = node.GetActivity().GetId()
			}
			if node.GetShareReward() != nil {
				if *anyMatch == nil {
					*anyMatch = node
					*anyRoot = rid
				}
				if activityNodeActive(node.GetActivity(), nowSec) && *activeMatch == nil {
					*activeMatch = node
					*activeRoot = rid
				}
			}
			walk(node.GetChildren(), rid, activeMatch, anyMatch, activeRoot, anyRoot)
		}
	}
	var activeNode, anyNode *pb.ActivityNode
	var activeRootID, anyRootID int64
	walk(groups, 0, &activeNode, &anyNode, &activeRootID, &anyRootID)
	if activeNode != nil {
		return activeNode, activeRootID
	}
	return anyNode, anyRootID
}

// findNodeByActivityID recursively locates an activity node by id.
func findNodeByActivityID(node *pb.ActivityNode, id int64) *pb.ActivityNode {
	if node == nil {
		return nil
	}
	if info := node.GetActivity(); info != nil && info.GetId() == id {
		return node
	}
	for _, child := range node.GetChildren() {
		if found := findNodeByActivityID(child, id); found != nil {
			return found
		}
	}
	return nil
}

// shareRewardTitle returns a readable activity title for logs.
func shareRewardTitle(node *pb.ActivityNode) string {
	if node != nil && node.GetActivity() != nil {
		if title := strings.TrimSpace(node.GetActivity().GetTitle()); title != "" {
			return title
		}
	}
	return "分享活动"
}

// operateShareReward sends one ShareReward Operate request with the right parameter slot.
func (a *Automation) operateShareReward(activityID int64, cmd int64, req *pb.OperateRequest) (*pb.OperateReply, error) {
	if req == nil {
		req = &pb.OperateRequest{}
	}
	req.Id = activityID
	req.Cmd = cmd
	return OperateActivity(a.client, req)
}

// shareRewardItemLink is one gift-link summary from ActivityBodyShareReward.item_links
// (field 2, added in newer clients). The model keeps it in unknown fields because the local
// proto only models field 1.
type shareRewardItemLink struct {
	ItemID       int64
	ItemUID      int64
	ClaimedCount int32
	ClaimLimit   int32
}

// shareRewardItemLinks parses unknown field 2 (repeated item_links) from ActivityBodyShareReward.
func shareRewardItemLinks(body *pb.ActivityBodyShareReward) []shareRewardItemLink {
	if body == nil {
		return nil
	}
	raw := body.ProtoReflect().GetUnknown()
	links := []shareRewardItemLink{}
	for len(raw) > 0 {
		num, typ, n := protowire.ConsumeTag(raw)
		if n < 0 {
			break
		}
		raw = raw[n:]
		if num == 2 && typ == protowire.BytesType {
			payload, m := protowire.ConsumeBytes(raw)
			if m < 0 {
				break
			}
			raw = raw[m:]
			link := shareRewardItemLink{}
			sub := payload
			for len(sub) > 0 {
				snum, styp, sn := protowire.ConsumeTag(sub)
				if sn < 0 {
					break
				}
				sub = sub[sn:]
				if styp == protowire.VarintType {
					v, vm := protowire.ConsumeVarint(sub)
					if vm < 0 {
						break
					}
					sub = sub[vm:]
					switch snum {
					case 1:
						link.ItemID = int64(v)
					case 2:
						link.ItemUID = int64(v)
					case 3:
						link.ClaimedCount = int32(v)
					case 4:
						link.ClaimLimit = int32(v)
					}
					continue
				}
				vm := protowire.ConsumeFieldValue(snum, styp, sub)
				if vm < 0 {
					break
				}
				sub = sub[vm:]
			}
			links = append(links, link)
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, raw)
		if m < 0 {
			break
		}
		raw = raw[m:]
	}
	return links
}

// pickShareRewardLink selects an available gift link when the activity uses item-based shares.
func pickShareRewardLink(links []shareRewardItemLink) *shareRewardItemLink {
	for i := range links {
		link := &links[i]
		if link.ItemUID <= 0 {
			continue
		}
		if link.ClaimLimit <= 0 || link.ClaimedCount < link.ClaimLimit {
			return link
		}
	}
	return nil
}

// shareRewardRequiresGiftLink reports whether the first-share operation must carry an available
// item link. The 雪乡围炉 gift-share activity rejects an empty share body with code 1034005.
func shareRewardRequiresGiftLink(activityID int64, links []shareRewardItemLink) bool {
	return activityID == winterWishShareActivityID || len(links) > 0
}

// operateShareRewardShare sends the ShareReward share operation, including item_uid/item_id
// when the activity exposes gift links (wire-compatible with both old and new clients).
func (a *Automation) operateShareRewardShare(activityID int64, link *shareRewardItemLink) (*pb.OperateReply, error) {
	var body []byte
	body = protowire.AppendTag(body, 1, protowire.VarintType)
	body = protowire.AppendVarint(body, uint64(activityID))
	body = protowire.AppendTag(body, 2, protowire.VarintType)
	body = protowire.AppendVarint(body, uint64(shareRewardShareCmd))
	var sub []byte
	if link != nil {
		sub = protowire.AppendTag(sub, 1, protowire.VarintType)
		sub = protowire.AppendVarint(sub, uint64(link.ItemUID))
		sub = protowire.AppendTag(sub, 2, protowire.VarintType)
		sub = protowire.AppendVarint(sub, uint64(link.ItemID))
	}
	body = protowire.AppendTag(body, 153, protowire.BytesType)
	body = protowire.AppendBytes(body, sub)
	raw, _, err := a.client.Request(ActivityService, "Operate", body)
	if err != nil {
		return nil, err
	}
	reply := &pb.OperateReply{}
	if err := proto.Unmarshal(raw, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// maybeClaimShareReward auto-completes the active ShareReward activity: first/daily share,
// daily reward and milestone rewards.
func (a *Automation) maybeClaimShareReward() {
	if !a.opts.DoShareReward || a.client == nil {
		return
	}
	now := time.Now()
	if now.Before(a.shareRewardBackoff) || (!a.lastShareRewardCheck.IsZero() && now.Sub(a.lastShareRewardCheck) < shareRewardCheckGap) {
		return
	}
	a.lastShareRewardCheck = now
	list, err := ListActivities(a.client)
	if err != nil {
		a.shareRewardBackoff = now.Add(shareRewardBackoff)
		a.logger.Debugf("分享活动：读取活动列表失败，稍后重试：%v", err)
		return
	}
	nowSec := a.client.ServerNowSec()
	node, rootID := findShareRewardNode(list.GetGroups(), nowSec)
	if node == nil {
		a.logger.Debugf("分享活动：当前没有进行中的分享活动")
		return
	}
	activityID := node.GetActivity().GetId()
	if node.GetShareReward() == nil || node.GetShareReward().GetSummary() == nil || node.GetShareReward().GetSummary().GetDaily() == nil {
		if rootID > 0 {
			if fresh, gerr := GetActivityGroup(a.client, rootID, ""); gerr == nil && fresh != nil {
				if freshNode := findNodeByActivityID(fresh, activityID); freshNode != nil {
					node = freshNode
				}
			}
		}
	}
	summary := node.GetShareReward().GetSummary()
	if summary == nil || summary.GetDaily() == nil {
		a.logger.Debugf("分享活动：活动进度未返回，稍后重试")
		return
	}
	if !activityNodeActive(node.GetActivity(), nowSec) {
		a.logger.Debugf("分享活动：活动不在开放时间内")
		return
	}
	title := shareRewardTitle(node)
	// Reload the full group so item_links and the latest daily flags are always fresh; List
	// payloads can carry summary without item_links.
	reloadNode := func() {
		if rootID <= 0 {
			return
		}
		fresh, gerr := GetActivityGroup(a.client, rootID, "")
		if gerr != nil || fresh == nil {
			a.logger.Debugf("分享活动：刷新活动状态失败：%v", gerr)
			return
		}
		freshNode := findNodeByActivityID(fresh, activityID)
		if freshNode == nil || freshNode.GetShareReward() == nil || freshNode.GetShareReward().GetSummary() == nil {
			return
		}
		node = freshNode
		summary = freshNode.GetShareReward().GetSummary()
	}
	reloadNode()
	reload := func() *pb.ShareRewardSummary {
		if rootID <= 0 {
			return summary
		}
		fresh, gerr := GetActivityGroup(a.client, rootID, "")
		if gerr != nil || fresh == nil {
			a.logger.Debugf("分享活动：刷新活动状态失败：%v", gerr)
			return nil
		}
		freshNode := findNodeByActivityID(fresh, activityID)
		if freshNode == nil || freshNode.GetShareReward() == nil || freshNode.GetShareReward().GetSummary() == nil {
			return nil
		}
		node = freshNode
		return freshNode.GetShareReward().GetSummary()
	}

	daily := summary.GetDaily()
	// 1. First share of the day.
	if !daily.GetFirstShareAwarded() {
		links := shareRewardItemLinks(node.GetShareReward())
		link := pickShareRewardLink(links)
		if shareRewardRequiresGiftLink(activityID, links) && link == nil {
			// No available gift link (for 雪乡围炉, one is granted per 50 wish tickets).
			// Sharing without item_uid/item_id would be rejected as 1034005 活动参数错误.
			a.logger.Debugf("分享活动：%s 暂无可分享的礼包，跳过首次分享", title)
		} else {
			reply, serr := a.operateShareRewardShare(activityID, link)
			if serr != nil {
				a.shareRewardBackoff = now.Add(shareRewardBackoff)
				a.logger.Warnf("分享活动：%s 首次分享失败：%v", title, serr)
			} else {
				score := int32(0)
				if r := reply.GetShareRewardShare(); r != nil {
					score = r.GetGrantedScore()
				}
				if score > 0 {
					a.logger.Infof("分享活动：%s 首次分享成功（+%d 快乐值）", title, score)
				} else {
					a.logger.Infof("分享活动：%s 首次分享成功", title)
				}
				time.Sleep(taskStepDelay)
				if refreshed := reload(); refreshed != nil {
					summary = refreshed
					daily = summary.GetDaily()
				}
			}
		}
	}
	// 2. Daily reward.
	if summary.GetDaily() != nil && !summary.GetDaily().GetDailyRewardClaimed() {
		reply, derr := a.operateShareReward(activityID, shareRewardDailyCmd, &pb.OperateRequest{ShareRewardClaimDaily: &pb.ShareRewardClaimDailyReq{}})
		if derr != nil {
			a.shareRewardBackoff = now.Add(shareRewardBackoff)
			a.logger.Warnf("分享活动：%s 领取每日奖励失败：%v", title, derr)
		} else {
			items := []*pb.Item{}
			score := int32(0)
			if r := reply.GetShareRewardClaimDaily(); r != nil {
				items = r.GetRewards()
				score = r.GetGrantedScore()
			}
			rewardText := a.formatTravelRewards(items)
			if rewardText != "" && score > 0 {
				a.logger.Infof("分享活动：%s 领取每日奖励（+%d 快乐值）→ %s", title, score, rewardText)
			} else if rewardText != "" {
				a.logger.Infof("分享活动：%s 领取每日奖励 → %s", title, rewardText)
			} else if score > 0 {
				a.logger.Infof("分享活动：%s 领取每日奖励（+%d 快乐值）", title, score)
			} else {
				a.logger.Infof("分享活动：%s 领取每日奖励", title)
			}
			time.Sleep(taskStepDelay)
			if refreshed := reload(); refreshed != nil {
				summary = refreshed
			}
		}
	}
	// 3. Claimable milestone tiers (state 2 = claimable).
	claimable := false
	for _, tier := range summary.GetMilestones() {
		if tier != nil && tier.GetState() == 2 {
			claimable = true
			break
		}
	}
	if claimable {
		reply, merr := a.operateShareReward(activityID, shareRewardMilestonesCmd, &pb.OperateRequest{ShareRewardClaimMilestones: &pb.ShareRewardClaimMilestonesReq{}})
		if merr != nil {
			a.shareRewardBackoff = now.Add(shareRewardBackoff)
			a.logger.Warnf("分享活动：%s 领取档位奖励失败：%v", title, merr)
		} else {
			r := reply.GetShareRewardClaimMilestones()
			text := ""
			tiers := 0
			if r != nil {
				tiers = len(r.GetClaimedTierIds())
				text = a.formatTravelRewards(r.GetRewards())
			}
			if text != "" {
				a.logger.Infof("分享活动：%s 领取 %d 档奖励 → %s", title, tiers, text)
			} else if tiers > 0 {
				a.logger.Infof("分享活动：%s 领取 %d 档奖励", title, tiers)
			} else {
				a.logger.Infof("分享活动：%s 领取档位奖励", title)
			}
		}
	}
}
