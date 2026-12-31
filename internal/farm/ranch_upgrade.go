package farm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
)

// Ranch facility upgrades and pending-activation flow. All calls happen inside the ranch
// global scene. Costs are restricted to 金券 (item 1007) so the bot never spends premium
// currencies; upgrade conditions come from the official MCFacilityConfig table and the
// account/ranch levels.
const (
	MainCityService = "gamepb.homesteadpb.MainCityService"

	ranchUpgradeFailCooldown = 10 * time.Minute
	ranchShedFacilityID      = 6002001
	ranchLabFacilityID       = 8001001
	ranchVoucherItemID       = 1007
	ranchExpItemID           = 1102
)

type ranchFacilityCfg struct {
	FacilityID        int64  `json:"facility_id"`
	ModuleType        string `json:"module_type"`
	Name              string `json:"name"`
	Level             int64  `json:"level"`
	UpgradeConditions string `json:"upgrade_conditions"`
	UpgradeCost       string `json:"upgrade_cost"`
	UpgradeSecs       int64  `json:"upgrade_secs"`
	NextFacilityID    int64  `json:"next_facility_id"`
}

type ranchLevelRow struct {
	Level int   `json:"level"`
	Exp   int64 `json:"exp"`
}

// GetFacilityDetail reads one homestead facility detail including upgrade cost.
func GetFacilityDetail(c *gateway.Client, instanceID, hostGID int64) (*pb.Homestead_GetFacilityDetailReply, error) {
	reply := &pb.Homestead_GetFacilityDetailReply{}
	req := &pb.Homestead_GetFacilityDetailRequest{InstanceId: instanceID, HostGid: hostGID}
	if err := call(c, HomesteadService, "GetFacilityDetail", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// ActivateFacility activates a READY (state 3) shed or lab facility for free.
func ActivateFacility(c *gateway.Client, instanceID int64) (*pb.Homestead_ActivateFacilityReply, error) {
	reply := &pb.Homestead_ActivateFacilityReply{}
	req := &pb.Homestead_ActivateFacilityRequest{InstanceId: instanceID}
	if err := call(c, HomesteadService, "ActivateFacility", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// UpgradeBuilding starts the next level construction/upgrade for a facility.
func UpgradeBuilding(c *gateway.Client, instID int64) (*pb.Homestead_UpgradeBuildingReply, error) {
	reply := &pb.Homestead_UpgradeBuildingReply{}
	req := &pb.Homestead_UpgradeBuildingRequest{InstId: instID}
	if err := call(c, HomesteadService, "UpgradeBuilding", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// CompleteBuildingUpgrade finishes a due facility upgrade.
func CompleteBuildingUpgrade(c *gateway.Client, instID int64) (*pb.Homestead_CompleteBuildingUpgradeReply, error) {
	reply := &pb.Homestead_CompleteBuildingUpgradeReply{}
	req := &pb.Homestead_CompleteBuildingUpgradeRequest{InstId: instID}
	if err := call(c, HomesteadService, "CompleteBuildingUpgrade", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// GetMainCityInfo reads the main city level and upgrade price.
func GetMainCityInfo(c *gateway.Client) (*pb.Homestead_GetMainCityInfoReply, error) {
	reply := &pb.Homestead_GetMainCityInfoReply{}
	if err := call(c, MainCityService, "GetMainCityInfo", &pb.Homestead_GetMainCityInfoRequest{}, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// ranchUpgradeCatalogForTick loads MCFacilityConfig.json and BigFarmLevel.json with mtime caching.
func (a *Automation) ranchUpgradeCatalogForTick() (map[int64]ranchFacilityCfg, []ranchLevelRow) {
	dir := filepath.Join(a.store.Dir(), "ranch")
	facilityPath := filepath.Join(dir, "MCFacilityConfig.json")
	levelPath := filepath.Join(dir, "BigFarmLevel.json")
	if info, err := os.Stat(facilityPath); err == nil {
		if a.ranchFacilityCfg == nil || info.ModTime().After(a.ranchFacilityCfgTime) {
			if raw, rerr := os.ReadFile(facilityPath); rerr == nil {
				var rows []ranchFacilityCfg
				if json.Unmarshal(raw, &rows) == nil && len(rows) > 0 {
					cfg := make(map[int64]ranchFacilityCfg, len(rows))
					for _, row := range rows {
						if row.FacilityID > 0 {
							cfg[row.FacilityID] = row
						}
					}
					a.ranchFacilityCfg = cfg
					a.ranchFacilityCfgTime = info.ModTime()
				}
			}
		}
	}
	if info, err := os.Stat(levelPath); err == nil {
		if len(a.ranchLevelTable) == 0 || info.ModTime().After(a.ranchLevelTableTime) {
			if raw, rerr := os.ReadFile(levelPath); rerr == nil {
				var rows []ranchLevelRow
				if json.Unmarshal(raw, &rows) == nil && len(rows) > 0 {
					a.ranchLevelTable = rows
					a.ranchLevelTableTime = info.ModTime()
				}
			}
		}
	}
	return a.ranchFacilityCfg, a.ranchLevelTable
}

// ranchLevelForExp returns the ranch level reached at the given cumulative exp.
func ranchLevelForExp(table []ranchLevelRow, exp int64) int {
	level := 0
	for _, row := range table {
		if row.Exp <= exp && row.Level > level {
			level = row.Level
		}
	}
	if level <= 0 {
		return 1
	}
	return level
}

// ranchCostAmount parses "id:count;..." upgrade costs. It only accepts 金券 (1007) costs and
// reports ok=false when any other currency/item is required.
func parseRanchVoucherCost(raw string) (int64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	total := int64(0)
	for _, part := range strings.Split(raw, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		pair := strings.SplitN(part, ":", 2)
		if len(pair) != 2 {
			return 0, false
		}
		id, err1 := strconv.ParseInt(strings.TrimSpace(pair[0]), 10, 64)
		count, err2 := strconv.ParseInt(strings.TrimSpace(pair[1]), 10, 64)
		if err1 != nil || err2 != nil || id != ranchVoucherItemID || count <= 0 {
			return 0, false
		}
		total += count
	}
	return total, total > 0
}

// voucherCostFromItems validates an item list as 金券-only costs and returns the total.
func voucherCostFromItems(items []*pb.Common_Item) (int64, bool) {
	if len(items) == 0 {
		return 0, false
	}
	total := int64(0)
	for _, item := range items {
		if item == nil || item.GetId() != ranchVoucherItemID || item.GetCount() <= 0 {
			return 0, false
		}
		total += item.GetCount()
	}
	return total, total > 0
}

// ranchUpgradeConditionMet parses LEVEL:n / RANCH_LEVEL:n upgrade conditions.
func ranchUpgradeConditionMet(raw string, farmLevel, ranchLevel int) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	pair := strings.SplitN(raw, ":", 2)
	if len(pair) != 2 {
		return false
	}
	need, err := strconv.Atoi(strings.TrimSpace(pair[1]))
	if err != nil || need <= 0 {
		return false
	}
	switch strings.TrimSpace(pair[0]) {
	case "LEVEL":
		return farmLevel >= need
	case "RANCH_LEVEL":
		return ranchLevel >= need
	}
	return false
}

// upgradeEndTimeMs normalizes seconds/milliseconds upgrade end timestamps to milliseconds.
func upgradeEndTimeMs(value int64) int64 {
	if value <= 0 {
		return 0
	}
	if value < 100_000_000_000 {
		return value * 1000
	}
	return value
}

// ranchUpgradeCooling reports whether facility upgrade actions are cooling down.
func (a *Automation) ranchUpgradeCooling(instID int64, now time.Time) bool {
	if a.ranchUpgradeFailUntil == nil {
		return false
	}
	until, ok := a.ranchUpgradeFailUntil[instID]
	return ok && now.Before(until)
}

// markRanchUpgradeFailed records a per-facility failure cooldown.
func (a *Automation) markRanchUpgradeFailed(instID int64, now time.Time) {
	if a.ranchUpgradeFailUntil == nil {
		a.ranchUpgradeFailUntil = map[int64]time.Time{}
	}
	a.ranchUpgradeFailUntil[instID] = now.Add(ranchUpgradeFailCooldown)
}

// maintainRanchUpgrades activates pending sheds/labs, completes due upgrades, and starts
// affordable upgrades using 金券 only. It must run inside the ranch scene.
func (a *Automation) maintainRanchUpgrades(facilities []*pb.Homestead_FacilityInfo, bag *ranchBag) (activated, completed, upgraded int) {
	if !a.opts.DoRanchUpgrade || a.client == nil {
		return 0, 0, 0
	}
	cfg, levelTable := a.ranchUpgradeCatalogForTick()
	if len(cfg) == 0 {
		a.logger.Debugf("牧场升级：缺少 MCFacilityConfig.json，跳过")
		return 0, 0, 0
	}
	vouchers := int64(0)
	exp := int64(0)
	if bag != nil {
		vouchers = bag.counts[ranchVoucherItemID]
		exp = bag.counts[ranchExpItemID]
	}
	ranchLevel := ranchLevelForExp(levelTable, exp)
	farmLevel := int(a.client.State().Level)
	now := time.Now()
	nowMs := a.client.ServerNowSec() * 1000

	// 1. Activate READY sheds/labs first; they are prerequisites for production.
	for _, f := range facilities {
		if f == nil || f.GetInstanceId() <= 0 || f.GetState() != 3 {
			continue
		}
		row, ok := cfg[int64(f.GetFacilityId())]
		if !ok {
			continue
		}
		isShed := row.ModuleType == "MODULE_TYPE_RANCH_SHED" && int64(f.GetFacilityId()) == ranchShedFacilityID && ranchLevel >= 21
		isLab := row.ModuleType == "MODULE_TYPE_RANCH_LAB" && int64(f.GetFacilityId()) == ranchLabFacilityID
		if !isShed && !isLab {
			continue
		}
		if a.ranchUpgradeCooling(f.GetInstanceId(), now) {
			continue
		}
		if _, err := ActivateFacility(a.client, f.GetInstanceId()); err != nil {
			a.markRanchUpgradeFailed(f.GetInstanceId(), now)
			a.logger.Warnf("牧场升级：激活设施「%s」失败：%v", row.Name, err)
			continue
		}
		activated++
		a.logger.Infof("牧场升级：激活设施「%s」", row.Name)
		sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
	}

	// 2. Complete due upgrades, otherwise start affordable ones.
	for _, f := range facilities {
		if f == nil || f.GetInstanceId() <= 0 {
			continue
		}
		if f.GetState() != 1 {
			continue
		}
		row, ok := cfg[int64(f.GetFacilityId())]
		if !ok {
			continue
		}
		if row.ModuleType == "MODULE_TYPE_MAIN_CITY" {
			continue // handled by MainCityService below
		}
		if a.ranchUpgradeCooling(f.GetInstanceId(), now) {
			continue
		}
		if f.GetUpgradeState() != 0 {
			endMs := upgradeEndTimeMs(f.GetUpgradeEndTime())
			if f.GetUpgradeState() == 2 || (endMs > 0 && endMs <= nowMs) {
				if _, err := CompleteBuildingUpgrade(a.client, f.GetInstanceId()); err != nil {
					a.markRanchUpgradeFailed(f.GetInstanceId(), now)
					a.logger.Warnf("牧场升级：完成设施「%s」升级失败：%v", row.Name, err)
					continue
				}
				completed++
				a.logger.Infof("牧场升级：完成「%s」升级", row.Name)
				sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
			}
			continue
		}
		next, hasNext := cfg[row.NextFacilityID]
		if !hasNext {
			continue
		}
		if !ranchUpgradeConditionMet(next.UpgradeConditions, farmLevel, ranchLevel) {
			continue
		}
		cost, okCost := parseRanchVoucherCost(next.UpgradeCost)
		if !okCost || vouchers < cost {
			continue
		}
		detail, derr := GetFacilityDetail(a.client, f.GetInstanceId(), a.client.State().GID)
		if derr != nil {
			a.logger.Debugf("牧场升级：读取设施「%s」详情失败：%v", row.Name, derr)
			continue
		}
		detailCost, okDetail := voucherCostFromItems(detail.GetInfo().GetUpgradeCost())
		if !okDetail || detailCost != cost || detail.GetInfo().GetFacilityId() != f.GetFacilityId() || detail.GetInfo().GetLevel() != f.GetLevel() {
			continue
		}
		if _, err := UpgradeBuilding(a.client, f.GetInstanceId()); err != nil {
			a.markRanchUpgradeFailed(f.GetInstanceId(), now)
			a.logger.Warnf("牧场升级：升级设施「%s」失败：%v", row.Name, err)
			continue
		}
		upgraded++
		vouchers -= cost
		a.logger.Infof("牧场升级：「%s」开始升级至 Lv.%d（%d 金券）", row.Name, next.Level, cost)
		sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
	}

	// 3. Main city upgrade through MainCityService.
	mainCity, err := GetMainCityInfo(a.client)
	if err != nil {
		a.logger.Debugf("牧场升级：读取主城信息失败：%v", err)
	} else if city := mainCity.GetMainCity(); city != nil && city.GetHasMainCity() && city.GetInstId() > 0 {
		instID := city.GetInstId()
		if up := city.GetUpgrade(); up != nil && up.GetState() != 0 {
			endMs := upgradeEndTimeMs(up.GetEndTime())
			if (up.GetState() == 2 || (endMs > 0 && endMs <= nowMs)) && (a.ranchMainCityFailUntil.IsZero() || !now.Before(a.ranchMainCityFailUntil)) {
				if _, cerr := CompleteBuildingUpgrade(a.client, instID); cerr != nil {
					a.ranchMainCityFailUntil = now.Add(ranchUpgradeFailCooldown)
					a.logger.Warnf("牧场升级：完成主城升级失败：%v", cerr)
				} else {
					completed++
					a.logger.Infof("牧场升级：完成主城升级")
				}
			}
		} else if city.GetNextLevel() > 0 && (a.ranchMainCityFailUntil.IsZero() || !now.Before(a.ranchMainCityFailUntil)) {
			cost, okCost := voucherCostFromItems(city.GetUpgradeCost())
			if okCost && vouchers >= cost {
				if _, uerr := UpgradeBuilding(a.client, instID); uerr != nil {
					a.ranchMainCityFailUntil = now.Add(ranchUpgradeFailCooldown)
					a.logger.Warnf("牧场升级：升级主城失败：%v", uerr)
				} else {
					upgraded++
					vouchers -= cost
					a.logger.Infof("牧场升级：主城开始升级至 Lv.%d（%d 金券）", city.GetNextLevel(), cost)
				}
			}
		}
	}
	if activated == 0 && completed == 0 && upgraded == 0 {
		a.logger.Debugf("牧场升级：暂无可执行的设施升级")
	}
	return activated, completed, upgraded
}
