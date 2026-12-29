package tools

import (
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestEquipBestToolForRespectsValidHeldTool(t *testing.T) {
	w := world.New()
	// Hotbar slot 0: Silk Touch netherite_shovel; slot 1: plain iron_shovel (currently held)
	w.Inv[36] = world.Slot{
		Name:      "netherite_shovel",
		Count:     1,
		Enchanted: true,
		Enchants:  map[string]int{"silk_touch": 1, "efficiency": 5},
	}
	w.Inv[37] = world.Slot{Name: "iron_shovel", Count: 1}
	w.HeldSlot = 1

	tb := &Toolbox{World: w}
	// Digging snow while explicitly holding plain iron_shovel must NOT switch to Silk Touch netherite_shovel.
	tb.equipBestToolFor("snow")
	if w.HeldSlot != 1 {
		t.Fatalf("expected held slot to remain 1 (plain iron_shovel), got %d (%s)", w.HeldSlot, w.HeldItem().Name)
	}
}

func TestSortBatchDigPositionsEyeLevelOrdering(t *testing.T) {
	// Upward tree trunk from py=71 (eyeY=72.62): must clear eye-level & lower trunk before upper blocks.
	trunk := [][3]int{{0, 76, 0}, {0, 75, 0}, {0, 74, 0}, {0, 73, 0}, {0, 72, 0}, {0, 71, 0}}
	sortBatchDigPositions(trunk, 0.5, 71.0, 0.5)
	wantTrunk := [][3]int{{0, 72, 0}, {0, 73, 0}, {0, 71, 0}, {0, 74, 0}, {0, 75, 0}, {0, 76, 0}}
	for i := range wantTrunk {
		if trunk[i] != wantTrunk[i] {
			t.Fatalf("upward trunk order mismatch at %d: got %v, want %v", i, trunk, wantTrunk)
		}
	}

	// Downward shaft from py=71 (eyeY=72.62): must dig top-to-bottom.
	shaft := [][3]int{{0, 68, 0}, {0, 70, 0}, {0, 69, 0}}
	sortBatchDigPositions(shaft, 0.5, 71.0, 0.5)
	wantShaft := [][3]int{{0, 70, 0}, {0, 69, 0}, {0, 68, 0}}
	for i := range wantShaft {
		if shaft[i] != wantShaft[i] {
			t.Fatalf("downward shaft order mismatch at %d: got %v, want %v", i, shaft, wantShaft)
		}
	}
}

func TestParseBlockerSpec(t *testing.T) {
	name, x, y, z, ok := parseBlockerSpec("oak_leaves@[-767,73,493]")
	if !ok || name != "oak_leaves" || x != -767 || y != 73 || z != 493 {
		t.Fatalf("unexpected parseBlockerSpec result: ok=%v name=%q pos=[%d,%d,%d]", ok, name, x, y, z)
	}
	if _, _, _, _, ok := parseBlockerSpec("blocked_by_los"); ok {
		t.Fatal("expected invalid spec to return ok=false")
	}
}

func TestDisplayHPAndRequiresInteractTarget(t *testing.T) {
	if got := world.DisplayHP(0); got != 0 {
		t.Fatalf("DisplayHP(0) = %d, want 0", got)
	}
	if got := world.DisplayHP(0.2); got != 1 {
		t.Fatalf("DisplayHP(0.2) = %d, want 1 (living player must never display 0)", got)
	}
	if got := world.DisplayHP(19.1); got != 20 {
		t.Fatalf("DisplayHP(19.1) = %d, want 20", got)
	}
	if !requiresInteractTarget("wooden_hoe") || !requiresInteractTarget("wheat_seeds") || !requiresInteractTarget("bucket") {
		t.Fatal("expected hoe/seeds/bucket to require an explicit interact target")
	}
	if requiresInteractTarget("ender_pearl") || requiresInteractTarget("milk_bucket") || requiresInteractTarget("fishing_rod") {
		t.Fatal("expected air-activatable items not to require a block/entity target")
	}
}
