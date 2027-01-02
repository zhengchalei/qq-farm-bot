package farm

import (
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"qqfarm/internal/pb"
)

// TestRanchUpgradeHelpers verifies voucher-only cost parsing, level thresholds and condition checks.
func TestRanchUpgradeHelpers(t *testing.T) {
	if cost, ok := parseRanchVoucherCost("1007:14000"); !ok || cost != 14000 {
		t.Fatalf("voucher cost = %d/%v, want 14000/true", cost, ok)
	}
	if _, ok := parseRanchVoucherCost("1004:50"); ok {
		t.Fatalf("diamond cost must be rejected")
	}
	if _, ok := parseRanchVoucherCost("1007:100;1008:2"); ok {
		t.Fatalf("mixed non-voucher cost must be rejected")
	}
	table := []ranchLevelRow{{Level: 1, Exp: 0}, {Level: 2, Exp: 300}, {Level: 3, Exp: 700}}
	if got := ranchLevelForExp(table, 0); got != 1 {
		t.Fatalf("level at 0 = %d, want 1", got)
	}
	if got := ranchLevelForExp(table, 700); got != 3 {
		t.Fatalf("level at 700 = %d, want 3", got)
	}
	if !ranchUpgradeConditionMet("RANCH_LEVEL:25", 10, 25) || ranchUpgradeConditionMet("RANCH_LEVEL:25", 10, 24) {
		t.Fatalf("ranch level condition mismatch")
	}
	if !ranchUpgradeConditionMet("LEVEL:30", 30, 1) || ranchUpgradeConditionMet("", 30, 1) {
		t.Fatalf("farm level condition mismatch")
	}
	if got := upgradeEndTimeMs(1700000000); got != 1700000000000 {
		t.Fatalf("seconds end time normalized = %d", got)
	}
	if got := upgradeEndTimeMs(1700000000000); got != 1700000000000 {
		t.Fatalf("ms end time normalized = %d", got)
	}
}

// TestRecipeTrialSelection verifies the candidate combination strategy narrows to confirmed matches.
func TestRecipeTrialSelection(t *testing.T) {
	pool := []uint32{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	history := &recipeTrialState{}
	first := nextRecipeTrial(pool, nil, history, 4)
	if len(first) != 4 {
		t.Fatalf("first trial = %v, want 4 ingredients", first)
	}
	history.Failed = append(history.Failed, first)
	history.Matches = []uint32{8, 10}
	next := nextRecipeTrial(pool, nil, history, 4)
	if len(next) != 4 || next[0] != 8 || next[1] != 10 {
		t.Fatalf("next trial = %v, want matches first", next)
	}
	history.Failed = append(history.Failed, next)
	narrowed := nextRecipeTrial(pool, nil, history, 2)
	if len(narrowed) != 2 || narrowed[0] != 8 || narrowed[1] != 10 {
		t.Fatalf("narrowed trial = %v, want [8 10]", narrowed)
	}
}

// TestShareRewardNodeDiscovery verifies dynamic discovery prefers active nodes in an activity tree.
func TestShareRewardNodeDiscovery(t *testing.T) {
	now := int64(1000)
	active := &pb.ActivityNode{
		Activity:    &pb.ActivityInfo{Id: 200, StartTime: 1, EndTime: 2000},
		ShareReward: &pb.ActivityBodyShareReward{Summary: &pb.ShareRewardSummary{Daily: &pb.ShareRewardDailyView{}}},
	}
	expired := &pb.ActivityNode{
		Activity:    &pb.ActivityInfo{Id: 100, StartTime: 1, EndTime: 500},
		ShareReward: &pb.ActivityBodyShareReward{Summary: &pb.ShareRewardSummary{Daily: &pb.ShareRewardDailyView{}}},
	}
	root := &pb.ActivityNode{
		Activity: &pb.ActivityInfo{Id: 1},
		Children: []*pb.ActivityNode{expired, active},
	}
	node, rootID := findShareRewardNode([]*pb.ActivityNode{root}, now)
	if node == nil || node.GetActivity().GetId() != 200 || rootID != 1 {
		t.Fatalf("found node=%v root=%d, want activity 200/root 1", node.GetActivity(), rootID)
	}
	// With no active window, discovery still returns a ShareReward node for diagnostics.
	node, rootID = findShareRewardNode([]*pb.ActivityNode{root}, 3000)
	if node == nil || node.GetActivity() == nil || rootID != 1 {
		t.Fatalf("fallback discovery failed: %v/%d", node, rootID)
	}
}

// TestShareRewardItemLinks verifies unknown field 2 item links are parsed for gift-based shares.
func TestShareRewardItemLinks(t *testing.T) {
	var link []byte
	link = protowire.AppendTag(link, 1, protowire.VarintType)
	link = protowire.AppendVarint(link, 1056)
	link = protowire.AppendTag(link, 2, protowire.VarintType)
	link = protowire.AppendVarint(link, 98765)
	link = protowire.AppendTag(link, 3, protowire.VarintType)
	link = protowire.AppendVarint(link, 0)
	link = protowire.AppendTag(link, 4, protowire.VarintType)
	link = protowire.AppendVarint(link, 5)
	var unknown []byte
	unknown = protowire.AppendTag(unknown, 2, protowire.BytesType)
	unknown = protowire.AppendBytes(unknown, link)
	body := &pb.ActivityBodyShareReward{}
	body.ProtoReflect().SetUnknown(unknown)
	links := shareRewardItemLinks(body)
	if len(links) != 1 || links[0].ItemID != 1056 || links[0].ItemUID != 98765 || links[0].ClaimLimit != 5 {
		t.Fatalf("parsed links = %+v", links)
	}
	picked := pickShareRewardLink(links)
	if picked == nil || picked.ItemUID != 98765 {
		t.Fatalf("picked link = %+v, want available gift", picked)
	}
	// 雪乡围炉 requires an item link even when GetGroup returns no item_links yet; an empty
	// request would be rejected with 1034005, so callers must skip the first share.
	if !shareRewardRequiresGiftLink(winterWishShareActivityID, nil) {
		t.Fatalf("winter wish share must require an available gift link")
	}
	if shareRewardRequiresGiftLink(2026010101, nil) {
		t.Fatalf("legacy share reward without item links should allow an empty share")
	}
	if !shareRewardRequiresGiftLink(2026010101, links) {
		t.Fatalf("activity exposing item_links must require a gift link")
	}
	exhausted := []shareRewardItemLink{{ItemID: 1, ItemUID: 2, ClaimedCount: 5, ClaimLimit: 5}}
	if pickShareRewardLink(exhausted) != nil {
		t.Fatalf("exhausted gift link must not be shareable")
	}
}
