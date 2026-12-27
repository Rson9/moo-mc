package tools

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestExpandBuildPositions(t *testing.T) {
	box := expandBuildPositions("box", [3]int{0, 0, 0}, [3]int{2, 2, 2})
	if len(box) != 27 {
		t.Fatalf("box 3x3x3 = %d blocks, want 27", len(box))
	}
	hollow := expandBuildPositions("hollow_box", [3]int{0, 0, 0}, [3]int{2, 2, 2})
	if len(hollow) != 26 {
		t.Fatalf("hollow_box 3x3x3 = %d blocks, want 26", len(hollow))
	}
	walls := expandBuildPositions("walls", [3]int{0, 0, 0}, [3]int{2, 1, 2})
	if len(walls) != 16 {
		t.Fatalf("walls 3x2x3 = %d blocks, want 16", len(walls))
	}
}

func TestTimerStoreLifecycle(t *testing.T) {
	var fired atomic.Int32
	ts := NewTimerStore(func(label string) {
		fired.Add(1)
	})
	if _, err := ts.Set("smelt", 10*time.Second); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	if len(ts.List()) != 1 {
		t.Fatalf("expected 1 active timer, got %d", len(ts.List()))
	}
	if !ts.Cancel("smelt") {
		t.Fatal("Cancel should return true")
	}
	if len(ts.List()) != 0 {
		t.Fatalf("expected 0 active timers after cancel, got %d", len(ts.List()))
	}
}

func TestFailedBlocksTTLAndItemSaver(t *testing.T) {
	tb := &Toolbox{}
	if tb.IsBlockFailed(1, 2, 3) {
		t.Fatal("fresh block should not be failed")
	}
	tb.MarkBlockFailed(1, 2, 3)
	if tb.IsBlockFailed(1, 2, 3) {
		t.Fatal("single failure should not blacklist yet")
	}
	tb.MarkBlockFailed(1, 2, 3)
	if !tb.IsBlockFailed(1, 2, 3) {
		t.Fatal("two failures should blacklist block")
	}

	pick := world.Slot{Name: "netherite_pickaxe", Count: 1, Damage: 2028, Enchanted: true}
	if !world.IsNearlyBroken(pick) {
		t.Fatal("netherite_pickaxe with 3 uses left should trigger itemSaver")
	}
	freshPick := world.Slot{Name: "netherite_pickaxe", Count: 1, Damage: 100, Enchanted: true}
	if world.IsNearlyBroken(freshPick) {
		t.Fatal("netherite_pickaxe with 1931 uses left should not trigger itemSaver")
	}
}

func TestDiagnoseMissingIngredients(t *testing.T) {
	cands := findMatchingRecipes("iron_pickaxe")
	if len(cands) == 0 {
		t.Fatal("expected iron_pickaxe recipe")
	}
	missing, hint := diagnoseMissingIngredients(map[string]int{"iron_ingot": 1}, cands, 1)
	if (missing["iron_ingot"] != 2 && missing["iron_tool_materials"] != 2) || missing["stick"] != 2 {
		t.Fatalf("unexpected missing map: %v (hint=%s)", missing, hint)
	}
}
