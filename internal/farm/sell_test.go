package farm

import (
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"qqfarm/internal/pb"
)

// TestSellableSceneItems checks the show.sells/sell_cond/locked filters used for ranch and
// restaurant bag auto-selling.
func TestSellableSceneItems(t *testing.T) {
	sells := []*pb.Common_ItemEntry{{Id: 1001, Count: 10}}
	cond := []*pb.Common_SellCond{{Type: "活动区间外", Params: "2026121702"}}
	bag := &pb.Itemsys_GetBagReply{PhysicalItems: []*pb.Common_Item{
		// sellable
		{Id: 2060001, Count: 2, Uid: 11, Show: &pb.Common_ItemShow{Sells: sells}},
		// locked
		{Id: 2060002, Count: 2, Uid: 12, IsLocked: true, Show: &pb.Common_ItemShow{Sells: sells}},
		// conditional sell (must be skipped)
		{Id: 40017, Count: 5, Uid: 13, Show: &pb.Common_ItemShow{Sells: sells, SellCond: cond}},
		// no price metadata
		{Id: 7001, Count: 9, Uid: 14},
		// zero-count and invalid prices
		{Id: 2060003, Count: 0, Uid: 15, Show: &pb.Common_ItemShow{Sells: sells}},
		{Id: 2060004, Count: 1, Uid: 16, Show: &pb.Common_ItemShow{Sells: []*pb.Common_ItemEntry{{Id: 1001, Count: 0}}}},
	}}
	got := sellableSceneItems(bag)
	if len(got) != 1 || got[0].GetId() != 2060001 {
		t.Fatalf("sellableSceneItems = %+v, want only item 2060001", got)
	}
}

// TestItemLockedUnknown verifies the locked flag stored in unknown field 9 of corepb.Item.
func TestItemLockedUnknown(t *testing.T) {
	item := &pb.Item{Id: 40002, Count: 5}
	if itemLockedUnknown(item) {
		t.Fatalf("plain item should not be locked")
	}
	raw := protowire.AppendTag(nil, 9, protowire.VarintType)
	raw = protowire.AppendVarint(raw, 1)
	item.ProtoReflect().SetUnknown(raw)
	if !itemLockedUnknown(item) {
		t.Fatalf("item with unknown field 9=1 should be locked")
	}
}
