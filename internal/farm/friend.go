package farm

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"qqfarm/internal/gateway"
	"qqfarm/internal/logx"
	"qqfarm/internal/pb"
)

// Friend domain service names and pacing constants.
const (
	FriendService   = "gamepb.friendpb.FriendService"
	VisitService    = "gamepb.visitpb.VisitService"
	InteractService = "gamepb.interactpb.InteractService"
	// EnterReasonFriend matches the official client's "visit a friend" reason code.
	enterReasonFriend int32 = 2
	// friendBatchSize bounds how many GIDs are sent to one GetGameFriends request.
	friendBatchSize = 50
)

// GetInteractRecords fetches recent visitor interaction records, the seed source for QQ friend GIDs.
// On QQ, FriendService.GetAll rejects requests with code 1000020, so friend discovery goes
// through visitor GIDs followed by GetGameFriends instead.
func GetInteractRecords(c *gateway.Client) ([]*pb.InteractRecord, error) {
	reply := &pb.InteractRecordsReply{}
	if err := call(c, InteractService, "InteractRecords", nil, reply); err != nil {
		return nil, err
	}
	return reply.Records, nil
}

// GetGameFriends queries friend previews for the given friend GIDs (batch request, sync_flag=1).
func GetGameFriends(c *gateway.Client, gids []int64) (*pb.GetAllReply, error) {
	reply := &pb.GetAllReply{}
	if err := call(c, FriendService, "GetGameFriends", &pb.GetGameFriendsRequest{Gids: gids, SyncFlag: 1}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// discoverFriends merges persisted known friend GIDs with recent visitor GIDs from interact
// records, then batch-queries GetGameFriends for their roster previews. It returns the friends
// and the full sorted GID list (including empty-preview friends) so callers can persist new GIDs.
func discoverFriends(c *gateway.Client, knownGIDs []int64, logger *logx.Logger) ([]*pb.GameFriend, []int64, error) {
	myGID := c.State().GID
	gidSet := map[int64]bool{}
	for _, gid := range knownGIDs {
		if gid > 0 && gid != myGID {
			gidSet[gid] = true
		}
	}
	if records, err := GetInteractRecords(c); err != nil {
		logger.Debugf("读取访客互动记录失败：%v", err)
	} else {
		for _, record := range records {
			if record != nil && record.VisitorGid > 0 && record.VisitorGid != myGID {
				gidSet[record.VisitorGid] = true
			}
		}
	}
	gids := make([]int64, 0, len(gidSet))
	for gid := range gidSet {
		gids = append(gids, gid)
	}
	sort.Slice(gids, func(i, j int) bool { return gids[i] < gids[j] })
	if len(gids) == 0 {
		return nil, gids, nil
	}

	seen := map[int64]bool{}
	friends := []*pb.GameFriend{}
	for start := 0; start < len(gids); start += friendBatchSize {
		end := start + friendBatchSize
		if end > len(gids) {
			end = len(gids)
		}
		reply, err := GetGameFriends(c, gids[start:end])
		if err != nil {
			logger.Warnf("获取好友列表失败（GetGameFriends）：%v", err)
			continue
		}
		for _, friend := range reply.GameFriends {
			if friend == nil || friend.Gid == 0 || seen[friend.Gid] {
				continue
			}
			seen[friend.Gid] = true
			friends = append(friends, friend)
		}
	}
	return friends, gids, nil
}

// EnterFriendFarm enters a friend's farm; the reply carries the friend's profile and land list.
func EnterFriendFarm(c *gateway.Client, hostGID int64) (*pb.EnterReply, error) {
	reply := &pb.EnterReply{}
	if err := call(c, VisitService, "Enter", &pb.EnterRequest{HostGid: hostGID, Reason: enterReasonFriend}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// LeaveFriendFarm leaves a friend's farm; failures are ignored because leaving is best-effort.
func LeaveFriendFarm(c *gateway.Client, hostGID int64) {
	_ = call(c, VisitService, "Leave", &pb.LeaveRequest{HostGid: hostGID}, nil)
}

// HelpWater waters the given lands on a friend's farm.
func HelpWater(c *gateway.Client, hostGID int64, landIDs []int64) (*pb.WaterLandReply, error) {
	reply := &pb.WaterLandReply{}
	if err := call(c, PlantService, "WaterLand", &pb.WaterLandRequest{LandIds: landIDs, HostGid: hostGID}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// HelpWeed removes weeds from the given lands on a friend's farm.
func HelpWeed(c *gateway.Client, hostGID int64, landIDs []int64) (*pb.WeedOutReply, error) {
	reply := &pb.WeedOutReply{}
	if err := call(c, PlantService, "WeedOut", &pb.WeedOutRequest{LandIds: landIDs, HostGid: hostGID}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// HelpInsecticide removes pests from the given lands on a friend's farm.
func HelpInsecticide(c *gateway.Client, hostGID int64, landIDs []int64) (*pb.InsecticideReply, error) {
	reply := &pb.InsecticideReply{}
	if err := call(c, PlantService, "Insecticide", &pb.InsecticideRequest{LandIds: landIDs, HostGid: hostGID}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// StealHarvest harvests mature stealable crops from a friend's farm.
func StealHarvest(c *gateway.Client, hostGID int64, landIDs []int64) (*pb.HarvestReply, error) {
	reply := &pb.HarvestReply{}
	req := &pb.HarvestRequest{LandIds: landIDs, HostGid: hostGID, IsAll: true}
	if err := call(c, PlantService, "Harvest", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// PutInsects places insects on a friend's living crops.
func PutInsects(c *gateway.Client, hostGID int64, landIDs []int64) (*pb.PutInsectsReply, error) {
	reply := &pb.PutInsectsReply{}
	req := &pb.PutInsectsRequest{HostGid: hostGID, LandIds: landIDs}
	if err := call(c, PlantService, "PutInsects", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// PutWeeds places weeds on a friend's living crops.
func PutWeeds(c *gateway.Client, hostGID int64, landIDs []int64) (*pb.PutWeedsReply, error) {
	reply := &pb.PutWeedsReply{}
	req := &pb.PutWeedsRequest{HostGid: hostGID, LandIds: landIDs}
	if err := call(c, PlantService, "PutWeeds", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// FriendAnalysis is the actionable view of a friend's lands from VisitService.Enter.
type FriendAnalysis struct {
	Stealable []int64
	NeedWater []int64
	NeedWeed  []int64
	NeedBug   []int64
	// CanPutBug/CanPutWeed list living crops that still accept another insect/weed owner
	// (the game allows at most two owners per land and one placement per visitor).
	CanPutBug  []int64
	CanPutWeed []int64
}

// sliceHasInt64 reports whether value appears in ids.
func sliceHasInt64(ids []int64, value int64) bool {
	for _, id := range ids {
		if id == value {
			return true
		}
	}
	return false
}

// AnalyzeFriendLands classifies a friend's lands: mature stealable crops go to Stealable, living
// crops with dry_num or weed/insect owners go to the matching help bucket, and living crops
// without two owners or the player's own placement go to CanPutBug/CanPutWeed. Mature crops are
// not also help targets, and dead crops are ignored, mirroring the official help/steal rules.
func AnalyzeFriendLands(lands []*pb.LandInfo, nowSec, myGID int64) *FriendAnalysis {
	out := &FriendAnalysis{
		Stealable: []int64{}, NeedWater: []int64{}, NeedWeed: []int64{}, NeedBug: []int64{},
		CanPutBug: []int64{}, CanPutWeed: []int64{},
	}
	for _, land := range lands {
		if land == nil || land.Plant == nil || len(land.Plant.Phases) == 0 {
			continue
		}
		plant := land.Plant
		current := CurrentPhase(plant.Phases, nowSec)
		if current == nil {
			continue
		}
		switch current.Phase {
		case phaseMature:
			if plant.Stealable {
				out.Stealable = append(out.Stealable, land.Id)
			}
			continue
		case phaseDead:
			continue
		}
		if plant.DryNum > 0 {
			out.NeedWater = append(out.NeedWater, land.Id)
		}
		if len(plant.WeedOwners) > 0 {
			out.NeedWeed = append(out.NeedWeed, land.Id)
		}
		if len(plant.InsectOwners) > 0 {
			out.NeedBug = append(out.NeedBug, land.Id)
		}
		if len(plant.WeedOwners) < 2 && !sliceHasInt64(plant.WeedOwners, myGID) {
			out.CanPutWeed = append(out.CanPutWeed, land.Id)
		}
		if len(plant.InsectOwners) < 2 && !sliceHasInt64(plant.InsectOwners, myGID) {
			out.CanPutBug = append(out.CanPutBug, land.Id)
		}
	}
	return out
}

// friendPreviewHasWork reports whether a friend's roster preview advertises any help or steal work.
func friendPreviewHasWork(friend *pb.GameFriend, doHelp, doSteal bool) bool {
	if friend == nil || friend.Plant == nil {
		return false
	}
	p := friend.Plant
	if doSteal && p.StealPlantNum > 0 {
		return true
	}
	if doHelp && (p.DryNum > 0 || p.WeedNum > 0 || p.InsectNum > 0) {
		return true
	}
	return false
}

// friendDisplayName picks the best label for logs.
func friendDisplayName(friend *pb.GameFriend) string {
	if friend.Remark != "" {
		return friend.Remark
	}
	if friend.Name != "" {
		return friend.Name
	}
	return fmt.Sprintf("GID:%d", friend.Gid)
}

// FriendActionSummary counts successful friend-farm actions in one patrol round.
type FriendActionSummary struct {
	Visited int
	Steal   int
	Water   int
	Weed    int
	Bug     int
	PutBug  int
	PutWeed int
}

// String renders non-zero action counts as "偷菜1/浇水2/除草3/除虫4/放虫1/放草2".
func (s FriendActionSummary) String() string {
	parts := []string{}
	if s.Steal > 0 {
		parts = append(parts, fmt.Sprintf("偷菜%d", s.Steal))
	}
	if s.Water > 0 {
		parts = append(parts, fmt.Sprintf("浇水%d", s.Water))
	}
	if s.Weed > 0 {
		parts = append(parts, fmt.Sprintf("除草%d", s.Weed))
	}
	if s.Bug > 0 {
		parts = append(parts, fmt.Sprintf("除虫%d", s.Bug))
	}
	if s.PutBug > 0 {
		parts = append(parts, fmt.Sprintf("放虫%d", s.PutBug))
	}
	if s.PutWeed > 0 {
		parts = append(parts, fmt.Sprintf("放草%d", s.PutWeed))
	}
	return strings.Join(parts, "/")
}

// patrolFriends visits friends whose preview shows help or steal work and performs the enabled
// actions. Visits are serialized: each friend is entered, processed, and left before the next.
// All failures are logged and skipped so one unavailable friend never aborts the round.
func (a *Automation) patrolFriends() {
	if !a.opts.DoFriendHelp && !a.opts.DoSteal && !a.opts.DoMischief {
		return
	}
	a.store.MaybeReload()
	myGID := a.client.State().GID

	known := make([]int64, 0, len(a.knownFriendGIDs))
	for gid := range a.knownFriendGIDs {
		known = append(known, gid)
	}
	friends, allGIDs, err := discoverFriends(a.client, known, a.logger)
	if err != nil {
		a.logger.Warnf("获取好友列表失败：%v", err)
		return
	}
	if len(allGIDs) == 0 {
		a.logger.Infof("好友发现为空：访客互动记录里还没有好友 GID（等好友来访后会自动发现）")
		return
	}
	// Persist both visitor-derived and existing GIDs so restart/offline friends stay queryable.
	grown := len(allGIDs) != len(a.knownFriendGIDs)
	for _, gid := range allGIDs {
		if !a.knownFriendGIDs[gid] {
			grown = true
			a.knownFriendGIDs[gid] = true
		}
	}
	if grown && a.opts.OnFriendGIDs != nil {
		a.opts.OnFriendGIDs(allGIDs)
	}
	if len(friends) == 0 {
		a.logger.Debugf("好友预览为空（GetGameFriends 未返回任何好友）")
		return
	}
	targets := make([]*pb.GameFriend, 0, len(friends))
	seen := map[int64]bool{}
	for _, friend := range friends {
		if friend == nil || friend.Gid == 0 || friend.Gid == myGID || seen[friend.Gid] {
			continue
		}
		seen[friend.Gid] = true
		if friendPreviewHasWork(friend, a.opts.DoFriendHelp, a.opts.DoSteal) {
			targets = append(targets, friend)
		}
	}
	// Mischief-only candidates: friends whose preview shows no help/steal work are likely
	// growing clean crops that can still accept weeds/bugs. Cap extra visits per round and
	// skip them entirely once the daily mischief budget is exhausted.
	if a.opts.DoMischief && (a.badRemaining(operationPutBugID) > 0 || a.badRemaining(operationPutWeedID) > 0) {
		badCandidates := make([]*pb.GameFriend, 0, len(friends))
		for _, friend := range friends {
			if friend == nil || friend.Gid == 0 || friend.Gid == myGID || seen[friend.Gid] {
				continue
			}
			if friendPreviewHasWork(friend, true, true) {
				continue
			}
			badCandidates = append(badCandidates, friend)
		}
		sort.SliceStable(badCandidates, func(i, j int) bool { return badCandidates[i].GetLevel() > badCandidates[j].GetLevel() })
		const maxBadTargetsPerRound = 4
		if len(badCandidates) > maxBadTargetsPerRound {
			badCandidates = badCandidates[:maxBadTargetsPerRound]
		}
		for _, friend := range badCandidates {
			if seen[friend.Gid] {
				continue
			}
			seen[friend.Gid] = true
			targets = append(targets, friend)
		}
	}
	if len(targets) == 0 {
		a.logger.Debugf("好友巡查：%d 位好友暂无需帮忙、可偷或可放草放虫的作物", len(friends))
		return
	}

	summary := FriendActionSummary{}
	a.mischiefOpsThisRound = 0
	for _, friend := range targets {
		if !a.client.IsConnected() {
			break
		}
		a.visitFriend(friend, myGID, &summary)
		// Pause between friends so consecutive farm entries look human-paced.
		sleepJitter(600, 1200)
	}
	if text := summary.String(); text != "" {
		a.logger.Infof("好友巡查：访问 %d 人 → %s", summary.Visited, text)
	}
}

// visitFriend enters one friend's farm, applies help/steal actions, and always leaves afterward.
func (a *Automation) visitFriend(friend *pb.GameFriend, myGID int64, summary *FriendActionSummary) {
	name := friendDisplayName(friend)
	enter, err := EnterFriendFarm(a.client, friend.Gid)
	if err != nil {
		a.logger.Debugf("进入好友 %s 农场失败：%v", name, err)
		return
	}
	summary.Visited++
	defer LeaveFriendFarm(a.client, friend.Gid)
	if len(enter.Lands) == 0 {
		return
	}
	analysis := AnalyzeFriendLands(enter.Lands, a.client.ServerNowSec(), myGID)
	parts := []string{}

	// Batch help first; fall back to one-land calls when a batch is partially rejected.
	if a.opts.DoFriendHelp {
		if len(analysis.NeedWeed) > 0 {
			if ok := a.helpLands(friend.Gid, analysis.NeedWeed, func(ids []int64) error {
				_, err := HelpWeed(a.client, friend.Gid, ids)
				return err
			}); ok > 0 {
				summary.Weed += ok
				parts = append(parts, fmt.Sprintf("除草%d", ok))
			}
		}
		if len(analysis.NeedBug) > 0 {
			if ok := a.helpLands(friend.Gid, analysis.NeedBug, func(ids []int64) error {
				_, err := HelpInsecticide(a.client, friend.Gid, ids)
				return err
			}); ok > 0 {
				summary.Bug += ok
				parts = append(parts, fmt.Sprintf("除虫%d", ok))
			}
		}
		if len(analysis.NeedWater) > 0 {
			if ok := a.helpLands(friend.Gid, analysis.NeedWater, func(ids []int64) error {
				_, err := HelpWater(a.client, friend.Gid, ids)
				return err
			}); ok > 0 {
				summary.Water += ok
				parts = append(parts, fmt.Sprintf("浇水%d", ok))
			}
		}
	}
	if a.opts.DoSteal && len(analysis.Stealable) > 0 {
		if ok := a.helpLands(friend.Gid, analysis.Stealable, func(ids []int64) error {
			_, err := StealHarvest(a.client, friend.Gid, ids)
			return err
		}); ok > 0 {
			summary.Steal += ok
			parts = append(parts, fmt.Sprintf("偷菜%d", ok))
		}
	}
	if a.opts.DoMischief && a.mischiefOpsThisRound < maxMischiefOpsPerRound {
		budget := maxMischiefOpsPerRound - a.mischiefOpsThisRound
		if len(analysis.CanPutBug) > 0 && a.badRemaining(operationPutBugID) > 0 {
			targets := analysis.CanPutBug
			if len(targets) > maxPutPerFriend {
				targets = targets[:maxPutPerFriend]
			}
			if len(targets) > budget {
				targets = targets[:budget]
			}
			if ok := a.putMischiefLands(friend.Gid, operationPutBugID, targets, func(ids []int64) ([]*pb.OperationLimit, error) {
				reply, err := PutInsects(a.client, friend.Gid, ids)
				if err != nil {
					return nil, err
				}
				return reply.GetOperationLimits(), nil
			}); ok > 0 {
				a.mischiefOpsThisRound += ok
				summary.PutBug += ok
				parts = append(parts, fmt.Sprintf("放虫%d", ok))
			}
		}
		budget = maxMischiefOpsPerRound - a.mischiefOpsThisRound
		if budget > 0 && len(analysis.CanPutWeed) > 0 && a.badRemaining(operationPutWeedID) > 0 {
			targets := analysis.CanPutWeed
			if len(targets) > maxPutPerFriend {
				targets = targets[:maxPutPerFriend]
			}
			if len(targets) > budget {
				targets = targets[:budget]
			}
			if ok := a.putMischiefLands(friend.Gid, operationPutWeedID, targets, func(ids []int64) ([]*pb.OperationLimit, error) {
				reply, err := PutWeeds(a.client, friend.Gid, ids)
				if err != nil {
					return nil, err
				}
				return reply.GetOperationLimits(), nil
			}); ok > 0 {
				a.mischiefOpsThisRound += ok
				summary.PutWeed += ok
				parts = append(parts, fmt.Sprintf("放草%d", ok))
			}
		}
	}
	if len(parts) > 0 {
		a.logger.Infof("好友 %s：%s", name, strings.Join(parts, "/"))
	}
}

// helpLands runs action on all land ids in one batch and falls back to single-land calls when
// the batch fails (for example one land was already helped by someone else). It returns the
// number of lands the server accepted and logs the last error at debug level.
func (a *Automation) helpLands(hostGID int64, landIDs []int64, action func(ids []int64) error) int {
	if len(landIDs) == 0 {
		return 0
	}
	err := action(landIDs)
	if err == nil {
		return len(landIDs)
	}
	batchErr := err
	okCount := 0
	for _, landID := range landIDs {
		if err := action([]int64{landID}); err != nil {
			a.logger.Debugf("好友操作失败 host=%d land=%d：%v", hostGID, landID, err)
		} else {
			okCount++
		}
	}
	if okCount == 0 {
		a.logger.Debugf("好友操作整批失败 host=%d lands=%v：%v", hostGID, landIDs, batchErr)
	}
	return okCount
}

// runFriendRoundOnce is a test hook that runs friend patrol synchronously and returns its error.
func (a *Automation) runFriendRoundOnce() error {
	if !a.opts.DoFriendHelp && !a.opts.DoSteal && !a.opts.DoMischief {
		return errors.New("friend actions are disabled")
	}
	a.patrolFriends()
	return nil
}
