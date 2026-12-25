package world

import "testing"

func TestDigTimeMsVanillaAlignment(t *testing.T) {
	// Oak log (hardness 2.0, mineable/axe, no tool required):
	// bare hand: speed=1 -> 2*30/1 = 60 ticks = 3000ms
	if got := DigDurationMs("oak_log", ""); got != 3000 {
		t.Fatalf("oak_log bare hand = %dms, want 3000ms", got)
	}
	// wooden_axe: speed=2 -> 2*30/2 = 30 ticks = 1500ms
	if got := DigDurationMs("oak_log", "wooden_axe"); got != 1500 {
		t.Fatalf("oak_log wooden_axe = %dms, want 1500ms", got)
	}
	// stone_axe: speed=4 -> 2*30/4 = 15 ticks = 750ms
	if got := DigDurationMs("oak_log", "stone_axe"); got != 750 {
		t.Fatalf("oak_log stone_axe = %dms, want 750ms", got)
	}
	// diamond_axe: speed=8 -> ceil(2*30/8)=8 ticks = 400ms
	if got := DigDurationMs("oak_log", "diamond_axe"); got != 400 {
		t.Fatalf("oak_log diamond_axe = %dms, want 400ms", got)
	}

	// Stone (hardness 1.5, mineable/pickaxe, requires wooden+ pickaxe):
	// bare hand: cannot harvest -> 1.5*100/1 = 150 ticks = 7500ms
	if got := DigDurationMs("stone", ""); got != 7500 {
		t.Fatalf("stone bare hand = %dms, want 7500ms", got)
	}
	// wooden_pickaxe: speed=2, can harvest -> ceil(1.5*30/2)=23 ticks = 1150ms
	if got := DigDurationMs("stone", "wooden_pickaxe"); got != 1150 {
		t.Fatalf("stone wooden_pickaxe = %dms, want 1150ms", got)
	}
	// stone_pickaxe: speed=4, can harvest -> ceil(1.5*30/4)=12 ticks = 600ms
	if got := DigDurationMs("stone", "stone_pickaxe"); got != 600 {
		t.Fatalf("stone stone_pickaxe = %dms, want 600ms", got)
	}

	// Obsidian (hardness 50, needs diamond pickaxe):
	// diamond_pickaxe: speed=8, can harvest -> ceil(50*30/8)=188 ticks = 9400ms
	if got := DigDurationMs("obsidian", "diamond_pickaxe"); got != 9400 {
		t.Fatalf("obsidian diamond_pickaxe = %dms, want 9400ms", got)
	}
	// iron_pickaxe: cannot harvest -> ceil(50*100/6)=834 ticks = 41700ms
	if got := DigDurationMs("obsidian", "iron_pickaxe"); got != 41700 {
		t.Fatalf("obsidian iron_pickaxe = %dms, want 41700ms", got)
	}

	// Airborne penalty (5x slower) & underwater penalty (5x slower):
	if got := DigTimeMs("oak_log", "wooden_axe", 0, 0, 0, false, false); got != 7500 {
		t.Fatalf("oak_log wooden_axe airborne = %dms, want 7500ms", got)
	}
	if got := DigTimeMs("oak_log", "wooden_axe", 0, 0, 0, true, true); got != 7500 {
		t.Fatalf("oak_log wooden_axe underwater = %dms, want 7500ms", got)
	}

	// Haste II (+40% speed) on stone with diamond_pickaxe (speed = 8 * 1.4 = 11.2 -> ceil(45/11.2)=5 ticks = 250ms)
	if got := DigTimeMs("stone", "diamond_pickaxe", 0, 2, 0, true, false); got != 250 {
		t.Fatalf("stone diamond_pickaxe haste2 = %dms, want 250ms", got)
	}

	// Instant break & unbreakable:
	if got := DigDurationMs("short_grass", ""); got != 0 {
		t.Fatalf("short_grass = %dms, want 0ms", got)
	}
	if got := DigDurationMs("bedrock", "netherite_pickaxe"); got != -1 {
		t.Fatalf("bedrock = %dms, want -1", got)
	}
	if !IsReplaceable("short_grass") || !IsReplaceable("water") || IsReplaceable("stone") {
		t.Fatalf("IsReplaceable mismatch")
	}
}
