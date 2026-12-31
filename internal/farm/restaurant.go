package farm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
	"qqfarm/internal/rpb"
)

// Restaurant automation for the QQ餐厅 scene (global_scene_id=3, unlocked after PlayerLogin
// reports scene 3). The routine switches into scene 3, handles ordinary restaurant chores
// (trash, orders, restocking, dish placement, staff wage claims, tasks and free mall gifts)
// and always switches back to the farm scene. New dishes come from the local catalog extracted
// from the official client (gameConfig/RestaurantDishes.json).
const (
	RestaurantService       = "gamepb.restaurantpb.RestaurantService"
	RestaurantRecipeService = "gamepb.restaurantpb.RestaurantRecipeService"
	RestaurantOrderService  = "gamepb.restaurantpb.RestaurantOrderService"
	RestaurantStaffService  = "gamepb.restaurantpb.RestaurantStaffService"
	RestaurantSocialService = "gamepb.restaurantpb.RestaurantSocialService"
	RestaurantStudyService  = "gamepb.restaurantpb.RestaurantStudyService"

	restaurantSceneID     int32 = 3
	restaurantCoinID      int64 = 1034
	restaurantCoinReserve int64 = 10000
	restaurantInterval          = 2 * time.Minute
	restaurantStepDelay         = 350 * time.Millisecond
	restaurantMaxCheckout       = 6
)

// restaurantDish is one entry of gameConfig/RestaurantDishes.json.
type restaurantDish struct {
	Name         string   `json:"name"`
	Type         string   `json:"type"` // "main" or "side"
	Level        int64    `json:"level"`
	Cost         int64    `json:"cost"`
	Profit       int64    `json:"profit"`
	ResearchCost int64    `json:"researchCost"`
	Ingredients  []uint32 `json:"ingredients"`
	CuisineID    int64    `json:"cuisineId"`
	Cond         string   `json:"cond"`
}

// restaurantDishCatalog is the dish master table used for menu placement and restock budgeting.
type restaurantDishCatalog struct {
	dishes map[int64]restaurantDish
	ids    []int64
}

func (c *restaurantDishCatalog) dish(id int64) (restaurantDish, bool) {
	if c == nil {
		return restaurantDish{}, false
	}
	d, ok := c.dishes[id]
	return d, ok
}

func (c *restaurantDishCatalog) name(id int64) string {
	if d, ok := c.dish(id); ok && strings.TrimSpace(d.Name) != "" {
		return d.Name
	}
	return fmt.Sprintf("菜品#%d", id)
}

// restaurantDishCatalogForTick loads the dish catalog once and reloads it when the file changes.
func (a *Automation) restaurantDishCatalogForTick() *restaurantDishCatalog {
	path := filepath.Join(a.store.Dir(), "RestaurantDishes.json")
	info, err := os.Stat(path)
	if err != nil {
		return a.restaurantCatalog
	}
	if a.restaurantCatalog != nil && !info.ModTime().After(a.restaurantCatalogTime) {
		return a.restaurantCatalog
	}
	raw, rerr := os.ReadFile(path)
	if rerr != nil {
		return a.restaurantCatalog
	}
	var dishes map[int64]restaurantDish
	if json.Unmarshal(raw, &dishes) != nil || len(dishes) == 0 {
		return a.restaurantCatalog
	}
	ids := make([]int64, 0, len(dishes))
	for id := range dishes {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	cat := &restaurantDishCatalog{dishes: dishes, ids: ids}
	a.restaurantCatalog = cat
	a.restaurantCatalogTime = info.ModTime()
	return cat
}

// restaurantPatrolNeeded reports whether any restaurant chore switch is enabled.
func (a *Automation) restaurantPatrolNeeded() bool {
	return a.opts.DoRestaurantClean || a.opts.DoRestaurantOrders || a.opts.DoRestaurantRestock ||
		a.opts.DoRestaurantPlace || a.opts.DoRestaurantStaff || a.opts.DoRestaurantTasks || a.opts.DoRestaurantGifts ||
		a.opts.DoRestaurantResearch || a.opts.DoRestaurantHire || a.opts.DoRestaurantStudy ||
		a.opts.DoRestaurantDecor || a.opts.DoRestaurantActivity
}

// GetRestaurant reads the player's own restaurant state.
func GetRestaurant(c *gateway.Client) (*rpb.GetRestaurantReply, error) {
	reply := &rpb.GetRestaurantReply{}
	if err := call(c, RestaurantService, "GetRestaurant", &rpb.GetRestaurantRequest{}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// CleanRestaurantTrash cleans all trashes in the current restaurant. The official client sends
// an explicit empty packed trash_ids field, so the request body is built by hand.
func CleanRestaurantTrash(c *gateway.Client) (*rpb.CleanTrashReply, error) {
	var body []byte
	body = protowire.AppendTag(body, 2, protowire.BytesType)
	body = protowire.AppendBytes(body, nil)
	raw, _, err := c.Request(RestaurantSocialService, "CleanTrash", body)
	if err != nil {
		return nil, err
	}
	reply := &rpb.CleanTrashReply{}
	if err := proto.Unmarshal(raw, reply); err != nil {
		return nil, fmt.Errorf("decode CleanTrash reply: %w", err)
	}
	return reply, nil
}

// ProcessRestaurantOrders checks out the given due orders in one request.
func ProcessRestaurantOrders(c *gateway.Client, checkoutIDs []uint32, nowMs int64) (*rpb.ProcessOrdersReply, error) {
	reply := &rpb.ProcessOrdersReply{}
	req := &rpb.ProcessOrdersRequest{CheckoutOrderIds: checkoutIDs, Timestamp: nowMs}
	if err := call(c, RestaurantOrderService, "ProcessOrders", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// GetAllRecipeProgress reads the player's recipe progress map.
func GetAllRecipeProgress(c *gateway.Client) (*rpb.RecipeProgressOverview, error) {
	reply := &rpb.RecipeProgressOverview{}
	if err := call(c, RestaurantRecipeService, "GetAllRecipeProgress", &rpb.GetAllRecipeProgressRequest{}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// ReplaceRestaurantDish puts dishID on the given menu slot.
func ReplaceRestaurantDish(c *gateway.Client, slotID, dishID int64) (*rpb.ReplaceDishReply, error) {
	reply := &rpb.ReplaceDishReply{}
	req := &rpb.ReplaceDishRequest{SlotId: slotID, DishId: dishID}
	if err := call(c, RestaurantRecipeService, "ReplaceDish", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// RestockRestaurantAll restocks every active slot with the server-side one-click request.
func RestockRestaurantAll(c *gateway.Client) (*rpb.RestockDishReply, error) {
	reply := &rpb.RestockDishReply{}
	req := &rpb.RestockDishRequest{Target: &rpb.RestockDishRequest_All{All: &rpb.RestockDishRequest_Empty{}}}
	if err := call(c, RestaurantRecipeService, "RestockDish", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// RestockRestaurantSlot restocks one menu slot with the given number of dishes.
func RestockRestaurantSlot(c *gateway.Client, slotID, dishID, count int64) (*rpb.RestockDishReply, error) {
	reply := &rpb.RestockDishReply{}
	req := &rpb.RestockDishRequest{Target: &rpb.RestockDishRequest_Slot{Slot: &rpb.RestockDishSlot{
		SlotId: slotID, DishId: dishID, Count: count,
	}}}
	if err := call(c, RestaurantRecipeService, "RestockDish", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// GetRestaurantEmployOverview reads employer and employee states for the current restaurant.
func GetRestaurantEmployOverview(c *gateway.Client) (*rpb.GetEmployOverviewResponse, error) {
	reply := &rpb.GetEmployOverviewResponse{}
	if err := call(c, RestaurantStaffService, "GetEmployOverview", &rpb.GetEmployOverviewRequest{}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// ClaimRestaurantWage claims pending part-time wages.
func ClaimRestaurantWage(c *gateway.Client, employmentIDs []int64) (*rpb.ClaimWageResponse, error) {
	reply := &rpb.ClaimWageResponse{}
	if err := call(c, RestaurantStaffService, "ClaimWage", &rpb.ClaimWageRequest{EmploymentIds: employmentIDs}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// GetRestaurantEmploymentRecords reads finished employment contracts and reward claims.
func GetRestaurantEmploymentRecords(c *gateway.Client) (*rpb.GetEmploymentRecordsResponse, error) {
	reply := &rpb.GetEmploymentRecordsResponse{}
	if err := call(c, RestaurantStaffService, "GetEmploymentRecords", &rpb.GetEmploymentRecordsRequest{}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// ClaimRestaurantEmploymentReward claims pending employer/employee settlement rewards.
func ClaimRestaurantEmploymentReward(c *gateway.Client, employmentIDs []int64) (*rpb.ClaimEmploymentRewardResponse, error) {
	reply := &rpb.ClaimEmploymentRewardResponse{}
	req := &rpb.ClaimEmploymentRewardRequest{EmploymentIds: employmentIDs}
	if err := call(c, RestaurantStaffService, "ClaimEmploymentReward", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// restaurantSlot is a flattened dish slot (main_slot and side_slot).
type restaurantSlot struct {
	SlotID   int64
	Unlocked bool
	Active   bool
	Kind     int32 // 1=main, 2=side
	DishID   int64
	Stock    int64
	MaxStock int64
}

// flattenRestaurantSlots flattens main and side slots in slot-id order.
func flattenRestaurantSlots(slots *rpb.DishSlots) []restaurantSlot {
	if slots == nil {
		return nil
	}
	out := make([]restaurantSlot, 0, len(slots.GetMainSlot())+len(slots.GetSideSlot()))
	add := func(list []*rpb.DishSlot, kind int32) {
		for _, s := range list {
			if s == nil {
				continue
			}
			k := s.GetSlotType()
			if k != 1 && k != 2 {
				k = kind
			}
			out = append(out, restaurantSlot{
				SlotID:   s.GetSlotId(),
				Unlocked: s.GetUnlocked(),
				Active:   s.GetUnlocked() && s.GetCapacity() > 0,
				Kind:     k,
				DishID:   s.GetDishId(),
				Stock:    s.GetRemaining(),
				MaxStock: s.GetCapacity(),
			})
		}
	}
	add(slots.GetMainSlot(), 1)
	add(slots.GetSideSlot(), 2)
	sort.Slice(out, func(i, j int) bool { return out[i].SlotID < out[j].SlotID })
	return out
}

// restaurantCoinBalance reads 美食金币 (1034) from the restaurant-scene bag.
func (a *Automation) restaurantCoinBalance() (int64, error) {
	reply, err := getSceneBag(a.client, restaurantSceneID)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, item := range append(reply.GetPhysicalItems(), reply.GetVirtualItems()...) {
		if item != nil && item.GetId() == restaurantCoinID && item.GetCount() > 0 {
			total += item.GetCount()
		}
	}
	return total, nil
}

// restaurantRestockEntry is one planned restock order.
type restaurantRestockEntry struct {
	SlotID int64
	DishID int64
	Count  int64
	Cost   int64
}

// restaurantRestockPlan fills low dish slots cheapest-need first within budget.
func restaurantRestockPlan(slots []restaurantSlot, budget int64, cat *restaurantDishCatalog) []restaurantRestockEntry {
	if cat == nil || budget <= 0 {
		return nil
	}
	low := make([]restaurantSlot, 0, len(slots))
	for _, s := range slots {
		if s.Active && s.DishID > 0 && s.Stock >= 0 && s.Stock < s.MaxStock {
			low = append(low, s)
		}
	}
	sort.SliceStable(low, func(i, j int) bool {
		ci, cj := low[i].MaxStock, low[j].MaxStock
		if ci <= 0 {
			ci = 1
		}
		if cj <= 0 {
			cj = 1
		}
		li := float64(low[i].Stock) / float64(ci)
		lj := float64(low[j].Stock) / float64(cj)
		if li != lj {
			return li < lj
		}
		return low[i].SlotID < low[j].SlotID
	})
	plan := make([]restaurantRestockEntry, 0, len(low))
	for _, slot := range low {
		dish, ok := cat.dish(slot.DishID)
		if !ok || dish.Cost < 0 {
			continue
		}
		missing := slot.MaxStock - slot.Stock
		if missing <= 0 {
			continue
		}
		count := missing
		if dish.Cost > 0 && budget/dish.Cost < count {
			count = budget / dish.Cost
		}
		if count <= 0 {
			continue
		}
		cost := count * dish.Cost
		plan = append(plan, restaurantRestockEntry{SlotID: slot.SlotID, DishID: slot.DishID, Count: count, Cost: cost})
		budget -= cost
	}
	return plan
}

// restaurantPlacementEntry is one planned ReplaceDish call.
type restaurantPlacementEntry struct {
	SlotID int64
	DishID int64
}

// restaurantPlacementPlan picks dishes to fill empty slots and optionally upgrade active slots
// using mastered main recipes and level-appropriate side dishes (same rule as the dashboard).
func restaurantPlacementPlan(slots []restaurantSlot, recipes map[int64]*rpb.RecipeProgress, level int64, cat *restaurantDishCatalog, fill, upgrade bool) []restaurantPlacementEntry {
	if cat == nil {
		return nil
	}
	taken := map[int64]bool{}
	slotDish := map[int64]int64{}
	for _, s := range slots {
		if s.DishID > 0 {
			taken[s.DishID] = true
			slotDish[s.SlotID] = s.DishID
		}
	}
	candidates := make([]int64, 0, len(cat.ids))
	for _, id := range cat.ids {
		d, ok := cat.dishes[id]
		if !ok || taken[id] || d.Level > level {
			continue
		}
		recipe := recipes[id]
		if recipe != nil && recipe.GetRecipeState() == int32(rpb.RecipeState_RECIPE_STATE_LEVEL_LOCKED) {
			continue
		}
		if d.Type != "side" && (recipe == nil || recipe.GetRecipeState() != int32(rpb.RecipeState_RECIPE_STATE_MASTERED)) {
			continue
		}
		candidates = append(candidates, id)
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		di, dj := cat.dishes[candidates[i]], cat.dishes[candidates[j]]
		if di.Level != dj.Level {
			return di.Level > dj.Level
		}
		if di.Profit != dj.Profit {
			return di.Profit > dj.Profit
		}
		return candidates[i] < candidates[j]
	})
	ordered := append([]restaurantSlot(nil), slots...)
	sort.SliceStable(ordered, func(i, j int) bool {
		li, lj := int64(0), int64(0)
		if d, ok := cat.dish(ordered[i].DishID); ok {
			li = d.Level
		}
		if d, ok := cat.dish(ordered[j].DishID); ok {
			lj = d.Level
		}
		if li != lj {
			return li < lj
		}
		return ordered[i].SlotID < ordered[j].SlotID
	})
	plan := make([]restaurantPlacementEntry, 0)
	for _, slot := range ordered {
		if !slot.Unlocked || (slot.Kind != 1 && slot.Kind != 2) {
			continue
		}
		if slot.DishID != 0 {
			if !upgrade || !slot.Active {
				continue
			}
			if _, ok := cat.dish(slot.DishID); !ok {
				continue
			}
		} else if !fill {
			continue
		}
		oldDish, _ := cat.dish(slot.DishID)
		var chosen int64
		for _, id := range candidates {
			if taken[id] {
				continue
			}
			d := cat.dishes[id]
			kind := int32(1)
			if d.Type == "side" {
				kind = 2
			}
			if kind != slot.Kind {
				continue
			}
			if slot.DishID != 0 {
				if !(d.Level > oldDish.Level || (slot.Stock <= 0 && d.Level == oldDish.Level && d.Profit > oldDish.Profit)) {
					continue
				}
			}
			chosen = id
			break
		}
		if chosen > 0 {
			taken[chosen] = true
			plan = append(plan, restaurantPlacementEntry{SlotID: slot.SlotID, DishID: chosen})
		}
	}
	return plan
}

// patrolRestaurant switches into the restaurant scene, runs enabled restaurant chores and always
// tries to return to the farm scene so the farm patrol keeps working.
func (a *Automation) patrolRestaurant() {
	if err := switchGlobalScene(a.client, restaurantSceneID); err != nil {
		a.logger.Warnf("餐厅：进入餐厅场景失败：%v", err)
		return
	}
	a.sceneNeedsFarm = true
	defer func() {
		if err := switchGlobalScene(a.client, farmSceneID); err != nil {
			a.logger.Warnf("餐厅：切回农场场景失败，下轮巡田前重试：%v", err)
			return
		}
		a.sceneNeedsFarm = false
	}()

	reply, err := GetRestaurant(a.client)
	if err != nil {
		a.logger.Debugf("餐厅：读取餐厅信息失败：%v", err)
		return
	}
	rest := reply.GetRestaurant()
	if rest == nil || rest.GetProfile() == nil || strings.TrimSpace(rest.GetProfile().GetName()) == "" {
		a.logger.Debugf("餐厅：尚未开设餐厅，跳过")
		return
	}

	actions := make([]string, 0, 8)
	cat := a.restaurantDishCatalogForTick()

	// 1. Clean trashes in our own restaurant.
	if a.opts.DoRestaurantClean && len(rest.GetSocial().GetTrashes()) > 0 {
		cleanReply, cerr := CleanRestaurantTrash(a.client)
		if cerr != nil {
			a.logger.Warnf("餐厅：清理垃圾失败：%v", cerr)
		} else if n := cleanReply.GetCleanedCount(); n > 0 {
			actions = append(actions, fmt.Sprintf("清理垃圾%d", n))
			if text := a.formatTravelRewards(cleanReply.GetRewards()); text != "" {
				a.logger.Infof("餐厅：清理垃圾 %d 处 → %s", n, text)
			}
			time.Sleep(restaurantStepDelay)
		}
	}

	// 1.5. Clean social items placed in our own restaurant.
	if a.opts.DoRestaurantClean && len(rest.GetSocial().GetSocialItems()) > 0 {
		cleanReply, cerr := CleanRestaurantSocialItems(a.client)
		if cerr != nil {
			a.logger.Debugf("餐厅：清理社交物品失败：%v", cerr)
		} else if n := cleanReply.GetCleanedCount(); n > 0 {
			actions = append(actions, fmt.Sprintf("清理社交物品%d", n))
			a.logger.Infof("餐厅：清理社交物品 %d 件", n)
			time.Sleep(restaurantStepDelay)
		}
	}

	// 2. Check out due orders (max six per round).
	if a.opts.DoRestaurantOrders {
		nowMs := a.client.ServerNowSec() * 1000
		due := make([]uint32, 0, restaurantMaxCheckout)
		for _, order := range rest.GetOpenOrders() {
			if order == nil {
				continue
			}
			id := order.GetOrderId()
			if id <= 0 || id > 0xffffffff {
				continue
			}
			if order.GetCheckoutAtMs() > 0 && order.GetCheckoutAtMs() <= nowMs {
				due = append(due, uint32(id))
				if len(due) >= restaurantMaxCheckout {
					break
				}
			}
		}
		for i, id := range due {
			orderReply, oerr := ProcessRestaurantOrders(a.client, []uint32{id}, nowMs)
			if oerr != nil {
				a.logger.Warnf("餐厅：订单 #%d 结账失败：%v", id, oerr)
				break
			}
			if len(orderReply.GetRejectedOrders()) > 0 {
				continue
			}
			actions = append(actions, fmt.Sprintf("结账订单#%d", id))
			if text := a.formatTravelRewards(orderReply.GetRewards()); text != "" {
				a.logger.Infof("餐厅：订单 #%d 已结账 → %s", id, text)
			}
			if i < len(due)-1 {
				time.Sleep(restaurantStepDelay)
			}
		}
	}

	slots := flattenRestaurantSlots(rest.GetDishSlots())

	var recipeOverview *rpb.RecipeProgressOverview
	// 3. Fill empty slots / upgrade active slots with better dishes.
	if a.opts.DoRestaurantPlace && cat != nil {
		overview, rerr := GetAllRecipeProgress(a.client)
		if rerr != nil {
			a.logger.Debugf("餐厅：读取菜谱进度失败：%v", rerr)
		} else {
			recipeOverview = overview
			plan := restaurantPlacementPlan(slots, overview.GetRecipes(), rest.GetProfile().GetLevel(), cat, true, true)
			for _, item := range plan {
				if _, derr := ReplaceRestaurantDish(a.client, item.SlotID, item.DishID); derr != nil {
					a.logger.Warnf("餐厅：槽位 #%d 上架「%s」失败：%v", item.SlotID, cat.name(item.DishID), derr)
					continue
				}
				actions = append(actions, "上架"+cat.name(item.DishID))
				a.logger.Infof("餐厅：槽位 #%d 上架「%s」", item.SlotID, cat.name(item.DishID))
				time.Sleep(restaurantStepDelay)
			}
			if len(plan) > 0 {
				if fresh, ferr := GetRestaurant(a.client); ferr == nil && fresh.GetRestaurant() != nil {
					rest = fresh.GetRestaurant()
					slots = flattenRestaurantSlots(rest.GetDishSlots())
				}
			}
		}
	}

	// 3.5. Trial and research researchable main dishes.
	if a.opts.DoRestaurantResearch && cat != nil {
		if recipeOverview == nil {
			if overview, rerr := GetAllRecipeProgress(a.client); rerr == nil {
				recipeOverview = overview
			} else {
				a.logger.Debugf("餐厅：读取菜谱进度失败：%v", rerr)
			}
		}
		if recipeOverview != nil && a.maybeResearchRestaurantRecipes(rest.GetProfile().GetLevel(), cat, recipeOverview) {
			actions = append(actions, "研发菜谱")
		}
	}

	// 4. Restock low slots within 美食金币 budget minus reserve.
	if a.opts.DoRestaurantRestock && cat != nil {
		hasLow := false
		for _, s := range slots {
			if s.Active && s.DishID > 0 && s.Stock < s.MaxStock {
				hasLow = true
				break
			}
		}
		if hasLow {
			coins, berr := a.restaurantCoinBalance()
			if berr != nil {
				a.logger.Debugf("餐厅：读取餐厅背包失败：%v", berr)
			} else {
				budget := coins - restaurantCoinReserve
				if budget > 0 {
					plan := restaurantRestockPlan(slots, budget, cat)
					if len(plan) > 0 {
						missingBySlot := map[int64]int64{}
						lowCount := 0
						for _, s := range slots {
							if s.Active && s.DishID > 0 && s.Stock < s.MaxStock {
								missingBySlot[s.SlotID] = s.MaxStock - s.Stock
								lowCount++
							}
						}
						fullCover := len(plan) == lowCount
						for _, item := range plan {
							if item.Count != missingBySlot[item.SlotID] {
								fullCover = false
								break
							}
						}
						if fullCover {
							// Budget covers every low slot: one-click restock everything.
							if rep, rerr := RestockRestaurantAll(a.client); rerr != nil {
								a.logger.Warnf("餐厅：一键补货失败：%v", rerr)
							} else {
								spent := int64(0)
								for _, c := range rep.GetCosts() {
									if c != nil && c.GetId() == restaurantCoinID {
										spent += c.GetCount()
									}
								}
								actions = append(actions, fmt.Sprintf("一键补货%d槽", len(plan)))
								if spent > 0 {
									a.logger.Infof("餐厅：一键补货 %d 个槽位，消耗 美食金币×%d", len(plan), spent)
								} else {
									a.logger.Infof("餐厅：一键补货 %d 个槽位", len(plan))
								}
							}
						} else {
							item := plan[0]
							if rep, rerr := RestockRestaurantSlot(a.client, item.SlotID, item.DishID, item.Count); rerr != nil {
								a.logger.Warnf("餐厅：补货「%s」失败：%v", cat.name(item.DishID), rerr)
							} else {
								spent := int64(0)
								for _, c := range rep.GetCosts() {
									if c != nil && c.GetId() == restaurantCoinID {
										spent += c.GetCount()
									}
								}
								actions = append(actions, fmt.Sprintf("补货%s×%d", cat.name(item.DishID), item.Count))
								a.logger.Infof("餐厅：为「%s」补货 ×%d（消耗 美食金币×%d）", cat.name(item.DishID), item.Count, spent)
							}
						}
						time.Sleep(restaurantStepDelay)
					}
				}
			}
		}
	}

	// 5. Claim part-time wages and employment settlement rewards.
	if a.opts.DoRestaurantStaff {
		if ov, oerr := GetRestaurantEmployOverview(a.client); oerr != nil {
			a.logger.Debugf("餐厅：读取员工概览失败：%v", oerr)
		} else {
			emp := ov.GetEmployeeState()
			wageIDs := make([]int64, 0)
			for _, e := range append(append([]*rpb.Employment(nil), emp.GetActive()...), emp.GetHistory()...) {
				if e != nil && e.GetStatus() == 2 && e.GetEmploymentId() > 0 {
					wageIDs = append(wageIDs, e.GetEmploymentId())
				}
			}
			if len(wageIDs) > 0 {
				if wr, werr := ClaimRestaurantWage(a.client, wageIDs); werr != nil {
					a.logger.Warnf("餐厅：领取兼职工资失败：%v", werr)
				} else if len(wr.GetEmploymentIds()) > 0 {
					text := ""
					if wr.GetWage() != nil {
						text = a.formatTravelRewards([]*pb.Item{wr.GetWage()})
					}
					if text != "" {
						a.logger.Infof("餐厅：领取兼职工资 %d 份 → %s", len(wr.GetEmploymentIds()), text)
					} else {
						a.logger.Infof("餐厅：领取兼职工资 %d 份", len(wr.GetEmploymentIds()))
					}
					actions = append(actions, "领兼职工资")
					time.Sleep(restaurantStepDelay)
				}
			}
		}
		if recs, rerr := GetRestaurantEmploymentRecords(a.client); rerr == nil {
			rewardIDs := make([]int64, 0)
			for _, r := range recs.GetRecords() {
				if r != nil && r.GetClaimedAt() == 0 && len(r.GetClaimableRewards()) > 0 && r.GetEmploymentId() > 0 {
					rewardIDs = append(rewardIDs, r.GetEmploymentId())
				}
			}
			if len(rewardIDs) > 0 {
				if cr, cerr := ClaimRestaurantEmploymentReward(a.client, rewardIDs); cerr != nil {
					a.logger.Warnf("餐厅：领取雇佣结算奖励失败：%v", cerr)
				} else if len(cr.GetEmploymentIds()) > 0 || len(cr.GetRewards()) > 0 {
					text := a.formatTravelRewards(cr.GetRewards())
					if text != "" {
						a.logger.Infof("餐厅：领取雇佣结算奖励 → %s", text)
					} else {
						a.logger.Infof("餐厅：领取雇佣结算奖励")
					}
					actions = append(actions, "领雇佣结算")
					time.Sleep(restaurantStepDelay)
				}
			}
		}
	}

	// 5.5. Rebalance staff roles and hire affordable NPCs for vacant roles.
	if a.opts.DoRestaurantHire {
		actions = append(actions, a.runRestaurantHireStep(rest)...)
	}

	// 6. Complete and claim restaurant tasks (TaskService with global_scene_id=3).
	if a.opts.DoRestaurantTasks {
		if info, terr := GetTaskInfo(a.client, restaurantSceneID); terr != nil {
			a.logger.Debugf("餐厅任务：读取任务失败：%v", terr)
		} else if claimed := a.claimRestaurantTasks(info); claimed > 0 {
			actions = append(actions, fmt.Sprintf("餐厅任务%d", claimed))
		}
	}

	// 6.5. Claim 开业大吉 / 爆单计划 activity rewards.
	if a.opts.DoRestaurantActivity {
		actions = append(actions, a.runRestaurantActivityStep()...)
	}

	// 7. Claim free daily gifts / share-ready opening share from all restaurant mall tabs.
	if a.opts.DoRestaurantGifts {
		profiles, perr := GetMallProfiles(a.client, restaurantSceneID)
		if perr != nil {
			a.logger.Debugf("餐厅商城：读取商城页签失败，使用默认槽位 8/9：%v", perr)
		}
		for _, slot := range restaurantMallSlots(profiles) {
			goods, gerr := GetMallGoods(a.client, slot, true, restaurantSceneID)
			if gerr != nil {
				a.logger.Debugf("餐厅商城：读取槽位 %d 失败：%v", slot, gerr)
				continue
			}
			for _, g := range restaurantFreeDailyGifts(goods) {
				name := strings.TrimSpace(g.GetName())
				if name == "" {
					name = "免费礼包"
				}
				reply, perr := PurchaseMallGoods(a.client, g.GetGoodsId(), 1)
				if perr != nil {
					a.logger.Warnf("餐厅商城：领取「%s」失败：%v", name, perr)
					continue
				}
				if !reply.GetSuccess() {
					continue
				}
				rewards := reply.GetRewardItems()
				if len(rewards) == 0 {
					rewards = g.GetRewardItems()
				}
				if text := a.formatTravelRewards(rewards); text != "" {
					a.logger.Infof("餐厅商城：领取「%s」→ %s", name, text)
				} else {
					a.logger.Infof("餐厅商城：领取「%s」", name)
				}
				actions = append(actions, "餐厅福利"+name)
				time.Sleep(restaurantStepDelay)
			}
		}
	}

	// 8. Use decor/takeout items from the restaurant bag in our own restaurant.
	if a.opts.DoRestaurantDecor {
		actions = append(actions, a.runRestaurantDecorStep()...)
	}

	// 9. Sell sellable items from the restaurant bag (server show.sells metadata).
	if n := a.maybeSellRestaurantItems(); n > 0 {
		actions = append(actions, fmt.Sprintf("餐厅出售%d", n))
	}

	// 10. Recall finished study tasks and dispatch a new learnable dish.
	if a.opts.DoRestaurantStudy {
		actions = append(actions, a.runRestaurantStudyStep(rest.GetProfile().GetLevel(), cat)...)
	}

	// Publish a structured restaurant overview for the status-first console.
	a.captureRestaurantStatus(rest, cat)

	if len(actions) > 0 {
		a.logger.Infof("餐厅巡查：%s", strings.Join(actions, " / "))
	} else {
		a.logger.Debugf("餐厅巡查：暂无待处理事项")
	}
}
