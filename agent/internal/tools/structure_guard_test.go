package tools

import (
	"path/filepath"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestPlanHouseLayout(t *testing.T) {
	p, why := planHouse([3]int{0, 64, 0}, [3]int{6, 64, 6}, houseOptions{WallItem: "oak_planks", Height: 3, DoorSide: "south"})
	if why != "" {
		t.Fatalf("unexpected plan error: %s", why)
	}
	if len(p.Floor) != 49 || len(p.Roof) != 81 {
		t.Fatalf("floor=%d roof=%d, want 49/81", len(p.Floor), len(p.Roof))
	}
	if p.Door != [3]int{3, 65, 6} {
		t.Fatalf("door at %v", p.Door)
	}
	for _, w := range append(append([][3]int{}, p.Walls...), p.Windows...) {
		if w[0] == p.Door[0] && w[2] == p.Door[2] && (w[1] == 65 || w[1] == 66) {
			t.Fatalf("wall/window blocks the doorway: %v", w)
		}
		if w[1] < 65 || w[1] > 67 {
			t.Fatalf("wall outside height: %v", w)
		}
	}
	if len(p.Windows) == 0 {
		t.Fatalf("expected windows on non-door sides")
	}
	for _, w := range p.Windows {
		if w[2] == 6 {
			t.Fatalf("window on the door side: %v", w)
		}
	}
	// perimeter 24 cells * 3 high = 72, minus 2 doorway cells, minus windows.
	if got := len(p.Walls) + len(p.Windows); got != 24*3-2 {
		t.Fatalf("walls+windows=%d want %d", got, 24*3-2)
	}
	if _, why := planHouse([3]int{0, 64, 0}, [3]int{3, 64, 3}, houseOptions{}); why == "" {
		t.Fatalf("4x4 footprint must be rejected")
	}
}

func TestStructureProtection(t *testing.T) {
	w := newTestChunkWorld()
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	set := func(x, y, z int, n string) { ch.SetBlockState(x, y, z, blockStateID(n)) }
	set(2, 63, 2, "stone")
	set(3, 63, 2, "oak_planks")
	set(4, 63, 2, "farmland")
	set(5, 63, 2, "grass_block")
	set(6, 63, 2, "cobblestone")
	set(8, 63, 2, "dirt")
	wm := NewWorldMemoryStore(filepath.Join(t.TempDir(), "world_memory.json"))
	tb := &Toolbox{World: w, WorldMem: wm}

	if tb.structureProtection(2, 63, 2, "stone") != "" {
		t.Fatalf("plain stone away from any base must be diggable")
	}
	if tb.structureProtection(3, 63, 2, "oak_planks") != "protected_structure" {
		t.Fatalf("planks must be protected")
	}
	if tb.structureProtection(4, 63, 2, "farmland") != "protected_farmland" {
		t.Fatalf("farmland must be protected")
	}
	// Cobblestone is natural-looking: only protected once registered by the build tool.
	if tb.structureProtection(6, 63, 2, "cobblestone") != "" {
		t.Fatalf("unregistered cobblestone is ordinary terrain")
	}
	tb.markPlaced("overworld", [][3]int{{6, 63, 2}})
	if tb.structureProtection(6, 63, 2, "cobblestone") != "protected_structure" {
		t.Fatalf("placed cobblestone must be protected")
	}
	tb.unmarkPlaced("overworld", 6, 63, 2)
	if tb.structureProtection(6, 63, 2, "cobblestone") != "" {
		t.Fatalf("unmarked cobblestone is ordinary again")
	}
	// Base-anchored terrain protection.
	wm.pois["overworld:0,64,0"] = POI{Key: "overworld:0,64,0", Dim: "overworld", Kind: "bed", Block: "white_bed", Pos: [3]int{0, 64, 0}}
	tb.homeCache = homeAnchorCache{}
	if tb.structureProtection(8, 63, 2, "dirt") != "protected_home_terrain" {
		t.Fatalf("surface dirt around the base must be protected")
	}
	if tb.structureProtection(2, 63, 2, "stone") != "protected_structure_support" {
		t.Fatalf("stone hugging the planks next to the base must be protected")
	}
	// Crops growing on farmland inside the home zone must stay harvestable.
	set(9, 64, 2, "wheat")
	set(9, 63, 2, "farmland")
	if got := tb.structureProtection(9, 64, 2, "wheat"); got != "" {
		t.Fatalf("wheat on farmland near base must be harvestable, got %q", got)
	}
	if tb.structureProtection(9, 63, 2, "farmland") != "protected_farmland" {
		t.Fatalf("farmland itself stays protected")
	}
	if !withForceDigOK(t) {
		t.Fatalf("force flag broken")
	}
}

func withForceDigOK(t *testing.T) bool {
	t.Helper()
	ctx := withForceDig(t.Context())
	return isForceDig(ctx) && !isForceDig(t.Context())
}

func TestPlanFocusCoherence(t *testing.T) {
	cases := map[string]string{
		"水边开垦并播种≥16格农田":          "farm",
		"骨粉催熟收割并合成面包/烤食，非腐肉食物≥8": "farm",
		"存冗余建材入近箱，背包压到≤24格":      "base",
		"下矿找铁和钻石，掘进矿道":           "mine",
		"砍原木16根":                 "wood",
		"随便逛逛":                   "",
	}
	for text, want := range cases {
		if got := classifyPlanFocus(text); got != want {
			t.Fatalf("classifyPlanFocus(%q)=%q want %q", text, got, want)
		}
	}
	// farming plan: no aimless gathering/wandering, upkeep still allowed.
	if planAlignedGoal("farm", CruiseGoalCandidate{Kind: "explore"}) ||
		planAlignedGoal("farm", CruiseGoalCandidate{Kind: "gather", Target: "iron_ore"}) ||
		planAlignedGoal("farm", CruiseGoalCandidate{Kind: "gather", Target: "log"}) {
		t.Fatalf("off-plan goals must be rejected under farm focus")
	}
	if !planAlignedGoal("farm", CruiseGoalCandidate{Kind: "eat"}) || !planAlignedGoal("farm", CruiseGoalCandidate{Kind: "stash"}) {
		t.Fatalf("upkeep goals must always be allowed")
	}
	if !planAlignedGoal("mine", CruiseGoalCandidate{Kind: "gather", Target: "iron_ore"}) || !planAlignedGoal("survival", CruiseGoalCandidate{Kind: "explore"}) {
		t.Fatalf("on-plan / no-plan goals must be allowed")
	}
	if got := filterGatherForFocus("build", []string{"iron_ore", "coal_ore", "log"}); len(got) != 1 || got[0] != "log" {
		t.Fatalf("build focus should only gather logs, got %v", got)
	}
	tb := &Toolbox{Todos: NewTodoStore(filepath.Join(t.TempDir(), "todos.json"))}
	tb.Todos.Replace([]TodoItem{{Text: "播种农田", Status: "in_progress"}})
	if got := tb.resolveAutoFocus("survival"); got != "farm" {
		t.Fatalf("resolveAutoFocus=%q want farm", got)
	}
	if got := tb.resolveAutoFocus("mine"); got != "mine" {
		t.Fatalf("explicit focus must win, got %q", got)
	}
}

func TestNearestDryStand(t *testing.T) {
	// Shore: solid dry cells at x>=4 (any z), everything else is water.
	stand := func(x, y, z int) bool { return y == 62 && x >= 4 }
	got, ok := nearestDryStand(0, 62, 0, 16, stand)
	if !ok || got != [3]int{4, 62, 0} {
		t.Fatalf("nearest dry stand = %v ok=%v, want [4 62 0]", got, ok)
	}
	if _, ok := nearestDryStand(0, 62, 0, 3, stand); ok {
		t.Fatalf("shore beyond radius must not be found")
	}
	if !isAquaticBlock("kelp_plant") || isAquaticBlock("stone") {
		t.Fatalf("aquatic block classification wrong")
	}
}

func TestTillHeadroom(t *testing.T) {
	w := newTestChunkWorld()
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	set := func(x, y, z int, n string) { ch.SetBlockState(x, y, z, blockStateID(n)) }
	set(1, 63, 1, "grass_block") // air above -> tillable
	set(3, 63, 1, "grass_block")
	set(3, 64, 1, "short_grass") // replaceable plant above -> tillable after clearing
	set(5, 63, 1, "grass_block")
	set(5, 64, 1, "oak_log") // solid above -> not tillable
	tb := &Toolbox{World: w}
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	if !tb.tillHeadroomLocked(1, 63, 1) || !tb.tillHeadroomLocked(3, 63, 1) {
		t.Fatalf("air / replaceable plant above must be tillable")
	}
	if tb.tillHeadroomLocked(5, 63, 1) {
		t.Fatalf("log above must not be tillable")
	}
	if !isHoeTillable("grass_block") || isHoeTillable("stone") {
		t.Fatalf("hoe tillable classification wrong")
	}
}

func TestIncrementalChunkScanAndSupplyCache(t *testing.T) {
	w := newTestChunkWorld()
	w.PositionReady = true
	w.X, w.Y, w.Z = 4.5, 64, 4.5
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	ch.SetBlockState(2, 64, 2, blockStateID("crafting_table"))

	wm := NewWorldMemoryStore(filepath.Join(t.TempDir(), "wm.json"))
	if added := wm.ScanLoadedChunks(w); added != 1 || wm.ChunksScanned.Load() != 1 || wm.ChunksSkipped.Load() != 0 {
		t.Fatalf("first scan unexpected: added=%d scanned=%d skipped=%d", added, wm.ChunksScanned.Load(), wm.ChunksSkipped.Load())
	}
	// Second scan with no block changes must skip the chunk in O(1) via ch.Rev gate!
	if added := wm.ScanLoadedChunks(w); added != 0 || wm.ChunksScanned.Load() != 1 || wm.ChunksSkipped.Load() != 1 {
		t.Fatalf("second scan must skip unchanged chunk: added=%d scanned=%d skipped=%d", added, wm.ChunksScanned.Load(), wm.ChunksSkipped.Load())
	}
	// Breaking the crafting_table bumps ch.Rev -> next scan re-scans ONLY that dirty chunk and prunes the stale POI.
	ch.SetBlockState(2, 64, 2, 0)
	wm.ScanLoadedChunks(w)
	if _, found := wm.FindNearest("overworld", 4.5, 64, 4.5, "workstation", "crafting_table", 32); found {
		t.Fatalf("broken crafting_table POI must be pruned when chunk rev bumps")
	}

	// ProbeWorldSupply revision-cache test.
	ch.SetBlockState(3, 64, 3, blockStateID("furnace"))
	tb := &Toolbox{World: w, WorldMem: wm}
	s1 := tb.ProbeWorldSupply()
	s2 := tb.ProbeWorldSupply()
	if !s1.HasNearbyFurnace || !s2.HasNearbyFurnace || tb.SupplyMisses.Load() != 1 || tb.SupplyHits.Load() != 1 {
		t.Fatalf("supply cache unexpected: s1=%+v hits=%d misses=%d", s1, tb.SupplyHits.Load(), tb.SupplyMisses.Load())
	}
}

func TestPlanFarmLayout(t *testing.T) {
	p, why := planFarm([3]int{0, 64, 0}, [3]int{8, 64, 8})
	if why != "" {
		t.Fatalf("plan error: %s", why)
	}
	if p.Water != [3]int{4, 64, 4} || len(p.Soil) != 80 {
		t.Fatalf("water=%v soil=%d, want [4 64 4] / 80", p.Water, len(p.Soil))
	}
	for _, s := range p.Soil {
		if s == p.Water {
			t.Fatalf("water cell must not be soil")
		}
		if abs(s[0]-p.Water[0]) > 4 || abs(s[2]-p.Water[2]) > 4 {
			t.Fatalf("soil %v outside hydration range", s)
		}
	}
	// ring = perimeter of 11x11 (40 cells) minus 4 corners minus 1 gate.
	if len(p.Ring) != 35 || len(p.Corners) != 4 {
		t.Fatalf("ring=%d corners=%d", len(p.Ring), len(p.Corners))
	}
	if _, why := planFarm([3]int{0, 64, 0}, [3]int{9, 64, 9}); why == "" {
		t.Fatalf("10x10 exceeds a single water source's reach and must be rejected")
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func TestStructureRegistryAndDiff(t *testing.T) {
	w := newTestChunkWorld()
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	set := func(x, y, z int, n string) { ch.SetBlockState(x, y, z, blockStateID(n)) }
	set(1, 64, 1, "oak_planks")
	set(2, 64, 1, "oak_planks")
	// (3,64,1) deliberately left as air -> damaged wall; (4,63,1) dirt where farmland is expected.
	set(4, 63, 1, "dirt")
	set(5, 63, 1, "farmland")
	w.X, w.Y, w.Z = 2.5, 64, 2.5
	dir := t.TempDir()
	tb := &Toolbox{World: w, WorldMem: NewWorldMemoryStore(filepath.Join(dir, "world_memory.json"))}
	tb.registerStructure(StructureRecord{ID: "house:test", Kind: "house", Dim: "overworld", Blocks: []StructBlock{
		{Pos: [3]int{1, 64, 1}, Item: "oak_planks"},
		{Pos: [3]int{2, 64, 1}, Item: "oak_planks"},
		{Pos: [3]int{3, 64, 1}, Item: "oak_planks"},
		{Pos: [3]int{4, 63, 1}, Kind: "till", Item: "farmland"},
		{Pos: [3]int{5, 63, 1}, Kind: "till", Item: "farmland"},
	}})
	recs := tb.structureRecords("overworld")
	if len(recs) != 1 {
		t.Fatalf("records=%d", len(recs))
	}
	miss := tb.missingBlocks(recs[0])
	if len(miss) != 2 {
		t.Fatalf("missing=%v want 2 (air wall cell + untilled soil)", miss)
	}
	sts := tb.structureStatuses("overworld", 2.5, 64, 2.5, 64)
	if len(sts) != 1 || sts[0].Missing != 2 || sts[0].Total != 5 {
		t.Fatalf("status=%+v", sts)
	}
	// Reload from disk: registry must persist across restarts.
	tb2 := &Toolbox{World: w, WorldMem: NewWorldMemoryStore(filepath.Join(dir, "world_memory.json"))}
	if got := tb2.structureRecords("overworld"); len(got) != 1 || len(got[0].Blocks) != 5 {
		t.Fatalf("persistence broken: %+v", got)
	}
	if !blockSatisfiesState(0, "wall_torch", StructBlock{Item: "torch"}) || blockSatisfiesState(0, "air", StructBlock{Item: "oak_planks"}) {
		t.Fatalf("blockSatisfiesState wrong")
	}
	// Repair with nothing in the inventory reports missing materials instead of failing silently.
	res := tb.RepairStructures(t.Context(), map[string]any{})
	need, _ := res["need_materials"].(map[string]int)
	if need["oak_planks"] != 1 || need["hoe"] != 1 {
		t.Fatalf("repair result=%v", res)
	}
}

func TestVillageFarmSelfHealingUnplugAndScopedBed(t *testing.T) {
	w := newTestChunkWorld()
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	set := func(x, y, z int, n string) { ch.SetBlockState(x, y, z, blockStateID(n)) }

	// Fill surrounding village lawn at y=63 with grass_block (including x=9..12 within 4m of water at x=6).
	for x := 1; x <= 14; x++ {
		for z := 1; z <= 14; z++ {
			set(x, 62, z, "dirt")
			set(x, 63, z, "grass_block")
		}
	}
	// Build a damaged village farm at x=3..9, z=3..11 (oak_log border with a missing log gap at x=9,z=6,
	// central water channel at x=6,z=4..10 plugged by cobblestone at (6,63,8), composter at (4,64,4),
	// surviving farmland at (4,63,6),(5,63,10),(7,63,5),(8,63,9), and trampled dirt/grass inside).
	for x := 3; x <= 9; x++ {
		set(x, 63, 3, "oak_log")
		set(x, 63, 11, "oak_log")
	}
	for z := 4; z <= 10; z++ {
		set(3, 63, z, "oak_log")
		if z != 6 { // simulate missing border log opening onto village lawn
			set(9, 63, z, "oak_log")
		}
		set(6, 63, z, "water")
	}
	set(6, 63, 8, "cobblestone") // scaffold plug inside irrigation trench!
	set(4, 63, 4, "dirt")
	set(4, 64, 4, "composter") // village composter must not be tilled under

	surviving := [][3]int{{4, 63, 6}, {5, 63, 10}, {7, 63, 5}, {8, 63, 9}}
	for _, f := range surviving {
		set(f[0], f[1], f[2], "farmland")
		set(f[0], f[1]+1, f[2], "wheat")
	}
	set(5, 63, 6, "dirt")
	set(7, 63, 7, "grass_block")

	w.PositionReady = true
	w.X, w.Y, w.Z = 5.5, 64.0, 6.5
	tb := &Toolbox{World: w, WorldMem: NewWorldMemoryStore(filepath.Join(t.TempDir(), "wm.json"))}

	plugs := tb.findPluggedIrrigationBlocks(6, 64, 7, 10)
	if len(plugs) != 1 || plugs[0] != [3]int{6, 63, 8} {
		t.Fatalf("expected plugged irrigation block [6 63 8], got %v", plugs)
	}

	// Simulate unplugging water and verify scoped farm-bed retilling.
	set(6, 63, 8, "water")
	toTill := tb.collectFarmBedTillable(6, 64, 7, 12)
	if len(toTill) == 0 {
		t.Fatalf("expected trampled farm bed cells to be collected")
	}
	for _, p := range toTill {
		if p[0] < 4 || p[0] > 8 || p[2] < 4 || p[2] > 10 || p[0] == 6 {
			t.Fatalf("collectFarmBedTillable leaked outside farm bed or into water trench: %v", p)
		}
		if p == [3]int{4, 63, 4} {
			t.Fatalf("must not attempt to till dirt underneath composter at [4 63 4]")
		}
	}

	// Verify observe(mode="match", block="farmland") aliases block->volume instead of matching dirt floors.
	obs := tb.observeMatch(map[string]any{"mode": "match", "block": "farmland", "radius": float64(10)})
	if okv, _ := obs["ok"].(bool); !okv {
		t.Fatalf("observe match failed: %v", obs)
	}
	if total, _ := obs["total"].(int); total != len(surviving) {
		t.Fatalf("expected observe(mode=match, block=farmland) to match %d farmland blocks, got total=%v (%v)", len(surviving), obs["total"], obs)
	}
}

func TestBlockTransformerAndLiquidItemClassification(t *testing.T) {
	for _, item := range []string{"wooden_hoe", "stone_hoe", "iron_hoe", "diamond_hoe", "netherite_hoe", "iron_axe", "diamond_shovel", "honeycomb"} {
		if !isBlockTransformerItem(item) {
			t.Fatalf("expected %s to be recognized as MC 26.4.1 BlockTransformer item", item)
		}
	}
	for _, item := range []string{"iron_pickaxe", "diamond_sword", "wheat_seeds", "water_bucket", "torch"} {
		if isBlockTransformerItem(item) {
			t.Fatalf("did not expect %s to be classified as BlockTransformer item", item)
		}
	}
	if isLiquidItem("powder_snow_bucket") || isLiquidItem("milk_bucket") {
		t.Fatalf("powder_snow_bucket (SolidBucketItem) and milk_bucket must NOT be treated as BucketItem liquid")
	}
	if !isLiquidItem("water_bucket") || !isLiquidItem("lava_bucket") || !isLiquidItem("bucket") {
		t.Fatalf("expected water_bucket/lava_bucket/bucket to be liquid items")
	}
	w := world.New()
	tb := &Toolbox{World: w}
	if tb.hasBlockingOffhandItem() {
		t.Fatalf("empty offhand must not report blocking item")
	}
	w.Inv[45] = world.Slot{Name: "shield", Count: 1}
	if !tb.hasBlockingOffhandItem() {
		t.Fatalf("offhand shield must report blocking item (DataComponents.BLOCKS_ATTACKS)")
	}
	w.Inv[45] = world.Slot{Name: "totem_of_undying", Count: 1}
	if tb.hasBlockingOffhandItem() {
		t.Fatalf("totem_of_undying does not have BLOCKS_ATTACKS")
	}

	// Verify water structure check strictly requires level=0 source block (rejects flowing water level=1..15).
	sb := StructBlock{Pos: [3]int{2, 63, 2}, Kind: "water", Item: "water"}
	if !blockSatisfiesState(89, "water", sb) {
		t.Fatalf("water[level=0] (state 89) must satisfy water source expectation")
	}
	if blockSatisfiesState(90, "water", sb) {
		t.Fatalf("flowing water[level=1] (state 90) must NOT satisfy water source expectation")
	}
}

func TestSelfPlantedCropsNotProtectedAsStructureAndImmatureCropGuard(t *testing.T) {
	w := newTestChunkWorld([2]int{0, 0})
	tb := &Toolbox{World: w, WorldMem: NewWorldMemoryStore(filepath.Join(t.TempDir(), "wm.json"))}

	// Simulate legacy placed_blocks entry on a crop coordinate planted via build(shape=farm).
	tb.placed.mu.Lock()
	r := tb.placedLocked()
	r.set[placedKey{"overworld", 4, 64, 4}] = struct{}{}
	tb.placed.mu.Unlock()

	if got := tb.structureProtection(4, 64, 4, "wheat"); got != "" {
		t.Fatalf("self-planted wheat must NEVER trigger structure protection, got %q", got)
	}

	// Find immature (age=0) and mature (age=7) wheat states from generated state table.
	var immatureWheat, matureWheat int32
	for st := int32(1); st < 36000; st++ {
		if proto.BlockNameByState(st) != "wheat" {
			continue
		}
		age, mat, ok := cropAgeOf(st)
		if !ok {
			continue
		}
		if age == 0 && !mat && immatureWheat == 0 {
			immatureWheat = st
		}
		if mat && matureWheat == 0 {
			matureWheat = st
		}
		if immatureWheat != 0 && matureWheat != 0 {
			break
		}
	}
	if immatureWheat == 0 || matureWheat == 0 {
		t.Fatalf("failed to locate wheat immature/mature states: %d / %d", immatureWheat, matureWheat)
	}

	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	ch.SetBlockState(4, 64, 4, immatureWheat)
	if !isImmatureHarvestCrop(w, 4, 64, 4, "wheat") {
		t.Fatal("expected wheat[age=0] to be rejected as immature crop")
	}
	// Even with force=true context, digBlockAtInner must refuse to destroy immature wheat seedlings!
	if _, reason := tb.digBlockAtInner(withForceDig(t.Context()), 4, 64, 4); reason != "immature_crop" {
		t.Fatalf("expected digBlockAtInner with force=true to return immature_crop, got %q", reason)
	}

	ch.SetBlockState(4, 64, 4, matureWheat)
	if isImmatureHarvestCrop(w, 4, 64, 4, "wheat") {
		t.Fatal("mature wheat[age=7] must NOT be flagged as immature")
	}
}
