package farm

import (
	"fmt"
	"strings"
	"time"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
)

// Daily task automation for both the farm scene (task_type 1 growth / 2 daily / others) and
// the ranch scene (task_type 4 growth / 5 daily). Completed tasks are claimed individually
// with ClaimTaskReward (do_shared when share_multiple > 1, falling back to normal claim), and
// farm activity chests (日活跃/周活跃) are claimed with ClaimDailyReward.

const (
	TaskService         = "gamepb.taskpb.TaskService"
	taskCheckInterval   = 3 * time.Minute
	taskBackoffInterval = 5 * time.Minute
	taskStepDelay       = 300 * time.Millisecond

	ranchSceneTaskGlobalID int32 = 2
	farmTaskMaxPasses            = 2
)

// GetTaskInfo reads task state for the farm scene (sceneID 0) or ranch scene (sceneID 2).
func GetTaskInfo(c *gateway.Client, sceneID int32) (*pb.TaskInfo, error) {
	reply := &pb.TaskInfoReply{}
	if err := call(c, TaskService, "TaskInfo", &pb.TaskInfoRequest{GlobalSceneId: sceneID}, reply); err != nil {
		return nil, err
	}
	return reply.GetTaskInfo(), nil
}

// ClaimTaskReward claims one completed task reward, optionally requesting the share multiplier.
func ClaimTaskReward(c *gateway.Client, taskID int64, doShared bool) (*pb.ClaimTaskRewardReply, error) {
	reply := &pb.ClaimTaskRewardReply{}
	req := &pb.ClaimTaskRewardRequest{Id: taskID, DoShared: doShared}
	if err := call(c, TaskService, "ClaimTaskReward", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// BatchClaimTaskReward claims several task rewards in one request.
func BatchClaimTaskReward(c *gateway.Client, taskIDs []int64, doShared bool) (*pb.BatchClaimTaskRewardReply, error) {
	reply := &pb.BatchClaimTaskRewardReply{}
	req := &pb.BatchClaimTaskRewardRequest{Ids: taskIDs, DoShared: doShared}
	if err := call(c, TaskService, "BatchClaimTaskReward", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// ClaimDailyReward claims pending activity milestone rewards (type 1 daily, 2 weekly).
func ClaimDailyReward(c *gateway.Client, activeType int32, pointIDs []int64) (*pb.ClaimDailyRewardReply, error) {
	reply := &pb.ClaimDailyRewardReply{}
	req := &pb.ClaimDailyRewardRequest{Type: activeType, PointIds: pointIDs}
	if err := call(c, TaskService, "ClaimDailyReward", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// taskClaimable reports whether a task is unlocked, unfinished, unclaimed and complete.
func taskClaimable(task *pb.Task) bool {
	if task == nil || task.GetId() <= 0 || !task.GetIsUnlocked() || task.GetIsClaimed() {
		return false
	}
	return task.GetTotalProgress() > 0 && task.GetProgress() >= task.GetTotalProgress()
}

// collectClaimableTasks gathers unique claimable tasks for either the farm scene (exclude
// ranch task types 4/5) or the ranch scene (only task types 4/5).
func collectClaimableTasks(info *pb.TaskInfo, ranch bool) []*pb.Task {
	if info == nil {
		return nil
	}
	seen := map[int64]bool{}
	out := []*pb.Task{}
	appendTask := func(task *pb.Task) {
		if task == nil || task.GetId() <= 0 || seen[task.GetId()] {
			return
		}
		isRanchType := task.GetTaskType() == 4 || task.GetTaskType() == 5
		if ranch != isRanchType {
			return
		}
		if !taskClaimable(task) {
			return
		}
		seen[task.GetId()] = true
		out = append(out, task)
	}
	lists := [][]*pb.Task{info.GetGrowthTasks(), info.GetDailyTasks(), info.GetTasks()}
	for _, list := range lists {
		for _, task := range list {
			appendTask(task)
		}
	}
	return out
}

// activePendingPointIDs returns point ids whose ActiveReward status is DONE (2).
func activePendingPointIDs(active *pb.Active) []int64 {
	if active == nil {
		return nil
	}
	ids := []int64{}
	for _, reward := range active.GetRewards() {
		if reward != nil && reward.GetStatus() == 2 && reward.GetPointId() > 0 {
			ids = append(ids, reward.GetPointId())
		}
	}
	return ids
}

// taskLabel names a task by scene and task type for logs.
func taskLabel(task *pb.Task, ranch bool) string {
	if ranch {
		if task.GetTaskType() == 5 {
			return "每日任务"
		}
		return "成长任务"
	}
	switch task.GetTaskType() {
	case 1:
		return "成长任务"
	case 2:
		return "每日任务"
	default:
		return "任务"
	}
}

// taskDesc returns the task description or a fallback id label.
func taskDesc(task *pb.Task) string {
	if desc := strings.TrimSpace(task.GetDesc()); desc != "" {
		return desc
	}
	return fmt.Sprintf("任务#%d", task.GetId())
}

// activeLabel names an activity type (1 daily, 2 weekly).
func activeLabel(activeType int32) string {
	switch activeType {
	case 1:
		return "日活跃"
	case 2:
		return "周活跃"
	default:
		return fmt.Sprintf("活跃%d", activeType)
	}
}

// claimOneTask claims one task with share multiplier when available, falling back to a normal
// claim if the shared claim is rejected. It returns the claim reply and whether sharing worked.
func (a *Automation) claimOneTask(task *pb.Task) (*pb.ClaimTaskRewardReply, bool, error) {
	shared := task.GetShareMultiple() > 1
	reply, err := ClaimTaskReward(a.client, task.GetId(), shared)
	if err != nil && shared {
		reply, err = ClaimTaskReward(a.client, task.GetId(), false)
		shared = false
	}
	return reply, shared, err
}

// maybeClaimFarmTasks checks farm tasks and activity rewards at most once per check interval.
func (a *Automation) maybeClaimFarmTasks() {
	if !a.opts.DoFarmTasks || a.client == nil {
		return
	}
	now := time.Now()
	if now.Before(a.farmTaskBackoff) || now.Sub(a.lastFarmTaskCheck) < taskCheckInterval {
		return
	}
	a.lastFarmTaskCheck = now
	info, err := GetTaskInfo(a.client, 0)
	if err != nil {
		a.farmTaskBackoff = now.Add(taskBackoffInterval)
		a.logger.Warnf("任务：读取农场任务失败，%d 分钟后重试：%v", int(taskBackoffInterval.Minutes()), err)
		return
	}
	claimedTasks, claimedActives := 0, 0
	for pass := 0; pass < farmTaskMaxPasses; pass++ {
		tasks := collectClaimableTasks(info, false)
		if len(tasks) == 0 {
			break
		}
		claimedThisPass := 0
		for _, task := range tasks {
			reply, shared, cerr := a.claimOneTask(task)
			if cerr != nil {
				a.logger.Warnf("任务：领取%s「%s」失败：%v", taskLabel(task, false), taskDesc(task), cerr)
				continue
			}
			claimedTasks++
			claimedThisPass++
			if reply.GetTaskInfo() != nil {
				info = reply.GetTaskInfo()
			}
			shareTag := ""
			if shared {
				shareTag = fmt.Sprintf("（%d倍）", task.GetShareMultiple())
			}
			rewardText := a.formatTravelRewards(reply.GetItems())
			if rewardText != "" {
				a.logger.Infof("任务：领取%s「%s」%s → %s", taskLabel(task, false), taskDesc(task), shareTag, rewardText)
			} else {
				a.logger.Infof("任务：领取%s「%s」%s", taskLabel(task, false), taskDesc(task), shareTag)
			}
			time.Sleep(taskStepDelay)
		}
		if claimedThisPass == 0 {
			break
		}
	}
	if info != nil {
		for _, active := range info.GetActives() {
			ids := activePendingPointIDs(active)
			if len(ids) == 0 {
				continue
			}
			reply, aerr := ClaimDailyReward(a.client, active.GetType(), ids)
			if aerr != nil {
				a.logger.Warnf("任务：领取%s奖励失败：%v", activeLabel(active.GetType()), aerr)
				continue
			}
			claimedActives += len(ids)
			if reply.GetTaskInfo() != nil {
				info = reply.GetTaskInfo()
			}
			rewardText := a.formatTravelRewards(reply.GetItems())
			if rewardText != "" {
				a.logger.Infof("任务：领取%s奖励（%d 档）→ %s", activeLabel(active.GetType()), len(ids), rewardText)
			} else {
				a.logger.Infof("任务：领取%s奖励（%d 档）", activeLabel(active.GetType()), len(ids))
			}
			time.Sleep(taskStepDelay)
		}
	}
	if claimedTasks == 0 && claimedActives == 0 {
		a.logger.Debugf("任务：农场暂无可领取的任务或活跃奖励")
	}
}

// maybeClaimRanchTasks claims ranch-scene tasks (types 4/5). It must be called while the
// session is in the ranch scene; TaskInfo is queried with global_scene_id=2.
func (a *Automation) maybeClaimRanchTasks() {
	if !a.opts.DoRanchTasks || a.client == nil {
		return
	}
	now := time.Now()
	if now.Before(a.ranchTaskBackoff) || now.Sub(a.lastRanchTaskCheck) < taskCheckInterval {
		return
	}
	a.lastRanchTaskCheck = now
	info, err := GetTaskInfo(a.client, ranchSceneTaskGlobalID)
	if err != nil {
		a.ranchTaskBackoff = now.Add(taskBackoffInterval)
		a.logger.Debugf("牧场任务：读取牧场任务失败，稍后重试：%v", err)
		return
	}
	tasks := collectClaimableTasks(info, true)
	if len(tasks) == 0 {
		a.logger.Debugf("牧场任务：暂无可领取的任务奖励")
		return
	}
	claimed := 0
	for _, task := range tasks {
		reply, shared, cerr := a.claimOneTask(task)
		if cerr != nil {
			a.logger.Warnf("牧场任务：领取%s「%s」失败：%v", taskLabel(task, true), taskDesc(task), cerr)
			continue
		}
		claimed++
		shareTag := ""
		if shared {
			shareTag = fmt.Sprintf("（%d倍）", task.GetShareMultiple())
		}
		rewardText := a.formatTravelRewards(reply.GetItems())
		if rewardText != "" {
			a.logger.Infof("牧场任务：领取%s「%s」%s → %s", taskLabel(task, true), taskDesc(task), shareTag, rewardText)
		} else {
			a.logger.Infof("牧场任务：领取%s「%s」%s", taskLabel(task, true), taskDesc(task), shareTag)
		}
		time.Sleep(taskStepDelay)
	}
	if claimed > 0 {
		a.logger.Infof("牧场任务：本轮共领取 %d 个任务奖励", claimed)
	}
}
