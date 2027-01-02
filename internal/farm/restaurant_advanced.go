package farm

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
	"qqfarm/internal/rpb"
)

// Restaurant advanced automation: auto staffing (hire/rebalance NPC employees), study
// (dispatch/recall/pay food-coin tuition only), decoration/takeout item use, and restaurant
// activity reward claims (开业大吉 / 爆单计划). Every RPC here runs while patrolRestaurant holds
// the restaurant global scene; friend study visits enter and always leave the friend scene.

const (
	RestaurantBuildService = "gamepb.restaurantpb.RestaurantBuildService"

	restaurantHireCheckInterval = 2 * time.Minute
	restaurantHireBackoff       = 10 * time.Minute
	restaurantHireMaxPerRound   = 2

	restaurantStudyCheckInterval = 5 * time.Minute
	restaurantStudyBackoff       = 10 * time.Minute
	restaurantStudyMaxHosts      = 6

	restaurantActivityCheckInterval = 5 * time.Minute
	restaurantActivityBackoff       = 10 * time.Minute
	restaurantActivityMaxClaims     = 20

	restaurantDecorCheckInterval = 10 * time.Minute
	restaurantDecorBackoff       = 30 * time.Minute
	restaurantDecorMaxPerRound   = 3

	restaurantHireSeconds6  = 6 * 3600
	restaurantHireSeconds12 = 12 * 3600
	restaurantHireSeconds24 = 24 * 3600

	restaurantOpeningClaimTaskCmd = 82
	restaurantOpeningClaimTierCmd = 83
	restaurantGrowthFundClaimCmd  = 76

	restaurantStudyTuitionDueCode = "1054111"
	restaurantStudyNotOpenCode    = "1054101"
	restaurantStudyAlreadyCode    = "1054105"
	restaurantStudyHostFullCode   = "1054106"
	restaurantStudyLastHostCode   = "1054108"
)

// restaurantDecorUseConfigs maps restaurant placement/consumable items to the official
// item-use config id (ItemUseConfig). Decor: 6021 大麦 / 6022 满堂红 / 6023 彩蝶迎宾;
// takeout: 80041/80042/80043.
var restaurantDecorUseConfigs = map[int64]int64{
	6021:  602106,
	6022:  602206,
	6023:  602306,
	80041: 27,
	80042: 28,
	80043: 29,
}

var restaurantDecorItemOrder = []int64{6021, 6022, 6023, 80041, 80042, 80043}

var restaurantRoleOrder = []int32{1, 2, 3}

// ===== RPC helpers =====

// GetRestaurantStaffCandidates fetches the current staff market candidates.
func GetRestaurantStaffCandidates(c *gateway.Client) (*rpb.GetStaffCandidatesResponse, error) {
	reply := &rpb.GetStaffCandidatesResponse{}
	if err := call(c, RestaurantStaffService, "GetStaffCandidates", &rpb.GetStaffCandidatesRequest{}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// HireRestaurantStaff hires the given targets in one request.
func HireRestaurantStaff(c *gateway.Client, targets []*rpb.HireTarget) (*rpb.HireStaffResponse, error) {
	reply := &rpb.HireStaffResponse{}
	if err := call(c, RestaurantStaffService, "HireStaff", &rpb.HireStaffRequest{Targets: targets}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// ChangeRestaurantStaffJob moves one staff member to another role.
func ChangeRestaurantStaffJob(c *gateway.Client, employmentID, job int64) (*rpb.ChangeStaffJobResponse, error) {
	reply := &rpb.ChangeStaffJobResponse{}
	req := &rpb.ChangeStaffJobRequest{EmploymentId: employmentID, Job: int32(job)}
	if err := call(c, RestaurantStaffService, "ChangeStaffJob", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// GetRestaurantStudyDispatches reads the player's study dispatch records.
func GetRestaurantStudyDispatches(c *gateway.Client) (*rpb.GetStudyDispatchesReply, error) {
	reply := &rpb.GetStudyDispatchesReply{}
	if err := call(c, RestaurantStudyService, "GetStudyDispatches", &rpb.GetStudyDispatchesRequest{}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// GetRestaurantStudyCandidates reads learnable dishes from a friend's restaurant.
func GetRestaurantStudyCandidates(c *gateway.Client, hostGID int64, hostType int32) (*rpb.GetStudyCandidatesReply, error) {
	reply := &rpb.GetStudyCandidatesReply{}
	req := &rpb.GetStudyCandidatesRequest{HostGid: hostGID, HostType: hostType}
	if err := call(c, RestaurantStudyService, "GetStudyCandidates", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// DispatchRestaurantStudy starts studying one dish at a friend's restaurant.
func DispatchRestaurantStudy(c *gateway.Client, hostGID, dishID int64, hostType int32) (*rpb.DispatchStudyReply, error) {
	reply := &rpb.DispatchStudyReply{}
	req := &rpb.DispatchStudyRequest{HostGid: hostGID, DishId: dishID, HostType: hostType}
	if err := call(c, RestaurantStudyService, "DispatchStudy", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// RecallRestaurantStudy recalls/settles a finished study dispatch.
func RecallRestaurantStudy(c *gateway.Client, dispatchID int64) (*rpb.RecallStudyReply, error) {
	reply := &rpb.RecallStudyReply{}
	req := &rpb.RecallStudyRequest{DispatchId: dispatchID}
	if err := call(c, RestaurantStudyService, "RecallStudy", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// PayRestaurantStudyTuition settles outstanding study tuition before recalling.
func PayRestaurantStudyTuition(c *gateway.Client, dispatchID int64) (*rpb.PayStudyTuitionReply, error) {
	reply := &rpb.PayStudyTuitionReply{}
	req := &rpb.PayStudyTuitionRequest{DispatchId: dispatchID}
	if err := call(c, RestaurantStudyService, "PayStudyTuition", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// CleanRestaurantSocialItems removes social items placed in the player's restaurant.
func CleanRestaurantSocialItems(c *gateway.Client) (*rpb.CleanSocialItemsReply, error) {
	reply := &rpb.CleanSocialItemsReply{}
	if err := call(c, RestaurantSocialService, "CleanSocialItems", &rpb.CleanSocialItemsRequest{}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// EnterFriendRestaurant enters a friend's restaurant scene.
func EnterFriendRestaurant(c *gateway.Client, hostGID int64, hostType int32) (*rpb.EnterSceneReply, error) {
	reply := &rpb.EnterSceneReply{}
	req := &rpb.EnterSceneRequest{
		HostGid:       hostGID,
		GlobalSceneId: restaurantSceneID,
		Reason:        enterReasonFriend,
		HostType:      hostType,
	}
	if err := call(c, VisitService, "EnterScene", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// LeaveFriendRestaurant leaves a friend's restaurant scene.
func LeaveFriendRestaurant(c *gateway.Client, hostGID int64, hostType int32) error {
	req := &rpb.LeaveSceneRequest{
		HostGid:       hostGID,
		GlobalSceneId: restaurantSceneID,
		HostType:      hostType,
	}
	return call(c, VisitService, "LeaveScene", req, &rpb.LeaveSceneReply{})
}

// ListRestaurantActivities reads the scene-3 activity tree.
func ListRestaurantActivities(c *gateway.Client) (*pb.ListReply, error) {
	reply := &pb.ListReply{}
	if err := call(c, ActivityService, "List", &pb.ListRequest{GameSceneId: restaurantSceneID}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// OperateRestaurantActivity sends a restaurant activity operation (claim/task/tier/growth fund).
func OperateRestaurantActivity(c *gateway.Client, req *pb.OperateRequest) (*pb.OperateReply, error) {
	reply := &pb.OperateReply{}
	if err := call(c, ActivityService, "Operate", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// UseRestaurantSceneItem uses one item in the restaurant scene with an optional host/config.
func UseRestaurantSceneItem(c *gateway.Client, itemID, uid, count, hostGID, useConfigID int64) (*pb.UseReply, error) {
	reply := &pb.UseReply{}
	req := &pb.UseRequest{
		Item: &pb.Item{Id: itemID, Uid: uid, Count: count},
		Target: &pb.UseTarget{
			HostGid:     hostGID,
			UseConfigId: useConfigID,
		},
	}
	if err := call(c, ItemService, "Use", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// ===== Staff planning helpers =====

// restaurantRoleName names one restaurant job.
func restaurantRoleName(role int32) string {
	switch role {
	case 1:
		return "厨师"
	case 2:
		return "服务员"
	case 3:
		return "安保"
	default:
		return fmt.Sprintf("岗位%d", role)
	}
}

// restaurantStoveCount counts stove furniture (item ids starting with 18020001) in the layout.
// It returns ok=false when no layout/furniture data is available.
func restaurantStoveCount(layout *rpb.Layout) (int64, bool) {
	if layout == nil || len(layout.GetFurnitures()) == 0 {
		return 0, false
	}
	var n int64
	for _, f := range layout.GetFurnitures() {
		if f == nil || f.GetItemId() <= 0 {
			continue
		}
		if strings.HasPrefix(strconv.FormatInt(f.GetItemId(), 10), "18020001") {
			n++
		}
	}
	return n, true
}

// restaurantRoleCounts counts current staff by job.
func restaurantRoleCounts(staffs []*rpb.Staff) map[int32]int64 {
	counts := map[int32]int64{1: 0, 2: 0, 3: 0}
	for _, s := range staffs {
		if s == nil {
			continue
		}
		if job := s.GetJob(); job >= 1 && job <= 3 {
			counts[job]++
		}
	}
	return counts
}

// restaurantQuotaRow finds the quota row for one role.
func restaurantQuotaRow(quotas []*rpb.StaffQuota, role int32) *rpb.StaffQuota {
	for _, q := range quotas {
		if q != nil && q.GetJob() == role {
			return q
		}
	}
	return nil
}

// restaurantRoleAllowed reports whether the quota table lists this role. An empty quota list
// is treated as unrestricted.
func restaurantRoleAllowed(quotas []*rpb.StaffQuota, role int32) bool {
	if len(quotas) == 0 {
		return true
	}
	return restaurantQuotaRow(quotas, role) != nil
}

// restaurantQuotaMax returns the per-role max; 0 means no per-role hard cap.
func restaurantQuotaMax(quotas []*rpb.StaffQuota, role int32) int64 {
	if row := restaurantQuotaRow(quotas, role); row != nil && row.GetMax() > 0 {
		return row.GetMax()
	}
	return 0
}

// restaurantRoleTargets computes desired staff counts from stove count and capacity. Chefs
// match stoves (bounded by capacity and quota), guards take at most one slot when capacity >= 2,
// and waiters fill the remaining slots.
func restaurantRoleTargets(capacity, stoves int64, stovesKnown bool, counts map[int32]int64, quotas []*rpb.StaffQuota) map[int32]int64 {
	targets := map[int32]int64{1: 0, 2: 0, 3: 0}
	if capacity <= 0 {
		return targets
	}
	curChef, curGuard := counts[1], counts[3]
	guardTarget := int64(0)
	if capacity >= 2 && restaurantRoleAllowed(quotas, 3) {
		guardTarget = 1
		if max := restaurantQuotaMax(quotas, 3); max > 0 && guardTarget > max {
			guardTarget = max
		}
	}
	reservedGuard := curGuard
	if guardTarget > reservedGuard {
		reservedGuard = guardTarget
	}
	chefTarget := int64(0)
	if stovesKnown && restaurantRoleAllowed(quotas, 1) {
		chefTarget = stoves
		if avail := capacity - reservedGuard; avail < chefTarget {
			chefTarget = avail
		}
		if chefTarget < 0 {
			chefTarget = 0
		}
		if max := restaurantQuotaMax(quotas, 1); max > 0 && chefTarget > max {
			chefTarget = max
		}
	}
	reservedChef := curChef
	if chefTarget > reservedChef {
		reservedChef = chefTarget
	}
	waiterTarget := int64(0)
	if restaurantRoleAllowed(quotas, 2) {
		waiterTarget = capacity - reservedChef - reservedGuard
		if waiterTarget < 0 {
			waiterTarget = 0
		}
		if max := restaurantQuotaMax(quotas, 2); max > 0 && waiterTarget > max {
			waiterTarget = max
		}
	}
	targets[1] = chefTarget
	targets[2] = waiterTarget
	targets[3] = guardTarget
	return targets
}

// restaurantRoleVacancy reports whether one more candidate may be hired for role.
func restaurantRoleVacancy(staffs []*rpb.Staff, capacity int64, quotas []*rpb.StaffQuota, role int32) bool {
	if capacity <= 0 || int64(len(staffs)) >= capacity || role < 1 || role > 3 {
		return false
	}
	if !restaurantRoleAllowed(quotas, role) {
		return false
	}
	if max := restaurantQuotaMax(quotas, role); max > 0 {
		if restaurantRoleCounts(staffs)[role] >= max {
			return false
		}
	}
	return true
}

// selectRestaurantHireCost picks a hire tier within budget. It prefers the default 6h shift,
// then 12h and 24h, choosing the cheapest tier for the selected duration.
func selectRestaurantHireCost(costs []*rpb.HireCostPreview, budget int64) (*rpb.HireCostPreview, bool) {
	if budget < 0 {
		return nil, false
	}
	for _, duration := range []int64{restaurantHireSeconds6, restaurantHireSeconds12, restaurantHireSeconds24} {
		var best *rpb.HireCostPreview
		for _, cost := range costs {
			if cost == nil || cost.GetTierId() <= 0 || cost.GetHireSec() != duration || cost.GetWage() < 0 {
				continue
			}
			if cost.GetWage() > budget {
				continue
			}
			if best == nil || cost.GetWage() < best.GetWage() ||
				(cost.GetWage() == best.GetWage() && cost.GetTierId() < best.GetTierId()) {
				best = cost
			}
		}
		if best != nil {
			return best, true
		}
	}
	return nil, false
}

// restaurantBriefPresent reports whether a restaurant brief carries actual shop data.
func restaurantBriefPresent(b *rpb.RestaurantBrief) bool {
	return b != nil && (strings.TrimSpace(b.GetName()) != "" || b.GetLevel() > 0)
}

// restaurantStaffCandidateSource resolves an employable candidate's source and target ids.
// Source 1 is a system NPC (cfg_id based), source 2 is a friend candidate (gid based). Both are
// accepted like the official reference automation; self, already-employed and shop-bound
// candidates are excluded.
func restaurantStaffCandidateSource(c *rpb.StaffCandidate, selfGID int64, employedCfg map[int64]bool, employedFriends map[int64]bool) (int32, int64, int64, bool) {
	if c == nil || c.GetState() != 1 {
		return 0, 0, 0, false
	}
	p := c.GetTarget()
	// The server omits source (0) for some candidates; the official client infers a friend
	// candidate when a shop brief is present and an NPC candidate otherwise.
	source := int32(1)
	if p != nil && p.GetSource() != 0 {
		source = p.GetSource()
	} else if restaurantBriefPresent(c.GetShop()) || restaurantBriefPresent(c.GetEmployerShop()) {
		source = 2
	}
	if source == 2 {
		if p == nil || p.GetGid() <= 0 || p.GetGid() == selfGID || employedFriends[p.GetGid()] {
			return 0, 0, 0, false
		}
		if restaurantBriefPresent(c.GetEmployerShop()) {
			return 0, 0, 0, false
		}
		return 2, p.GetGid(), c.GetCfgId(), true
	}
	if source != 1 {
		return 0, 0, 0, false
	}
	if c.GetCfgId() <= 0 || employedCfg[c.GetCfgId()] {
		return 0, 0, 0, false
	}
	if p != nil && p.GetGid() != 0 {
		return 0, 0, 0, false
	}
	if restaurantBriefPresent(c.GetShop()) || restaurantBriefPresent(c.GetEmployerShop()) {
		return 0, 0, 0, false
	}
	return 1, 0, c.GetCfgId(), true
}

// restaurantCandidateRoleScore scores a candidate's buffs for one role.
func restaurantCandidateRoleScore(c *rpb.StaffCandidate, role int32) int64 {
	var score int64
	for _, buff := range c.GetBuffs() {
		if buff == nil || buff.GetType() <= 0 {
			continue
		}
		scopeKind := buff.GetScopeKind()
		scopeRole := buff.GetScopeRole()
		if scopeKind != 1 && scopeRole != 0 && scopeRole != int64(role) {
			continue
		}
		grade := buff.GetGrade()
		if grade < 1 {
			grade = 1
		}
		score += grade*1_000_000 + buff.GetEffectValue()
	}
	if c.GetWorkingJob() == role {
		score++
	}
	return score
}

// selectRestaurantHire chooses the best NPC hire target for a vacant role under budget.
func selectRestaurantHire(
	staffs []*rpb.Staff,
	candidates []*rpb.StaffCandidate,
	targets map[int32]int64,
	capacity int64,
	quotas []*rpb.StaffQuota,
	budget int64,
	selfGID int64,
	employedCfg map[int64]bool,
	employedFriends map[int64]bool,
) (*rpb.HireTarget, *rpb.HireCostPreview, *rpb.StaffCandidate, bool) {
	counts := restaurantRoleCounts(staffs)
	var bestTarget *rpb.HireTarget
	var bestCost *rpb.HireCostPreview
	var bestCandidate *rpb.StaffCandidate
	var bestScore int64
	bestRole := int32(0)
	for _, role := range restaurantRoleOrder {
		if counts[role] >= targets[role] || !restaurantRoleVacancy(staffs, capacity, quotas, role) {
			continue
		}
		for _, c := range candidates {
			source, targetID, cfgID, ok := restaurantStaffCandidateSource(c, selfGID, employedCfg, employedFriends)
			if !ok {
				continue
			}
			if job := c.GetWorkingJob(); job != 0 && job != role {
				continue
			}
			cost, ok := selectRestaurantHireCost(c.GetHireCosts(), budget)
			if !ok {
				continue
			}
			score := restaurantCandidateRoleScore(c, role)
			better := bestTarget == nil || score > bestScore ||
				(score == bestScore && cost.GetWage() < bestCost.GetWage()) ||
				(score == bestScore && cost.GetWage() == bestCost.GetWage() && role < bestRole)
			if !better {
				continue
			}
			bestScore = score
			bestRole = role
			bestCost = cost
			bestCandidate = c
			target := &rpb.HireTarget{
				Source: source,
				Job:    role,
				TierId: cost.GetTierId(),
			}
			if source == 2 {
				target.TargetId = targetID
			} else {
				target.CfgId = cfgID
			}
			bestTarget = target
		}
	}
	if bestTarget == nil {
		return nil, nil, nil, false
	}
	return bestTarget, bestCost, bestCandidate, true
}

// staffEmploymentID returns the employment id (preferred) or staff id for job changes.
func staffEmploymentID(s *rpb.Staff) int64 {
	if s == nil {
		return 0
	}
	if id := s.GetEmploymentId(); id > 0 {
		return id
	}
	return s.GetStaffId()
}

// rebalanceRestaurantStaff moves movable staff from overstaffed roles to open roles.
func (a *Automation) rebalanceRestaurantStaff(staffs []*rpb.Staff, targets map[int32]int64, quotas []*rpb.StaffQuota) int {
	counts := restaurantRoleCounts(staffs)
	moved := map[int]bool{}
	changed := 0
	for step := 0; step < 8; step++ {
		from, to := int32(0), int32(0)
		for _, r := range restaurantRoleOrder {
			if counts[r] > targets[r] {
				from = r
				break
			}
		}
		if from == 0 {
			break
		}
		for _, r := range restaurantRoleOrder {
			if r == from || counts[r] >= targets[r] {
				continue
			}
			if max := restaurantQuotaMax(quotas, r); max > 0 && counts[r] >= max {
				continue
			}
			to = r
			break
		}
		if to == 0 {
			break
		}
		bestIdx := -1
		var bestScore int64
		for i, s := range staffs {
			if s == nil || moved[i] || staffEmploymentID(s) <= 0 {
				continue
			}
			if s.GetJob() != from {
				continue
			}
			score := int64(0)
			for _, buff := range s.GetBuffs() {
				if buff == nil || buff.GetType() <= 0 {
					continue
				}
				scopeKind := buff.GetScopeKind()
				scopeRole := buff.GetScopeRole()
				if scopeKind != 1 && scopeRole != 0 && scopeRole != int64(to) {
					continue
				}
				grade := buff.GetGrade()
				if grade < 1 {
					grade = 1
				}
				score += grade*1_000_000 + buff.GetEffectValue()
			}
			if bestIdx < 0 || score > bestScore {
				bestIdx = i
				bestScore = score
			}
		}
		if bestIdx < 0 {
			break
		}
		staff := staffs[bestIdx]
		name := strings.TrimSpace(staff.GetProfile().GetName())
		if name == "" {
			name = fmt.Sprintf("#%d", staffEmploymentID(staff))
		}
		if _, err := ChangeRestaurantStaffJob(a.client, staffEmploymentID(staff), int64(to)); err != nil {
			a.logger.Debugf("餐厅雇佣：调整「%s」岗位失败：%v", name, err)
			break
		}
		staff.Job = to
		counts[from]--
		counts[to]++
		moved[bestIdx] = true
		changed++
		a.logger.Infof("餐厅雇佣：将「%s」从%s调整为%s", name, restaurantRoleName(from), restaurantRoleName(to))
		time.Sleep(restaurantStepDelay)
	}
	return changed
}

// restaurantCandidateSummary renders a compact diagnostic view of market candidates for logs.
func restaurantCandidateSummary(candidates []*rpb.StaffCandidate, selfGID int64, employedCfg, employedFriends map[int64]bool) string {
	parts := make([]string, 0, len(candidates))
	for i, c := range candidates {
		if i >= 8 {
			parts = append(parts, fmt.Sprintf("…共%d", len(candidates)))
			break
		}
		if c == nil {
			continue
		}
		src, _, cfg, ok := restaurantStaffCandidateSource(c, selfGID, employedCfg, employedFriends)
		source := c.GetTarget().GetSource()
		costs := make([]string, 0, len(c.GetHireCosts()))
		for _, cost := range c.GetHireCosts() {
			if cost != nil {
				costs = append(costs, fmt.Sprintf("%dh:%d", cost.GetHireSec()/3600, cost.GetWage()))
			}
		}
		flags := ""
		if !ok {
			flags = "!"
		}
		parts = append(parts, fmt.Sprintf("%s#%d src=%d/%d cfg=%d job=%d state=%d costs=[%s]", flags,
			i, source, src, cfg, c.GetWorkingJob(), c.GetState(), strings.Join(costs, ",")))
	}
	return strings.Join(parts, " ")
}

// runRestaurantHireStep rebalances existing staff and hires affordable NPCs to fill vacancies.
func (a *Automation) runRestaurantHireStep(rest *rpb.Restaurant) []string {
	if !a.opts.DoRestaurantHire || a.client == nil {
		return nil
	}
	now := time.Now()
	if now.Before(a.restaurantHireBackoff) {
		return nil
	}
	if !a.lastRestaurantHire.IsZero() && now.Sub(a.lastRestaurantHire) < restaurantHireCheckInterval {
		return nil
	}
	a.lastRestaurantHire = now

	overview, err := GetRestaurantEmployOverview(a.client)
	if err != nil {
		a.logger.Debugf("餐厅雇佣：读取员工概览失败：%v", err)
		return nil
	}
	employer := overview.GetEmployerState()
	if employer == nil || employer.GetMaxStaffs() <= 0 {
		return nil
	}
	staffs := append([]*rpb.Staff(nil), employer.GetStaffs()...)
	capacity := employer.GetMaxStaffs()
	quotas := employer.GetQuotas()
	stoves, stovesKnown := restaurantStoveCount(rest.GetLayout())
	targets := restaurantRoleTargets(capacity, stoves, stovesKnown, restaurantRoleCounts(staffs), quotas)

	actions := []string{}
	if a.rebalanceRestaurantStaff(staffs, targets, quotas) > 0 {
		actions = append(actions, "调整员工岗位")
	}

	counts := restaurantRoleCounts(staffs)
	needHire := false
	for _, role := range restaurantRoleOrder {
		if counts[role] < targets[role] && restaurantRoleVacancy(staffs, capacity, quotas, role) {
			needHire = true
			break
		}
	}
	if !needHire {
		return actions
	}

	coins, err := a.restaurantCoinBalance()
	if err != nil {
		a.logger.Debugf("餐厅雇佣：读取美食金币失败：%v", err)
		return actions
	}
	budget := coins - restaurantCoinReserve
	if budget < 0 {
		budget = 0
	}
	if budget <= 0 {
		a.logger.Debugf("餐厅雇佣：美食金币不足（保留 %d），暂不雇佣", restaurantCoinReserve)
		return actions
	}
	candReply, err := GetRestaurantStaffCandidates(a.client)
	if err != nil {
		a.logger.Debugf("餐厅雇佣：读取候选员工失败：%v", err)
		a.restaurantHireBackoff = now.Add(restaurantHireBackoff)
		return actions
	}
	candidates := candReply.GetCandidates()
	employedCfg := map[int64]bool{}
	employedFriends := map[int64]bool{}
	for _, s := range staffs {
		if s == nil {
			continue
		}
		if s.GetCfgId() > 0 {
			employedCfg[s.GetCfgId()] = true
		}
		if p := s.GetProfile(); p != nil && p.GetGid() > 0 {
			employedFriends[p.GetGid()] = true
		}
	}
	selfGID := int64(0)
	if state := a.client.State(); state.GID > 0 {
		selfGID = state.GID
	}

	hired := 0
	for hired < restaurantHireMaxPerRound {
		target, cost, cand, ok := selectRestaurantHire(staffs, candidates, targets, capacity, quotas, budget, selfGID, employedCfg, employedFriends)
		if !ok {
			if hired == 0 && (a.lastRestaurantHireNote.IsZero() || time.Since(a.lastRestaurantHireNote) >= 6*time.Hour) {
				a.lastRestaurantHireNote = time.Now()
				a.logger.Infof("餐厅雇佣：暂无可雇佣候选（在岗 %d/%d，目标 %d/%d/%d，候选 %d：%s）",
					len(staffs), capacity, targets[1], targets[2], targets[3], len(candidates),
					restaurantCandidateSummary(candidates, selfGID, employedCfg, employedFriends))
			}
			break
		}
		reply, herr := HireRestaurantStaff(a.client, []*rpb.HireTarget{target})
		if herr != nil {
			a.logger.Warnf("餐厅雇佣：雇佣%s失败：%v", restaurantRoleName(target.GetJob()), herr)
			a.restaurantHireBackoff = now.Add(restaurantHireBackoff)
			break
		}
		if len(reply.GetResults()) == 0 || reply.GetResults()[0].GetCode() != 0 {
			code := int64(0)
			if len(reply.GetResults()) > 0 {
				code = reply.GetResults()[0].GetCode()
			}
			a.logger.Warnf("餐厅雇佣：雇佣%s未成功（错误码 %d）", restaurantRoleName(target.GetJob()), code)
			break
		}
		spent := cost.GetWage()
		if total := reply.GetTotalCost(); total != nil && total.GetCount() > 0 {
			if total.GetId() != restaurantCoinID {
				a.logger.Warnf("餐厅雇佣：回执费用货币异常 id=%d", total.GetId())
			} else {
				spent = total.GetCount()
			}
		}
		if spent > budget {
			budget = 0
		} else {
			budget -= spent
		}
		name := strings.TrimSpace(reply.GetResults()[0].GetStaff().GetProfile().GetName())
		if name == "" && cand != nil {
			name = strings.TrimSpace(cand.GetTarget().GetName())
		}
		if name == "" {
			name = fmt.Sprintf("员工#%d", target.GetCfgId())
		}
		a.logger.Infof("餐厅雇佣：雇佣%s「%s」，消耗 美食金币×%d", restaurantRoleName(target.GetJob()), name, spent)
		actions = append(actions, "雇佣"+restaurantRoleName(target.GetJob()))
		staff := reply.GetResults()[0].GetStaff()
		if staff == nil {
			staff = &rpb.Staff{Job: target.GetJob(), CfgId: target.GetCfgId()}
		}
		staffs = append(staffs, staff)
		if target.GetCfgId() > 0 {
			employedCfg[target.GetCfgId()] = true
		}
		if target.GetSource() == 2 && target.GetTargetId() > 0 {
			employedFriends[target.GetTargetId()] = true
		}
		hired++
		time.Sleep(restaurantStepDelay)
	}
	return actions
}

// ===== Study helpers =====

// unknownVarint reads one varint field from unknown protobuf bytes.
func unknownVarint(b []byte, target protowire.Number) uint64 {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return 0
		}
		b = b[n:]
		if num == target && typ == protowire.VarintType {
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return 0
			}
			return v
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return 0
		}
		b = b[m:]
	}
	return 0
}

// friendHostType reads host_type (field 11, not declared in friendpb) and falls back to the
// official bot-head avatar marker.
func friendHostType(f *pb.GameFriend) int32 {
	if f == nil {
		return 0
	}
	if v := unknownVarint(f.ProtoReflect().GetUnknown(), 11); v > 0 {
		return int32(v)
	}
	if strings.Contains(strings.ToLower(f.GetAvatarUrl()), "img_bothead") {
		return 1
	}
	return 0
}

// restaurantStudyFee validates a study candidate's max tuition and checks budget. Only 美食金币
// (1034) tuition is ever allowed; diamond/non-coin fees are rejected.
func restaurantStudyFee(preview *rpb.StudyPreview, budget int64) (int64, bool) {
	if preview == nil {
		return 0, true
	}
	item := preview.GetMaxTuition()
	if item == nil || item.GetCount() <= 0 {
		return 0, true
	}
	if item.GetId() != restaurantCoinID || item.GetCount() > budget {
		return 0, false
	}
	return item.GetCount(), true
}

// restaurantStudyCandidateAllowed filters candidates against mastered/locked recipes, level
// and the food-coin budget.
func restaurantStudyCandidateAllowed(c *rpb.StudyCandidate, level int64, overview *rpb.RecipeProgressOverview, cat *restaurantDishCatalog, budget int64) bool {
	if c == nil || c.GetDishId() <= 0 {
		return false
	}
	if overview != nil {
		if recipe := overview.GetRecipes()[c.GetDishId()]; recipe != nil {
			state := recipe.GetRecipeState()
			if state == int32(rpb.RecipeState_RECIPE_STATE_MASTERED) ||
				state == int32(rpb.RecipeState_RECIPE_STATE_LEVEL_LOCKED) ||
				state == int32(rpb.RecipeState_RECIPE_STATE_RESEARCHING) {
				return false
			}
		}
	}
	if cat != nil {
		if dish, ok := cat.dish(c.GetDishId()); ok && level > 0 && dish.Level > level {
			return false
		}
	}
	_, ok := restaurantStudyFee(c.GetPreview(), budget)
	return ok
}

// chooseRestaurantStudyCandidate picks the best learnable dish: main dishes first, then higher
// level, higher proficiency and lower tuition.
func chooseRestaurantStudyCandidate(candidates []*rpb.StudyCandidate, level int64, overview *rpb.RecipeProgressOverview, cat *restaurantDishCatalog, budget int64) (*rpb.StudyCandidate, int64) {
	allowed := make([]*rpb.StudyCandidate, 0, len(candidates))
	fees := map[int64]int64{}
	for _, c := range candidates {
		if !restaurantStudyCandidateAllowed(c, level, overview, cat, budget) {
			continue
		}
		fee, _ := restaurantStudyFee(c.GetPreview(), budget)
		fees[c.GetDishId()] = fee
		allowed = append(allowed, c)
	}
	if len(allowed) == 0 {
		return nil, 0
	}
	dishInfo := func(id int64) (restaurantDish, bool) {
		if cat == nil {
			return restaurantDish{}, false
		}
		return cat.dish(id)
	}
	sort.SliceStable(allowed, func(i, j int) bool {
		di, _ := dishInfo(allowed[i].GetDishId())
		dj, _ := dishInfo(allowed[j].GetDishId())
		mainI, mainJ := di.Type == "main", dj.Type == "main"
		if mainI != mainJ {
			return mainI
		}
		if di.Level != dj.Level {
			return di.Level > dj.Level
		}
		if allowed[i].GetTotalProficiency() != allowed[j].GetTotalProficiency() {
			return allowed[i].GetTotalProficiency() > allowed[j].GetTotalProficiency()
		}
		if fees[allowed[i].GetDishId()] != fees[allowed[j].GetDishId()] {
			return fees[allowed[i].GetDishId()] < fees[allowed[j].GetDishId()]
		}
		return allowed[i].GetDishId() < allowed[j].GetDishId()
	})
	chosen := allowed[0]
	return chosen, fees[chosen.GetDishId()]
}

// restaurantStudyTuition extracts a pending tuition item from a dispatch record.
func (a *Automation) restaurantStudyTuition(d *rpb.StudyDispatchView) (int64, int64, string, bool) {
	if d == nil || d.GetTuition() == nil {
		return 0, 0, "", false
	}
	item := d.GetTuition()
	if item.GetId() <= 0 || item.GetCount() <= 0 {
		return 0, 0, "", false
	}
	name := a.store.ItemName(item.GetId())
	if name == "" {
		if item.GetId() == restaurantCoinID {
			name = "美食金币"
		} else {
			name = fmt.Sprintf("物品#%d", item.GetId())
		}
	}
	return item.GetId(), item.GetCount(), name, true
}

// payRestaurantStudyTuition pays a food-coin-only tuition and logs the result.
func (a *Automation) payRestaurantStudyTuition(dispatchID, itemID, count int64, name string, budget int64) (bool, string) {
	if itemID != restaurantCoinID {
		a.logger.Warnf("餐厅偷师：任务 #%d 学费为 %s×%d（非美食金币），跳过自动结清", dispatchID, name, count)
		if a.restaurantStudyBlocked == nil {
			a.restaurantStudyBlocked = map[int64]string{}
		}
		a.restaurantStudyBlocked[dispatchID] = "non-food-coin"
		return false, ""
	}
	if count > budget {
		a.logger.Debugf("餐厅偷师：任务 #%d 学费 %s×%d 超出可用预算 %d", dispatchID, name, count, budget)
		return false, ""
	}
	reply, err := PayRestaurantStudyTuition(a.client, dispatchID)
	if err != nil {
		a.logger.Warnf("餐厅偷师：结清任务 #%d 学费失败：%v", dispatchID, err)
		return false, ""
	}
	if a.restaurantStudyBlocked != nil {
		delete(a.restaurantStudyBlocked, dispatchID)
	}
	cost := reply.GetCost()
	if cost != nil && cost.GetId() > 0 && cost.GetCount() > 0 {
		a.logger.Infof("餐厅偷师：结清学费 %s×%d", a.store.ItemName(cost.GetId()), cost.GetCount())
	}
	gain := reply.GetGainResult()
	if gain != nil {
		a.logger.Infof("餐厅偷师：任务 #%d 已结算，熟练度 +%d（当前 %d）", dispatchID, gain.GetGainedProficiency(), gain.GetTotalProficiency())
	} else {
		a.logger.Infof("餐厅偷师：任务 #%d 学费已结清", dispatchID)
	}
	return true, "结清偷师学费"
}

// runRestaurantStudyStep recalls finished study tasks (food-coin tuition only) and dispatches a
// new learnable dish from a friend's restaurant when no dispatch is active.
func (a *Automation) runRestaurantStudyStep(level int64, cat *restaurantDishCatalog) []string {
	if !a.opts.DoRestaurantStudy || a.client == nil {
		return nil
	}
	now := time.Now()
	if now.Before(a.restaurantStudyBackoff) {
		return nil
	}
	if !a.lastRestaurantStudy.IsZero() && now.Sub(a.lastRestaurantStudy) < restaurantStudyCheckInterval {
		return nil
	}
	a.lastRestaurantStudy = now

	dispatches, err := GetRestaurantStudyDispatches(a.client)
	if err != nil {
		a.logger.Debugf("餐厅偷师：读取偷师任务失败：%v", err)
		return nil
	}
	records := dispatches.GetRecords()
	if a.restaurantStudyBlocked != nil {
		present := map[int64]bool{}
		for _, d := range records {
			if d != nil && d.GetDispatchId() > 0 {
				present[d.GetDispatchId()] = true
			}
		}
		for id := range a.restaurantStudyBlocked {
			if !present[id] {
				delete(a.restaurantStudyBlocked, id)
			}
		}
	}

	coins, coinErr := a.restaurantCoinBalance()
	budget := int64(0)
	if coinErr == nil {
		budget = coins - restaurantCoinReserve
		if budget < 0 {
			budget = 0
		}
	}
	actions := []string{}
	remainingActive := false
	for _, d := range records {
		if d == nil || d.GetDispatchId() <= 0 {
			continue
		}
		if d.GetState() == 1 {
			remainingActive = true
			continue
		}
		if d.GetState() != 2 {
			continue
		}
		if a.restaurantStudyBlocked != nil && a.restaurantStudyBlocked[d.GetDispatchId()] != "" {
			remainingActive = true
			continue
		}
		if itemID, count, name, hasTuition := a.restaurantStudyTuition(d); hasTuition {
			settled, action := a.payRestaurantStudyTuition(d.GetDispatchId(), itemID, count, name, budget)
			if settled {
				if count > budget {
					budget = 0
				} else {
					budget -= count
				}
				actions = append(actions, action)
				time.Sleep(restaurantStepDelay)
			} else {
				remainingActive = true
			}
			continue
		}
		reply, rerr := RecallRestaurantStudy(a.client, d.GetDispatchId())
		if rerr == nil {
			gain := reply.GetGainResult()
			if gain != nil {
				a.logger.Infof("餐厅偷师：召回任务 #%d，熟练度 +%d（当前 %d）", d.GetDispatchId(), gain.GetGainedProficiency(), gain.GetTotalProficiency())
			} else {
				a.logger.Infof("餐厅偷师：召回任务 #%d", d.GetDispatchId())
			}
			actions = append(actions, "召回偷师")
			time.Sleep(restaurantStepDelay)
			continue
		}
		if !strings.Contains(rerr.Error(), restaurantStudyTuitionDueCode) && !strings.Contains(rerr.Error(), "待缴学费") {
			a.logger.Debugf("餐厅偷师：召回任务 #%d 失败：%v", d.GetDispatchId(), rerr)
			remainingActive = true
			continue
		}
		// Tuition due: refresh the dispatch list to read the exact tuition before paying.
		fresh, ferr := GetRestaurantStudyDispatches(a.client)
		if ferr != nil {
			a.logger.Warnf("餐厅偷师：读取待缴学费失败：%v", ferr)
			remainingActive = true
			continue
		}
		var live *rpb.StudyDispatchView
		for _, rec := range fresh.GetRecords() {
			if rec != nil && rec.GetDispatchId() == d.GetDispatchId() {
				live = rec
				break
			}
		}
		if itemID, count, name, hasTuition := a.restaurantStudyTuition(live); hasTuition {
			settled, action := a.payRestaurantStudyTuition(d.GetDispatchId(), itemID, count, name, budget)
			if settled {
				if count > budget {
					budget = 0
				} else {
					budget -= count
				}
				actions = append(actions, action)
				time.Sleep(restaurantStepDelay)
			} else {
				remainingActive = true
			}
		} else {
			a.logger.Warnf("餐厅偷师：任务 #%d 有待缴学费但未返回金额，跳过", d.GetDispatchId())
			remainingActive = true
		}
	}
	if remainingActive {
		return actions
	}

	if coinErr != nil {
		a.logger.Debugf("餐厅偷师：读取美食金币失败：%v", coinErr)
		return actions
	}
	overview, rerr := GetAllRecipeProgress(a.client)
	if rerr != nil {
		a.logger.Debugf("餐厅偷师：读取菜谱进度失败：%v", rerr)
		return actions
	}
	hosts := a.restaurantStudyHosts()
	if len(hosts) == 0 {
		a.logger.Debugf("餐厅偷师：暂无可访问好友餐厅")
		a.restaurantStudyBackoff = now.Add(restaurantStudyBackoff)
		return actions
	}
	attempted := 0
	for _, host := range hosts {
		if attempted >= restaurantStudyMaxHosts {
			break
		}
		attempted++
		entered, eerr := EnterFriendRestaurant(a.client, host.gid, host.hostType)
		if eerr != nil || entered == nil || entered.GetGlobalSceneId() != restaurantSceneID {
			if eerr != nil {
				a.logger.Debugf("餐厅偷师：进入好友 %d 餐厅失败：%v", host.gid, eerr)
			}
			continue
		}
		candReply, cerr := GetRestaurantStudyCandidates(a.client, host.gid, host.hostType)
		if cerr != nil {
			a.logger.Debugf("餐厅偷师：读取好友 %d 可学菜品失败：%v", host.gid, cerr)
			_ = LeaveFriendRestaurant(a.client, host.gid, host.hostType)
			continue
		}
		chosen, fee := chooseRestaurantStudyCandidate(candReply.GetCandidates(), level, overview, cat, budget)
		if chosen == nil {
			_ = LeaveFriendRestaurant(a.client, host.gid, host.hostType)
			continue
		}
		_, derr := DispatchRestaurantStudy(a.client, host.gid, chosen.GetDishId(), host.hostType)
		_ = LeaveFriendRestaurant(a.client, host.gid, host.hostType)
		if derr != nil {
			msg := derr.Error()
			if strings.Contains(msg, restaurantStudyHostFullCode) || strings.Contains(msg, restaurantStudyLastHostCode) ||
				strings.Contains(msg, restaurantStudyNotOpenCode) || strings.Contains(msg, restaurantStudyAlreadyCode) {
				a.logger.Debugf("餐厅偷师：好友 %d 暂不可偷师：%v", host.gid, derr)
			} else {
				a.logger.Debugf("餐厅偷师：向好友 %d 派遣失败：%v", host.gid, derr)
			}
			continue
		}
		name := chosen.GetDishId()
		if cat != nil {
			nameText := cat.name(chosen.GetDishId())
			a.logger.Infof("餐厅偷师：向好友 %d（host_type=%d）派遣学习「%s」，预计学费 美食金币×%d", host.gid, host.hostType, nameText, fee)
		} else {
			a.logger.Infof("餐厅偷师：向好友 %d（host_type=%d）派遣学习菜品 #%d，预计学费 美食金币×%d", host.gid, host.hostType, name, fee)
		}
		actions = append(actions, "派遣偷师")
		return actions
	}
	a.restaurantStudyBackoff = now.Add(restaurantStudyBackoff)
	return actions
}

// restaurantStudyHost is a visit target for study.
type restaurantStudyHost struct {
	gid      int64
	hostType int32
	level    int64
}

// restaurantStudyHosts discovers friends and orders them by normal-friend first, level desc.
func (a *Automation) restaurantStudyHosts() []restaurantStudyHost {
	if a.knownFriendGIDs == nil {
		a.knownFriendGIDs = map[int64]bool{}
	}
	known := make([]int64, 0, len(a.knownFriendGIDs))
	for gid := range a.knownFriendGIDs {
		known = append(known, gid)
	}
	friends, allGIDs, err := discoverFriends(a.client, known, a.logger)
	if err != nil {
		a.logger.Debugf("餐厅偷师：获取好友列表失败：%v", err)
	}
	grown := len(allGIDs) != len(a.knownFriendGIDs)
	for _, gid := range allGIDs {
		if gid <= 0 {
			continue
		}
		if !a.knownFriendGIDs[gid] {
			a.knownFriendGIDs[gid] = true
			grown = true
		}
	}
	if grown && a.opts.OnFriendGIDs != nil {
		a.opts.OnFriendGIDs(allGIDs)
	}
	myGID := a.client.State().GID
	seen := map[int64]bool{myGID: true}
	hosts := make([]restaurantStudyHost, 0, len(friends)+len(allGIDs))
	for _, f := range friends {
		if f == nil || f.GetGid() <= 0 || seen[f.GetGid()] {
			continue
		}
		seen[f.GetGid()] = true
		hosts = append(hosts, restaurantStudyHost{gid: f.GetGid(), hostType: friendHostType(f), level: f.GetLevel()})
	}
	for _, gid := range allGIDs {
		if gid <= 0 || seen[gid] {
			continue
		}
		seen[gid] = true
		hosts = append(hosts, restaurantStudyHost{gid: gid})
	}
	sort.SliceStable(hosts, func(i, j int) bool {
		if (hosts[i].hostType > 0) != (hosts[j].hostType > 0) {
			return hosts[i].hostType == 0
		}
		if hosts[i].level != hosts[j].level {
			return hosts[i].level > hosts[j].level
		}
		return hosts[i].gid < hosts[j].gid
	})
	return hosts
}

// ===== Activity helpers =====

// flattenRestaurantActivities walks an activity tree depth-first.
func flattenRestaurantActivities(groups []*pb.ActivityNode) []*pb.ActivityNode {
	out := []*pb.ActivityNode{}
	var walk func(node *pb.ActivityNode)
	walk = func(node *pb.ActivityNode) {
		if node == nil {
			return
		}
		out = append(out, node)
		for _, child := range node.GetChildren() {
			walk(child)
		}
	}
	for _, group := range groups {
		walk(group)
	}
	return out
}

// findRestaurantOpeningActivity finds the 开业大吉 activity node (with task/tier body).
func findRestaurantOpeningActivity(groups []*pb.ActivityNode, nowSec int64) *pb.ActivityNode {
	var fallback *pb.ActivityNode
	for _, node := range flattenRestaurantActivities(groups) {
		if node == nil || node.GetActivity() == nil || node.GetTask() == nil {
			continue
		}
		body := node.GetTask()
		if len(body.GetTasks()) == 0 && len(body.GetTiers()) == 0 {
			continue
		}
		if fallback == nil {
			fallback = node
		}
		if activityNodeActive(node.GetActivity(), nowSec) {
			return node
		}
	}
	return fallback
}

// findRestaurantBattlePassActivity finds the 爆单计划 growth-fund activity node.
func findRestaurantBattlePassActivity(groups []*pb.ActivityNode, nowSec int64) *pb.ActivityNode {
	var fallback *pb.ActivityNode
	for _, node := range flattenRestaurantActivities(groups) {
		if node == nil || node.GetActivity() == nil || node.GetGrowthFund() == nil {
			continue
		}
		fund := node.GetGrowthFund()
		if fund.GetScore() <= 0 && fund.GetLevel() <= 0 && len(fund.GetTiers()) == 0 && len(fund.GetGroups()) == 0 {
			continue
		}
		if fallback == nil {
			fallback = node
		}
		if activityNodeActive(node.GetActivity(), nowSec) {
			return node
		}
	}
	return fallback
}

// restaurantBattlePassClaimable returns claimable tier ids mapped to the number of claimable
// tracks (free/paid) for each tier.
func restaurantBattlePassClaimable(fund *pb.ActivityBodyGrowthFund) map[int32]int {
	claims := map[int32]int{}
	if fund == nil {
		return claims
	}
	fundUnlocked := fund.GetUnlocked()
	hasGroupTiers := false
	for _, group := range fund.GetGroups() {
		if group == nil {
			continue
		}
		freeTrack := group.GetGroupId() == 1 || group.GetGroupId() == 0
		groupLocked := !freeTrack && (!group.GetUnlocked() || !fundUnlocked)
		for _, tier := range group.GetTiers() {
			if tier == nil || tier.GetTierId() <= 0 {
				continue
			}
			hasGroupTiers = true
			rewards := tier.GetReward()
			if len(rewards) == 0 && freeTrack {
				rewards = tier.GetFreeReward()
			}
			reached := tier.GetReached() || tier.GetState() == 2
			claimed := tier.GetPaidClaimed()
			if freeTrack {
				claimed = claimed || tier.GetFreeClaimed()
			}
			if !groupLocked && reached && len(rewards) > 0 && !claimed {
				claims[tier.GetTierId()]++
			}
		}
	}
	if hasGroupTiers {
		return claims
	}
	for _, tier := range fund.GetTiers() {
		if tier == nil || tier.GetTierId() <= 0 {
			continue
		}
		freeTrack := tier.GetGroupId() == 1 || tier.GetGroupId() == 0
		reached := tier.GetReached() || tier.GetState() == 2
		locked := !freeTrack && !fundUnlocked
		if locked {
			continue
		}
		if reached {
			if len(tier.GetFreeReward()) > 0 && !tier.GetFreeClaimed() {
				claims[tier.GetTierId()]++
			}
			if len(tier.GetReward()) > 0 && !tier.GetPaidClaimed() {
				claims[tier.GetTierId()]++
			}
			if len(tier.GetFreeReward()) == 0 && len(tier.GetReward()) == 0 && tier.GetClaimable() {
				claims[tier.GetTierId()]++
			}
		} else if tier.GetClaimable() {
			claims[tier.GetTierId()]++
		}
	}
	return claims
}

// restaurantGrowthFundClaimCount extracts how many tiers/awards an OperateReply confirmed.
func restaurantGrowthFundClaimCount(reply *pb.OperateReply) (int, []*pb.Item) {
	if reply == nil {
		return 0, nil
	}
	gf := reply.GetGrowthFundClaim()
	if gf == nil {
		return 0, nil
	}
	count := len(gf.GetClaimedTierIds())
	if len(gf.GetClaimedTiers()) > count {
		count = len(gf.GetClaimedTiers())
	}
	rewards := gf.GetAwards()
	if count == 0 && len(rewards) > 0 {
		count = 1
	}
	return count, rewards
}

// runRestaurantActivityStep claims claimable 开业大吉 and 爆单计划 rewards in scene 3.
func (a *Automation) runRestaurantActivityStep() []string {
	if !a.opts.DoRestaurantActivity || a.client == nil {
		return nil
	}
	now := time.Now()
	if now.Before(a.restaurantActivityBackoff) {
		return nil
	}
	if !a.lastRestaurantActivity.IsZero() && now.Sub(a.lastRestaurantActivity) < restaurantActivityCheckInterval {
		return nil
	}
	a.lastRestaurantActivity = now

	list, err := ListRestaurantActivities(a.client)
	if err != nil {
		a.logger.Debugf("餐厅活动：读取活动列表失败：%v", err)
		a.restaurantActivityBackoff = now.Add(restaurantActivityBackoff)
		return nil
	}
	groups := list.GetGroups()
	nowSec := a.client.ServerNowSec()
	actions := []string{}
	rewardItems := []*pb.Item{}

	if node := findRestaurantOpeningActivity(groups, nowSec); node != nil && node.GetActivity() != nil {
		aid := node.GetActivity().GetId()
		body := node.GetTask()
		claimed := 0
		for _, task := range body.GetTasks() {
			if task == nil || task.GetTaskId() <= 0 || task.GetStatus() != 2 {
				continue
			}
			reply, oerr := OperateRestaurantActivity(a.client, &pb.OperateRequest{
				Id:        aid,
				Cmd:       restaurantOpeningClaimTaskCmd,
				TaskClaim: &pb.TaskClaimReq{TaskId: task.GetTaskId()},
			})
			if oerr != nil {
				a.logger.Warnf("餐厅活动：领取开业大吉任务 #%d 失败：%v", task.GetTaskId(), oerr)
				continue
			}
			claimed++
			if awards := reply.GetTaskClaim().GetAwards(); len(awards) > 0 {
				rewardItems = append(rewardItems, awards...)
			} else if rewards := reply.GetRewards(); len(rewards) > 0 {
				rewardItems = append(rewardItems, rewards...)
			}
			time.Sleep(restaurantStepDelay)
		}
		for _, tier := range body.GetTiers() {
			if tier == nil || tier.GetTierId() <= 0 || tier.GetStatus() != 2 {
				continue
			}
			reply, oerr := OperateRestaurantActivity(a.client, &pb.OperateRequest{
				Id:            aid,
				Cmd:           restaurantOpeningClaimTierCmd,
				TaskTierClaim: &pb.TaskTierClaimReq{TierId: tier.GetTierId()},
			})
			if oerr != nil {
				a.logger.Warnf("餐厅活动：领取开业大吉阶段 #%d 失败：%v", tier.GetTierId(), oerr)
				continue
			}
			claimed++
			if awards := reply.GetTaskTierClaim().GetAwards(); len(awards) > 0 {
				rewardItems = append(rewardItems, awards...)
			} else if rewards := reply.GetRewards(); len(rewards) > 0 {
				rewardItems = append(rewardItems, rewards...)
			}
			time.Sleep(restaurantStepDelay)
		}
		if claimed > 0 {
			actions = append(actions, fmt.Sprintf("开业大吉奖励%d", claimed))
		}
	}

	if node := findRestaurantBattlePassActivity(groups, nowSec); node != nil && node.GetActivity() != nil {
		claims := restaurantBattlePassClaimable(node.GetGrowthFund())
		if len(claims) > 0 {
			aid := node.GetActivity().GetId()
			claimed := 0
			reply, oerr := OperateRestaurantActivity(a.client, &pb.OperateRequest{
				Id:  aid,
				Cmd: restaurantGrowthFundClaimCmd,
			})
			if oerr != nil {
				a.logger.Debugf("餐厅活动：一键领取爆单计划失败：%v", oerr)
			} else {
				n, rewards := restaurantGrowthFundClaimCount(reply)
				claimed += n
				rewardItems = append(rewardItems, rewards...)
			}
			if claimed == 0 {
				// The group claim reply may omit award details; re-read before trying per-tier
				// claims so stale claimable flags are not retried in a loop.
				freshClaims := map[int32]int{}
				if freshList, ferr := ListRestaurantActivities(a.client); ferr == nil {
					if fresh := findRestaurantBattlePassActivity(freshList.GetGroups(), nowSec); fresh != nil &&
						fresh.GetActivity() != nil && fresh.GetActivity().GetId() == aid {
						freshClaims = restaurantBattlePassClaimable(fresh.GetGrowthFund())
					}
				}
				tierIDs := make([]int32, 0, len(freshClaims))
				for id := range freshClaims {
					tierIDs = append(tierIDs, id)
				}
				sort.Slice(tierIDs, func(i, j int) bool { return tierIDs[i] < tierIDs[j] })
				for _, tierID := range tierIDs {
					times := freshClaims[tierID]
					if times < 1 {
						times = 1
					}
					if times > 2 {
						times = 2
					}
					for i := 0; i < times && claimed < restaurantActivityMaxClaims; i++ {
						reply, oerr := OperateRestaurantActivity(a.client, &pb.OperateRequest{
							Id:              aid,
							Cmd:             restaurantGrowthFundClaimCmd,
							GrowthFundClaim: &pb.GrowthFundClaimReq{TierId: tierID},
						})
						if oerr != nil {
							a.logger.Debugf("餐厅活动：领取爆单计划 %d 档失败：%v", tierID, oerr)
							continue
						}
						n, rewards := restaurantGrowthFundClaimCount(reply)
						if n <= 0 {
							continue
						}
						claimed += n
						rewardItems = append(rewardItems, rewards...)
						time.Sleep(restaurantStepDelay)
					}
				}
			}
			if claimed > 0 {
				actions = append(actions, "爆单计划奖励")
			}
		}
	}

	if len(actions) > 0 {
		if text := a.formatTravelRewards(rewardItems); text != "" {
			a.logger.Infof("餐厅活动：领取 %s → %s", strings.Join(actions, " / "), text)
		} else {
			a.logger.Infof("餐厅活动：领取 %s", strings.Join(actions, " / "))
		}
	} else {
		a.logger.Debugf("餐厅活动：暂无可领取奖励")
	}
	return actions
}

// ===== Decor / takeout item use =====

// runRestaurantDecorStep uses owned decor (6021/6022/6023) and takeout (80041..80043) items in
// the player's restaurant scene with the official use_config_id values.
func (a *Automation) runRestaurantDecorStep() []string {
	if !a.opts.DoRestaurantDecor || a.client == nil {
		return nil
	}
	now := time.Now()
	if now.Before(a.restaurantDecorBackoff) {
		return nil
	}
	if !a.lastRestaurantDecor.IsZero() && now.Sub(a.lastRestaurantDecor) < restaurantDecorCheckInterval {
		return nil
	}
	a.lastRestaurantDecor = now

	bag, err := getSceneBag(a.client, restaurantSceneID)
	if err != nil {
		a.logger.Debugf("餐厅道具：读取餐厅背包失败：%v", err)
		return nil
	}
	byID := map[int64]*pb.Common_Item{}
	for _, item := range append(append([]*pb.Common_Item(nil), bag.GetPhysicalItems()...), bag.GetVirtualItems()...) {
		if item == nil || item.GetId() <= 0 || item.GetCount() <= 0 || item.GetIsLocked() {
			continue
		}
		if _, ok := restaurantDecorUseConfigs[item.GetId()]; ok {
			if _, exists := byID[item.GetId()]; !exists {
				byID[item.GetId()] = item
			}
		}
	}
	if len(byID) == 0 {
		return nil
	}
	selfGID := a.client.State().GID
	actions := []string{}
	usedNames := []string{}
	for _, itemID := range restaurantDecorItemOrder {
		if len(usedNames) >= restaurantDecorMaxPerRound {
			break
		}
		item := byID[itemID]
		if item == nil {
			continue
		}
		cfgID := restaurantDecorUseConfigs[itemID]
		reply, uerr := UseRestaurantSceneItem(a.client, item.GetId(), item.GetUid(), 1, selfGID, cfgID)
		if uerr != nil {
			msg := uerr.Error()
			if strings.Contains(msg, "1000020") || strings.Contains(msg, "1020001") ||
				strings.Contains(msg, "已满") || strings.Contains(msg, "次数") || strings.Contains(msg, "位置") {
				a.logger.Debugf("餐厅道具：暂不可使用「%s」：%v", a.store.ItemName(itemID), uerr)
				a.restaurantDecorBackoff = now.Add(restaurantDecorBackoff)
			} else {
				a.logger.Warnf("餐厅道具：使用「%s」失败：%v", a.store.ItemName(itemID), uerr)
			}
			break
		}
		used := int64(0)
		for _, usedItem := range reply.GetUsedItems() {
			if usedItem != nil && usedItem.GetId() == itemID {
				used += usedItem.GetCount()
			}
		}
		if used <= 0 {
			a.logger.Debugf("餐厅道具：使用「%s」回包未确认消耗", a.store.ItemName(itemID))
			a.restaurantDecorBackoff = now.Add(restaurantDecorBackoff)
			break
		}
		name := a.store.ItemName(itemID)
		if name == "" {
			name = fmt.Sprintf("道具#%d", itemID)
		}
		usedNames = append(usedNames, name)
		actions = append(actions, "使用"+name)
		time.Sleep(restaurantStepDelay)
	}
	if len(usedNames) > 0 {
		a.logger.Infof("餐厅道具：使用 %s", strings.Join(usedNames, "、"))
	}
	return actions
}
