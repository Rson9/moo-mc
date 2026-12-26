package proto

import (
	"reflect"
	"testing"
)

func TestStatePropsTableCoverage(t *testing.T) {
	if got, want := len(blockStateProps), MaxBlockStateID+1; got != want {
		t.Fatalf("len(blockStateProps) = %d, want %d", got, want)
	}

	// Out-of-range IDs must be safe and return zero values / nil map.
	for _, id := range []int32{-1, MaxBlockStateID + 1, 999999} {
		if HasStateOpen(id) || IsStateOpen(id) || IsStatePowered(id) || IsStateLit(id) ||
			IsStateWaterlogged(id) || IsStateOccupied(id) || IsStateDoubleSlab(id) {
			t.Fatalf("out-of-range state %d returned true for boolean helper", id)
		}
		if StateFacing(id) != "" || StateHalf(id) != "" || StatePart(id) != "" ||
			StateSlabType(id) != "" || StateChestType(id) != "" {
			t.Fatalf("out-of-range state %d returned non-empty string helper", id)
		}
		if m := StatePropsMap(id); m != nil {
			t.Fatalf("out-of-range state %d StatePropsMap = %v, want nil", id, m)
		}
	}
}

func TestStatePropsRealMC2641States(t *testing.T) {
	t.Run("birch_door open vs closed", func(t *testing.T) {
		const (
			openLowerNorth   int32 = 16869 // facing=north, half=lower, open=true, powered=false
			closedLowerNorth int32 = 16871 // facing=north, half=lower, open=false, powered=false
			closedUpperEastP int32 = 16914 // facing=east, half=upper, open=false, powered=true
		)
		if got := BlockNameByState(openLowerNorth); got != "birch_door" {
			t.Fatalf("state %d block = %q, want birch_door", openLowerNorth, got)
		}
		if !HasStateOpen(openLowerNorth) || !IsStateOpen(openLowerNorth) {
			t.Fatalf("open birch_door: HasStateOpen=%v IsStateOpen=%v", HasStateOpen(openLowerNorth), IsStateOpen(openLowerNorth))
		}
		if !HasStateOpen(closedLowerNorth) || IsStateOpen(closedLowerNorth) {
			t.Fatalf("closed birch_door: HasStateOpen=%v IsStateOpen=%v", HasStateOpen(closedLowerNorth), IsStateOpen(closedLowerNorth))
		}
		if StateFacing(openLowerNorth) != "north" || StateHalf(openLowerNorth) != "lower" {
			t.Fatalf("open birch_door: facing=%q half=%q", StateFacing(openLowerNorth), StateHalf(openLowerNorth))
		}
		if !IsStatePowered(closedUpperEastP) || StateFacing(closedUpperEastP) != "east" || StateHalf(closedUpperEastP) != "upper" {
			t.Fatalf("powered upper birch_door mismatch: powered=%v facing=%q half=%q",
				IsStatePowered(closedUpperEastP), StateFacing(closedUpperEastP), StateHalf(closedUpperEastP))
		}

		wantOpen := map[string]any{
			"open":    true,
			"powered": false,
			"facing":  "north",
			"half":    "lower",
			"hinge":   "left",
		}
		if got := StatePropsMap(openLowerNorth); !reflect.DeepEqual(got, wantOpen) {
			t.Fatalf("StatePropsMap(open birch_door) = %#v, want %#v", got, wantOpen)
		}
		wantClosed := map[string]any{
			"open":    false,
			"powered": false,
			"facing":  "north",
			"half":    "lower",
			"hinge":   "left",
		}
		if got := StatePropsMap(closedLowerNorth); !reflect.DeepEqual(got, wantClosed) {
			t.Fatalf("StatePropsMap(closed birch_door) = %#v, want %#v", got, wantClosed)
		}
	})

	t.Run("oak_fence_gate open vs closed", func(t *testing.T) {
		const (
			openSouth   int32 = 10806 // facing=south, open=true, powered=false
			closedSouth int32 = 10808 // facing=south, open=false, powered=false
		)
		if got := BlockNameByState(openSouth); got != "oak_fence_gate" {
			t.Fatalf("state %d block = %q, want oak_fence_gate", openSouth, got)
		}
		if !HasStateOpen(openSouth) || !IsStateOpen(openSouth) || StateFacing(openSouth) != "south" {
			t.Fatalf("open oak_fence_gate mismatch")
		}
		if !HasStateOpen(closedSouth) || IsStateOpen(closedSouth) || StateFacing(closedSouth) != "south" {
			t.Fatalf("closed oak_fence_gate mismatch")
		}
	})

	t.Run("oak_slab top/bottom/double", func(t *testing.T) {
		const (
			topDry       int32 = 16003 // type=top, waterlogged=false
			bottomWet    int32 = 16004 // type=bottom, waterlogged=true
			doubleDry    int32 = 16007 // type=double, waterlogged=false
		)
		if got := BlockNameByState(topDry); got != "oak_slab" {
			t.Fatalf("state %d block = %q, want oak_slab", topDry, got)
		}
		if HasStateOpen(topDry) {
			t.Fatalf("oak_slab should not have open property")
		}
		if StateSlabType(topDry) != "top" || IsStateDoubleSlab(topDry) || IsStateWaterlogged(topDry) {
			t.Fatalf("top oak_slab mismatch")
		}
		if StateSlabType(bottomWet) != "bottom" || IsStateDoubleSlab(bottomWet) || !IsStateWaterlogged(bottomWet) {
			t.Fatalf("bottom waterlogged oak_slab mismatch")
		}
		if StateSlabType(doubleDry) != "double" || !IsStateDoubleSlab(doubleDry) || IsStateWaterlogged(doubleDry) {
			t.Fatalf("double oak_slab mismatch")
		}
		wantDouble := map[string]any{
			"slab_type":   "double",
			"waterlogged": false,
		}
		if got := StatePropsMap(doubleDry); !reflect.DeepEqual(got, wantDouble) {
			t.Fatalf("StatePropsMap(double oak_slab) = %#v, want %#v", got, wantDouble)
		}
	})

	t.Run("furnace lit vs unlit", func(t *testing.T) {
		const (
			litNorth   int32 = 6883 // facing=north, lit=true
			unlitNorth int32 = 6884 // facing=north, lit=false
		)
		if got := BlockNameByState(litNorth); got != "furnace" {
			t.Fatalf("state %d block = %q, want furnace", litNorth, got)
		}
		if !IsStateLit(litNorth) || StateFacing(litNorth) != "north" {
			t.Fatalf("lit furnace mismatch")
		}
		if IsStateLit(unlitNorth) || StateFacing(unlitNorth) != "north" {
			t.Fatalf("unlit furnace mismatch")
		}
		wantLit := map[string]any{"lit": true, "facing": "north"}
		if got := StatePropsMap(litNorth); !reflect.DeepEqual(got, wantLit) {
			t.Fatalf("StatePropsMap(lit furnace) = %#v, want %#v", got, wantLit)
		}
		wantUnlit := map[string]any{"lit": false, "facing": "north"}
		if got := StatePropsMap(unlitNorth); !reflect.DeepEqual(got, wantUnlit) {
			t.Fatalf("StatePropsMap(unlit furnace) = %#v, want %#v", got, wantUnlit)
		}
	})

	t.Run("chest single/left/right", func(t *testing.T) {
		const (
			singleWestDry int32 = 5556 // facing=west, type=single, waterlogged=false
			leftWestDry   int32 = 5558 // facing=west, type=left, waterlogged=false
			rightWestWet  int32 = 5559 // facing=west, type=right, waterlogged=true
		)
		if got := BlockNameByState(singleWestDry); got != "chest" {
			t.Fatalf("state %d block = %q, want chest", singleWestDry, got)
		}
		if StateChestType(singleWestDry) != "single" || StateFacing(singleWestDry) != "west" || IsStateWaterlogged(singleWestDry) {
			t.Fatalf("single chest mismatch")
		}
		if StateChestType(leftWestDry) != "left" || StateSlabType(leftWestDry) != "" {
			t.Fatalf("left chest mismatch")
		}
		if StateChestType(rightWestWet) != "right" || !IsStateWaterlogged(rightWestWet) {
			t.Fatalf("right waterlogged chest mismatch")
		}
		wantRight := map[string]any{
			"chest_type":  "right",
			"facing":      "west",
			"waterlogged": true,
		}
		if got := StatePropsMap(rightWestWet); !reflect.DeepEqual(got, wantRight) {
			t.Fatalf("StatePropsMap(right chest) = %#v, want %#v", got, wantRight)
		}
	})

	t.Run("red_bed occupied and part", func(t *testing.T) {
		const (
			headOccupied   int32 = 2254 // facing=north, occupied=true, part=head
			footUnoccupied int32 = 2257 // facing=north, occupied=false, part=foot
		)
		if !IsStateOccupied(headOccupied) || StatePart(headOccupied) != "head" {
			t.Fatalf("occupied head bed mismatch")
		}
		if IsStateOccupied(footUnoccupied) || StatePart(footUnoccupied) != "foot" {
			t.Fatalf("unoccupied foot bed mismatch")
		}
	})

	t.Run("observer facing up/down and trapdoor top/bottom", func(t *testing.T) {
		const (
			obsUpPowered   int32 = 17670 // facing=up, powered=true
			obsDownUnpow   int32 = 17673 // facing=down, powered=false
			trapTopOpen    int32 = 9200  // facing=north, half=top, open=true
			trapBotClosed  int32 = 9212  // facing=north, half=bottom, open=false
		)
		if StateFacing(obsUpPowered) != "up" || !IsStatePowered(obsUpPowered) {
			t.Fatalf("observer up powered mismatch")
		}
		if StateFacing(obsDownUnpow) != "down" || IsStatePowered(obsDownUnpow) {
			t.Fatalf("observer down unpowered mismatch")
		}
		if StateHalf(trapTopOpen) != "top" || !IsStateOpen(trapTopOpen) || !HasStateOpen(trapTopOpen) {
			t.Fatalf("trapdoor top open mismatch")
		}
		if StateHalf(trapBotClosed) != "bottom" || IsStateOpen(trapBotClosed) || !HasStateOpen(trapBotClosed) {
			t.Fatalf("trapdoor bottom closed mismatch")
		}
	})

	t.Run("wheat crop age in StatePropsMap", func(t *testing.T) {
		const (
			wheatMature   int32 = 6874 // age=7
			wheatImmature int32 = 6870 // age=3
		)
		wantMature := map[string]any{"age": 7, "mature": true}
		if got := StatePropsMap(wheatMature); !reflect.DeepEqual(got, wantMature) {
			t.Fatalf("StatePropsMap(mature wheat) = %#v, want %#v", got, wantMature)
		}
		wantImmature := map[string]any{"age": 3}
		if got := StatePropsMap(wheatImmature); !reflect.DeepEqual(got, wantImmature) {
			t.Fatalf("StatePropsMap(immature wheat) = %#v, want %#v", got, wantImmature)
		}
	})

	t.Run("stone returns nil", func(t *testing.T) {
		const stone int32 = 1
		if got := BlockNameByState(stone); got != "stone" {
			t.Fatalf("state %d block = %q, want stone", stone, got)
		}
		if HasStateOpen(stone) || IsStateOpen(stone) || IsStatePowered(stone) || IsStateLit(stone) ||
			IsStateWaterlogged(stone) || IsStateOccupied(stone) || IsStateDoubleSlab(stone) {
			t.Fatalf("stone returned true for a boolean state helper")
		}
		if StateFacing(stone) != "" || StateHalf(stone) != "" || StatePart(stone) != "" ||
			StateSlabType(stone) != "" || StateChestType(stone) != "" {
			t.Fatalf("stone returned non-empty string for an enum state helper")
		}
		if got := StatePropsMap(stone); got != nil {
			t.Fatalf("StatePropsMap(stone) = %#v, want nil", got)
		}
	})
}
