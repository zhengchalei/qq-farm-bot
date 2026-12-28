package farm

import (
	"fmt"
	"strings"
	"time"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
)

// Rare seed shop automation (游戏内「商店 → 稀有」, shop_id=8). The shelf rotates on a
// server timer and can be refreshed once per cycle via an ad; the bot does not simulate ads
// and simply buys every available seed slot priced in gold whenever the shelf is polled.
// Premium currencies (diamonds/coupons) are never spent automatically.

const (
	rareShopID       int64 = 8
	rareGoldID       int64 = 1001
	rareShopInterval       = 5 * time.Minute
	rareShopBackoff        = 10 * time.Minute
	rareShopBuyDelay       = 300 * time.Millisecond
)

// GetRareShop reads the current rare shop shelf (status + goods).
func GetRareShop(c *gateway.Client) (*pb.RefreshShopInfoReply, error) {
	reply := &pb.RefreshShopInfoReply{}
	req := &pb.RefreshShopInfoRequest{ShopId: rareShopID}
	if err := call(c, "gamepb.shoppb.ShopService", "RefreshShopInfo", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// BuyRareShop buys count seeds from one shelf slot. source must match the shelf status
// returned by RefreshShopInfo (1 normal, 2 after ad refresh).
func BuyRareShop(c *gateway.Client, source, index, count int64) (*pb.RefreshShopBuyReply, error) {
	reply := &pb.RefreshShopBuyReply{}
	req := &pb.RefreshShopBuyRequest{ShopId: rareShopID, Source: source, Index: index, Count: count}
	if err := call(c, "gamepb.shoppb.ShopService", "RefreshShopBuy", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// rareShopBuy is one planned rare shop purchase (shelf slot and unit count).
type rareShopBuy struct {
	Slot  *pb.RefreshShopGoods
	Count int64
}

// rareShopGoldBuys computes the per-slot purchase counts for gold-priced seed slots, limited
// by remaining stock (ItemCount), optional slot limit (BoughtCount) and the gold balance.
func rareShopGoldBuys(goods []*pb.RefreshShopGoods, gold int64, isSeed func(int64) bool) []rareShopBuy {
	remainingGold := gold
	out := []rareShopBuy{}
	for _, slot := range goods {
		if slot == nil || slot.GetIndex() <= 0 || slot.GetItemId() <= 0 || slot.GetItemCount() <= 0 {
			continue
		}
		if slot.GetPriceId() != rareGoldID || slot.GetPrice() <= 0 {
			continue
		}
		if isSeed != nil && !isSeed(slot.GetItemId()) {
			continue
		}
		count := slot.GetItemCount()
		if slot.GetBoughtCount() > 0 && count > slot.GetBoughtCount() {
			count = slot.GetBoughtCount()
		}
		if affordable := remainingGold / slot.GetPrice(); affordable < count {
			count = affordable
		}
		if count > 999 {
			count = 999
		}
		if count <= 0 {
			continue
		}
		remainingGold -= count * slot.GetPrice()
		out = append(out, rareShopBuy{Slot: slot, Count: count})
	}
	return out
}

// maybeBuyRareShopSeeds polls the rare shop every few minutes and buys gold-priced rare
// seeds. It shares the DoBuy (自动买种) toggle with regular seed buying.
func (a *Automation) maybeBuyRareShopSeeds() {
	if !a.opts.DoBuy || a.client == nil {
		return
	}
	now := time.Now()
	if now.Before(a.rareShopBackoffUntil) || (!a.lastRareShopCheck.IsZero() && now.Sub(a.lastRareShopCheck) < rareShopInterval) {
		return
	}
	a.lastRareShopCheck = now
	reply, err := GetRareShop(a.client)
	if err != nil {
		a.rareShopBackoffUntil = now.Add(rareShopBackoff)
		a.logger.Warnf("稀有商店：读取货架失败，稍后重试：%v", err)
		return
	}
	goods := reply.GetGoodsList()
	if len(goods) == 0 {
		a.logger.Debugf("稀有商店：当前货架为空")
		return
	}
	gold := a.bagCount(rareGoldID)
	if gold < 0 {
		gold = a.client.State().Gold
	}
	buys := rareShopGoldBuys(goods, gold, func(itemID int64) bool {
		_, ok := a.store.PlantBySeed(itemID)
		return ok
	})
	day := activityDayKey(a.client.ServerNowSec())
	if a.rareShopDay != day {
		a.rareShopDay = day
		slotText := make([]string, 0, len(goods))
		for _, slot := range goods {
			if slot == nil {
				continue
			}
			slotText = append(slotText, fmt.Sprintf("#%d:%s×%d/%d@%d(币%d)", slot.GetIndex(), a.store.SeedName(slot.GetItemId()),
				slot.GetItemCount(), slot.GetBoughtCount(), slot.GetPrice(), slot.GetPriceId()))
		}
		a.logger.Debugf("稀有商店：货架 %d 格，金币余额 %d，可买 %d 格 %s", len(goods), gold, len(buys), strings.Join(slotText, " "))
	}
	if len(buys) == 0 {
		a.logger.Debugf("稀有商店：暂无可购买的金币稀有种子")
		return
	}
	source := reply.GetStatus()
	if source <= 0 {
		source = 1
	}
	for _, entry := range buys {
		slot := entry.Slot
		buyReply, berr := BuyRareShop(a.client, source, slot.GetIndex(), entry.Count)
		if berr != nil {
			if strings.Contains(berr.Error(), "104") || strings.Contains(berr.Error(), "货架") ||
				strings.Contains(berr.Error(), "售罄") || strings.Contains(berr.Error(), "限购") {
				a.logger.Debugf("稀有商店：购买「%s」失败，可能货架已变化：%v", a.store.SeedName(slot.GetItemId()), berr)
			} else {
				a.logger.Warnf("稀有商店：购买「%s」失败：%v", a.store.SeedName(slot.GetItemId()), berr)
			}
			continue
		}
		gotCount := entry.Count
		costCount := entry.Count * slot.GetPrice()
		if got := buyReply.GetGetItem(); got != nil && got.GetCount() > 0 {
			gotCount = got.GetCount()
		}
		if cost := buyReply.GetCostItem(); cost != nil && cost.GetCount() > 0 {
			costCount = cost.GetCount()
		}
		a.logger.Infof("稀有商店：购买「%s」×%d，花费 %d 金币", a.store.SeedName(slot.GetItemId()), gotCount, costCount)
		time.Sleep(rareShopBuyDelay)
	}
}
