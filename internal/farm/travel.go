package farm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
)

// Pet travel automation for the "川蜀纪行 / 宠物游历" feature. Each tick claims the one-time
// starter bag, pending pet letters and pending trip settlement, then (when no dog is away)
// picks an idle dog, the best available food, and an optional toy, and starts a trip with
// TravelService.PlaceItem. Missing food is purchased once with gold when a gold-priced food
// is unlocked; toys are optional and never purchased.

const (
	TravelService = "gamepb.travelpb.TravelService"
	DogService    = "gamepb.dogpb.DogService"

	travelCheckInterval    = 5 * time.Minute
	travelBackoffInterval  = 10 * time.Minute
	travelStepDelay        = 800 * time.Millisecond
	travelMaxLetterClaims  = 5
	travelDefaultFoodID    = 8010011
	travelDefaultToyID     = 70110003
	travelGoldCurrencyID   = "1001"
	travelSettleClaimedErr = "1049013"
	travelBagLockedErr     = "1049003"
)

// travelFoodShop is the shop entry for one travel food in TravelConfig.json.
type travelFoodShop struct {
	GoodsID     string `json:"goods_id"`
	Price       int64  `json:"price"`
	CurrencyID  string `json:"currency_id"`
	Currency    string `json:"currency"`
	OneBuyCount int64  `json:"one_buy_count"`
}

// travelFoodCfg is one row of foods[] in TravelConfig.json.
type travelFoodCfg struct {
	FoodID        int64            `json:"food_id"`
	PlaceMax      int64            `json:"place_max"`
	Level         int64            `json:"level"`
	Rarity        int64            `json:"rarity"`
	Name          string           `json:"name"`
	TravelMinutes int64            `json:"food_traveltime_min"`
	Shop          *travelFoodShop  `json:"shop"`
	CityWeights   map[string]int64 `json:"-"`
}

// travelToyCfg is one row of toys[] in TravelConfig.json.
type travelToyCfg struct {
	ToyID  int64  `json:"toy_id"`
	Name   string `json:"name"`
	Rarity int64  `json:"rarity"`
}

// travelDogCfg is one row of dogs[] in TravelConfig.json.
type travelDogCfg struct {
	DogID int64  `json:"dog_id"`
	Name  string `json:"name"`
	Speed int64  `json:"speed"`
}

// travelCatalog is the subset of TravelConfig.json needed by the automation.
type travelCatalog struct {
	Foods []travelFoodCfg `json:"foods"`
	Toys  []travelToyCfg  `json:"toys"`
	Dogs  []travelDogCfg  `json:"dogs"`
}

// defaultTravelCatalog is the fallback used when TravelConfig.json is unavailable.
func defaultTravelCatalog() *travelCatalog {
	return &travelCatalog{
		Foods: []travelFoodCfg{{
			FoodID: travelDefaultFoodID, PlaceMax: 9, Level: 1, Rarity: 1, Name: "宠物香肠", TravelMinutes: 240,
			Shop: &travelFoodShop{GoodsID: "30001", Price: 10000, CurrencyID: travelGoldCurrencyID, Currency: "金币", OneBuyCount: 99},
		}},
		Toys: []travelToyCfg{{ToyID: travelDefaultToyID, Name: "小铜锅", Rarity: 1}},
		Dogs: []travelDogCfg{{DogID: 90031, Name: "斑点狗", Speed: 200}},
	}
}

// travelCatalogForTick loads gameConfig/TravelConfig.json once and reloads it when its mtime
// changes so catalog updates do not require a daemon restart.
func (a *Automation) travelCatalogForTick() *travelCatalog {
	path := filepath.Join(a.store.Dir(), "TravelConfig.json")
	info, err := os.Stat(path)
	if err == nil {
		if a.travelCatalog != nil && !info.ModTime().After(a.travelCatalogTime) {
			return a.travelCatalog
		}
		if data, rerr := os.ReadFile(path); rerr == nil {
			var parsed travelCatalog
			if json.Unmarshal(data, &parsed) == nil && (len(parsed.Foods) > 0 || len(parsed.Dogs) > 0) {
				a.travelCatalog = &parsed
				a.travelCatalogTime = info.ModTime()
				return a.travelCatalog
			}
		}
	}
	if a.travelCatalog != nil {
		return a.travelCatalog
	}
	return defaultTravelCatalog()
}

// travelFoodName / travelToyName / travelDogName resolve display names from the catalog.
func travelFoodName(cat *travelCatalog, foodID int64) string {
	if cat != nil {
		for i := range cat.Foods {
			if cat.Foods[i].FoodID == foodID && cat.Foods[i].Name != "" {
				return cat.Foods[i].Name
			}
		}
	}
	return fmt.Sprintf("食物%d", foodID)
}

func travelToyName(cat *travelCatalog, toyID int64) string {
	if cat != nil {
		for i := range cat.Toys {
			if cat.Toys[i].ToyID == toyID && cat.Toys[i].Name != "" {
				return cat.Toys[i].Name
			}
		}
	}
	return fmt.Sprintf("玩具%d", toyID)
}

func travelDogName(cat *travelCatalog, dogID int64) string {
	if cat != nil {
		for i := range cat.Dogs {
			if cat.Dogs[i].DogID == dogID && cat.Dogs[i].Name != "" {
				return cat.Dogs[i].Name
			}
		}
	}
	return fmt.Sprintf("宠物犬%d", dogID)
}

// GetTravelInfo reads the full pet travel state.
func GetTravelInfo(c *gateway.Client) (*pb.TravelData, error) {
	reply := &pb.GetTravelInfoReply{}
	if err := call(c, TravelService, "GetTravelInfo", &pb.GetTravelInfoRequest{}, reply); err != nil {
		return nil, err
	}
	return reply.GetData(), nil
}

// claimTravelInitialItem claims the one-time starter travel bag (server idempotent).
func claimTravelInitialItem(c *gateway.Client) (*pb.TravelData, error) {
	reply := &pb.ClaimInitialItemReply{}
	if err := call(c, TravelService, "ClaimInitialItem", &pb.ClaimInitialItemRequest{}, reply); err != nil {
		return nil, err
	}
	return reply.GetData(), nil
}

// claimTravelLetter claims one pending pet letter reward (letter_state=1).
func claimTravelLetter(c *gateway.Client) ([]*pb.Item, error) {
	reply := &pb.ClaimLetterReply{}
	if err := call(c, TravelService, "ClaimLetter", &pb.ClaimLetterRequest{LetterState: 1}, reply); err != nil {
		return nil, err
	}
	return reply.GetRewards(), nil
}

// claimTravelSettle claims the finished trip settlement; returns the refreshed travel data.
func claimTravelSettle(c *gateway.Client) (*pb.TravelData, error) {
	reply := &pb.ClaimSettleReply{}
	if err := call(c, TravelService, "ClaimSettle", &pb.ClaimSettleRequest{}, reply); err != nil {
		return nil, err
	}
	return reply.GetData(), nil
}

// placeTravelItem starts a trip with the chosen food, optional toy and dog.
func placeTravelItem(c *gateway.Client, req *pb.PlaceItemRequest) (*pb.TravelData, error) {
	reply := &pb.PlaceItemReply{}
	if err := call(c, TravelService, "PlaceItem", req, reply); err != nil {
		return nil, err
	}
	return reply.GetData(), nil
}

// buyTravelFood purchases travel food through TravelService.BuyGoods; the reply schema is not
// fully stable, so only a gateway error is treated as failure.
func buyTravelFood(c *gateway.Client, goodsID, count int64) error {
	body, err := proto.Marshal(&pb.BuyGoodsRequest{GoodsId: goodsID, Num: count})
	if err != nil {
		return err
	}
	_, _, err = c.Request(TravelService, "BuyGoods", body)
	return err
}

// travelGuardDogID returns the currently guarding dog id from DogService, or 0 when unknown.
func (a *Automation) travelGuardDogID() int64 {
	reply := &pb.GetDogInfoReply{}
	req := &pb.GetDogInfoRequest{HostGid: a.client.State().GID}
	if err := call(a.client, DogService, "GetDogInfo", req, reply); err != nil {
		return 0
	}
	return reply.GetCurrentDogId()
}

// withdrawGuardDog withdraws the current guarding dog so it can go traveling.
func (a *Automation) withdrawGuardDog() error {
	return call(a.client, DogService, "WithdrawDog", &pb.WithdrawDogRequest{}, &pb.WithdrawDogReply{})
}

// deployGuardDog puts one dog back on guard duty.
func (a *Automation) deployGuardDog(dogID int64) error {
	return call(a.client, DogService, "DeployDog", &pb.DeployDogRequest{DogId: dogID}, &pb.DeployDogReply{})
}

// travelTripTimes returns the authoritative begin/end seconds from a TravelTrip.
func travelTripTimes(trip *pb.TravelTrip) (int64, int64) {
	if trip == nil {
		return 0, 0
	}
	begin := trip.GetBeginTime()
	if begin <= 0 {
		begin = trip.GetField_3()
	}
	end := trip.GetEndTime()
	if end <= 0 {
		end = trip.GetField_4()
	}
	return NormalizeTimeSec(begin), NormalizeTimeSec(end)
}

// travelJourneyInProgress reports whether a dog is currently on a trip.
func travelJourneyInProgress(data *pb.TravelData, nowSec int64) bool {
	if data == nil {
		return false
	}
	trip := data.GetTrip()
	for _, slot := range trip.GetDogStates() {
		if slot != nil && slot.GetState() == 2 {
			return true
		}
	}
	begin, end := travelTripTimes(trip)
	if begin <= 0 || end <= 0 {
		return false
	}
	if end <= begin {
		return true
	}
	return end > nowSec
}

// travelHasPendingContent reports whether TravelPending carries any settlement content.
func travelHasPendingContent(data *pb.TravelData) bool {
	pending := data.GetPending()
	if pending == nil {
		return false
	}
	return len(pending.GetRewards()) > 0 || len(pending.GetCities()) > 0 ||
		len(pending.GetEvents()) > 0 || len(pending.GetHidden()) > 0
}

// travelSettlePending mirrors the official settlement-pending rules: a non-empty settle flag
// (0x65) or status<=0 means settled; a trip in progress is not pending; otherwise status>0
// with either settle cities or pending content (or neither, as a fallback) is pending.
func travelSettlePending(data *pb.TravelData, nowSec int64) bool {
	if data == nil {
		return false
	}
	settle := data.GetSettle()
	if len(settle.GetField_1()) > 0 {
		return false
	}
	if data.GetStatus() <= 0 {
		return false
	}
	if travelJourneyInProgress(data, nowSec) {
		return false
	}
	if len(settle.GetCities()) > 0 {
		return true
	}
	if travelHasPendingContent(data) {
		return true
	}
	return true
}

// travelItemCounts builds a map of item id -> owned count from TravelData.remaining.
func travelItemCounts(data *pb.TravelData) map[int64]int64 {
	counts := map[int64]int64{}
	for _, item := range data.GetRemaining() {
		if item != nil && item.GetId() > 0 && item.GetCount() > 0 {
			counts[item.GetId()] += item.GetCount()
		}
	}
	return counts
}

// travelDogAvail is one unlocked dog with its current travel/rest state.
type travelDogAvail struct {
	id       int64
	state    int64
	restEnd  int64
	guarding bool
}

// travelDogAvailability collects unlocked dogs, their states, rest-end times and guard flag.
func travelDogAvailability(data *pb.TravelData, guardID int64) []travelDogAvail {
	trip := data.GetTrip()
	stateByDog := map[int64]int64{}
	for _, slot := range trip.GetDogStates() {
		if slot != nil && slot.GetDogId() > 0 {
			stateByDog[slot.GetDogId()] = slot.GetState()
		}
	}
	out := make([]travelDogAvail, 0, len(trip.GetOwnedDogs()))
	for _, slot := range trip.GetOwnedDogs() {
		if slot == nil || slot.GetDogId() <= 0 {
			continue
		}
		id := slot.GetDogId()
		out = append(out, travelDogAvail{
			id:       id,
			state:    stateByDog[id],
			restEnd:  NormalizeTimeSec(slot.GetState()),
			guarding: guardID > 0 && id == guardID,
		})
	}
	return out
}

// pickTravelDog chooses the best idle unlocked dog (highest catalog speed, then highest id),
// preferring non-guarding dogs when preferNonGuard is true.
func pickTravelDog(dogs []travelDogAvail, cat *travelCatalog, nowSec int64, preferNonGuard bool) (travelDogAvail, bool) {
	speedByID := map[int64]int64{}
	if cat != nil {
		for i := range cat.Dogs {
			speedByID[cat.Dogs[i].DogID] = cat.Dogs[i].Speed
		}
	}
	candidates := make([]travelDogAvail, 0, len(dogs))
	for _, dog := range dogs {
		if dog.state != 0 || dog.restEnd > nowSec {
			continue
		}
		if preferNonGuard && dog.guarding {
			continue
		}
		candidates = append(candidates, dog)
	}
	if len(candidates) == 0 {
		return travelDogAvail{}, false
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		si, sj := speedByID[candidates[i].id], speedByID[candidates[j].id]
		if si != sj {
			return si > sj
		}
		return candidates[i].id > candidates[j].id
	})
	return candidates[0], true
}

// travelFoodPick is the selected food and whether it must be purchased first.
type travelFoodPick struct {
	foodID  int64
	owned   int64
	needBuy bool
	goodsID int64
	price   int64
	name    string
	place   int64
}

// pickTravelFood picks the best unlocked food with stock; when none is owned it falls back to
// the best unlocked gold-purchasable food. Advanced/paid-currency foods are never bought.
func pickTravelFood(data *pb.TravelData, cat *travelCatalog) (travelFoodPick, bool) {
	if data == nil || cat == nil {
		return travelFoodPick{}, false
	}
	ownedCounts := travelItemCounts(data)
	cfgByID := map[int64]travelFoodCfg{}
	for i := range cat.Foods {
		cfgByID[cat.Foods[i].FoodID] = cat.Foods[i]
	}
	score := func(cfg travelFoodCfg) (int64, int64, int64) {
		return cfg.Level, cfg.Rarity, cfg.FoodID
	}
	better := func(a, b travelFoodCfg) bool {
		al, ar, ai := score(a)
		bl, br, bi := score(b)
		if al != bl {
			return al > bl
		}
		if ar != br {
			return ar > br
		}
		return ai > bi
	}
	var bestOwned, bestBuy *travelFoodCfg
	for i := range data.GetFoods() {
		entry := data.GetFoods()[i]
		if entry == nil || entry.GetUnlocked() != 1 {
			continue
		}
		foodID := entry.GetFoodId()
		cfg, ok := cfgByID[foodID]
		if !ok {
			cfg = travelFoodCfg{FoodID: foodID, Name: fmt.Sprintf("食物%d", foodID)}
		}
		if ownedCounts[foodID] > 0 {
			if bestOwned == nil || better(cfg, *bestOwned) {
				c := cfg
				bestOwned = &c
			}
			continue
		}
		if cfg.Shop != nil && cfg.Shop.CurrencyID == travelGoldCurrencyID {
			if _, err := strconv.ParseInt(cfg.Shop.GoodsID, 10, 64); err == nil {
				if bestBuy == nil || better(cfg, *bestBuy) {
					c := cfg
					bestBuy = &c
				}
			}
		}
	}
	if bestOwned != nil {
		return travelFoodPick{
			foodID: bestOwned.FoodID, owned: ownedCounts[bestOwned.FoodID], name: bestOwned.Name,
			place: maxInt64(1, bestOwned.PlaceMax),
		}, true
	}
	if bestBuy != nil {
		goodsID, _ := strconv.ParseInt(bestBuy.Shop.GoodsID, 10, 64)
		return travelFoodPick{
			foodID: bestBuy.FoodID, needBuy: true, goodsID: goodsID, price: bestBuy.Shop.Price,
			name: bestBuy.Name, place: maxInt64(1, bestBuy.PlaceMax),
		}, true
	}
	return travelFoodPick{}, false
}

// pickTravelToy picks the highest-rarity owned toy; toys are optional so it may return 0.
func pickTravelToy(data *pb.TravelData, cat *travelCatalog) (int64, string) {
	if data == nil || cat == nil {
		return 0, ""
	}
	ownedCounts := travelItemCounts(data)
	var best *travelToyCfg
	for i := range cat.Toys {
		cfg := cat.Toys[i]
		if ownedCounts[cfg.ToyID] <= 0 {
			continue
		}
		if best == nil || cfg.Rarity > best.Rarity || (cfg.Rarity == best.Rarity && cfg.ToyID > best.ToyID) {
			c := cfg
			best = &c
		}
	}
	if best == nil {
		return 0, ""
	}
	return best.ToyID, travelToyName(cat, best.ToyID)
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// formatTravelRewards renders reward items as "名称×数量" pairs.
func (a *Automation) formatTravelRewards(items []*pb.Item) string {
	parts := make([]string, 0, len(items))
	for _, item := range items {
		if item == nil || item.GetCount() <= 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s×%d", a.store.ItemName(item.GetId()), item.GetCount()))
	}
	return strings.Join(parts, "、")
}

// petTravelTick runs one pet travel check: claim starter bag / letters / settlement, then
// depart when no dog is traveling.
func (a *Automation) maybePetTravel() {
	if !a.opts.DoTravel || a.client == nil {
		return
	}
	now := time.Now()
	if now.Before(a.travelBackoffUntil) || now.Sub(a.lastTravelCheck) < travelCheckInterval {
		return
	}
	a.lastTravelCheck = now
	data, err := GetTravelInfo(a.client)
	if err != nil {
		a.travelBackoffUntil = now.Add(travelBackoffInterval)
		a.logger.Warnf("狗狗出游：读取游历信息失败，%d 分钟后重试：%v", int(travelBackoffInterval.Minutes()), err)
		return
	}

	// 1. Starter bag (见面礼): claim once per session when the server does not say it's done.
	if !a.travelInitialTried {
		starter := data.GetField_10()
		if starter != nil && starter.GetPending() == 0 {
			a.travelInitialTried = true
		} else {
			if updated, ierr := claimTravelInitialItem(a.client); ierr != nil {
				if strings.Contains(ierr.Error(), "1049017") || strings.Contains(ierr.Error(), "已领取") {
					a.travelInitialTried = true
				} else {
					a.logger.Debugf("狗狗出游：领取见面礼失败（稍后重试）：%v", ierr)
				}
			} else {
				a.travelInitialTried = true
				if updated != nil {
					data = updated
				}
				a.logger.Infof("狗狗出游：已领取出行见面礼")
				time.Sleep(travelStepDelay)
			}
		}
	}

	// 2. Pending pet letters: one claim per letter, refreshing after each.
	for i := 0; i < travelMaxLetterClaims; i++ {
		hasPending := false
		for _, letter := range data.GetLetters() {
			if letter != nil && letter.GetState() == 1 {
				hasPending = true
				break
			}
		}
		if !hasPending {
			break
		}
		rewards, lerr := claimTravelLetter(a.client)
		if lerr != nil {
			a.logger.Warnf("狗狗出游：领取来信奖励失败：%v", lerr)
			break
		}
		if text := a.formatTravelRewards(rewards); text != "" {
			a.logger.Infof("狗狗出游：已领取宠物来信奖励（%s）", text)
		} else {
			a.logger.Infof("狗狗出游：已领取宠物来信奖励")
		}
		time.Sleep(travelStepDelay)
		if fresh, ferr := GetTravelInfo(a.client); ferr == nil && fresh != nil {
			data = fresh
		}
	}

	// 3. Trip settlement (ClaimSettle): 1049013 means the settlement was already claimed.
	nowSec := a.client.ServerNowSec()
	settleClearedThisTick := false
	if travelSettlePending(data, nowSec) {
		if _, serr := claimTravelSettle(a.client); serr != nil {
			msg := serr.Error()
			if strings.Contains(msg, travelSettleClaimedErr) || strings.Contains(msg, "没有可领取的结算") {
				settleClearedThisTick = true
			} else {
				a.travelBackoffUntil = now.Add(travelBackoffInterval)
				a.logger.Warnf("狗狗出游：领取游历结算失败，%d 分钟后重试：%v", int(travelBackoffInterval.Minutes()), serr)
				return
			}
		} else {
			settleClearedThisTick = true
			a.logger.Infof("狗狗出游：已领取游历结算奖励")
		}
		time.Sleep(travelStepDelay)
		if fresh, ferr := GetTravelInfo(a.client); ferr == nil && fresh != nil {
			data = fresh
		}
	}

	// 4. Skip departure while a dog is away or an unsettled trip still blocks the bag.
	if data == nil {
		return
	}
	nowSec = a.client.ServerNowSec()
	if travelJourneyInProgress(data, nowSec) {
		_, end := travelTripTimes(data.GetTrip())
		if end > nowSec {
			a.logger.Debugf("狗狗出游：已有宠物犬在旅行中（约剩 %s）", FormatDuration(end-nowSec))
		} else {
			a.logger.Debugf("狗狗出游：已有宠物犬在旅行中")
		}
		return
	}
	if !settleClearedThisTick && travelSettlePending(data, nowSec) {
		a.logger.Debugf("狗狗出游：上一趟游历结算尚未领取，暂不出发")
		return
	}
	if a.travelCatalog == nil {
		_ = a.travelCatalogForTick()
	}
	if derr := a.departOnPetTravel(data, nowSec); derr != nil {
		a.travelBackoffUntil = now.Add(travelBackoffInterval)
		a.logger.Warnf("狗狗出游：出发失败，%d 分钟后重试：%v", int(travelBackoffInterval.Minutes()), derr)
		return
	}
	a.travelBackoffUntil = time.Time{}
}

// departOnPetTravel picks a dog/food/toy and calls PlaceItem. The returned error is only for
// unexpected failures; "nothing to do" conditions are logged and return nil.
func (a *Automation) departOnPetTravel(data *pb.TravelData, nowSec int64) error {
	cat := a.travelCatalogForTick()
	guardID := a.travelGuardDogID()

	// Pick an idle dog, preferring non-guarding dogs. Fall back to withdrawing the guard dog.
	dogs := travelDogAvailability(data, guardID)
	chosen, ok := pickTravelDog(dogs, cat, nowSec, true)
	withdrewGuard := false
	if !ok {
		if guarded, hasGuarded := pickTravelDog(dogs, cat, nowSec, false); hasGuarded && guarded.guarding {
			if werr := a.withdrawGuardDog(); werr != nil {
				a.logger.Debugf("狗狗出游：收回守护犬失败：%v", werr)
				return nil
			}
			withdrewGuard = true
			time.Sleep(travelStepDelay)
			fresh, ferr := GetTravelInfo(a.client)
			if ferr != nil || fresh == nil {
				return fmt.Errorf("收回守护犬后刷新游历信息失败：%w", ferr)
			}
			data = fresh
			nowSec = a.client.ServerNowSec()
			guardID = 0
			dogs = travelDogAvailability(data, guardID)
			chosen, ok = pickTravelDog(dogs, cat, nowSec, false)
			if !ok {
				a.logger.Debugf("狗狗出游：收回守护犬后仍没有可出游的宠物犬")
				return nil
			}
		}
	}
	if !ok {
		a.logger.Debugf("狗狗出游：没有可出游的宠物犬（旅行中/休息中/未解锁）")
		return nil
	}

	food, hasFood := pickTravelFood(data, cat)
	if !hasFood {
		a.logger.Debugf("狗狗出游：没有可用行囊食物（背包无库存且无可金币购买的食物），暂不出发")
		return nil
	}
	if food.needBuy {
		if berr := buyTravelFood(a.client, food.goodsID, 1); berr != nil {
			return fmt.Errorf("购买行囊食物 %s 失败：%w", food.name, berr)
		}
		a.logger.Infof("狗狗出游：已购买行囊食物「%s」×1（%d 金币）", food.name, food.price)
		time.Sleep(travelStepDelay)
		fresh, ferr := GetTravelInfo(a.client)
		if ferr != nil || fresh == nil {
			return fmt.Errorf("购买行囊食物后刷新游历信息失败：%w", ferr)
		}
		data = fresh
		nowSec = a.client.ServerNowSec()
		// Re-verify the dog is still idle after the purchase round-trip.
		freshDogs := travelDogAvailability(data, a.travelGuardDogID())
		stillIdle := false
		for _, dog := range freshDogs {
			if dog.id == chosen.id && dog.state == 0 && dog.restEnd <= nowSec {
				stillIdle = true
				break
			}
		}
		if !stillIdle {
			a.logger.Debugf("狗狗出游：购买食物后宠物犬状态变化，下轮重新选择")
			return nil
		}
		owned := travelItemCounts(data)[food.foodID]
		if owned <= 0 {
			return fmt.Errorf("购买行囊食物「%s」后库存仍为 0", food.name)
		}
		food.owned = owned
	}

	toyID, toyName := pickTravelToy(data, cat)
	foodCount := int64(1)
	if food.place > 1 && food.owned > 1 {
		// Keep one food per trip by default; extra food stays in the bag for the next trip.
		foodCount = 1
	}
	req := &pb.PlaceItemRequest{
		Food:  &pb.Item{Id: food.foodID, Count: foodCount},
		DogId: chosen.id,
	}
	if toyID > 0 {
		req.Toy = &pb.Item{Id: toyID, Count: 1}
	}

	if _, perr := placeTravelItem(a.client, req); perr != nil {
		if strings.Contains(perr.Error(), travelBagLockedErr) {
			// The bag is locked because the previous settlement was not claimed; settle once
			// and retry the same trip request.
			if _, serr := claimTravelSettle(a.client); serr != nil &&
				!strings.Contains(serr.Error(), travelSettleClaimedErr) &&
				!strings.Contains(serr.Error(), "没有可领取的结算") {
				return fmt.Errorf("出发前补领游历结算失败：%w", serr)
			}
			time.Sleep(travelStepDelay)
			if _, retryErr := placeTravelItem(a.client, req); retryErr != nil {
				return retryErr
			}
		} else {
			return perr
		}
	}
	toyText := "不带玩具"
	if toyID > 0 {
		toyText = fmt.Sprintf("玩具「%s」×1", toyName)
	}
	a.logger.Infof("狗狗出游：已出发（宠物犬「%s」，食物「%s」×%d，%s）",
		travelDogName(cat, chosen.id), travelFoodName(cat, food.foodID), foodCount, toyText)

	// If we withdrew a guard dog, try to put another eligible dog back on guard duty.
	if withdrewGuard {
		time.Sleep(travelStepDelay)
		if fresh, ferr := GetTravelInfo(a.client); ferr == nil && fresh != nil {
			if a.travelGuardDogID() == 0 {
				remaining := travelDogAvailability(fresh, 0)
				var guardCandidate int64
				for _, dog := range remaining {
					if dog.id == chosen.id || dog.state == 2 || dog.state == 4 {
						continue
					}
					if guardCandidate == 0 || dog.id > guardCandidate {
						guardCandidate = dog.id
					}
				}
				if guardCandidate > 0 {
					if derr := a.deployGuardDog(guardCandidate); derr == nil {
						a.logger.Infof("狗狗出游：已安排宠物犬「%s」接替看护", travelDogName(cat, guardCandidate))
					}
				}
			}
		}
	}
	return nil
}
