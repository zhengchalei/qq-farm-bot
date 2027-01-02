package farm

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"qqfarm/internal/gamecfg"
	"qqfarm/internal/gateway"
	"qqfarm/internal/logx"
	"qqfarm/internal/pb"
)

// Pacing and cooldown constants for the patrol loop.
const (
	perLandPauseMinMs  = 200
	perLandPauseMaxMs  = 450
	fertilizerCooldown = 10 * time.Minute
	pushDebounce       = 400 * time.Millisecond
)

// lockErrorPattern matches planting rejections that apply to every land for the same seed.
var lockErrorPattern = regexp.MustCompile(`锁定|未解锁|等级不足|(?i)level|lock|unlock`)

// Options toggles automation features and pacing for one account worker.
type Options struct {
	Interval time.Duration
	Jitter   time.Duration
	// Strategy is kept for persisted-config compatibility only. Planting follows the fixed
	// rule in chooseSeed: bag activity seeds first, otherwise the highest-level crop.
	Strategy    string
	DoCare      bool
	DoHarvest   bool
	DoRemove    bool
	DoPlant     bool
	DoBuy       bool
	DoFertilize bool
	// DoFriendHelp enables visiting friends whose preview shows crops needing water/weed/bug care.
	DoFriendHelp bool
	// DoSteal enables harvesting mature stealable crops while visiting those friends (opt-in).
	DoSteal bool
	// DoMischief places insects and weeds on eligible friend crops within the daily limits.
	DoMischief bool
	// DoActivitySeed claims the running activity's daily seeds (QingMei) and plants bag
	// activity seeds before regular crops so the reward is not left sitting in the bag.
	DoActivitySeed bool
	// Ranch chore switches. When any of them (or DoRanchTasks) is enabled the patrol switches
	// into the ranch global scene on a slower interval than farm patrols.
	DoRanchCollect bool // collect finished shelf products
	DoRanchClean   bool // clean hazards from pens
	DoRanchProduce bool // trigger production on animals that can produce
	DoRanchHarvest bool // harvest finished animal products
	DoRanchRestock bool // place cubs into vacant pens, buying cubs with vouchers if needed
	DoRanchGrass   bool // top up the feed machine, buying grass with vouchers if needed
	DoRanchCans    bool // convert owned cans into bucket time
	DoRanchFeed    bool // feed feedable animals with normal/organic buckets
	// DoQingmeiWine brews harvested Qingmei fruit into wine, shares for the sale multiplier
	// and sells the finished wine for gold while the QingMei activity is running.
	DoQingmeiWine bool
	// DoTravel runs the pet-travel loop: claims starter bag/letters/settlement and starts a
	// trip with an idle dog, the best food and an optional owned toy.
	DoTravel bool
	// Restaurant chore switches (scene 3). When any is enabled the patrol switches into the
	// restaurant scene on its own interval and restores the farm scene afterwards.
	DoRestaurantClean   bool // clean trashes in the player's restaurant
	DoRestaurantOrders  bool // check out due orders
	DoRestaurantRestock bool // restock low dish slots within the 美食金币 budget
	DoRestaurantPlace   bool // fill empty menu slots and upgrade active slots with better dishes
	DoRestaurantStaff   bool // claim part-time wages and employment settlement rewards
	DoRestaurantTasks   bool // claim completed restaurant daily/growth tasks
	DoRestaurantGifts   bool // claim free daily gifts / share-ready opening share from restaurant mall tabs
	// Auto-sell switches for bag items in each scene.
	DoFarmSell       bool // sell non-event crop fruits from the farm bag for gold
	DoRanchSell      bool // sell sellable ranch products from the ranch bag
	DoRestaurantSell bool // sell sellable items from the restaurant bag
	// Land management switches (farm scene).
	DoLandUnlock  bool // unlock unlocked=false lands marked could_unlock
	DoLandUpgrade bool // upgrade lands marked could_upgrade
	// Share switches: farm/ranch daily gift shares and the ShareReward activity.
	DoDailyShare  bool // farm daily share gift (1/42)
	DoRanchShare  bool // ranch daily share gift (share_id=102)
	DoShareReward bool // ShareReward activity first share / daily / milestones
	// Ranch upgrades: activate sheds/labs and upgrade main city + cooperation facilities.
	DoRanchUpgrade bool
	// Restaurant recipe research (trial + research).
	DoRestaurantResearch bool
	// Restaurant advanced automation: auto hire/rebalance staff, study dispatch/recall,
	// decor/takeout item use and restaurant activity reward claims.
	DoRestaurantHire     bool
	DoRestaurantStudy    bool
	DoRestaurantDecor    bool
	DoRestaurantActivity bool
	// Paused keeps the loop alive but skips every patrol round. It replaces the removed
	// per-feature switches with one emergency stop for the whole account.
	Paused bool
	// DoFarmTasks claims completed farm daily/growth tasks, activity chest rewards and the
	// farm mall daily free gift.
	DoFarmTasks bool
	// DoRanchTasks claims ranch daily/growth tasks and the ranch daily benefit while in the
	// ranch scene.
	DoRanchTasks bool
	// FriendInterval is the minimum pause between friend patrol rounds.
	FriendInterval time.Duration
	// RanchInterval is the minimum pause between ranch patrol rounds.
	RanchInterval time.Duration
	// FriendGIDs are persisted friend GIDs discovered earlier; visitor records add to them.
	FriendGIDs []int64
	// OnFriendGIDs is called when the discovered GID set grows so the caller can persist it.
	OnFriendGIDs func([]int64)
	DryRun       bool
	Logger       *logx.Logger
	// OnSnapshot receives the latest observation snapshot after each patrol.
	OnSnapshot func(*Snapshot)
}

// DefaultOptions returns the production defaults: plant the highest-level available crop and
// enable every safe self-farm action with a five second patrol interval plus up to three seconds
// jitter. Friend help runs at most once every three minutes when a friend needs help; stealing
// stays disabled until the account explicitly opts in.
func DefaultOptions() Options {
	return Options{
		Interval:             5 * time.Second,
		Jitter:               3 * time.Second,
		Strategy:             "highest",
		DoCare:               true,
		DoHarvest:            true,
		DoRemove:             true,
		DoPlant:              true,
		DoBuy:                true,
		DoFertilize:          true,
		DoFriendHelp:         true,
		DoSteal:              false,
		DoMischief:           true,
		DoActivitySeed:       true,
		DoRanchCollect:       true,
		DoRanchClean:         true,
		DoRanchProduce:       true,
		DoRanchHarvest:       true,
		DoRanchRestock:       true,
		DoRanchGrass:         true,
		DoRanchCans:          true,
		DoRanchFeed:          true,
		DoQingmeiWine:        true,
		DoTravel:             true,
		DoRestaurantClean:    true,
		DoRestaurantOrders:   true,
		DoRestaurantRestock:  true,
		DoRestaurantPlace:    true,
		DoRestaurantStaff:    true,
		DoRestaurantTasks:    true,
		DoRestaurantGifts:    true,
		DoFarmSell:           true,
		DoRanchSell:          true,
		DoRestaurantSell:     true,
		DoLandUnlock:         true,
		DoLandUpgrade:        true,
		DoDailyShare:         true,
		DoRanchShare:         true,
		DoShareReward:        true,
		DoRanchUpgrade:       true,
		DoRestaurantResearch: true,
		DoRestaurantHire:     true,
		DoRestaurantStudy:    true,
		DoRestaurantDecor:    true,
		DoRestaurantActivity: true,
		DoFarmTasks:          true,
		DoRanchTasks:         true,
		FriendInterval:       180 * time.Second,
		RanchInterval:        defaultRanchInterval,
		Logger:               logx.New("auto"),
	}
}

// SnapshotBuckets groups land ids by action bucket for state files and dashboards.
type SnapshotBuckets struct {
	Harvestable []int64 `json:"harvestable"`
	NeedWater   []int64 `json:"needWater"`
	NeedWeed    []int64 `json:"needWeed"`
	NeedBug     []int64 `json:"needBug"`
	Dead        []int64 `json:"dead"`
	Empty       []int64 `json:"empty"`
	Growing     []int64 `json:"growing"`
	Locked      []int64 `json:"locked"`
}

// Snapshot is the JSON-serializable observation produced after each patrol.
type Snapshot struct {
	SavedAt time.Time         `json:"savedAt"`
	User    gateway.UserState `json:"user"`
	Summary SnapshotBuckets   `json:"summary"`
	Details []LandDetail      `json:"details"`
	Actions []string          `json:"actions,omitempty"`
}

// SeedCandidate is one plantable seed from the bag or seed shop.
type SeedCandidate struct {
	Source         string  `json:"source"`
	GoodsID        int64   `json:"goodsId,omitempty"`
	SeedID         int64   `json:"seedId"`
	Name           string  `json:"name"`
	AvailableCount int64   `json:"availableCount"`
	RequiredLevel  int64   `json:"requiredLevel"`
	Price          int64   `json:"price"`
	ExpPerHour     float64 `json:"expPerHour"`
}

// Automation runs the patrol loop for one connected client.
type Automation struct {
	client *gateway.Client
	store  *gamecfg.Store
	opts   Options
	logger *logx.Logger

	mu             sync.Mutex
	running        bool
	stopCh         chan struct{}
	doneCh         chan struct{}
	wakeCh         chan struct{}
	busy           atomic.Bool
	earlyRequested atomic.Bool
	patrolCount    atomic.Int64
	lastAnalysis   atomic.Pointer[Analysis]
	lastSnapshot   atomic.Pointer[Snapshot]
	fertCooldown   atomic.Int64
	// lastFriendPatrol gates friend visits; Patrol is serialized by busy so no lock is needed.
	lastFriendPatrol time.Time
	// activityClaimDay is the CST day (YYYY-MM-DD) whose activity seed claim is settled, and
	// activityNextCheck throttles retries when no claim was settled; both are Patrol-owned.
	activityClaimDay  string
	activityNextCheck time.Time
	// lastRanchPatrol gates ranch scene switches; sceneNeedsFarm remembers a failed switch
	// back to the farm scene so the next patrol restores it before farm RPCs.
	lastRanchPatrol    time.Time
	lastRanchStatusLog time.Time
	sceneNeedsFarm     bool
	// Ranch catalog cache (MCAnimalConfig/MCCanConfig); Patrol-owned.
	ranchCatalog     *ranchCatalog
	ranchCatalogTime time.Time
	// QingMei wine automation pacing; both fields are Patrol-owned.
	lastWineCheck    time.Time
	wineBackoffUntil time.Time
	// Mischief daily operation counters (server snapshots plus local increments); Patrol-owned.
	limitDay             string
	opLimits             map[int64]opLimitSnapshot
	badLocalShared       int64
	badLocalBug          int64
	mischiefOpsThisRound int
	// Pet travel pacing, cached catalog, and one-time starter claim state; Patrol-owned.
	travelCatalog      *travelCatalog
	travelCatalogTime  time.Time
	lastTravelCheck    time.Time
	travelBackoffUntil time.Time
	travelInitialTried bool
	// 川蜀纪行战令（成长基金）领取节奏；Patrol-owned。
	lastTravelPassCheck time.Time
	travelPassBackoff   time.Time
	// Restaurant (scene 3) patrol pacing and dish catalog cache; Patrol-owned.
	lastRestaurantPatrol  time.Time
	restaurantCatalog     *restaurantDishCatalog
	restaurantCatalogTime time.Time
	// Auto-sell pacing for the farm and ranch bags; Patrol-owned.
	lastFarmSell  time.Time
	lastRanchSell time.Time
	// Land unlock/upgrade failure cooldowns; Patrol-owned.
	landActionFailUntil map[string]time.Time
	// Share automation day markers, retry guards and pacing; Patrol-owned.
	dailyShareDay        string
	dailyShareNext       time.Time
	ranchShareDay        string
	ranchShareNext       time.Time
	lastShareRewardCheck time.Time
	shareRewardBackoff   time.Time
	// Ranch upgrade catalog caches and failure cooldowns; Patrol-owned.
	ranchFacilityCfg       map[int64]ranchFacilityCfg
	ranchFacilityCfgTime   time.Time
	ranchLevelTable        []ranchLevelRow
	ranchLevelTableTime    time.Time
	ranchUpgradeFailUntil  map[int64]time.Time
	ranchMainCityFailUntil time.Time
	// Restaurant recipe trial state and pacing; Patrol-owned.
	recipeTrials          map[int64]*recipeTrialState
	lastRecipeResearch    time.Time
	recipeResearchBackoff time.Time
	// Scene overviews captured for the status-first console; Patrol-owned.
	ranchStatus      atomic.Pointer[RanchStatus]
	restaurantStatus atomic.Pointer[RestaurantStatus]
	// Restaurant advanced automation pacing, backoffs and blocked study dispatches; Patrol-owned.
	lastRestaurantHire        time.Time
	restaurantHireBackoff     time.Time
	lastRestaurantHireNote    time.Time
	lastRestaurantStudy       time.Time
	restaurantStudyBackoff    time.Time
	restaurantStudyBlocked    map[int64]string
	lastRestaurantActivity    time.Time
	restaurantActivityBackoff time.Time
	lastRestaurantDecor       time.Time
	restaurantDecorBackoff    time.Time
	// Farm/ranch daily task check pacing; Patrol-owned.
	lastFarmTaskCheck  time.Time
	farmTaskBackoff    time.Time
	lastRanchTaskCheck time.Time
	ranchTaskBackoff   time.Time
	// Daily mall gifting/purchase day markers and retry deadlines; Patrol-owned.
	farmFreeGiftDay   string
	farmFreeGiftNext  time.Time
	ranchFreeGiftDay  string
	ranchFreeGiftNext time.Time
	activityPackDay   string
	activityPackNext  time.Time
	// Rare seed shop polling pacing; Patrol-owned.
	lastRareShopCheck    time.Time
	rareShopBackoffUntil time.Time
	rareShopDay          string
	// Active activity cache shown on the console; Patrol writes it and status readers copy it
	// under activityMu. Refreshed from ActivityService.List every 15 minutes.
	lastActivityStatus    time.Time
	activityStatusBackoff time.Time
	activityMu            sync.RWMutex
	activeActivities      []ActivitySummary
	// knownFriendGIDs is the in-memory union of persisted and visitor-discovered friend GIDs.
	knownFriendGIDs map[int64]bool
}

// NewAutomation creates a stopped automation loop bound to a connected client and game tables.
func NewAutomation(client *gateway.Client, store *gamecfg.Store, opts Options) *Automation {
	def := DefaultOptions()
	if opts.Interval <= 0 {
		opts.Interval = def.Interval
	}
	if opts.Jitter <= 0 {
		opts.Jitter = def.Jitter
	}
	if opts.Strategy == "" {
		opts.Strategy = def.Strategy
	}
	if opts.FriendInterval <= 0 {
		opts.FriendInterval = def.FriendInterval
	}
	if opts.RanchInterval <= 0 {
		opts.RanchInterval = def.RanchInterval
	}
	if opts.Logger == nil {
		opts.Logger = def.Logger
	}
	known := make(map[int64]bool, len(opts.FriendGIDs))
	for _, gid := range opts.FriendGIDs {
		if gid > 0 {
			known[gid] = true
		}
	}
	return &Automation{
		client:          client,
		store:           store,
		opts:            opts,
		logger:          opts.Logger,
		wakeCh:          make(chan struct{}, 1),
		knownFriendGIDs: known,
	}
}

// Running reports whether the patrol loop goroutine is active.
func (a *Automation) Running() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.running
}

// PatrolCount returns how many patrols have completed since the loop started.
func (a *Automation) PatrolCount() int64 { return a.patrolCount.Load() }

// LastAnalysis returns the most recent land analysis, if any.
func (a *Automation) LastAnalysis() *Analysis { return a.lastAnalysis.Load() }

// LastSnapshot returns the most recent observation snapshot, if any.
func (a *Automation) LastSnapshot() *Snapshot { return a.lastSnapshot.Load() }

// NotifyLandsChanged wakes the loop early after a LandsNotify push; the wake is debounced.
func (a *Automation) NotifyLandsChanged() {
	a.earlyRequested.Store(true)
	select {
	case a.wakeCh <- struct{}{}:
	default:
	}
}

// Start launches the patrol goroutine; calling it twice is a no-op.
func (a *Automation) Start() {
	a.mu.Lock()
	if a.running {
		a.mu.Unlock()
		return
	}
	a.running = true
	a.stopCh = make(chan struct{})
	a.doneCh = make(chan struct{})
	stopCh, doneCh := a.stopCh, a.doneCh
	a.mu.Unlock()
	go a.loop(stopCh, doneCh)
}

// Stop requests the patrol goroutine to exit after the current patrol and waits for it.
func (a *Automation) Stop() {
	a.mu.Lock()
	if !a.running {
		a.mu.Unlock()
		return
	}
	a.running = false
	close(a.stopCh)
	doneCh := a.doneCh
	a.mu.Unlock()
	<-doneCh
}

// loop runs patrols until stopCh closes, sleeping a jittered interval or until a push wakes it.
func (a *Automation) loop(stopCh <-chan struct{}, doneCh chan<- struct{}) {
	defer close(doneCh)
	for {
		select {
		case <-stopCh:
			return
		default:
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("巡田异常: %v", r)
				}
			}()
			if _, err := a.Patrol(); err != nil {
				a.logger.Warnf("巡田失败：%v", err)
			}
		}()

		wait := a.opts.Interval
		if a.opts.Jitter > 0 {
			wait += time.Duration(rand.Int64N(int64(a.opts.Jitter) + 1))
		}
		timer := time.NewTimer(wait)
		woke := false
		select {
		case <-stopCh:
			timer.Stop()
			return
		case <-a.wakeCh:
			woke = true
		case <-timer.C:
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		if woke && a.earlyRequested.Swap(false) {
			// Debounce pushes briefly so several notifications coalesce into one patrol.
			debounce := time.NewTimer(pushDebounce)
			select {
			case <-stopCh:
				debounce.Stop()
				return
			case <-debounce.C:
			}
		}
	}
}

// Patrol performs one full farm cycle and returns the final land analysis.
// Actions run in order: one-click farming, harvest, refresh after harvest, dead-plant removal,
// buy/plant seeds, and fertilize newly planted lands. When DryRun is set, only the plan is logged.
func (a *Automation) Patrol() (*Analysis, error) {
	if !a.busy.CompareAndSwap(false, true) {
		return a.lastAnalysis.Load(), nil
	}
	defer a.busy.Store(false)

	if a.opts.Paused {
		return a.lastAnalysis.Load(), nil
	}

	a.store.MaybeReload()
	if err := a.ensureFarmScene(); err != nil {
		return nil, err
	}
	reply, err := GetAllLands(a.client)
	if err != nil {
		return nil, err
	}
	a.applyOperationLimits(reply.GetOperationLimits())
	if len(reply.Lands) == 0 {
		a.logger.Infof("没有土地数据")
		return nil, nil
	}
	actions := []string{}
	if !a.opts.DryRun && (a.opts.DoLandUnlock || a.opts.DoLandUpgrade) {
		if a.maybeMaintainLands(reply.Lands, &actions) {
			if fresh, ferr := GetAllLands(a.client); ferr == nil && len(fresh.GetLands()) > 0 {
				reply = fresh
				a.applyOperationLimits(reply.GetOperationLimits())
			} else if ferr != nil {
				a.logger.Warnf("土地升级后刷新土地失败，使用旧数据：%v", ferr)
			}
		}
	}
	analysis := Analyze(reply.Lands, a.client.ServerNowSec())
	count := a.patrolCount.Add(1)
	a.logger.Debugf("巡田 #%d：%s", count, analysis.Summary())
	a.lastAnalysis.Store(analysis)

	careIDs := UniqueIDs(analysis.NeedWeed, analysis.NeedBug, analysis.NeedWater)

	if a.opts.DryRun {
		a.logger.Infof("[dry-run] 计划：务农%v 收获%v 铲除%v 空地%v", careIDs, analysis.Harvestable, analysis.Dead, analysis.Empty)
		a.emitSnapshot(analysis, actions)
		return analysis, nil
	}

	// 1. One-click farming covers weeds, pests, and dryness for all affected lands in one RPC.
	if a.opts.DoCare && len(careIDs) > 0 {
		if _, err := Farming(a.client, careIDs); err != nil {
			a.logger.Warnf("一键务农失败：%v", err)
		} else {
			actions = append(actions, fmt.Sprintf("务农%d", len(careIDs)))
		}
	}

	// 2. Harvest all mature crops as one batch.
	harvested := false
	if a.opts.DoHarvest && len(analysis.Harvestable) > 0 {
		if _, err := Harvest(a.client, analysis.Harvestable); err != nil {
			a.logger.Warnf("收获失败：%v", err)
		} else {
			harvested = true
			actions = append(actions, fmt.Sprintf("收获%d", len(analysis.Harvestable)))
		}
	}

	// 3. Re-read lands after harvesting: multi-season crops remain planted and must be kept.
	if harvested {
		fresh, err := GetAllLands(a.client)
		if err != nil {
			// Without fresh state, planting could destroy a second-season crop, so stop here.
			a.logger.Warnf("收获后刷新土地失败，跳过本轮后续操作：%v", err)
			a.emitSnapshot(analysis, actions)
			return analysis, nil
		}
		analysis = Analyze(fresh.Lands, a.client.ServerNowSec())
		a.lastAnalysis.Store(analysis)
	}

	// 4. Remove dead plants and harvest leftovers so those lands become plantable.
	removedDead := []int64{}
	if a.opts.DoRemove && len(analysis.Dead) > 0 {
		if _, err := RemovePlant(a.client, analysis.Dead); err != nil {
			a.logger.Warnf("铲除失败：%v", err)
		} else {
			removedDead = append(removedDead, analysis.Dead...)
			actions = append(actions, fmt.Sprintf("铲除%d", len(removedDead)))
		}
	}

	// 5. Claim the daily activity seeds before choosing crops so fresh seeds can be planted
	// on the same patrol. The helper is a no-op after today's claim is settled.
	if a.opts.DoActivitySeed {
		a.maybeClaimActivitySeeds(&actions)
	}

	// 6. Replant empty lands plus successfully cleared dead lands.
	plantTargets := UniqueIDs(analysis.Empty, removedDead)
	var plantedIDs []int64
	if a.opts.DoPlant && len(plantTargets) > 0 {
		plantedIDs = a.plantLands(plantTargets, &actions)
	}

	// 7. Fertilize freshly planted lands with normal fertilizer, one land per request.
	if a.opts.DoFertilize && len(plantedIDs) > 0 {
		a.fertilizeLands(plantedIDs, &actions)
	}

	if len(actions) > 0 {
		a.logger.Infof("本轮操作：%s", strings.Join(actions, " / "))
	} else {
		a.logger.Debugf("本轮无需操作")
	}
	a.emitSnapshot(analysis, actions)

	// Friend patrol runs after the self-farm snapshot so status updates are not delayed by visits.
	if (a.opts.DoFriendHelp || a.opts.DoSteal || a.opts.DoMischief) && time.Since(a.lastFriendPatrol) >= a.opts.FriendInterval {
		a.lastFriendPatrol = time.Now()
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("好友巡查异常: %v", r)
				}
			}()
			a.patrolFriends()
		}()
	}

	// Refresh the cached active activity list so the console shows current farm/ranch events.
	a.maybeRefreshActiveActivities()

	// Sell harvested crop fruits from the farm bag for gold.
	if a.opts.DoFarmSell {
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("农场出售异常: %v", r)
				}
			}()
			a.maybeSellFarmFruits()
		}()
	}

	// Daily farm share and the ShareReward activity run in the farm scene before tasks so
	// any share-driven task progress is claimed in the same patrol.
	if a.opts.DoDailyShare {
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("每日分享异常: %v", r)
				}
			}()
			a.maybeClaimDailyShare()
		}()
	}
	if a.opts.DoShareReward {
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("分享活动异常: %v", r)
				}
			}()
			a.maybeClaimShareReward()
		}()
	}

	// Daily farm tasks and activity chests run in the farm scene.
	if a.opts.DoFarmTasks {
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("农场任务异常: %v", r)
				}
			}()
			a.maybeClaimFarmTasks()
		}()
	}

	// Farm mall free daily gifts and the daily 黑布林点券礼包 also run in the farm scene.
	if a.opts.DoFarmTasks {
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("商城福利异常: %v", r)
				}
			}()
			a.maybeClaimFarmFreeGifts()
		}()
	}
	if a.opts.DoActivitySeed {
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("活动礼包异常: %v", r)
				}
			}()
			a.maybeBuyActivitySeedPack()
		}()
	}
	// Rare seed shop buying shares the 自动买种 switch with regular seed purchasing.
	if a.opts.DoBuy {
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("稀有商店异常: %v", r)
				}
			}()
			a.maybeBuyRareShopSeeds()
		}()
	}

	// QingMei wine brewing happens in the farm scene before the ranch scene switch so the
	// wine activity RPCs and share report stay on the main scene.
	if a.opts.DoQingmeiWine {
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("青梅酿异常: %v", r)
				}
			}()
			a.maybeBrewAndSellWine()
		}()
	}

	// Pet travel runs in the farm scene before the ranch scene switch: claim rewards and
	// start the next trip whenever no dog is traveling.
	if a.opts.DoTravel {
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("狗狗出游异常: %v", r)
				}
			}()
			a.maybePetTravel()
			a.maybeClaimTravelPass()
		}()
	}

	// Ranch patrol runs after farm duties so farm status updates and friend visits are never
	// delayed by scene switching; it restores the farm scene before returning.
	if a.ranchPatrolNeeded() && time.Since(a.lastRanchPatrol) >= a.opts.RanchInterval {
		a.lastRanchPatrol = time.Now()
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("牧场巡查异常: %v", r)
				}
			}()
			a.patrolRanch()
		}()
	}

	// Restaurant patrol switches into scene 3 on its own interval and restores the farm scene.
	if a.restaurantPatrolNeeded() && time.Since(a.lastRestaurantPatrol) >= restaurantInterval {
		a.lastRestaurantPatrol = time.Now()
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.logger.Errorf("餐厅巡查异常: %v", r)
				}
			}()
			a.patrolRestaurant()
		}()
	}
	return analysis, nil
}

// ranchPatrolNeeded reports whether at least one ranch chore or ranch task is enabled, so the
// patrol should switch into the ranch scene on its slower interval.
func (a *Automation) ranchPatrolNeeded() bool {
	return a.opts.DoRanchTasks || a.opts.DoRanchShare || a.opts.DoRanchUpgrade || a.opts.DoRanchCollect || a.opts.DoRanchClean || a.opts.DoRanchProduce ||
		a.opts.DoRanchHarvest || a.opts.DoRanchRestock || a.opts.DoRanchGrass || a.opts.DoRanchCans || a.opts.DoRanchFeed
}

// emitSnapshot stores the latest snapshot and notifies the configured callback.
func (a *Automation) emitSnapshot(analysis *Analysis, actions []string) {
	snapshot := &Snapshot{
		SavedAt: time.Now(),
		User:    a.client.State(),
		Summary: SnapshotBuckets{
			Harvestable: append([]int64{}, analysis.Harvestable...),
			NeedWater:   append([]int64{}, analysis.NeedWater...),
			NeedWeed:    append([]int64{}, analysis.NeedWeed...),
			NeedBug:     append([]int64{}, analysis.NeedBug...),
			Dead:        append([]int64{}, analysis.Dead...),
			Empty:       append([]int64{}, analysis.Empty...),
			Growing:     append([]int64{}, analysis.Growing...),
			Locked:      append([]int64{}, analysis.Locked...),
		},
		Details: append([]LandDetail{}, analysis.Details...),
		Actions: append([]string{}, actions...),
	}
	a.lastSnapshot.Store(snapshot)
	if a.opts.OnSnapshot != nil {
		a.opts.OnSnapshot(snapshot)
	}
}

// isDiscountActive reports whether a goods entry is inside its promotional window.
// Farm shop discount price semantics are not confirmed, so discounted goods are skipped.
func isDiscountActive(goods *pb.GoodsInfo, nowSec int64) bool {
	if goods.DiscountPrice <= 0 {
		return false
	}
	start := NormalizeTimeSec(goods.DiscountStartTime)
	end := NormalizeTimeSec(goods.DiscountEndTime)
	return start > 0 && end > 0 && nowSec >= start && nowSec < end
}

// requiredLevelOf extracts the MIN_LEVEL condition (cond type 1) from a goods entry.
func requiredLevelOf(goods *pb.GoodsInfo) int64 {
	var required int64
	for _, cond := range goods.Conds {
		if cond.Type == 1 && cond.Param > required {
			required = cond.Param
		}
	}
	return required
}

// chooseSeed applies the fixed planting rule: bag activity/event seeds are planted first;
// otherwise the highest-level candidate wins (ties: higher exp/hour, then bag before shop).
// Seeds above the player's level are skipped except event seeds, whose placeholder level is
// validated by the server; shop seeds only enter when DoBuy is on and must be unlocked, within
// purchase limits, and not discounted.
func (a *Automation) chooseSeed(landCount int64) (*SeedCandidate, error) {
	state := a.client.State()
	candidates := []*SeedCandidate{}

	bag, bagErr := GetBag(a.client)
	if bagErr != nil {
		a.logger.Warnf("读取背包失败，仅从商店选种：%v", bagErr)
	}
	if bag != nil && bag.ItemBag != nil {
		for _, item := range bag.ItemBag.Items {
			if item == nil || item.Count <= 0 {
				continue
			}
			seedID := item.Id
			if _, ok := a.store.PlantBySeed(seedID); !ok {
				continue
			}
			required := a.store.SeedRequiredLevel(seedID)
			if required > state.Level && !a.store.IsEventSeed(seedID) {
				continue
			}
			candidates = append(candidates, &SeedCandidate{
				Source: "bag", SeedID: seedID, Name: a.store.SeedName(seedID),
				AvailableCount: item.Count, RequiredLevel: required, Price: 0,
				ExpPerHour: a.store.ExpPerHour(seedID),
			})
		}
	}

	if a.opts.DoBuy {
		shop, shopErr := GetShopInfo(a.client, SeedShopID)
		if shopErr != nil {
			a.logger.Warnf("读取种子商店失败，仅使用背包种子：%v", shopErr)
		}
		if shop != nil {
			nowSec := a.client.ServerNowSec()
			for _, goods := range shop.GoodsList {
				if goods == nil || !goods.Unlocked {
					continue
				}
				seedID := goods.ItemId
				if _, ok := a.store.PlantBySeed(seedID); !ok {
					continue
				}
				required := requiredLevelOf(goods)
				if required > state.Level && !a.store.IsEventSeed(seedID) {
					continue
				}
				remaining := landCount
				if goods.LimitCount > 0 {
					remaining = goods.LimitCount - goods.BoughtNum
				}
				if remaining <= 0 {
					continue
				}
				if isDiscountActive(goods, nowSec) {
					continue
				}
				candidates = append(candidates, &SeedCandidate{
					Source: "shop", GoodsID: goods.Id, SeedID: seedID, Name: a.store.SeedName(seedID),
					AvailableCount: remaining, RequiredLevel: required, Price: goods.Price,
					ExpPerHour: a.store.ExpPerHour(seedID),
				})
			}
		}
	}

	if len(candidates) == 0 {
		return nil, nil
	}
	isActivityBagSeed := func(c *SeedCandidate) bool {
		return c.Source == "bag" && a.store.IsEventSeed(c.SeedID)
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		x, y := candidates[i], candidates[j]
		xActivity, yActivity := isActivityBagSeed(x), isActivityBagSeed(y)
		if xActivity != yActivity {
			return xActivity
		}
		if x.RequiredLevel != y.RequiredLevel {
			return x.RequiredLevel > y.RequiredLevel
		}
		if x.ExpPerHour != y.ExpPerHour {
			return x.ExpPerHour > y.ExpPerHour
		}
		return x.Source == "bag" && y.Source != "bag"
	})
	best := candidates[0]
	source := "背包"
	if isActivityBagSeed(best) {
		source = "背包活动种子"
	}
	if best.Source == "shop" {
		source = fmt.Sprintf("商店 %d 金币", best.Price)
	}
	a.logger.Debugf("选种：%s（%s，需Lv%d，约%.1f经验/时，生长%s）",
		best.Name, source, best.RequiredLevel, best.ExpPerHour, FormatDuration(a.store.GrowSec(best.SeedID)))
	return best, nil
}

// plantLands buys (when needed) and plants the chosen seed across target lands one RPC per land.
func (a *Automation) plantLands(landIDs []int64, actions *[]string) []int64 {
	choice, err := a.chooseSeed(int64(len(landIDs)))
	if err != nil {
		a.logger.Warnf("选择种子失败：%v", err)
		return nil
	}
	if choice == nil {
		if !a.opts.DoBuy {
			a.logger.Warnf("没有可用的种子：背包没有可种的种子，且「自动买种」已关闭")
		} else {
			a.logger.Warnf("没有可用的种子：背包没有可种的种子，商店也没有当前可买、可种的种子（或金币不足）")
		}
		return nil
	}
	seedID := choice.SeedID
	seedCount := int64(len(landIDs))
	if choice.AvailableCount < seedCount {
		seedCount = choice.AvailableCount
	}
	if choice.Source == "shop" {
		state := a.client.State()
		if choice.Price > 0 {
			affordable := state.Gold / choice.Price
			if affordable < seedCount {
				seedCount = affordable
			}
		}
		if seedCount <= 0 {
			a.logger.Warnf("金币不足：%s 单价 %d，当前金币 %d", choice.Name, choice.Price, state.Gold)
			return nil
		}
		buyReply, err := BuyGoods(a.client, choice.GoodsID, seedCount, choice.Price)
		if err != nil {
			a.logger.Warnf("购买种子失败：%v", err)
			return nil
		}
		if len(buyReply.GetItems) > 0 && buyReply.GetItems[0] != nil {
			granted := buyReply.GetItems[0]
			if granted.Id > 0 {
				seedID = granted.Id
			}
			if granted.Count > 0 && granted.Count < seedCount {
				seedCount = granted.Count
			}
		}
		a.logger.Infof("购买种子：%s x%d，花费 %d 金币", a.store.SeedName(seedID), seedCount, choice.Price*seedCount)
	}

	planted := []int64{}
	for _, landID := range landIDs {
		if int64(len(planted)) >= seedCount {
			break
		}
		if _, err := Plant(a.client, seedID, []int64{landID}); err != nil {
			a.logger.Warnf("土地#%d 播种失败：%v", landID, err)
			// A level/lock rejection applies to every land for this seed, so stop retrying it.
			if lockErrorPattern.MatchString(err.Error()) {
				break
			}
		} else {
			planted = append(planted, landID)
		}
		if len(landIDs) > 1 {
			sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
		}
	}
	if len(planted) > 0 {
		*actions = append(*actions, fmt.Sprintf("播种%sx%d", a.store.SeedName(seedID), len(planted)))
		a.logger.Infof("已播种 %s：土地 %v", a.store.SeedName(seedID), planted)
	}
	return planted
}

// bagFertilizerCount returns the usable count of normal fertilizer (1011) in the farm bag. A
// negative result means the bag could not be read, so the caller falls back to the RPC result.
func (a *Automation) bagFertilizerCount() int64 {
	bag, err := GetBag(a.client)
	if err != nil || bag == nil || bag.GetItemBag() == nil {
		return -1
	}
	var total int64
	for _, item := range bag.GetItemBag().GetItems() {
		if item == nil || item.GetId() != NormalFertilizerID || item.GetCount() <= 0 || itemLockedUnknown(item) {
			continue
		}
		total += item.GetCount()
	}
	return total
}

// fertilizeLands applies normal fertilizer per land. It checks the bag first so an empty
// fertilizer stack is a silent no-op, and server "容器不足" replies are treated as an expected
// condition instead of a console warning.
func (a *Automation) fertilizeLands(landIDs []int64, actions *[]string) {
	now := time.Now().UnixMilli()
	if now < a.fertCooldown.Load() {
		return
	}
	if len(landIDs) == 0 {
		return
	}
	available := a.bagFertilizerCount()
	if available == 0 {
		a.logger.Debugf("未施肥：背包没有%s", a.store.ItemName(NormalFertilizerID))
		return
	}
	if available > 0 && int64(len(landIDs)) > available {
		landIDs = landIDs[:available]
	}
	okCount := 0
	for _, landID := range landIDs {
		if _, err := Fertilize(a.client, landID, NormalFertilizerID); err != nil {
			a.fertCooldown.Store(time.Now().Add(fertilizerCooldown).UnixMilli())
			msg := err.Error()
			if strings.Contains(msg, "1000019") || strings.Contains(msg, "容器不足") || strings.Contains(msg, "化肥") {
				a.logger.Debugf("未施肥：%s不足，稍后重试：%v", a.store.ItemName(NormalFertilizerID), err)
			} else {
				a.logger.Warnf("施肥失败，暂停施肥 %d 分钟：%v", int(fertilizerCooldown.Minutes()), err)
			}
			break
		}
		okCount++
		if len(landIDs) > 1 {
			sleepJitter(perLandPauseMinMs, perLandPauseMaxMs)
		}
	}
	if okCount > 0 {
		*actions = append(*actions, fmt.Sprintf("施肥%d", okCount))
		a.logger.Infof("已施肥 %d/%d 块（%s）", okCount, len(landIDs), a.store.ItemName(NormalFertilizerID))
	}
}

// sleepJitter pauses for a random duration in [minMs, maxMs] for human-like pacing.
func sleepJitter(minMs, maxMs int) {
	if maxMs <= minMs {
		time.Sleep(time.Duration(minMs) * time.Millisecond)
		return
	}
	time.Sleep(time.Duration(minMs+rand.IntN(maxMs-minMs+1)) * time.Millisecond)
}

// errNoSeed is reserved for callers that need to distinguish an empty candidate pool.
var errNoSeed = errors.New("no seed candidates")
