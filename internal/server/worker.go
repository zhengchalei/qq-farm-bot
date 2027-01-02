// Package server runs the multi-account farm daemon: it persists accounts, supervises one
// reconnecting worker per account, exposes login-code management (plus optional legacy NapCat
// endpoints), and serves the token-protected HTTP API plus embedded web console. Each worker
// owns its own TSDK runtime, gateway client, and automation loop so accounts never share
// session state.
package server

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"qqfarm/internal/farm"
	"qqfarm/internal/gateway"
	"qqfarm/internal/logx"
	"qqfarm/internal/pb"
	"qqfarm/internal/tsdk"
)

// Worker lifecycle states surfaced in the API and console.
const (
	StateWaitingCode  = "waiting_code"
	StateConnecting   = "connecting"
	StateRunning      = "running"
	StateReconnecting = "reconnecting"
	StateDisabled     = "disabled"
	StateStopped      = "stopped"
)

// AccountOptions toggles individual automation features for one account.
type AccountOptions struct {
	DoCare         bool `json:"doCare"`
	DoHarvest      bool `json:"doHarvest"`
	DoRemove       bool `json:"doRemove"`
	DoPlant        bool `json:"doPlant"`
	DoBuy          bool `json:"doBuy"`
	DoFertilize    bool `json:"doFertilize"`
	DoFriendHelp   bool `json:"doFriendHelp"`
	DoSteal        bool `json:"doSteal"`
	DoMischief     bool `json:"doMischief"`
	DoActivitySeed bool `json:"doActivitySeed"`
	// DoRanch is the legacy single ranch switch (pre-optionsVersion 10); new accounts and the
	// console use the eight granular DoRanch* chore switches below.
	DoRanch        bool `json:"doRanch,omitempty"`
	DoRanchCollect bool `json:"doRanchCollect"`
	DoRanchClean   bool `json:"doRanchClean"`
	DoRanchProduce bool `json:"doRanchProduce"`
	DoRanchHarvest bool `json:"doRanchHarvest"`
	DoRanchRestock bool `json:"doRanchRestock"`
	DoRanchGrass   bool `json:"doRanchGrass"`
	DoRanchCans    bool `json:"doRanchCans"`
	DoRanchFeed    bool `json:"doRanchFeed"`
	DoQingmeiWine  bool `json:"doQingmeiWine"`
	DoTravel       bool `json:"doTravel"`
	// DoTasks is the legacy shared farm+ranch task switch (pre-optionsVersion 9); new accounts
	// and the console use DoFarmTasks / DoRanchTasks instead.
	DoTasks      bool `json:"doTasks,omitempty"`
	DoFarmTasks  bool `json:"doFarmTasks"`
	DoRanchTasks bool `json:"doRanchTasks"`
	// QQ餐厅 (scene 3) automation switches.
	DoRestaurantClean   bool `json:"doRestaurantClean"`
	DoRestaurantOrders  bool `json:"doRestaurantOrders"`
	DoRestaurantRestock bool `json:"doRestaurantRestock"`
	DoRestaurantPlace   bool `json:"doRestaurantPlace"`
	DoRestaurantStaff   bool `json:"doRestaurantStaff"`
	DoRestaurantTasks   bool `json:"doRestaurantTasks"`
	DoRestaurantGifts   bool `json:"doRestaurantGifts"`
	// Auto-sell switches for the farm, ranch and restaurant bags.
	DoFarmSell       bool `json:"doFarmSell"`
	DoRanchSell      bool `json:"doRanchSell"`
	DoRestaurantSell bool `json:"doRestaurantSell"`
	// Farm land management and share automation.
	DoLandUnlock  bool `json:"doLandUnlock"`
	DoLandUpgrade bool `json:"doLandUpgrade"`
	DoDailyShare  bool `json:"doDailyShare"`
	DoRanchShare  bool `json:"doRanchShare"`
	DoShareReward bool `json:"doShareReward"`
	// Ranch facility upgrades and restaurant recipe research.
	DoRanchUpgrade       bool `json:"doRanchUpgrade"`
	DoRestaurantResearch bool `json:"doRestaurantResearch"`
	// Restaurant advanced automation: hiring/rebalancing staff, study dispatch/recall,
	// decor/takeout item use and restaurant activity reward claims.
	DoRestaurantHire     bool `json:"doRestaurantHire"`
	DoRestaurantStudy    bool `json:"doRestaurantStudy"`
	DoRestaurantDecor    bool `json:"doRestaurantDecor"`
	DoRestaurantActivity bool `json:"doRestaurantActivity"`
}

// DefaultAccountOptions enables every self-farm action plus friend help for a newly added
// account; stealing from friends stays opt-in until the operator ticks it in the console.
func DefaultAccountOptions() AccountOptions {
	return AccountOptions{
		DoCare: true, DoHarvest: true, DoRemove: true, DoPlant: true, DoBuy: true, DoFertilize: true,
		DoFriendHelp: true, DoSteal: false, DoMischief: true, DoActivitySeed: true,
		DoRanch: true, DoRanchCollect: true, DoRanchClean: true, DoRanchProduce: true, DoRanchHarvest: true,
		DoRanchRestock: true, DoRanchGrass: true, DoRanchCans: true, DoRanchFeed: true,
		DoQingmeiWine: true, DoTravel: true, DoFarmTasks: true, DoRanchTasks: true,
		DoRestaurantClean: true, DoRestaurantOrders: true, DoRestaurantRestock: true, DoRestaurantPlace: true,
		DoRestaurantStaff: true, DoRestaurantTasks: true, DoRestaurantGifts: true,
		DoFarmSell: true, DoRanchSell: true, DoRestaurantSell: true,
		DoLandUnlock: true, DoLandUpgrade: true, DoDailyShare: true, DoRanchShare: true,
		DoShareReward: true, DoRanchUpgrade: true, DoRestaurantResearch: true,
		DoRestaurantHire: true, DoRestaurantStudy: true, DoRestaurantDecor: true, DoRestaurantActivity: true,
	}
}

// Account is one persisted farm account managed by the daemon.
type Account struct {
	ID             string         `json:"id"`
	UIN            string         `json:"uin,omitempty"`
	Name           string         `json:"name,omitempty"`
	Label          string         `json:"label,omitempty"`
	Platform       string         `json:"platform"`
	Code           string         `json:"code"`
	CodeUpdatedAt  time.Time      `json:"codeUpdatedAt"`
	Enabled        bool           `json:"enabled"`
	Strategy       string         `json:"strategy"`
	Options        AccountOptions `json:"options"`
	OptionsVersion int            `json:"optionsVersion"`
	// Paused is the single emergency stop for the whole account; per-feature switches are no
	// longer exposed in the console.
	Paused bool `json:"paused,omitempty"`
	// FriendGIDs caches friend GIDs discovered from visitor records so QQ friend previews stay
	// queryable via GetGameFriends even before new visitors appear after a restart.
	FriendGIDs []int64   `json:"friendGids,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
}

// cloneAccount returns a deep copy so callers can read or mutate safely.
func cloneAccount(a *Account) *Account {
	if a == nil {
		return nil
	}
	cp := *a
	cp.FriendGIDs = append([]int64(nil), a.FriendGIDs...)
	return &cp
}

// FarmStatus is the dashboard view of the latest observation snapshot.
type FarmStatus struct {
	Summary    string               `json:"summary"`
	Buckets    farm.SnapshotBuckets `json:"buckets"`
	NextMature *farm.NextMature     `json:"nextMature,omitempty"`
	Details    []farm.LandDetail    `json:"details,omitempty"`
	NowSec     int64                `json:"nowSec,omitempty"`
	SavedAt    *time.Time           `json:"savedAt,omitempty"`
}

// AutomationStatus summarizes the patrol loop for one account.
type AutomationStatus struct {
	Running     bool                   `json:"running"`
	PatrolCount int64                  `json:"patrolCount"`
	Strategy    string                 `json:"strategy"`
	Activities  []farm.ActivitySummary `json:"activities,omitempty"`
}

// AccountStatus is the per-account block returned by GET /api/status.
type AccountStatus struct {
	ID               string                 `json:"id"`
	UIN              string                 `json:"uin,omitempty"`
	Name             string                 `json:"name,omitempty"`
	Label            string                 `json:"label,omitempty"`
	Enabled          bool                   `json:"enabled"`
	Strategy         string                 `json:"strategy"`
	Options          AccountOptions         `json:"options"`
	State            string                 `json:"state"`
	User             *gateway.UserState     `json:"user,omitempty"`
	Farm             *FarmStatus            `json:"farm,omitempty"`
	Automation       AutomationStatus       `json:"automation"`
	Paused           bool                   `json:"paused"`
	Ranch            *farm.RanchStatus      `json:"ranch,omitempty"`
	Restaurant       *farm.RestaurantStatus `json:"restaurant,omitempty"`
	Today            TodayStatus            `json:"today"`
	NextEvents       []NextEvent            `json:"nextEvents"`
	Health           HealthStatus           `json:"health"`
	Attention        []AttentionItem        `json:"attention"`
	Events           []DashboardEvent       `json:"events"`
	LastError        string                 `json:"lastError,omitempty"`
	ReconnectAttempt int                    `json:"reconnectAttempt"`
	LastPatrolAt     *time.Time             `json:"lastPatrolAt,omitempty"`
	CodeUpdatedAt    *time.Time             `json:"codeUpdatedAt,omitempty"`
	Logs             []logx.Entry           `json:"logs"`
}

// workerLogLimit bounds the per-account log ring returned to the console.
const workerLogLimit = 80

// Worker supervises one account: gateway session, reconnect ladder, TSDK runtime, and automation.
type Worker struct {
	mgr      *Manager
	id       string
	tsdk     *tsdk.Runtime
	connMu   sync.Mutex
	submitMu sync.Mutex

	mu               sync.Mutex
	account          *Account
	state            string
	client           *gateway.Client
	automation       *farm.Automation
	currentCode      string
	codeGen          uint64
	lastError        string
	reconnectAttempt int
	reconnectTimer   *time.Timer
	stopping         bool
	closed           bool
	startedAt        time.Time
	lastPatrolAt     time.Time
	snapshot         *farm.Snapshot
	logs             []logx.Entry
	// lastConnectedAt marks the start of the current gateway session so warnings from a previous
	// session (for example an expired login code) never linger in the console attention list.
	lastConnectedAt time.Time
	// today remembers the first observed asset values of the current day for delta display.
	today todayBaseline
}

// newWorker creates a worker and its dedicated TSDK runtime; call Start to connect.
func newWorker(mgr *Manager, account *Account) *Worker {
	w := &Worker{
		mgr:       mgr,
		id:        account.ID,
		account:   cloneAccount(account),
		state:     StateWaitingCode,
		startedAt: time.Now(),
		logs:      []logx.Entry{},
	}
	tsdkCfg := mgr.tsdkConfigFor(account.ID)
	tsdkCfg.Logger = w.newLogger("tsdk")
	w.tsdk = tsdk.New(tsdkCfg)
	return w
}

// newLogger returns a component logger whose meaningful entries also land in this worker's log
// ring. Debug traces, TSDK runtime warnings, and probe setup chatter stay out of the console so
// only real operations and actionable warnings are shown.
func (w *Worker) newLogger(tag string) *logx.Logger {
	return logx.NewWithSink(tag, func(entry logx.Entry) {
		if isNoisyLog(entry) {
			return
		}
		w.mu.Lock()
		w.logs = append(w.logs, entry)
		if len(w.logs) > workerLogLimit {
			w.logs = append([]logx.Entry(nil), w.logs[len(w.logs)-workerLogLimit:]...)
		}
		w.mu.Unlock()
	})
}

// Start connects the account when enabled and has a login code, otherwise parks in waiting_code
// or disabled. It never blocks the caller; connection setup runs on its own goroutine.
func (w *Worker) Start() {
	w.mu.Lock()
	if w.closed || w.stopping {
		w.mu.Unlock()
		return
	}
	if !w.account.Enabled {
		w.state = StateDisabled
		w.mu.Unlock()
		return
	}
	code := w.account.Code
	w.mu.Unlock()
	if strings.TrimSpace(code) == "" {
		w.setWaiting("还没有登录 code，请更新登录 code")
		return
	}
	go w.connectWith(code)
}

// Stop permanently tears the worker down: cancels timers, stops automation, closes the socket,
// and destroys the TSDK runtime. Disabled accounts are stopped and recreated on re-enable.
func (w *Worker) Stop() {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.stopping = true
	w.closed = true
	if w.reconnectTimer != nil {
		w.reconnectTimer.Stop()
		w.reconnectTimer = nil
	}
	w.mu.Unlock()
	w.stopAutomation()
	w.closeClient("账号已停用")
	w.tsdk.Destroy()
	w.mu.Lock()
	w.state = StateDisabled
	w.client = nil
	w.mu.Unlock()
}

// UpdateAccount applies new settings (strategy, feature toggles) and restarts the automation loop
// on the live client so changes take effect without reconnecting the gateway session.
func (w *Worker) UpdateAccount(account *Account) {
	w.mu.Lock()
	w.account = cloneAccount(account)
	client := w.client
	w.mu.Unlock()
	if client != nil && client.IsConnected() {
		w.stopAutomation()
		w.startAutomation(client)
	}
}

// isStopped reports whether the worker is tearing down or already closed.
func (w *Worker) isStopped() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stopping || w.closed
}

// clearTimer cancels any pending reconnect attempt.
func (w *Worker) clearTimer() {
	w.mu.Lock()
	if w.reconnectTimer != nil {
		w.reconnectTimer.Stop()
		w.reconnectTimer = nil
	}
	w.mu.Unlock()
}

// stopAutomation detaches and stops the patrol loop without holding the worker lock while
// waiting, because the patrol goroutine's snapshot callback acquires the same lock.
func (w *Worker) stopAutomation() {
	w.mu.Lock()
	auto := w.automation
	w.automation = nil
	w.mu.Unlock()
	if auto != nil {
		auto.Stop()
	}
}

// closeClient intentionally closes the current gateway client without firing onClose callbacks.
func (w *Worker) closeClient(reason string) {
	w.mu.Lock()
	client := w.client
	w.client = nil
	w.mu.Unlock()
	if client != nil {
		client.SetOnClose(nil)
		client.SetOnLands(nil)
		client.Close(reason)
	}
}

// notifyLands forwards a LandsNotify push to the current automation loop.
func (w *Worker) notifyLands() {
	w.mu.Lock()
	auto := w.automation
	w.mu.Unlock()
	if auto != nil {
		auto.NotifyLandsChanged()
	}
}

// setWaiting parks the worker until a fresh code is submitted or scanned.
func (w *Worker) setWaiting(message string) {
	w.clearTimer()
	w.stopAutomation()
	w.closeClient("等待新 code")
	w.mu.Lock()
	w.state = StateWaitingCode
	if message != "" {
		w.lastError = message
	}
	w.mu.Unlock()
	if message != "" {
		w.newLogger("server").Warnf("%s", message)
	}
	if w.mgr != nil {
		w.mgr.maybeAutoRefreshCode(w.id)
	}
}

// connectWith dials the gateway with code and starts automation on success.
// A 400 handshake means the QQ code is invalid or expired and parks the worker in waiting_code;
// transient failures before a session is established use the reconnect ladder with the same
// code while it may still be valid. connMu serializes attempts, and codeGen invalidates
// reconnect timers scheduled for a superseded code.
func (w *Worker) connectWith(code string) bool {
	w.connMu.Lock()
	defer w.connMu.Unlock()
	if w.isStopped() {
		return false
	}
	w.clearTimer()
	w.stopAutomation()
	w.closeClient("重新连接")
	w.mu.Lock()
	if w.stopping || w.closed {
		w.mu.Unlock()
		return false
	}
	w.state = StateConnecting
	w.currentCode = code
	w.codeGen++
	w.mu.Unlock()

	client := gateway.NewClient(w.mgr.gatewayConfigFor(w.newLogger("network")), w.tsdk)
	client.SetOnClose(func(reason string) { w.handleClientClose(client, reason) })
	client.SetOnLands(func(_ []*pb.LandInfo) { w.notifyLands() })
	if err := client.Connect(code); err != nil {
		client.SetOnClose(nil)
		client.SetOnLands(nil)
		client.Close("连接失败")
		w.handleConnectFailure(err)
		return false
	}
	// PlayerLogin does not include coupon/goldBean balances; seed them from the bag snapshot
	// once after login so the console shows real values before the first ItemNotify arrives.
	if bag, berr := farm.GetBag(client); berr == nil && bag != nil {
		client.ApplyBagBalances(bag.GetItemBag())
	}

	w.mu.Lock()
	if w.stopping || w.closed {
		w.mu.Unlock()
		client.SetOnClose(nil)
		client.SetOnLands(nil)
		client.Close("账号已停用")
		return false
	}
	w.client = client
	w.reconnectAttempt = 0
	w.lastError = ""
	w.state = StateRunning
	w.lastConnectedAt = time.Now()
	if w.account != nil {
		w.account.Code = code
		w.account.CodeUpdatedAt = time.Now()
	}
	account := cloneAccount(w.account)
	w.mu.Unlock()

	state := client.State()
	if state.Name != "" {
		w.mu.Lock()
		if w.account != nil {
			w.account.Name = state.Name
		}
		w.mu.Unlock()
	}
	w.newLogger("server").Infof("服务已就绪：%s (Lv%d)，自动循环已启动", state.Name, state.Level)
	w.mgr.onWorkerConnected(account.ID, code, state)
	w.startAutomation(client)
	return true
}

// handleConnectFailure classifies a failed connect as invalid code (400) or transient failure.
func (w *Worker) handleConnectFailure(err error) {
	message := err.Error()
	if strings.Contains(message, "400") {
		w.setWaiting("登录 code 已失效（" + message + "），请重新获取登录 code")
		return
	}
	w.mu.Lock()
	w.lastError = "连接失败：" + message
	w.mu.Unlock()
	w.newLogger("server").Warnf("连接失败：%s", message)
	w.scheduleReconnect()
}

// scheduleReconnect arms the next ladder attempt or parks in waiting_code once it is exhausted.
func (w *Worker) scheduleReconnect() {
	w.clearTimer()
	w.stopAutomation()
	ladder := w.mgr.cfg.ReconnectLadder
	if len(ladder) == 0 {
		ladder = []time.Duration{10 * time.Second, 30 * time.Second, 90 * time.Second, 300 * time.Second}
	}
	w.mu.Lock()
	if w.stopping || w.closed {
		w.mu.Unlock()
		return
	}
	code := w.currentCode
	if code == "" {
		w.mu.Unlock()
		w.setWaiting("没有可用的登录 code，请重新获取登录 code")
		return
	}
	if w.reconnectAttempt >= len(ladder) {
		w.mu.Unlock()
		w.setWaiting("多次重连失败，登录 code 可能已过期，请重新获取登录 code")
		return
	}
	delay := ladder[w.reconnectAttempt]
	w.reconnectAttempt++
	attempt := w.reconnectAttempt
	gen := w.codeGen
	w.state = StateReconnecting
	w.reconnectTimer = time.AfterFunc(delay, func() {
		w.mu.Lock()
		valid := !w.stopping && !w.closed && w.codeGen == gen
		w.mu.Unlock()
		if valid {
			w.connectWith(code)
		}
	})
	w.mu.Unlock()
	w.newLogger("server").Infof("%d 秒后尝试重连（第 %d/%d 次）", int(delay.Seconds()), attempt, len(ladder))
}

// handleClientClose reacts to an unexpected drop of the active session. QQ login codes expire
// within a couple of minutes and cannot be reused to resume a dropped session, so retrying the
// reconnect ladder with the old code only produces HTTP 400 noise; park in waiting_code and ask
// for a fresh scan instead.
func (w *Worker) handleClientClose(client *gateway.Client, reason string) {
	w.mu.Lock()
	if w.client != client || w.stopping || w.closed {
		w.mu.Unlock()
		return
	}
	w.client = nil
	w.mu.Unlock()
	w.stopAutomation()
	message := fmt.Sprintf("连接已断开（%s），旧登录 code 已失效，请重新获取登录 code", reason)
	w.setWaiting(message)
}

// startAutomation builds and starts the patrol loop from the account's current settings.
func (w *Worker) startAutomation(client *gateway.Client) {
	w.stopAutomation()
	w.mu.Lock()
	account := cloneAccount(w.account)
	w.mu.Unlock()

	opts := farm.DefaultOptions()
	if account.Strategy != "" {
		opts.Strategy = account.Strategy
	}
	opts.DoCare = account.Options.DoCare
	opts.DoHarvest = account.Options.DoHarvest
	opts.DoRemove = account.Options.DoRemove
	opts.DoPlant = account.Options.DoPlant
	opts.DoBuy = account.Options.DoBuy
	opts.DoFertilize = account.Options.DoFertilize
	opts.DoFriendHelp = account.Options.DoFriendHelp
	opts.DoSteal = account.Options.DoSteal
	opts.DoMischief = account.Options.DoMischief
	opts.DoActivitySeed = account.Options.DoActivitySeed
	opts.DoRanchCollect = account.Options.DoRanchCollect
	opts.DoRanchClean = account.Options.DoRanchClean
	opts.DoRanchProduce = account.Options.DoRanchProduce
	opts.DoRanchHarvest = account.Options.DoRanchHarvest
	opts.DoRanchRestock = account.Options.DoRanchRestock
	opts.DoRanchGrass = account.Options.DoRanchGrass
	opts.DoRanchCans = account.Options.DoRanchCans
	opts.DoRanchFeed = account.Options.DoRanchFeed
	opts.DoQingmeiWine = account.Options.DoQingmeiWine
	opts.DoTravel = account.Options.DoTravel
	opts.DoFarmTasks = account.Options.DoFarmTasks
	opts.DoRanchTasks = account.Options.DoRanchTasks
	opts.DoRestaurantClean = account.Options.DoRestaurantClean
	opts.DoRestaurantOrders = account.Options.DoRestaurantOrders
	opts.DoRestaurantRestock = account.Options.DoRestaurantRestock
	opts.DoRestaurantPlace = account.Options.DoRestaurantPlace
	opts.DoRestaurantStaff = account.Options.DoRestaurantStaff
	opts.DoRestaurantTasks = account.Options.DoRestaurantTasks
	opts.DoRestaurantGifts = account.Options.DoRestaurantGifts
	opts.DoFarmSell = account.Options.DoFarmSell
	opts.DoRanchSell = account.Options.DoRanchSell
	opts.DoRestaurantSell = account.Options.DoRestaurantSell
	opts.DoLandUnlock = account.Options.DoLandUnlock
	opts.DoLandUpgrade = account.Options.DoLandUpgrade
	opts.DoDailyShare = account.Options.DoDailyShare
	opts.DoRanchShare = account.Options.DoRanchShare
	opts.DoShareReward = account.Options.DoShareReward
	opts.DoRanchUpgrade = account.Options.DoRanchUpgrade
	opts.DoRestaurantResearch = account.Options.DoRestaurantResearch
	opts.DoRestaurantHire = account.Options.DoRestaurantHire
	opts.DoRestaurantStudy = account.Options.DoRestaurantStudy
	opts.DoRestaurantDecor = account.Options.DoRestaurantDecor
	opts.DoRestaurantActivity = account.Options.DoRestaurantActivity
	opts.Paused = account.Paused
	opts.FriendGIDs = append([]int64(nil), account.FriendGIDs...)
	opts.OnFriendGIDs = func(gids []int64) { w.mgr.onFriendGIDs(account.ID, gids) }
	if w.mgr.cfg.PatrolInterval > 0 {
		opts.Interval = w.mgr.cfg.PatrolInterval
	}
	if w.mgr.cfg.PatrolJitter >= 0 {
		opts.Jitter = w.mgr.cfg.PatrolJitter
	}
	opts.Logger = w.newLogger("auto")
	accountID := account.ID
	opts.OnSnapshot = func(snapshot *farm.Snapshot) {
		w.mu.Lock()
		w.snapshot = snapshot
		w.lastPatrolAt = time.Now()
		w.mu.Unlock()
		w.mgr.saveSnapshot(accountID, snapshot)
	}
	auto := farm.NewAutomation(client, w.mgr.gamecfg, opts)
	w.mu.Lock()
	if w.stopping || w.closed || w.client != client {
		w.mu.Unlock()
		return
	}
	w.automation = auto
	w.mu.Unlock()
	auto.Start()
}

// SubmitCode validates a candidate login code on a throwaway TSDK runtime and gateway client,
// then swaps the worker onto it. Validation runs first so an invalid code can never interrupt a
// healthy running session.
func (w *Worker) SubmitCode(code string) error {
	code = strings.TrimSpace(code)
	if len(code) < 8 {
		return errors.New("登录 code 格式不正确")
	}
	w.submitMu.Lock()
	defer w.submitMu.Unlock()
	w.newLogger("server").Infof("验证新的登录 code：%s…", code[:8])

	probeTsdkCfg := w.mgr.tsdkConfigFor(w.id)
	probeTsdkCfg.Logger = w.newLogger("probe")
	probeTsdk := tsdk.New(probeTsdkCfg)
	probe := gateway.NewClient(w.mgr.gatewayConfigFor(w.newLogger("probe")), probeTsdk)
	if err := probe.Connect(code); err != nil {
		probe.Close("验证结束")
		probeTsdk.Destroy()
		return fmt.Errorf("登录 code 验证失败：%w", err)
	}
	probe.Close("验证完成")
	probeTsdk.Destroy()

	if !w.connectWith(code) {
		w.mu.Lock()
		message := w.lastError
		w.mu.Unlock()
		if message == "" {
			message = "使用新 code 连接失败"
		}
		return errors.New(message)
	}
	return nil
}

// RedeemGiftCode redeems one gift code on the account's live connection and fills reward names.
func (w *Worker) RedeemGiftCode(code string) (*farm.GiftCodeResult, error) {
	w.mu.Lock()
	client := w.client
	w.mu.Unlock()
	if client == nil || !client.IsConnected() {
		return nil, errors.New("账号当前未连接")
	}
	result, err := farm.RedeemGiftCode(client, code)
	if err != nil {
		return nil, err
	}
	for i := range result.Rewards {
		if name := w.mgr.gamecfg.ItemName(result.Rewards[i].ID); name != "" {
			result.Rewards[i].Name = name
		}
	}
	return result, nil
}

// ProbeMall reads selected mall slots on the live client for diagnostics.
func (w *Worker) ProbeMall(slots []int32) ([]string, error) {
	w.mu.Lock()
	client := w.client
	w.mu.Unlock()
	if client == nil || !client.IsConnected() {
		return nil, errors.New("账号当前未连接")
	}
	return farm.ProbeMallSlots(client, slots), nil
}

// ProbeCommerce gathers extra mall scene and ShopService diagnostics on the live client.
func (w *Worker) ProbeCommerce() ([]string, error) {
	w.mu.Lock()
	client := w.client
	w.mu.Unlock()
	if client == nil || !client.IsConnected() {
		return nil, errors.New("账号当前未连接")
	}
	lines := []string{}
	lines = append(lines, farm.ProbeMallRaw(client, 5, false, 1)...)
	lines = append(lines, farm.ProbeMallRaw(client, 5, true, 1)...)
	lines = append(lines, farm.ProbeMallScenes(client)...)
	lines = append(lines, farm.ProbeShops(client)...)
	return lines, nil
}

// ProbeActivities dumps active activity metadata and raw QingMei query replies.
func (w *Worker) ProbeActivities() ([]string, error) {
	w.mu.Lock()
	client := w.client
	w.mu.Unlock()
	if client == nil || !client.IsConnected() {
		return nil, errors.New("账号当前未连接")
	}
	return farm.ProbeActivities(client), nil
}

// ProbeMallScene reads mall slots under an explicit scene id.
func (w *Worker) ProbeMallScene(slots []int32, sceneID int32) ([]string, error) {
	w.mu.Lock()
	client := w.client
	w.mu.Unlock()
	if client == nil || !client.IsConnected() {
		return nil, errors.New("账号当前未连接")
	}
	return farm.ProbeMallScene(client, slots, sceneID), nil
}

// Status builds the dashboard view of this account. The caller supplies the manager's latest
// account record so enabled/strategy changes are reflected even before the worker restarts.
func (w *Worker) Status(account *Account) AccountStatus {
	w.mu.Lock()
	state := w.state
	var user *gateway.UserState
	client := w.client
	if client != nil && client.IsConnected() {
		st := client.State()
		user = &st
	}
	auto := w.automation
	snapshot := w.snapshot
	lastError := w.lastError
	reconnectAttempt := w.reconnectAttempt
	lastPatrolAt := w.lastPatrolAt
	logs := append([]logx.Entry{}, w.logs...)
	baseline := w.today
	connectedAt := w.lastConnectedAt
	w.mu.Unlock()

	now := time.Now()
	nowSec := now.Unix()
	if client != nil {
		nowSec = client.ServerNowSec()
	}

	status := AccountStatus{
		ID: account.ID, UIN: account.UIN, Name: account.Name, Label: account.Label,
		Enabled: account.Enabled, Strategy: account.Strategy, Options: account.Options,
		State: state, User: user, LastError: lastError, ReconnectAttempt: reconnectAttempt,
		Paused: account.Paused, Logs: logs,
	}
	if !account.CodeUpdatedAt.IsZero() {
		t := account.CodeUpdatedAt
		status.CodeUpdatedAt = &t
	}
	if !lastPatrolAt.IsZero() {
		t := lastPatrolAt
		status.LastPatrolAt = &t
	}
	if auto != nil {
		status.Automation = AutomationStatus{
			Running:     auto.Running(),
			PatrolCount: auto.PatrolCount(),
			Strategy:    account.Strategy,
			Activities:  auto.ActiveActivities(),
		}
		status.Ranch = auto.RanchStatus()
		status.Restaurant = auto.RestaurantStatus()
	} else {
		status.Automation = AutomationStatus{Running: false, Strategy: account.Strategy}
	}
	if snapshot != nil {
		analysis := &farm.Analysis{
			NowSec: nowSec, Harvestable: snapshot.Summary.Harvestable, NeedWater: snapshot.Summary.NeedWater,
			NeedWeed: snapshot.Summary.NeedWeed, NeedBug: snapshot.Summary.NeedBug, Dead: snapshot.Summary.Dead,
			Empty: snapshot.Summary.Empty, Growing: snapshot.Summary.Growing, Locked: snapshot.Summary.Locked,
			Details: snapshot.Details,
		}
		savedAt := snapshot.SavedAt
		status.Farm = &FarmStatus{
			Summary: analysis.Summary(), Buckets: snapshot.Summary,
			NextMature: analysis.NextMature(nowSec), Details: snapshot.Details,
			NowSec: nowSec, SavedAt: &savedAt,
		}
	}

	foodCoin := int64(0)
	if status.Restaurant != nil {
		foodCoin = status.Restaurant.Coin
	}
	status.Today = buildToday(logs, &baseline, user, foodCoin, now)
	status.Attention = buildAttention(logs, lastError, now, connectedAt)
	status.Health = buildHealth(state, account.Paused, lastError, len(status.Attention), status.Automation.PatrolCount, lastPatrolAt, now)
	var nextMature *farm.NextMature
	if status.Farm != nil {
		nextMature = status.Farm.NextMature
	}
	status.NextEvents = buildNextEvents(nowSec, nextMature, status.Ranch, status.Restaurant, status.Automation.Activities)
	status.Events = buildEvents(logs)

	// Keep the worker's account snapshot in sync with manager-owned metadata like UIN/Name.
	w.mu.Lock()
	w.today = baseline
	if w.account != nil {
		if account.UIN != "" {
			w.account.UIN = account.UIN
		}
		if account.Name != "" {
			w.account.Name = account.Name
		}
		if account.Label != "" {
			w.account.Label = account.Label
		}
	}
	w.mu.Unlock()
	return status
}

// snapshotPath returns the per-account state snapshot path.
func snapshotPath(dataDir, accountID string) string {
	return filepath.Join(dataDir, "accounts", accountID, "state.json")
}
