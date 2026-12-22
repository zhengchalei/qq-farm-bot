package farm

import (
	"testing"

	"qqfarm/internal/pb"
)

// TestFreeDailyGiftFilter covers the free-gift eligibility rules (zero price, free, available,
// unused quota, no ad/share-only gate).
func TestFreeDailyGiftFilter(t *testing.T) {
	base := func() *pb.MallGoods {
		return &pb.MallGoods{
			GoodsId: 2013, Name: "每日福利", IsFree: true, IsAvailable: true,
			Price:         &pb.Item{Id: 0, Count: 0},
			PurchaseLimit: &pb.PurchaseLimit{LimitType: 1, LimitCount: 1, BoughtCount: 0},
			RewardItems:   []*pb.Item{{Id: 80021, Count: 5}},
		}
	}
	if !isFreeDailyGift(base()) {
		t.Fatalf("base free gift should be claimable")
	}
	exhausted := base()
	exhausted.PurchaseLimit.BoughtCount = 1
	if isFreeDailyGift(exhausted) {
		t.Fatalf("exhausted daily limit must be skipped")
	}
	paid := base()
	paid.IsFree = false
	paid.Price = &pb.Item{Id: 1002, Count: 60}
	if isFreeDailyGift(paid) {
		t.Fatalf("paid goods must not be treated as free gift")
	}
	adOnly := base()
	adOnly.AdOnly = true
	if isFreeDailyGift(adOnly) {
		t.Fatalf("ad-only gift must be skipped")
	}
	shareOnly := base()
	shareOnly.Share = &pb.MallShareInfo{ShareOnly: true}
	if isFreeDailyGift(shareOnly) {
		t.Fatalf("share-only gift must be skipped")
	}
	if len(freeDailyGifts([]*pb.MallGoods{base(), exhausted, paid})) != 1 {
		t.Fatalf("filter should keep exactly the one claimable gift")
	}
}

// TestFindActivitySeedPackOffer picks the 点券 offer rewarding 黑布林种子 (20017).
func TestFindActivitySeedPackOffer(t *testing.T) {
	goods := []*pb.MallGoods{
		{GoodsId: 1, IsAvailable: true, IsFree: true, Price: &pb.Item{Count: 0}, RewardItems: []*pb.Item{{Id: 7001, Count: 1}}},
		{GoodsId: 2, IsAvailable: true, Price: &pb.Item{Id: 1001, Count: 10000}, RewardItems: []*pb.Item{{Id: QingmeiSeedID, Count: 12}}},
		{GoodsId: 300, Name: "黑布林点券礼包", IsAvailable: true, Price: &pb.Item{Id: 1002, Count: 60},
			PurchaseLimit: &pb.PurchaseLimit{LimitType: 1, LimitCount: 1, BoughtCount: 0},
			RewardItems:   []*pb.Item{{Id: QingmeiSeedID, Count: 12}}},
	}
	offer, count := findActivitySeedPackOffer(goods)
	if offer == nil || offer.GetGoodsId() != 300 || count != 12 {
		t.Fatalf("offer = %+v count=%d, want goods 300 count 12", offer, count)
	}
	goods[2].PurchaseLimit.BoughtCount = 1
	if offer, _ := findActivitySeedPackOffer(goods); offer != nil {
		t.Fatalf("exhausted daily pack must not be offered again")
	}
}
