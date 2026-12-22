package farm

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"qqfarm/internal/pb"
)

// QingMei wine automation for the 2026-12-18 rerun "琼酿换万金". The event keeps the QingMei
// protocol slots but changes the ids and flow: the daily-seed node (root+1) grants 黑布林种子
// 20017 via operate_type=4, and the brew node (root+2) supports operate_type 7/14/15/16:
// query state, start brew with 黑布林 (40017) stack uid/count pairs, continue up to three
// rounds, then share-report and settle at the 1.5x shared mode to receive 金豆豆 (1005).

const (
	// QingmeiFruitID is the 黑布林 fruit consumed by the brew (item 40017).
	QingmeiFruitID = 40017

	ShareService = "gamepb.sharepb.ShareService"

	qingmeiQueryCmd    = 7
	qingmeiStartCmd    = 14
	qingmeiContinueCmd = 15
	qingmeiSettleCmd   = 16

	qingmeiMaxRounds        = 3
	qingmeiSettleModeShared = 2
	qingmeiShareSource      = 32
	qingmeiShareScene       = 216
	qingmeiRewardItemID     = 1005

	qingmeiWineStepDelay = 800 * time.Millisecond
	qingmeiWineCheckGap  = 60 * time.Second
	qingmeiWineBackoff   = 10 * time.Minute
)

// findQingmeiWineNode locates the child node that owns the brew operations. The node carries
// the QingMeiActivity payload uid and type 12; reruns keep it at root id + 2.
func findQingmeiWineNode(group *pb.ActivityNode, rootID int64) *pb.ActivityNode {
	if group == nil {
		return nil
	}
	var byID *pb.ActivityNode
	for _, child := range group.GetChildren() {
		info := child.GetActivity()
		if info == nil {
			continue
		}
		if info.GetType() == 12 || strings.Contains(strings.ToLower(info.GetPayload()), "qingmeiactivity") {
			return child
		}
		if info.GetId() == rootID+2 {
			byID = child
		}
	}
	return byID
}

// selectQingmeiWineIngredients picks all 黑布林 stacks in the bag as {uid, count} pairs for
// the start-brew request, ordered by uid for stable logs and requests.
func selectQingmeiWineIngredients(items []*pb.Item) ([]*pb.QingMeiIngredient, int64) {
	stacks := make([]*pb.QingMeiIngredient, 0, len(items))
	total := int64(0)
	for _, item := range items {
		if item == nil || item.GetId() != QingmeiFruitID || item.GetUid() <= 0 || item.GetCount() <= 0 {
			continue
		}
		stacks = append(stacks, &pb.QingMeiIngredient{Uid: item.GetUid(), Count: item.GetCount()})
		total += item.GetCount()
	}
	sort.SliceStable(stacks, func(i, j int) bool { return stacks[i].GetUid() < stacks[j].GetUid() })
	return stacks, total
}

// qingmeiWineIngredients reads the bag and returns the brew inputs plus total fruit count.
func (a *Automation) qingmeiWineIngredients() ([]*pb.QingMeiIngredient, int64, error) {
	bag, err := GetBag(a.client)
	if err != nil {
		return nil, 0, err
	}
	if bag == nil || bag.GetItemBag() == nil {
		return nil, 0, nil
	}
	mats, total := selectQingmeiWineIngredients(bag.GetItemBag().GetItems())
	return mats, total, nil
}

// qingmeiWineState extracts brew state and quote from an OperateReply; the quote may appear
// either at the top level (field 114) or inside data.qingmei_quote.
func qingmeiWineState(reply *pb.OperateReply) (*pb.QingMeiBrewData, *pb.QingMeiQuote) {
	if reply == nil {
		return nil, nil
	}
	brew := reply.GetData().GetQingmeiBrew()
	quote := reply.GetQingmeiQuote()
	if quote == nil {
		quote = reply.GetData().GetQingmeiQuote()
	}
	return brew, quote
}

// reportQingmeiShare reports the activity share (source=32, scene=216) that enables the 1.5x
// shared settlement mode. Failures are logged at debug and never block the settlement call.
func (a *Automation) reportQingmeiShare() {
	req := &pb.ReportShareRequest{Field_1: qingmeiShareSource, Field_4: qingmeiShareScene}
	if err := call(a.client, ShareService, "ReportShare", req, &pb.ReportShareReply{}); err != nil {
		a.logger.Debugf("琼酿：分享上报失败（继续出售）：%v", err)
	}
	time.Sleep(pushDebounce)
}

// settleQingmeiWine reports the share and sells the finished brew at the shared 1.5x mode.
func (a *Automation) settleQingmeiWine(wineID int64) error {
	a.reportQingmeiShare()
	reply, err := OperateActivity(a.client, &pb.OperateRequest{
		Id:                wineID,
		Cmd:               qingmeiSettleCmd,
		QingmeiBrewSettle: &pb.QingMeiSettleParams{SettlementMode: qingmeiSettleModeShared},
	})
	if err != nil {
		return fmt.Errorf("出售失败：%w", err)
	}
	settlement := reply.GetQingmeiSettlement()
	gold := int64(0)
	rewardItem := &pb.Item{}
	if settlement != nil {
		gold = settlement.GetTotalGold()
		if settlement.GetReward() != nil {
			rewardItem = settlement.GetReward()
		}
	}
	if gold <= 0 && rewardItem.GetCount() > 0 {
		gold = rewardItem.GetCount()
	}
	if gold <= 0 {
		for _, item := range reply.GetRewards() {
			if item == nil {
				continue
			}
			if gold <= 0 {
				gold = item.GetCount()
				rewardItem = item
			}
		}
	}
	if settlement == nil && len(reply.GetRewards()) == 0 {
		return fmt.Errorf("出售回复缺少结算结果（activity_id=%d）", wineID)
	}
	rewardID := rewardItem.GetId()
	if rewardID <= 0 {
		rewardID = qingmeiRewardItemID
	}
	a.logger.Infof("琼酿：分享出售成功（1.5倍），获得 %d %s", gold, a.store.ItemName(rewardID))
	return nil
}

// queryQingmeiBrew reads the authoritative brew state and quote (operate_type=7).
func (a *Automation) queryQingmeiBrew(wineID int64) (*pb.QingMeiBrewData, *pb.QingMeiQuote, error) {
	reply, err := OperateActivity(a.client, &pb.OperateRequest{Id: wineID, Cmd: qingmeiQueryCmd})
	if err != nil {
		return nil, nil, err
	}
	brew, quote := qingmeiWineState(reply)
	return brew, quote, nil
}

// brewFinished reports whether the server marks the brew complete. Intermediate quote_totals
// can be populated before the final round, so only the finished flag unlocks settlement
// (settling early is rejected with 1034035 "尚未完成，不可领取").
func brewFinished(brew *pb.QingMeiBrewData) bool {
	return brew != nil && brew.GetFinished()
}

// finishQingmeiBrew continues the brew until the server marks it finished or publishes a
// settlement quote, then sells. It refreshes the authoritative brew state after each round
// instead of trusting a local round counter, and caps the loop defensively.
func (a *Automation) finishQingmeiBrew(wineID int64, brew *pb.QingMeiBrewData, quote *pb.QingMeiQuote) error {
	if brew == nil {
		brew = &pb.QingMeiBrewData{}
	}
	const maxContinueAttempts = 12
	for attempt := 0; attempt < maxContinueAttempts && !brewFinished(brew); attempt++ {
		time.Sleep(qingmeiWineStepDelay)
		reply, err := OperateActivity(a.client, &pb.OperateRequest{
			Id:                  wineID,
			Cmd:                 qingmeiContinueCmd,
			QingmeiBrewContinue: &pb.QingMeiContinueParams{},
		})
		if err != nil {
			// A rejected continue can mean the brew already reached its final state; verify
			// via query before giving up.
			if fresh, freshQuote, qerr := a.queryQingmeiBrew(wineID); qerr == nil {
				if fresh != nil {
					brew = fresh
				}
				if freshQuote != nil {
					quote = freshQuote
				}
				if brewFinished(brew) {
					break
				}
			}
			return fmt.Errorf("继续酿造失败：%w", err)
		}
		newBrew, newQuote := qingmeiWineState(reply)
		if newQuote != nil {
			quote = newQuote
		}
		if newBrew != nil {
			brew = newBrew
		}
		if !brewFinished(brew) {
			if fresh, freshQuote, qerr := a.queryQingmeiBrew(wineID); qerr == nil {
				if fresh != nil {
					brew = fresh
				}
				if freshQuote != nil {
					quote = freshQuote
				}
			}
		}
	}
	if !brewFinished(brew) {
		return fmt.Errorf("酿造未完成（第 %d 轮，服务器尚未给出结算报价）", brew.GetCurrentRound())
	}
	time.Sleep(qingmeiWineStepDelay)
	return a.settleQingmeiWine(wineID)
}

// maybeBrewAndSellWine runs at most once per check interval. It reads the brew state first so
// a brew left mid-way (or finished but unsold) is finished and sold even without new fruit.
func (a *Automation) maybeBrewAndSellWine() {
	if !a.opts.DoQingmeiWine || a.client == nil {
		return
	}
	now := time.Now()
	if now.Before(a.wineBackoffUntil) || now.Sub(a.lastWineCheck) < qingmeiWineCheckGap {
		return
	}
	a.lastWineCheck = now

	list, err := ListActivities(a.client)
	if err != nil {
		a.wineBackoffUntil = now.Add(qingmeiWineBackoff)
		a.logger.Warnf("琼酿：读取活动列表失败，%d 分钟后重试：%v", int(qingmeiWineBackoff.Minutes()), err)
		return
	}
	root := findQingmeiRootNode(list.GetGroups())
	if root == nil || root.GetActivity() == nil {
		a.logger.Debugf("琼酿：当前没有进行中的活动")
		return
	}
	rootID := root.GetActivity().GetId()
	group := root
	if fresh, gerr := GetActivityGroup(a.client, rootID, ""); gerr == nil && fresh != nil && fresh.GetActivity() != nil {
		group = fresh
	}
	wine := findQingmeiWineNode(group, rootID)
	if wine == nil || wine.GetActivity() == nil || !activityNodeActive(wine.GetActivity(), a.client.ServerNowSec()) {
		a.logger.Debugf("琼酿：活动 %d 当前不在可酿造时间", rootID)
		return
	}
	wineID := wine.GetActivity().GetId()

	reply, err := OperateActivity(a.client, &pb.OperateRequest{Id: wineID, Cmd: qingmeiQueryCmd})
	if err != nil {
		a.wineBackoffUntil = now.Add(qingmeiWineBackoff)
		a.logger.Warnf("琼酿：查询酿造状态失败，%d 分钟后重试：%v", int(qingmeiWineBackoff.Minutes()), err)
		return
	}
	brew, quote := qingmeiWineState(reply)
	if brew == nil {
		brew = &pb.QingMeiBrewData{}
	}
	started := brew.GetBaseGold() > 0 || brew.GetCurrentRound() > 0 || brew.GetFinished() || len(brew.GetQuoteTotals()) > 0
	if !started {
		ingredients, total, ierr := a.qingmeiWineIngredients()
		if ierr != nil {
			a.wineBackoffUntil = now.Add(qingmeiWineBackoff)
			a.logger.Warnf("琼酿：读取背包失败，%d 分钟后重试：%v", int(qingmeiWineBackoff.Minutes()), ierr)
			return
		}
		if len(ingredients) == 0 {
			a.logger.Debugf("琼酿：背包里暂时没有黑布林，等待收获后自动酿造")
			return
		}
		startReply, serr := OperateActivity(a.client, &pb.OperateRequest{
			Id:               wineID,
			Cmd:              qingmeiStartCmd,
			QingmeiBrewStart: &pb.QingMeiStartParams{Ingredients: ingredients},
		})
		if serr != nil {
			a.wineBackoffUntil = now.Add(qingmeiWineBackoff)
			a.logger.Warnf("琼酿：开始酿造失败，%d 分钟后重试：%v", int(qingmeiWineBackoff.Minutes()), serr)
			return
		}
		brew, quote = qingmeiWineState(startReply)
		if brew == nil {
			base := startReply.GetQingmeiBrewStarted().GetBaseGold()
			if base <= 0 {
				base = 1
			}
			brew = &pb.QingMeiBrewData{BaseGold: base, MaxRounds: qingmeiMaxRounds}
		}
		a.logger.Infof("琼酿：开始酿造，投入黑布林 x%d（%d 堆）", total, len(ingredients))
		time.Sleep(qingmeiWineStepDelay)
	}
	if ferr := a.finishQingmeiBrew(wineID, brew, quote); ferr != nil {
		a.wineBackoffUntil = now.Add(qingmeiWineBackoff)
		a.logger.Warnf("琼酿：精酿/出售失败，%d 分钟后重试：%v", int(qingmeiWineBackoff.Minutes()), ferr)
		return
	}
	a.wineBackoffUntil = time.Time{}
}
