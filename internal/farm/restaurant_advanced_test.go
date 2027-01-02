package farm

import (
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"qqfarm/internal/pb"
	"qqfarm/internal/rpb"
)

// TestRestaurantRoleTargets verifies stove-driven chef targets, guard reservation and waiter fill.
func TestRestaurantRoleTargets(t *testing.T) {
	quotas := []*rpb.StaffQuota{{Job: 1}, {Job: 2}, {Job: 3, Max: 1}}
	counts := map[int32]int64{1: 0, 2: 1, 3: 0}
	targets := restaurantRoleTargets(5, 2, true, counts, quotas)
	if targets[1] != 2 || targets[2] != 2 || targets[3] != 1 {
		t.Fatalf("targets = %+v, want chef=2 waiter=2 guard=1", targets)
	}
	// Without stove layout data, no new chefs are requested; waiters fill remaining slots.
	targets = restaurantRoleTargets(4, 0, false, map[int32]int64{1: 1}, quotas)
	if targets[1] != 0 || targets[3] != 1 || targets[2] != 2 {
		t.Fatalf("no-stove targets = %+v, want chef=0 waiter=2 guard=1", targets)
	}
	// Stove count is capped by capacity minus reserved guard.
	targets = restaurantRoleTargets(3, 5, true, map[int32]int64{}, quotas)
	if targets[1] != 2 || targets[3] != 1 || targets[2] != 0 {
		t.Fatalf("capped targets = %+v, want chef=2 waiter=0 guard=1", targets)
	}
}

// TestRestaurantHireCostSelection verifies 6h preference and budget filtering.
func TestRestaurantHireCostSelection(t *testing.T) {
	costs := []*rpb.HireCostPreview{
		{TierId: 1, Wage: 500, HireSec: restaurantHireSeconds6},
		{TierId: 2, Wage: 300, HireSec: restaurantHireSeconds12},
		{TierId: 3, Wage: 900, HireSec: restaurantHireSeconds24},
	}
	cost, ok := selectRestaurantHireCost(costs, 600)
	if !ok || cost.GetTierId() != 1 {
		t.Fatalf("selected = %+v/%v, want 6h tier 1", cost, ok)
	}
	cost, ok = selectRestaurantHireCost(costs, 400)
	if !ok || cost.GetTierId() != 2 {
		t.Fatalf("selected = %+v/%v, want fallback 12h tier 2", cost, ok)
	}
	if _, ok := selectRestaurantHireCost(costs, 100); ok {
		t.Fatalf("100 budget must not select any tier")
	}
}

// TestSelectRestaurantHireNPCOnly verifies only NPC candidates are used and buffs score roles.
func TestSelectRestaurantHireNPCOnly(t *testing.T) {
	staffs := []*rpb.Staff{{Job: 1, EmploymentId: 9}}
	candidates := []*rpb.StaffCandidate{
		{
			Target:     &rpb.Profile{Source: 2, Gid: 123},
			State:      1,
			CfgId:      11,
			WorkingJob: 1,
			HireCosts:  []*rpb.HireCostPreview{{TierId: 1, Wage: 10, HireSec: restaurantHireSeconds6}},
		},
		{
			Target:     &rpb.Profile{Source: 1, Gid: 0, Name: "NPC A"},
			State:      1,
			CfgId:      22,
			WorkingJob: 0,
			Buffs:      []*rpb.Buff{{Type: 1, Grade: 2, ScopeKind: 1}},
			HireCosts:  []*rpb.HireCostPreview{{TierId: 2, Wage: 100, HireSec: restaurantHireSeconds6}},
		},
	}
	quotas := []*rpb.StaffQuota{{Job: 1}, {Job: 2}, {Job: 3}}
	targets := map[int32]int64{1: 2, 2: 1, 3: 0}
	target, cost, cand, ok := selectRestaurantHire(staffs, candidates, targets, 4, quotas, 500, 999, map[int64]bool{}, map[int64]bool{})
	if !ok || target.GetCfgId() != 22 || target.GetJob() != 1 || cand.GetCfgId() != 22 || cost.GetWage() != 100 {
		t.Fatalf("selected target=%+v cost=%+v cand=%+v ok=%v", target, cost, cand, ok)
	}
	// Friend candidates are supported when no better NPC matches; self is rejected.
	friendTargets := map[int32]int64{1: 2, 2: 0, 3: 0}
	friendOnly := []*rpb.StaffCandidate{{
		Target:     &rpb.Profile{Source: 2, Gid: 12345, Name: "好友员工"},
		State:      1,
		WorkingJob: 1,
		HireCosts:  []*rpb.HireCostPreview{{TierId: 3, Wage: 50, HireSec: restaurantHireSeconds6}},
	}}
	if _, _, _, ok := selectRestaurantHire(staffs, friendOnly, friendTargets, 4, quotas, 500, 12345, map[int64]bool{}, map[int64]bool{}); ok {
		t.Fatalf("self candidate must be rejected")
	}
	friendTarget, _, _, ok := selectRestaurantHire(staffs, friendOnly, friendTargets, 4, quotas, 500, 999, map[int64]bool{}, map[int64]bool{})
	if !ok || friendTarget.GetSource() != 2 || friendTarget.GetTargetId() != 12345 || friendTarget.GetJob() != 1 {
		t.Fatalf("friend target=%+v ok=%v", friendTarget, ok)
	}
	// Source may be omitted (0): infer NPC without shop brief and friend with a shop brief.
	implicit := []*rpb.StaffCandidate{
		{
			Target:    &rpb.Profile{Gid: 0, Name: "隐式 NPC"},
			State:     1,
			CfgId:     33,
			HireCosts: []*rpb.HireCostPreview{{TierId: 4, Wage: 60, HireSec: restaurantHireSeconds6}},
		},
		{
			Target:    &rpb.Profile{Gid: 54321, Name: "隐式好友"},
			Shop:      &rpb.RestaurantBrief{Name: "好友餐厅"},
			State:     1,
			HireCosts: []*rpb.HireCostPreview{{TierId: 5, Wage: 70, HireSec: restaurantHireSeconds6}},
		},
	}
	implicitTargets := map[int32]int64{1: 2, 2: 0, 3: 0}
	first, _, _, ok := selectRestaurantHire(staffs, implicit[:1], implicitTargets, 4, quotas, 500, 999, map[int64]bool{}, map[int64]bool{})
	if !ok || first.GetSource() != 1 || first.GetCfgId() != 33 {
		t.Fatalf("implicit npc target=%+v ok=%v", first, ok)
	}
	second, _, _, ok := selectRestaurantHire(staffs, implicit, implicitTargets, 4, quotas, 500, 999, map[int64]bool{}, map[int64]bool{})
	if !ok || second.GetSource() != 1 || second.GetCfgId() != 33 {
		t.Fatalf("implicit npc preferred target=%+v ok=%v", second, ok)
	}
	friendImplicit, _, _, ok := selectRestaurantHire(staffs, implicit[1:], friendTargets, 4, quotas, 500, 999, map[int64]bool{}, map[int64]bool{})
	if !ok || friendImplicit.GetSource() != 2 || friendImplicit.GetTargetId() != 54321 {
		t.Fatalf("implicit friend target=%+v ok=%v", friendImplicit, ok)
	}
}

// TestRestaurantStudyCandidateSelection verifies main/level ordering and food-coin-only fees.
func TestRestaurantStudyCandidateSelection(t *testing.T) {
	cat := testRestaurantCatalog()
	cands := []*rpb.StudyCandidate{
		{DishId: 1, TotalProficiency: 10, Preview: &rpb.StudyPreview{MaxTuition: &pb.Item{Id: restaurantCoinID, Count: 50}}},
		{DishId: 4, TotalProficiency: 5, Preview: &rpb.StudyPreview{MaxTuition: &pb.Item{Id: restaurantCoinID, Count: 200}}},
		{DishId: 2, TotalProficiency: 99, Preview: &rpb.StudyPreview{MaxTuition: &pb.Item{Id: 1004, Count: 1}}},
	}
	chosen, fee := chooseRestaurantStudyCandidate(cands, 5, &rpb.RecipeProgressOverview{}, cat, 500)
	if chosen == nil || chosen.GetDishId() != 4 || fee != 200 {
		t.Fatalf("chosen=%+v fee=%d, want main dish 4 fee 200", chosen, fee)
	}
	// Diamond tuition and over-budget fees are rejected.
	if _, ok := restaurantStudyFee(&rpb.StudyPreview{MaxTuition: &pb.Item{Id: 1004, Count: 1}}, 500); ok {
		t.Fatalf("diamond tuition must be rejected")
	}
	if _, ok := restaurantStudyFee(&rpb.StudyPreview{MaxTuition: &pb.Item{Id: restaurantCoinID, Count: 501}}, 500); ok {
		t.Fatalf("over-budget tuition must be rejected")
	}
	if _, ok := restaurantStudyFee(nil, 0); !ok {
		t.Fatalf("nil preview should be allowed")
	}
}

// TestRestaurantActivityHelpers verifies opening/battle-pass discovery and claimable detection.
func TestRestaurantActivityHelpers(t *testing.T) {
	now := int64(1000)
	opening := &pb.ActivityNode{
		Activity: &pb.ActivityInfo{Id: 9001, StartTime: 1, EndTime: 2000},
		Task: &pb.ActivityBodyTask{
			Tasks: []*pb.ActivityTaskInfo{
				{TaskId: 1, Status: 2},
				{TaskId: 2, Status: 3},
			},
			Tiers: []*pb.TaskTierInfo{{TierId: 10, Status: 2}},
		},
	}
	pass := &pb.ActivityNode{
		Activity: &pb.ActivityInfo{Id: 9002, StartTime: 1, EndTime: 2000},
		GrowthFund: &pb.ActivityBodyGrowthFund{
			Unlocked: false,
			Groups: []*pb.GrowthFundGroupView{
				{GroupId: 1, Unlocked: true, Tiers: []*pb.GrowthFundTierView{
					{TierId: 1, State: 2, Reward: []*pb.Item{{Id: 1, Count: 1}}},
					{TierId: 2, State: 2, FreeClaimed: true, Reward: []*pb.Item{{Id: 1, Count: 1}}},
				}},
				{GroupId: 2, Unlocked: false, Tiers: []*pb.GrowthFundTierView{
					{TierId: 3, State: 2, Reward: []*pb.Item{{Id: 1, Count: 1}}},
				}},
			},
		},
	}
	root := &pb.ActivityNode{Activity: &pb.ActivityInfo{Id: 1, StartTime: 1, EndTime: 2000}, Children: []*pb.ActivityNode{opening, pass}}
	groups := []*pb.ActivityNode{root}
	if got := findRestaurantOpeningActivity(groups, now); got != opening {
		t.Fatalf("opening node = %+v, want %+v", got, opening)
	}
	if got := findRestaurantBattlePassActivity(groups, now); got != pass {
		t.Fatalf("battle pass node = %+v, want %+v", got, pass)
	}
	claims := restaurantBattlePassClaimable(pass.GetGrowthFund())
	if claims[1] != 1 || claims[2] != 0 || claims[3] != 0 {
		t.Fatalf("claims = %+v, want only tier 1 claimable", claims)
	}
	// Legacy tier list fallback.
	legacy := &pb.ActivityBodyGrowthFund{
		Unlocked: true,
		Tiers: []*pb.GrowthFundTierView{
			{TierId: 5, State: 2, FreeReward: []*pb.Item{{Id: 1, Count: 1}}},
			{TierId: 6, State: 2, Reward: []*pb.Item{{Id: 1, Count: 1}}, PaidClaimed: true},
		},
	}
	claims = restaurantBattlePassClaimable(legacy)
	if claims[5] != 1 || claims[6] != 0 {
		t.Fatalf("legacy claims = %+v, want only tier 5", claims)
	}
}

// TestRestaurantFriendHostType verifies unknown field 11 host_type and bot avatar fallback.
func TestRestaurantFriendHostType(t *testing.T) {
	var unknown []byte
	unknown = protowire.AppendTag(unknown, 11, protowire.VarintType)
	unknown = protowire.AppendVarint(unknown, 1)
	friend := &pb.GameFriend{Gid: 123}
	friend.ProtoReflect().SetUnknown(unknown)
	if got := friendHostType(friend); got != 1 {
		t.Fatalf("host type = %d, want 1", got)
	}
	bot := &pb.GameFriend{Gid: 456, AvatarUrl: "https://example.com/img_botHead3.png"}
	if got := friendHostType(bot); got != 1 {
		t.Fatalf("bot avatar host type = %d, want 1", got)
	}
	if got := friendHostType(&pb.GameFriend{Gid: 789}); got != 0 {
		t.Fatalf("normal friend host type = %d, want 0", got)
	}
}

// TestRestaurantDecorUseConfig verifies official decor/takeout use config ids.
func TestRestaurantDecorUseConfig(t *testing.T) {
	want := map[int64]int64{6021: 602106, 6022: 602206, 6023: 602306, 80041: 27, 80042: 28, 80043: 29}
	for id, cfg := range want {
		if got := restaurantDecorUseConfigs[id]; got != cfg {
			t.Fatalf("config for %d = %d, want %d", id, got, cfg)
		}
	}
}

// TestRestaurantMallGifts verifies profile slot mapping and opening-share status gating.
func TestRestaurantMallGifts(t *testing.T) {
	slots := restaurantMallSlots([]*pb.MallProfile{{MallType: 1}, {MallType: 5}, {MallType: 8}, {MallType: 9}})
	if len(slots) != 2 || slots[0] != 8 || slots[1] != 9 {
		t.Fatalf("slots = %v, want [8 9]", slots)
	}
	if got := restaurantMallSlots(nil); len(got) != 2 || got[0] != 8 || got[1] != 9 {
		t.Fatalf("default slots = %v, want [8 9]", got)
	}
	daily := &pb.MallGoods{
		GoodsId: 4001, Name: "每日福利", IsFree: true, IsAvailable: true,
		RewardItems: []*pb.Item{{Id: 1, Count: 1}},
	}
	shareReady := &pb.MallGoods{
		GoodsId: 4002, Name: "开业分享", IsFree: true,
		Share:       &pb.MallShareInfo{ShareOnly: true, ShareStatus: 2},
		RewardItems: []*pb.Item{{Id: 1, Count: 1}},
	}
	sharePending := &pb.MallGoods{
		GoodsId: 4003, Name: "待分享", IsFree: true,
		Share:       &pb.MallShareInfo{ShareOnly: true, ShareStatus: 1},
		RewardItems: []*pb.Item{{Id: 1, Count: 1}},
	}
	got := restaurantFreeDailyGifts([]*pb.MallGoods{daily, shareReady, sharePending})
	if len(got) != 2 || got[0].GetGoodsId() != 4001 || got[1].GetGoodsId() != 4002 {
		t.Fatalf("restaurant gifts = %+v, want daily + share-ready", got)
	}
}
