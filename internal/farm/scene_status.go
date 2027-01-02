package farm

import (
	"sort"
	"time"

	"qqfarm/internal/pb"
	"qqfarm/internal/rpb"
)

// Scene status snapshots feed the status-first web console. They intentionally describe the
// current state of each scene with structured numbers instead of log text, so the console can
// draw an overview without parsing messages or guessing progress values.

// RanchAnimalStatus is one animal slot in the ranch overview.
type RanchAnimalStatus struct {
	ID           int32  `json:"id"`
	Name         string `json:"name,omitempty"`
	State        string `json:"state"` // ready | produce | producing | growing | hungry | idle
	Stage        int32  `json:"stage,omitempty"`
	StageName    string `json:"stageName,omitempty"`
	RemainingSec int64  `json:"remainingSec,omitempty"`
}

// RanchStatus is the latest ranch overview captured during a ranch patrol.
type RanchStatus struct {
	SavedAt      time.Time           `json:"savedAt"`
	Ranches      int                 `json:"ranches"`
	Animals      []RanchAnimalStatus `json:"animals"`
	Producing    int                 `json:"producing"`
	CanProduce   int                 `json:"canProduce"`
	Ready        int                 `json:"ready"`
	Growing      int                 `json:"growing"`
	Hungry       int                 `json:"hungry"`
	Idle         int                 `json:"idle"`
	FeedCount    int64               `json:"feedCount"`
	FeedCapacity int64               `json:"feedCapacity"`
	NextReadyAt  int64               `json:"nextReadyAt,omitempty"`
	NextReadyIn  int64               `json:"nextReadyIn,omitempty"`
}

// RestaurantStockStatus is one active dish slot in the restaurant overview.
type RestaurantStockStatus struct {
	SlotID   int64  `json:"slotId"`
	DishID   int64  `json:"dishId"`
	Name     string `json:"name"`
	Stock    int64  `json:"stock"`
	Capacity int64  `json:"capacity"`
}

// RestaurantStaffStatus is one job quota in the restaurant overview.
type RestaurantStaffStatus struct {
	Job    int32  `json:"job"`
	Name   string `json:"name"`
	Count  int64  `json:"count"`
	Target int64  `json:"target"`
}

// RestaurantStatus is the latest restaurant overview captured during a restaurant patrol.
type RestaurantStatus struct {
	SavedAt       time.Time               `json:"savedAt"`
	Name          string                  `json:"name"`
	Level         int64                   `json:"level"`
	Coin          int64                   `json:"coin"`
	Stocks        []RestaurantStockStatus `json:"stocks"`
	OrdersDue     int                     `json:"ordersDue"`
	OrdersTotal   int                     `json:"ordersTotal"`
	Staff         []RestaurantStaffStatus `json:"staff"`
	StudyDish     string                  `json:"studyDish,omitempty"`
	StudyDishID   int64                   `json:"studyDishId,omitempty"`
	StudyProgress int                     `json:"studyProgress"`
	StudyEndAt    int64                   `json:"studyEndAt,omitempty"`
}

// RanchStatus returns the latest ranch overview, or nil before the first ranch patrol.
func (a *Automation) RanchStatus() *RanchStatus {
	if a == nil {
		return nil
	}
	return a.ranchStatus.Load()
}

// RestaurantStatus returns the latest restaurant overview, or nil before the first patrol.
func (a *Automation) RestaurantStatus() *RestaurantStatus {
	if a == nil {
		return nil
	}
	return a.restaurantStatus.Load()
}

// captureRanchStatus stores a structured ranch overview for the console.
func (a *Automation) captureRanchStatus(ranches []*pb.Animal_RanchDetail, facilities []*pb.Homestead_FacilityInfo) {
	if a == nil || a.client == nil {
		return
	}
	now := a.client.ServerNowSec()
	names := map[int64]string{}
	if cat := a.ranchCatalogForTick(); cat != nil {
		for _, animal := range cat.animals {
			names[animal.ID] = animal.Name
		}
	}
	status := &RanchStatus{SavedAt: time.Now(), Ranches: len(ranches)}
	stageNames := []string{"未知", "幼崽期", "成长期", "生产期", "成熟期", "可收获"}
	stageReadyAt := func(animal *pb.Animal_AnimalDetail) int64 {
		switch animal.GetStage() {
		case 1:
			return animal.GetInfantReadyAtMs()
		case 2:
			return animal.GetGrowReadyAtMs()
		case 3:
			return animal.GetProduceReadyAtMs()
		case 4:
			return animal.GetMatureReadyAtMs()
		default:
			return 0
		}
	}
	var nextAt int64
	for _, ranch := range ranches {
		if ranch == nil {
			continue
		}
		for _, animal := range ranch.GetAnimals() {
			if animal == nil {
				continue
			}
			item := RanchAnimalStatus{
				ID:    animal.GetAnimalInstId(),
				Name:  names[animal.GetAnimalId()],
				Stage: animal.GetStage(),
			}
			readyAt := stageReadyAt(animal)
			if animal.GetStage() >= 1 && int(animal.GetStage()) < len(stageNames) {
				item.StageName = stageNames[animal.GetStage()]
			}
			switch {
			case animal.GetCanHarvest():
				item.State = "ready"
				item.StageName = "可收获"
				status.Ready++
			case animal.GetCanDeliver():
				item.State = "produce"
				item.StageName = "可生产"
				status.CanProduce++
			case animal.GetGrassBlocked():
				item.State = "hungry"
				item.StageName = "缺少牧草"
				status.Hungry++
			case animal.GetProducing() || (animal.GetStage() >= 3 && animal.GetStage() <= 4):
				item.State = "producing"
				status.Producing++
			case animal.GetStage() >= 1 && animal.GetStage() <= 2:
				item.State = "growing"
				status.Growing++
			default:
				item.State = "idle"
				status.Idle++
			}
			if readyAt > now*1000 {
				item.RemainingSec = readyAt/1000 - now
				if nextAt == 0 || readyAt/1000 < nextAt {
					nextAt = readyAt / 1000
				}
			}
			status.Animals = append(status.Animals, item)
		}
	}
	sort.SliceStable(status.Animals, func(i, j int) bool { return status.Animals[i].ID < status.Animals[j].ID })
	for _, facility := range facilities {
		if facility == nil {
			continue
		}
		if fm := facility.GetFeedMachine(); fm != nil {
			status.FeedCount += int64(fm.GetFeedCount())
			status.FeedCapacity += int64(facility.GetCapacity())
		}
	}
	status.NextReadyAt = nextAt
	if nextAt > 0 {
		status.NextReadyIn = nextAt - now
		if status.NextReadyIn < 0 {
			status.NextReadyIn = 0
		}
	}
	a.ranchStatus.Store(status)
}

// captureRestaurantStatus stores a structured restaurant overview for the console. It refreshes
// the restaurant state first so stock, orders and staff reflect the actions just performed.
func (a *Automation) captureRestaurantStatus(rest *rpb.Restaurant, cat *restaurantDishCatalog) {
	if a == nil || a.client == nil {
		return
	}
	if fresh, err := GetRestaurant(a.client); err == nil && fresh.GetRestaurant() != nil {
		rest = fresh.GetRestaurant()
	}
	if rest == nil {
		return
	}
	status := &RestaurantStatus{
		SavedAt: time.Now(),
		Name:    rest.GetProfile().GetName(),
		Level:   rest.GetProfile().GetLevel(),
	}
	for _, slot := range flattenRestaurantSlots(rest.GetDishSlots()) {
		if !slot.Active || slot.DishID <= 0 {
			continue
		}
		name := ""
		if cat != nil {
			name = cat.name(slot.DishID)
		}
		status.Stocks = append(status.Stocks, RestaurantStockStatus{
			SlotID: slot.SlotID, DishID: slot.DishID, Name: name, Stock: slot.Stock, Capacity: slot.MaxStock,
		})
	}
	nowMs := a.client.ServerNowSec() * 1000
	for _, order := range rest.GetOpenOrders() {
		if order == nil {
			continue
		}
		status.OrdersTotal++
		if order.GetCheckoutAtMs() > 0 && order.GetCheckoutAtMs() <= nowMs {
			status.OrdersDue++
		}
	}
	if overview, err := GetRestaurantEmployOverview(a.client); err == nil {
		if employer := overview.GetEmployerState(); employer != nil {
			counts := restaurantRoleCounts(employer.GetStaffs())
			stoves, stovesKnown := restaurantStoveCount(rest.GetLayout())
			targets := restaurantRoleTargets(employer.GetMaxStaffs(), stoves, stovesKnown, counts, employer.GetQuotas())
			for _, role := range restaurantRoleOrder {
				status.Staff = append(status.Staff, RestaurantStaffStatus{
					Job: role, Name: restaurantRoleName(role), Count: counts[role], Target: targets[role],
				})
			}
		}
	}
	if dispatches, err := GetRestaurantStudyDispatches(a.client); err == nil {
		now := a.client.ServerNowSec()
		for _, record := range dispatches.GetRecords() {
			if record == nil || record.GetState() != 1 {
				continue
			}
			plan := record.GetPlanStudySec()
			learned := record.GetLearnedSec()
			progress := 0
			if plan > 0 {
				progress = int(float64(learned) / float64(plan) * 100)
			}
			if progress > 100 {
				progress = 100
			}
			status.StudyDishID = record.GetDishId()
			if cat != nil {
				status.StudyDish = cat.name(record.GetDishId())
			}
			status.StudyProgress = progress
			remaining := plan - learned
			if remaining < 0 {
				remaining = 0
			}
			status.StudyEndAt = now + remaining
			break
		}
	}
	if coin, err := a.restaurantCoinBalance(); err == nil {
		status.Coin = coin
	}
	a.restaurantStatus.Store(status)
}
