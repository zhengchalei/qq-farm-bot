package farm

import (
	"fmt"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
)

// ProbeMallRaw dumps the wire layout of a mall list reply so fields ignored by the current
// proto definition are still visible during diagnostics.
func ProbeMallRaw(c *gateway.Client, slot int32, manual bool, sceneID int32) []string {
	reqBody, err := proto.Marshal(&pb.GetMallListBySlotTypeRequest{
		SlotType: slot, IsManualOpen: manual, GlobalSceneId: sceneID,
	})
	if err != nil {
		return []string{fmt.Sprintf("marshal err: %v", err)}
	}
	replyBody, meta, err := c.Request(MallService, "GetMallListBySlotType", reqBody)
	if err != nil {
		return []string{fmt.Sprintf("raw slot=%d manual=%v scene=%d ERR %v", slot, manual, sceneID, err)}
	}
	lines := []string{
		fmt.Sprintf("raw slot=%d manual=%v scene=%d req_hex=%x resp_len=%d meta=%v",
			slot, manual, sceneID, reqBody, len(replyBody), meta),
	}
	b := replyBody
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			lines = append(lines, fmt.Sprintf("  tag consume err at %x", b))
			break
		}
		b = b[n:]
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			lines = append(lines, fmt.Sprintf("  field %d type %d consume err", num, typ))
			break
		}
		val := b[:m]
		b = b[m:]
		if typ == protowire.BytesType {
			payload, _ := protowire.ConsumeBytes(val)
			if num == 1 {
				var g pb.MallGoods
				if uerr := proto.Unmarshal(payload, &g); uerr != nil {
					lines = append(lines, fmt.Sprintf("  field %d entry len=%d unmarshal err %v hex=%x",
						num, len(payload), uerr, truncateHex(payload, 120)))
				} else {
					rewards := make([]string, 0, len(g.GetRewardItems()))
					for _, it := range g.GetRewardItems() {
						rewards = append(rewards, fmt.Sprintf("%d×%d", it.GetId(), it.GetCount()))
					}
					priceID, priceCount := int64(0), int64(0)
					if p := g.GetPrice(); p != nil {
						priceID, priceCount = p.GetId(), p.GetCount()
					}
					lines = append(lines, fmt.Sprintf("  field %d MallGoods id=%d name=%q rewards=%v price=%d/%d free=%v avail=%v ad=%v limit=%v",
						num, g.GetGoodsId(), g.GetName(), rewards, priceID, priceCount, g.GetIsFree(),
						g.GetIsAvailable(), g.GetAdOnly(), g.GetPurchaseLimit()))
				}
			} else {
				lines = append(lines, fmt.Sprintf("  field %d bytes len=%d hex=%x", num, len(payload), truncateHex(payload, 160)))
			}
		} else {
			lines = append(lines, fmt.Sprintf("  field %d type %d raw=%x", num, typ, val))
		}
	}
	return lines
}

// truncateHex caps a hex dump for log readability.
func truncateHex(b []byte, max int) string {
	s := fmt.Sprintf("%x", b)
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

// probeProtoJSON renders a protobuf message as compact JSON for diagnostics.
func probeProtoJSON(m proto.Message) string {
	b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
	if err != nil {
		return fmt.Sprintf("json err: %v", err)
	}
	return string(b)
}

// ProbeActivities dumps active activity metadata and raw QingMei query replies so purchase
// offers or extra daily grants hidden in activity payloads can be inspected.
func ProbeActivities(c *gateway.Client) []string {
	lines := []string{}
	list, err := ListActivities(c)
	if err != nil {
		return []string{fmt.Sprintf("activity List ERR %v", err)}
	}
	var walk func(nodes []*pb.ActivityNode, depth int)
	walk = func(nodes []*pb.ActivityNode, depth int) {
		indent := strings.Repeat("  ", depth)
		for _, n := range nodes {
			if n == nil {
				continue
			}
			info := n.GetActivity()
			if info != nil {
				lines = append(lines, fmt.Sprintf("%snode id=%d parent=%d type=%d title=%q status=%d enabled=%v visible=%v start=%d end=%d payload=%q",
					indent, info.GetId(), info.GetParentId(), info.GetType(), info.GetTitle(), info.GetStatus(),
					info.GetEnabled(), info.GetVisible(), info.GetStartTime(), info.GetEndTime(), truncateProbe(info.GetPayload(), 300)))
				if info.GetExchangeShop() != nil || info.GetRandomShop() != nil {
					lines = append(lines, fmt.Sprintf("%s  shop info: %s", indent, truncateProbe(probeProtoJSON(info), 1500)))
				}
			}
			walk(n.GetChildren(), depth+1)
		}
	}
	walk(list.GetGroups(), 0)
	for _, w := range list.GetActivityWindows() {
		if w != nil {
			lines = append(lines, fmt.Sprintf("window %s", truncateProbe(probeProtoJSON(w), 400)))
		}
	}
	root := findQingmeiRootNode(list.GetGroups())
	if root == nil || root.GetActivity() == nil {
		lines = append(lines, "no qingmei root in List")
		return lines
	}
	rootID := root.GetActivity().GetId()
	lines = append(lines, fmt.Sprintf("qingmei root=%d", rootID))
	if fresh, gerr := GetActivityGroup(c, rootID, ""); gerr != nil {
		lines = append(lines, fmt.Sprintf("GetGroup(%d) ERR %v", rootID, gerr))
	} else {
		var nodes []*pb.ActivityNode
		nodes = append(nodes, fresh.GetChildren()...)
		for _, n := range nodes {
			if n == nil || n.GetActivity() == nil {
				continue
			}
			lines = append(lines, fmt.Sprintf("child id=%d type=%d title=%q payload=%q", n.GetActivity().GetId(), n.GetActivity().GetType(), n.GetActivity().GetTitle(), truncateProbe(n.GetActivity().GetPayload(), 400)))
		}
	}
	for _, nodeID := range []int64{rootID, rootID + 1, rootID + 2} {
		reply, oerr := OperateActivity(c, &pb.OperateRequest{Id: nodeID, Cmd: activityQueryCmd})
		if oerr != nil {
			lines = append(lines, fmt.Sprintf("Operate id=%d cmd=%d ERR %v", nodeID, activityQueryCmd, oerr))
			continue
		}
		lines = append(lines, fmt.Sprintf("Operate id=%d cmd=%d reply=%s", nodeID, activityQueryCmd, probeProtoJSON(reply)))
		time.Sleep(mallStepDelay)
	}
	return lines
}

// ProbeMallScene queries mall slots under one explicit global scene id.
func ProbeMallScene(c *gateway.Client, slots []int32, sceneID int32) []string {
	lines := make([]string, 0, len(slots)*2)
	for _, slot := range slots {
		for _, manual := range []bool{false, true} {
			goods, err := GetMallGoods(c, slot, manual, sceneID)
			if err != nil {
				lines = append(lines, fmt.Sprintf("slot=%d scene=%d manual=%v ERR %v", slot, sceneID, manual, err))
				time.Sleep(mallStepDelay)
				continue
			}
			parts := make([]string, 0, len(goods))
			for _, g := range goods {
				if g == nil {
					continue
				}
				rewards := make([]string, 0, len(g.GetRewardItems()))
				matched := false
				for _, item := range g.GetRewardItems() {
					if item == nil {
						continue
					}
					rewards = append(rewards, fmt.Sprintf("%d×%d", item.GetId(), item.GetCount()))
					if item.GetId() == QingmeiSeedID {
						matched = true
					}
				}
				priceID, priceCount := int64(0), int64(0)
				if p := g.GetPrice(); p != nil {
					priceID, priceCount = p.GetId(), p.GetCount()
				}
				lim := ""
				if l := g.GetPurchaseLimit(); l != nil {
					lim = fmt.Sprintf("限%d/%d", l.GetBoughtCount(), l.GetLimitCount())
				}
				mark := ""
				if matched {
					mark = " ***MATCH***"
				}
				parts = append(parts, fmt.Sprintf("%s#%d{%v 价%d/%d 免%v 可%v 广%v 拥%v %s}%s",
					g.GetName(), g.GetGoodsId(), rewards, priceID, priceCount, g.GetIsFree(),
					g.GetIsAvailable(), g.GetAdOnly(), g.GetIsOwned(), lim, mark))
			}
			lines = append(lines, fmt.Sprintf("slot=%d scene=%d manual=%v n=%d: %s",
				slot, sceneID, manual, len(goods), strings.Join(parts, " ")))
			time.Sleep(mallStepDelay)
		}
	}
	return lines
}

// truncateProbe caps a diagnostic string to keep log lines manageable.
func truncateProbe(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + fmt.Sprintf("...(len=%d)", len(s))
}
