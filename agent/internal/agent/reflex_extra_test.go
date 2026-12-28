package agent

import (
	"math"
	"testing"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/spatial"
	"github.com/minorcell/moo-mc/agent/internal/tools"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func newFlatTestWorld(floorBlockID int32) *world.World {
	w := world.New()
	for cx := -1; cx <= 1; cx++ {
		for cz := -1; cz <= 1; cz++ {
			secs := make([]*world.Section, world.OverworldSections)
			for i := range secs {
				secs[i] = &world.Section{}
			}
			ch := &world.Chunk{X: int32(cx), Z: int32(cz), MinY: world.OverworldMinY, Sections: secs}
			for x := 0; x < 16; x++ {
				for z := 0; z < 16; z++ {
					ch.SetBlockState(x, 63, z, floorBlockID)
				}
			}
			w.Chunks[world.ChunkKey{X: int32(cx), Z: int32(cz)}] = ch
		}
	}
	return w
}

func setWorldBlock(w *world.World, wx, wy, wz int, stateID int32) {
	cx := int32(wx >> 4)
	cz := int32(wz >> 4)
	ch := w.Chunks[world.ChunkKey{X: cx, Z: cz}]
	if ch == nil {
		secs := make([]*world.Section, world.OverworldSections)
		for i := range secs {
			secs[i] = &world.Section{}
		}
		ch = &world.Chunk{X: cx, Z: cz, MinY: world.OverworldMinY, Sections: secs}
		w.Chunks[world.ChunkKey{X: cx, Z: cz}] = ch
	}
	ch.SetBlockState(wx&15, wy, wz&15, stateID)
}

func TestLethalHazardReasonAllBranches(t *testing.T) {
	if r := lethalHazardReason(nil, "dig"); r != "" {
		t.Fatalf("nil world should return empty, got %q", r)
	}

	stone := testBlockID(t, "stone")
	lava := testBlockID(t, "lava")
	water := testBlockID(t, "water")

	t.Run("not_ready_or_dead", func(t *testing.T) {
		w := newFlatTestWorld(stone)
		w.X, w.Y, w.Z = 8.5, 64.0, 8.5
		w.Health = 20
		if r := lethalHazardReason(w, "dig"); r != "" {
			t.Fatalf("expected empty when PositionReady=false, got %q", r)
		}
		w.PositionReady = true
		w.Health = 0
		setWorldBlock(w, 8, 64, 8, lava)
		if r := lethalHazardReason(w, "dig"); r != "" {
			t.Fatalf("expected empty when Health<=0, got %q", r)
		}
	})

	t.Run("lava_and_fire_resistance", func(t *testing.T) {
		w := newFlatTestWorld(stone)
		w.PositionReady = true
		w.X, w.Y, w.Z = 8.5, 64.0, 8.5
		w.Health = 20
		setWorldBlock(w, 8, 64, 8, lava)

		if r := lethalHazardReason(w, "dig"); r != "岩浆" {
			t.Fatalf("expected 岩浆 at feet, got %q", r)
		}

		// Move lava to head level only.
		setWorldBlock(w, 8, 64, 8, 0)
		setWorldBlock(w, 8, 65, 8, lava)
		if r := lethalHazardReason(w, "go"); r != "岩浆" {
			t.Fatalf("expected 岩浆 at head even during go, got %q", r)
		}

		// Fire Resistance suppresses lava panic.
		w.Effects[world.EffectFireResistance] = 1
		if r := lethalHazardReason(w, "dig"); r != "" {
			t.Fatalf("expected Fire Resistance to suppress 岩浆, got %q", r)
		}
	})

	t.Run("drowning_scales_with_depth", func(t *testing.T) {
		w := newFlatTestWorld(stone)
		w.PositionReady = true
		w.X, w.Y, w.Z = 8.5, 64.0, 8.5
		w.Health = 20
		setWorldBlock(w, 8, 64, 8, water)

		// Depth above feet = 0 -> preemptAir = clamp(30, 45, 160) = 45.
		w.Air = 46
		if r := lethalHazardReason(w, "dig"); r != "" {
			t.Fatalf("air=46 above shallow threshold 45 should be safe, got %q", r)
		}
		w.Air = 45
		if r := lethalHazardReason(w, "dig"); r != "溺水" {
			t.Fatalf("air=45 at shallow threshold should trigger 溺水, got %q", r)
		}

		// Deep water (10 water blocks above feet -> depth=10 -> 30+180=210 -> clamped to 160).
		for dy := 1; dy <= 10; dy++ {
			setWorldBlock(w, 8, 64+dy, 8, water)
		}
		w.Air = 161
		if r := lethalHazardReason(w, "dig"); r != "" {
			t.Fatalf("air=161 above max threshold 160 should be safe, got %q", r)
		}
		w.Air = 160
		if r := lethalHazardReason(w, "dig"); r != "溺水" {
			t.Fatalf("air=160 at max threshold should trigger 溺水, got %q", r)
		}
	})

	t.Run("creeper_self_and_distance", func(t *testing.T) {
		w := newFlatTestWorld(stone)
		w.PositionReady = true
		w.EntityID = 1
		w.X, w.Y, w.Z = 8.5, 64.0, 8.5
		w.Health = 20

		// Self entity named creeper (edge case) is ignored, far creeper (>4.5m) is ignored.
		w.Entities[1] = &world.Entity{ID: 1, TypeName: "creeper", X: 8.5, Y: 64.0, Z: 8.5}
		w.Entities[2] = &world.Entity{ID: 2, TypeName: "creeper", X: 13.1, Y: 64.0, Z: 8.5}
		if r := lethalHazardReason(w, "dig"); r != "" {
			t.Fatalf("expected no creeper hazard at 4.6m, got %q", r)
		}

		// Creeper exactly within 4.5m triggers regardless of activeTool.
		w.Entities[2].X = 12.9
		if r := lethalHazardReason(w, "go"); r != "近身苦力怕" {
			t.Fatalf("expected 近身苦力怕 at 4.4m, got %q", r)
		}
	})

	t.Run("low_hp_recent_damage", func(t *testing.T) {
		w := newFlatTestWorld(stone)
		w.PositionReady = true
		w.X, w.Y, w.Z = 8.5, 64.0, 8.5
		w.Health = 8
		w.LastDamageAt = time.Now().Add(-4 * time.Second)
		if r := lethalHazardReason(w, "dig"); r != "" {
			t.Fatalf("stale damage should not trigger 残血受击, got %q", r)
		}

		w.LastDamageAt = time.Now()
		w.Health = 9
		if r := lethalHazardReason(w, "dig"); r != "" {
			t.Fatalf("HP=9 should not trigger 残血受击, got %q", r)
		}

		w.Health = 8
		if r := lethalHazardReason(w, "dig"); r != "残血受击" {
			t.Fatalf("HP=8 with recent damage and dig should trigger 残血受击, got %q", r)
		}
		if r := lethalHazardReason(w, "go"); r != "" {
			t.Fatalf("HP=8 with activeTool=go must not preempt, got %q", r)
		}
	})
}

func TestWaterDepthAbove(t *testing.T) {
	stone := testBlockID(t, "stone")
	water := testBlockID(t, "water")
	kelp := testBlockID(t, "kelp")
	bubble := testBlockID(t, "bubble_column")
	seagrass := testBlockID(t, "seagrass")

	w := newFlatTestWorld(stone)
	if d := waterDepthAbove(w, 8, 64, 8); d != 0 {
		t.Fatalf("expected 0 water depth in open air, got %d", d)
	}

	setWorldBlock(w, 8, 65, 8, water)
	setWorldBlock(w, 8, 66, 8, kelp)
	setWorldBlock(w, 8, 67, 8, bubble)
	setWorldBlock(w, 8, 68, 8, seagrass)
	// y=69 is air, y=70 is water -> stops at air (depth=4).
	setWorldBlock(w, 8, 70, 8, water)
	if d := waterDepthAbove(w, 8, 64, 8); d != 4 {
		t.Fatalf("expected depth=4 stopping at air, got %d", d)
	}

	// Fill > 16 blocks -> capped at 16.
	for dy := 1; dy <= 20; dy++ {
		setWorldBlock(w, 4, 64+dy, 4, water)
	}
	if d := waterDepthAbove(w, 4, 64, 4); d != 16 {
		t.Fatalf("expected max depth=16, got %d", d)
	}
}

func TestFindRetreatTargetWithLOS(t *testing.T) {
	stone := testBlockID(t, "stone")
	w := newFlatTestWorld(stone)
	eng := spatial.NewEngine(w)

	ranged := []world.Entity{{ID: 1, TypeName: "skeleton", X: 14.5, Y: 64.0, Z: 8.5}}
	hostiles := append([]world.Entity{}, ranged...)

	if _, _, _, _, ok := findRetreatTargetWithLOS(w, nil, 8.5, 64.0, 8.5, hostiles, ranged); ok {
		t.Fatal("nil spatial engine should return ok=false")
	}
	if _, _, _, _, ok := findRetreatTargetWithLOS(w, eng, 8.5, 64.0, 8.5, hostiles, nil); ok {
		t.Fatal("empty ranged slice should return ok=false")
	}

	// Open field: no cover blocks LOS -> blocked == 0, ok == true.
	_, _, _, blockedOpen, ok := findRetreatTargetWithLOS(w, eng, 8.5, 64.0, 8.5, hostiles, ranged)
	if !ok || blockedOpen != 0 {
		t.Fatalf("open field expected ok=true blocked=0, got ok=%v blocked=%d", ok, blockedOpen)
	}

	// Build a solid 3-high wall at x=10, z=6..10 so spots west of x=10 break LOS to skeleton at x=14.5.
	for z := 6; z <= 10; z++ {
		for y := 64; y <= 66; y++ {
			setWorldBlock(w, 10, y, z, stone)
		}
	}
	rx, ry, rz, blocked, ok := findRetreatTargetWithLOS(w, eng, 8.5, 64.0, 8.5, hostiles, ranged)
	if !ok || blocked != 1 {
		t.Fatalf("expected cover spot with blocked=1, got ok=%v blocked=%d at (%.1f,%.1f,%.1f)", ok, blocked, rx, ry, rz)
	}
	if math.Hypot(rx-14.5, rz-8.5) < 3.0 {
		t.Fatalf("chosen spot (%.1f, %.1f) too close to hostile", rx, rz)
	}
	los := eng.RaycastLOS(rx, ry+1.62, rz, 14, 65, 8)
	if los.Clear {
		t.Fatalf("expected chosen spot (%.1f,%.1f,%.1f) to break LOS to skeleton", rx, ry, rz)
	}
}

func TestFindRetreatTargetEdgeCases(t *testing.T) {
	stone := testBlockID(t, "stone")
	w := newFlatTestWorld(stone)

	if _, _, _, ok := findRetreatTarget(w, 8.5, 64.0, 8.5, nil); ok {
		t.Fatal("empty hostiles should return false")
	}

	// Surrounded by balanced opposing hostiles (norm < 1e-4 fallback ax=1, az=0) still finds valid target.
	balanced := []world.Entity{
		{ID: 1, TypeName: "zombie", X: 10.5, Y: 64.0, Z: 8.5},
		{ID: 2, TypeName: "zombie", X: 6.5, Y: 64.0, Z: 8.5},
	}
	rx, ry, rz, ok := findRetreatTarget(w, 8.5, 64.0, 8.5, balanced)
	if !ok {
		t.Fatalf("expected valid retreat target with balanced hostiles, got (%v,%v,%v)", rx, ry, rz)
	}

	// Empty void world has no solid ground -> returns false.
	voidW := world.New()
	if _, _, _, ok := findRetreatTarget(voidW, 8.5, 64.0, 8.5, balanced); ok {
		t.Fatal("void world should return false")
	}
}

func TestFindNearestSafeEscape(t *testing.T) {
	stone := testBlockID(t, "stone")
	lava := testBlockID(t, "lava")
	magma := testBlockID(t, "magma_block")
	fire := testBlockID(t, "fire")

	w := world.New()
	// Stand in lava at (8,64,8); all neighbors unsafe except (9,65,9) stepped up on stone (d2 = 1+1+1 = 3)
	// and (6,64,8) at d2 = 4.
	setWorldBlock(w, 8, 63, 8, stone)
	setWorldBlock(w, 8, 64, 8, lava)
	// Unsafe candidate at distance 1: magma_block floor.
	setWorldBlock(w, 9, 63, 8, magma)
	// Unsafe candidate at distance 1: fire at feet.
	setWorldBlock(w, 7, 63, 8, stone)
	setWorldBlock(w, 7, 64, 8, fire)
	// Unsafe candidate at distance 1: stone blocking head.
	setWorldBlock(w, 8, 63, 9, stone)
	setWorldBlock(w, 8, 65, 9, stone)
	// Valid closer candidate (d2=3) at (9, 65, 9).
	setWorldBlock(w, 9, 64, 9, stone)
	// Valid farther candidate (d2=4) at (6, 64, 8).
	setWorldBlock(w, 6, 63, 8, stone)

	pos, ok := findNearestSafeEscape(w, 8, 64, 8)
	if !ok {
		t.Fatal("expected safe escape spot")
	}
	if pos.X != 9.5 || pos.Y != 65 || pos.Z != 9.5 {
		t.Fatalf("expected nearest safe spot (9.5, 65, 9.5) [d2=3], got %+v", pos)
	}

	// Empty world -> no safe spot.
	if _, ok := findNearestSafeEscape(world.New(), 8, 64, 8); ok {
		t.Fatal("expected no safe spot in void world")
	}
}

func TestEquipBestMeleeForReflex(t *testing.T) {
	// Empty hotbar -> returns empty string.
	w := world.New()
	tb := &tools.Toolbox{World: w}
	if got := equipBestMeleeForReflex(tb); got != "" {
		t.Fatalf("expected empty string for empty hotbar, got %q", got)
	}

	// Non-melee item in held slot 0 -> keeps held item name.
	w.Inv[36] = world.Slot{Name: "diamond_pickaxe", Count: 1}
	w.HeldSlot = 0
	if got := equipBestMeleeForReflex(tb); got != "diamond_pickaxe" {
		t.Fatalf("expected diamond_pickaxe unchanged, got %q", got)
	}

	// Diamond sword vs wooden sword -> diamond sword wins (placed in HeldSlot so no packet write needed).
	w.Inv[36] = world.Slot{Name: "wooden_sword", Count: 1}
	w.Inv[37] = world.Slot{Name: "diamond_sword", Count: 1}
	w.HeldSlot = 1
	if got := equipBestMeleeForReflex(tb); got != "diamond_sword" {
		t.Fatalf("expected diamond_sword to beat wooden_sword, got %q", got)
	}

	// Enchanted iron sword beats unenchanted diamond sword.
	w.Inv[38] = world.Slot{
		Name:      "iron_sword",
		Count:     1,
		Enchanted: true,
		Enchants:  map[string]int{"sharpness": 5},
	}
	w.HeldSlot = 2
	if got := equipBestMeleeForReflex(tb); got != "iron_sword" {
		t.Fatalf("expected enchanted iron_sword to beat unenchanted diamond_sword, got %q", got)
	}
}

func TestMeleeCooldownForItem(t *testing.T) {
	cases := []struct {
		item string
		want time.Duration
	}{
		{"diamond_sword", 655 * time.Millisecond}, // eff = 4 - 2.4 = 1.6 -> 625 + 30
		{"diamond_axe", 1030 * time.Millisecond},  // eff = 4 - 3 = 1.0 -> 1000 + 30
		{"trident", 939 * time.Millisecond},       // eff = 4 - 2.9 = 1.1 -> 909 + 30
		{"mace", 1697 * time.Millisecond},         // eff = 4 - 3.4 = 0.6 -> 1667 + 30
		{"stick", 650 * time.Millisecond},         // fallback
		{"", 650 * time.Millisecond},              // fallback
	}
	for _, tc := range cases {
		if got := meleeCooldownForItem(tc.item); got != tc.want {
			t.Errorf("meleeCooldownForItem(%q) = %v, want %v", tc.item, got, tc.want)
		}
	}
}

func TestReflexClassificationAndInventoryHelpers(t *testing.T) {
	// isRangedAimerType
	for _, mob := range []string{"skeleton", "stray", "bogged", "wither_skeleton", "pillager", "illusioner", "blaze", "piglin", "drowned"} {
		if !isRangedAimerType(mob) {
			t.Errorf("expected isRangedAimerType(%q) = true", mob)
		}
	}
	for _, mob := range []string{"zombie", "creeper", "spider", "enderman", ""} {
		if isRangedAimerType(mob) {
			t.Errorf("expected isRangedAimerType(%q) = false", mob)
		}
	}

	// isHollowTrapBlock
	for _, blk := range []string{"hopper", "composter", "cauldron", "water_cauldron", "lava_cauldron", "powder_snow_cauldron"} {
		if !isHollowTrapBlock(blk) {
			t.Errorf("expected isHollowTrapBlock(%q) = true", blk)
		}
	}
	for _, blk := range []string{"stone", "chest", "air", "water"} {
		if isHollowTrapBlock(blk) {
			t.Errorf("expected isHollowTrapBlock(%q) = false", blk)
		}
	}

	// hasBowAndArrows & hasCombatWeapon
	if hasBowAndArrows(nil) || hasCombatWeapon(nil) {
		t.Fatal("nil toolbox should return false")
	}
	nilWorldTB := &tools.Toolbox{}
	if hasBowAndArrows(nilWorldTB) || hasCombatWeapon(nilWorldTB) {
		t.Fatal("nil world should return false")
	}

	w := world.New()
	tb := &tools.Toolbox{World: w}
	w.Inv[9] = world.Slot{Name: "bow", Count: 1}
	if hasBowAndArrows(tb) || hasCombatWeapon(tb) {
		t.Fatal("bow without arrows should not satisfy hasBowAndArrows or hasCombatWeapon")
	}

	w.Inv[10] = world.Slot{Name: "spectral_arrow", Count: 8}
	if !hasBowAndArrows(tb) || !hasCombatWeapon(tb) {
		t.Fatal("bow + spectral_arrow should satisfy both hasBowAndArrows and hasCombatWeapon")
	}

	for _, weapon := range []string{"iron_axe", "iron_spear", "trident", "mace"} {
		ww := world.New()
		ww.Inv[36] = world.Slot{Name: weapon, Count: 1}
		wtb := &tools.Toolbox{World: ww}
		if !hasCombatWeapon(wtb) {
			t.Errorf("expected %q to satisfy hasCombatWeapon", weapon)
		}
		if hasBowAndArrows(wtb) {
			t.Errorf("expected hasBowAndArrows=false for %q", weapon)
		}
	}

	// isIncomingProjectileType & findHotbarSlotByName
	for _, proj := range []string{"arrow", "spectral_arrow", "small_fireball", "shulker_bullet"} {
		if !isIncomingProjectileType(proj) {
			t.Errorf("expected isIncomingProjectileType(%q) = true", proj)
		}
	}
	if isIncomingProjectileType("zombie") {
		t.Error("expected zombie not to be incoming projectile")
	}

	w.Inv[39] = world.Slot{Name: "water_bucket", Count: 1}
	if slot := findHotbarSlotByName(w, "water_bucket"); slot != 3 {
		t.Fatalf("expected water_bucket in hotbar slot 3, got %d", slot)
	}
	if slot := findHotbarSlotByName(w, "milk_bucket"); slot != -1 {
		t.Fatalf("expected -1 for missing item, got %d", slot)
	}
}
