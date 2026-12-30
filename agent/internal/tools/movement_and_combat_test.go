package tools

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestEnsureUnstuckAfterTP_SuffocationAndMidAir(t *testing.T) {
	stoneID := blockStateID("stone")
	if stoneID == 0 {
		t.Fatal("missing stone state ID")
	}

	// 1. Without RCON -> false
	tbNoRcon := &Toolbox{World: newTestChunkWorld([2]int{0, 0}), Username: "Moo"}
	if adj, _ := tbNoRcon.ensureUnstuckAfterTP(); adj {
		t.Fatal("expected false without RCON")
	}

	// 2. Suffocating inside solid block -> nudges to nearest 3D safe spot and preserves Nether dimension
	rc1, cmds1, mu1 := startMockRCON(t, "pass", func(string) string { return "" })
	w1 := newTestChunkWorld([2]int{0, 0})
	ch1 := w1.Chunks[world.ChunkKey{X: 0, Z: 0}]
	for x := 3; x <= 7; x++ {
		for z := 3; z <= 7; z++ {
			ch1.SetBlockState(x, 63, z, stoneID)
		}
	}
	ch1.SetBlockState(5, 64, 5, stoneID)
	ch1.SetBlockState(5, 65, 5, stoneID)
	w1.Dimension = "minecraft:the_nether"
	w1.X, w1.Y, w1.Z = 5.5, 64.0, 5.5
	tb1 := &Toolbox{World: w1, RCON: rc1, Username: "Moo"}
	adj, pos := tb1.ensureUnstuckAfterTP()
	if !adj {
		t.Fatal("expected suffocation unstuck to succeed")
	}
	if !tb1.isSafeStand(pos[0], pos[1], pos[2]) {
		t.Fatalf("unstuck pos %v is not safe stand", pos)
	}
	mu1.Lock()
	c1 := append([]string(nil), (*cmds1)...)
	mu1.Unlock()
	if len(c1) != 1 || !strings.HasPrefix(c1[0], "execute in minecraft:the_nether run tp Moo ") {
		t.Fatalf("expected dimension-aware tp in Nether, got %v", c1)
	}

	// 3. Safe standing -> no nudge
	w1.X, w1.Y, w1.Z = 4.5, 64.0, 5.5
	if adj2, _ := tb1.ensureUnstuckAfterTP(); adj2 {
		t.Fatal("expected no unstuck needed when already standing safely")
	}

	// 4. Mid-air 10 blocks above ground in The End -> must preserve minecraft:the_end dimension!
	rc2, cmds2, mu2 := startMockRCON(t, "pass", func(string) string { return "" })
	w2 := newTestChunkWorld([2]int{0, 0})
	ch2 := w2.Chunks[world.ChunkKey{X: 0, Z: 0}]
	for x := 3; x <= 7; x++ {
		for z := 3; z <= 7; z++ {
			ch2.SetBlockState(x, 66, z, stoneID) // safe standing Y = 67
		}
	}
	w2.Dimension = "minecraft:the_end"
	w2.X, w2.Y, w2.Z = 5.5, 76.0, 5.5
	tb2 := &Toolbox{World: w2, RCON: rc2, Username: "Moo"}
	adjEnd, posEnd := tb2.ensureUnstuckAfterTP()
	if !adjEnd || posEnd[1] != 67 {
		t.Fatalf("expected mid-air End snap down to y=67, got adj=%v pos=%v", adjEnd, posEnd)
	}
	mu2.Lock()
	c2 := append([]string(nil), (*cmds2)...)
	mu2.Unlock()
	if len(c2) != 1 || !strings.Contains(c2[0], "execute in minecraft:the_end run ") {
		t.Errorf("mid-air unstuck in The End lost dimension context (would warp to Overworld): %v", c2)
	}

	// 5. Mid-air exactly 4 blocks above solid floor (floor at y=66, standing Y=67, bot at y=70):
	// dy=1..3 (69,68,67) are all air -> midAir=true, and drop starts at 4 (cy=66) skipping cy=67!
	rc3, _, _ := startMockRCON(t, "pass", func(string) string { return "" })
	w3 := newTestChunkWorld([2]int{0, 0})
	ch3 := w3.Chunks[world.ChunkKey{X: 0, Z: 0}]
	for x := 3; x <= 7; x++ {
		for z := 3; z <= 7; z++ {
			ch3.SetBlockState(x, 66, z, stoneID)
		}
	}
	w3.X, w3.Y, w3.Z = 5.5, 70.0, 5.5
	tb3 := &Toolbox{World: w3, RCON: rc3, Username: "Moo"}
	adj4, pos4 := tb3.ensureUnstuckAfterTP()
	if !adj4 || pos4 != [3]int{5, 67, 5} {
		t.Errorf("mid-air 4-block drop above solid floor failed to snap to [5,67,5]: got adj=%v pos=%v", adj4, pos4)
	}
}

func TestSafeTeleportYAndGoHelpers(t *testing.T) {
	stoneID := blockStateID("stone")
	magmaID := blockStateID("magma_block")
	w := newTestChunkWorld([2]int{0, 0})
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	ch.SetBlockState(2, 63, 2, stoneID)
	ch.SetBlockState(2, 64, 2, stoneID)
	ch.SetBlockState(2, 65, 2, stoneID) // safe stand is y=66
	ch.SetBlockState(4, 63, 4, magmaID) // unsafe hazard below y=64

	w.X, w.Y, w.Z = 2.5, 66.0, 2.5
	tb := &Toolbox{World: w, Marks: NewMarkStore(t.TempDir() + "/m.json")}

	if tb.isSafeStand(4, 64, 4) {
		t.Fatal("standing on magma_block must not be safe")
	}
	if tb.isSafeStand(2, -61, 2) || tb.isSafeStand(2, 319, 2) {
		t.Fatal("out-of-bounds Y must not be safe")
	}
	if got := tb.safeTeleportY(2, 2, 64, true); got != 66 {
		t.Fatalf("safeTeleportY obstructed reqY=64 = %v, want 66", got)
	}
	if got := tb.safeTeleportY(99, 99, 80, true); got != 80 {
		t.Fatalf("safeTeleportY unloaded chunk = %v, want 80", got)
	}

	// tpCoordsCmd & dimCmd
	if cmd := tb.tpCoordsCmd(1, 64, 2); cmd != "tp  1.0 64.0 2.0" {
		t.Fatalf("unexpected overworld tpCoordsCmd: %q", cmd)
	}
	w.Dimension = "the_end"
	if cmd := tb.dimCmd("setblock 0 64 0 air"); cmd != "execute in minecraft:the_end run setblock 0 64 0 air" {
		t.Fatalf("unexpected dimCmd: %q", cmd)
	}

	// parseCardinalVec & scaffolds & BlockOps
	if dx, dz := parseCardinalVec("东北"); dx <= 0 || dz >= 0 {
		t.Fatalf("unexpected parseCardinalVec(东北): (%v, %v)", dx, dz)
	}
	if dx, dz := parseCardinalVec("unknown"); dx != 0 || dz != 0 {
		t.Fatalf("expected (0,0) for unknown dir, got (%v,%v)", dx, dz)
	}
	w.Inv[36] = world.Slot{Name: "cobblestone", Count: 12}
	w.Inv[37] = world.Slot{Name: "diamond_pickaxe", Count: 1}
	if !isDisposableScaffold("cobblestone") || isDisposableScaffold("diamond_block") {
		t.Fatal("unexpected isDisposableScaffold result")
	}
	if tb.scaffoldTotalCount() != 12 || tb.findScaffoldItem() != "cobblestone" {
		t.Fatalf("unexpected scaffold count/item")
	}
	ops := tb.BlockOps()
	if !ops.HasScaffold() || ops.ScaffoldCount() != 12 || ops.BreakCostTicks(2, 64, 2) <= 0 {
		t.Fatal("unexpected BlockOps responses")
	}

	// moveResult diagnostics
	rDmg := tb.moveResult("point", motion.GotoResult{Reason: "interrupted_by_damage"})
	if rDmg["reason"] != "interrupted_by_damage" {
		t.Fatalf("unexpected moveResult damage: %+v", rDmg)
	}
	rMsg := tb.moveResult("point", motion.GotoResult{Reason: "interrupted_by_message"})
	if rMsg["reason"] != "interrupted_by_message" {
		t.Fatalf("unexpected moveResult message: %+v", rMsg)
	}
	// low_ceiling: target head at (2, 66, 2) -> (2, 67, 2) air, put block at (2, 66, 2) for target (2, 65, 2)
	ch.SetBlockState(2, 66, 2, stoneID)
	rLow := tb.moveResult("point", motion.GotoResult{Reason: "no_path", Pos: [3]int{2, 66, 2}}, [3]int{2, 65, 2})
	if rLow["blocked_reason"] != "low_ceiling" {
		t.Fatalf("expected low_ceiling, got %+v", rLow)
	}
	rDrop := tb.moveResult("point", motion.GotoResult{Reason: "no_path", Pos: [3]int{2, 70, 2}}, [3]int{2, 65, 4})
	if rDrop["blocked_reason"] != "drop_too_deep" {
		t.Fatalf("expected drop_too_deep, got %+v", rDrop)
	}
	rStep := tb.moveResult("point", motion.GotoResult{Reason: "no_path", Pos: [3]int{2, 65, 2}}, [3]int{2, 68, 4})
	if rStep["blocked_reason"] != "vertical_step_too_high" {
		t.Fatalf("expected vertical_step_too_high, got %+v", rStep)
	}

	// Go error branches without network packets
	if res := tb.Go(context.Background(), map[string]any{"mode": "tp"}); res["reason"] != "tp_disabled" {
		t.Fatalf("expected tp_disabled, got %+v", res)
	}
	if res := tb.Go(context.Background(), map[string]any{"mode": "target", "target": "ender_dragon"}); res["reason"] != "target_not_found" {
		t.Fatalf("expected target_not_found, got %+v", res)
	}
	if res := tb.Go(context.Background(), map[string]any{"mode": "point", "mark": "missing"}); res["reason"] != "mark_not_found" {
		t.Fatalf("expected mark_not_found, got %+v", res)
	}
	if res := tb.Go(context.Background(), map[string]any{"mode": "point"}); res["reason"] != "invalid_coords" {
		t.Fatalf("expected invalid_coords, got %+v", res)
	}
}

func TestUseAttackBoundsAndSleepEquipDrop(t *testing.T) {
	w := newTestChunkWorld([2]int{0, 0})
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	cobbleID := blockStateID("cobblestone")
	bedID := blockStateID("red_bed")

	w.EntityID = 1
	w.X, w.Y, w.Z = 0.5, 64.0, 0.5
	w.Health = 20
	tb := &Toolbox{World: w, Ctrl: motion.NewController(nil, w)}

	// 1. Unknown action
	if r := tb.Use(context.Background(), map[string]any{"action": "dance"}); r["ok"] != false {
		t.Fatalf("expected unknown_use error, got %+v", r)
	}

	// 2. No target
	if r := tb.useAttack(context.Background(), map[string]any{}); r["reason"] != "no_target" {
		t.Fatalf("expected no_target, got %+v", r)
	}

	// 3. Distant target without bow -> out_of_melee_reach
	w.Entities[10] = &world.Entity{ID: 10, TypeName: "ghast", X: 0.5, Y: 90, Z: 30.5}
	if r := tb.useAttack(context.Background(), map[string]any{}); r["reason"] != "out_of_melee_reach" {
		t.Fatalf("expected out_of_melee_reach, got %+v", r)
	}

	// 4. Enderman + bow -> arrow_immune
	w.Inv[36] = world.Slot{Name: "bow", Count: 1}
	w.Inv[37] = world.Slot{Name: "arrow", Count: 16}
	w.Entities[11] = &world.Entity{ID: 11, TypeName: "enderman", X: 0.5, Y: 64, Z: 5.5}
	if r := tb.useAttack(context.Background(), map[string]any{"target": "enderman", "item": "bow"}); r["reason"] != "arrow_immune" {
		t.Fatalf("expected arrow_immune, got %+v", r)
	}

	// 5. Dead player (Health == 0) melee -> returns ok=false reason="dead"
	delete(w.Entities, 10)
	delete(w.Entities, 11)
	w.Inv[36] = world.Slot{}
	w.Inv[37] = world.Slot{}
	w.Health = 0
	w.Entities[12] = &world.Entity{ID: 12, TypeName: "zombie", X: 1.5, Y: 64, Z: 0.5}
	if r := tb.useAttack(context.Background(), map[string]any{"target": "zombie"}); r["ok"] != false || r["reason"] != "dead" {
		t.Fatalf("expected dead stop when Health=0, got %+v", r)
	}

	// 6. Dead player (Health == 0) with bow+arrows vs ranged target -> should NOT fire/aim bow when dead!
	delete(w.Entities, 12)
	w.Inv[36] = world.Slot{Name: "bow", Count: 1}
	w.Inv[37] = world.Slot{Name: "arrow", Count: 16}
	ch.SetBlockState(0, 64, 2, cobbleID)
	ch.SetBlockState(0, 65, 2, cobbleID)
	ch.SetBlockState(0, 66, 2, cobbleID)
	w.Entities[13] = &world.Entity{ID: 13, TypeName: "ghast", X: 0.5, Y: 64, Z: 10.5}
	if r := tb.useAttack(context.Background(), map[string]any{"target": "ghast"}); r["reason"] != "dead" {
		t.Errorf("useAttack with bow while dead (Health=0) returned reason=%v instead of 'dead'", r["reason"])
	}

	// 7. Sleep dimension & bed checks
	w.Dimension = "minecraft:the_nether"
	if r := tb.useSleep(context.Background(), map[string]any{}); r["reason"] != "wrong_dimension" {
		t.Fatalf("expected wrong_dimension in nether, got %+v", r)
	}
	w.Dimension = "minecraft:overworld"
	if r := tb.useSleep(context.Background(), map[string]any{}); r["reason"] != "not_a_bed" {
		t.Fatalf("expected not_a_bed, got %+v", r)
	}
	// Occupied bed
	var occBedID int32
	for id := int32(1); id <= proto.MaxBlockStateID; id++ {
		if proto.BlockNameByState(id) == "red_bed" && (proto.BlockFlagsByState(id)&proto.BlockFlagOccupied) != 0 {
			occBedID = id
			break
		}
	}
	if occBedID != 0 && bedID != 0 {
		ch.SetBlockState(1, 64, 0, occBedID)
		if r := tb.useSleep(context.Background(), map[string]any{"x": float64(1), "y": float64(64), "z": float64(0)}); r["reason"] != "bed_occupied" {
			t.Fatalf("expected bed_occupied, got %+v", r)
		}
	}

	// 8. Equip validation & RCON equip to offhand + Drop full-inv RCON fallback
	rc, _, _ := startMockRCON(t, "pass", func(cmd string) string {
		if strings.HasPrefix(cmd, "data get entity ") {
			return ""
		}
		return "ok"
	})
	tbR := &Toolbox{World: world.New(), RCON: rc, Username: "Moo"}
	if r := tbR.useEquipSingle(map[string]any{}); r["reason"] != "missing_item" {
		t.Fatalf("expected missing_item, got %+v", r)
	}
	if r := tbR.useEquipSingle(map[string]any{"item": "shield", "slot": "nose"}); r["reason"] != "invalid_slot" {
		t.Fatalf("expected invalid_slot, got %+v", r)
	}
	if r := tbR.useEquipSingle(map[string]any{"item": "shield", "slot": "off-hand"}); r["reason"] != "no_item" {
		t.Fatalf("expected no_item, got %+v", r)
	}
	tbR.World.Inv[10] = world.Slot{Name: "dirt", Count: 1}
	if r := tbR.useEquipSingle(map[string]any{"item": "dirt", "slot": "head"}); r["reason"] != "incompatible_slot" {
		t.Fatalf("expected incompatible_slot, got %+v", r)
	}
	tbR.World.Inv[11] = world.Slot{Name: "shield", Count: 1}
	if r := tbR.useEquipSingle(map[string]any{"item": "shield", "slot": "off-hand"}); r["ok"] != true {
		t.Fatalf("expected off-hand equip ok, got %+v", r)
	}

	// Drop empty_hand, no_item, and full 37-slot RCON fallback
	if r := tbR.useDropSingle(map[string]any{}); r["reason"] != "empty_hand" {
		t.Fatalf("expected empty_hand, got %+v", r)
	}
	if r := tbR.useDropSingle(map[string]any{"item": "nether_star"}); r["reason"] != "no_item" {
		t.Fatalf("expected no_item, got %+v", r)
	}
	for i := 9; i <= 45; i++ {
		tbR.World.Inv[i] = world.Slot{Name: "stone", Count: 4}
	}
	tbR.World.Inv[12] = world.Slot{Name: "rotten_flesh", Count: 8}
	if r := tbR.useDropSingle(map[string]any{"item": "rotten_flesh"}); r["ok"] != true || r["dropped"] != "rotten_flesh" {
		t.Fatalf("expected full-inv RCON drop fallback to succeed, got %+v", r)
	}

	// foodPriority & isBeneficialPotion
	if foodPriority("cooked_beef") <= foodPriority("rotten_flesh") || foodPriority("unknown_nonfood") != 0 {
		t.Fatal("unexpected foodPriority ordering")
	}
	if !isBeneficialPotion("long_fire_resistance") || isBeneficialPotion("poison") {
		t.Fatal("unexpected isBeneficialPotion result")
	}
}

func TestContainerAndWorkstationAndDigPlaceBuild(t *testing.T) {
	w := newTestChunkWorld([2]int{0, 0})
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	chestID := blockStateID("chest")
	barrelID := blockStateID("barrel")
	furnaceID := blockStateID("furnace")
	stoneID := blockStateID("stone")
	lavaID := blockStateID("lava")

	ch.SetBlockState(2, 64, 0, chestID)
	ch.SetBlockState(3, 64, 0, chestID) // double chest
	ch.SetBlockState(6, 64, 0, barrelID)
	ch.SetBlockState(0, 64, 2, furnaceID)
	ch.SetBlockState(5, 64, 5, stoneID)
	ch.SetBlockState(5, 65, 5, lavaID)

	w.EntityID = 1
	w.X, w.Y, w.Z = 2.5, 64.0, 1.5
	w.Entities[2] = &world.Entity{ID: 2, TypeName: "villager", X: 2.5, Y: 64, Z: 2.5}

	rc, _, _ := startMockRCON(t, "pass", func(cmd string) string {
		if strings.Contains(cmd, "data get block 2 64 0 Items") {
			return `[{Slot: 0b, count: 10, id: "minecraft:cobblestone"}]`
		}
		if strings.Contains(cmd, "data get block 3 64 0 Items") {
			return `[{Slot: 1b, count: 2, id: "minecraft:diamond"}]`
		}
		if strings.Contains(cmd, "data get block 0 64 2 Items") {
			return `[{Slot: 0b, count: 4, id: "minecraft:raw_iron"}, {Slot: 2b, count: 3, id: "minecraft:iron_ingot"}]`
		}
		if strings.HasPrefix(cmd, "data get entity ") {
			return ""
		}
		return "ok"
	})

	tb := &Toolbox{World: w, Ctrl: motion.NewController(nil, w), RCON: rc, Username: "Moo"}

	// Double chest vs barrel
	if pos := tb.chestPositions(2, 64, 0); len(pos) != 2 {
		t.Fatalf("expected double chest positions len=2, got %+v", pos)
	}
	if pos := tb.chestPositions(6, 64, 0); len(pos) != 1 {
		t.Fatalf("expected barrel positions len=1, got %+v", pos)
	}

	if maxStackSize("ender_pearl") != 16 || !isFuelItem("coal") || isFuelItem("stone") {
		t.Fatal("unexpected maxStackSize/isFuelItem")
	}

	// useChest pre-window validation (not_found, too_far, rcon_unavailable) & SNBT parsers
	tbNoChest := &Toolbox{World: world.New(), Ctrl: motion.NewController(nil, world.New())}
	if r := tbNoChest.useChest(context.Background(), map[string]any{"op": "inspect"}); r["reason"] != "not_found" {
		t.Fatalf("expected not_found, got %+v", r)
	}
	tbNoRcon := &Toolbox{World: w, Ctrl: motion.NewController(nil, w)}
	if r := tbNoRcon.useChest(context.Background(), map[string]any{"op": "inspect", "x": float64(2), "y": float64(64), "z": float64(0)}); r["reason"] != "rcon_unavailable" {
		t.Fatalf("expected rcon_unavailable, got %+v", r)
	}
	w.X, w.Y, w.Z = 10.5, 64.0, 10.5
	if r := tb.useChest(context.Background(), map[string]any{"op": "inspect", "x": float64(2), "y": float64(64), "z": float64(0)}); r["reason"] != "too_far" {
		t.Fatalf("expected too_far, got %+v", r)
	}
	w.X, w.Y, w.Z = 2.5, 64.0, 1.5

	// parseContainerSlotsAt & summarizeSlots
	parsedSlots := parseContainerSlotsAt(`[{Slot: 0b, count: 10, id: "minecraft:cobblestone"}, {Slot: 1b, count: 2, id: "minecraft:diamond"}]`, [3]int{2, 64, 0})
	tot, sumMap := summarizeSlots(parsedSlots)
	if tot != 12 || sumMap["cobblestone"] != 10 || sumMap["diamond"] != 2 {
		t.Fatalf("unexpected summarizeSlots: total=%d map=%+v", tot, sumMap)
	}

	// useSmelt pre-window validation (no_furnace, rcon_unavailable, too_far) & parseFurnaceSNBT
	if r := tbNoChest.useSmelt(context.Background(), map[string]any{"op": "inspect"}); r["reason"] != "no_furnace" {
		t.Fatalf("expected no_furnace, got %+v", r)
	}
	if r := tbNoRcon.useSmelt(context.Background(), map[string]any{"op": "inspect", "x": float64(0), "y": float64(64), "z": float64(2)}); r["reason"] != "rcon_unavailable" {
		t.Fatalf("expected rcon_unavailable on smelt, got %+v", r)
	}
	inS, fuelS, outS := parseFurnaceSNBT(`[{Slot: 0b, count: 4, id: "minecraft:raw_iron"}, {Slot: 1b, count: 2, id: "minecraft:coal"}, {Slot: 2b, count: 3, id: "minecraft:iron_ingot"}]`)
	if inS != "raw_ironx4" || fuelS != "coalx2" || outS != "iron_ingotx3" {
		t.Fatalf("unexpected parseFurnaceSNBT: %v %v %v", inS, fuelS, outS)
	}

	// Workstation checks
	if mapPlayerSlotToContainer(9, 3) != 3 || mapPlayerSlotToContainer(36, 3) != 30 {
		t.Fatal("unexpected mapPlayerSlotToContainer")
	}
	if r := tb.useEnchant(context.Background(), map[string]any{}); r["reason"] != "missing_item" {
		t.Fatalf("expected missing_item, got %+v", r)
	}
	if r := tb.useAnvil(context.Background(), map[string]any{"item": "iron_sword"}); r["reason"] != "workstation_not_found" {
		t.Fatalf("expected workstation_not_found, got %+v", r)
	}
	if r := tb.useSmith(context.Background(), map[string]any{"item": "diamond_sword"}); r["reason"] != "missing_args" {
		t.Fatalf("expected missing_args, got %+v", r)
	}
	if r := tb.useGrind(context.Background(), map[string]any{}); r["reason"] != "missing_item" {
		t.Fatalf("expected missing_item, got %+v", r)
	}
	if r := tb.useStonecut(context.Background(), map[string]any{}); r["reason"] != "missing_item" {
		t.Fatalf("expected missing_item, got %+v", r)
	}

	// useCraft validation
	if r := tb.useCraft(context.Background(), map[string]any{}); r["reason"] != "missing_item" {
		t.Fatalf("expected missing_item, got %+v", r)
	}
	if r := tb.useCraft(context.Background(), map[string]any{"item": "not_a_real_item_xyz"}); r["reason"] != "unknown_recipe" {
		t.Fatalf("expected unknown_recipe, got %+v", r)
	}
	if r := tb.useCraft(context.Background(), map[string]any{"item": "chest"}); r["reason"] != "missing_ingredients" {
		t.Fatalf("expected missing_ingredients, got %+v", r)
	}

	// Dig helpers & validation
	if !tb.hasAdjacentLava(5, 64, 5) || tb.hasAdjacentLava(0, 64, 0) {
		t.Fatal("unexpected hasAdjacentLava")
	}
	w.Inv[9] = world.Slot{Name: "iron_pickaxe", Count: 1}
	if tool := tb.bestAvailableToolName("stone"); tool != "iron_pickaxe" {
		t.Fatalf("expected iron_pickaxe for stone, got %q", tool)
	}
	posList := [][3]int{{5, 64, 5}, {1, 64, 1}, {1, 66, 1}, {1, 65, 1}}
	sortBatchDigPositions(posList, 0.5, 65.0, 0.5)
	if posList[0] != [3]int{1, 66, 1} || posList[1] != [3]int{1, 65, 1} {
		t.Fatalf("expected nearest column eye-level-first, got %+v", posList)
	}
	if r := tb.Dig(context.Background(), map[string]any{}); r["reason"] != "missing_target" {
		t.Fatalf("expected missing_target, got %+v", r)
	}
	w.GameMode = "adventure"
	if r := tb.Dig(context.Background(), map[string]any{"block": "stone"}); r["reason"] != "adventure_mode" {
		t.Fatalf("expected adventure_mode on Dig, got %+v", r)
	}
	if r := tb.Place(context.Background(), map[string]any{"item": "stone"}); r["reason"] != "adventure_mode" {
		t.Fatalf("expected adventure_mode on Place, got %+v", r)
	}
	w.GameMode = "survival"

	// Place validation
	if r := tb.Place(context.Background(), map[string]any{}); r["reason"] != "missing_item" {
		t.Fatalf("expected missing_item, got %+v", r)
	}
	if r := tb.Place(context.Background(), map[string]any{"item": "stone", "facing": "diagonal"}); r["reason"] != "invalid_params" {
		t.Fatalf("expected invalid facing error, got %+v", r)
	}
	if r := tb.Place(context.Background(), map[string]any{"item": "stone", "half": "mid"}); r["reason"] != "invalid_params" {
		t.Fatalf("expected invalid half error, got %+v", r)
	}
	if r := tb.Place(context.Background(), map[string]any{"item": "obsidian"}); r["reason"] != "no_item" {
		t.Fatalf("expected no_item, got %+v", r)
	}

	// Build validation & already-built skip
	if _, ok := parsePos3([]any{1.0, 2.0}); ok {
		t.Fatal("expected parsePos3 to reject len 2")
	}
	if r := tb.Build(context.Background(), map[string]any{"shape": "box"}); r["reason"] != "missing_item" {
		t.Fatalf("expected missing_item, got %+v", r)
	}
	if r := tb.Build(context.Background(), map[string]any{"shape": "blocks", "item": "stone"}); r["reason"] != "missing_blocks" {
		t.Fatalf("expected missing_blocks, got %+v", r)
	}
	if r := tb.Build(context.Background(), map[string]any{"shape": "box", "item": "stone"}); r["reason"] != "missing_bounds" {
		t.Fatalf("expected missing_bounds, got %+v", r)
	}
	if r := tb.Build(context.Background(), map[string]any{
		"shape": "box", "item": "stone",
		"from": []any{0.0, 64.0, 0.0}, "to": []any{10.0, 74.0, 10.0},
	}); r["reason"] != "too_large" {
		t.Fatalf("expected too_large, got %+v", r)
	}
	// Already built single block -> skipped == 1, ok == true
	if r := tb.Build(context.Background(), map[string]any{
		"shape":  "blocks",
		"item":   "stone",
		"blocks": []any{[]any{5.0, 64.0, 5.0}},
	}); r["ok"] != true || r["skipped"] != 1 {
		t.Fatalf("expected skipped=1 ok=true, got %+v", r)
	}
	_ = math.Abs(0)
}
