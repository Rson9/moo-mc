package tools

import "testing"

func TestPickNextBuildIdxNoPingPongAndOpportunisticReach(t *testing.T) {
	// Simulate standing next to the north wall (-4, 70, -4) while both north and south walls remain.
	// Must opportunistically finish nearby north-wall blocks (including y+1 when supported)
	// before ever walking to the far south wall.
	pending := [][3]int{
		{0, 70, 4},   // far south wall (dist > 8)
		{1, 70, 4},   // far south wall
		{-2, 70, -4}, // nearby north wall (in reach)
		{-1, 70, -4}, // nearby north wall (in reach)
		{-2, 71, -4}, // second course above nearby north wall (in reach)
	}
	alwaysSupported := func([3]int) bool { return true }

	idx, inReach := pickNextBuildIdx(pending, -2.5, 70.0, -3.0, false, alwaysSupported)
	if !inReach || pending[idx] != [3]int{-2, 70, -4} {
		t.Fatalf("expected nearby minY north-wall block in reach, got idx=%d (%v) inReach=%v", idx, pending[idx], inReach)
	}

	// Once minY nearby blocks are gone, pick the in-reach minY+1 block right above before walking to south wall.
	pending2 := [][3]int{
		{0, 70, 4},   // far south wall
		{-2, 71, -4}, // in reach minY+1
	}
	idx2, inReach2 := pickNextBuildIdx(pending2, -2.5, 70.0, -3.0, false, alwaysSupported)
	if !inReach2 || pending2[idx2] != [3]int{-2, 71, -4} {
		t.Fatalf("expected opportunistic in-reach y+1 block before walking across room, got idx=%d (%v) inReach=%v", idx2, pending2[idx2], inReach2)
	}

	// Blocks overlapping the player's own body must NOT be chosen as in-reach placement targets.
	pending3 := [][3]int{
		{-3, 70, -3}, // overlaps player at (-2.5, 70, -3.0)? floor(-2.5)=-3, floor(-3.0)=-3 -> yes!
		{-1, 70, -3}, // clear nearby block
	}
	idx3, inReach3 := pickNextBuildIdx(pending3, -2.5, 70.0, -2.5, false, alwaysSupported)
	if !inReach3 || pending3[idx3] != [3]int{-1, 70, -3} {
		t.Fatalf("expected non-overlapping in-reach block, got idx=%d (%v) inReach=%v", idx3, pending3[idx3], inReach3)
	}
}
