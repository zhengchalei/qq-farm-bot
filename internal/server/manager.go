package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"qqfarm/internal/farm"
	"qqfarm/internal/gamecfg"
	"qqfarm/internal/gateway"
	"qqfarm/internal/logx"
	"qqfarm/internal/napcat"
	"qqfarm/internal/tsdk"
)

// Config holds daemon-level settings shared by every account worker.
type Config struct {
	DataDir         string
	GameConfigDir   string
	TSdkWasmPath    string
	TSdkVersion     string
	TSdkSHA256      string
	TSdkAppID       string
	TSdkGameID      uint32
	ReconnectLadder []time.Duration
	ConnectTimeout  time.Duration
	PatrolInterval  time.Duration
	PatrolJitter    time.Duration
	// NapCat is injectable for tests; nil creates a production client using environment config.
	NapCat *napcat.Client
}

// defaultLadder is the reconnect delay ladder used when Config leaves it empty.
var defaultLadder = []time.Duration{10 * time.Second, 30 * time.Second, 90 * time.Second, 300 * time.Second}

// validStrategies lists the seed selection strategies accepted by the API.
var validStrategies = map[string]bool{"highest": true, "exp": true, "bag": true, "lowest": true}

// napcatTaskState tracks bookkeeping for one QR scan task started by the console.
type napcatTaskState struct {
	AccountID       string
	Finalizing      bool
	Done            bool
	Failed          string
	Cancelled       bool
	At              time.Time
	ResultAccountID string
}

// NapcatPoll is the API response for polling one NapCat scan task.
type NapcatPoll struct {
	napcat.PublicTask
	Message   string `json:"message,omitempty"`
	AccountID string `json:"accountId,omitempty"`
}

// ConfigStatus exposes data-driven tables and protocol versions so operators can see what loaded.
type ConfigStatus struct {
	ClientVersion string        `json:"clientVersion"`
	TSdkVersion   string        `json:"tsdkVersion"`
	GameConfig    gamecfg.Stats `json:"gameConfig"`
}

// StatusResponse is the payload of GET /api/status.
type StatusResponse struct {
	Accounts  []AccountStatus   `json:"accounts"`
	Napcat    napcat.Capability `json:"napcat"`
	Config    ConfigStatus      `json:"config"`
	UptimeSec int64             `json:"uptimeSec"`
	Logs      []logx.Entry      `json:"logs"`
}

// AccountPatch carries optional account settings updates from the console.
type AccountPatch struct {
	Enabled  *bool
	Strategy *string
	Label    *string
	UIN      *string
	Options  *AccountOptions
	Paused   *bool
}

// Manager owns persisted accounts, their workers, game tables, NapCat tasks, and global logs.
type Manager struct {
	cfg     Config
	logger  *logx.Logger
	gamecfg *gamecfg.Store
	napcat  *napcat.Client

	mu       sync.Mutex
	accounts map[string]*Account
	order    []string
	workers  map[string]*Worker
	stopped  bool

	taskMu sync.Mutex
	tasks  map[string]*napcatTaskState

	// autoRefreshLast throttles fresh-code fetches from the persistent NapCat session.
	autoRefreshMu   sync.Mutex
	autoRefreshLast map[string]time.Time

	logsMu sync.RWMutex
	logs   []logx.Entry

	startedAt time.Time
	unlisten  func()
	// stopCh is closed by Stop to end background helpers such as the NapCat idle guard.
	stopCh chan struct{}
}

// legacyUnused fields kept out of the struct; accountsFile is the persisted store envelope.
type accountsFile struct {
	Accounts []*Account `json:"accounts"`
}

// NewManager loads game tables and persisted accounts, creating (but not starting) workers.
func NewManager(cfg Config) (*Manager, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("data dir is required")
	}
	if cfg.GameConfigDir == "" {
		return nil, errors.New("game config dir is required")
	}
	store, err := gamecfg.NewStore(cfg.GameConfigDir)
	if err != nil {
		return nil, fmt.Errorf("load game config: %w", err)
	}
	var createdDirs []string
	m := &Manager{
		cfg:       cfg,
		logger:    logx.New("server"),
		gamecfg:   store,
		napcat:    cfg.NapCat,
		accounts:  map[string]*Account{},
		workers:   map[string]*Worker{},
		tasks:     map[string]*napcatTaskState{},
		logs:      []logx.Entry{},
		startedAt: time.Now(),
		stopCh:    make(chan struct{}),
	}
	if m.napcat == nil {
		m.napcat = napcat.New(logx.New("napcat"), nil, napcat.Config{})
	}
	for _, dir := range []string{cfg.DataDir, filepath.Join(cfg.DataDir, "tsdk"), filepath.Join(cfg.DataDir, "accounts")} {
		createdDirs = append(createdDirs, dir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create data dir %s: %w", dir, err)
		}
	}
	if err := m.loadAccounts(); err != nil {
		return nil, err
	}
	return m, nil
}

// accountsPath returns the persisted accounts file path.
func (m *Manager) accountsPath() string {
	return filepath.Join(m.cfg.DataDir, "accounts.json")
}

// loadAccounts reads data/accounts.json and creates a worker for every account.
func (m *Manager) loadAccounts() error {
	data, err := os.ReadFile(m.accountsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read accounts.json: %w", err)
	}
	var file accountsFile
	if err := json.Unmarshal(data, &file); err != nil {
		return fmt.Errorf("parse accounts.json: %w", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, account := range file.Accounts {
		if account == nil || account.ID == "" {
			continue
		}
		normalizeAccount(account)
		if _, exists := m.accounts[account.ID]; exists {
			continue
		}
		m.accounts[account.ID] = account
		m.order = append(m.order, account.ID)
		m.workers[account.ID] = newWorker(m, account)
	}
	return nil
}

// normalizeAccount fills defaults for missing fields in persisted or newly created accounts.
func normalizeAccount(account *Account) {
	if account.Platform == "" {
		account.Platform = "qq"
	}
	if account.Strategy == "" || !validStrategies[account.Strategy] {
		account.Strategy = "highest"
	}
	if account.ID == "" {
		account.ID = newAccountID("")
	}
	if account.OptionsVersion < 2 {
		// Version 1 accounts predate friend automation: enable friend help by default while
		// keeping stealing opt-in; bumping the version makes later explicit choices stick.
		account.Options.DoFriendHelp = true
		if account.OptionsVersion == 0 && !account.Options.DoCare && !account.Options.DoHarvest && !account.Options.DoPlant {
			account.Options = DefaultAccountOptions()
		}
		account.OptionsVersion = 2
	}
	if account.OptionsVersion < 3 {
		// Version 2 accounts predate activity seed automation: enable daily activity seed
		// claiming and priority planting by default, then let console edits persist.
		account.Options.DoActivitySeed = true
		account.OptionsVersion = 3
	}
	if account.OptionsVersion < 4 {
		// Version 3 accounts predate ranch automation: enable the safe self-ranch chores
		// (collect, clean, produce, harvest) by default.
		account.Options.DoRanch = true
		account.OptionsVersion = 4
	}
	if account.OptionsVersion < 5 {
		// Version 4 accounts predate QingMei wine automation: brew, share-double and sell
		// harvested Qingmei fruit by default while the activity runs.
		account.Options.DoQingmeiWine = true
		account.OptionsVersion = 5
	}
	if account.OptionsVersion < 6 {
		// Version 5 accounts predate friend mischief automation: enable auto PutInsects and
		// PutWeeds on eligible friend crops within the server daily limits.
		account.Options.DoMischief = true
		account.OptionsVersion = 6
	}
	if account.OptionsVersion < 7 {
		// Version 6 accounts predate pet-travel automation: enable the dog-travel loop that
		// claims rewards and fills food/toy slots before departing.
		account.Options.DoTravel = true
		account.OptionsVersion = 7
	}
	if account.OptionsVersion < 8 {
		// Version 7 accounts predate daily task automation: enable farm/ranch task reward
		// claims and farm activity chest rewards by default.
		account.Options.DoTasks = true
		account.OptionsVersion = 8
	}
	if account.OptionsVersion < 9 {
		// Version 8 accounts used one shared DoTasks switch for farm and ranch; split it into
		// independent farm/ranch toggles while preserving the previous choice.
		account.Options.DoFarmTasks = account.Options.DoTasks
		account.Options.DoRanchTasks = account.Options.DoTasks
		account.OptionsVersion = 9
	}
	if account.OptionsVersion < 10 {
		// Version 9 accounts used one DoRanch master switch; split it into granular ranch chore
		// toggles while preserving the previous choice.
		legacy := account.Options.DoRanch
		account.Options.DoRanchCollect = legacy
		account.Options.DoRanchClean = legacy
		account.Options.DoRanchProduce = legacy
		account.Options.DoRanchHarvest = legacy
		account.Options.DoRanchRestock = legacy
		account.Options.DoRanchGrass = legacy
		account.Options.DoRanchCans = legacy
		account.Options.DoRanchFeed = legacy
		account.Options.DoRanch = false
		account.OptionsVersion = 10
	}
	if account.OptionsVersion < 11 {
		// Version 10 accounts predate QQ餐厅 automation: enable the restaurant chore switches.
		account.Options.DoRestaurantClean = true
		account.Options.DoRestaurantOrders = true
		account.Options.DoRestaurantRestock = true
		account.Options.DoRestaurantPlace = true
		account.Options.DoRestaurantStaff = true
		account.Options.DoRestaurantTasks = true
		account.Options.DoRestaurantGifts = true
		account.OptionsVersion = 11
	}
	if account.OptionsVersion < 12 {
		// Version 11 accounts predate bag auto-selling in the farm/ranch/restaurant scenes.
		account.Options.DoFarmSell = true
		account.Options.DoRanchSell = true
		account.Options.DoRestaurantSell = true
		account.OptionsVersion = 12
	}
	if account.OptionsVersion < 13 {
		// Version 12 accounts predate land management, daily share rewards, ranch upgrades
		// and restaurant recipe research. Enable them by default; explicit edits persist.
		account.Options.DoLandUnlock = true
		account.Options.DoLandUpgrade = true
		account.Options.DoDailyShare = true
		account.Options.DoRanchShare = true
		account.Options.DoShareReward = true
		account.Options.DoRanchUpgrade = true
		account.Options.DoRestaurantResearch = true
		account.OptionsVersion = 13
	}
	if account.OptionsVersion < 14 {
		// Version 13 accounts predate restaurant advanced automation: enable staff hiring,
		// study, decor/takeout item use and restaurant activity reward claims by default.
		account.Options.DoRestaurantHire = true
		account.Options.DoRestaurantStudy = true
		account.Options.DoRestaurantDecor = true
		account.Options.DoRestaurantActivity = true
		account.OptionsVersion = 14
	}
	if account.CreatedAt.IsZero() {
		account.CreatedAt = time.Now()
	}
}

// newAccountID builds a stable account id, preferring acc_<uin> when the QQ uin is known.
func newAccountID(uin string) string {
	if uin != "" {
		return "acc_" + uin
	}
	return "acc_" + gateway.RandomID(6)
}

// persistLocked writes the account list atomically; caller must hold m.mu.
func (m *Manager) persistLocked() error {
	file := accountsFile{Accounts: make([]*Account, 0, len(m.order))}
	for _, id := range m.order {
		if a, ok := m.accounts[id]; ok {
			file.Accounts = append(file.Accounts, a)
		}
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	path := m.accountsPath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// tsdkConfigFor builds the per-account TSDK runtime configuration.
func (m *Manager) tsdkConfigFor(accountID string) tsdk.Config {
	return tsdk.Config{
		WasmPath: m.cfg.TSdkWasmPath,
		Version:  m.cfg.TSdkVersion,
		SHA256:   m.cfg.TSdkSHA256,
		AppID:    m.cfg.TSdkAppID,
		GameID:   m.cfg.TSdkGameID,
		AppKey:   "0",
		DataDir:  filepath.Join(m.cfg.DataDir, "tsdk", accountID),
	}
}

// gatewayConfigFor builds a gateway client config with the supplied logger.
func (m *Manager) gatewayConfigFor(logger *logx.Logger) gateway.Config {
	return gateway.Config{Logger: logger}.Normalized()
}

// Start registers the global log ring and starts every enabled account worker.
func (m *Manager) Start() {
	m.unlisten = logx.AddListener(func(entry logx.Entry) {
		// The page only shows meaningful operations and actionable warnings.
		if isNoisyLog(entry) {
			return
		}
		m.logsMu.Lock()
		m.logs = append(m.logs, entry)
		if len(m.logs) > 200 {
			m.logs = append([]logx.Entry(nil), m.logs[len(m.logs)-200:]...)
		}
		m.logsMu.Unlock()
	})
	m.mu.Lock()
	workers := make([]*Worker, 0, len(m.workers))
	for _, id := range m.order {
		if w := m.workers[id]; w != nil {
			workers = append(workers, w)
		}
	}
	m.mu.Unlock()
	for _, w := range workers {
		w.Start()
	}
	if m.napcat != nil && m.napcat.Capability().Configured {
		go m.idleNapcatGuard()
	}
}

// autoCodeRefreshCooldown limits how often an account may ask the persistent NapCat session
// for a fresh login code while parked in waiting_code.
const autoCodeRefreshCooldown = 45 * time.Second

// maybeAutoRefreshCode triggers an asynchronous fresh-code fetch from the persistent NapCat
// session when an account is parked in waiting_code. It only acts when NAPCAT_KEEP_LOGIN is on,
// so normal deployments keep the existing "log in again after disconnect" behavior.
func (m *Manager) maybeAutoRefreshCode(accountID string) {
	if m.napcat == nil || !m.napcat.KeepLogin() {
		return
	}
	m.autoRefreshMu.Lock()
	if m.autoRefreshLast == nil {
		m.autoRefreshLast = map[string]time.Time{}
	}
	if last, ok := m.autoRefreshLast[accountID]; ok && time.Since(last) < autoCodeRefreshCooldown {
		m.autoRefreshMu.Unlock()
		return
	}
	m.autoRefreshLast[accountID] = time.Now()
	m.autoRefreshMu.Unlock()

	go func() {
		m.mu.Lock()
		account, ok := m.accounts[accountID]
		worker := m.workers[accountID]
		enabled := ok && account.Enabled
		uin := ""
		if ok {
			uin = account.UIN
		}
		m.mu.Unlock()
		if !enabled || worker == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		result, err := m.napcat.FetchCodeFromSession(ctx, uin)
		if err != nil {
			m.logger.Debugf("自动续期 code 跳过：%v", err)
			return
		}
		logger := worker.newLogger("server")
		logger.Infof("NapCat 常驻登录，自动获取新的登录 code…")
		if err := worker.SubmitCode(result.Code); err != nil {
			logger.Warnf("自动续期 code 失败：%v", err)
		}
	}()
}

// idleNapcatGuard logs out any NapCat QQ session left behind when no scan task is active.
// The guard runs first shortly after startup and then every 30 seconds; napcat.EnsureLoggedOut
// itself skips while a scan task is active so a QR flow in progress is never interrupted.
func (m *Manager) idleNapcatGuard() {
	timer := time.NewTimer(12 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-timer.C:
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			loggedOut, err := m.napcat.EnsureLoggedOut(ctx)
			cancel()
			if err != nil {
				m.logger.Debugf("NapCat 空闲注销检查失败：%v", err)
			} else if loggedOut {
				m.logger.Infof("已自动退出 NapCat 的临时 QQ 登录，释放会话")
			}
			timer.Reset(30 * time.Second)
		}
	}
}

// Stop tears down every worker, saves accounts, and disposes optional legacy NapCat state.
func (m *Manager) Stop() {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return
	}
	m.stopped = true
	close(m.stopCh)
	workers := make([]*Worker, 0, len(m.workers))
	for _, w := range m.workers {
		workers = append(workers, w)
	}
	m.mu.Unlock()
	if m.unlisten != nil {
		m.unlisten()
	}
	for _, w := range workers {
		w.Stop()
	}
	m.mu.Lock()
	_ = m.persistLocked()
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m.napcat.Dispose(ctx)
}

// onWorkerConnected persists the verified code and profile reported by a fresh login.
func (m *Manager) onWorkerConnected(accountID, code string, state gateway.UserState) {
	m.mu.Lock()
	account, ok := m.accounts[accountID]
	if ok {
		account.Code = code
		account.CodeUpdatedAt = time.Now()
		if state.Name != "" {
			account.Name = state.Name
		}
		if err := m.persistLocked(); err != nil {
			m.logger.Warnf("保存账号失败：%v", err)
		}
	}
	worker := m.workers[accountID]
	m.mu.Unlock()
	if ok && worker != nil {
		worker.mu.Lock()
		if worker.account != nil {
			worker.account.Code = code
			worker.account.CodeUpdatedAt = account.CodeUpdatedAt
			if state.Name != "" {
				worker.account.Name = state.Name
			}
		}
		worker.mu.Unlock()
	}
}

// onFriendGIDs persists friend GIDs discovered from visitor records so restarts keep the roster.
func (m *Manager) onFriendGIDs(accountID string, gids []int64) {
	m.mu.Lock()
	account, ok := m.accounts[accountID]
	if ok && len(gids) > 0 && !sameIDSet(account.FriendGIDs, gids) {
		account.FriendGIDs = append([]int64(nil), gids...)
		if err := m.persistLocked(); err != nil {
			m.logger.Warnf("保存好友 GID 列表失败：%v", err)
		}
	}
	worker := m.workers[accountID]
	m.mu.Unlock()
	if ok && worker != nil {
		worker.mu.Lock()
		if worker.account != nil {
			worker.account.FriendGIDs = append([]int64(nil), gids...)
		}
		worker.mu.Unlock()
	}
}

// sameIDSet reports whether two id slices contain the same set of positive ids.
func sameIDSet(a, b []int64) bool {
	set := make(map[int64]bool, len(a))
	for _, id := range a {
		set[id] = true
	}
	other := make(map[int64]bool, len(b))
	for _, id := range b {
		if set[id] {
			other[id] = true
		} else {
			return false
		}
	}
	return len(other) == len(set)
}

// saveSnapshot persists one account's observation snapshot under data/accounts/<id>/state.json.
func (m *Manager) saveSnapshot(accountID string, snapshot *farm.Snapshot) {
	path := snapshotPath(m.cfg.DataDir, accountID)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, path)
	}
}

// loadSnapshot reads a previously saved snapshot so restarts show the last known farm state.
func loadSnapshot(dataDir, accountID string) *farm.Snapshot {
	data, err := os.ReadFile(snapshotPath(dataDir, accountID))
	if err != nil {
		return nil
	}
	var snapshot farm.Snapshot
	if json.Unmarshal(data, &snapshot) != nil {
		return nil
	}
	if snapshot.SavedAt.IsZero() {
		return nil
	}
	return &snapshot
}

// Status builds the full dashboard payload across all accounts.
func (m *Manager) Status() *StatusResponse {
	m.mu.Lock()
	accounts := make([]*Account, 0, len(m.order))
	workers := make([]*Worker, 0, len(m.order))
	for _, id := range m.order {
		a, ok := m.accounts[id]
		if !ok {
			continue
		}
		accounts = append(accounts, cloneAccount(a))
		workers = append(workers, m.workers[id])
	}
	m.mu.Unlock()

	statuses := make([]AccountStatus, 0, len(accounts))
	for i, account := range accounts {
		if workers[i] == nil {
			statuses = append(statuses, AccountStatus{
				ID: account.ID, UIN: account.UIN, Name: account.Name, Label: account.Label,
				Enabled: account.Enabled, Strategy: account.Strategy, Options: account.Options,
				State: StateDisabled, Logs: []logx.Entry{},
			})
			continue
		}
		statuses = append(statuses, workers[i].Status(account))
	}
	m.logsMu.RLock()
	logs := append([]logx.Entry{}, m.logs...)
	m.logsMu.RUnlock()
	if len(logs) > 120 {
		logs = logs[len(logs)-120:]
	}
	gw := gateway.Config{}.Normalized()
	return &StatusResponse{
		Accounts: statuses,
		Napcat:   m.napcat.Capability(),
		Config: ConfigStatus{
			ClientVersion: gw.ClientVersion,
			TSdkVersion:   m.cfg.TSdkVersion,
			GameConfig:    m.gamecfg.Stats(),
		},
		UptimeSec: int64(time.Since(m.startedAt).Seconds()),
		Logs:      logs,
	}
}

// ReloadGameConfig re-reads the data-driven JSON tables without restarting the daemon.
func (m *Manager) ReloadGameConfig() error {
	if err := m.gamecfg.Reload(); err != nil {
		return err
	}
	m.logger.Infof("游戏配置表已热更新：%+v", m.gamecfg.Stats())
	return nil
}

// AddAccountManual validates a manually captured code, creates the account, and connects it.
func (m *Manager) AddAccountManual(code, label, strategy string) (*Account, error) {
	code = strings.TrimSpace(code)
	if len(code) < 8 {
		return nil, errors.New("登录 code 格式不正确")
	}
	account := &Account{
		ID:            newAccountID(""),
		Label:         strings.TrimSpace(label),
		Platform:      "qq",
		Code:          code,
		CodeUpdatedAt: time.Now(),
		Enabled:       true,
		Strategy:      strings.TrimSpace(strategy),
		Options:       DefaultAccountOptions(),
		CreatedAt:     time.Now(),
	}
	normalizeAccount(account)
	if account.UIN == "" {
		account.UIN = ""
	}
	if account.Label == "" {
		account.Label = "账号 " + account.ID[len(account.ID)-4:]
	}

	m.mu.Lock()
	worker := newWorker(m, account)
	m.accounts[account.ID] = account
	m.order = append(m.order, account.ID)
	m.workers[account.ID] = worker
	_ = m.persistLocked()
	m.mu.Unlock()

	if err := worker.SubmitCode(code); err != nil {
		m.mu.Lock()
		delete(m.accounts, account.ID)
		delete(m.workers, account.ID)
		for i, id := range m.order {
			if id == account.ID {
				m.order = append(m.order[:i], m.order[i+1:]...)
				break
			}
		}
		_ = m.persistLocked()
		m.mu.Unlock()
		worker.Stop()
		return nil, err
	}
	m.logger.Infof("已添加账号：%s（%s）", account.Label, account.ID)
	return cloneAccount(account), nil
}

// SubmitAccountCode validates and swaps the login code of an existing account, re-enabling it.
// A failed validation restores the previous code when one existed and leaves a live session alone.
func (m *Manager) SubmitAccountCode(id, code string) error {
	code = strings.TrimSpace(code)
	if len(code) < 8 {
		return errors.New("登录 code 格式不正确")
	}
	m.mu.Lock()
	account, ok := m.accounts[id]
	if !ok {
		m.mu.Unlock()
		return errors.New("账号不存在")
	}
	oldCode := account.Code
	oldUpdated := account.CodeUpdatedAt
	oldEnabled := account.Enabled
	account.Code = code
	account.CodeUpdatedAt = time.Now()
	account.Enabled = true
	worker := m.workers[id]
	if worker == nil {
		worker = newWorker(m, account)
		m.workers[id] = worker
	}
	_ = m.persistLocked()
	snapshot := cloneAccount(account)
	m.mu.Unlock()

	if err := worker.SubmitCode(code); err != nil {
		m.mu.Lock()
		if cur, ok := m.accounts[id]; ok {
			cur.Code = oldCode
			cur.CodeUpdatedAt = oldUpdated
			cur.Enabled = oldEnabled
			_ = m.persistLocked()
		}
		m.mu.Unlock()
		// Put the worker's private account copy back in sync with the restored metadata.
		worker.mu.Lock()
		if worker.account != nil {
			worker.account.Code = oldCode
			worker.account.CodeUpdatedAt = oldUpdated
			worker.account.Enabled = oldEnabled
		}
		worker.mu.Unlock()
		return err
	}
	_ = snapshot
	return nil
}

// ProbeMall queries mall slots for one account's live gateway client.
func (m *Manager) ProbeMall(id string, slots []int32) ([]string, error) {
	m.mu.Lock()
	worker := m.workers[id]
	_, ok := m.accounts[id]
	m.mu.Unlock()
	if !ok {
		return nil, errors.New("账号不存在")
	}
	if worker == nil {
		return nil, errors.New("账号尚未启动")
	}
	return worker.ProbeMall(slots)
}

// ProbeCommerce gathers mall scene and ShopService diagnostics for one account.
func (m *Manager) ProbeCommerce(id string) ([]string, error) {
	m.mu.Lock()
	worker := m.workers[id]
	_, ok := m.accounts[id]
	m.mu.Unlock()
	if !ok {
		return nil, errors.New("账号不存在")
	}
	if worker == nil {
		return nil, errors.New("账号尚未启动")
	}
	return worker.ProbeCommerce()
}

// RedeemGiftCode redeems one gift code for an account's live connection.
func (m *Manager) RedeemGiftCode(id, code string) (*farm.GiftCodeResult, error) {
	m.mu.Lock()
	worker := m.workers[id]
	_, ok := m.accounts[id]
	m.mu.Unlock()
	if !ok {
		return nil, errors.New("账号不存在")
	}
	if worker == nil {
		return nil, errors.New("账号尚未启动")
	}
	return worker.RedeemGiftCode(code)
}

// ProbeActivities dumps active activity metadata for one account.
func (m *Manager) ProbeActivities(id string) ([]string, error) {
	m.mu.Lock()
	worker := m.workers[id]
	_, ok := m.accounts[id]
	m.mu.Unlock()
	if !ok {
		return nil, errors.New("账号不存在")
	}
	if worker == nil {
		return nil, errors.New("账号尚未启动")
	}
	return worker.ProbeActivities()
}

// ProbeMallScene reads mall slots under one scene id for an account.
func (m *Manager) ProbeMallScene(id string, slots []int32, sceneID int32) ([]string, error) {
	m.mu.Lock()
	worker := m.workers[id]
	_, ok := m.accounts[id]
	m.mu.Unlock()
	if !ok {
		return nil, errors.New("账号不存在")
	}
	if worker == nil {
		return nil, errors.New("账号尚未启动")
	}
	return worker.ProbeMallScene(slots, sceneID)
}

// UpdateAccount applies strategy/feature/label/enabled changes and starts or stops the worker.
func (m *Manager) UpdateAccount(id string, patch AccountPatch) (*Account, error) {
	m.mu.Lock()
	account, ok := m.accounts[id]
	if !ok {
		m.mu.Unlock()
		return nil, errors.New("账号不存在")
	}
	oldEnabled := account.Enabled
	if patch.Strategy != nil {
		strategy := strings.TrimSpace(*patch.Strategy)
		if !validStrategies[strategy] {
			m.mu.Unlock()
			return nil, fmt.Errorf("不支持的选种策略：%s", strategy)
		}
		account.Strategy = strategy
	}
	if patch.Label != nil {
		account.Label = strings.TrimSpace(*patch.Label)
	}
	if patch.UIN != nil {
		// UIN is metadata only; the account id never changes so workers and state paths stay stable.
		account.UIN = strings.TrimSpace(*patch.UIN)
	}
	if patch.Options != nil {
		account.Options = *patch.Options
	}
	if patch.Paused != nil {
		account.Paused = *patch.Paused
	}
	if patch.Enabled != nil {
		account.Enabled = *patch.Enabled
	}
	if err := m.persistLocked(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	updated := cloneAccount(account)
	worker := m.workers[account.ID]
	m.mu.Unlock()

	enableChanged := false
	disableChanged := false
	if patch.Enabled != nil && *patch.Enabled != oldEnabled {
		if *patch.Enabled {
			enableChanged = true
		} else {
			disableChanged = true
		}
	}

	if disableChanged {
		m.mu.Lock()
		worker = m.workers[account.ID]
		delete(m.workers, account.ID)
		m.mu.Unlock()
		if worker != nil {
			worker.Stop()
		}
		return updated, nil
	}
	if enableChanged || worker == nil {
		m.mu.Lock()
		current, ok := m.accounts[account.ID]
		var newWorker *Worker
		if ok {
			newWorker = newWorkerOrNil(m, current, m.workers)
			if newWorker != nil {
				m.workers[account.ID] = newWorker
			}
		}
		m.mu.Unlock()
		if newWorker != nil {
			newWorker.Start()
		}
		return updated, nil
	}
	worker.UpdateAccount(updated)
	return updated, nil
}

// newWorkerOrNil creates a worker for account when none exists yet; caller must hold m.mu.
func newWorkerOrNil(m *Manager, account *Account, workers map[string]*Worker) *Worker {
	if w, ok := workers[account.ID]; ok && w != nil {
		return w
	}
	return newWorker(m, account)
}

// DeleteAccount stops and removes an account from memory and disk.
func (m *Manager) DeleteAccount(id string) error {
	m.mu.Lock()
	_, ok := m.accounts[id]
	if !ok {
		m.mu.Unlock()
		return errors.New("账号不存在")
	}
	worker := m.workers[id]
	delete(m.accounts, id)
	delete(m.workers, id)
	for i, oid := range m.order {
		if oid == id {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	err := m.persistLocked()
	m.mu.Unlock()
	if worker != nil {
		worker.Stop()
	}
	return err
}

// StartNapcatLogin creates one QR scan task; accountID empty means "add a new account",
// otherwise the resulting code refreshes that existing account.
func (m *Manager) StartNapcatLogin(accountID string, refresh bool) (*napcat.PublicTask, error) {
	capability := m.napcat.Capability()
	if !capability.Configured {
		return nil, fmt.Errorf("NapCat 扫码登录未配置：%s", strings.Join(capability.Reasons, "；"))
	}
	if accountID != "" {
		m.mu.Lock()
		_, ok := m.accounts[accountID]
		m.mu.Unlock()
		if !ok {
			return nil, errors.New("账号不存在")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	task, err := m.napcat.CreateTask(ctx, refresh)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	m.taskMu.Lock()
	if _, exists := m.tasks[task.TaskID]; !exists {
		m.tasks[task.TaskID] = &napcatTaskState{AccountID: accountID, At: now}
	}
	for id, st := range m.tasks {
		if st.Done && now.Sub(st.At) > 10*time.Minute {
			delete(m.tasks, id)
		}
	}
	m.taskMu.Unlock()
	return task, nil
}

// PollNapcatLogin advances one scan task; a confirmed scan starts code exchange exactly once.
func (m *Manager) PollNapcatLogin(taskID string) (*NapcatPoll, error) {
	m.taskMu.Lock()
	state := m.tasks[taskID]
	m.taskMu.Unlock()
	if state == nil {
		return nil, errors.New("登录任务不存在或已过期")
	}
	m.taskMu.Lock()
	done, failed, cancelled, finalizing, accountID := state.Done, state.Failed, state.Cancelled, state.Finalizing, state.AccountID
	_ = accountID
	m.taskMu.Unlock()
	if done {
		if cancelled {
			return &NapcatPoll{PublicTask: napcat.PublicTask{TaskID: taskID, Status: "cancelled"}}, nil
		}
		if failed != "" {
			return &NapcatPoll{PublicTask: napcat.PublicTask{TaskID: taskID, Status: "failed", Error: failed}}, nil
		}
		poll := &NapcatPoll{PublicTask: napcat.PublicTask{TaskID: taskID, Status: "done"}}
		m.mu.Lock()
		if st, ok := m.accounts[state.ResultAccountID]; ok && st != nil {
			poll.AccountID = st.ID
			poll.User = &napcat.QQUser{UIN: st.UIN, Nickname: st.Name}
		}
		m.mu.Unlock()
		return poll, nil
	}
	if finalizing {
		return &NapcatPoll{PublicTask: napcat.PublicTask{TaskID: taskID, Status: "confirmed"}, Message: "扫码成功，正在获取登录 code 并连接农场…"}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	info, err := m.napcat.CheckStatus(ctx, taskID)
	cancel()
	if err != nil {
		return nil, err
	}
	if info.Status == "confirmed" {
		m.taskMu.Lock()
		state.Finalizing = true
		m.taskMu.Unlock()
		go m.finalizeNapcat(taskID, state)
		return &NapcatPoll{PublicTask: *info, Message: "扫码成功，正在获取登录 code…"}, nil
	}
	return &NapcatPoll{PublicTask: *info, AccountID: state.AccountID}, nil
}

// finalizeNapcat exchanges the confirmed scan for a farm code and attaches it to an account.
func (m *Manager) finalizeNapcat(taskID string, state *napcatTaskState) {
	// Generous deadline: plugin readiness may take up to four minutes and /miniapp up to two more.
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	result, err := m.napcat.FetchCode(ctx, taskID)
	if err != nil {
		m.taskMu.Lock()
		state.Done, state.Finalizing, state.Failed = true, false, err.Error()
		m.taskMu.Unlock()
		m.logger.Warnf("NapCat 扫码登录失败：%v", err)
		return
	}
	m.logger.Infof("NapCat 已返回农场登录 code（QQ %s %s），开始连接…", result.UIN, result.Nickname)
	account, applyErr := m.ApplyLoginCode(state.AccountID, result)
	if applyErr != nil {
		m.taskMu.Lock()
		state.Done, state.Finalizing, state.Failed = true, false, applyErr.Error()
		m.taskMu.Unlock()
		m.logger.Warnf("NapCat 扫码登录失败：%v", applyErr)
		_ = m.napcat.Cancel(ctx, taskID)
		return
	}
	m.taskMu.Lock()
	state.Done, state.Finalizing, state.Failed, state.ResultAccountID = true, false, "", account.ID
	m.taskMu.Unlock()
	m.logger.Infof("NapCat 扫码登录完成，账号 %s 已接入自动循环", accountLabel(account))
}

// accountLabel returns the best display name for an account.
func accountLabel(a *Account) string {
	if a == nil {
		return ""
	}
	if a.Label != "" {
		return a.Label
	}
	if a.Name != "" {
		return a.Name
	}
	return a.ID
}

// ApplyLoginCode creates or refreshes an account from a QR login result and connects it.
// When accountID is set that account is updated; otherwise an existing account with the same QQ
// uin is refreshed, or a new account is created.
func (m *Manager) ApplyLoginCode(accountID string, result *napcat.CodeResult) (*Account, error) {
	now := time.Now()
	m.mu.Lock()
	var account *Account
	if accountID != "" {
		account = m.accounts[accountID]
	}
	if account == nil && result.UIN != "" {
		for _, a := range m.accounts {
			if a.UIN == result.UIN {
				account = a
				break
			}
		}
	}
	created := false
	if account == nil {
		id := newAccountID(result.UIN)
		if _, exists := m.accounts[id]; exists {
			id = newAccountID("")
		}
		account = &Account{
			ID:        id,
			Platform:  "qq",
			Strategy:  "highest",
			Options:   DefaultAccountOptions(),
			Enabled:   true,
			CreatedAt: now,
		}
		normalizeAccount(account)
		m.accounts[id] = account
		m.order = append(m.order, id)
		created = true
	}
	account.Code = result.Code
	account.CodeUpdatedAt = now
	account.Enabled = true
	if result.UIN != "" {
		account.UIN = result.UIN
	}
	if result.Nickname != "" {
		account.Name = result.Nickname
	}
	if account.Label == "" {
		if result.Nickname != "" {
			account.Label = result.Nickname
		} else if result.UIN != "" {
			account.Label = "QQ " + result.UIN
		} else {
			account.Label = "账号 " + account.ID[len(account.ID)-4:]
		}
	}
	worker := m.workers[account.ID]
	if worker == nil {
		worker = newWorker(m, account)
		m.workers[account.ID] = worker
	}
	snapshot := cloneAccount(account)
	if err := m.persistLocked(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	m.mu.Unlock()

	if err := worker.SubmitCode(result.Code); err != nil {
		if created {
			m.logger.Warnf("新账号 %s 已保存但连接失败：%v", snapshot.ID, err)
		}
		return snapshot, err
	}
	return snapshot, nil
}

// CancelNapcatLogin cancels an unfinished scan task and cleans up any partial NapCat login.
func (m *Manager) CancelNapcatLogin(taskID string) error {
	m.taskMu.Lock()
	if state, ok := m.tasks[taskID]; ok && !state.Done {
		state.Done = true
		state.Cancelled = true
	}
	m.taskMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return m.napcat.Cancel(ctx, taskID)
}

// sortedAccountIDs returns account ids in display order; helper for tests and diagnostics.
func (m *Manager) sortedAccountIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.order...)
}

// ensure sort is referenced for future stable sorting helpers.
var _ = sort.Strings
