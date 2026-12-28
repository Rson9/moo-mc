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
