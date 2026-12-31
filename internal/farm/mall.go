package farm

import (
	"fmt"
	"strings"
	"time"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
)

// Daily mall automation:
//   - Farm mall slot 1 free daily gifts (is_free, zero price, available once per day).
//   - Ranch mall slot 6 "每日福利" free daily gift (queried/claimed in the ranch scene).
//   - Activity shop (slots 5/1, manual-open flag) daily 黑布林点券礼包: 60 点券 for 12 黑布林
//     seeds (item 20017), purchased once per CST day while the offer is available.

const (
	MallService = "gamepb.mallpb.MallService"

	farmMallSlot      int32 = 1
	ranchMallSlot     int32 = 6
	activityMallSlot  int32 = 5
	farmSceneMallID   int32 = 1
	ranchSceneMallID  int32 = 2
	couponCurrencyID  int64 = 1002
	mallRetryInterval       = 10 * time.Minute
	mallStepDelay           = 300 * time.Millisecond
)

// GetMallGoods reads a mall slot list. Farm/ranch daily gifts and activity packs share the
// official MallGoods layout; the manual-open flag is used by activity shop tabs.
func GetMallGoods(c *gateway.Client, slotType int32, manualOpen bool, sceneID int32) ([]*pb.MallGoods, error) {
	reply := &pb.GetMallListBySlotTypeResponse{}
	req := &pb.GetMallListBySlotTypeRequest{
		SlotType: slotType, IsManualOpen: manualOpen, GlobalSceneId: sceneID,
	}
	if err := call(c, MallService, "GetMallListBySlotType", req, reply); err != nil {
		return nil, err
	}
	return reply.GetGoodsList(), nil
}

// GetMallProfiles reads the scene's mall tabs (mall_type values map to slot types).
func GetMallProfiles(c *gateway.Client, sceneID int32) ([]*pb.MallProfile, error) {
	reply := &pb.GetMallProfilesReply{}
	req := &pb.GetMallProfilesRequest{GlobalSceneId: sceneID}
	if err := call(c, MallService, "GetMallProfiles", req, reply); err != nil {
		return nil, err
	}
	return reply.GetMallProfiles(), nil
}

// restaurantMallSlotType maps a mall profile's mall_type to the restaurant slot type.
func restaurantMallSlotType(mallType int32) int32 {
	switch mallType {
	case 8, 1, 6:
		return 8
	case 9, 5, 7:
		return 9
	default:
		return 0
	}
}

// restaurantMallSlots returns unique restaurant mall slots from profiles, defaulting to 8/9.
func restaurantMallSlots(profiles []*pb.MallProfile) []int32 {
	seen := map[int32]bool{}
	out := make([]int32, 0, 2)
	for _, p := range profiles {
		if p == nil {
			continue
		}
		slot := restaurantMallSlotType(p.GetMallType())
		if slot == 0 || seen[slot] {
			continue
		}
		seen[slot] = true
		out = append(out, slot)
	}
	if len(out) == 0 {
		return []int32{8, 9}
	}
	return out
}

// restaurantFreeDailyGifts extends freeDailyGifts with share-ready opening-share gifts
// (share_only with share_status=2).
func restaurantFreeDailyGifts(goods []*pb.MallGoods) []*pb.MallGoods {
	out := freeDailyGifts(goods)
	seen := map[int64]bool{}
	for _, g := range out {
		seen[g.GetGoodsId()] = true
	}
	for _, g := range goods {
		if g == nil || g.GetGoodsId() <= 0 || seen[g.GetGoodsId()] {
			continue
		}
		share := g.GetShare()
		if share == nil || !share.GetShareOnly() || share.GetShareStatus() != 2 {
			continue
		}
		if !g.GetIsFree() || g.GetAdOnly() || g.GetIsOwned() || len(g.GetRewardItems()) == 0 {
			continue
		}
		if price := g.GetPrice(); price != nil && price.GetCount() != 0 {
			continue
		}
		if g.GetDiscountPrice() != 0 || purchaseLimitExhausted(g.GetPurchaseLimit()) {
			continue
		}
		seen[g.GetGoodsId()] = true
		out = append(out, g)
	}
	return out
}

// PurchaseMallGoods buys count units of one mall goods entry.
func PurchaseMallGoods(c *gateway.Client, goodsID, count int64) (*pb.PurchaseResponse, error) {
	reply := &pb.PurchaseResponse{}
	req := &pb.PurchaseRequest{GoodsId: goodsID, Count: count}
	if err := call(c, MallService, "Purchase", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// purchaseLimitExhausted reports whether a purchase limit has no remaining quota. A nil or
// unlimited limit is treated as not exhausted.
func purchaseLimitExhausted(limit *pb.PurchaseLimit) bool {
	if limit == nil {
		return false
	}
	return limit.GetLimitCount() > 0 && limit.GetBoughtCount() >= limit.GetLimitCount()
}

// isFreeDailyGift reports whether a mall entry is a claimable free daily gift.
func isFreeDailyGift(goods *pb.MallGoods) bool {
	if goods == nil || goods.GetGoodsId() <= 0 || !goods.GetIsFree() || goods.GetAdOnly() || goods.GetIsOwned() {
		return false
	}
	if goods.GetShare() != nil && goods.GetShare().GetShareOnly() {
		return false
	}
	// Proto3 omits a zero-valued price message, so a free gift may have price == nil.
	if price := goods.GetPrice(); price != nil && price.GetCount() != 0 {
		return false
	}
	if !goods.GetIsAvailable() || purchaseLimitExhausted(goods.GetPurchaseLimit()) {
		return false
	}
	return len(goods.GetRewardItems()) > 0
}

// freeDailyGifts filters claimable free daily gifts from a mall list.
func freeDailyGifts(goods []*pb.MallGoods) []*pb.MallGoods {
	out := make([]*pb.MallGoods, 0, len(goods))
	for _, g := range goods {
		if isFreeDailyGift(g) {
			out = append(out, g)
		}
	}
	return out
}

// mallGoodsSummary renders a compact one-line debug summary of mall goods for daily logs.
func (a *Automation) mallGoodsSummary(goods []*pb.MallGoods, limit int) string {
	parts := make([]string, 0, limit)
	for _, g := range goods {
		if g == nil {
			continue
		}
		if len(parts) >= limit {
			break
		}
		rewards := make([]string, 0, len(g.GetRewardItems()))
		for _, item := range g.GetRewardItems() {
			if item != nil {
				rewards = append(rewards, fmt.Sprintf("%d×%d", item.GetId(), item.GetCount()))
			}
		}
		priceID, priceCount := int64(0), int64(0)
		if p := g.GetPrice(); p != nil {
			priceID, priceCount = p.GetId(), p.GetCount()
		}
		lim := ""
		if l := g.GetPurchaseLimit(); l != nil {
			lim = fmt.Sprintf("限%d/%d", l.GetBoughtCount(), l.GetLimitCount())
		}
		parts = append(parts, fmt.Sprintf("%s{%v 价%d/%d 免%v 可%v 拥%v %s}",
			g.GetName(), rewards, priceID, priceCount, g.GetIsFree(), g.GetIsAvailable(), g.GetIsOwned(), lim))
	}
	return strings.Join(parts, " ")
}

// claimFreeDailyGifts buys every claimable free gift in one slot list.
func (a *Automation) claimFreeDailyGifts(slotType int32, manualOpen bool, sceneID int32, label string) (claimed int, failed bool) {
	goods, err := GetMallGoods(a.client, slotType, manualOpen, sceneID)
	if err != nil {
		a.logger.Warnf("%s：读取商城列表失败，稍后重试：%v", label, err)
		return 0, true
	}
	free := freeDailyGifts(goods)
	if len(free) == 0 {
		a.logger.Debugf("%s：今日暂无可领取的免费福利", label)
		return 0, false
	}
	for _, g := range free {
		name := strings.TrimSpace(g.GetName())
		if name == "" {
			name = "免费礼包"
		}
		reply, perr := PurchaseMallGoods(a.client, g.GetGoodsId(), 1)
		if perr != nil {
			a.logger.Warnf("%s：领取「%s」失败，稍后重试：%v", label, name, perr)
			failed = true
			continue
		}
		if !reply.GetSuccess() {
			a.logger.Warnf("%s：领取「%s」未确认成功，稍后重试", label, name)
			failed = true
			continue
		}
		claimed++
		rewards := reply.GetRewardItems()
		if len(rewards) == 0 {
			rewards = g.GetRewardItems()
		}
		if text := a.formatTravelRewards(rewards); text != "" {
			a.logger.Infof("%s：领取「%s」→ %s", label, name, text)
		} else {
			a.logger.Infof("%s：领取「%s」", label, name)
		}
		time.Sleep(mallStepDelay)
	}
	return claimed, failed
}

// maybeClaimFarmFreeGifts runs in the farm scene and claims slot 1 free daily gifts once/day.
func (a *Automation) maybeClaimFarmFreeGifts() {
	if !a.opts.DoFarmTasks || a.client == nil {
		return
	}
	day := activityDayKey(a.client.ServerNowSec())
	if a.farmFreeGiftDay == day {
		return
	}
	now := time.Now()
	if !a.farmFreeGiftNext.IsZero() && now.Before(a.farmFreeGiftNext) {
		return
	}
	_, failed := a.claimFreeDailyGifts(farmMallSlot, false, farmSceneMallID, "商城")
	if failed {
		a.farmFreeGiftNext = now.Add(mallRetryInterval)
		return
	}
	a.farmFreeGiftDay = day
}

// maybeClaimRanchDailyBenefit runs inside the ranch scene and claims slot 6 free daily gifts.
func (a *Automation) maybeClaimRanchDailyBenefit() {
	if !a.opts.DoRanchTasks || a.client == nil {
		return
	}
	day := activityDayKey(a.client.ServerNowSec())
	if a.ranchFreeGiftDay == day {
		return
	}
	now := time.Now()
	if !a.ranchFreeGiftNext.IsZero() && now.Before(a.ranchFreeGiftNext) {
		return
	}
	_, failed := a.claimFreeDailyGifts(ranchMallSlot, true, ranchSceneMallID, "牧场福利")
	if failed {
		a.ranchFreeGiftNext = now.Add(mallRetryInterval)
		return
	}
	a.ranchFreeGiftDay = day
}

// findActivitySeedPackOffer picks the daily 黑布林点券礼包: a paid 点券 offer whose rewards
// contain the activity seed (20017) and which still has remaining purchase quota.
func findActivitySeedPackOffer(goods []*pb.MallGoods) (*pb.MallGoods, int64) {
	for _, g := range goods {
		if g == nil || !g.GetIsAvailable() || g.GetIsOwned() || purchaseLimitExhausted(g.GetPurchaseLimit()) {
			continue
		}
		price := g.GetPrice()
		if price == nil || price.GetId() != couponCurrencyID || price.GetCount() <= 0 {
			continue
		}
		seedCount := int64(0)
		for _, item := range g.GetRewardItems() {
			if item != nil && item.GetId() == QingmeiSeedID && item.GetCount() > 0 {
				seedCount += item.GetCount()
			}
		}
		if seedCount > 0 {
			return g, seedCount
		}
	}
	return nil, 0
}

// maybeBuyActivitySeedPack purchases the daily 黑布林点券礼包 (60 点券 for 12 seeds) once per
// CST day in the farm scene. Slots 5 and 1 are checked because the offer tab can move.
func (a *Automation) maybeBuyActivitySeedPack() {
	if !a.opts.DoActivitySeed || a.client == nil {
		return
	}
	day := activityDayKey(a.client.ServerNowSec())
	if a.activityPackDay == day {
		return
	}
	now := time.Now()
	if !a.activityPackNext.IsZero() && now.Before(a.activityPackNext) {
		return
	}
	for _, slot := range []int32{activityMallSlot, farmMallSlot} {
		goods, err := GetMallGoods(a.client, slot, true, farmSceneMallID)
		if err != nil {
			a.logger.Warnf("活动：读取商城槽位 %d 失败：%v", slot, err)
			continue
		}
		offer, seedCount := findActivitySeedPackOffer(goods)
		if offer == nil {
			continue
		}
		price := offer.GetPrice()
		reply, perr := PurchaseMallGoods(a.client, offer.GetGoodsId(), 1)
		if perr != nil {
			a.activityPackNext = now.Add(mallRetryInterval)
			a.logger.Warnf("活动：购买黑布林点券礼包失败，%d 分钟后重试：%v", int(mallRetryInterval.Minutes()), perr)
			return
		}
		a.activityPackDay = day
		if !reply.GetSuccess() {
			a.logger.Warnf("活动：购买黑布林点券礼包未确认成功（goods_id=%d）", offer.GetGoodsId())
			return
		}
		a.logger.Infof("活动：购买黑布林点券礼包「%s」×1（%s×%d，花费 %d 点券）",
			offer.GetName(), a.store.ItemName(QingmeiSeedID), seedCount, price.GetCount())
		return
	}
	// No offer (already bought / not running): check again next day.
	a.activityPackDay = day
	a.logger.Debugf("活动：商城今日没有可购买的黑布林点券礼包")
}

// ProbeMallScenes checks the activity mall slot under every scene id and manual-open flag.
func ProbeMallScenes(c *gateway.Client) []string {
	lines := make([]string, 0, 36)
	for _, slot := range []int32{1, 2, 3, 5} {
		for _, scene := range []int32{0, 1, 2} {
			for _, manual := range []bool{false} {
				goods, err := GetMallGoods(c, slot, manual, scene)
				if err != nil {
					lines = append(lines, fmt.Sprintf("slot=%d scene=%d manual=%v ERR %v", slot, scene, manual, err))
					time.Sleep(mallStepDelay)
					continue
				}
				if len(goods) == 0 {
					lines = append(lines, fmt.Sprintf("slot=%d scene=%d manual=%v n=0", slot, scene, manual))
					time.Sleep(mallStepDelay)
					continue
				}
				parts := make([]string, 0, len(goods))
				for _, g := range goods {
					if g == nil {
						continue
					}
					rewards := make([]string, 0, len(g.GetRewardItems()))
					matched := false
					for _, item := range g.GetRewardItems() {
						if item == nil {
							continue
						}
						rewards = append(rewards, fmt.Sprintf("%d×%d", item.GetId(), item.GetCount()))
						if item.GetId() == QingmeiSeedID {
							matched = true
						}
					}
					priceID, priceCount := int64(0), int64(0)
					if p := g.GetPrice(); p != nil {
						priceID, priceCount = p.GetId(), p.GetCount()
					}
					mark := ""
					if matched {
						mark = " ***MATCH***"
					}
					parts = append(parts, fmt.Sprintf("%s#%d{%v 价%d/%d 免%v 可%v 广%v}%s",
						g.GetName(), g.GetGoodsId(), rewards, priceID, priceCount, g.GetIsFree(), g.GetIsAvailable(), g.GetAdOnly(), mark))
				}
				lines = append(lines, fmt.Sprintf("slot=%d scene=%d manual=%v n=%d: %s",
					slot, scene, manual, len(goods), strings.Join(parts, " ")))
				time.Sleep(mallStepDelay)
			}
		}
	}
	return lines
}

// ProbeShops lists ShopService profiles and goods, flagging entries for the activity seed or fruit.
func ProbeShops(c *gateway.Client) []string {
	lines := []string{}
	profiles := &pb.ShopProfilesReply{}
	if err := call(c, ShopService, "ShopProfiles", &pb.ShopProfilesRequest{}, profiles); err != nil {
		return []string{fmt.Sprintf("ShopProfiles ERR %v", err)}
	}
	lines = append(lines, fmt.Sprintf("ShopProfiles n=%d", len(profiles.GetShopProfiles())))
	for _, prof := range profiles.GetShopProfiles() {
		if prof == nil {
			continue
		}
		lines = append(lines, fmt.Sprintf("shop#%d %s type=%d",
			prof.GetShopId(), prof.GetShopName(), prof.GetShopType()))
		info, err := GetShopInfo(c, prof.GetShopId())
		if err != nil {
			lines = append(lines, fmt.Sprintf("  shop#%d ShopInfo ERR %v", prof.GetShopId(), err))
			continue
		}
		goodsLines := make([]string, 0, len(info.GetGoodsList()))
		for _, g := range info.GetGoodsList() {
			if g == nil {
				continue
			}
			mark := ""
			if g.GetItemId() == QingmeiSeedID || g.GetItemId() == QingmeiFruitID {
				mark = " ***MATCH***"
			}
			goodsLines = append(goodsLines, fmt.Sprintf("id%d→item%d×%d 价%d 购%d/%d 解%v 折%d[%d~%d] 终%d%s",
				g.GetId(), g.GetItemId(), g.GetItemCount(), g.GetPrice(), g.GetBoughtNum(), g.GetLimitCount(),
				g.GetUnlocked(), g.GetDiscountPrice(), g.GetDiscountStartTime(), g.GetDiscountEndTime(), g.GetEndTime(), mark))
		}
		lines = append(lines, fmt.Sprintf("  shop#%d goods n=%d: %s", prof.GetShopId(), len(info.GetGoodsList()), strings.Join(goodsLines, " | ")))
		time.Sleep(mallStepDelay)
	}
	return lines
}

// ProbeMallSlots is a temporary diagnostics helper that reads several mall slots (both
// manual-open flag states) and returns one compact line per query, flagging any entry that
// rewards the activity seed so the correct slot/tab can be identified from live traffic.
func ProbeMallSlots(c *gateway.Client, slots []int32) []string {
	lines := make([]string, 0, len(slots)*2)
	for _, slot := range slots {
		for _, manual := range []bool{false, true} {
			goods, err := GetMallGoods(c, slot, manual, farmSceneMallID)
			if err != nil {
				lines = append(lines, fmt.Sprintf("slot=%d manual=%v ERR %v", slot, manual, err))
				time.Sleep(mallStepDelay)
				continue
			}
			parts := make([]string, 0, len(goods))
			for _, g := range goods {
				if g == nil {
					continue
				}
				rewards := make([]string, 0, len(g.GetRewardItems()))
				matched := false
				for _, item := range g.GetRewardItems() {
					if item == nil {
						continue
					}
					rewards = append(rewards, fmt.Sprintf("%d×%d", item.GetId(), item.GetCount()))
					if item.GetId() == QingmeiSeedID {
						matched = true
					}
				}
				priceID, priceCount := int64(0), int64(0)
				if p := g.GetPrice(); p != nil {
					priceID, priceCount = p.GetId(), p.GetCount()
				}
				lim := ""
				if l := g.GetPurchaseLimit(); l != nil {
					lim = fmt.Sprintf("限%d/%d", l.GetBoughtCount(), l.GetLimitCount())
				}
				mark := ""
				if matched {
					mark = " ***MATCH***"
				}
				parts = append(parts, fmt.Sprintf("%s#%d{%v 价%d/%d 免%v 可%v 广%v 拥%v %s}%s",
					g.GetName(), g.GetGoodsId(), rewards, priceID, priceCount, g.GetIsFree(),
					g.GetIsAvailable(), g.GetAdOnly(), g.GetIsOwned(), lim, mark))
			}
			lines = append(lines, fmt.Sprintf("slot=%d manual=%v n=%d: %s",
				slot, manual, len(goods), strings.Join(parts, " ")))
			time.Sleep(mallStepDelay)
		}
	}
	return lines
}
