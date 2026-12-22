package farm

import (
	"testing"

	"qqfarm/internal/pb"
)

// TestTravelJourneyAndSettleHelpers covers the authoritative in-progress and settlement rules.
func TestTravelJourneyAndSettleHelpers(t *testing.T) {
	now := int64(1_800_000_100)
	base := func() *pb.TravelData {
		return &pb.TravelData{
			Status: 3,
			Trip: &pb.TravelTrip{
				OwnedDogs: []*pb.TravelDogSlot{{DogId: 90003}, {DogId: 90031}},
				DogStates: []*pb.TravelDogSlot{{DogId: 90003, State: 0}, {DogId: 90031, State: 0}},
			},
		}
	}
	if travelJourneyInProgress(base(), now) || travelSettlePending(base(), now) == false {
		t.Fatalf("idle stopped trip with status>0 should be settle-pending")
	}

	traveling := base()
	traveling.Trip.DogStates[1].State = 2
	if !travelJourneyInProgress(traveling, now) {
		t.Fatalf("dog state 2 must count as in-progress")
	}
	if travelSettlePending(traveling, now) {
		t.Fatalf("in-progress trip must not be settle-pending")
	}

	future := base()
	future.Trip.BeginTime = now - 10
	future.Trip.EndTime = now + 100
	if !travelJourneyInProgress(future, now) || travelJourneyInProgress(future, now+200) {
		t.Fatalf("end_time window check failed")
	}
	equal := base()
	equal.Trip.BeginTime = now
	equal.Trip.EndTime = now
	if !travelJourneyInProgress(equal, now) {
		t.Fatalf("begin==end right after departure must count as in-progress")
	}

	claimed := base()
	claimed.Settle = &pb.TravelSettle{Field_1: []byte{0x65}}
	if travelSettlePending(claimed, now) {
		t.Fatalf("non-empty settle flag means already claimed")
	}
	zero := base()
	zero.Status = 0
	if travelSettlePending(zero, now) {
		t.Fatalf("status 0 means settled")
	}
	withPending := base()
	withPending.Settle = &pb.TravelSettle{}
	withPending.Pending = &pb.TravelPending{Cities: []byte{1}}
	if !travelSettlePending(withPending, now) {
		t.Fatalf("pending content without settle cities must still count as settle-pending")
	}
}

// TestTravelPickers verifies dog selection (speed + rest filter), food fallback to gold buy,
// and highest-rarity owned toy selection.
func TestTravelPickers(t *testing.T) {
	cat := &travelCatalog{
		Dogs: []travelDogCfg{{DogID: 90003, Name: "斑点狗", Speed: 200}, {DogID: 90031, Name: "柯基", Speed: 100}},
		Foods: []travelFoodCfg{
			{FoodID: 8010021, Level: 2, Rarity: 1, Name: "红薯干", Shop: &travelFoodShop{GoodsID: "30005", CurrencyID: "1001", Price: 10000}},
			{FoodID: 8010011, Level: 1, Rarity: 1, Name: "宠物香肠", Shop: &travelFoodShop{GoodsID: "30001", CurrencyID: "1001", Price: 10000}},
			{FoodID: 8010014, Level: 1, Rarity: 4, Name: "麻婆豆腐", Shop: &travelFoodShop{GoodsID: "30004", CurrencyID: "1004", Price: 20}},
		},
		Toys: []travelToyCfg{{ToyID: 70110003, Name: "小铜锅", Rarity: 1}, {ToyID: 70110001, Name: "茶杯", Rarity: 4}},
	}
	now := int64(1_800_000_000)
	dogs := []travelDogAvail{
		{id: 90003, state: 0, restEnd: 0, guarding: true},
		{id: 90031, state: 0, restEnd: 0},
		{id: 90099, state: 3, restEnd: now + 100},
	}
	if d, ok := pickTravelDog(dogs, cat, now, true); !ok || d.id != 90031 {
		t.Fatalf("prefer non-guard dog = %+v ok=%v, want 90031", d, ok)
	}
	if d, ok := pickTravelDog(dogs, cat, now, false); !ok || d.id != 90003 {
		t.Fatalf("allow guard dog = %+v ok=%v, want 90003", d, ok)
	}
	resting := []travelDogAvail{{id: 90003, state: 3, restEnd: 0}, {id: 90031, state: 0, restEnd: now + 50}}
	if _, ok := pickTravelDog(resting, cat, now, false); ok {
		t.Fatalf("resting dogs must not be selectable")
	}

	data := &pb.TravelData{
		Foods: []*pb.TravelFoodEntry{
			{Unlocked: 1, FoodId: 8010011},
			{Unlocked: 1, FoodId: 8010021},
			{Unlocked: 1, FoodId: 8010014},
		},
		Remaining: []*pb.Item{{Id: 8010011, Count: 2}, {Id: 70110003, Count: 1}, {Id: 70110001, Count: 1}},
	}
	food, ok := pickTravelFood(data, cat)
	if !ok || food.foodID != 8010011 || food.needBuy || food.owned != 2 {
		t.Fatalf("owned food pick = %+v ok=%v", food, ok)
	}
	data.Remaining = []*pb.Item{{Id: 70110003, Count: 1}}
	food, ok = pickTravelFood(data, cat)
	if !ok || !food.needBuy || food.foodID != 8010021 || food.goodsID != 30005 {
		t.Fatalf("gold-buy fallback = %+v ok=%v, want 8010021/30005 (diamond food must be skipped)", food, ok)
	}
	if toyID, name := pickTravelToy(data, cat); toyID != 70110003 || name != "小铜锅" {
		t.Fatalf("toy pick = %d %q, want 70110003 小铜锅", toyID, name)
	}
	data.Remaining = append(data.Remaining, &pb.Item{Id: 70110001, Count: 1})
	if toyID, _ := pickTravelToy(data, cat); toyID != 70110001 {
		t.Fatalf("highest rarity toy should win, got %d", toyID)
	}
}
