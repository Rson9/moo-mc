package tools

import (
	"path/filepath"
	"testing"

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
