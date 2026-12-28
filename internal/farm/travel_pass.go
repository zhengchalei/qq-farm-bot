package farm

import (
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"qqfarm/internal/pb"
)

const (
	// 川蜀纪行（宠物旅行）活动节点与成长基金（战令）领取指令。领取请求只有 activity_id +
	// operate_type，与 OperateRequest 的 id(1) / cmd(2) 线格式一致。
	travelPassActivityID = 2026122501
	travelPassClaimCmd   = 76

	travelPassCheckInterval   = 10 * time.Minute
	travelPassBackoffInterval = 10 * time.Minute
)

// travelPassTier is one growth-fund tier parsed from the activity list unknown field 122.
type travelPassTier struct {
	ID    int32
	State int32 // 1=尚未达成, 2=可领取, 3=已领取
}

// travelPassState is the growth-fund snapshot of the 川蜀纪行 activity.
type travelPassState struct {
	Unlocked bool
	Tiers    []travelPassTier
}

// claimableCount returns how many tiers are currently claimable (state == 2).
func (s travelPassState) claimableCount() int {
	count := 0
	for _, tier := range s.Tiers {
		if tier.State == 2 {
			count++
		}
	}
	return count
}

// maybeClaimTravelPass reads the 川蜀纪行 growth-fund tiers from ActivityService.List and claims
// every claimable free tier in one Operate(cmd=76) call. The current proto does not model
// growth_fund (field 122), so the bytes are read from the preserved unknown fields.
func (a *Automation) maybeClaimTravelPass() {
	if !a.opts.DoTravel || a.client == nil {
		return
	}
	now := time.Now()
	if now.Before(a.travelPassBackoff) {
		return
	}
	if !a.lastTravelPassCheck.IsZero() && now.Sub(a.lastTravelPassCheck) < travelPassCheckInterval {
		return
	}
	a.lastTravelPassCheck = now
	list, err := ListActivities(a.client)
	if err != nil {
		a.travelPassBackoff = now.Add(travelPassBackoffInterval)
		a.logger.Debugf("川蜀纪行：读取活动列表失败，稍后重试：%v", err)
		return
	}
	node, state := findTravelPassState(list.GetGroups())
	if node == nil {
		a.logger.Debugf("川蜀纪行：当前没有进行中的活动")
		return
	}
	claimable := state.claimableCount()
	if state.Unlocked || claimable == 0 {
		a.logger.Debugf("川蜀纪行：暂无可领取的战令奖励")
		return
	}
	reply, err := OperateActivity(a.client, &pb.OperateRequest{Id: travelPassActivityID, Cmd: travelPassClaimCmd})
	if err != nil {
		a.travelPassBackoff = now.Add(travelPassBackoffInterval)
		a.logger.Warnf("川蜀纪行：领取战令奖励失败，%d 分钟后重试：%v", int(travelPassBackoffInterval.Minutes()), err)
		return
	}
	if text := a.formatTravelRewards(reply.GetRewards()); text != "" {
		a.logger.Infof("川蜀纪行：领取战令奖励 %d 档 → %s", claimable, text)
	} else {
		a.logger.Infof("川蜀纪行：领取战令奖励 %d 档", claimable)
	}
	a.travelPassBackoff = time.Time{}
}

// findTravelPassState walks the activity tree for 川蜀纪行 and parses its growth-fund state.
func findTravelPassState(groups []*pb.ActivityNode) (*pb.ActivityNode, travelPassState) {
	var found *pb.ActivityNode
	var state travelPassState
	var walk func(nodes []*pb.ActivityNode) bool
	walk = func(nodes []*pb.ActivityNode) bool {
		for _, node := range nodes {
			if node == nil {
				continue
			}
			if info := node.GetActivity(); info != nil && info.GetId() == travelPassActivityID {
				if raw := unknownBytesField(node.ProtoReflect().GetUnknown(), 122); len(raw) > 0 {
					found = node
					state = parseGrowthFund(raw)
					return true
				}
			}
			if walk(node.GetChildren()) {
				return true
			}
		}
		return false
	}
	walk(groups)
	return found, state
}

// unknownBytesField returns the first length-delimited field with the given number from raw
// protobuf unknown bytes (used for fields missing from the generated Go types).
func unknownBytesField(raw []byte, fieldNum protowire.Number) []byte {
	b := raw
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil
		}
		b = b[n:]
		if num == fieldNum && typ == protowire.BytesType {
			payload, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil
			}
			return append([]byte(nil), payload...)
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return nil
		}
		b = b[m:]
	}
	return nil
}

// parseGrowthFund decodes ActivityBodyGrowthFund (unlocked=1, unlock_cost=2, tiers=3).
func parseGrowthFund(raw []byte) travelPassState {
	var state travelPassState
	b := raw
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return state
		}
		b = b[n:]
		if num == 1 && typ == protowire.VarintType {
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return state
			}
			state.Unlocked = v != 0
			b = b[m:]
			continue
		}
		if num == 3 && typ == protowire.BytesType {
			payload, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return state
			}
			state.Tiers = append(state.Tiers, parseGrowthFundTier(payload))
			b = b[m:]
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return state
		}
		b = b[m:]
	}
	return state
}

// parseGrowthFundTier decodes GrowthFundTierView (tier_id=1, conditions=2, reward=3, state=4).
func parseGrowthFundTier(raw []byte) travelPassTier {
	var tier travelPassTier
	b := raw
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return tier
		}
		b = b[n:]
		if typ == protowire.VarintType {
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return tier
			}
			switch num {
			case 1:
				tier.ID = int32(v)
			case 4:
				tier.State = int32(v)
			}
			b = b[m:]
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return tier
		}
		b = b[m:]
	}
	return tier
}
