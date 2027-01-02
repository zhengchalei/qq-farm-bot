package farm

import (
	"testing"

	"qqfarm/internal/pb"
)

// TestAnimalCanProduce verifies the official produce rule: any animal flagged can_deliver is
// triggerable regardless of display stage, because the server owns the production stage gate.
func TestAnimalCanProduce(t *testing.T) {
	for name, animal := range map[string]*pb.Animal_AnimalDetail{
		"stage 3":      {Stage: 3, Producing: false, CanDeliver: true},
		"stage 2":      {Stage: 2, CanDeliver: true},
		"already prod": {Stage: 3, Producing: true, CanDeliver: true},
	} {
		if !animalCanProduce(animal) {
			t.Fatalf("%s should be triggerable when can_deliver is set", name)
		}
	}
	for name, animal := range map[string]*pb.Animal_AnimalDetail{
		"nil":        nil,
		"no deliver": {Stage: 3, CanDeliver: false},
	} {
		if animalCanProduce(animal) {
			t.Fatalf("%s should not be triggerable", name)
		}
	}
}

// TestApplyRanchUpdatesAndLookup checks that reply snapshots replace matching ranches and
// lookups still find animals in the refreshed state.
func TestApplyRanchUpdatesAndLookup(t *testing.T) {
	oldAnimal := &pb.Animal_AnimalDetail{AnimalInstId: 1, AnimalId: 501, Stage: 3, CanHarvest: false}
	old := []*pb.Animal_RanchDetail{
		{RanchInstId: 10, Animals: []*pb.Animal_AnimalDetail{oldAnimal}},
		{RanchInstId: 11},
	}
	freshAnimal := &pb.Animal_AnimalDetail{AnimalInstId: 1, AnimalId: 501, Stage: 3, Producing: true}
	applyRanchUpdates(old, []*pb.Animal_RanchDetail{
		{RanchInstId: 10, Animals: []*pb.Animal_AnimalDetail{freshAnimal}},
	})
	ranch := findRanch(old, 10)
	if ranch == nil || ranch.GetAnimals()[0].GetProducing() != true {
		t.Fatalf("ranch 10 was not refreshed from reply snapshot")
	}
	if findRanch(old, 11) == nil || findRanch(old, 99) != nil {
		t.Fatalf("findRanch lookup mismatch")
	}
	if got := findRanchAnimal(ranch, 1); got == nil || got.GetStage() != 3 {
		t.Fatalf("findRanchAnimal did not find refreshed animal")
	}
	if findRanchAnimal(ranch, 2) != nil || findRanchAnimal(nil, 1) != nil {
		t.Fatalf("findRanchAnimal should return nil for missing animal")
	}
}
