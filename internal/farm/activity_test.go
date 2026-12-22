package farm

import (
	"errors"
	"testing"

	"qqfarm/internal/pb"
)

// TestFindQingmeiActivityNodes mirrors the 2026-12-19 probe layout: the marker uid sits on
// the wine child while the daily seed claim node is the type 4 sibling at root id + 1.
func TestFindQingmeiActivityNodes(t *testing.T) {
	friendRecall := &pb.ActivityNode{Activity: &pb.ActivityInfo{Id: 2026121600, Type: 1, Title: "邀友兑好礼"}}
	qingmei := &pb.ActivityNode{
		Activity: &pb.ActivityInfo{Id: 2026121700, Type: 1, Title: "琼酿换万金"},
		Children: []*pb.ActivityNode{
			{Activity: &pb.ActivityInfo{Id: 2026121701, ParentId: 2026121700, Type: 4, Title: "琼酿换万金"}},
			{Activity: &pb.ActivityInfo{Id: 2026121702, ParentId: 2026121700, Type: 12, Title: "琼酿换万金", Payload: `{"uid": "QingMeiActivity"}`}},
		},
	}
	sichuan := &pb.ActivityNode{Activity: &pb.ActivityInfo{Id: 2026122500, Type: 1, Title: "川蜀纪行"}}

	root := findQingmeiRootNode([]*pb.ActivityNode{friendRecall, qingmei, sichuan})
	if root == nil || root.GetActivity().GetId() != 2026121700 {
		t.Fatalf("root = %v, want 2026121700", root)
	}
	claim := findQingmeiClaimNode(root, root.GetActivity().GetId())
	if claim == nil || claim.GetActivity().GetId() != 2026121701 {
		t.Fatalf("claim = %v, want 2026121701", claim)
	}
}

// TestFindQingmeiClaimFallsBackToRootPlusOne covers reruns that change the claim node type.
func TestFindQingmeiClaimFallsBackToRootPlusOne(t *testing.T) {
	root := &pb.ActivityNode{
		Activity: &pb.ActivityInfo{Id: 2026081200, Title: "青酿换万金"},
		Children: []*pb.ActivityNode{
			{Activity: &pb.ActivityInfo{Id: 2026081202, Type: 12, Payload: "QingMeiActivity"}},
			{Activity: &pb.ActivityInfo{Id: 2026081201, Type: 9}},
		},
	}
	claim := findQingmeiClaimNode(root, 2026081200)
	if claim == nil || claim.GetActivity().GetId() != 2026081201 {
		t.Fatalf("claim = %v, want 2026081201", claim)
	}
	if findQingmeiRootNode([]*pb.ActivityNode{{Activity: &pb.ActivityInfo{Id: 1, Title: "其他"}}}) != nil {
		t.Fatalf("unexpected root match for unrelated activity")
	}
}

// TestActivityDayKeyUsesCST verifies the once-per-day gate rolls over at midnight UTC+8.
func TestActivityDayKeyUsesCST(t *testing.T) {
	if got := activityDayKey(1797695999); got != "2026-12-19" {
		t.Fatalf("23:59:59 CST day = %q, want 2026-12-19", got)
	}
	if got := activityDayKey(1797696000); got != "2026-12-20" {
		t.Fatalf("00:00:00 CST day = %q, want 2026-12-20", got)
	}
}

// TestActivityNodeActiveAndClaimErrors covers window checks and already-claimed detection.
func TestActivityNodeActiveAndClaimErrors(t *testing.T) {
	info := &pb.ActivityInfo{StartTime: 1797600000, EndTime: 1798000000}
	if !activityNodeActive(info, 1797700000) {
		t.Fatalf("window should be active")
	}
	if activityNodeActive(info, 1797500000) || activityNodeActive(info, 1798100000) {
		t.Fatalf("window should be inactive outside bounds")
	}
	if activityNodeActive(nil, 1) {
		t.Fatalf("nil activity info should be inactive")
	}

	for _, msg := range []string{"今日已领取", "重复领取", "already claimed", "code=1009001"} {
		if !isAlreadyClaimedErr(errors.New(msg)) {
			t.Fatalf("%q should count as already claimed", msg)
		}
	}
	if isAlreadyClaimedErr(errors.New("请求超时")) || isAlreadyClaimedErr(nil) {
		t.Fatalf("transient errors must not count as already claimed")
	}
}
