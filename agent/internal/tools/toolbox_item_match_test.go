package tools

import (
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestExactFirstItemKeywordMatching(t *testing.T) {
	w := world.New()
	// Hotbar slot 0 (inv index 36) has water_bucket; hotbar slot 5 (inv index 41) has empty bucket.
	w.Inv[36] = world.Slot{Name: "water_bucket", Count: 1}
	w.Inv[37] = world.Slot{Name: "diamond_pickaxe", Count: 1}
	w.Inv[41] = world.Slot{Name: "bucket", Count: 2}

	tb := &Toolbox{World: w}

	if got := tb.ensureInHotbarByKeyword("bucket"); got != 5 {
		t.Fatalf("ensureInHotbarByKeyword(\"bucket\") = %d, want 5 (bucket, not water_bucket at 0)", got)
	}
	if got := tb.ensureInHotbarByKeyword("minecraft:bucket"); got != 5 {
		t.Fatalf("ensureInHotbarByKeyword(\"minecraft:bucket\") = %d, want 5", got)
	}
	if got := tb.ensureInHotbarByKeyword("water_bucket"); got != 0 {
		t.Fatalf("ensureInHotbarByKeyword(\"water_bucket\") = %d, want 0", got)
	}
	// Substring fallback still works when no exact match exists.
	if got := tb.ensureInHotbarByKeyword("pickaxe"); got != 1 {
		t.Fatalf("ensureInHotbarByKeyword(\"pickaxe\") = %d, want 1", got)
	}

	// Even when exact match is in main inventory while substring match is in hotbar,
	// findAnyPlayerSlotByKeyword must prefer the exact match in main inventory.
	w.Inv[41] = world.Slot{}
	w.Inv[15] = world.Slot{Name: "bucket", Count: 1}
	if got := tb.findAnyPlayerSlotByKeyword("bucket"); got != 15 {
		t.Fatalf("findAnyPlayerSlotByKeyword(\"bucket\") = %d, want 15 (exact match in main inv over hotbar water_bucket)", got)
	}
}
