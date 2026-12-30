package farm

import (
	"fmt"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
)

const (
	// farmSellInterval throttles selling harvested fruit stacks from the farm bag.
	farmSellInterval = 15 * time.Minute
	// ranchSellInterval throttles selling ranch products from the ranch bag.
	ranchSellInterval = 5 * time.Minute
)

// itemLockedUnknown reads the locked flag (field 9) that the server sends inside corepb.Item
// but our corepb proto does not declare, so it lands in the item's unknown fields.
func itemLockedUnknown(item *pb.Item) bool {
	if item == nil {
		return false
	}
	b := item.ProtoReflect().GetUnknown()
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return false
		}
		b = b[n:]
		if num == 9 && typ == protowire.VarintType {
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return false
			}
			return v != 0
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return false
		}
		b = b[m:]
	}
	return false
}

// maybeSellFarmFruits sells harvested crop fruits from the farm bag for gold. It preserves
// grass (7001), event-plant fruits (such as 黑布林 40017) and locked stacks.
func (a *Automation) maybeSellFarmFruits() {
	if !a.opts.DoFarmSell || a.client == nil {
		return
	}
	now := time.Now()
	if !a.lastFarmSell.IsZero() && now.Sub(a.lastFarmSell) < farmSellInterval {
		return
	}
	a.lastFarmSell = now
	bag, err := GetBag(a.client)
	if err != nil {
		a.logger.Debugf("农场出售：读取背包失败：%v", err)
		return
	}
	items := make([]*pb.Item, 0)
	names := make([]string, 0)
	for _, item := range bag.GetItemBag().GetItems() {
		if item == nil || item.GetId() <= 0 || item.GetCount() <= 0 || item.GetId() == 7001 || itemLockedUnknown(item) {
			continue
		}
		plant, ok := a.store.PlantByFruitID(item.GetId())
		if !ok || plant.Event {
			continue
		}
		items = append(items, &pb.Item{Id: item.GetId(), Count: item.GetCount(), Uid: item.GetUid()})
		names = append(names, fmt.Sprintf("%s×%d", plant.Name, item.GetCount()))
	}
	if len(items) == 0 {
		return
	}
	reply := &pb.SellReply{}
	if err := call(a.client, ItemService, "Sell", &pb.SellRequest{Items: items}, reply); err != nil {
		a.logger.Warnf("农场出售：出售果实失败：%v", err)
		return
	}
	if reward := a.formatTravelRewards(reply.GetGetItems()); reward != "" {
		a.logger.Infof("农场出售：出售 %s → %s", joinShortNames(names, 6), reward)
	} else {
		a.logger.Infof("农场出售：出售 %s", joinShortNames(names, 6))
	}
}

// getSceneBag reads the bag of one global scene (2=ranch, 3=restaurant) using the itemsys
// schema whose Item type carries show.sells / show.sell_cond metadata.
func getSceneBag(c *gateway.Client, sceneID int32) (*pb.Itemsys_GetBagReply, error) {
	reply := &pb.Itemsys_GetBagReply{}
	req := &pb.Itemsys_GetBagRequest{GlobalSceneId: sceneID, TabId: 0}
	if err := call(c, ItemService, "GetBag", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// sellableSceneItems returns unlocked physical items that have positive sell prices and no
// sell conditions. The server's show metadata decides what is safe to sell.
func sellableSceneItems(bag *pb.Itemsys_GetBagReply) []*pb.Common_Item {
	if bag == nil {
		return nil
	}
	out := make([]*pb.Common_Item, 0)
	for _, item := range bag.GetPhysicalItems() {
		if item == nil || item.GetId() <= 0 || item.GetCount() <= 0 || item.GetIsLocked() {
			continue
		}
		show := item.GetShow()
		if show == nil || len(show.GetSellCond()) > 0 {
			continue
		}
		sells := show.GetSells()
		if len(sells) == 0 {
			continue
		}
		valid := true
		for _, price := range sells {
			if price == nil || price.GetId() <= 0 || price.GetCount() <= 0 {
				valid = false
				break
			}
		}
		if valid {
			out = append(out, item)
		}
	}
	return out
}

// sellSceneItems sells stacks through ItemService.Sell using the itempb wire layout shared by
// the farm/ranch/restaurant scenes and returns the reward summary.
func (a *Automation) sellSceneItems(items []*pb.Common_Item) (string, error) {
	reqItems := make([]*pb.Common_Item, 0, len(items))
	for _, item := range items {
		if item == nil || item.GetId() <= 0 || item.GetCount() <= 0 {
			continue
		}
		reqItems = append(reqItems, &pb.Common_Item{Id: item.GetId(), Count: item.GetCount(), Uid: item.GetUid()})
	}
	if len(reqItems) == 0 {
		return "", nil
	}
	reply := &pb.Itemsys_SellReply{}
	if err := call(a.client, ItemService, "Sell", &pb.Itemsys_SellRequest{Items: reqItems}, reply); err != nil {
		return "", err
	}
	return a.formatCommonRewards(reply.GetGetItems()), nil
}

// formatCommonRewards formats itemsys ItemEntry rewards as "名称×数量、...".
func (a *Automation) formatCommonRewards(items []*pb.Common_Item) string {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		if item == nil || item.GetCount() <= 0 {
			continue
		}
		name := a.store.ItemName(item.GetId())
		if name == "" {
			name = fmt.Sprintf("物品#%d", item.GetId())
		}
		parts = append(parts, fmt.Sprintf("%s×%d", name, item.GetCount()))
	}
	return strings.Join(parts, "、")
}

// maybeSellRanchProducts sells sellable ranch products (ItemInfo type 106/107) from the ranch
// bag while the session is in the ranch scene. It returns the number of stacks sold.
func (a *Automation) maybeSellRanchProducts() int {
	if !a.opts.DoRanchSell || a.client == nil {
		return 0
	}
	now := time.Now()
	if !a.lastRanchSell.IsZero() && now.Sub(a.lastRanchSell) < ranchSellInterval {
		return 0
	}
	a.lastRanchSell = now
	bag, err := getSceneBag(a.client, ranchSceneID)
	if err != nil {
		a.logger.Debugf("牧场出售：读取牧场背包失败：%v", err)
		return 0
	}
	items := make([]*pb.Common_Item, 0)
	names := make([]string, 0)
	for _, item := range sellableSceneItems(bag) {
		if meta, ok := a.store.Item(item.GetId()); !ok || (meta.Type != 106 && meta.Type != 107) {
			continue
		}
		items = append(items, item)
		names = append(names, fmt.Sprintf("%s×%d", a.store.ItemName(item.GetId()), item.GetCount()))
	}
	if len(items) == 0 {
		return 0
	}
	reward, serr := a.sellSceneItems(items)
	if serr != nil {
		a.logger.Warnf("牧场出售：出售产物失败：%v", serr)
		return 0
	}
	if reward != "" {
		a.logger.Infof("牧场出售：出售 %s → %s", joinShortNames(names, 6), reward)
	} else {
		a.logger.Infof("牧场出售：出售 %s", joinShortNames(names, 6))
	}
	return len(items)
}

// maybeSellRestaurantItems sells sellable items from the restaurant-scene bag while in scene 3.
// It returns the number of stacks sold.
func (a *Automation) maybeSellRestaurantItems() int {
	if !a.opts.DoRestaurantSell || a.client == nil {
		return 0
	}
	bag, err := getSceneBag(a.client, restaurantSceneID)
	if err != nil {
		a.logger.Debugf("餐厅出售：读取餐厅背包失败：%v", err)
		return 0
	}
	items := sellableSceneItems(bag)
	if len(items) == 0 {
		return 0
	}
	names := make([]string, 0, len(items))
	for _, item := range items {
		names = append(names, fmt.Sprintf("%s×%d", a.store.ItemName(item.GetId()), item.GetCount()))
	}
	reward, serr := a.sellSceneItems(items)
	if serr != nil {
		a.logger.Warnf("餐厅出售：出售物品失败：%v", serr)
		return 0
	}
	if reward != "" {
		a.logger.Infof("餐厅出售：出售 %s → %s", joinShortNames(names, 6), reward)
	} else {
		a.logger.Infof("餐厅出售：出售 %s", joinShortNames(names, 6))
	}
	return len(items)
}

// joinShortNames joins names with 、 and abbreviates lists longer than limit.
func joinShortNames(names []string, limit int) string {
	if len(names) <= limit {
		return strings.Join(names, "、")
	}
	return strings.Join(names[:limit], "、") + fmt.Sprintf(" 等%d种", len(names))
}
