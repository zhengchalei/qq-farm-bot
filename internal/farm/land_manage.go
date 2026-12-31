package farm

import (
	"fmt"
	"time"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
)

// Farm land unlock and upgrade automation. The server marks eligible lands with
// could_unlock / could_upgrade after checking levels, prerequisites and item costs, so the
// bot follows those flags, calls the corresponding RPC and refreshes the land list.
const (
	landActionFailCooldown = 10 * time.Minute
)

// UnlockLand unlocks one land (doShared=false, matching the manual reference flow).
func UnlockLand(c *gateway.Client, landID int64, doShared bool) (*pb.UnlockLandReply, error) {
	reply := &pb.UnlockLandReply{}
	req := &pb.UnlockLandRequest{LandId: landID, DoShared: doShared}
	if err := call(c, PlantService, "UnlockLand", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// UpgradeLand upgrades one land to the next level.
func UpgradeLand(c *gateway.Client, landID int64) (*pb.UpgradeLandReply, error) {
	reply := &pb.UpgradeLandReply{}
	req := &pb.UpgradeLandRequest{LandId: landID}
	if err := call(c, PlantService, "UpgradeLand", req, reply); err != nil {
		return nil, err
	}
	return reply, nil
}

// landActionCooling reports whether a failed land action is still in cooldown.
func (a *Automation) landActionCooling(key string, now time.Time) bool {
	if a.landActionFailUntil == nil {
		return false
	}
	until, ok := a.landActionFailUntil[key]
	return ok && now.Before(until)
}

// markLandActionFailed records a failure cooldown for one land action.
func (a *Automation) markLandActionFailed(key string, now time.Time) {
	if a.landActionFailUntil == nil {
		a.landActionFailUntil = map[string]time.Time{}
	}
	a.landActionFailUntil[key] = now.Add(landActionFailCooldown)
}

// maybeMaintainLands unlocks and upgrades all eligible lands. It returns true when at least
// one RPC succeeded so the caller can refresh the land list before analysis.
func (a *Automation) maybeMaintainLands(lands []*pb.LandInfo, actions *[]string) bool {
	if a.client == nil || (!a.opts.DoLandUnlock && !a.opts.DoLandUpgrade) {
		return false
	}
	now := time.Now()
	changed := false
	unlocked, upgraded := 0, 0
	for _, land := range lands {
		if land == nil || land.GetId() <= 0 {
			continue
		}
		id := land.GetId()
		if !land.GetUnlocked() {
			if !a.opts.DoLandUnlock || !land.GetCouldUnlock() {
				continue
			}
			key := fmt.Sprintf("unlock:%d", id)
			if a.landActionCooling(key, now) {
				continue
			}
			if _, err := UnlockLand(a.client, id, false); err != nil {
				a.markLandActionFailed(key, now)
				a.logger.Warnf("土地解锁：土地#%d 解锁失败：%v", id, err)
				continue
			}
			unlocked++
			changed = true
			a.logger.Infof("土地解锁：土地#%d 解锁成功", id)
			sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
			continue
		}
		if !a.opts.DoLandUpgrade || !land.GetCouldUpgrade() {
			continue
		}
		key := fmt.Sprintf("upgrade:%d", id)
		if a.landActionCooling(key, now) {
			continue
		}
		reply, err := UpgradeLand(a.client, id)
		if err != nil {
			a.markLandActionFailed(key, now)
			a.logger.Warnf("土地升级：土地#%d 升级失败：%v", id, err)
			continue
		}
		newLevel := int64(0)
		if reply.GetLand() != nil {
			newLevel = reply.GetLand().GetLevel()
		}
		upgraded++
		changed = true
		if newLevel > 0 {
			a.logger.Infof("土地升级：土地#%d 升级成功 → 等级%d", id, newLevel)
		} else {
			a.logger.Infof("土地升级：土地#%d 升级成功", id)
		}
		sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
	}
	if actions != nil {
		if unlocked > 0 {
			*actions = append(*actions, fmt.Sprintf("解锁土地%d", unlocked))
		}
		if upgraded > 0 {
			*actions = append(*actions, fmt.Sprintf("升级土地%d", upgraded))
		}
	}
	return changed
}
