package farm

import (
	"testing"

	"qqfarm/internal/pb"
)

// TestAnalyzeFriendLands verifies how friend lands map to steal and help buckets.
func TestAnalyzeFriendLands(t *testing.T) {
	nowSec := int64(1_800_000_000)
	lands := []*pb.LandInfo{
		// Mature and stealable -> steal bucket only.
		{Id: 1, Plant: &pb.PlantInfo{Stealable: true, Phases: []*pb.PlantPhaseInfo{{Phase: 6, BeginTime: nowSec - 10}}, DryNum: 2}},
		// Mature but already stolen -> no action.
		{Id: 2, Plant: &pb.PlantInfo{Stealable: false, Phases: []*pb.PlantPhaseInfo{{Phase: 6, BeginTime: nowSec - 10}}}},
		// Growing with dry counter, weed owner and insect owner -> all three help buckets.
		{Id: 3, Plant: &pb.PlantInfo{DryNum: 1, WeedOwners: []int64{9}, InsectOwners: []int64{8}, Phases: []*pb.PlantPhaseInfo{{Phase: 2, BeginTime: nowSec - 5}, {Phase: 6, BeginTime: nowSec + 100}}}},
		// Dead crop -> ignored.
		{Id: 4, Plant: &pb.PlantInfo{DryNum: 1, Phases: []*pb.PlantPhaseInfo{{Phase: 7, BeginTime: nowSec - 5}}}},
		// Empty land and nil entries -> ignored.
		{Id: 5},
		nil,
	}
	got := AnalyzeFriendLands(lands, nowSec, 7)
	if len(got.Stealable) != 1 || got.Stealable[0] != 1 {
		t.Fatalf("stealable = %v, want [1]", got.Stealable)
	}
	if len(got.NeedWater) != 1 || got.NeedWater[0] != 3 {
		t.Fatalf("needWater = %v, want [3]", got.NeedWater)
	}
	if len(got.NeedWeed) != 1 || got.NeedWeed[0] != 3 {
		t.Fatalf("needWeed = %v, want [3]", got.NeedWeed)
	}
	if len(got.NeedBug) != 1 || got.NeedBug[0] != 3 {
		t.Fatalf("needBug = %v, want [3]", got.NeedBug)
	}
	if len(got.CanPutBug) != 1 || got.CanPutBug[0] != 3 {
		t.Fatalf("canPutBug = %v, want [3]", got.CanPutBug)
	}
	if len(got.CanPutWeed) != 1 || got.CanPutWeed[0] != 3 {
		t.Fatalf("canPutWeed = %v, want [3]", got.CanPutWeed)
	}
}

// TestAnalyzeFriendLandsMischiefLimits covers the two-owner cap and own-placement exclusion.
func TestAnalyzeFriendLandsMischiefLimits(t *testing.T) {
	nowSec := int64(1_800_000_000)
	phase := []*pb.PlantPhaseInfo{{Phase: 2, BeginTime: nowSec - 10}, {Phase: 6, BeginTime: nowSec + 100}}
	lands := []*pb.LandInfo{
		// Already has two weed owners and my own insect -> neither can accept more.
		{Id: 1, Plant: &pb.PlantInfo{Phases: phase, WeedOwners: []int64{8, 9}, InsectOwners: []int64{7}}},
		// One owner each, none is me -> both open.
		{Id: 2, Plant: &pb.PlantInfo{Phases: phase, WeedOwners: []int64{8}, InsectOwners: []int64{9}}},
		// My own weed blocks weeds but insects still open.
		{Id: 3, Plant: &pb.PlantInfo{Phases: phase, WeedOwners: []int64{7}}},
	}
	got := AnalyzeFriendLands(lands, nowSec, 7)
	if len(got.CanPutWeed) != 1 || got.CanPutWeed[0] != 2 {
		t.Fatalf("canPutWeed = %v, want [2]", got.CanPutWeed)
	}
	if len(got.CanPutBug) != 2 || got.CanPutBug[0] != 2 || got.CanPutBug[1] != 3 {
		t.Fatalf("canPutBug = %v, want [2 3]", got.CanPutBug)
	}
}

// TestFriendPreviewAndNames checks roster preview gating and display-name fallbacks.
func TestFriendPreviewAndNames(t *testing.T) {
	helpOnly := &pb.GameFriend{Gid: 1, Name: "好友A", Plant: &pb.Plant{DryNum: 1}}
	stealOnly := &pb.GameFriend{Gid: 2, Remark: "备注B", Name: "好友B", Plant: &pb.Plant{StealPlantNum: 3}}
	idle := &pb.GameFriend{Gid: 3, Name: "好友C", Plant: &pb.Plant{}}
	noPreview := &pb.GameFriend{Gid: 4, Name: "好友D"}

	if !friendPreviewHasWork(helpOnly, true, false) {
		t.Fatalf("help preview should count when friend help is enabled")
	}
	if friendPreviewHasWork(helpOnly, false, false) {
		t.Fatalf("help preview should not count when help is disabled")
	}
	if friendPreviewHasWork(stealOnly, true, false) {
		t.Fatalf("steal preview should not count when stealing is disabled")
	}
	if !friendPreviewHasWork(stealOnly, true, true) {
		t.Fatalf("steal preview should count when stealing is enabled")
	}
	if friendPreviewHasWork(idle, true, true) || friendPreviewHasWork(noPreview, true, true) {
		t.Fatalf("idle or preview-less friends should be skipped")
	}
	if friendDisplayName(stealOnly) != "备注B" || friendDisplayName(helpOnly) != "好友A" {
		t.Fatalf("unexpected display names")
	}

	summary := FriendActionSummary{Steal: 1, Water: 2, Weed: 3, Bug: 4}
	if summary.String() != "偷菜1/浇水2/除草3/除虫4" {
		t.Fatalf("summary string = %q", summary.String())
	}
}
