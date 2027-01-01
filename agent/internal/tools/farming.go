package tools

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func cropAgeOf(state int32) (int, bool, bool) { return proto.LookupCropAge(state) }

func farmAbs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func isHoeTillable(name string) bool {
	return proto.BlockHasTag(name, proto.BlockTagHoeTillable)
}

func isFarmBorderBlock(name string) bool {
	if name == "" {
		return false
	}
	return proto.BlockHasTag(name, proto.BlockTagLog|proto.BlockTagFence|proto.BlockTagWall|proto.BlockTagStairs|proto.BlockTagSlab) ||
		proto.BlockInTag(name, "planks") || proto.BlockInTag(name, "stone_bricks") ||
		name == "cobblestone" || name == "bricks"
}

func isAnyCropBlock(name string) bool {
	if proto.BlockHasTag(name, proto.BlockTagCrop) {
		return true
	}
	return !world.IsSolid(name) && !world.IsFenceGate(name) && proto.BlockInTag(name, "maintains_farmland")
}

// stepBesideTillTarget ensures the player is on dry ground and NOT standing directly on top of (bx, by, bz)
// while tilling it (converting 1.0-tall dirt into 0.9375-tall farmland under one's own hitbox can glitch or fail).
func (tb *Toolbox) stepBesideTillTarget(ctx context.Context, bx, by, bz int) {
	if tb == nil || tb.World == nil || tb.Ctrl == nil {
		return
	}
	px, py, pz := tb.World.Pos()
	overTile := px+0.32 > float64(bx) && px-0.32 < float64(bx+1) &&
		pz+0.32 > float64(bz) && pz-0.32 < float64(bz+1) &&
		math.Abs(py-float64(by+1)) < 0.9
	belowSoilTop := py < float64(by)+0.5
	horizDist := math.Hypot(float64(bx)+0.5-px, float64(bz)+0.5-pz)
	under := tb.World.GetBlockName(int(math.Floor(px)), int(math.Floor(py-0.45)), int(math.Floor(pz)))
	inWater := under == "water" || under == "bubble_column" ||
		tb.World.GetBlockName(int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))) == "water"
	if !overTile && !inWater && !belowSoilTop && horizDist <= 1.85 {
		return
	}
	type standCand struct {
		pos   [3]int
		score float64
	}
	var cands []standCand
	for dx := -2; dx <= 2; dx++ {
		for dz := -2; dz <= 2; dz++ {
			if dx == 0 && dz == 0 {
				continue
			}
			hd := math.Hypot(float64(dx), float64(dz))
			if hd > 2.2 {
				continue
			}
			for dy := 1; dy <= 2; dy++ {
				sx, sy, sz := bx+dx, by+dy, bz+dz
				if !tb.isSafeStand(sx, sy, sz) {
					continue
				}
				sc := math.Hypot(float64(sx)+0.5-px, float64(sz)+0.5-pz) + 0.75*hd
				if tb.World.GetBlockName(sx, sy-1, sz) == "farmland" {
					sc += 2.5 // prefer log border / grass over stepping onto another farmland tile
				}
				if isAnyCropBlock(tb.World.GetBlockName(sx, sy, sz)) {
					sc += 1.5 // prefer standing outside planted crop stalks for unobstructed aim
				}
				cands = append(cands, standCand{pos: [3]int{sx, sy, sz}, score: sc})
			}
		}
	}
	if len(cands) == 0 {
		return
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].score < cands[j].score })
	best := cands[0].pos
	_ = tb.Ctrl.Goto(ctx, float64(best[0])+0.5, float64(best[1]), float64(best[2])+0.5, 0.45, 5*time.Second)
}

// prepareTillSpot makes (bx,by,bz) tillable: the block above must be air. Replaceable plants (grass, flowers,
// ferns...) are cleared; anything else is reported with a precise reason instead of a silent "no_effect".
func (tb *Toolbox) prepareTillSpot(ctx context.Context, bx, by, bz int) (reason, hint string) {
	above := tb.World.GetBlockName(bx, by+1, bz)
	if above == "" || world.IsAir(above) {
		return "", ""
	}
	if world.IsLiquid(above) {
		return "blocked_above", fmt.Sprintf("土块上方是 %s，不能耕地；选一块上方是空气的草/泥土。", above)
	}
	if !world.IsReplaceable(above) && !world.IsPassable(above) {
		return "blocked_above", fmt.Sprintf("土块上方被 %s 压着，锄头无法耕地；换一块上方是空气的草/泥土。", above)
	}
	if _, why := tb.digBlockAt(ctx, bx, by+1, bz); why != "" {
		return "blocked_above", fmt.Sprintf("土块上方的 %s 清不掉(%s)，换一块空地耕地。", above, why)
	}
	for i := 0; i < 6; i++ {
		if world.IsAir(tb.World.GetBlockName(bx, by+1, bz)) {
			return "", ""
		}
		time.Sleep(50 * time.Millisecond)
	}
	return "blocked_above", "清除上方植物后方块仍未变为空气，稍后重试。"
}

// tillHeadroomLocked reports whether the soil at (bx,by,bz) can be tilled and planted: air (or a clearable
// replaceable plant) directly above, and free space for the crop's own growth. Caller holds World.Mu.
func (tb *Toolbox) tillHeadroomLocked(bx, by, bz int) bool {
	above := tb.World.GetBlockNameLocked(bx, by+1, bz)
	if !(world.IsAir(above) || (world.IsReplaceable(above) && !world.IsLiquid(above))) {
		return false
	}
	return world.IsAir(tb.World.GetBlockNameLocked(bx, by+2, bz))
}

// findPluggedIrrigationBlocks scans within radius around (px, py, pz) for disposable scaffold / placed blocks
// plugging a 1-block gap directly between two collinear water blocks next to farmland/crops. Digging such a plug
// lets the two opposite vanilla water sources re-merge into an infinite water source channel.
func (tb *Toolbox) findPluggedIrrigationBlocks(px, py, pz, radius int) [][3]int {
	if tb == nil || tb.World == nil {
		return nil
	}
	dim := tb.World.DimName()
	if dim == "" {
		dim = "overworld"
	}
	var plugs [][3]int
	tb.World.Mu.RLock()
	for dx := -radius; dx <= radius; dx++ {
		for dz := -radius; dz <= radius; dz++ {
			for dy := -4; dy <= 4; dy++ {
				bx, by, bz := px+dx, py+dy, pz+dz
				blk := tb.World.GetBlockNameLocked(bx, by, bz)
				if blk == "" || world.IsAir(blk) || world.IsLiquid(blk) || blk == "farmland" {
					continue
				}
				if !isDisposableScaffold(blk) && !tb.isPlacedBlock(dim, bx, by, bz) {
					continue
				}
				if !world.IsPassable(tb.World.GetBlockNameLocked(bx, by+1, bz)) {
					continue
				}
				xWater := proto.IsWaterSource(tb.World.GetBlockStateLocked(bx-1, by, bz)) && proto.IsWaterSource(tb.World.GetBlockStateLocked(bx+1, by, bz))
				zWater := proto.IsWaterSource(tb.World.GetBlockStateLocked(bx, by, bz-1)) && proto.IsWaterSource(tb.World.GetBlockStateLocked(bx, by, bz+1))
				if !xWater && !zWater {
					continue
				}
				hasFarmNear := false
				for fx := -3; fx <= 3 && !hasFarmNear; fx++ {
					for fz := -3; fz <= 3; fz++ {
						n0 := tb.World.GetBlockNameLocked(bx+fx, by, bz+fz)
						n1 := tb.World.GetBlockNameLocked(bx+fx, by+1, bz+fz)
						if n0 == "farmland" || isAnyCropBlock(n1) {
							hasFarmNear = true
							break
						}
					}
				}
				if hasFarmNear {
					plugs = append(plugs, [3]int{bx, by, bz})
				}
			}
		}
	}
	tb.World.Mu.RUnlock()
	sort.Slice(plugs, func(i, j int) bool {
		di := (plugs[i][0]-px)*(plugs[i][0]-px) + (plugs[i][2]-pz)*(plugs[i][2]-pz)
		dj := (plugs[j][0]-px)*(plugs[j][0]-px) + (plugs[j][2]-pz)*(plugs[j][2]-pz)
		return di < dj
	})
	if len(plugs) > 4 {
		plugs = plugs[:4]
	}
	return plugs
}

func (tb *Toolbox) unplugFarmIrrigation(ctx context.Context, tr *TaskRunner, id string, px, py, pz, radius int) int {
	plugs := tb.findPluggedIrrigationBlocks(px, py, pz, radius)
	if len(plugs) == 0 {
		return 0
	}
	fctx := withForceDig(ctx)
	cleared := 0
	for i, p := range plugs {
		if ctx.Err() != nil {
			break
		}
		if tr != nil {
			tr.updateProgress(id, i, len(plugs), fmt.Sprintf("疏通被堵农田水渠 (%d/%d)", i+1, len(plugs)))
		}
		tb.gotoNearBlock(fctx, p)
		if _, why := tb.digBlockAt(fctx, p[0], p[1], p[2]); why == "" {
			cleared++
			time.Sleep(180 * time.Millisecond) // allow opposing water sources to coalesce
		}
	}
	return cleared
}

// collectFarmBedTillable selects hydrated dirt/grass_block cells that legitimately belong to an active farm plot
// (registered farm blueprints + trampled cells inside existing farm beds/frames), never randomly chewing up
// village lawns or base yards outside farm borders. Returned in strip snake-order to minimize walking zig-zags.
func (tb *Toolbox) collectFarmBedTillable(px, py, pz, radius int) [][3]int {
	if tb == nil || tb.World == nil {
		return nil
	}
	dim := tb.World.DimName()
	if dim == "" {
		dim = "overworld"
	}
	wanted := map[[3]int]bool{}
	for _, rec := range tb.structureRecords(dim) {
		if rec.Kind != "farm" {
			continue
		}
		for _, sb := range rec.Blocks {
			if sb.Kind == "till" &&
				farmAbs(sb.Pos[0]-px) <= radius && farmAbs(sb.Pos[1]-py) <= 6 && farmAbs(sb.Pos[2]-pz) <= radius {
				wanted[sb.Pos] = true
			}
		}
	}

	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()

	farmlandByY := map[int][][2]int{}
	waterByY := map[int][][2]int{}
	var allHydrated [][3]int

	for dx := -radius; dx <= radius; dx++ {
		for dz := -radius; dz <= radius; dz++ {
			for dy := -6; dy <= 6; dy++ {
				bx, by, bz := px+dx, py+dy, pz+dz
				blk := tb.World.GetBlockNameLocked(bx, by, bz)
				switch blk {
				case "farmland":
					farmlandByY[by] = append(farmlandByY[by], [2]int{bx, bz})
				case "water":
					waterByY[by] = append(waterByY[by], [2]int{bx, bz})
				case "dirt", "grass_block":
					if tb.tillHeadroomLocked(bx, by, bz) && tb.hasHydratedWaterNearbyLocked(bx, by, bz) {
						allHydrated = append(allHydrated, [3]int{bx, by, bz})
					}
				}
			}
		}
	}

	selected := map[[3]int]bool{}
	for pos := range wanted {
		blk := tb.World.GetBlockNameLocked(pos[0], pos[1], pos[2])
		if (blk == "dirt" || blk == "grass_block") && tb.tillHeadroomLocked(pos[0], pos[1], pos[2]) {
			selected[pos] = true
		}
	}

	if len(farmlandByY) > 0 {
		// Group each Y-plane's farmland + nearby irrigation water into connected plot beds,
		// stopping strictly at border blocks (_log, _fence, dirt_path, planks, etc.) so lawn outside borders stays untouched.
		for y, flist := range farmlandByY {
			minX, maxX := flist[0][0], flist[0][0]
			minZ, maxZ := flist[0][1], flist[0][1]
			for _, f := range flist[1:] {
				if f[0] < minX {
					minX = f[0]
				}
				if f[0] > maxX {
					maxX = f[0]
				}
				if f[1] < minZ {
					minZ = f[1]
				}
				if f[1] > maxZ {
					maxZ = f[1]
				}
			}
			for _, w := range waterByY[y] {
				nearFarm := false
				for _, f := range flist {
					if farmAbs(w[0]-f[0]) <= 4 && farmAbs(w[1]-f[1]) <= 4 {
						nearFarm = true
						break
					}
				}
				if !nearFarm {
					continue
				}
				// Only include interior water channels in bbox, not border-end overflow pools.
				if !isFarmBorderBlock(tb.World.GetBlockNameLocked(w[0]-1, y, w[1])) ||
					!isFarmBorderBlock(tb.World.GetBlockNameLocked(w[0]+1, y, w[1])) {
					if w[0] < minX {
						minX = w[0]
					}
					if w[0] > maxX {
						maxX = w[0]
					}
				}
				if !isFarmBorderBlock(tb.World.GetBlockNameLocked(w[0], y, w[1]-1)) ||
					!isFarmBorderBlock(tb.World.GetBlockNameLocked(w[0], y, w[1]+1)) {
					if w[1] < minZ {
						minZ = w[1]
					}
					if w[1] > maxZ {
						maxZ = w[1]
					}
				}
			}
			// Allow 1-cell outer strip expansion ONLY when immediately framed by a border block (_log/_fence) on its outer edge.
			inFramedBed := func(x, z int) bool {
				inX := x >= minX && x <= maxX
				if !inX && x == minX-1 && isFarmBorderBlock(tb.World.GetBlockNameLocked(x-1, y, z)) {
					inX = true
				}
				if !inX && x == maxX+1 && isFarmBorderBlock(tb.World.GetBlockNameLocked(x+1, y, z)) {
					inX = true
				}
				inZ := z >= minZ && z <= maxZ
				if !inZ && z == minZ-1 && isFarmBorderBlock(tb.World.GetBlockNameLocked(x, y, z-1)) {
					inZ = true
				}
				if !inZ && z == maxZ+1 && isFarmBorderBlock(tb.World.GetBlockNameLocked(x, y, z+1)) {
					inZ = true
				}
				return inX && inZ
			}

			// 4-neighbor flood-fill from existing farmland across {farmland, water, hydrated soil} within inFramedBed.
			visited := map[[2]int]bool{}
			queue := make([][2]int, 0, len(flist))
			for _, f := range flist {
				visited[f] = true
				queue = append(queue, f)
			}
			dirs := [4][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}}
			for len(queue) > 0 && len(visited) < 128 {
				cur := queue[0]
				queue = queue[1:]
				for _, d := range dirs {
					nx, nz := cur[0]+d[0], cur[1]+d[1]
					key := [2]int{nx, nz}
					if visited[key] || !inFramedBed(nx, nz) {
						continue
					}
					blk := tb.World.GetBlockNameLocked(nx, y, nz)
					switch blk {
					case "farmland", "water":
						visited[key] = true
						queue = append(queue, key)
					case "dirt", "grass_block":
						if tb.tillHeadroomLocked(nx, y, nz) && tb.hasHydratedWaterNearbyLocked(nx, y, nz) {
							visited[key] = true
							queue = append(queue, key)
							selected[[3]int{nx, y, nz}] = true
						}
					}
				}
			}
		}
	} else if len(selected) == 0 && len(allHydrated) > 0 {
		// No existing farmland at all: check if there is a 100%-trampled framed village trench (_log/_fence around 1-wide water);
		// otherwise allow up to 8 hydrated shoreline tiles so an explicit farm task can start a field anywhere.
		for _, c := range allHydrated {
			bx, by, bz := c[0], c[1], c[2]
			framed := false
			for s := 1; s <= 3; s++ {
				if (isFarmBorderBlock(tb.World.GetBlockNameLocked(bx-s, by, bz)) && tb.World.GetBlockNameLocked(bx+1, by, bz) == "water") ||
					(isFarmBorderBlock(tb.World.GetBlockNameLocked(bx+s, by, bz)) && tb.World.GetBlockNameLocked(bx-1, by, bz) == "water") ||
					(isFarmBorderBlock(tb.World.GetBlockNameLocked(bx, by, bz-s)) && tb.World.GetBlockNameLocked(bx, by, bz+1) == "water") ||
					(isFarmBorderBlock(tb.World.GetBlockNameLocked(bx, by, bz+s)) && tb.World.GetBlockNameLocked(bx, by, bz-1) == "water") {
					framed = true
					break
				}
			}
			if framed {
				selected[c] = true
			}
		}
		if len(selected) == 0 {
			sort.Slice(allHydrated, func(i, j int) bool {
				di := (allHydrated[i][0]-px)*(allHydrated[i][0]-px) + (allHydrated[i][2]-pz)*(allHydrated[i][2]-pz)
				dj := (allHydrated[j][0]-px)*(allHydrated[j][0]-px) + (allHydrated[j][2]-pz)*(allHydrated[j][2]-pz)
				return di < dj
			})
			for i := 0; i < len(allHydrated) && i < 8; i++ {
				selected[allHydrated[i]] = true
			}
		}
	}

	// Existing farmland without a framed border (e.g. a single manually tilled plot): allow gradual expansion
	// onto hydrated tillable soil within 2 cells of the existing farmland (up to the 28-cell task cap).
	// Whether to expand or not is decided by the brain calling task(kind=farm); no border/zone hard gate.
	if len(farmlandByY) > 0 && len(selected) < 28 {
		for y, flist := range farmlandByY {
			for _, c := range allHydrated {
				if len(selected) >= 28 {
					break
				}
				if c[1] != y || selected[c] {
					continue
				}
				near := false
				for _, f := range flist {
					if farmAbs(c[0]-f[0]) <= 2 && farmAbs(c[2]-f[1]) <= 2 {
						near = true
						break
					}
				}
				if near {
					selected[c] = true
				}
			}
		}
	}

	out := make([][3]int, 0, len(selected))
	for pos := range selected {
		out = append(out, pos)
	}
	sortFarmSnakeOrder(out)
	if len(out) > 28 {
		out = out[:28]
	}
	return out
}

func sortFarmSnakeOrder(cells [][3]int) {
	sort.Slice(cells, func(i, j int) bool {
		if cells[i][1] != cells[j][1] {
			return cells[i][1] < cells[j][1]
		}
		if cells[i][0] != cells[j][0] {
			return cells[i][0] < cells[j][0]
		}
		if cells[i][0]&1 == 0 {
			return cells[i][2] < cells[j][2]
		}
		return cells[i][2] > cells[j][2]
	})
}

// compostSurplusSeeds feeds surplus seeds (keeping >= 20 seeds reserved for replanting) into a nearby composter
// when bone_meal is 0, automatically waiting out vanilla's 20-tick level 7->8 transition to collect bone_meal.
func (tb *Toolbox) compostSurplusSeeds(ctx context.Context, tr *TaskRunner, id, seedItem string, radius int, startDeath uint64) int {
	if tb == nil || tb.World == nil || seedItem == "" {
		return 0
	}
	inv := tb.World.InvSummary()
	if inv["bone_meal"] > 0 || inv[seedItem] <= 24 {
		return 0
	}
	composters := tb.findBlocksByKeyword("composter", min(radius, 12), 1)
	if len(composters) == 0 {
		return 0
	}
	cp := composters[0]
	beforeBone := inv["bone_meal"]
	if tr != nil {
		tr.updateProgress(id, 0, 1, fmt.Sprintf("将富余 %s 投入堆肥桶制取骨粉", seedItem))
	}
	for clicks := 0; clicks < 28 && ctx.Err() == nil; clicks++ {
		if abort, _ := tb.taskDeathOrCrisis(startDeath); abort {
			break
		}
		if tb.World.InvSummary()[seedItem] <= 20 {
			break
		}
		res := tb.runPhysicalStep(ctx, "use", map[string]any{
			"action": "interact",
			"item":   seedItem,
			"x":      float64(cp[0]), "y": float64(cp[1]), "z": float64(cp[2]),
		})
		okv, _ := res["ok"].(bool)
		blkChg, _ := res["blockChanged"].(bool)
		itmChg, _ := res["itemChanged"].(bool)
		if okv && (blkChg || itmChg) {
			continue
		}
		// At composter level=7 vanilla schedules a 20-tick (1.0s) transition to level=8; wait once and extract bone_meal.
		time.Sleep(1150 * time.Millisecond)
		ex := tb.runPhysicalStep(ctx, "use", map[string]any{
			"action": "interact",
			"x":      float64(cp[0]), "y": float64(cp[1]), "z": float64(cp[2]),
		})
		if exBlk, _ := ex["blockChanged"].(bool); exBlk {
			time.Sleep(250 * time.Millisecond)
			_ = tb.Ctrl.Goto(ctx, float64(cp[0])+0.5, float64(cp[1]), float64(cp[2])+0.5, 1.4, 3*time.Second)
			if tb.World.InvSummary()["bone_meal"] >= beforeBone+3 {
				break
			}
			continue
		}
		break
	}
	gained := tb.World.InvSummary()["bone_meal"] - beforeBone
	if gained < 0 {
		gained = 0
	}
	return gained
}

// boneMealAndHarvest fertilises immature crops near the player (bounded), then harvests and replants every crop
// that reached maturity. Returns (bone meal applications, harvested, replanted).
func (tb *Toolbox) boneMealAndHarvest(ctx context.Context, tr *TaskRunner, id, cropBlock, seedItem string, radius int, startDeath uint64) (int, int, int) {
	young := tb.findImmatureCrops(cropBlock, radius, 20)
	used := 0
	for i, pos := range young {
		if ctx.Err() != nil || tb.World.InvSummary()["bone_meal"] <= 0 || used >= 40 {
			break
		}
		if abort, _ := tb.taskDeathOrCrisis(startDeath); abort {
			break
		}
		tr.updateProgress(id, i, len(young), fmt.Sprintf("骨粉催熟 %s (%d/%d)", cropBlock, i+1, len(young)))
		for try := 0; try < 3; try++ {
			if tb.cropMature(pos) || ctx.Err() != nil || tb.World.InvSummary()["bone_meal"] <= 0 {
				break
			}
			// Target the crop block itself (not the farmland below).
			res := tb.runPhysicalStep(ctx, "use", map[string]any{
				"action": "interact", "item": "bone_meal",
				"x": float64(pos[0]), "y": float64(pos[1]), "z": float64(pos[2]),
			})
			if okv, _ := res["ok"].(bool); !okv {
				break
			}
			used++
		}
	}
	harvested, replanted := 0, 0
	for _, pos := range tb.findMatureCrops(cropBlock, radius, 24) {
		if ctx.Err() != nil {
			break
		}
		if dig := tb.runPhysicalStep(ctx, "dig", map[string]any{"x": float64(pos[0]), "y": float64(pos[1]), "z": float64(pos[2])}); dig["ok"] == true {
			harvested++
			if tb.World.InvSummary()[seedItem] > 0 {
				if pl := tb.runPhysicalStep(ctx, "place", map[string]any{"item": seedItem, "x": float64(pos[0]), "y": float64(pos[1]), "z": float64(pos[2])}); pl["ok"] == true {
					replanted++
				}
			}
		}
	}
	return used, harvested, replanted
}

func (tb *Toolbox) cropMature(pos [3]int) bool {
	st := tb.World.GetBlockState(pos[0], pos[1], pos[2])
	_, mature, ok := cropAgeOf(st)
	return ok && mature
}

func (tb *Toolbox) findImmatureCrops(cropBlock string, radius, limit int) [][3]int {
	return tb.scanCrops(cropBlock, radius, limit, false)
}

func (tb *Toolbox) findMatureCrops(cropBlock string, radius, limit int) [][3]int {
	return tb.scanCrops(cropBlock, radius, limit, true)
}

func (tb *Toolbox) scanCrops(cropBlock string, radius, limit int, wantMature bool) [][3]int {
	px, py, pz := tb.World.Pos()
	cx, cy, cz := int(px), int(py), int(pz)
	var out [][3]int
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	for dx := -radius; dx <= radius; dx++ {
		for dz := -radius; dz <= radius; dz++ {
			for dy := -4; dy <= 4; dy++ {
				bx, by, bz := cx+dx, cy+dy, cz+dz
				if tb.World.GetBlockNameLocked(bx, by, bz) != cropBlock {
					continue
				}
				if _, mature, ok := cropAgeOf(tb.World.GetBlockStateLocked(bx, by, bz)); ok && mature == wantMature {
					out = append(out, [3]int{bx, by, bz})
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		di := (out[i][0]-cx)*(out[i][0]-cx) + (out[i][2]-cz)*(out[i][2]-cz)
		dj := (out[j][0]-cx)*(out[j][0]-cx) + (out[j][2]-cz)*(out[j][2]-cz)
		return di < dj
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
