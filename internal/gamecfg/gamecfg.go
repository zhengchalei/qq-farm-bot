// Package gamecfg loads the data-driven game tables (plants, items, event plants) from
// gameConfig/ and answers seed-level questions (required level, grow time, exp efficiency).
// Tables are plain JSON extracted from the official miniapp so activity updates usually only
// require dropping refreshed JSON files into the mounted directory and calling Reload (or
// letting the mtime watcher pick them up) instead of rebuilding the server.
package gamecfg

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Plant is one crop record from Plant.json or EventPlants.json.
type Plant struct {
	Id      int64  `json:"id"`
	Name    string `json:"name"`
	SeedId  int64  `json:"seed_id"`
	FruitId int64  `json:"fruit_id"`
	Fruit   struct {
		ID int64 `json:"id"`
	} `json:"fruit"`
	Seasons       int64  `json:"seasons"`
	GrowPhases    string `json:"grow_phases"`
	Exp           int64  `json:"exp"`
	LandLevelNeed int64  `json:"land_level_need"`
	Size          int64  `json:"size"`
	Level         int64  `json:"level"`
	Event         bool   `json:"-"`
}

// Item is one row from ItemInfo.json (seeds carry the required player level in Level).
type Item struct {
	Id       int64  `json:"id"`
	Name     string `json:"name"`
	Level    int64  `json:"level"`
	Price    int64  `json:"price"`
	TargetId int64  `json:"target_id"`
	Type     int64  `json:"type"`
}

// Stats summarizes the loaded tables for status endpoints.
type Stats struct {
	Plants      int       `json:"plants"`
	EventSeeds  int       `json:"eventSeeds"`
	Items       int       `json:"items"`
	LoadedAt    time.Time `json:"loadedAt"`
	LastReload  time.Time `json:"lastReload"`
	ReloadCount int       `json:"reloadCount"`
}

// Store holds immutable snapshots of the tables behind a read-write lock.
type Store struct {
	dir string

	mu            sync.RWMutex
	plantsBySeed  map[int64]*Plant
	plantsByID    map[int64]*Plant
	plantsByFruit map[int64]*Plant
	itemsByID     map[int64]*Item
	loadedAt      time.Time
	lastReload    time.Time
	reloadCount   int

	watchMu  sync.Mutex
	mtimes   map[string]time.Time
	lastStat time.Time
}

// tableFile names the three JSON files that make up the game configuration.
var tableFiles = []string{"Plant.json", "ItemInfo.json", "EventPlants.json"}

// NewStore loads all tables from dir; missing EventPlants.json is tolerated as an empty table.
func NewStore(dir string) (*Store, error) {
	s := &Store{dir: dir, mtimes: map[string]time.Time{}}
	if err := s.Reload(); err != nil {
		return nil, err
	}
	return s, nil
}

// Dir returns the directory watched for table updates.
func (s *Store) Dir() string { return s.dir }

// readJSONArray reads a JSON array file; returns (nil, false, nil) when the file does not exist.
func readJSONArray(path string) ([]json.RawMessage, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, true, fmt.Errorf("parse %s: %w", filepath.Base(path), err)
	}
	return rows, true, nil
}

// Reload re-reads all tables into fresh maps and swaps them atomically under the write lock.
// A parse error leaves the previously loaded tables untouched so a bad upload cannot break farming.
func (s *Store) Reload() error {
	plantsBySeed := map[int64]*Plant{}
	plantsByID := map[int64]*Plant{}
	plantsByFruit := map[int64]*Plant{}
	itemsByID := map[int64]*Item{}
	eventCount := 0
	mtimes := map[string]time.Time{}

	plantRows, _, err := readJSONArray(filepath.Join(s.dir, "Plant.json"))
	if err != nil {
		return err
	}
	for _, raw := range plantRows {
		var p Plant
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("parse Plant.json: %w", err)
		}
		if p.Id <= 0 {
			continue
		}
		if p.FruitId == 0 && p.Fruit.ID > 0 {
			p.FruitId = p.Fruit.ID
		}
		cp := p
		plantsByID[cp.Id] = &cp
		if cp.SeedId > 0 {
			plantsBySeed[cp.SeedId] = &cp
		}
		if cp.FruitId > 0 {
			plantsByFruit[cp.FruitId] = &cp
		}
	}

	itemRows, _, err := readJSONArray(filepath.Join(s.dir, "ItemInfo.json"))
	if err != nil {
		return err
	}
	for _, raw := range itemRows {
		var it Item
		if err := json.Unmarshal(raw, &it); err != nil {
			return fmt.Errorf("parse ItemInfo.json: %w", err)
		}
		if it.Id <= 0 {
			continue
		}
		cp := it
		itemsByID[cp.Id] = &cp
	}

	// Event plants override regular plants for the same seed id and carry their real level
	// instead of the placeholder level used by the base table.
	eventRows, _, err := readJSONArray(filepath.Join(s.dir, "EventPlants.json"))
	if err != nil {
		return err
	}
	for _, raw := range eventRows {
		var p Plant
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("parse EventPlants.json: %w", err)
		}
		if p.SeedId <= 0 {
			continue
		}
		if p.FruitId == 0 && p.Fruit.ID > 0 {
			p.FruitId = p.Fruit.ID
		}
		cp := p
		cp.Event = true
		if cp.Id <= 0 {
			if existing := plantsBySeed[cp.SeedId]; existing != nil {
				cp.Id = existing.Id
			}
		}
		plantsBySeed[cp.SeedId] = &cp
		if cp.Id > 0 {
			plantsByID[cp.Id] = &cp
		}
		if cp.FruitId > 0 {
			plantsByFruit[cp.FruitId] = &cp
		}
		eventCount++
	}

	for _, name := range tableFiles {
		if info, err := os.Stat(filepath.Join(s.dir, name)); err == nil {
			mtimes[name] = info.ModTime()
		}
	}

	now := time.Now()
	s.mu.Lock()
	s.plantsBySeed = plantsBySeed
	s.plantsByID = plantsByID
	s.plantsByFruit = plantsByFruit
	s.itemsByID = itemsByID
	s.loadedAt = now
	s.reloadCount++
	if s.lastReload.IsZero() {
		s.lastReload = now
	}
	s.mu.Unlock()

	s.watchMu.Lock()
	s.mtimes = mtimes
	s.lastStat = now
	s.watchMu.Unlock()
	_ = eventCount
	return nil
}

// MaybeReload checks table modification times at most once every five seconds and reloads when
// any file changed. It returns true when a reload happened.
func (s *Store) MaybeReload() bool {
	s.watchMu.Lock()
	if time.Since(s.lastStat) < 5*time.Second {
		s.watchMu.Unlock()
		return false
	}
	s.lastStat = time.Now()
	changed := false
	for _, name := range tableFiles {
		info, err := os.Stat(filepath.Join(s.dir, name))
		if err != nil {
			continue
		}
		if prev, ok := s.mtimes[name]; !ok || !prev.Equal(info.ModTime()) {
			changed = true
			break
		}
	}
	s.watchMu.Unlock()
	if !changed {
		return false
	}
	if err := s.Reload(); err != nil {
		return false
	}
	return true
}

// PlantBySeed returns the crop record for a seed item id.
func (s *Store) PlantBySeed(seedID int64) (*Plant, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.plantsBySeed[seedID]
	return p, ok
}

// PlantByID returns the crop record for a plant id.
func (s *Store) PlantByID(plantID int64) (*Plant, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.plantsByID[plantID]
	return p, ok
}

// PlantByFruitID returns the crop record whose harvest fruit has the given item id.
func (s *Store) PlantByFruitID(fruitID int64) (*Plant, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.plantsByFruit[fruitID]
	return p, ok
}

// Item returns the item table record for an item id.
func (s *Store) Item(id int64) (*Item, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	it, ok := s.itemsByID[id]
	return it, ok
}

// SeedName returns the crop name for a seed id, falling back to the item name or a generic label.
func (s *Store) SeedName(seedID int64) string {
	if p, ok := s.PlantBySeed(seedID); ok && p.Name != "" {
		return p.Name
	}
	if it, ok := s.Item(seedID); ok && it.Name != "" {
		return it.Name
	}
	return "种子" + strconv.FormatInt(seedID, 10)
}

// ItemName returns the item display name or a generic fallback.
func (s *Store) ItemName(id int64) string {
	if it, ok := s.Item(id); ok && it.Name != "" {
		return it.Name
	}
	return "物品" + strconv.FormatInt(id, 10)
}

// IsEventSeed reports whether the seed comes from EventPlants.json.
func (s *Store) IsEventSeed(seedID int64) bool {
	if p, ok := s.PlantBySeed(seedID); ok {
		return p.Event
	}
	return false
}

// SeedRequiredLevel returns the player level required to plant the seed (0 when unknown).
func (s *Store) SeedRequiredLevel(seedID int64) int64 {
	if p, ok := s.PlantBySeed(seedID); ok && p.Event && p.Level > 0 {
		return p.Level
	}
	if it, ok := s.Item(seedID); ok {
		return it.Level
	}
	return 0
}

// GrowSec sums the non-zero phase durations in grow_phases (seconds).
func (s *Store) GrowSec(seedID int64) int64 {
	p, ok := s.PlantBySeed(seedID)
	if !ok {
		return 0
	}
	return GrowSecOf(p)
}

// GrowSecOf parses "种子:30;发芽:30;成熟:0;" into the total growth time in seconds.
func GrowSecOf(p *Plant) int64 {
	if p == nil || p.GrowPhases == "" {
		return 0
	}
	var total int64
	for _, segment := range strings.Split(p.GrowPhases, ";") {
		parts := strings.SplitN(segment, ":", 2)
		if len(parts) != 2 {
			continue
		}
		value, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
		if err == nil && value > 0 {
			total += value
		}
	}
	return total
}

// ExpPerHour computes experience per hour for a seed, or 0 when data is missing.
func (s *Store) ExpPerHour(seedID int64) float64 {
	p, ok := s.PlantBySeed(seedID)
	if !ok {
		return 0
	}
	grow := GrowSecOf(p)
	if grow <= 0 || p.Exp <= 0 {
		return 0
	}
	return float64(p.Exp) * 3600 / float64(grow)
}

// Stats returns counters describing the currently loaded tables.
func (s *Store) Stats() Stats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	events := 0
	for _, p := range s.plantsBySeed {
		if p.Event {
			events++
		}
	}
	return Stats{
		Plants:      len(s.plantsByID),
		EventSeeds:  events,
		Items:       len(s.itemsByID),
		LoadedAt:    s.loadedAt,
		LastReload:  s.lastReload,
		ReloadCount: s.reloadCount,
	}
}
