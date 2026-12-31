package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func findStateID(name string) int32 {
	for id := int32(0); id <= proto.MaxBlockStateID; id++ {
		if proto.BlockNameByState(id) == name {
			return id
		}
	}
	return 0
}

func TestFacingYawRoundTrip(t *testing.T) {
	cases := []struct {
		dir string
		dx  int
		dz  int
	}{
		{"south", 0, 1},
		{"west", -1, 0},
		{"north", 0, -1},
		{"east", 1, 0},
	}
	for _, tc := range cases {
		yaw, _, hasPitch, ok := parseFacing(tc.dir)
		if !ok || hasPitch {
			t.Fatalf("parseFacing(%q) failed: hasPitch=%v ok=%v", tc.dir, hasPitch, ok)
		}
		gotDir, gotDX, gotDZ := yawToCardinal(yaw)
		if gotDir != tc.dir || gotDX != tc.dx || gotDZ != tc.dz {
			t.Errorf("yawToCardinal(%v) = (%q, %d, %d), want (%q, %d, %d)", yaw, gotDir, gotDX, gotDZ, tc.dir, tc.dx, tc.dz)
		}
	}
	if _, pitchUp, hp, ok := parseFacing("up"); !ok || !hp || pitchUp <= 0 {
		t.Errorf("parseFacing(up) expected vertical pitch>0, got pitch=%v hp=%v ok=%v", pitchUp, hp, ok)
	}
	if _, pitchDown, hp, ok := parseFacing("down"); !ok || !hp || pitchDown >= 0 {
		t.Errorf("parseFacing(down) expected vertical pitch<0, got pitch=%v hp=%v ok=%v", pitchDown, hp, ok)
	}
	if p, ok := facingPitchForBlock("observer", "up"); !ok || p >= 0 {
		t.Errorf("observer facing=up should pitch<0, got %v %v", p, ok)
	}
	if p, ok := facingPitchForBlock("piston", "up"); !ok || p <= 0 {
		t.Errorf("piston facing=up should pitch>0, got %v %v", p, ok)
	}
	if _, _, _, ok := parseFacing("diagonal"); ok {
		t.Errorf("parseFacing(diagonal) should fail")
	}
}

func TestFindBlockingEntity(t *testing.T) {
	w := world.New()
	w.EntityID = 1
	w.Entities[1] = &world.Entity{ID: 1, TypeName: "player", X: 10.5, Y: 70, Z: 10.5}
	w.Entities[2] = &world.Entity{ID: 2, TypeName: "item", X: 12.5, Y: 70, Z: 10.5}
	w.Entities[3] = &world.Entity{ID: 3, TypeName: "villager", X: 14.5, Y: 70, Z: 10.5}

	tb := &Toolbox{World: w}

	if _, blocked := tb.findBlockingEntity(10, 70, 10); blocked {
		t.Errorf("self entity should not be reported by findBlockingEntity")
	}
	if _, blocked := tb.findBlockingEntity(12, 70, 10); blocked {
		t.Errorf("dropped item should not block placement")
	}
	ent, blocked := tb.findBlockingEntity(14, 70, 10)
	if !blocked || ent.TypeName != "villager" {
		t.Errorf("expected villager blocking (14,70,10), got blocked=%v ent=%+v", blocked, ent)
	}
}

func TestFindPlaceSupportHalfAndDiagnoseNotPlaced(t *testing.T) {
	w := world.New()
	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	ch := &world.Chunk{
		X:        0,
		Z:        0,
		MinY:     world.OverworldMinY,
		Sections: secs,
	}
	w.Chunks[world.ChunkKey{X: 0, Z: 0}] = ch
	planksID := findStateID("oak_planks")
	if planksID == 0 {
		t.Fatal("expected oak_planks in proto.BlockNameByState")
	}
	ch.SetBlockState(1, 69, 0, planksID)
	ch.SetBlockState(2, 69, 0, planksID)
	ch.SetBlockState(2, 70, 0, planksID) // east wall

	tb := &Toolbox{World: w}

	// half="top" should prefer the side face with cy=0.75 over the floor
	supTop, ok := tb.findPlaceSupport(1, 70, 0, 0.5, 71.62, 0.5, false, "top")
	if !ok {
		t.Fatalf("expected support for half=top")
	}
	if supTop.face != 4 || supTop.cy != 0.75 {
		t.Errorf("expected side face 4 with cy=0.75 for half=top, got face=%d cy=%v", supTop.face, supTop.cy)
	}

	// diagnoseNotPlaced should report the east wall oak_planks blocking facing="east"
	supFloor := placeSupport{refX: 1, refY: 69, refZ: 0, face: 1, cx: 0.5, cy: 1.0, cz: 0.5}
	res := tb.diagnoseNotPlaced(1, 70, 0, "east", 1, 0, supFloor, "oak_planks")
	if res["reason"] != "not_placed" || res["used_facing"] != "east" {
		t.Fatalf("unexpected diagnose response: %+v", res)
	}
	hint, _ := res["hint"].(string)
	if !strings.Contains(hint, "oak_planks") || !strings.Contains(hint, "facing") {
		t.Errorf("expected actionable hint mentioning blocking oak_planks and facing, got: %s", hint)
	}

	// Hopper spout targeting: facing="east" should lock onto face=4 (west face of east neighbor) even when floor is closer.
	supHopperEast, ok := tb.findPlaceSupportWithPreference(1, 70, 0, 0.5, 71.62, 0.5, false, "", hopperTargetFace("east"))
	if !ok || supHopperEast.face != 4 || supHopperEast.refX != 2 {
		t.Errorf("expected hopper facing=east to lock onto east neighbor face=4, got ok=%v sup=%+v", ok, supHopperEast)
	}
	supHopperDown, ok := tb.findPlaceSupportWithPreference(1, 70, 0, 0.5, 71.62, 0.5, false, "", hopperTargetFace("down"))
	if !ok || supHopperDown.face != 1 || supHopperDown.refY != 69 {
		t.Errorf("expected hopper facing=down to lock onto floor face=1, got ok=%v sup=%+v", ok, supHopperDown)
	}
}

func TestVanillaSmeltAndEnchantGuardrailsAndBuildValidation(t *testing.T) {
	smeltYes := []string{"beef", "minecraft:porkchop", "potato", "raw_iron", "iron_ore", "cobblestone", "oak_log", "red_terracotta", "iron_chestplate", "ancient_debris"}
	for _, it := range smeltYes {
		if !isVanillaSmeltable(it) {
			t.Errorf("expected %q to be smeltable", it)
		}
	}
	smeltNo := []string{"rotten_flesh", "spider_eye", "bread", "cooked_beef", "coal", "dirt", "diamond", "red_glazed_terracotta", ""}
	for _, it := range smeltNo {
		if isVanillaSmeltable(it) {
			t.Errorf("expected %q NOT to be smeltable", it)
		}
	}

	enchYes := []string{"diamond_pickaxe", "iron_chestplate", "book", "bow", "iron_spear", "fishing_rod", "trident", "mace"}
	for _, it := range enchYes {
		if !isVanillaEnchantable(it) {
			t.Errorf("expected %q to be enchantable", it)
		}
	}
	enchNo := []string{"rotten_flesh", "cobblestone", "iron_ingot", "oak_planks", "elytra", "shield", ""}
	for _, it := range enchNo {
		if isVanillaEnchantable(it) {
			t.Errorf("expected %q NOT to be enchantable", it)
		}
	}

	// useEnchant should fast-reject non-enchantable inventory item before searching for workstation.
	w := world.New()
	w.Inv[36] = world.Slot{Name: "rotten_flesh", Count: 12}
	tb := &Toolbox{World: w}
	if r := tb.useEnchant(context.Background(), map[string]any{"item": "rotten_flesh"}); r["reason"] != "not_enchantable" {
		t.Errorf("expected useEnchant(rotten_flesh) reason=not_enchantable, got %+v", r)
	}

	// Build should validate facing & half parameters early.
	if r := tb.Build(context.Background(), map[string]any{
		"shape": "solid", "item": "oak_stairs", "facing": "sideways",
		"from": []any{0.0, 64.0, 0.0}, "to": []any{1.0, 64.0, 1.0},
	}); r["reason"] != "invalid_params" {
		t.Errorf("expected Build invalid facing -> invalid_params, got %+v", r)
	}
	if r := tb.Build(context.Background(), map[string]any{
		"shape": "solid", "item": "oak_slab", "half": "middle",
		"from": []any{0.0, 64.0, 0.0}, "to": []any{1.0, 64.0, 1.0},
	}); r["reason"] != "invalid_params" {
		t.Errorf("expected Build invalid half -> invalid_params, got %+v", r)
	}
}

func TestPickBestDropDirAvoidsWater(t *testing.T) {
	w := world.New()
	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	ch := &world.Chunk{X: 0, Z: 0, MinY: world.OverworldMinY, Sections: secs}
	w.Chunks[world.ChunkKey{X: 0, Z: 0}] = ch

	grassID := findStateID("grass_block")
	waterID := findStateID("water")
	if grassID == 0 || waterID == 0 {
		t.Fatal("missing grass_block or water state id")
	}
	// Player stands at (8, 70, 8): +X, +Z, -Z are all water; ONLY -X (x=5..7) is dry grass!
	ch.SetBlockState(8, 69, 8, grassID)
	for step := 1; step <= 3; step++ {
		ch.SetBlockState(8+step, 69, 8, waterID)
		ch.SetBlockState(8, 69, 8+step, waterID)
		ch.SetBlockState(8, 69, 8-step, waterID)
		ch.SetBlockState(8-step, 69, 8, grassID)
	}
	tb := &Toolbox{World: w}
	dx, dz := tb.pickBestDropDir(8, 70, 8)
	if dx != -1 || dz != 0 {
		t.Fatalf("expected pickBestDropDir to pick dry land (-1,0) and avoid water, got (%d,%d)", dx, dz)
	}
}

func TestPillarHeadroomGuardsAgainstSuffocation(t *testing.T) {
	w := world.New()
	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	ch := &world.Chunk{X: 0, Z: 0, MinY: world.OverworldMinY, Sections: secs}
	w.Chunks[world.ChunkKey{X: 0, Z: 0}] = ch

	purpurID := findStateID("purpur_block")
	if purpurID == 0 {
		t.Fatal("missing purpur_block state id")
	}
	// Standing at (5.5, 70.0, 5.5) on floor (5, 69, 5), with ceiling right at (5, 72, 5) (ty+2 blocked -> pillaring to 71 puts head in 72!).
	ch.SetBlockState(5, 69, 5, purpurID)
	ch.SetBlockState(5, 72, 5, purpurID)
	w.PositionReady = true
	w.OnGround = true
	w.X, w.Y, w.Z = 5.5, 70.0, 5.5
	w.HeldSlot = 0
	w.Inv[36] = world.Slot{Name: "end_stone", Count: 16}

	tb := &Toolbox{World: w, Ctrl: motion.NewController(nil, w)}
	if tb.hasPillarHeadroom(5.5, 70, 5.5) {
		t.Fatal("expected hasPillarHeadroom=false when (5,72,5) ceiling blocks head after pillar jump")
	}
	res := tb.Place(context.Background(), map[string]any{
		"item": "end_stone", "x": float64(5), "y": float64(70), "z": float64(5), "_no_move": true,
	})
	if res["ok"] == true || res["reason"] != "low_headroom" {
		t.Fatalf("expected Place at feet under low ceiling to abort with low_headroom, got %+v", res)
	}

	// Clear (5,72,5) but add adjacent overhang at (6,72,5) while standing off-center at x=5.82:
	// 3D AABB [5.52..6.12] overlaps x=6, so off-center headroom is false while centered (5.5) headroom is true!
	ch.SetBlockState(5, 72, 5, 0)
	ch.SetBlockState(6, 72, 5, purpurID)
	if tb.hasPillarHeadroom(5.82, 70, 5.5) {
		t.Fatal("expected off-center x=5.82 to detect adjacent overhang collision at (6,72,5)")
	}
	if !tb.hasPillarHeadroom(5.5, 70, 5.5) {
		t.Fatal("expected centered x=5.5 to have full 3D pillar headroom")
	}
}
