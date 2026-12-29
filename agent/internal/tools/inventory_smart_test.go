package tools

import (
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestArmorScoreAndComputeStashPlan(t *testing.T) {
	leather := armorSlotScore(world.Slot{Name: "leather_chestplate", Count: 1})
	iron := armorSlotScore(world.Slot{Name: "iron_chestplate", Count: 1})
	diamond := armorSlotScore(world.Slot{Name: "diamond_chestplate", Count: 1})
	if !(leather > 0 && iron > leather && diamond > iron) {
		t.Fatalf("unexpected armor ranking: leather=%.1f iron=%.1f diamond=%.1f", leather, iron, diamond)
	}

	var inv [46]world.Slot
	inv[9] = world.Slot{Name: "iron_sword", Count: 1}
	inv[10] = world.Slot{Name: "wooden_sword", Count: 1}
	inv[11] = world.Slot{Name: "wooden_hoe", Count: 1}
	inv[12] = world.Slot{Name: "wooden_hoe", Count: 1}
	inv[13] = world.Slot{Name: "copper_spear", Count: 1}
	inv[14] = world.Slot{Name: "cobblestone", Count: 64}
	inv[15] = world.Slot{Name: "cobblestone", Count: 64}
	inv[16] = world.Slot{Name: "cobblestone", Count: 53}
	inv[17] = world.Slot{Name: "oak_sapling", Count: 20}
	inv[18] = world.Slot{Name: "cooked_beef", Count: 16}

	plan := ComputeStashPlan(inv)
	got := map[string]int{}
	for _, r := range plan {
		got[r.Item] = r.Count
	}
	if got["iron_sword"] != 0 {
		t.Fatalf("should keep best iron_sword, got stash plan: %+v", got)
	}
	if got["cooked_beef"] != 0 {
		t.Fatalf("should keep food, got stash plan: %+v", got)
	}
	if got["wooden_sword"] != 1 {
		t.Fatalf("should stash obsolete wooden_sword, got: %+v", got)
	}
	if got["copper_spear"] != 1 {
		t.Fatalf("should stash copper_spear when holding iron_sword, got: %+v", got)
	}
	if got["cobblestone"] != 117 {
		t.Fatalf("should stash excess cobblestone (181-64=117), got %d", got["cobblestone"])
	}
	if got["oak_sapling"] != 20 {
		t.Fatalf("should stash clutter oak_sapling, got %d", got["oak_sapling"])
	}
}
