package farm

import (
	"fmt"
	"strings"
	"time"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
)

// Activity automation for the QingMei ("琼酿换万金" / "青酿换万金") rerun. The event is
// rerun with fresh date-based ids (root, root+1 claim node, root+2 wine node), so the seed
// claim node is discovered from ActivityService.List each day rather than hardcoded. The
// claim is a daily reward of Qingmei seeds that the planting loop then sows first.

const (
	// ActivityService is the game RPC service that hosts activity groups and operations.
	ActivityService = "gamepb.activitypb.ActivityService"

	// QingmeiSeedID is the seed item granted by the QingMei daily seed claim; the 2026-12-18
	// "琼酿换万金" rerun grants 黑布林种子 (item 20017).
	QingmeiSeedID = 20017

	// qingmeiClaimCmd/qingmeiQueryCmd/qingmeiClaimGrantID mirror the official client on the
	// daily-seed child node (2026121701): query = Operate{id, cmd: 7}, claim = Operate{id,
	// cmd: 4, field103: {grant_id: 5}}. Already-claimed is error code 1034014.
	qingmeiClaimCmd     = 4
	activityQueryCmd    = 7
	qingmeiClaimGrantID = 5

	// activityClaimRetry throttles List/Operate retries after transient failures or while no
	// seed-claim activity is running, so the patrol loop never spams the activity service.
	activityClaimRetry = 10 * time.Minute
)

// cstZone is the game server's daily reset timezone (UTC+8) used for once-per-day claims.
var cstZone = time.FixedZone("CST", 8*3600)

// qingmeiMarkers identify the QingMei activity group in List/GetGroup responses. The
// payload uid is stable across reruns while titles change between 青酿 and 琼酿 variants.
var qingmeiMarkers = []string{"qingmeiactivity", "琼酿", "青酿", "青梅"}

// ListActivities returns the active activity groups and their window metadata.
func ListActivities(c *gateway.Client) (*pb.ListReply, error) {
	reply := &pb.ListReply{}
	if err := call(c, ActivityService, "List", &pb.ListRequest{GameSceneId: 1}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// GetActivityGroup fetches one activity group node (root and children) by id and optional uid.
func GetActivityGroup(c *gateway.Client, id int64, uid string) (*pb.ActivityNode, error) {
	reply := &pb.GetGroupReply{}
	if err := call(c, ActivityService, "GetGroup", &pb.GetGroupRequest{Id: id, Uid: uid}, reply); err != nil {
		return nil, err
	}
	return reply.GetGroup(), nil
}

// OperateActivity sends one activity operation (claim, draw, shop, ...) and returns the reply.
func OperateActivity(c *gateway.Client, req *pb.OperateRequest) (*pb.OperateReply, error) {
	reply := &pb.OperateReply{}
	if err := call(c, ActivityService, "Operate", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// activityNodeMatchesQingmei reports whether the node's own title/payload identifies QingMei.
func activityNodeMatchesQingmei(node *pb.ActivityNode) bool {
	if node == nil || node.GetActivity() == nil {
		return false
	}
	text := strings.ToLower(node.GetActivity().GetTitle() + " " + node.GetActivity().GetPayload())
	for _, marker := range qingmeiMarkers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// subtreeMatchesQingmei walks a node and its children looking for the QingMei marker.
func subtreeMatchesQingmei(node *pb.ActivityNode) bool {
	if node == nil {
		return false
	}
	if activityNodeMatchesQingmei(node) {
		return true
	}
	for _, child := range node.GetChildren() {
		if subtreeMatchesQingmei(child) {
			return true
		}
	}
	return false
}

// findQingmeiRootNode returns the top-level activity group that hosts the QingMei event.
func findQingmeiRootNode(groups []*pb.ActivityNode) *pb.ActivityNode {
	for _, group := range groups {
		if subtreeMatchesQingmei(group) {
			return group
		}
	}
	return nil
}

// findQingmeiClaimNode locates the direct child that handles the daily seed claim. Reruns
// keep the claim node as type 4 and assign it root id + 1; either hint is enough.
func findQingmeiClaimNode(group *pb.ActivityNode, rootID int64) *pb.ActivityNode {
	if group == nil {
		return nil
	}
	var byID *pb.ActivityNode
	for _, child := range group.GetChildren() {
		info := child.GetActivity()
		if info == nil {
			continue
		}
		if info.GetType() == 4 {
			return child
		}
		if info.GetId() == rootID+1 {
			byID = child
		}
	}
	return byID
}

// activityNodeActive reports whether nowSec falls inside the node's optional time window.
func activityNodeActive(info *pb.ActivityInfo, nowSec int64) bool {
	if info == nil {
		return false
	}
	start := NormalizeTimeSec(info.GetStartTime())
	end := NormalizeTimeSec(info.GetEndTime())
	if start > 0 && nowSec < start {
		return false
	}
	if end > 0 && nowSec > end {
		return false
	}
	return true
}

// activityDayKey returns the CST calendar day used to gate the once-per-day seed claim.
func activityDayKey(nowSec int64) string {
	if nowSec <= 0 {
		nowSec = time.Now().Unix()
	}
	return time.Unix(nowSec, 0).In(cstZone).Format("2006-01-02")
}

// isAlreadyClaimedErr recognizes the server's "already claimed today" rejection, which is
// the normal response on the first patrol after a restart or a manual claim.
func isAlreadyClaimedErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, hint := range []string{"已领取", "已经领取", "重复领取", "already", "1034014", "1009001"} {
		if strings.Contains(msg, hint) {
			return true
		}
	}
	return false
}

// bagCount returns the total count of one item across bag stacks, or -1 when reading fails.
func (a *Automation) bagCount(itemID int64) int64 {
	bag, err := GetBag(a.client)
	if err != nil || bag == nil || bag.GetItemBag() == nil {
		return -1
	}
	var total int64
	for _, item := range bag.GetItemBag().GetItems() {
		if item != nil && item.GetId() == itemID && item.GetCount() > 0 {
			total += item.GetCount()
		}
	}
	return total
}

// maybeClaimActivitySeeds checks the active activity list once per CST day and claims the
// QingMei seeds when the claim node is open. Successful or already-claimed results mark the
// day done; transient failures and missing activities retry after activityClaimRetry.
func (a *Automation) maybeClaimActivitySeeds(actions *[]string) {
	if !a.opts.DoActivitySeed || a.client == nil {
		return
	}
	nowSec := a.client.ServerNowSec()
	day := activityDayKey(nowSec)
	if a.activityClaimDay == day {
		return
	}
	now := time.Now()
	if !a.activityNextCheck.IsZero() && now.Before(a.activityNextCheck) {
		return
	}
	a.activityNextCheck = now.Add(activityClaimRetry)

	list, err := ListActivities(a.client)
	if err != nil {
		a.logger.Warnf("活动领种：读取活动列表失败，%d 分钟后重试：%v", int(activityClaimRetry.Minutes()), err)
		return
	}
	root := findQingmeiRootNode(list.GetGroups())
	if root == nil || root.GetActivity() == nil {
		a.logger.Debugf("活动领种：当前没有可领取种子的活动")
		return
	}
	rootID := root.GetActivity().GetId()

	// Refresh the group so child nodes carry fresh statuses; fall back to the list node.
	group := root
	if fresh, gerr := GetActivityGroup(a.client, rootID, ""); gerr != nil {
		a.logger.Debugf("活动领种：GetGroup(%d) 失败，沿用列表数据：%v", rootID, gerr)
	} else if fresh != nil && fresh.GetActivity() != nil {
		group = fresh
	}
	claim := findQingmeiClaimNode(group, rootID)
	if claim == nil || claim.GetActivity() == nil {
		a.logger.Warnf("活动领种：活动 %d 缺少领种节点", rootID)
		return
	}
	if !activityNodeActive(group.GetActivity(), nowSec) || !activityNodeActive(claim.GetActivity(), nowSec) {
		a.logger.Debugf("活动领种：活动 %d 不在领取时间内", rootID)
		return
	}
	title := group.GetActivity().GetTitle()
	if title == "" {
		title = claim.GetActivity().GetTitle()
	}
	claimID := claim.GetActivity().GetId()
	seedName := a.store.ItemName(QingmeiSeedID)

	// Query the daily seed node first: data.qingmei_daily_seed.claimed is authoritative.
	if queryReply, qerr := OperateActivity(a.client, &pb.OperateRequest{Id: claimID, Cmd: activityQueryCmd}); qerr == nil {
		if daily := queryReply.GetData().GetQingmeiDailySeed(); daily != nil && daily.GetClaimed() {
			a.activityClaimDay = day
			a.activityNextCheck = time.Time{}
			a.logger.Debugf("活动领种：今日%s已领取", seedName)
			return
		}
	} else {
		a.logger.Debugf("活动领种：查询每日种子状态失败，仍尝试领取：%v", qerr)
	}

	before := a.bagCount(QingmeiSeedID)
	reply, err := OperateActivity(a.client, &pb.OperateRequest{
		Id:               claimID,
		Cmd:              qingmeiClaimCmd,
		QingmeiDailySeed: &pb.QingMeiDailySeedParams{GrantId: qingmeiClaimGrantID},
	})
	if err != nil {
		if isAlreadyClaimedErr(err) {
			a.activityClaimDay = day
			a.activityNextCheck = time.Time{}
			a.logger.Debugf("活动领种：今日%s已领取", seedName)
			return
		}
		a.logger.Warnf("活动领种：领取%s失败，%d 分钟后重试：%v", seedName, int(activityClaimRetry.Minutes()), err)
		return
	}

	rewards := reply.GetRewards()
	claimed := int64(0)
	details := make([]string, 0, len(rewards))
	for _, item := range rewards {
		if item == nil || item.GetId() <= 0 || item.GetCount() <= 0 {
			continue
		}
		if item.GetId() == QingmeiSeedID {
			claimed += item.GetCount()
		}
		details = append(details, fmt.Sprintf("%s x%d", a.store.ItemName(item.GetId()), item.GetCount()))
	}
	if claimed <= 0 && before >= 0 {
		if after := a.bagCount(QingmeiSeedID); after > before {
			claimed = after - before
		}
	}
	if len(rewards) == 0 && claimed <= 0 {
		a.logger.Warnf("活动领种：领取%s回复缺少奖励明细（id=%d cmd=%d），稍后重试", seedName, reply.GetId(), reply.GetCmd())
		return
	}

	a.activityClaimDay = day
	a.activityNextCheck = time.Time{}
	if claimed > 0 {
		*actions = append(*actions, fmt.Sprintf("领%sx%d", seedName, claimed))
		if len(details) > 0 {
			a.logger.Infof("活动领种：%s 领取%s x%d（%s）", title, seedName, claimed, strings.Join(details, "、"))
		} else {
			a.logger.Infof("活动领种：%s 领取%s x%d", title, seedName, claimed)
		}
	} else {
		*actions = append(*actions, "领活动种子")
		a.logger.Infof("活动领种：%s 领取奖励（%s）", title, strings.Join(details, "、"))
	}
}
