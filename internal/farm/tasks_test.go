package farm

import (
	"testing"

	"qqfarm/internal/pb"
)

// TestTaskClaimableAndCollect checks completion gating and farm/ranch task-type routing.
func TestTaskClaimableAndCollect(t *testing.T) {
	mk := func(id int64, taskType int32, progress, total int64, claimed, unlocked bool) *pb.Task {
		return &pb.Task{Id: id, TaskType: taskType, Progress: progress, TotalProgress: total, IsClaimed: claimed, IsUnlocked: unlocked}
	}
	farmDaily := mk(1, 2, 3, 3, false, true)
	farmLocked := mk(2, 2, 3, 3, false, false)
	farmClaimed := mk(3, 2, 3, 3, true, true)
	farmIncomplete := mk(4, 2, 1, 3, false, true)
	ranchDaily := mk(5, 5, 2, 2, false, true)
	ranchGrowth := mk(6, 4, 2, 2, false, true)
	ranchType6 := mk(7, 6, 2, 2, false, true)
	dup := mk(1, 2, 3, 3, false, true)

	if !taskClaimable(farmDaily) || taskClaimable(farmLocked) || taskClaimable(farmClaimed) || taskClaimable(farmIncomplete) {
		t.Fatalf("taskClaimable gating mismatch")
	}
	info := &pb.TaskInfo{
		DailyTasks:  []*pb.Task{farmDaily, dup, ranchDaily},
		GrowthTasks: []*pb.Task{farmLocked, farmClaimed, farmIncomplete, ranchGrowth},
		Tasks:       []*pb.Task{ranchType6},
	}
	farmTasks := collectClaimableTasksByScope(info, taskScopeFarm)
	if len(farmTasks) != 1 || farmTasks[0].GetId() != 1 {
		t.Fatalf("farm claimable = %v, want [1]", idsOfTasks(farmTasks))
	}
	ranchTasks := collectClaimableTasksByScope(info, taskScopeRanch)
	if len(ranchTasks) != 3 || ranchTasks[0].GetId() != 6 || ranchTasks[1].GetId() != 5 || ranchTasks[2].GetId() != 7 {
		t.Fatalf("ranch claimable = %v, want [6 5 7]", idsOfTasks(ranchTasks))
	}
	restaurantTask := mk(8, 7, 2, 2, false, true)
	restInfo := &pb.TaskInfo{Tasks: []*pb.Task{farmDaily, ranchDaily, restaurantTask}}
	restTasks := collectClaimableTasksByScope(restInfo, taskScopeRestaurant)
	if len(restTasks) != 1 || restTasks[0].GetId() != 8 {
		t.Fatalf("restaurant claimable = %v, want [8]", idsOfTasks(restTasks))
	}
}

// TestClientReportedTaskSelection verifies cond_type 15/25 incomplete growth tasks are selected.
func TestClientReportedTaskSelection(t *testing.T) {
	mk := func(id int64, cond, progress, total int64, taskType int32) *pb.Task {
		return &pb.Task{Id: id, CondType: cond, Progress: progress, TotalProgress: total, TaskType: taskType, IsUnlocked: true}
	}
	info := &pb.TaskInfo{GrowthTasks: []*pb.Task{
		mk(1, 15, 0, 1, 1),
		mk(2, 25, 0, 1, 1),
		mk(3, 15, 1, 1, 1),
		mk(4, 15, 0, 1, 2),
		mk(5, 7, 0, 1, 1),
	}}
	picked := pickClientReportedTasks(info, taskScopeFarm)
	if len(picked) != 2 || picked[0].GetId() != 1 || picked[1].GetId() != 2 {
		t.Fatalf("pickClientReportedTasks = %v, want [1 2]", idsOfTasks(picked))
	}
}

func idsOfTasks(tasks []*pb.Task) []int64 {
	ids := make([]int64, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.GetId())
	}
	return ids
}

// TestActivePendingPointIDs verifies only DONE (status 2) chunks are claimed.
func TestActivePendingPointIDs(t *testing.T) {
	active := &pb.Active{Type: 1, Progress: 100, Rewards: []*pb.ActiveReward{
		{PointId: 20, Status: 1}, {PointId: 40, Status: 2}, {PointId: 60, Status: 2}, {PointId: 80, Status: 0},
	}}
	ids := activePendingPointIDs(active)
	if len(ids) != 2 || ids[0] != 40 || ids[1] != 60 {
		t.Fatalf("pending ids = %v, want [40 60]", ids)
	}
	if len(activePendingPointIDs(nil)) != 0 {
		t.Fatalf("nil active should have no pending ids")
	}
	if activeLabel(1) != "日活跃" || activeLabel(2) != "周活跃" {
		t.Fatalf("active labels mismatch")
	}
}
