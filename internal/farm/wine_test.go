package farm

import (
	"testing"

	"qqfarm/internal/pb"
)

// TestSelectQingmeiWineIngredients checks 黑布林 stacks are converted to uid/count pairs,
// sorted by uid, while other items and invalid stacks are ignored.
func TestSelectQingmeiWineIngredients(t *testing.T) {
	items := []*pb.Item{
		{Id: 1001, Uid: 9, Count: 99},
		{Id: QingmeiFruitID, Uid: 12, Count: 5},
		{Id: QingmeiFruitID, Uid: 10, Count: 3},
		{Id: QingmeiFruitID, Uid: 0, Count: 5},
		{Id: QingmeiFruitID, Uid: 13, Count: 0},
	}
	got, total := selectQingmeiWineIngredients(items)
	if total != 8 || len(got) != 2 {
		t.Fatalf("select = %v total=%d, want 2 stacks total 8", got, total)
	}
	if got[0].GetUid() != 10 || got[0].GetCount() != 3 || got[1].GetUid() != 12 || got[1].GetCount() != 5 {
		t.Fatalf("unexpected ingredients: %+v", got)
	}
}

// TestFindQingmeiWineNode checks the type 12 / payload marker lookup and root+2 fallback.
func TestFindQingmeiWineNode(t *testing.T) {
	root := &pb.ActivityNode{
		Activity: &pb.ActivityInfo{Id: 2026121700, Title: "琼酿换万金"},
		Children: []*pb.ActivityNode{
			{Activity: &pb.ActivityInfo{Id: 2026121701, Type: 4}},
			{Activity: &pb.ActivityInfo{Id: 2026121702, Type: 12, Payload: `{"uid": "QingMeiActivity"}`}},
		},
	}
	wine := findQingmeiWineNode(root, 2026121700)
	if wine == nil || wine.GetActivity().GetId() != 2026121702 {
		t.Fatalf("wine node = %v, want 2026121702", wine)
	}
	fallback := &pb.ActivityNode{
		Activity: &pb.ActivityInfo{Id: 2026081200},
		Children: []*pb.ActivityNode{
			{Activity: &pb.ActivityInfo{Id: 2026081201, Type: 4}},
			{Activity: &pb.ActivityInfo{Id: 2026081202, Type: 20}},
		},
	}
	if got := findQingmeiWineNode(fallback, 2026081200); got == nil || got.GetActivity().GetId() != 2026081202 {
		t.Fatalf("fallback wine node = %v, want 2026081202", got)
	}
}

// TestQingmeiWineState extracts brew state and quote from top-level or nested reply fields.
func TestQingmeiWineState(t *testing.T) {
	reply := &pb.OperateReply{
		Data:         &pb.ActivityData{QingmeiBrew: &pb.QingMeiBrewData{CurrentRound: 2, MaxRounds: 3, BaseGold: 100}},
		QingmeiQuote: &pb.QingMeiQuote{Round: 2, TotalGold: 500},
	}
	brew, quote := qingmeiWineState(reply)
	if brew == nil || brew.GetCurrentRound() != 2 || quote == nil || quote.GetRound() != 2 || quote.GetTotalGold() != 500 {
		t.Fatalf("state = %+v %+v", brew, quote)
	}
	nested := &pb.OperateReply{Data: &pb.ActivityData{QingmeiQuote: &pb.QingMeiQuote{Round: 3}}}
	if _, q := qingmeiWineState(nested); q == nil || q.GetRound() != 3 {
		t.Fatalf("nested quote fallback failed")
	}
	if b, q := qingmeiWineState(nil); b != nil || q != nil {
		t.Fatalf("nil reply should yield nil state")
	}
}
