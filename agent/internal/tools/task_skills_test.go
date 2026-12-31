package tools

import (
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestParseCardinalDirAndTunnelOreClassifier(t *testing.T) {
	dx, dz, _ := parseCardinalDir("north", 0)
	if dx != 0 || dz != -1 {
		t.Fatalf("north = (%d,%d), want (0,-1)", dx, dz)
	}
	dx, dz, _ = parseCardinalDir("", -90) // MC yaw -90 = +X east
	if dx != 1 || dz != 0 {
		t.Fatalf("yaw -90 = (%d,%d), want (1,0)", dx, dz)
	}
	dx, dz, _ = parseCardinalDir("", 180) // MC yaw 180 = -Z north
	if dx != 0 || dz != -1 {
		t.Fatalf("yaw 180 = (%d,%d), want (0,-1)", dx, dz)
	}
	if !isValuableTunnelOre("iron_ore") || !isValuableTunnelOre("ancient_debris") || isValuableTunnelOre("stone") {
		t.Fatalf("unexpected isValuableTunnelOre classification")
	}
}

func TestStairItemPickerAndCardinalFacing(t *testing.T) {
	asc, desc := cardinalFacingFromDelta(1, 0)
	if asc != "east" || desc != "west" {
		t.Fatalf("east delta facing = (%s, %s), want (east, west)", asc, desc)
	}
	asc, desc = cardinalFacingFromDelta(0, -1)
	if asc != "north" || desc != "south" {
		t.Fatalf("north delta facing = (%s, %s), want (north, south)", asc, desc)
	}

	w := findTestWorldWithInv(map[string]int{
		"netherrack":         64,
		"cobblestone":        32,
		"oak_stairs":         16,
		"cobblestone_stairs": 12,
	})
	tb := &Toolbox{World: w}

	// Overworld prefers larger stair stack (oak_stairs x16) for smooth 0-jump ramp
	if got := tb.pickStairStepItem(""); got != "oak_stairs" {
		t.Fatalf("Overworld pickStairStepItem = %q, want oak_stairs", got)
	}
	// Nether strictly rejects low-blast-resistance oak_stairs & netherrack, picking cobblestone_stairs!
	w.Dimension = "minecraft:the_nether"
	if got := tb.pickStairStepItem(""); got != "cobblestone_stairs" {
		t.Fatalf("Nether pickStairStepItem = %q, want blast-proof cobblestone_stairs", got)
	}
}

func findTestWorldWithInv(items map[string]int) *world.World {
	w := world.New()
	slot := 9
	for name, cnt := range items {
		w.Inv[slot].Name = name
		w.Inv[slot].Count = int32(cnt)
		slot++
	}
	return w
}
