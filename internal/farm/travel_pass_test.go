package farm

import (
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"qqfarm/internal/pb"
)

// appendBytesField appends one length-delimited protobuf field to dst.
func appendBytesField(dst []byte, num protowire.Number, payload []byte) []byte {
	dst = protowire.AppendTag(dst, num, protowire.BytesType)
	return protowire.AppendBytes(dst, payload)
}

// appendVarintField appends one varint protobuf field to dst.
func appendVarintField(dst []byte, num protowire.Number, value uint64) []byte {
	dst = protowire.AppendTag(dst, num, protowire.VarintType)
	return protowire.AppendVarint(dst, value)
}

// growthFundTierWire builds a GrowthFundTierView payload with tier_id and state.
func growthFundTierWire(tierID, state uint64) []byte {
	var b []byte
	b = appendVarintField(b, 1, tierID)
	b = appendBytesField(b, 3, appendVarintField(appendVarintField(nil, 1, 40017), 2, 1)) // a reward item
	b = appendVarintField(b, 4, state)
	return b
}

// TestFindTravelPassState checks parsing of the unknown growth_fund (field 122) payload and
// claimable-tier counting.
func TestFindTravelPassState(t *testing.T) {
	var fund []byte
	fund = appendVarintField(fund, 1, 0) // unlocked = false
	fund = appendBytesField(fund, 3, growthFundTierWire(1, 2))
	fund = appendBytesField(fund, 3, growthFundTierWire(2, 3))
	fund = appendBytesField(fund, 3, growthFundTierWire(3, 1))

	node := &pb.ActivityNode{Activity: &pb.ActivityInfo{Id: travelPassActivityID, Title: "川蜀纪行"}}
	raw := appendBytesField(nil, 122, fund)
	node.ProtoReflect().SetUnknown(raw)

	group := &pb.ActivityNode{
		Activity: &pb.ActivityInfo{Id: 2026122500, Title: "川蜀纪行"},
		Children: []*pb.ActivityNode{node},
	}
	found, state := findTravelPassState([]*pb.ActivityNode{group})
	if found != node {
		t.Fatalf("did not find travel pass node")
	}
	if state.Unlocked {
		t.Fatalf("unlocked = true, want false")
	}
	if len(state.Tiers) != 3 || state.Tiers[0].ID != 1 || state.Tiers[0].State != 2 || state.Tiers[1].State != 3 || state.Tiers[2].State != 1 {
		t.Fatalf("unexpected tiers: %+v", state.Tiers)
	}
	if got := state.claimableCount(); got != 1 {
		t.Fatalf("claimableCount = %d, want 1", got)
	}

	// Unlocked paid pass must be detected so the bulk claim is skipped.
	var paid []byte
	paid = appendVarintField(paid, 1, 1)
	paid = appendBytesField(paid, 3, growthFundTierWire(1, 2))
	nodePaid := &pb.ActivityNode{Activity: &pb.ActivityInfo{Id: travelPassActivityID}}
	nodePaid.ProtoReflect().SetUnknown(appendBytesField(nil, 122, paid))
	_, paidState := findTravelPassState([]*pb.ActivityNode{{Children: []*pb.ActivityNode{nodePaid}}})
	if !paidState.Unlocked || paidState.claimableCount() != 1 {
		t.Fatalf("unexpected paid state: %+v", paidState)
	}
}
