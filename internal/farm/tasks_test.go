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
	farmTasks := collectClaimableTasks(info, false)
	if len(farmTasks) != 2 || farmTasks[0].GetId() != 1 || farmTasks[1].GetId() != 7 {
		t.Fatalf("farm claimable = %v, want [1 7]", idsOfTasks(farmTasks))
	}
	ranchTasks := collectClaimableTasks(info, true)
	if len(ranchTasks) != 2 || ranchTasks[0].GetId() != 6 || ranchTasks[1].GetId() != 5 {
		t.Fatalf("ranch claimable = %v, want [6 5]", idsOfTasks(ranchTasks))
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
