package farm

import (
	"testing"

	"qqfarm/internal/pb"
)

// TestBadRemainingSharedAndBugBudgets verifies the shared 100/day budget plus the bug sub-cap.
func TestBadRemainingSharedAndBugBudgets(t *testing.T) {
	a := &Automation{limitDay: "2026-12-19", opLimits: map[int64]opLimitSnapshot{}}
	if got := a.badRemaining(operationPutBugID); got != 100 {
		t.Fatalf("default shared remaining = %d, want 100", got)
	}
	a.opLimits[operationBadSharedID] = opLimitSnapshot{dayTimes: 98, dayTimesLimit: 100}
	a.opLimits[operationPutBugLimitID] = opLimitSnapshot{dayTimes: 5, dayTimesLimit: 6}
	if got := a.badRemaining(operationPutWeedID); got != 2 {
		t.Fatalf("weed remaining = %d, want 2", got)
	}
	if got := a.badRemaining(operationPutBugID); got != 1 {
		t.Fatalf("bug remaining = %d, want 1 (bug sub-cap)", got)
	}
	a.recordBadSuccess(operationPutBugID, 1)
	// The PutInsects reply carries refreshed server counters (shared 99/100, bug 6/6).
	a.applyOperationLimits([]*pb.OperationLimit{
		{Id: 10003, DayTimes: 99, DayTimesLt: 100},
		{Id: 10004, DayTimes: 6, DayTimesLt: 6},
	})
	if got := a.badRemaining(operationPutBugID); got != 0 {
		t.Fatalf("bug remaining after success = %d, want 0", got)
	}
	if got := a.badRemaining(operationPutWeedID); got != 1 {
		t.Fatalf("weed remaining after shared increment = %d, want 1", got)
	}
}

// TestApplyOperationLimitsMergesRecords checks server counters replace the tracked snapshot
// and that a CST day rollover clears local increments.
func TestApplyOperationLimitsMergesRecords(t *testing.T) {
	a := &Automation{limitDay: "2026-12-19", opLimits: map[int64]opLimitSnapshot{}, badLocalShared: 5}
	a.applyOperationLimits([]*pb.OperationLimit{
		{Id: 10003, DayTimes: 10, DayTimesLt: 100},
		{Id: 10004, DayTimes: 2, DayTimesLt: 50},
	})
	if got := a.badRemaining(operationPutBugID); got != 48 {
		t.Fatalf("bug remaining = %d, want 48", got)
	}
	a.resetOpLimitsIfNewDay(1797696000) // 2026-12-20 00:00 CST
	if a.limitDay != "2026-12-20" || a.badLocalShared != 0 || len(a.opLimits) != 0 {
		t.Fatalf("day reset failed: day=%q local=%d limits=%d", a.limitDay, a.badLocalShared, len(a.opLimits))
	}
}
