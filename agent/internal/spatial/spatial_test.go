package spatial

import (
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func stateID(t *testing.T, name string) int32 {
	t.Helper()
	for id := int32(0); id <= proto.MaxBlockStateID; id++ {
		if proto.BlockNameByState(id) == name {
			return id
		}
	}
	t.Fatalf("block state not found: %s", name)
	return 0
}

func makeTestWorld(t *testing.T) (*world.World, *world.Chunk) {
	t.Helper()
	w := world.New()
	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	ch := &world.Chunk{X: 0, Z: 0, MinY: world.OverworldMinY, Sections: secs}
	w.Chunks[world.ChunkKey{X: 0, Z: 0}] = ch

	grass := stateID(t, "grass_block")
	stone := stateID(t, "stone")
	planks := stateID(t, "oak_planks")
	leaves := stateID(t, "oak_leaves")
	log := stateID(t, "oak_log")
	door := stateID(t, "oak_door")
	table := stateID(t, "crafting_table")

	// Base terrain: stone y=60..68, grass at y=69 across x=0..15, z=0..15
	for x := 0; x <= 15; x++ {
		for z := 0; z <= 15; z++ {
			for y := 60; y <= 68; y++ {
				ch.SetBlockState(x, y, z, stone)
			}
			ch.SetBlockState(x, 69, z, grass)
		}
	}

	// Oak tree at (2, 70..72, 2) with 3x3 canopy at y=73 (must NOT be classified as an enclosed room!)
	ch.SetBlockState(2, 70, 2, log)
	ch.SetBlockState(2, 71, 2, log)
	ch.SetBlockState(2, 72, 2, log)
	for x := 1; x <= 3; x++ {
		for z := 1; z <= 3; z++ {
			ch.SetBlockState(x, 73, z, leaves)
		}
	}

	// Enclosed wooden cabin: outer walls at x=8..13, z=8..13, y=70..72; roof at y=73; interior x=9..12, z=9..12
	for x := 8; x <= 13; x++ {
		for z := 8; z <= 13; z++ {
			ch.SetBlockState(x, 69, z, planks) // floor
			ch.SetBlockState(x, 73, z, planks) // roof
			if x == 8 || x == 13 || z == 8 || z == 13 {
				for y := 70; y <= 72; y++ {
					ch.SetBlockState(x, y, z, planks)
				}
			}
		}
	}
	// Doorway on north wall at (10, 70..71, 8)
	ch.SetBlockState(10, 70, 8, door)
	ch.SetBlockState(10, 71, 8, door)
	// Crafting table inside corner (9, 70, 9)
	ch.SetBlockState(9, 70, 9, table)

	// Underground cave at x=2..5, y=62..64, z=10..13
	air := stateID(t, "air")
	for x := 2; x <= 5; x++ {
		for z := 10; z <= 13; z++ {
			for y := 62; y <= 64; y++ {
				ch.SetBlockState(x, y, z, air)
			}
		}
	}

	return w, ch
}

func TestLossless3DBoxDecomposition(t *testing.T) {
	w, _ := makeTestWorld(t)
	box := Box{MinX: 8, MinY: 69, MinZ: 8, MaxX: 13, MaxY: 73, MaxZ: 13}
	orig, _ := ReadFlatVoxels(w, box)
	boxes := DecomposeFlat(orig, box, true)

	// Reconstruct flat 3D voxel array from boxes and verify 100% lossless identity
	dx, dy, dz := box.DX(), box.DY(), box.DZ()
	recon := make([]string, dx*dy*dz)
	for _, vb := range boxes {
		var x1, y1, z1, x2, y2, z2 int
		if vb.Pos != nil {
			x1, y1, z1 = vb.Pos[0], vb.Pos[1], vb.Pos[2]
			x2, y2, z2 = x1, y1, z1
		} else {
			x1, y1, z1, x2, y2, z2 = vb.Box[0], vb.Box[1], vb.Box[2], vb.Box[3], vb.Box[4], vb.Box[5]
		}
		for y := y1; y <= y2; y++ {
			for z := z1; z <= z2; z++ {
				for x := x1; x <= x2; x++ {
					idx := ((y-box.MinY)*dz+(z-box.MinZ))*dx + (x - box.MinX)
					if recon[idx] != "" {
						t.Fatalf("overlapping box at (%d,%d,%d)", x, y, z)
					}
					recon[idx] = vb.Block
				}
			}
		}
	}
	for i := range orig {
		if recon[i] != orig[i] {
			t.Fatalf("mismatch at index %d: got %q, want %q", i, recon[i], orig[i])
		}
	}
	// Verify strong compression (180 voxels -> well under 30 boxes)
	if len(boxes) >= 30 {
		t.Errorf("expected strong 3D box compression (<30 boxes for 180-voxel cabin), got %d", len(boxes))
	}
}

func TestSpatialGraphSegmentationAndPortals(t *testing.T) {
	w, _ := makeTestWorld(t)
	eng := NewEngine(w)
	win := Box{MinX: 0, MinY: 60, MinZ: 0, MaxX: 15, MaxY: 75, MaxZ: 15}
	_, g := eng.GetHeightfieldAndGraph(win)

	// Cabin interior cell (10, 70, 10) must be in an "enclosed" region
	cabinRef := g.CellToRegion[[3]int{10, 70, 10}]
	if cabinRef == "" {
		t.Fatalf("cabin interior cell not assigned to any region")
	}
	cabinReg := g.RegionByRef[cabinRef]
	if cabinReg.Kind != "enclosed" {
		t.Errorf("cabin region kind = %q, want enclosed", cabinReg.Kind)
	}

	// Cabin must have an oak_door portal at (10, 70, 8) connecting to the outdoor open region
	foundDoor := false
	for _, p := range cabinReg.Portals {
		if p.Type == "oak_door" && p.Pos == [3]int{10, 70, 8} {
			foundDoor = true
			if g.RegionByRef[p.ToRef].Kind != "open" {
				t.Errorf("door portal target kind = %q, want open", g.RegionByRef[p.ToRef].Kind)
			}
		}
	}
	if !foundDoor {
		t.Errorf("expected oak_door portal at [10,70,8] on cabin region, got portals=%+v", cabinReg.Portals)
	}

	// Cell under oak tree canopy (1, 70, 1) must remain "open" (NOT misclassified as enclosed!)
	treeRef := g.CellToRegion[[3]int{1, 70, 1}]
	if treeRef == "" || g.RegionByRef[treeRef].Kind != "open" {
		t.Errorf("cell under oak tree canopy should be open, got ref=%q", treeRef)
	}

	// Underground cave cell (3, 62, 11) must be "enclosed"
	caveRef := g.CellToRegion[[3]int{3, 62, 11}]
	if caveRef == "" || g.RegionByRef[caveRef].Kind != "enclosed" {
		t.Errorf("underground cave cell should be enclosed, got ref=%q", caveRef)
	}
}

func TestMatchComposablePredicates(t *testing.T) {
	w, _ := makeTestWorld(t)
	eng := NewEngine(w)
	scope := Box{MinX: 0, MinY: 70, MinZ: 0, MaxX: 15, MaxY: 72, MaxZ: 15}

	skyFalse := false
	indoor, total := eng.Match(MatchRequest{
		Scope:     scope,
		Origin:    [3]int{10, 70, 10},
		Footprint: [3]int{2, 2, 1},
		Floor:     "solid",
		Volume:    "air",
		Sky:       &skyFalse,
		Reachable: true,
		Limit:     8,
	})
	if total == 0 || len(indoor) == 0 {
		t.Fatalf("expected valid indoor 2x2x1 candidates inside cabin")
	}
	for _, c := range indoor {
		if c.Box == nil || c.Box[0] < 9 || c.Box[3] > 12 || c.Box[2] < 9 || c.Box[5] > 12 {
			t.Errorf("indoor candidate out of cabin bounds: %+v", c)
		}
	}
}

func TestRelateLOSAndPathThroughPortal(t *testing.T) {
	w, _ := makeTestWorld(t)
	eng := NewEngine(w)

	// Across east wall from (10,70,10) to (14,70,10): LOS blocked by oak_planks at (13,70..71,10)
	los := eng.RaycastLOS(10.5, 71.62, 10.5, 14, 70, 10)
	if los.Clear || los.Blocker == nil || los.Blocker.Block != "oak_planks" {
		t.Fatalf("expected LOS blocked by oak_planks wall, got %+v", los)
	}

	// Path from inside cabin (10,70,10) to outside (10,70,6) must succeed and cross oak_door at (10,70,8)
	pr := eng.FindPath([3]int{10, 70, 10}, [3]int{10, 70, 6}, 4000)
	if !pr.Reachable {
		t.Fatalf("expected reachable path out of cabin, got %+v", pr)
	}
	crossedDoor := false
	for _, p := range pr.Portals {
		if p.Type == "oak_door" && p.Pos == [3]int{10, 70, 8} {
			crossedDoor = true
		}
	}
	if !crossedDoor {
		t.Errorf("expected path to report crossing oak_door at [10,70,8], got %+v", pr.Portals)
	}

	// Eye-height solid target (e.g. shelf/wall block at (9,71,9) above crafting table) must be reachable from inside cabin
	eyeTarget := eng.FindPath([3]int{11, 70, 11}, [3]int{9, 71, 9}, 2000)
	if !eyeTarget.Reachable {
		t.Errorf("expected eye-height target (9,71,9) reachable from cabin, got %+v", eyeTarget)
	}

	// Path from sealed underground cave (3,62,11) to surface (3,70,11) must be unreachable
	trapped := eng.FindPath([3]int{3, 62, 11}, [3]int{3, 70, 11}, 2000)
	if trapped.Reachable || trapped.BlockedReason != "vertical_step_too_high" {
		t.Errorf("expected unreachable vertical_step_too_high from sealed cave, got %+v", trapped)
	}
}

func TestDiffSnapshotAndMirror(t *testing.T) {
	w, ch := makeTestWorld(t)
	eng := NewEngine(w)
	box := Box{MinX: 9, MinY: 70, MinZ: 9, MaxX: 12, MaxY: 72, MaxZ: 12}

	snapID, _, _ := eng.SaveSnapshot(box)
	planks := stateID(t, "oak_planks")
	ch.SetBlockState(11, 70, 11, planks)
	ch.SetBlockState(12, 70, 11, planks)

	diff, _, ok := eng.DiffSince(snapID)
	if !ok || diff.Total != 2 || len(diff.Added) != 1 {
		t.Fatalf("expected 2 added voxels merged into 1 box, got ok=%v diff=%+v", ok, diff)
	}

	// Symmetrical wall check with mirror="x"
	wallL := Box{MinX: 8, MinY: 70, MinZ: 9, MaxX: 8, MaxY: 72, MaxZ: 12}
	wallR := Box{MinX: 13, MinY: 70, MinZ: 9, MaxX: 13, MaxY: 72, MaxZ: 12}
	sym, err := eng.DiffBoxes(wallL, wallR, "x")
	if err != nil || sym.Total != 0 {
		t.Fatalf("expected symmetrical walls diff=0, got err=%v diff=%+v", err, sym)
	}
}

func TestSpatialConcurrentWorldWriteNoDeadlock(t *testing.T) {
	w, _ := makeTestWorld(t)
	eng := NewEngine(w)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				w.Mu.Lock()
				w.X += 0.001
				w.Mu.Unlock()
			}
		}
	}()

	win := Box{MinX: 0, MinY: 60, MinZ: 0, MaxX: 15, MaxY: 75, MaxZ: 15}
	skyFalse := false
	for i := 0; i < 10; i++ {
		_, _ = eng.GetHeightfieldAndGraph(win)
		_, _ = DecomposeBoxes(w, Box{MinX: 8, MinY: 69, MinZ: 8, MaxX: 13, MaxY: 73, MaxZ: 13}, false)
		_, _ = eng.Match(MatchRequest{
			Scope: win, Origin: [3]int{10, 70, 10}, Footprint: [3]int{2, 2, 1},
			Floor: "solid", Volume: "air", Sky: &skyFalse, Reachable: true, Limit: 4,
		})
		_ = eng.RaycastLOS(10.5, 71.62, 10.5, 14, 70, 10)
		_ = eng.FindPath([3]int{10, 70, 10}, [3]int{10, 70, 6}, 2000)
	}
	close(stop)
	<-done
}

func TestConnectedCavityVisibilityNoXRay(t *testing.T) {
	w, ch := makeTestWorld(t)
	coal := stateID(t, "coal_ore")
	air := stateID(t, "air")
	// Bury coal_ore at (5, 66, 5) under solid stone/grass (y=67..69)
	ch.SetBlockState(5, 66, 5, coal)

	win := Box{MinX: 0, MinY: 60, MinZ: 0, MaxX: 15, MaxY: 75, MaxZ: 15}
	eye := [3]int{5, 71, 5}
	vis := BuildVisibilityMask(w, win, eye)

	if !vis.IsVisible(5, 69, 5) {
		t.Errorf("surface grass (5,69,5) should be visible")
	}
	if !vis.IsVisible(9, 70, 9) {
		t.Errorf("cabin crafting_table (9,70,9) connected via oak_door should be visible")
	}
	if vis.IsVisible(5, 66, 5) {
		t.Errorf("buried coal_ore (5,66,5) must NOT be visible (X-ray leak)")
	}
	if vis.IsVisible(3, 62, 11) {
		t.Errorf("sealed underground cave (3,62,11) must NOT be visible from surface (X-ray leak)")
	}

	eng := NewEngine(w)
	cands, total := eng.Match(MatchRequest{
		Scope:     win,
		Origin:    [3]int{5, 70, 5},
		Footprint: [3]int{1, 1, 1},
		Volume:    "coal_ore",
		Vis:       vis,
	})
	if total != 0 || len(cands) != 0 {
		t.Fatalf("expected 0 visible coal_ore when buried, got total=%d cands=%+v", total, cands)
	}

	// Dig a shaft down to (5, 67, 5) exposing the coal_ore
	ch.SetBlockState(5, 69, 5, air)
	ch.SetBlockState(5, 68, 5, air)
	ch.SetBlockState(5, 67, 5, air)
	vis2 := BuildVisibilityMask(w, win, eye)
	if !vis2.IsVisible(5, 66, 5) {
		t.Fatalf("exposed coal_ore (5,66,5) must become visible after digging shaft")
	}
	cands2, total2 := eng.Match(MatchRequest{
		Scope:     win,
		Origin:    [3]int{5, 70, 5},
		Footprint: [3]int{1, 1, 1},
		Volume:    "coal_ore",
		Vis:       vis2,
	})
	if total2 != 1 || len(cands2) != 1 {
		t.Fatalf("expected 1 visible coal_ore after exposing it, got total=%d cands=%+v", total2, cands2)
	}
}

func TestOpenDoorLOSAndStateTransparency(t *testing.T) {
	// Find open and closed birch_door states, and bottom vs double oak_slab states
	var openDoor, closedDoor, bottomSlab, doubleSlab int32
	for id := int32(0); id <= proto.MaxBlockStateID; id++ {
		n := proto.BlockNameByState(id)
		if n == "birch_door" {
			if proto.IsStateOpen(id) && openDoor == 0 {
				openDoor = id
			} else if !proto.IsStateOpen(id) && closedDoor == 0 {
				closedDoor = id
			}
		} else if n == "oak_slab" {
			if proto.IsStateDoubleSlab(id) && doubleSlab == 0 {
				doubleSlab = id
			} else if !proto.IsStateDoubleSlab(id) && bottomSlab == 0 {
				bottomSlab = id
			}
		}
	}
	if openDoor == 0 || closedDoor == 0 || bottomSlab == 0 || doubleSlab == 0 {
		t.Fatalf("failed to find expected MC 26.4.1 states")
	}

	// Open door must NOT block LOS; closed door MUST block LOS
	if IsBlockingLOSState(openDoor) {
		t.Errorf("open birch_door must not block LOS")
	}
	if !IsBlockingLOSState(closedDoor) {
		t.Errorf("closed birch_door must block LOS")
	}

	// Bottom slab transmits light; double slab is opaque
	if !IsLightTransmittingState(bottomSlab) {
		t.Errorf("single oak_slab should transmit light")
	}
	if IsLightTransmittingState(doubleSlab) {
		t.Errorf("double oak_slab must be opaque")
	}

	// MC 26.4.1 transparent blocks & potted plant collision guard
	for _, trans := range []string{"copper_grate", "iron_chain", "copper_bars", "oak_shelf", "flower_pot", "potted_oak_sapling"} {
		if !IsLightTransmitting(trans) {
			t.Errorf("%s should be light-transmitting", trans)
		}
	}
	if world.IsPassable("potted_oak_sapling") || world.IsPassable("potted_red_tulip") {
		t.Errorf("potted plants must not be passable")
	}
	if !world.IsPassable("nether_portal") || !world.IsPassable("powder_snow") || !world.IsPassable("brain_coral_wall_fan") {
		t.Errorf("nether_portal, powder_snow, brain_coral_wall_fan must be passable")
	}
}
