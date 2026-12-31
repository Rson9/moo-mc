package tools

import (
	"context"
	"testing"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestDrinkDuration(t *testing.T) {
	cases := []struct {
		item string
		want time.Duration
	}{
		{"potion", 1750 * time.Millisecond},
		{"milk_bucket", 1750 * time.Millisecond},
		{"ominous_bottle", 1750 * time.Millisecond},
		{"honey_bottle", 2150 * time.Millisecond},
		{"splash_potion", 0},
		{"lingering_potion", 0},
		{"ender_eye", 0},
		{"cooked_beef", 0},
	}
	for _, tc := range cases {
		if got := drinkDuration(tc.item); got != tc.want {
			t.Errorf("drinkDuration(%q) = %v, want %v", tc.item, got, tc.want)
		}
	}
}

func TestCompassDirection(t *testing.T) {
	cases := []struct {
		dx, dz      float64
		wantLabel   string
		wantBearing int
	}{
		{0, -10, "北 (N)", 0},
		{10, -10, "东北 (NE)", 45},
		{10, 0, "东 (E)", 90},
		{10, 10, "东南 (SE)", 135},
		{0, 10, "南 (S)", 180},
		{-10, 10, "西南 (SW)", 225},
		{-10, 0, "西 (W)", 270},
		{-10, -10, "西北 (NW)", 315},
	}
	for _, tc := range cases {
		label, deg := compassDirection(tc.dx, tc.dz)
		if label != tc.wantLabel || deg != tc.wantBearing {
			t.Errorf("compassDirection(%.1f, %.1f) = (%q, %d), want (%q, %d)",
				tc.dx, tc.dz, label, deg, tc.wantLabel, tc.wantBearing)
		}
	}
}

func TestFishingRodAndInteractGuardrails(t *testing.T) {
	if isLiquidItem("fishing_rod") {
		t.Fatal("fishing_rod must NOT be classified as one-shot isLiquidItem (must route to useFishingRod)")
	}
	if !isLiquidItem("bucket") || !isLiquidItem("water_bucket") || !isLiquidItem("glass_bottle") {
		t.Fatal("expected bucket, water_bucket, and glass_bottle to remain liquid items")
	}

	w := newTestChunkWorld([2]int{0, 0})
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	grass := blockStateID("grass_block")
	for x := 2; x <= 10; x++ {
		for z := 2; z <= 10; z++ {
			ch.SetBlockState(x, 69, z, grass)
		}
	}
	w.X, w.Y, w.Z = 5.5, 70.0, 5.5
	w.Health, w.Food = 20, 20
	w.OnGround = true
	w.PositionReady = true
	w.Inv[36] = world.Slot{Name: "stone_hoe", Count: 1}
	w.HeldSlot = 0

	ctl := motion.NewController(nil, w)
	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	go ctl.Run(runCtx)
	tb := &Toolbox{World: w, Ctrl: ctl}

	// 1. Empty-hand right-click on grass_block without state change must return ok=false, reason=no_effect.
	w.Inv[37] = world.Slot{}
	w.HeldSlot = 1
	resEmpty := tb.Use(context.Background(), map[string]any{
		"action": "interact",
		"x":      float64(6), "y": float64(69), "z": float64(5),
	})
	if resEmpty["ok"] != false || resEmpty["reason"] != "no_effect" {
		t.Fatalf("expected empty-hand interact on grass_block to return ok=false reason=no_effect, got %+v", resEmpty)
	}

	// 2. Clicking pure high air with a non-liquid item must fail fast with target_is_air.
	resAir := tb.Use(context.Background(), map[string]any{
		"action": "interact",
		"item":   "stone_hoe",
		"x":      float64(6), "y": float64(72), "z": float64(5),
	})
	if resAir["ok"] != false || resAir["reason"] != "target_is_air" {
		t.Fatalf("expected interact on air at y=72 to return target_is_air, got %+v", resAir)
	}

	// 3. Off-by-one y+1 air directly above grass_block with a hoe auto-snaps onto y=69 grass_block.
	resSnap := tb.Use(context.Background(), map[string]any{
		"action": "interact",
		"item":   "stone_hoe",
		"x":      float64(6), "y": float64(70), "z": float64(5),
	})
	if pos, ok := resSnap["pos"].([3]int); !ok || pos[1] != 69 {
		t.Fatalf("expected off-by-one y=70 hoe interact to snap onto y=69 soil, got %+v", resSnap)
	}
}
