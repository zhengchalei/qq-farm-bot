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

// ClientReportProgress reports client-side task progress for tasks whose condition is
// reported by the official client (for example "打开好友面板").
func ClientReportProgress(c *gateway.Client, taskID, progress int64) (*pb.ClientReportProgressReply, error) {
	reply := &pb.ClientReportProgressReply{}
	req := &pb.ClientReportProgressRequest{TaskId: taskID, Progress: progress}
	if err := call(c, TaskService, "ClientReportProgress", req, reply); err != nil {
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

// taskScope selects which task types belong to the current scene. The server mixes farm
// (types 0-3), ranch/homestead (4/5/6) and restaurant (7/8/9) tasks into the same TaskInfo
// envelope, so each scene must only claim its own tasks.
type taskScope int

const (
	taskScopeFarm taskScope = iota
	taskScopeRanch
	taskScopeRestaurant
)

// isRanchTaskType reports whether taskType belongs to the ranch/homestead scene.
func isRanchTaskType(taskType int32) bool {
	return taskType == 4 || taskType == 5 || taskType == 6
}

// isRestaurantTaskType reports whether taskType belongs to the restaurant scene.
func isRestaurantTaskType(taskType int32) bool {
	return taskType >= 7
}

// taskInScope reports whether a task belongs to the given scene.
func taskInScope(task *pb.Task, scope taskScope) bool {
	if task == nil {
		return false
	}
	taskType := task.GetTaskType()
	switch scope {
	case taskScopeRanch:
		return isRanchTaskType(taskType)
	case taskScopeRestaurant:
		return isRestaurantTaskType(taskType) || taskType == 0
	default:
		return !isRanchTaskType(taskType) && !isRestaurantTaskType(taskType)
	}
}

// collectTasksInScope returns unique tasks (claimable or not) belonging to one scene.
func collectTasksInScope(info *pb.TaskInfo, scope taskScope) []*pb.Task {
	if info == nil {
		return nil
	}
	seen := map[int64]bool{}
	out := []*pb.Task{}
	appendTask := func(task *pb.Task) {
		if task == nil || task.GetId() <= 0 || seen[task.GetId()] || !taskInScope(task, scope) {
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

// collectClaimableTasks gathers unique claimable tasks for the requested scene.
func collectClaimableTasks(info *pb.TaskInfo, ranch bool) []*pb.Task {
	scope := taskScopeFarm
	if ranch {
		scope = taskScopeRanch
	}
	return collectClaimableTasksByScope(info, scope)
}

// collectClaimableTasksByScope gathers unique claimable tasks for one scene.
func collectClaimableTasksByScope(info *pb.TaskInfo, scope taskScope) []*pb.Task {
	out := []*pb.Task{}
	for _, task := range collectTasksInScope(info, scope) {
		if taskClaimable(task) {
			out = append(out, task)
		}
	}
	return out
}

// clientReportCondTypes are task cond_type values completed by reporting client progress
// instead of a server-side game action (e.g. "打开好友面板").
var clientReportCondTypes = map[int64]bool{15: true, 25: true}

// isDailyTaskType reports whether the task type carries daily rather than growth progress.
func isDailyTaskType(taskType int32) bool {
	return taskType == 2 || taskType == 5 || taskType == 8
}

// pickClientReportedTasks selects incomplete client-reported growth tasks in one scope.
func pickClientReportedTasks(info *pb.TaskInfo, scope taskScope) []*pb.Task {
	out := []*pb.Task{}
	for _, task := range collectTasksInScope(info, scope) {
		if !clientReportCondTypes[task.GetCondType()] || !task.GetIsUnlocked() || task.GetIsClaimed() {
			continue
		}
		if isDailyTaskType(task.GetTaskType()) || task.GetTotalProgress() <= 0 || task.GetProgress() >= task.GetTotalProgress() {
			continue
		}
		out = append(out, task)
	}
	return out
}

// reportClientProgressTasks reports client-side task progress and returns the refreshed
// TaskInfo along with how many tasks were advanced.
func (a *Automation) reportClientProgressTasks(info *pb.TaskInfo, scope taskScope, label string) (*pb.TaskInfo, int) {
	if info == nil {
		return info, 0
	}
	advanced := 0
	for _, task := range pickClientReportedTasks(info, scope) {
		total := task.GetTotalProgress()
		if total <= 0 {
			total = 1
		}
		reply, err := ClientReportProgress(a.client, task.GetId(), total)
		if err != nil {
			a.logger.Warnf("%s：上报成长任务「%s」进度失败：%v", label, taskDesc(task), err)
			continue
		}
		if reply.GetTaskInfo() != nil {
			info = reply.GetTaskInfo()
		}
		updated := findTaskByID(info, task.GetId())
		if updated != nil && updated.GetProgress() >= total {
			advanced++
			a.logger.Infof("%s：成长任务「%s」进度已补齐 (%d/%d)", label, taskDesc(task), total, total)
		} else {
			a.logger.Debugf("%s：成长任务「%s」进度上报未生效", label, taskDesc(task))
		}
		time.Sleep(taskStepDelay)
	}
	return info, advanced
}

// findTaskByID locates a task across all TaskInfo lists.
func findTaskByID(info *pb.TaskInfo, id int64) *pb.Task {
	if info == nil {
		return nil
	}
	for _, list := range [][]*pb.Task{info.GetGrowthTasks(), info.GetDailyTasks(), info.GetTasks()} {
		for _, task := range list {
			if task != nil && task.GetId() == id {
				return task
			}
		}
	}
	return nil
}

// claimPendingActives claims all DONE activity milestone rewards in one TaskInfo.
func (a *Automation) claimPendingActives(info *pb.TaskInfo, label string) (*pb.TaskInfo, int) {
	if info == nil {
		return info, 0
	}
	claimed := 0
	for _, active := range info.GetActives() {
		ids := activePendingPointIDs(active)
		if len(ids) == 0 {
			continue
		}
		reply, err := ClaimDailyReward(a.client, active.GetType(), ids)
		if err != nil {
			a.logger.Warnf("%s：领取%s奖励失败：%v", label, activeLabel(active.GetType()), err)
			continue
		}
		claimed += len(ids)
		if reply.GetTaskInfo() != nil {
			info = reply.GetTaskInfo()
		}
		text := a.formatTravelRewards(reply.GetItems())
		if text != "" {
			a.logger.Infof("%s：领取%s奖励（%d 档）→ %s", label, activeLabel(active.GetType()), len(ids), text)
		} else {
			a.logger.Infof("%s：领取%s奖励（%d 档）", label, activeLabel(active.GetType()), len(ids))
		}
		time.Sleep(taskStepDelay)
	}
	return info, claimed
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
func taskLabel(task *pb.Task, scope taskScope) string {
	taskType := task.GetTaskType()
	if isDailyTaskType(taskType) {
		return "每日任务"
	}
	switch scope {
	case taskScopeRestaurant:
		return "餐厅任务"
	case taskScopeRanch:
		return "牧场任务"
	}
	switch taskType {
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

// claimTasksInScope claims every claimable task in one scene, in multiple passes so
// newly unlocked growth tasks in the same check are also claimed.
func (a *Automation) claimTasksInScope(info *pb.TaskInfo, scope taskScope, label string) (*pb.TaskInfo, int) {
	claimed := 0
	for pass := 0; pass < farmTaskMaxPasses; pass++ {
		tasks := collectClaimableTasksByScope(info, scope)
		if len(tasks) == 0 {
			break
		}
		claimedThisPass := 0
		for _, task := range tasks {
			reply, shared, err := a.claimOneTask(task)
			if err != nil {
				a.logger.Warnf("%s：领取%s「%s」失败：%v", label, taskLabel(task, scope), taskDesc(task), err)
				continue
			}
			claimed++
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
				a.logger.Infof("%s：领取%s「%s」%s → %s", label, taskLabel(task, scope), taskDesc(task), shareTag, rewardText)
			} else {
				a.logger.Infof("%s：领取%s「%s」%s", label, taskLabel(task, scope), taskDesc(task), shareTag)
			}
			time.Sleep(taskStepDelay)
		}
		if claimedThisPass == 0 {
			break
		}
	}
	return info, claimed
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
	info, reported := a.reportClientProgressTasks(info, taskScopeFarm, "任务")
	if reported > 0 {
		if fresh, ferr := GetTaskInfo(a.client, 0); ferr == nil {
			info = fresh
		}
	}
	info, claimedTasks := a.claimTasksInScope(info, taskScopeFarm, "任务")
	_, claimedActives := a.claimPendingActives(info, "任务")
	if reported == 0 && claimedTasks == 0 && claimedActives == 0 {
		a.logger.Debugf("任务：农场暂无可领取的任务或活跃奖励")
	}
}

// maybeClaimRanchTasks claims ranch-scene tasks (types 4/5/6). It must be called while the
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
	info, _ = a.reportClientProgressTasks(info, taskScopeRanch, "牧场任务")
	info, claimed := a.claimTasksInScope(info, taskScopeRanch, "牧场任务")
	_, claimedActives := a.claimPendingActives(info, "牧场任务")
	if claimed == 0 && claimedActives == 0 {
		a.logger.Debugf("牧场任务：暂无可领取的任务奖励")
	}
}

// claimRestaurantTasks claims restaurant-scene task rewards and activity milestones.
func (a *Automation) claimRestaurantTasks(info *pb.TaskInfo) int {
	info, reported := a.reportClientProgressTasks(info, taskScopeRestaurant, "餐厅任务")
	if reported > 0 {
		if fresh, ferr := GetTaskInfo(a.client, restaurantSceneID); ferr == nil {
			info = fresh
		}
	}
	info, claimed := a.claimTasksInScope(info, taskScopeRestaurant, "餐厅任务")
	_, claimedActives := a.claimPendingActives(info, "餐厅任务")
	return claimed + claimedActives
}
