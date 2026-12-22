package farm

import (
	"fmt"
	"sort"
	"strings"

	"qqfarm/internal/pb"
)

// Growth phase names indexed by the PlantPhase enum value (0..7).
var phaseNames = []string{"未知", "种子", "发芽", "小叶", "大叶", "开花", "成熟", "枯死"}

// Phase values that drive the action buckets.
const (
	phaseMature int32 = 6
	phaseDead   int32 = 7
)

// LandDetail is the per-land classification shared with snapshots and the web status API.
type LandDetail struct {
	ID           int64   `json:"id"`
	Unlocked     bool    `json:"unlocked"`
	State        string  `json:"state,omitempty"`
	Level        int64   `json:"level,omitempty"`
	PlantID      int64   `json:"plantId,omitempty"`
	Name         string  `json:"name,omitempty"`
	Phase        int32   `json:"phase,omitempty"`
	PhaseName    string  `json:"phaseName,omitempty"`
	Season       int64   `json:"season,omitempty"`
	FruitNum     int64   `json:"fruitNum,omitempty"`
	LeftFruitNum int64   `json:"leftFruitNum,omitempty"`
	GrowSec      int64   `json:"growSec,omitempty"`
	Stealable    bool    `json:"stealable,omitempty"`
	DryNum       int64   `json:"dryNum,omitempty"`
	WeedOwners   []int64 `json:"weedOwners,omitempty"`
	InsectOwners []int64 `json:"insectOwners,omitempty"`
	MatureAt     int64   `json:"matureAt,omitempty"`
	RemainingSec *int64  `json:"remainingSec,omitempty"`
	NeedsWater   bool    `json:"needsWater"`
	NeedsWeed    bool    `json:"needsWeed"`
	NeedsBug     bool    `json:"needsBug"`
}

// HarvestInfo describes one harvestable crop for logs and status snapshots.
type HarvestInfo struct {
	LandID   int64  `json:"landId"`
	PlantID  int64  `json:"plantId"`
	Name     string `json:"name"`
	FruitNum int64  `json:"fruitNum"`
}

// Analysis is the classified view of every land record at one server timestamp.
type Analysis struct {
	NowSec          int64         `json:"nowSec"`
	Total           int           `json:"total"`
	UnlockedCount   int           `json:"unlockedCount"`
	Harvestable     []int64       `json:"harvestable"`
	HarvestableInfo []HarvestInfo `json:"harvestableInfo"`
	NeedWater       []int64       `json:"needWater"`
	NeedWeed        []int64       `json:"needWeed"`
	NeedBug         []int64       `json:"needBug"`
	Dead            []int64       `json:"dead"`
	Empty           []int64       `json:"empty"`
	Growing         []int64       `json:"growing"`
	Locked          []int64       `json:"locked"`
	Details         []LandDetail  `json:"details"`
}

// NextMature describes the growing crop that will mature soonest.
type NextMature struct {
	LandID int64  `json:"landId"`
	Name   string `json:"name"`
	At     int64  `json:"at"`
	InSec  int64  `json:"inSec"`
}

// NormalizeTimeSec converts a server timestamp to seconds; values above 1e12 are milliseconds.
func NormalizeTimeSec(value int64) int64 {
	if value <= 0 {
		return 0
	}
	if value > 1_000_000_000_000 {
		return value / 1000
	}
	return value
}

// CurrentPhase returns the last phase whose begin_time is not in the future, or the first phase
// when every start time is in the future (clock skew or just planted).
func CurrentPhase(phases []*pb.PlantPhaseInfo, nowSec int64) *pb.PlantPhaseInfo {
	if len(phases) == 0 {
		return nil
	}
	for i := len(phases) - 1; i >= 0; i-- {
		begin := NormalizeTimeSec(phases[i].BeginTime)
		if begin > 0 && begin <= nowSec {
			return phases[i]
		}
	}
	return phases[0]
}

// FindMatureAt returns the earliest mature-phase start time in seconds, or 0 when absent.
func FindMatureAt(phases []*pb.PlantPhaseInfo) int64 {
	var earliest int64
	for _, phase := range phases {
		if phase.Phase != phaseMature {
			continue
		}
		begin := NormalizeTimeSec(phase.BeginTime)
		if begin > 0 && (earliest == 0 || begin < earliest) {
			earliest = begin
		}
	}
	return earliest
}

// newAnalysis allocates an Analysis with non-nil slices so JSON renders empty arrays instead of null.
func newAnalysis(nowSec int64) *Analysis {
	return &Analysis{
		NowSec:          nowSec,
		Harvestable:     []int64{},
		HarvestableInfo: []HarvestInfo{},
		NeedWater:       []int64{},
		NeedWeed:        []int64{},
		NeedBug:         []int64{},
		Dead:            []int64{},
		Empty:           []int64{},
		Growing:         []int64{},
		Locked:          []int64{},
		Details:         []LandDetail{},
	}
}

// Analyze classifies every land record against the given server time. A land with an active crop
// lands in exactly one of harvestable/dead/growing; a growing land may also appear in each care
// bucket when its dry, weed, or insect markers are active.
func Analyze(lands []*pb.LandInfo, nowSec int64) *Analysis {
	out := newAnalysis(nowSec)
	for _, land := range lands {
		if land == nil {
			continue
		}
		out.Total++
		id := land.Id
		if !land.Unlocked {
			out.Locked = append(out.Locked, id)
			out.Details = append(out.Details, LandDetail{ID: id, Unlocked: false})
			continue
		}
		out.UnlockedCount++
		plant := land.Plant
		if plant == nil || len(plant.Phases) == 0 {
			out.Empty = append(out.Empty, id)
			out.Details = append(out.Details, LandDetail{ID: id, Unlocked: true, State: "empty", Level: land.Level})
			continue
		}
		current := CurrentPhase(plant.Phases, nowSec)
		phase := current.Phase
		name := plant.Name
		if name == "" {
			name = "未知作物"
		}
		detail := LandDetail{
			ID:           id,
			Unlocked:     true,
			Level:        land.Level,
			PlantID:      plant.Id,
			Name:         name,
			Phase:        phase,
			PhaseName:    phaseName(phase),
			Season:       plant.Season,
			FruitNum:     plant.FruitNum,
			LeftFruitNum: plant.LeftFruitNum,
			GrowSec:      plant.GrowSec,
			Stealable:    plant.Stealable,
			DryNum:       plant.DryNum,
			WeedOwners:   append([]int64(nil), plant.WeedOwners...),
			InsectOwners: append([]int64(nil), plant.InsectOwners...),
			MatureAt:     FindMatureAt(plant.Phases),
		}
		switch phase {
		case phaseDead:
			detail.State = "dead"
			out.Dead = append(out.Dead, id)
			out.Details = append(out.Details, detail)
			continue
		case phaseMature:
			detail.State = "mature"
			out.Harvestable = append(out.Harvestable, id)
			out.HarvestableInfo = append(out.HarvestableInfo, HarvestInfo{
				LandID: id, PlantID: plant.Id, Name: name, FruitNum: plant.FruitNum,
			})
			out.Details = append(out.Details, detail)
			continue
		}

		// A dry counter or elapsed dry_time both mean the crop awaits water.
		dryAt := NormalizeTimeSec(current.DryTime)
		detail.NeedsWater = detail.DryNum > 0 || (dryAt > 0 && dryAt <= nowSec)
		weedsAt := NormalizeTimeSec(current.WeedsTime)
		detail.NeedsWeed = len(detail.WeedOwners) > 0 || (weedsAt > 0 && weedsAt <= nowSec)
		insectAt := NormalizeTimeSec(current.InsectTime)
		detail.NeedsBug = len(detail.InsectOwners) > 0 || (insectAt > 0 && insectAt <= nowSec)
		if detail.NeedsWater {
			out.NeedWater = append(out.NeedWater, id)
		}
		if detail.NeedsWeed {
			out.NeedWeed = append(out.NeedWeed, id)
		}
		if detail.NeedsBug {
			out.NeedBug = append(out.NeedBug, id)
		}
		if detail.MatureAt > 0 {
			remaining := detail.MatureAt - nowSec
			if remaining < 0 {
				remaining = 0
			}
			detail.RemainingSec = &remaining
		}
		detail.State = "growing"
		out.Growing = append(out.Growing, id)
		out.Details = append(out.Details, detail)
	}
	return out
}

// phaseName maps a phase enum value to its Chinese label.
func phaseName(phase int32) string {
	if int(phase) >= 0 && int(phase) < len(phaseNames) {
		return phaseNames[phase]
	}
	return fmt.Sprintf("阶段%d", phase)
}

// Summary renders the compact actionable bucket line used in logs and dashboards.
func (a *Analysis) Summary() string {
	if a == nil {
		return ""
	}
	parts := []string{}
	if len(a.Harvestable) > 0 {
		parts = append(parts, fmt.Sprintf("可收:%d", len(a.Harvestable)))
	}
	if len(a.NeedWeed) > 0 {
		parts = append(parts, fmt.Sprintf("草:%d", len(a.NeedWeed)))
	}
	if len(a.NeedBug) > 0 {
		parts = append(parts, fmt.Sprintf("虫:%d", len(a.NeedBug)))
	}
	if len(a.NeedWater) > 0 {
		parts = append(parts, fmt.Sprintf("水:%d", len(a.NeedWater)))
	}
	if len(a.Dead) > 0 {
		parts = append(parts, fmt.Sprintf("枯:%d", len(a.Dead)))
	}
	if len(a.Empty) > 0 {
		parts = append(parts, fmt.Sprintf("空:%d", len(a.Empty)))
	}
	parts = append(parts, fmt.Sprintf("生长:%d", len(a.Growing)))
	return strings.Join(parts, " ")
}

// NextMature returns the growing crop with the earliest mature timestamp, or nil when none exists.
func (a *Analysis) NextMature(nowSec int64) *NextMature {
	if a == nil {
		return nil
	}
	var next *NextMature
	for _, d := range a.Details {
		if d.State != "growing" || d.MatureAt <= 0 {
			continue
		}
		if next == nil || d.MatureAt < next.At {
			inSec := d.MatureAt - nowSec
			if inSec < 0 {
				inSec = 0
			}
			next = &NextMature{LandID: d.ID, Name: d.Name, At: d.MatureAt, InSec: inSec}
		}
	}
	return next
}

// FormatLines renders one human-readable line per unlocked land for CLI output.
func (a *Analysis) FormatLines() []string {
	if a == nil {
		return nil
	}
	lines := make([]string, 0, len(a.Details))
	for _, d := range a.Details {
		if !d.Unlocked {
			continue
		}
		switch d.State {
		case "empty":
			lines = append(lines, fmt.Sprintf("#%2d 空地", d.ID))
		case "dead":
			lines = append(lines, fmt.Sprintf("#%2d 枯死  %s", d.ID, d.Name))
		case "mature":
			lines = append(lines, fmt.Sprintf("#%2d 成熟可收  %s  果实x%d", d.ID, d.Name, d.FruitNum))
		default:
			needs := []string{}
			if d.NeedsWater {
				needs = append(needs, "缺水")
			}
			if d.NeedsWeed {
				needs = append(needs, "有草")
			}
			if d.NeedsBug {
				needs = append(needs, "有虫")
			}
			eta := ""
			if d.RemainingSec != nil {
				eta = "  约" + FormatDuration(*d.RemainingSec) + "后成熟"
			}
			needText := ""
			if len(needs) > 0 {
				needText = "  需处理:" + strings.Join(needs, "/")
			}
			lines = append(lines, fmt.Sprintf("#%2d %s  %s%s%s", d.ID, d.PhaseName, d.Name, eta, needText))
		}
	}
	if len(a.Locked) > 0 {
		lines = append(lines, fmt.Sprintf("（另有 %d 块未解锁土地：%v）", len(a.Locked), a.Locked))
	}
	return lines
}

// FormatDuration renders seconds as a compact Chinese duration such as "2时5分".
func FormatDuration(totalSec int64) string {
	sec := totalSec
	if sec < 0 {
		sec = 0
	}
	if sec < 60 {
		return fmt.Sprintf("%d秒", sec)
	}
	days := sec / 86400
	hours := (sec % 86400) / 3600
	minutes := (sec % 3600) / 60
	parts := []string{}
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%d天", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%d时", hours))
	}
	if minutes > 0 && days == 0 {
		parts = append(parts, fmt.Sprintf("%d分", minutes))
	}
	if len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%d秒", sec%60))
	}
	return strings.Join(parts, "")
}

// UniqueIDs removes duplicate and non-positive land ids while preserving first-seen order.
func UniqueIDs(groups ...[]int64) []int64 {
	seen := map[int64]bool{}
	out := []int64{}
	for _, group := range groups {
		for _, id := range group {
			if id > 0 && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}

// SortedIDs returns a sorted copy, used for deterministic snapshot output.
func SortedIDs(ids []int64) []int64 {
	out := append([]int64(nil), ids...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
