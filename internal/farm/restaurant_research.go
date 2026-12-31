package farm

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
	"qqfarm/internal/rpb"
)

// Restaurant recipe research automation: for researchable main dishes, try ingredient
// combinations with TrialRecipe until the server confirms a match, then start ResearchRecipe
// using 美食金币 only (keeping the configured reserve).
const (
	restaurantRecipeCheckGap    = 3 * time.Minute
	restaurantRecipeBackoff     = 10 * time.Minute
	restaurantRecipePerRound    = 2
	restaurantRecipeMaxTrials   = 4
	restaurantRecipeMaxIngred   = 4
	restaurantInvalidTrialCount = "1054209"
)

// recipeTrialState remembers trial attempts for one recipe during this process.
type recipeTrialState struct {
	Failed        [][]uint32
	Matches       []uint32
	Known         []uint32
	RequiredCount int
	LastTrialAt   time.Time
}

// TrialRestaurantRecipe tries one ingredient combination for a dish.
func TrialRestaurantRecipe(c *gateway.Client, dishID int64, ingredientIDs []uint32) (*rpb.TrialRecipeReply, error) {
	reply := &rpb.TrialRecipeReply{}
	req := &rpb.TrialRecipeRequest{DishId: dishID, IngredientIds: ingredientIDs}
	if err := call(c, RestaurantRecipeService, "TrialRecipe", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// RevealRestaurantRecipe buys a recipe hint from the server.
func RevealRestaurantRecipe(c *gateway.Client, dishID int64) (*rpb.RevealRecipeReply, error) {
	reply := &rpb.RevealRecipeReply{}
	req := &rpb.RevealRecipeRequest{DishId: dishID}
	if err := call(c, RestaurantRecipeService, "RevealRecipe", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// ResearchRestaurantRecipe starts recipe research for a matched dish.
func ResearchRestaurantRecipe(c *gateway.Client, dishID int64) (*rpb.ResearchRecipeReply, error) {
	reply := &rpb.ResearchRecipeReply{}
	req := &rpb.ResearchRecipeRequest{DishId: dishID}
	if err := call(c, RestaurantRecipeService, "ResearchRecipe", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// recipeIngredientKey canonicalizes an ingredient id set for deduplication.
func recipeIngredientKey(ids []uint32) string {
	sorted := append([]uint32(nil), ids...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	parts := make([]string, len(sorted))
	for i, id := range sorted {
		parts[i] = strconv.FormatUint(uint64(id), 10)
	}
	return strings.Join(parts, ",")
}

// dedupeIngredientIDs removes zero and duplicate ingredient ids while preserving order.
func dedupeIngredientIDs(ids []uint32) []uint32 {
	seen := map[uint32]bool{}
	out := make([]uint32, 0, len(ids))
	for _, id := range ids {
		if id == 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func recipeTrialRejected(history *recipeTrialState, ids []uint32) bool {
	key := recipeIngredientKey(ids)
	for _, attempt := range history.Failed {
		if recipeIngredientKey(attempt) == key {
			return true
		}
	}
	return false
}

func recipeMaxTrials(poolSize, requiredCount int) int {
	if requiredCount < 1 {
		requiredCount = 1
	}
	if poolSize < 1 {
		poolSize = 1
	}
	n := (poolSize+requiredCount-1)/requiredCount + 2
	if n < 4 {
		n = 4
	}
	return n
}

// nextRecipeTrial picks the next candidate ingredient combination, mirroring the official
// reference strategy: reuse the last combination, then combine confirmed matches with fresh
// ingredients from the dish's candidate pool.
func nextRecipeTrial(pool []uint32, previous []uint32, history *recipeTrialState, targetCountOverride int) []uint32 {
	pool = dedupeIngredientIDs(pool)
	previous = dedupeIngredientIDs(previous)
	if len(history.Known) > 0 && !recipeTrialRejected(history, history.Known) {
		return append([]uint32(nil), history.Known...)
	}
	inferred := history.RequiredCount
	if inferred == 0 && len(previous) >= 1 && len(previous) <= restaurantRecipeMaxIngred {
		inferred = len(previous)
	}
	poolSize := len(pool)
	if poolSize == 0 {
		poolSize = restaurantRecipeMaxIngred
	}
	target := targetCountOverride
	if target <= 0 {
		target = inferred
		if target <= 0 {
			target = restaurantRecipeMaxIngred
		}
	}
	if target > poolSize {
		target = poolSize
	}
	if target < 1 {
		target = 1
	}
	if targetCountOverride <= 0 && len(previous) == target && !recipeTrialRejected(history, previous) {
		return previous
	}
	if len(history.Known) > 0 || len(history.Failed) >= recipeMaxTrials(poolSize, target) {
		return nil
	}
	used := map[uint32]bool{}
	for _, attempt := range history.Failed {
		for _, id := range attempt {
			used[id] = true
		}
	}
	poolSet := map[uint32]bool{}
	for _, id := range pool {
		poolSet[id] = true
	}
	matches := []uint32{}
	for _, id := range dedupeIngredientIDs(history.Matches) {
		if len(pool) == 0 || poolSet[id] {
			matches = append(matches, id)
		}
	}
	matchedSet := map[uint32]bool{}
	for _, id := range matches {
		matchedSet[id] = true
	}
	next := append([]uint32(nil), matches...)
	for _, id := range pool {
		if len(next) >= target {
			break
		}
		if used[id] || matchedSet[id] {
			continue
		}
		next = append(next, id)
	}
	if len(next) < target || recipeTrialRejected(history, next) {
		return nil
	}
	return next
}

// recipeResearchCandidates returns researchable main dishes sorted by level/proficiency.
func recipeResearchCandidates(overview *rpb.RecipeProgressOverview, level int64, cat *restaurantDishCatalog) []*rpb.RecipeProgress {
	if overview == nil || cat == nil {
		return nil
	}
	out := []*rpb.RecipeProgress{}
	for id, recipe := range overview.GetRecipes() {
		if recipe == nil || recipe.GetRecipeState() != int32(rpb.RecipeState_RECIPE_STATE_RESEARCHABLE) {
			continue
		}
		dish, ok := cat.dish(id)
		if !ok || dish.Type == "side" || dish.Level > level || len(dish.Ingredients) == 0 {
			continue
		}
		out = append(out, recipe)
	}
	sort.SliceStable(out, func(i, j int) bool {
		di, _ := cat.dish(out[i].GetDishId())
		dj, _ := cat.dish(out[j].GetDishId())
		if di.Level != dj.Level {
			return di.Level > dj.Level
		}
		if out[i].GetProficiency() != out[j].GetProficiency() {
			return out[i].GetProficiency() > out[j].GetProficiency()
		}
		return out[i].GetDishId() < out[j].GetDishId()
	})
	return out
}

// researchCostTotal validates research costs as 美食金币-only and returns the total.
func researchCostTotal(items []*pb.Item) (int64, bool) {
	if len(items) == 0 {
		return 0, false
	}
	total := int64(0)
	for _, item := range items {
		if item == nil || item.GetId() != restaurantCoinID || item.GetCount() <= 0 {
			return 0, false
		}
		total += item.GetCount()
	}
	return total, total > 0
}

// maybeResearchRestaurantRecipes runs one bounded recipe trial/research pass. It returns true
// when a research task was started.
func (a *Automation) maybeResearchRestaurantRecipes(level int64, cat *restaurantDishCatalog, overview *rpb.RecipeProgressOverview) bool {
	if !a.opts.DoRestaurantResearch || a.client == nil || overview == nil || cat == nil {
		return false
	}
	now := time.Now()
	if now.Before(a.recipeResearchBackoff) || (!a.lastRecipeResearch.IsZero() && now.Sub(a.lastRecipeResearch) < restaurantRecipeCheckGap) {
		return false
	}
	a.lastRecipeResearch = now
	for _, recipe := range overview.GetRecipes() {
		if recipe != nil && recipe.GetRecipeState() == int32(rpb.RecipeState_RECIPE_STATE_RESEARCHING) {
			a.logger.Debugf("餐厅研发：已有菜品在研发中，稍后再试")
			return false
		}
	}
	candidates := recipeResearchCandidates(overview, level, cat)
	if len(candidates) == 0 {
		a.logger.Debugf("餐厅研发：暂无可研发菜谱")
		return false
	}
	coins, err := a.restaurantCoinBalance()
	if err != nil {
		a.logger.Debugf("餐厅研发：读取美食金币失败：%v", err)
		return false
	}
	budget := coins - restaurantCoinReserve
	if budget <= 0 {
		a.logger.Debugf("餐厅研发：美食金币余额不足（保留 %d），暂不研发", restaurantCoinReserve)
		return false
	}
	if a.recipeTrials == nil {
		a.recipeTrials = map[int64]*recipeTrialState{}
	}
	recipesTried, totalTrials := 0, 0
	for _, recipe := range candidates {
		if recipesTried >= restaurantRecipePerRound || totalTrials >= restaurantRecipeMaxTrials {
			break
		}
		dishID := recipe.GetDishId()
		dish, _ := cat.dish(dishID)
		name := cat.name(dishID)
		history := a.recipeTrials[dishID]
		if history == nil {
			history = &recipeTrialState{}
			a.recipeTrials[dishID] = history
		}
		previous := []uint32{}
		if tp := recipe.GetTrialProgress(); tp != nil {
			for _, id := range tp.GetIngredientIds() {
				if id > 0 {
					previous = append(previous, id)
				}
			}
			if history.RequiredCount == 0 && len(previous) >= 1 && len(previous) <= restaurantRecipeMaxIngred {
				history.RequiredCount = len(previous)
			}
		}
		recipesTried++
		probeCount := history.RequiredCount
		if probeCount <= 0 {
			probeCount = len(dish.Ingredients)
			if probeCount > restaurantRecipeMaxIngred {
				probeCount = restaurantRecipeMaxIngred
			}
			if probeCount < 1 {
				probeCount = 1
			}
		}
		triedThisRecipe := false
		for totalTrials < restaurantRecipeMaxTrials {
			ingredients := nextRecipeTrial(dish.Ingredients, previous, history, func() int {
				if history.RequiredCount > 0 {
					return 0
				}
				return probeCount
			}())
			if len(ingredients) == 0 {
				break
			}
			reply, terr := TrialRestaurantRecipe(a.client, dishID, ingredients)
			totalTrials++
			if terr != nil {
				if strings.Contains(terr.Error(), restaurantInvalidTrialCount) || strings.Contains(terr.Error(), "试配食材种类数错误") {
					if history.RequiredCount == 0 && probeCount > 1 {
						probeCount--
						continue
					}
				} else {
					a.logger.Debugf("餐厅研发：试做「%s」失败：%v", name, terr)
					a.recipeResearchBackoff = now.Add(restaurantRecipeBackoff)
				}
				break
			}
			triedThisRecipe = true
			history.LastTrialAt = time.Now()
			slotCount := len(reply.GetSlots())
			if slotCount == 0 {
				slotCount = len(ingredients)
			}
			if slotCount >= 1 && slotCount <= restaurantRecipeMaxIngred {
				history.RequiredCount = slotCount
			}
			if !reply.GetMatched() {
				for _, slot := range reply.GetSlots() {
					if slot == nil || !slot.GetMatch() || slot.GetIngredientId() <= 0 || slot.GetIngredientId() > 2147483647 {
						continue
					}
					matchedID := uint32(slot.GetIngredientId())
					found := false
					for _, existing := range history.Matches {
						if existing == matchedID {
							found = true
							break
						}
					}
					if !found {
						history.Matches = append(history.Matches, matchedID)
					}
				}
				history.Failed = append(history.Failed, append([]uint32(nil), ingredients...))
				continue
			}
			history.Known = append([]uint32(nil), ingredients...)
			cost, okCost := researchCostTotal(reply.GetResearchCost())
			if !okCost {
				a.logger.Debugf("餐厅研发：「%s」试配成功但缺少有效的美食金币报价", name)
				break
			}
			if cost > budget {
				a.logger.Debugf("餐厅研发：「%s」研发费用 %d 超过可用预算 %d", name, cost, budget)
				break
			}
			if _, rerr := ResearchRestaurantRecipe(a.client, dishID); rerr != nil {
				a.logger.Warnf("餐厅研发：研发「%s」失败：%v", name, rerr)
				break
			}
			budget -= cost
			a.logger.Infof("餐厅研发：开始研发「%s」（Lv.%d，消耗 %d 美食金币）", name, dish.Level, cost)
			time.Sleep(restaurantStepDelay)
			return true
		}
		if triedThisRecipe {
			a.logger.Debugf("餐厅研发：「%s」已试做 %d 次（命中 %d/%d）", name, len(history.Failed), len(history.Matches), history.RequiredCount)
		}
	}
	a.logger.Debugf("餐厅研发：本轮未完成研发（试做 %d 次）", totalTrials)
	return false
}
