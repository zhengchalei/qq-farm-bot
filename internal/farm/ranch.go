package farm

import (
	"fmt"
	"strings"
	"time"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
)

// Ranch automation for the second global scene (global_scene_id=2). Each ranch patrol switches
// the gateway session into the ranch scene, reads homestead cells and ranch details, then runs
// the safe self-ranch chores (collect shelf products, clean hazards, trigger production and
// harvest animals) before switching the session back to the farm scene.

const (
	HomesteadService   = "gamepb.homesteadpb.HomesteadService"
	AnimalService      = "gamepb.animalpb.AnimalService"
	RanchService       = "gamepb.animalpb.RanchService"
	GlobalSceneService = "gamepb.globalscenepb.GlobalSceneService"

	farmSceneID  int32 = 1
	ranchSceneID int32 = 2

	// HarvestRanch op values follow the official client: 2 collects ready shelf lots and 4
	// harvests animals listed in the request.
	harvestOpShelves int32 = 2
	harvestOpAnimals int32 = 4

	// defaultRanchInterval paces scene switches so farm patrols stay responsive.
	defaultRanchInterval = 60 * time.Second
)

// switchGlobalScene asks the gateway to switch the active global scene and validates the reply.
func switchGlobalScene(c *gateway.Client, sceneID int32) error {
	reply := &pb.GlobalScene_PlayerSceneLoginReply{}
	req := &pb.GlobalScene_PlayerSceneLoginRequest{GlobalSceneId: sceneID}
	if err := call(c, GlobalSceneService, "PlayerSceneLogin", req, reply); err != nil {
		return err
	}
	if reply.GetGlobalSceneId() != sceneID {
		return fmt.Errorf("场景登录回包不一致：请求 %d，收到 %d", sceneID, reply.GetGlobalSceneId())
	}
	return nil
}

// GetAllCells reads the player's homestead layout including ranch facilities.
func GetAllCells(c *gateway.Client) (*pb.Homestead_AllCellsReply, error) {
	reply := &pb.Homestead_AllCellsReply{}
	if err := call(c, HomesteadService, "AllCells", &pb.Homestead_AllCellsRequest{}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// GetRanchDetail fetches full ranch state (animals, shelves, grass and hazards) for the ids.
func GetRanchDetail(c *gateway.Client, hostGID int64, ranchIDs []int64) (*pb.Animal_GetRanchDetailReply, error) {
	reply := &pb.Animal_GetRanchDetailReply{}
	req := &pb.Animal_GetRanchDetailRequest{HostGid: hostGID, RanchInstIds: ranchIDs}
	if err := call(c, AnimalService, "GetRanchDetail", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// HarvestRanchShelves collects all ready lots from the given ranches' shelves.
func HarvestRanchShelves(c *gateway.Client, ranchIDs []int64) (*pb.Animal_HarvestRanchReply, error) {
	reply := &pb.Animal_HarvestRanchReply{}
	req := &pb.Animal_HarvestRanchRequest{RanchInstIds: ranchIDs, Op: harvestOpShelves}
	if err := call(c, AnimalService, "HarvestRanch", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// HarvestRanchAnimals harvests one animal (mature or collectable livestock).
func HarvestRanchAnimals(c *gateway.Client, ranchID int64, animalInstID int32) (*pb.Animal_HarvestRanchReply, error) {
	reply := &pb.Animal_HarvestRanchReply{}
	req := &pb.Animal_HarvestRanchRequest{
		Op:      harvestOpAnimals,
		Animals: []*pb.Animal_AnimalRef{{RanchInstId: ranchID, AnimalInstId: animalInstID}},
	}
	if err := call(c, AnimalService, "HarvestRanch", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// CleanRanch removes the listed hazards from the owner's ranch.
func CleanRanch(c *gateway.Client, hostGID int64, hazardIDs []int64) (*pb.Animal_CleanRanchReply, error) {
	reply := &pb.Animal_CleanRanchReply{}
	req := &pb.Animal_CleanRanchRequest{HostGid: hostGID, HazardIds: hazardIDs}
	if err := call(c, RanchService, "CleanRanch", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// TriggerProduce starts production on one animal.
func TriggerProduce(c *gateway.Client, hostGID, ranchID int64, animalInstID int32) (*pb.Animal_TriggerProduceReply, error) {
	reply := &pb.Animal_TriggerProduceReply{}
	req := &pb.Animal_TriggerProduceRequest{
		HostGid: hostGID,
		Targets: []*pb.Animal_AnimalRef{{RanchInstId: ranchID, AnimalInstId: animalInstID}},
	}
	if err := call(c, AnimalService, "TriggerProduce", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// animalCanProduce mirrors the official client's produce availability rule.
func animalCanProduce(a *pb.Animal_AnimalDetail) bool {
	return a != nil && a.GetStage() == 3 && !a.GetProducing() && a.GetCanDeliver()
}

// applyRanchUpdates replaces matching ranches in the current list with fresh reply snapshots.
func applyRanchUpdates(current []*pb.Animal_RanchDetail, updates []*pb.Animal_RanchDetail) {
	for _, fresh := range updates {
		if fresh == nil {
			continue
		}
		for i, cur := range current {
			if cur != nil && cur.GetRanchInstId() == fresh.GetRanchInstId() {
				current[i] = fresh
				break
			}
		}
	}
}

// findRanch returns the ranch with the given instance id from a detail list.
func findRanch(ranches []*pb.Animal_RanchDetail, ranchID int64) *pb.Animal_RanchDetail {
	for _, ranch := range ranches {
		if ranch != nil && ranch.GetRanchInstId() == ranchID {
			return ranch
		}
	}
	return nil
}

// findRanchAnimal returns one animal from a ranch snapshot by instance id.
func findRanchAnimal(ranch *pb.Animal_RanchDetail, animalInstID int32) *pb.Animal_AnimalDetail {
	if ranch == nil {
		return nil
	}
	for _, animal := range ranch.GetAnimals() {
		if animal != nil && animal.GetAnimalInstId() == animalInstID {
			return animal
		}
	}
	return nil
}

// patrolRanch switches into the ranch scene, performs safe self-ranch chores and always tries
// to switch back to the farm scene so the next farm patrol keeps working.
func (a *Automation) patrolRanch() {
	if err := switchGlobalScene(a.client, ranchSceneID); err != nil {
		a.logger.Warnf("牧场：进入牧场场景失败：%v", err)
		return
	}
	// Mark the scene dirty before any ranch RPC so a failed switch-back is repaired next patrol.
	a.sceneNeedsFarm = true
	defer func() {
		if err := switchGlobalScene(a.client, farmSceneID); err != nil {
			a.logger.Warnf("牧场：切回农场场景失败，下轮巡田前重试：%v", err)
			return
		}
		a.sceneNeedsFarm = false
	}()

	cells, err := GetAllCells(a.client)
	if err != nil {
		a.logger.Warnf("牧场：读取家园设施失败：%v", err)
		return
	}
	facilities := cells.GetFacilities()
	ranchIDs := make([]int64, 0, len(facilities))
	for _, facility := range facilities {
		if ranch := facility.GetRanch(); ranch != nil && ranch.GetRanchInstId() > 0 {
			ranchIDs = append(ranchIDs, ranch.GetRanchInstId())
		}
	}
	if len(ranchIDs) == 0 {
		a.logger.Debugf("牧场：尚未解锁栏舍")
		return
	}
	state := a.client.State()
	detail, err := GetRanchDetail(a.client, state.GID, ranchIDs)
	if err != nil {
		a.logger.Warnf("牧场：读取栏舍详情失败：%v", err)
		return
	}
	ranches := detail.GetRanches()
	if len(ranches) == 0 {
		a.logger.Debugf("牧场：栏舍列表为空（ids=%v）", ranchIDs)
		return
	}

	collected, cleaned, produced, harvested := 0, 0, 0, 0
	totalAnimals := 0
	for i := range ranches {
		ranch := ranches[i]
		if ranch == nil {
			continue
		}
		ranchID := ranch.GetRanchInstId()
		totalAnimals += len(ranch.GetAnimals())

		// 1. Collect ready shelf products for this ranch in one request.
		hasCollect := false
		for _, shelf := range ranch.GetShelves() {
			if shelf != nil && shelf.GetCanCollect() {
				hasCollect = true
				break
			}
		}
		if a.opts.DoRanchCollect && hasCollect {
			reply, err := HarvestRanchShelves(a.client, []int64{ranchID})
			if err != nil {
				a.logger.Warnf("牧场：收获货架失败（栏舍#%d）：%v", ranchID, err)
			} else {
				collected++
				applyRanchUpdates(ranches, reply.GetRanches())
				sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
			}
		}

		// 2. Clean all hazards present on this ranch.
		ranch = findRanch(ranches, ranchID)
		hazardIDs := make([]int64, 0, len(ranch.GetHazards()))
		for _, hazard := range ranch.GetHazards() {
			if hazard != nil && hazard.GetHazardId() > 0 {
				hazardIDs = append(hazardIDs, hazard.GetHazardId())
			}
		}
		if a.opts.DoRanchClean && len(hazardIDs) > 0 {
			reply, err := CleanRanch(a.client, state.GID, hazardIDs)
			if err != nil {
				a.logger.Warnf("牧场：清洁栏舍失败（栏舍#%d）：%v", ranchID, err)
			} else {
				cleaned += len(hazardIDs)
				applyRanchUpdates(ranches, reply.GetRanches())
				sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
			}
		}

		// 3. Trigger production and harvest animals one by one, refreshing the local snapshot
		// from every reply so a single animal is never harvested right after being triggered.
		ranch = findRanch(ranches, ranchID)
		if ranch == nil {
			continue
		}
		animalIDs := make([]int32, 0, len(ranch.GetAnimals()))
		for _, animal := range ranch.GetAnimals() {
			if animal != nil {
				animalIDs = append(animalIDs, animal.GetAnimalInstId())
			}
		}
		for _, animalInstID := range animalIDs {
			ranch = findRanch(ranches, ranchID)
			animal := findRanchAnimal(ranch, animalInstID)
			if animal == nil {
				continue
			}
			if a.opts.DoRanchProduce && animalCanProduce(animal) {
				reply, err := TriggerProduce(a.client, state.GID, ranchID, animalInstID)
				if err != nil {
					a.logger.Warnf("牧场：触发生产失败（栏舍#%d 动物#%d）：%v", ranchID, animalInstID, err)
				} else {
					produced++
					applyRanchUpdates(ranches, reply.GetRanches())
					sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
				}
			}
			ranch = findRanch(ranches, ranchID)
			animal = findRanchAnimal(ranch, animalInstID)
			if a.opts.DoRanchHarvest && animal != nil && animal.GetCanHarvest() {
				reply, err := HarvestRanchAnimals(a.client, ranchID, animalInstID)
				if err != nil {
					a.logger.Warnf("牧场：收获动物失败（栏舍#%d 动物#%d）：%v", ranchID, animalInstID, err)
				} else {
					harvested++
					applyRanchUpdates(ranches, reply.GetRanches())
					sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
				}
			}
		}
	}

	// Post-chore maintenance: place cubs, top up grass, use cans and feed animals.
	maint := a.maintainRanches(ranches, facilities)
	upActivated, upCompleted, upUpgraded := 0, 0, 0
	if a.opts.DoRanchUpgrade {
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("牧场升级异常: %v", r)
				}
			}()
			upActivated, upCompleted, upUpgraded = a.maintainRanchUpgrades(facilities, maint.Bag)
		}()
	}
	soldStacks := a.maybeSellRanchProducts()

	parts := make([]string, 0, 12)
	if collected > 0 {
		parts = append(parts, fmt.Sprintf("收产物%d栏", collected))
	}
	if cleaned > 0 {
		parts = append(parts, fmt.Sprintf("清洁%d", cleaned))
	}
	if produced > 0 {
		parts = append(parts, fmt.Sprintf("生产%d", produced))
	}
	if harvested > 0 {
		parts = append(parts, fmt.Sprintf("收获%d", harvested))
	}
	if maint.Placed > 0 {
		parts = append(parts, fmt.Sprintf("放养%d", maint.Placed))
	}
	if maint.GrassAdded > 0 {
		parts = append(parts, fmt.Sprintf("补草%d", maint.GrassAdded))
	}
	if maint.CansUsed > 0 {
		parts = append(parts, fmt.Sprintf("用罐%d", maint.CansUsed))
	}
	if maint.Fed > 0 {
		parts = append(parts, fmt.Sprintf("喂养%d", maint.Fed))
	}
	if soldStacks > 0 {
		parts = append(parts, fmt.Sprintf("出售%d", soldStacks))
	}
	if upActivated > 0 {
		parts = append(parts, fmt.Sprintf("激活设施%d", upActivated))
	}
	if upCompleted > 0 {
		parts = append(parts, fmt.Sprintf("完成升级%d", upCompleted))
	}
	if upUpgraded > 0 {
		parts = append(parts, fmt.Sprintf("升级设施%d", upUpgraded))
	}
	// Recompute totals after placement/feeding for the summary line.
	totalAnimals = 0
	canProduce, canHarvest, canFeed := 0, 0, 0
	for _, ranch := range ranches {
		if ranch == nil {
			continue
		}
		for _, animal := range ranch.GetAnimals() {
			if animal == nil {
				continue
			}
			totalAnimals++
			if animalCanProduce(animal) {
				canProduce++
			}
			if animal.GetCanHarvest() {
				canHarvest++
			}
			if animal.GetCanFeed() && !animal.GetCanHarvest() {
				canFeed++
			}
		}
	}
	if len(parts) > 0 {
		a.logger.Infof("牧场巡查：栏舍 %d，动物 %d → %s", len(ranches), totalAnimals, strings.Join(parts, " / "))
	} else {
		a.logger.Debugf("牧场巡查：栏舍 %d，动物 %d，无待办操作", len(ranches), totalAnimals)
	}
	// Periodic ranch status summary so empty/paused ranches are visible in the console logs.
	if a.lastRanchStatusLog.IsZero() || time.Since(a.lastRanchStatusLog) >= ranchStatusLogInterval {
		a.lastRanchStatusLog = time.Now()
		feedCount, feedCap := 0, 0
		for _, facility := range facilities {
			if fm := facility.GetFeedMachine(); fm != nil {
				feedCount += int(fm.GetFeedCount())
				feedCap += int(facility.GetCapacity())
			}
		}
		cubs, grass, cans := 0, 0, 0
		if maint.Bag != nil {
			cat := a.ranchCatalogForTick()
			if cat != nil {
				for id := range cat.cans {
					cans += int(maint.Bag.counts[id])
				}
			}
			grass = int(maint.Bag.counts[ranchGrassItemID])
			if cat := a.ranchCatalogForTick(); cat != nil {
				for _, animal := range cat.animals {
					if animal.EnableFlag {
						cubs += int(maint.Bag.counts[animal.CubItemID])
					}
				}
			}
		}
		vouchers := 0
		if maint.Bag != nil {
			vouchers = int(maint.Bag.counts[1007])
		}
		a.logger.Debugf("牧场状态：栏舍 %d，动物 %d（可产%d/可收%d/可喂%d），牧草机 %d/%d，背包 幼崽%d/牧草%d/罐头%d/金券%d",
			len(ranches), totalAnimals, canProduce, canHarvest, canFeed, feedCount, feedCap, cubs, grass, cans, vouchers)
	}
	// Publish a structured ranch overview for the status-first console.
	a.captureRanchStatus(ranches, facilities)

	// Ranch daily share, tasks and the free ranch daily benefit run in the ranch scene just
	// before switching back.
	if a.opts.DoRanchShare {
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("牧场分享异常: %v", r)
				}
			}()
			a.maybeClaimRanchShare()
		}()
	}
	if a.opts.DoRanchTasks {
		a.maybeClaimRanchTasks()
		a.maybeClaimRanchDailyBenefit()
	}
}

// ensureFarmScene restores the farm scene before farm RPCs when a previous ranch switch-back
// failed. It returns an error so the patrol skips farm RPCs instead of sending them in the
// wrong global scene.
func (a *Automation) ensureFarmScene() error {
	if !a.sceneNeedsFarm {
		return nil
	}
	if err := switchGlobalScene(a.client, farmSceneID); err != nil {
		return fmt.Errorf("切回农场场景失败：%w", err)
	}
	a.sceneNeedsFarm = false
	return nil
}
