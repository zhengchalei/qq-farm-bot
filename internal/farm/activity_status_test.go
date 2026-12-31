package farm

import (
	"testing"

	"qqfarm/internal/pb"
)

// TestSummarizeActiveActivities checks active-window filtering, farm/ranch classification, and
// the automated marker used by the console activity sections.
func TestSummarizeActiveActivities(t *testing.T) {
	now := int64(1798500000)
	groups := []*pb.ActivityNode{
		{
			Activity: &pb.ActivityInfo{Id: 2026122900, Type: 1, Title: "餐厅相聚", StartTime: now - 100, EndTime: now + 100},
			Children: []*pb.ActivityNode{{Activity: &pb.ActivityInfo{Id: 2026122901, Type: 34, Title: "餐厅相聚", Payload: `{"uid":"RestaurantReunionUI"}`}}},
		},
		{
			Activity: &pb.ActivityInfo{Id: 2026122500, Type: 1, Title: "川蜀纪行", StartTime: now - 100, EndTime: now + 100},
			Children: []*pb.ActivityNode{{Activity: &pb.ActivityInfo{Id: 2026122501, Type: 23, Title: "川蜀纪行", Payload: `{"uid":"TravelBattlePassUI"}`}}},
		},
		{
			Activity: &pb.ActivityInfo{Id: 2026121700, Type: 1, Title: "琼酿换万金", StartTime: now - 5000, EndTime: now - 10},
			Children: []*pb.ActivityNode{{Activity: &pb.ActivityInfo{Id: 2026121701, Type: 4, Title: "琼酿换万金"}}},
		},
	}
	items := summarizeActiveActivities(groups, now)
	if len(items) != 2 {
		t.Fatalf("got %d active activities, want 2: %+v", len(items), items)
	}
	if items[0].Title != "川蜀纪行" || items[0].Category != "ranch" || items[0].Type != 23 || !items[0].Automated {
		t.Fatalf("unexpected ranch activity: %+v", items[0])
	}
	// 餐厅相聚 belongs to the restaurant scene; the legacy Category bucket stays "farm" so old
	// console builds keep working, while Scene drives the new status console.
	if items[1].Title != "餐厅相聚" || items[1].Category != "farm" || items[1].Scene != "restaurant" || !items[1].Automated {
		t.Fatalf("unexpected restaurant activity: %+v", items[1])
	}

	// An active QingMei group is classified as a farm activity and marked as automated.
	qingmei := []*pb.ActivityNode{{
		Activity: &pb.ActivityInfo{Id: 2026121700, Type: 1, Title: "琼酿换万金", StartTime: now - 100, EndTime: now + 100},
		Children: []*pb.ActivityNode{{Activity: &pb.ActivityInfo{Id: 2026121702, Type: 12, Title: "琼酿换万金", Payload: `{"uid":"QingMeiActivity"}`}}},
	}}
	items = summarizeActiveActivities(qingmei, now)
	if len(items) != 1 || items[0].Category != "farm" || !items[0].Automated {
		t.Fatalf("unexpected qingmei summary: %+v", items)
	}
}
