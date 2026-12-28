package farm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
)

// Ranch maintenance extensions: place cubs from the ranch bag into vacant pens, top up the
// grass feed machine from owned grass, convert canned-food items into bucket time, and feed
// animals with the normal/organic buckets. All calls happen while patrolRanch holds the ranch
// global scene.

const (
	ranchGrassItemID     = 7001
	ranchNormalBucketID  = 7003
	ranchOrganicBucketID = 7004

	ranchStatusLogInterval = 10 * time.Minute
)

// ranchAnimalCfg is one row of gameConfig/ranch/MCAnimalConfig.json.
type ranchAnimalCfg struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	HusbandryType string `json:"husbandry_type"` // 窝 or 棚
	CubItemID     int64  `json:"cub_item_id"`
	EnableFlag    bool   `json:"enable_flag"`
	HarvestExp    int64  `json:"harvest_exp"`
	ProduceExp    int64  `json:"produce_exp"`
}

// husbandryID maps the Chinese husbandry type to the server enum (1=窝, 2=棚).
func (c ranchAnimalCfg) husbandryID() int32 {
	switch c.HusbandryType {
	case "窝":
		return 1
	case "棚":
		return 2
	}
	return 0
}

// ranchCanCfg is one row of gameConfig/ranch/MCCanConfig.json.
type ranchCanCfg struct {
	ID          int64  `json:"id"`
	FeedType    string `json:"feed_type"` // 无机罐头 (normal bucket) / 有机罐头 (organic bucket)
	SpeedUpSecs int64  `json:"speed_up_secs"`
}

// bucketType returns the FeedAnimal bucket type for this can (2 normal, 1 organic).
func (c ranchCanCfg) bucketType() int32 {
	if c.FeedType == "有机罐头" {
		return 1
	}
	return 2
}

// ranchCatalog holds the animal and can tables used by ranch maintenance.
type ranchCatalog struct {
	animals []ranchAnimalCfg
	cans    map[int64]ranchCanCfg
}

// animalsForHusbandry returns enabled animals of one husbandry type sorted by value (highest
// harvest_exp, then id) so the best available cubs are placed first.
func (c *ranchCatalog) animalsForHusbandry(husbandryType int32) []ranchAnimalCfg {
	if c == nil {
		return nil
	}
	out := make([]ranchAnimalCfg, 0, len(c.animals))
	for _, animal := range c.animals {
		if animal.EnableFlag && animal.husbandryID() == husbandryType && animal.CubItemID > 0 {
			out = append(out, animal)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].HarvestExp != out[j].HarvestExp {
			return out[i].HarvestExp > out[j].HarvestExp
		}
		return out[i].ID > out[j].ID
	})
	return out
}

// ranchCatalogForTick loads the ranch JSON tables once and reloads them on mtime changes.
func (a *Automation) ranchCatalogForTick() *ranchCatalog {
	dir := filepath.Join(a.store.Dir(), "ranch")
	animalPath := filepath.Join(dir, "MCAnimalConfig.json")
	canPath := filepath.Join(dir, "MCCanConfig.json")
	animalInfo, aerr := os.Stat(animalPath)
	canInfo, cerr := os.Stat(canPath)
	if aerr == nil && cerr == nil {
		latest := animalInfo.ModTime()
		if canInfo.ModTime().After(latest) {
			latest = canInfo.ModTime()
		}
		if a.ranchCatalog != nil && !latest.After(a.ranchCatalogTime) {
			return a.ranchCatalog
		}
		animalData, rerr := os.ReadFile(animalPath)
		canData, cErr := os.ReadFile(canPath)
		if rerr == nil && cErr == nil {
			var animals []ranchAnimalCfg
			var cans []ranchCanCfg
			if json.Unmarshal(animalData, &animals) == nil && json.Unmarshal(canData, &cans) == nil {
				cat := &ranchCatalog{animals: animals, cans: map[int64]ranchCanCfg{}}
				for _, can := range cans {
					if can.ID > 0 {
						cat.cans[can.ID] = can
					}
				}
				a.ranchCatalog = cat
				a.ranchCatalogTime = latest
				return cat
			}
		}
	}
	return a.ranchCatalog
}

// ranchBag is an aggregated view of the ranch-scene bag (global_scene_id=2).
type ranchBag struct {
	items  []*pb.Common_Item
	counts map[int64]int64 // unlocked item id -> total count
}

// getRanchBag reads the ranch scene bag and aggregates unlocked item counts.
func getRanchBag(c *gateway.Client) (*ranchBag, error) {
	reply := &pb.Itemsys_GetBagReply{}
	req := &pb.Itemsys_GetBagRequest{GlobalSceneId: 2, TabId: 0}
	if err := call(c, "gamepb.itempb.ItemService", "GetBag", req, reply); err != nil {
		return nil, err
	}
	bag := &ranchBag{counts: map[int64]int64{}}
	all := make([]*pb.Common_Item, 0, len(reply.GetPhysicalItems())+len(reply.GetVirtualItems()))
	all = append(all, reply.GetPhysicalItems()...)
	all = append(all, reply.GetVirtualItems()...)
	for _, item := range all {
		if item == nil || item.GetId() <= 0 || item.GetCount() <= 0 || item.GetIsLocked() {
			continue
		}
		bag.items = append(bag.items, item)
		bag.counts[item.GetId()] += item.GetCount()
	}
	return bag, nil
}

// PlaceAnimals places cubs into ranch pens in one request.
func PlaceAnimals(c *gateway.Client, items []*pb.Animal_PlaceAnimalItem) (*pb.Animal_PlaceAnimalReply, error) {
	reply := &pb.Animal_PlaceAnimalReply{}
	if err := call(c, AnimalService, "PlaceAnimal", &pb.Animal_PlaceAnimalRequest{Items: items}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// FeedAnimals feeds the listed animals using one can bucket type (1 organic, 2 normal).
func FeedAnimals(c *gateway.Client, targets []*pb.Animal_AnimalRef, bucketType int32) (*pb.Animal_FeedAnimalReply, error) {
	reply := &pb.Animal_FeedAnimalReply{}
	req := &pb.Animal_FeedAnimalRequest{Targets: targets, BucketType: bucketType}
	if err := call(c, AnimalService, "FeedAnimal", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// addRanchGrass adds owned grass to the feed machine without spending currency.
func addRanchGrass(c *gateway.Client, facilityID int64, count int32) error {
	req := &pb.Homestead_AddFeedRequest{InstanceId: facilityID, AddCount: count, UseGold: false, HostGid: 0}
	return call(c, "gamepb.homesteadpb.FeedMachineService", "AddFeed", req, nil)
}

// useRanchCan converts one can item stack into bucket seconds. The official request carries
// item{id,uid,count} at field 1; Itemsys_BatchUseRequest with one item is wire-compatible.
func useRanchCan(c *gateway.Client, item *pb.Common_Item, count int64) error {
	req := &pb.Itemsys_BatchUseRequest{Items: []*pb.Common_Item{{Id: item.GetId(), Uid: item.GetUid(), Count: count}}}
	return call(c, "gamepb.itempb.ItemService", "Use", req, nil)
}

// bucketLabel names a feed bucket for logs.
func bucketLabel(bucketType int32) string {
	if bucketType == 1 {
		return "有机罐头"
	}
	return "普通罐头"
}

// feedRanchAnimals feeds targets in one request and falls back to per-animal calls on error.
func (a *Automation) feedRanchAnimals(ranches []*pb.Animal_RanchDetail, targets []*pb.Animal_AnimalRef, bucketType int32) int {
	if len(targets) == 0 {
		return 0
	}
	impossible := map[string]bool{}
	okCount := 0
	reply, err := FeedAnimals(a.client, targets, bucketType)
	if err == nil {
		applyRanchUpdates(ranches, reply.GetRanches())
		okCount = len(targets)
	} else {
		for _, target := range targets {
			single, serr := FeedAnimals(a.client, []*pb.Animal_AnimalRef{target}, bucketType)
			if serr != nil {
				msg := serr.Error()
				if !impossible[msg] {
					impossible[msg] = true
					a.logger.Debugf("牧场：喂养失败（栏舍#%d 动物#%d）：%v", target.GetRanchInstId(), target.GetAnimalInstId(), serr)
				}
				continue
			}
			applyRanchUpdates(ranches, single.GetRanches())
			okCount++
			sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
		}
	}
	if okCount > 0 {
		a.logger.Infof("牧场：喂养动物 %d 只（%s）", okCount, bucketLabel(bucketType))
		sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
	}
	return okCount
}

// buyRanchCub buys the best-value cub matching the pen's husbandry type from the ranch
// animal shop (shop_id=5) using 金券 (item 1007). It returns the chosen animal config, the
// number of cubs granted (capped to want), the 金券 spent, and whether a purchase happened.
func (a *Automation) buyRanchCub(husbandryType int32, want, voucherBalance int64, cat *ranchCatalog) (ranchAnimalCfg, int64, int64, bool, error) {
	if cat == nil || want <= 0 || voucherBalance <= 0 {
		return ranchAnimalCfg{}, 0, 0, false, nil
	}
	shop, err := GetShopInfo(a.client, 5)
	if err != nil {
		return ranchAnimalCfg{}, 0, 0, false, err
	}
	cfgByCub := map[int64]ranchAnimalCfg{}
	for _, animal := range cat.animalsForHusbandry(husbandryType) {
		cfgByCub[animal.CubItemID] = animal
	}
	type candidate struct {
		goods *pb.GoodsInfo
		cfg   ranchAnimalCfg
	}
	candidates := make([]candidate, 0)
	for _, g := range shop.GetGoodsList() {
		if g == nil || !g.GetUnlocked() || g.GetPrice() <= 0 || g.GetItemId() <= 0 {
			continue
		}
		if g.GetLimitCount() > 0 && g.GetBoughtNum() >= g.GetLimitCount() {
			continue
		}
		cfg, ok := cfgByCub[g.GetItemId()]
		if !ok {
			continue
		}
		candidates = append(candidates, candidate{goods: g, cfg: cfg})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].cfg.HarvestExp != candidates[j].cfg.HarvestExp {
			return candidates[i].cfg.HarvestExp > candidates[j].cfg.HarvestExp
		}
		return candidates[i].cfg.ID > candidates[j].cfg.ID
	})
	for _, c := range candidates {
		per := c.goods.GetItemCount()
		if per <= 0 {
			per = 1
		}
		units := (want + per - 1) / per
		if c.goods.GetLimitCount() > 0 {
			remaining := c.goods.GetLimitCount() - c.goods.GetBoughtNum()
			if remaining < units {
				units = remaining
			}
		}
		if affordable := voucherBalance / c.goods.GetPrice(); affordable < units {
			units = affordable
		}
		if units <= 0 {
			continue
		}
		reply, berr := BuyGoods(a.client, c.goods.GetId(), units, c.goods.GetPrice())
		if berr != nil {
			return ranchAnimalCfg{}, 0, 0, false, berr
		}
		bought := units * per
		if items := reply.GetGetItems(); len(items) > 0 && items[0] != nil && items[0].GetId() == c.cfg.CubItemID && items[0].GetCount() > 0 {
			bought = items[0].GetCount()
		}
		if bought > want {
			bought = want
		}
		return c.cfg, bought, units * c.goods.GetPrice(), true, nil
	}
	return ranchAnimalCfg{}, 0, 0, false, nil
}

// buyRanchGrass buys up to want grass items from the ranch supplies shop (shop_id=6) using
// 金券 (item 1007). It returns the grass units bought and the 金券 spent.
func (a *Automation) buyRanchGrass(want, voucherBalance int64) (int64, int64, error) {
	if want <= 0 || voucherBalance <= 0 {
		return 0, 0, nil
	}
	shop, err := GetShopInfo(a.client, 6)
	if err != nil {
		return 0, 0, err
	}
	var goods *pb.GoodsInfo
	for _, g := range shop.GetGoodsList() {
		if g != nil && g.GetUnlocked() && g.GetItemId() == ranchGrassItemID && g.GetPrice() > 0 {
			goods = g
			break
		}
	}
	if goods == nil {
		return 0, 0, nil
	}
	units := want
	if goods.GetItemCount() > 0 {
		units = (want + goods.GetItemCount() - 1) / goods.GetItemCount()
	}
	if goods.GetLimitCount() > 0 {
		remaining := goods.GetLimitCount() - goods.GetBoughtNum()
		if remaining < units {
			units = remaining
		}
	}
	affordable := voucherBalance / goods.GetPrice()
	if affordable < units {
		units = affordable
	}
	if units <= 0 {
		return 0, 0, nil
	}
	reply, berr := BuyGoods(a.client, goods.GetId(), units, goods.GetPrice())
	if berr != nil {
		return 0, 0, berr
	}
	bought := units
	if goods.GetItemCount() > 0 {
		bought = units * goods.GetItemCount()
	}
	if len(reply.GetGetItems()) > 0 && reply.GetGetItems()[0] != nil && reply.GetGetItems()[0].GetId() == ranchGrassItemID && reply.GetGetItems()[0].GetCount() > 0 {
		bought = reply.GetGetItems()[0].GetCount()
	}
	return bought, units * goods.GetPrice(), nil
}

// ranchMaintenanceResult summarizes one maintenance pass for the patrol log and status line.
type ranchMaintenanceResult struct {
	Placed     int
	GrassAdded int
	CansUsed   int
	Fed        int
	BagOK      bool
	Bag        *ranchBag
}

// maintainRanches runs the post-chore maintenance: place cubs, top up grass, use cans, feed.
func (a *Automation) maintainRanches(ranches []*pb.Animal_RanchDetail, facilities []*pb.Homestead_FacilityInfo) ranchMaintenanceResult {
	res := ranchMaintenanceResult{}
	cat := a.ranchCatalogForTick()
	bag, err := getRanchBag(a.client)
	if err != nil {
		a.logger.Debugf("牧场：读取牧场背包失败：%v", err)
		return res
	}
	res.BagOK = true
	res.Bag = bag

	// 1. Place available cubs into pens that have free slots.
	if a.opts.DoRanchRestock && cat != nil {
		for _, ranch := range ranches {
			if ranch == nil {
				continue
			}
			vacant := int(ranch.GetCapacity() - ranch.GetAnimalCount())
			if vacant <= 0 {
				continue
			}
			placeItems := make([]*pb.Animal_PlaceAnimalItem, 0, vacant)
			placedNames := map[string]int{}
			for _, animal := range cat.animalsForHusbandry(ranch.GetHusbandryType()) {
				if vacant <= 0 {
					break
				}
				available := bag.counts[animal.CubItemID]
				if available <= 0 {
					continue
				}
				n := int(available)
				if n > vacant {
					n = vacant
				}
				for i := 0; i < n; i++ {
					placeItems = append(placeItems, &pb.Animal_PlaceAnimalItem{
						RanchInstId: ranch.GetRanchInstId(),
						AnimalId:    animal.ID,
					})
				}
				name := animal.Name
				if name == "" {
					name = fmt.Sprintf("动物%d", animal.ID)
				}
				placedNames[name] += n
				bag.counts[animal.CubItemID] -= int64(n)
				vacant -= n
			}
			// No owned cubs left: buy the best affordable cub from the ranch animal shop
			// (shop 5) using 金券 (item 1007) to refill the pen.
			for vacant > 0 && bag.counts[1007] > 0 {
				cfg, bought, spent, ok, berr := a.buyRanchCub(ranch.GetHusbandryType(), int64(vacant), bag.counts[1007], cat)
				if berr != nil {
					a.logger.Warnf("牧场：购买幼崽失败：%v", berr)
					break
				}
				if !ok || bought <= 0 {
					break
				}
				bag.counts[1007] -= spent
				n := int(bought)
				for i := 0; i < n; i++ {
					placeItems = append(placeItems, &pb.Animal_PlaceAnimalItem{
						RanchInstId: ranch.GetRanchInstId(),
						AnimalId:    cfg.ID,
					})
				}
				name := cfg.Name
				if name == "" {
					name = fmt.Sprintf("动物%d", cfg.ID)
				}
				placedNames[name] += n
				vacant -= n
				a.logger.Infof("牧场：购买幼崽「%s」×%d（花费 %d 金券）", name, n, spent)
				sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
			}
			if len(placeItems) == 0 {
				continue
			}
			reply, perr := PlaceAnimals(a.client, placeItems)
			if perr != nil {
				a.logger.Warnf("牧场：放养幼崽失败（栏舍#%d）：%v", ranch.GetRanchInstId(), perr)
				continue
			}
			res.Placed += len(placeItems)
			applyRanchUpdates(ranches, reply.GetRanches())
			names := make([]string, 0, len(placedNames))
			for name, n := range placedNames {
				names = append(names, fmt.Sprintf("%s×%d", name, n))
			}
			sort.Strings(names)
			a.logger.Infof("牧场：放养幼崽（栏舍#%d）%s", ranch.GetRanchInstId(), joinComma(names))
			sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
		}
	}

	// 2. Top up the grass feed machine from owned grass (item 7001); when the bag runs short,
	// buy the missing grass from the ranch supplies shop (shop 6) with 金券 (1007).
	if a.opts.DoRanchGrass {
		for _, facility := range facilities {
			fm := facility.GetFeedMachine()
			if fm == nil {
				continue
			}
			room := int64(facility.GetCapacity()) - int64(fm.GetFeedCount())
			if room <= 0 {
				continue
			}
			stock := bag.counts[ranchGrassItemID]
			n := room
			if stock < n {
				n = stock
			}
			if n < room {
				extra, spent, berr := a.buyRanchGrass(room-n, bag.counts[1007])
				if berr != nil {
					a.logger.Warnf("牧场：购买牧草失败：%v", berr)
				} else if extra > 0 {
					n += extra
					bag.counts[1007] -= spent
					a.logger.Infof("牧场：购买牧草 ×%d（花费 %d 金券）", extra, spent)
				}
			}
			if n <= 0 {
				continue
			}
			if n > 2147483647 {
				n = 2147483647
			}
			if gerr := addRanchGrass(a.client, facility.GetInstanceId(), int32(n)); gerr != nil {
				a.logger.Warnf("牧场：补充牧草失败：%v", gerr)
				continue
			}
			res.GrassAdded += int(n)
			if stock >= n {
				bag.counts[ranchGrassItemID] -= n
			} else {
				bag.counts[ranchGrassItemID] = 0
			}
			a.logger.Infof("牧场：牧草机补充牧草 ×%d（%d/%d）", n, int64(fm.GetFeedCount())+n, facility.GetCapacity())
			sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
		}
	}

	// 3. Convert owned cans into bucket time when at least one animal can be fed.
	needFeed := false
	for _, ranch := range ranches {
		if ranch == nil {
			continue
		}
		for _, animal := range ranch.GetAnimals() {
			if animal != nil && animal.GetCanFeed() && !animal.GetCanHarvest() {
				needFeed = true
				break
			}
		}
		if needFeed {
			break
		}
	}
	if a.opts.DoRanchCans && needFeed && cat != nil {
		usedAny := false
		for _, item := range bag.items {
			can, ok := cat.cans[item.GetId()]
			if !ok || item.GetUid() <= 0 || item.GetCount() <= 0 {
				continue
			}
			if uerr := useRanchCan(a.client, item, item.GetCount()); uerr != nil {
				a.logger.Debugf("牧场：使用罐头「%s」失败：%v", a.store.ItemName(item.GetId()), uerr)
				continue
			}
			res.CansUsed += int(item.GetCount())
			usedAny = true
			a.logger.Infof("牧场：使用罐头「%s」×%d（%s）", a.store.ItemName(item.GetId()), item.GetCount(), bucketLabel(can.bucketType()))
			sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
		}
		if usedAny {
			if fresh, ferr := getRanchBag(a.client); ferr == nil {
				bag = fresh
				res.Bag = fresh
			}
		}
	}

	// 4. Feed animals: normal bucket first (limited once per stage), then organic bucket.
	feedable := make([]*pb.Animal_AnimalDetail, 0)
	for _, ranch := range ranches {
		if ranch == nil {
			continue
		}
		for _, animal := range ranch.GetAnimals() {
			if animal != nil && animal.GetCanFeed() && !animal.GetCanHarvest() {
				feedable = append(feedable, animal)
			}
		}
	}
	if a.opts.DoRanchFeed && len(feedable) > 0 {
		fedKeys := map[string]bool{}
		animalKey := func(animal *pb.Animal_AnimalDetail) string {
			return fmt.Sprintf("%d:%d", animal.GetRanchInstId(), animal.GetAnimalInstId())
		}
		if bag.counts[ranchNormalBucketID] > 0 {
			targets := make([]*pb.Animal_AnimalRef, 0, len(feedable))
			for _, animal := range feedable {
				if animal.GetLimitedCanUsed() {
					continue
				}
				targets = append(targets, &pb.Animal_AnimalRef{RanchInstId: animal.GetRanchInstId(), AnimalInstId: animal.GetAnimalInstId()})
			}
			if n := a.feedRanchAnimals(ranches, targets, 2); n > 0 {
				res.Fed += n
				for _, target := range targets {
					fedKeys[fmt.Sprintf("%d:%d", target.GetRanchInstId(), target.GetAnimalInstId())] = true
				}
			}
		}
		if bag.counts[ranchOrganicBucketID] > 0 {
			targets := make([]*pb.Animal_AnimalRef, 0, len(feedable))
			for _, animal := range feedable {
				if fedKeys[animalKey(animal)] {
					continue
				}
				if refreshed := findRanchAnimal(findRanch(ranches, animal.GetRanchInstId()), animal.GetAnimalInstId()); refreshed != nil && !refreshed.GetCanFeed() {
					continue
				}
				targets = append(targets, &pb.Animal_AnimalRef{RanchInstId: animal.GetRanchInstId(), AnimalInstId: animal.GetAnimalInstId()})
			}
			if n := a.feedRanchAnimals(ranches, targets, 1); n > 0 {
				res.Fed += n
			}
		}
	}
	return res
}

// joinComma joins non-empty strings with the Chinese separator.
func joinComma(parts []string) string {
	out := ""
	for _, part := range parts {
		if part == "" {
			continue
		}
		if out != "" {
			out += "、"
		}
		out += part
	}
	return out
}
