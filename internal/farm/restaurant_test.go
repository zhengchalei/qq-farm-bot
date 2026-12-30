package farm

import (
	"testing"

	"qqfarm/internal/rpb"
)

// testRestaurantCatalog builds a small dish catalog for plan tests.
func testRestaurantCatalog() *restaurantDishCatalog {
	return &restaurantDishCatalog{
		dishes: map[int64]restaurantDish{
			1: {Name: "白开水", Type: "side", Level: 1, Cost: 0, Profit: 5},
			2: {Name: "酸辣土豆丝", Type: "main", Level: 1, Cost: 10, Profit: 10},
			3: {Name: "珍珠奶茶", Type: "side", Level: 4, Cost: 15, Profit: 20},
			4: {Name: "宫保鸡丁", Type: "main", Level: 5, Cost: 20, Profit: 50},
		},
		ids: []int64{1, 2, 3, 4},
	}
}

// TestRestaurantRestockPlan verifies low-stock ordering, budget capping, and skipping free/unknown dishes.
func TestRestaurantRestockPlan(t *testing.T) {
	cat := testRestaurantCatalog()
	slots := []restaurantSlot{
		{SlotID: 1, Unlocked: true, Active: true, Kind: 1, DishID: 2, Stock: 0, MaxStock: 5},
		{SlotID: 2, Unlocked: true, Active: true, Kind: 2, DishID: 1, Stock: 1, MaxStock: 5},
		{SlotID: 3, Unlocked: true, Active: true, Kind: 2, DishID: 99, Stock: 0, MaxStock: 5}, // unknown dish cost
	}
	plan := restaurantRestockPlan(slots, 25, cat)
	if len(plan) != 2 {
		t.Fatalf("plan = %+v, want 2 entries", plan)
	}
	// Slot 1 has the lowest stock ratio (0/5) and costs 10 each; budget 25 only allows 2 units.
	if plan[0].SlotID != 1 || plan[0].Count != 2 || plan[0].Cost != 20 {
		t.Fatalf("unexpected first entry: %+v", plan[0])
	}
	// Slot 2 has a free dish (cost 0), so it is restocked in full after slot 1.
	if plan[1].SlotID != 2 || plan[1].Count != 4 || plan[1].Cost != 0 {
		t.Fatalf("unexpected second entry: %+v", plan[1])
	}
	if got := restaurantRestockPlan(slots, 0, cat); len(got) != 0 {
		t.Fatalf("zero budget should not restock: %+v", got)
	}
}

// TestRestaurantPlacementPlan verifies empty-slot filling and level/profit upgrade rules.
func TestRestaurantPlacementPlan(t *testing.T) {
	cat := testRestaurantCatalog()
	recipes := map[int64]*rpb.RecipeProgress{
		2: {DishId: 2, RecipeState: int32(rpb.RecipeState_RECIPE_STATE_MASTERED)},
		4: {DishId: 4, RecipeState: int32(rpb.RecipeState_RECIPE_STATE_MASTERED)},
	}
	slots := []restaurantSlot{
		{SlotID: 1, Unlocked: true, Active: true, Kind: 1, DishID: 0, MaxStock: 5},
		{SlotID: 2, Unlocked: true, Active: true, Kind: 2, DishID: 0, MaxStock: 5},
	}
	plan := restaurantPlacementPlan(slots, recipes, 5, cat, true, true)
	if len(plan) != 2 {
		t.Fatalf("plan = %+v, want 2 entries", plan)
	}
	bySlot := map[int64]int64{}
	for _, p := range plan {
		bySlot[p.SlotID] = p.DishID
	}
	if bySlot[1] != 4 || bySlot[2] != 3 {
		t.Fatalf("unexpected placement: %+v", bySlot)
	}

	// An active slot with a mastered better main dish gets upgraded; an empty-slot plan stays
	// untouched when fill is disabled.
	upgradeSlots := []restaurantSlot{
		{SlotID: 1, Unlocked: true, Active: true, Kind: 1, DishID: 2, Stock: 5, MaxStock: 5},
		{SlotID: 2, Unlocked: true, Active: true, Kind: 2, DishID: 0, MaxStock: 5},
	}
	plan = restaurantPlacementPlan(upgradeSlots, recipes, 5, cat, false, true)
	found := false
	for _, p := range plan {
		if p.SlotID == 1 && p.DishID == 4 {
			found = true
		}
		if p.SlotID == 2 {
			t.Fatalf("empty slot should not be filled when fill=false: %+v", p)
		}
	}
	if !found {
		t.Fatalf("expected slot 1 upgrade to dish 4, got %+v", plan)
	}
}
