package farm

import (
	"strings"

	"qqfarm/internal/pb"
)

// Friend mischief automation ("放虫 / 放草"): PutInsects and PutWeeds on eligible friend crops.
// The server tracks daily operation counters in OperationLimit records; the official client
// shares a 100/day budget (id 10003) plus a separate bug sub-budget (id 10004). The bot keeps
// the latest server counters plus local increments for the current CST day and stops as soon
// as the remaining budget reaches zero.

const (
	operationBadSharedID    int64 = 10003
	operationPutBugLimitID  int64 = 10004
	operationPutBugID       int64 = 10005
	operationPutWeedID      int64 = 10006
	badDailyDefaultLimit    int64 = 100
	mischiefConsecutiveFail       = 3
	// maxMischiefOpsPerRound bounds PutInsects/PutWeeds calls inside one friend patrol so
	// writing one by one never starves the farm patrol loop; remaining budget resumes next round.
	maxMischiefOpsPerRound = 24
	maxPutPerFriend        = 10
)

// opLimitSnapshot is one operation counter from a server OperationLimit record.
type opLimitSnapshot struct {
	dayTimes      int64
	dayTimesLimit int64
}

// resetOpLimitsIfNewDay clears the tracked counters when the CST calendar day changes.
func (a *Automation) resetOpLimitsIfNewDay(nowSec int64) {
	day := activityDayKey(nowSec)
	if a.limitDay == day {
		return
	}
	a.limitDay = day
	a.opLimits = map[int64]opLimitSnapshot{}
	a.badLocalShared = 0
	a.badLocalBug = 0
}

// applyOperationLimits merges server OperationLimit records into the daily counter cache.
func (a *Automation) applyOperationLimits(limits []*pb.OperationLimit) {
	if len(limits) == 0 {
		return
	}
	if a.client != nil {
		a.resetOpLimitsIfNewDay(a.client.ServerNowSec())
	}
	if a.opLimits == nil {
		a.opLimits = map[int64]opLimitSnapshot{}
	}
	for _, limit := range limits {
		if limit == nil || limit.GetId() <= 0 {
			continue
		}
		a.opLimits[limit.GetId()] = opLimitSnapshot{
			dayTimes:      limit.GetDayTimes(),
			dayTimesLimit: limit.GetDayTimesLt(),
		}
	}
}

// badRemaining returns how many more mischief operations of opID are allowed today.
func (a *Automation) badRemaining(opID int64) int64 {
	if a.client != nil {
		a.resetOpLimitsIfNewDay(a.client.ServerNowSec())
	}
	shared := a.opLimits[operationBadSharedID]
	sharedLimit := shared.dayTimesLimit
	if sharedLimit <= 0 {
		sharedLimit = badDailyDefaultLimit
	}
	sharedUsed := shared.dayTimes
	if a.badLocalShared > sharedUsed {
		sharedUsed = a.badLocalShared
	}
	sharedRemaining := sharedLimit - sharedUsed
	if sharedRemaining < 0 {
		sharedRemaining = 0
	}
	if opID != operationPutBugID {
		return sharedRemaining
	}
	bug := a.opLimits[operationPutBugLimitID]
	if bug.dayTimesLimit <= 0 {
		return sharedRemaining
	}
	bugUsed := bug.dayTimes
	if a.badLocalBug > bugUsed {
		bugUsed = a.badLocalBug
	}
	bugRemaining := bug.dayTimesLimit - bugUsed
	if bugRemaining < 0 {
		bugRemaining = 0
	}
	if bugRemaining < sharedRemaining {
		return bugRemaining
	}
	return sharedRemaining
}

// recordBadSuccess increments local daily counters after a successful PutInsects/PutWeeds.
func (a *Automation) recordBadSuccess(opID, count int64) {
	if count <= 0 {
		return
	}
	a.badLocalShared += count
	if opID == operationPutBugID {
		a.badLocalBug += count
	}
}

// canOperateRemote asks the server whether this friend still accepts the operation today.
// Failures fall back to allowed so the subsequent RPC can make the final decision.
func (a *Automation) canOperateRemote(hostGID, opID int64) bool {
	reply := &pb.CheckCanOperateReply{}
	req := &pb.CheckCanOperateRequest{HostGid: hostGID, OperationId: opID}
	if err := call(a.client, PlantService, "CheckCanOperate", req, reply); err != nil {
		a.logger.Debugf("好友操作额度查询失败（按允许处理）：%v", err)
		return true
	}
	return reply.GetCanOperate()
}

// mischiefLabel names an operation for debug logs.
func mischiefLabel(opID int64) string {
	if opID == operationPutBugID {
		return "虫"
	}
	return "草"
}

// putMischiefLands performs PutInsects or PutWeeds one land at a time, respecting the shared
// daily budget, the per-friend CheckCanOperate gate and a consecutive-failure circuit breaker.
func (a *Automation) putMischiefLands(hostGID, opID int64, landIDs []int64, action func(ids []int64) ([]*pb.OperationLimit, error)) int {
	if len(landIDs) == 0 {
		return 0
	}
	remaining := a.badRemaining(opID)
	if remaining <= 0 {
		return 0
	}
	if int64(len(landIDs)) > remaining {
		landIDs = landIDs[:remaining]
	}
	if !a.canOperateRemote(hostGID, opID) {
		return 0
	}
	ok := 0
	failures := 0
	for _, landID := range landIDs {
		limits, err := action([]int64{landID})
		if err != nil {
			msg := err.Error()
			if !strings.Contains(msg, "1001046") {
				a.logger.Debugf("好友放%s失败 host=%d land=%d：%v", mischiefLabel(opID), hostGID, landID, err)
				failures++
				if failures >= mischiefConsecutiveFail {
					break
				}
			}
			if a.badRemaining(opID) <= 0 {
				break
			}
			continue
		}
		failures = 0
		a.applyOperationLimits(limits)
		a.recordBadSuccess(opID, 1)
		ok++
		if a.badRemaining(opID) <= 0 {
			break
		}
		sleepJitter(180, 380)
	}
	return ok
}
