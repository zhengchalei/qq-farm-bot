package farm

import "testing"

// TestRanchCatalogHusbandryAndCans verifies husbandry filtering, value sorting, and the
// normal/organic bucket mapping for canned food items.
func TestRanchCatalogHusbandryAndCans(t *testing.T) {
	cat := &ranchCatalog{
		animals: []ranchAnimalCfg{
			{ID: 60001, Name: "鸡", HusbandryType: "窝", CubItemID: 60001, EnableFlag: true, HarvestExp: 1},
			{ID: 60003, Name: "鹅", HusbandryType: "窝", CubItemID: 60003, EnableFlag: true, HarvestExp: 840},
			{ID: 60099, Name: "禁用", HusbandryType: "窝", CubItemID: 60099, EnableFlag: false, HarvestExp: 9999},
			{ID: 70001, Name: "羊", HusbandryType: "棚", CubItemID: 70001, EnableFlag: true, HarvestExp: 1700},
		},
		cans: map[int64]ranchCanCfg{
			80021: {ID: 80021, FeedType: "无机罐头", SpeedUpSecs: 3600},
			80031: {ID: 80031, FeedType: "有机罐头", SpeedUpSecs: 3600},
		},
	}
	coop := cat.animalsForHusbandry(1)
	if len(coop) != 2 || coop[0].ID != 60003 || coop[1].ID != 60001 {
		t.Fatalf("coop animals = %+v, want enabled sorted by harvest_exp", coop)
	}
	shed := cat.animalsForHusbandry(2)
	if len(shed) != 1 || shed[0].ID != 70001 {
		t.Fatalf("shed animals = %+v, want only 70001", shed)
	}
	if got := cat.cans[80021].bucketType(); got != 2 {
		t.Fatalf("normal can bucket = %d, want 2", got)
	}
	if got := cat.cans[80031].bucketType(); got != 1 {
		t.Fatalf("organic can bucket = %d, want 1", got)
	}
}
