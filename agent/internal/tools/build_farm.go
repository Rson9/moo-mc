package tools

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// Farm blueprint: a water-centred plot (one source hydrates farmland within 4 blocks, so up to 9x9), tilled and
// planted completely, enclosed by a fence with a gate and lit at the corners:
//
//	F F F F F F F F F F F      F = fence ring (corners = torches), G = gate
//	F s s s s s s s s s F      s = farmland (soil) at floor level, planted with seeds
//	F s s s s W s s s s F      W = water source dug INTO the floor level (it cannot spill onto the crops)
//	...

const (
	farmMinSize = 3
	farmMaxSize = 9
)

type farmPlan struct {
	FloorY     int
	MinX, MaxX int
	MinZ, MaxZ int
	Water      [3]int
	Soil       [][3]int // farmland cells at floor level (excluding water)
	Ring       [][3]int // fence ring cells at floor+1 (corners excluded)
	Corners    [][3]int // torch cells at floor+1
	Gate       [3]int
}

func planFarm(from, to [3]int) (farmPlan, string) {
	minX, maxX := min(from[0], to[0]), max(from[0], to[0])
	minZ, maxZ := min(from[2], to[2]), max(from[2], to[2])
	w, d := maxX-minX+1, maxZ-minZ+1
	if w < farmMinSize || d < farmMinSize {
		return farmPlan{}, fmt.Sprintf("farm footprint too small (%dx%d), min %dx%d", w, d, farmMinSize, farmMinSize)
	}
	if w > farmMaxSize || d > farmMaxSize {
		return farmPlan{}, fmt.Sprintf("farm footprint too large (%dx%d), max %dx%d (one water source hydrates 4 blocks around)", w, d, farmMaxSize, farmMaxSize)
	}
	p := farmPlan{FloorY: min(from[1], to[1]), MinX: minX, MaxX: maxX, MinZ: minZ, MaxZ: maxZ}
	cx, cz := (minX+maxX)/2, (minZ+maxZ)/2
	p.Water = [3]int{cx, p.FloorY, cz}
	for x := minX; x <= maxX; x++ {
		for z := minZ; z <= maxZ; z++ {
			if x == cx && z == cz {
				continue
			}
			p.Soil = append(p.Soil, [3]int{x, p.FloorY, z})
		}
	}
	p.Gate = [3]int{cx, p.FloorY + 1, maxZ + 1}
	for x := minX - 1; x <= maxX+1; x++ {
		for z := minZ - 1; z <= maxZ+1; z++ {
			if x != minX-1 && x != maxX+1 && z != minZ-1 && z != maxZ+1 {
				continue
			}
			c := [3]int{x, p.FloorY + 1, z}
			corner := (x == minX-1 || x == maxX+1) && (z == minZ-1 || z == maxZ+1)
			switch {
			case corner:
				p.Corners = append(p.Corners, c)
			case c == p.Gate:
			default:
				p.Ring = append(p.Ring, c)
			}
		}
	}
	return p, ""
}

func (p farmPlan) record(dim string, o farmItems) StructureRecord {
	rec := StructureRecord{ID: fmt.Sprintf("farm:%d,%d,%d", p.MinX, p.FloorY, p.MinZ), Kind: "farm", Dim: dim}
	rec.Blocks = append(rec.Blocks, StructBlock{Pos: p.Water, Kind: "water", Item: "water"})
	for _, s := range p.Soil {
		rec.Blocks = append(rec.Blocks, StructBlock{Pos: s, Kind: "till", Item: "farmland"})
	}
	if o.Fence != "" {
		for _, c := range p.Ring {
			rec.Blocks = append(rec.Blocks, StructBlock{Pos: c, Item: o.Fence})
		}
	}
	if o.Gate != "" {
		rec.Blocks = append(rec.Blocks, StructBlock{Pos: p.Gate, Item: o.Gate, Facing: "south"})
	}
	if o.Torch {
		for _, c := range p.Corners {
			rec.Blocks = append(rec.Blocks, StructBlock{Pos: c, Item: "torch"})
		}
	}
	return rec
}

type farmItems struct {
	Hoe, Seed, Fence, Gate string
	Torch                  bool
	Bucket                 bool
}

func (tb *Toolbox) buildFarm(ctx context.Context, args map[string]any) map[string]any {
	from, ok1 := parsePos3(args["from"])
	to, ok2 := parsePos3(args["to"])
	if !ok1 || !ok2 {
		return map[string]any{"ok": false, "reason": "missing_bounds", "hint": "shape=farm 需要 from/to 给出农田对角（y=地面层高度，3x3~9x9；中心有水则用中心，附近有天然水源也可，否则需要水桶）。"}
	}
	plan, why := planFarm(from, to)
	if why != "" {
		return map[string]any{"ok": false, "reason": "invalid_footprint", "hint": why}
	}
	dim := tb.World.DimName()
	if dim == "" {
		dim = "overworld"
	}
	inv := tb.World.InvSummary()
	items := farmItems{
		Hoe: pickInvItem(inv, "", func(n string) bool { return strings.HasSuffix(n, "_hoe") }),
		Seed: pickInvItem(inv, normalizeItemKeyword(strArg(args, "item")), func(n string) bool {
			return n == "wheat_seeds" || n == "beetroot_seeds" || n == "carrot" || n == "potato"
		}),
		Fence: pickInvItem(inv, "", func(n string) bool { return strings.HasSuffix(n, "_fence") && !strings.HasSuffix(n, "_fence_gate") }),
		Gate:  pickInvItem(inv, "", func(n string) bool { return strings.HasSuffix(n, "_fence_gate") }),
		Torch: inv["torch"] >= 4,
	}
	waterPresent := proto.IsWaterSource(tb.World.GetBlockState(plan.Water[0], plan.Water[1], plan.Water[2]))
	naturalWater := [3]int{}
	hasNaturalWater := false
	if !waterPresent {
		if wpos, ok := tb.findFarmNaturalWater(plan); ok {
			// Existing natural water within hydration range: use it as the irrigation source and turn the
			// former center cell back into soil (no bucket needed).
			naturalWater = wpos
			hasNaturalWater = true
			plan.Water = wpos
			waterPresent = true
			plan.Soil = append(plan.Soil, [3]int{(plan.MinX + plan.MaxX) / 2, plan.FloorY, (plan.MinZ + plan.MaxZ) / 2})
		}
	}
	items.Bucket = inv["water_bucket"] > 0
	if !waterPresent && !items.Bucket && inv["bucket"] > 0 {
		if src, ok := tb.findNearbyWaterSource(14); ok {
			_ = tb.Use(ctx, map[string]any{"action": "interact", "item": "bucket", "x": float64(src[0]), "y": float64(src[1]), "z": float64(src[2])})
			inv = tb.World.InvSummary()
			items.Bucket = inv["water_bucket"] > 0
		}
	}

	// Never build on top of existing structures.
	for x := plan.MinX - 1; x <= plan.MaxX+1; x++ {
		for z := plan.MinZ - 1; z <= plan.MaxZ+1; z++ {
			for y := plan.FloorY; y <= plan.FloorY+2; y++ {
				cur := tb.World.GetBlockName(x, y, z)
				if isStructuralBlock(cur) && cur != "farmland" && !strings.Contains(cur, "fence") && cur != "torch" {
					return map[string]any{"ok": false, "reason": "site_occupied", "block": cur, "pos": [3]int{x, y, z},
						"hint": fmt.Sprintf("选址内已有人工建筑方块 %s@[%d,%d,%d]，换一块空地。", cur, x, y, z)}
				}
			}
		}
	}
	var missing []string
	if items.Hoe == "" {
		missing = append(missing, "锄头(任意 *_hoe)")
	}
	if items.Seed == "" {
		missing = append(missing, "种子(wheat_seeds 等)")
	}
	if !waterPresent && !items.Bucket {
		if inv["bucket"] > 0 {
			missing = append(missing, "满水桶(water_bucket，当前背包只有空桶 bucket；需先找静止水源 level=0 舀满，流动水无法舀取)")
		} else {
			missing = append(missing, "水桶(water_bucket)")
		}
	}
	if len(missing) > 0 {
		return map[string]any{"ok": false, "reason": "insufficient_materials", "missing": missing,
			"hint": "农田需要 水源 + 锄头 + 种子（围栏/栅栏门/火把可选）；备齐后再 build(shape=farm)。"}
	}

	// Ground that cannot be tilled (stone, sand, holes ...) is converted to dirt when dirt is available.
	var groundFix [][3]int
	for _, s := range plan.Soil {
		cur := tb.World.GetBlockName(s[0], s[1], s[2])
		if cur == "" || cur == "grass_block" || cur == "dirt" || cur == "farmland" {
			continue
		}
		groundFix = append(groundFix, s)
	}
	if len(groundFix) > inv["dirt"] {
		return map[string]any{"ok": false, "reason": "insufficient_materials",
			"missing": []string{fmt.Sprintf("dirt×%d（地面有 %d 格不能直接耕种，需要泥土垫平）", len(groundFix)-inv["dirt"], len(groundFix))},
			"hint":    "选一块更平的草地/泥地，或先备足泥土。"}
	}

	tb.registerStructure(plan.record(dim, items))

	deadline := time.Now().Add(maxBuildBudget)
	phases := []map[string]any{}
	note := func(name string, done, total int) {
		phases = append(phases, map[string]any{"step": name, "done": done, "of": total})
	}
	stopped := func() string {
		if ctx.Err() != nil {
			return "cancelled"
		}
		if time.Now().After(deadline) {
			return "time_budget"
		}
		return ""
	}
	fctx := withForceDig(ctx)

	// 1. Clear natural solid obstacles above the plot (trees, hills): floor+1..floor+2 over plot + ring.
	var obstacles [][3]int
	for x := plan.MinX - 1; x <= plan.MaxX+1; x++ {
		for z := plan.MinZ - 1; z <= plan.MaxZ+1; z++ {
			for y := plan.FloorY + 1; y <= plan.FloorY+2; y++ {
				cur := tb.World.GetBlockName(x, y, z)
				if cur != "" && !world.IsPassable(cur) && !isStructuralBlock(cur) && !tb.isPlacedBlock(dim, x, y, z) {
					obstacles = append(obstacles, [3]int{x, y, z})
				}
			}
		}
	}
	done := 0
	for _, o := range obstacles {
		if stopped() != "" {
			break
		}
		tb.gotoNearBlock(fctx, o)
		if _, r := tb.digBlockAt(fctx, o[0], o[1], o[2]); r == "" {
			done++
		}
	}
	note("清障", done, len(obstacles))

	// 2. Level the ground (dig the wrong block, lay dirt).
	done = 0
	for _, g := range groundFix {
		if stopped() != "" {
			break
		}
		tb.gotoNearBlock(fctx, g)
		if cur := tb.World.GetBlockName(g[0], g[1], g[2]); cur != "" && !world.IsAir(cur) && !world.IsReplaceable(cur) {
			_, _ = tb.digBlockAt(fctx, g[0], g[1], g[2])
		}
		if res := tb.Place(ctx, map[string]any{"item": "dirt", "x": float64(g[0]), "y": float64(g[1]), "z": float64(g[2]), "_no_move": true}); res["ok"] == true {
			done++
		}
	}
	if len(groundFix) > 0 {
		note("垫平地面", done, len(groundFix))
	}

	// 3. Water source dug into the floor level, then poured.
	if stopped() == "" && !waterPresent {
		w := plan.Water
		tb.gotoNearBlock(fctx, w)
		if cur := tb.World.GetBlockName(w[0], w[1], w[2]); cur != "" && !world.IsAir(cur) && cur != "water" {
			_, _ = tb.digBlockAt(fctx, w[0], w[1], w[2])
		}
		okw := tb.pourWaterAt(ctx, w)
		n := 0
		if okw {
			n = 1
		}
		note("水源", n, 1)
		if !okw {
			return map[string]any{
				"ok":        false,
				"reason":    "water_failed",
				"shape":     "farm",
				"footprint": fmt.Sprintf("%dx%d", plan.MaxX-plan.MinX+1, plan.MaxZ-plan.MinZ+1),
				"floor_y":   plan.FloorY,
				"water":     plan.Water,
				"steps":     phases,
				"hint":      fmt.Sprintf("中心水坑 [%d,%d,%d] 未能成功注入水源，停止后续干耕（无水耕地会很快退化为泥土）；请检查水桶或水坑周围遮挡后重试。", w[0], w[1], w[2]),
			}
		}
	}

	// 4. Till the soil (state-based, resumable): nearest-first snake order.
	soil := append([][3]int(nil), plan.Soil...)
	sort.Slice(soil, func(i, j int) bool {
		if soil[i][0] != soil[j][0] {
			return soil[i][0] < soil[j][0]
		}
		if soil[i][0]%2 == 0 {
			return soil[i][2] < soil[j][2]
		}
		return soil[i][2] > soil[j][2]
	})
	tilled, newlyTilled, consecTillFail, soilTotal := 0, 0, 0, len(soil)
	for _, s := range soil {
		if r := stopped(); r != "" {
			break
		}
		cur := tb.World.GetBlockName(s[0], s[1], s[2])
		if cur == "farmland" {
			tilled++
			continue
		}
		if consecTillFail >= 4 && newlyTilled == 0 {
			break
		}
		tb.gotoNearBlock(ctx, s)
		res := tb.Use(ctx, map[string]any{"action": "interact", "item": items.Hoe, "x": float64(s[0]), "y": float64(s[1]), "z": float64(s[2])})
		if ok, _ := res["ok"].(bool); ok && tb.World.GetBlockName(s[0], s[1], s[2]) == "farmland" {
			tilled++
			newlyTilled++
			consecTillFail = 0
		} else {
			consecTillFail++
		}
	}
	note("耕地", tilled, soilTotal)

	// 5. Plant every tilled cell.
	var plantCells [][3]int
	for _, s := range soil {
		if tb.World.GetBlockName(s[0], s[1], s[2]) == "farmland" && world.IsAir(tb.World.GetBlockName(s[0], s[1]+1, s[2])) {
			plantCells = append(plantCells, [3]int{s[0], s[1] + 1, s[2]})
		}
	}
	planted := 0
	for i := 0; i < len(plantCells) && stopped() == ""; i += houseChunk {
		end := min(i+houseChunk, len(plantCells))
		raw := make([]any, 0, end-i)
		for _, c := range plantCells[i:end] {
			raw = append(raw, []any{float64(c[0]), float64(c[1]), float64(c[2])})
		}
		res := tb.Build(ctx, map[string]any{"shape": "blocks", "blocks": raw, "item": items.Seed})
		if n, ok := res["placed"].(int); ok {
			planted += n
		}
		if r, _ := res["reason"].(string); r == "no_item" {
			break
		}
	}
	note("播种", planted, len(plantCells))

	// 6. Fence ring + gate + corner torches (optional materials).
	type extra struct {
		name, item, facing string
		cells              [][3]int
	}
	for _, e := range []extra{
		{"围栏", items.Fence, "", plan.Ring},
		{"栅栏门", items.Gate, "south", [][3]int{plan.Gate}},
		{"火把", map[bool]string{true: "torch"}[items.Torch], "", plan.Corners},
	} {
		if e.item == "" || stopped() != "" {
			continue
		}
		raw := make([]any, 0, len(e.cells))
		for _, c := range e.cells {
			if cur := tb.World.GetBlockName(c[0], c[1], c[2]); cur == "" || (!world.IsAir(cur) && !world.IsReplaceable(cur)) {
				continue
			}
			raw = append(raw, []any{float64(c[0]), float64(c[1]), float64(c[2])})
		}
		if len(raw) == 0 {
			continue
		}
		sub := map[string]any{"shape": "blocks", "blocks": raw, "item": e.item}
		if e.facing != "" {
			sub["facing"] = e.facing
		}
		res := tb.Build(ctx, sub)
		n, _ := res["placed"].(int)
		note(e.name, n, len(raw))
	}
	tb.syncInventoryNow()

	telemetry.Emit("struct_event", map[string]any{"kind": "farm_build", "sid": plan.record(dim, items).ID, "skind": "farm", "total": soilTotal, "done": tilled, "remaining": soilTotal - tilled, "detail": fmt.Sprintf("newly_tilled=%d planted=%d/%d", newlyTilled, planted, len(plantCells)), "dur_ms": time.Since(deadline.Add(-maxBuildBudget)).Milliseconds()})
	out := map[string]any{
		"ok":            true,
		"shape":         "farm",
		"footprint":     fmt.Sprintf("%dx%d", plan.MaxX-plan.MinX+1, plan.MaxZ-plan.MinZ+1),
		"floor_y":       plan.FloorY,
		"water":         plan.Water,
		"natural_water": hasNaturalWater,
		"tilled":        tilled,
		"newly_tilled":  newlyTilled,
		"planted":       planted,
		"steps":         phases,
	}
	if r := stopped(); r != "" {
		out["reason"] = r
		if r == "time_budget" && (newlyTilled > 0 || planted > 0) {
			out["hint"] = "本次时间预算用尽；用相同参数再次调用 build(shape=farm) 即可从断点继续（已完成的格子自动跳过）。"
		} else {
			out["ok"] = false
			if r == "time_budget" {
				out["reason"] = "till_stalled"
				out["hint"] = "本次未成功新开垦任何耕地，请停止在原地重复 build(shape=farm)，检查地块受保护状态或换一块平坦草地。"
			}
		}
	} else if tilled < soilTotal && newlyTilled == 0 && planted == 0 {
		out["ok"] = false
		out["reason"] = "till_stalled"
		out["hint"] = fmt.Sprintf("连续尝试后本轮新开垦 0 格（总计 %d/%d 格），请勿继续重复调用 build(shape=farm)，优先收割现有耕地或另选空地。", tilled, soilTotal)
	} else if tilled < soilTotal {
		out["hint"] = fmt.Sprintf("本次新开垦 %d 格，还有 %d 格未耕（多为上方被占/不是草泥地），可检查障碍后再补耕。", newlyTilled, soilTotal-tilled)
	} else if planted < len(plantCells) {
		out["hint"] = fmt.Sprintf("已开垦 %d 格，种子只够播种 %d 格（缺口 %d 格）；补种子后再用 task kind=farm 补种即可。", tilled, planted, len(plantCells)-planted)
	}
	if hasNaturalWater {
		out["irrigation_source"] = fmt.Sprintf("使用附近天然水源 [%d,%d,%d]，无需水桶", naturalWater[0], naturalWater[1], naturalWater[2])
	}
	return out
}

// findFarmNaturalWater finds an existing natural water source within hydration range (Chebyshev <=4,
// same floor level or one above) of the plot, maximizing how many plot cells it hydrates.
func (tb *Toolbox) findFarmNaturalWater(plan farmPlan) ([3]int, bool) {
	center := [3]int{(plan.MinX + plan.MaxX) / 2, plan.FloorY, (plan.MinZ + plan.MaxZ) / 2}
	cells := append([][3]int{center}, plan.Soil...)
	best := [3]int{}
	bestScore := 0
	bestDist := math.MaxFloat64
	found := false
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	for x := plan.MinX - 4; x <= plan.MaxX+4; x++ {
		for z := plan.MinZ - 4; z <= plan.MaxZ+4; z++ {
			if x >= plan.MinX && x <= plan.MaxX && z >= plan.MinZ && z <= plan.MaxZ {
				continue // keep the chosen plot footprint clean; use water outside it
			}
			for dy := 0; dy <= 1; dy++ {
				y := plan.FloorY + dy
				if !proto.IsWaterSource(tb.World.GetBlockStateLocked(x, y, z)) {
					continue
				}
				score := 0
				for _, c := range cells {
					if c[0] == center[0] && c[2] == center[2] && c[1] == center[1] {
						continue // center handled separately; it's always hydrated if covered by score check below
					}
					if farmAbs(x-c[0]) <= 4 && farmAbs(z-c[2]) <= 4 && (y == c[1] || y == c[1]+1) {
						score++
					}
				}
				if farmAbs(x-center[0]) <= 4 && farmAbs(z-center[2]) <= 4 && (y == center[1] || y == center[1]+1) {
					score++
				}
				if score == 0 {
					continue
				}
				dist := math.Abs(float64(x-center[0])) + math.Abs(float64(z-center[2]))
				if score > bestScore || (score == bestScore && dist < bestDist) {
					bestScore = score
					bestDist = dist
					best = [3]int{x, y, z}
					found = true
				}
			}
		}
	}
	return best, found
}

// findNearbyWaterSource scans within radius blocks for a still water source block (fluid level == 0)
// that an empty bucket can actually scoop into a water_bucket.
func (tb *Toolbox) findNearbyWaterSource(radius int) ([3]int, bool) {
	if tb == nil || tb.World == nil {
		return [3]int{}, false
	}
	px, py, pz := tb.World.Pos()
	cx, cy, cz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	best := [3]int{}
	bestDist := math.MaxFloat64
	found := false
	tb.World.Mu.RLock()
	for dx := -radius; dx <= radius; dx++ {
		for dz := -radius; dz <= radius; dz++ {
			for dy := -5; dy <= 4; dy++ {
				bx, by, bz := cx+dx, cy+dy, cz+dz
				if !proto.IsWaterSource(tb.World.GetBlockStateLocked(bx, by, bz)) {
					continue
				}
				d := float64(dx*dx + dy*dy + dz*dz)
				if d < bestDist {
					bestDist = d
					best = [3]int{bx, by, bz}
					found = true
				}
			}
		}
	}
	tb.World.Mu.RUnlock()
	return best, found
}

// gotoNearBlock walks to within comfortable reach of p (best effort).
func (tb *Toolbox) gotoNearBlock(ctx context.Context, p [3]int) {
	px, py, pz := tb.World.Pos()
	if dist3(float64(p[0])+0.5, float64(p[1])+0.5, float64(p[2])+0.5, px, py+1.62, pz) <= 3.8 {
		return
	}
	_ = tb.Ctrl.Goto(ctx, float64(p[0])+0.5, float64(p[1]), float64(p[2])+0.5, 3.0, 8*time.Second)
}

var _ = math.Abs
