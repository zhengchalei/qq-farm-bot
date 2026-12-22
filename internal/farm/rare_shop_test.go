package farm

import (
	"testing"

	"qqfarm/internal/pb"
)

// TestRareShopGoldBuys checks that only gold-priced seed slots are bought, capped by stock,
// slot limit, per-order cap and available gold; premium currencies are ignored.
func TestRareShopGoldBuys(t *testing.T) {
	goods := []*pb.RefreshShopGoods{
		{Index: 1, ItemId: 20207, ItemCount: 3, PriceId: 1001, Price: 40000, BoughtCount: 3},
		{Index: 2, ItemId: 20108, ItemCount: 2, PriceId: 1004, Price: 10, BoughtCount: 2},
		{Index: 3, ItemId: 9, ItemCount: 1, PriceId: 1001, Price: 5000, BoughtCount: 1},
		{Index: 4, ItemId: 20264, ItemCount: 5, PriceId: 1001, Price: 30000, BoughtCount: 5},
	}
	isSeed := func(id int64) bool { return id != 9 }
	buys := rareShopGoldBuys(goods, 100000, isSeed)
	if len(buys) != 1 {
		t.Fatalf("buys = %+v, want only slot1 (slot4 unaffordable with remaining 20000 gold)", buys)
	}
	if buys[0].Slot.GetIndex() != 1 || buys[0].Count != 2 {
		t.Fatalf("first buy = %+v, want slot1 count2 (100000/40000)", buys[0])
	}
	// With enough gold, per-slot stock caps apply and the second gold slot is bought too.
	buys = rareShopGoldBuys(goods, 1_000_000, isSeed)
	if len(buys) != 2 || buys[0].Count != 3 || buys[1].Slot.GetIndex() != 4 || buys[1].Count != 5 {
		t.Fatalf("full buys = %+v, want slot1x3 and slot4x5", buys)
	}
}
