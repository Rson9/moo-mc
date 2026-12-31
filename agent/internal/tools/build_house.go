package tools

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// House blueprint: a deliberate, non-destructive "design" builder.
//
//	foundation (fill under floor, never dig the neighbourhood) -> floor -> walls with a door gap and
//	evenly spaced windows -> flat roof with a 1-block overhang -> interior torches.
//
// Site preparation only touches the footprint volume, never removes existing structures, and every placed
// block is registered so later resource gathering/pathfinding leaves the house alone.

const (
	houseMinSize = 5
	houseMaxSize = 13
	houseChunk   = 40
)

type houseOptions struct {
	WallItem   string
	FloorItem  string
	RoofItem   string
	WindowItem string
	DoorItem   string
	Height     int
	DoorSide   string // north | south | east | west
}

type housePlan struct {
	FloorY       int
	MinX, MaxX   int
	MinZ, MaxZ   int
	Height       int
	DoorSide     string
	Floor        [][3]int
	Walls        [][3]int
	Windows      [][3]int
	Roof         [][3]int
	Torches      [][3]int
	Door         [3]int
	Interior     [][3]int // free volume that must be clear (floor+1 .. floor+H-1... inside walls)
	SiteVolume   [][3]int // everything the house occupies (floor layer .. roof layer)
	FootprintXZ  [][2]int
	DoorFacing   string
	WindowsCount int
}

func planHouse(from, to [3]int, o houseOptions) (housePlan, string) {
	minX, maxX := min(from[0], to[0]), max(from[0], to[0])
	minZ, maxZ := min(from[2], to[2]), max(from[2], to[2])
	floorY := min(from[1], to[1])
	w, d := maxX-minX+1, maxZ-minZ+1
	if w < houseMinSize || d < houseMinSize {
		return housePlan{}, fmt.Sprintf("house footprint too small (%dx%d), min %dx%d", w, d, houseMinSize, houseMinSize)
	}
	if w > houseMaxSize || d > houseMaxSize {
		return housePlan{}, fmt.Sprintf("house footprint too large (%dx%d), max %dx%d", w, d, houseMaxSize, houseMaxSize)
	}
	h := o.Height
	if h < 3 {
		h = 3
	}
	if h > 5 {
		h = 5
	}
	side := strings.ToLower(o.DoorSide)
	switch side {
	case "north", "south", "east", "west":
	default:
		side = "south"
	}
	p := housePlan{FloorY: floorY, MinX: minX, MaxX: maxX, MinZ: minZ, MaxZ: maxZ, Height: h, DoorSide: side, DoorFacing: side}
	midX, midZ := (minX+maxX)/2, (minZ+maxZ)/2
	switch side {
	case "north":
		p.Door = [3]int{midX, floorY + 1, minZ}
	case "south":
		p.Door = [3]int{midX, floorY + 1, maxZ}
	case "east":
		p.Door = [3]int{maxX, floorY + 1, midZ}
	case "west":
		p.Door = [3]int{minX, floorY + 1, midZ}
	}
	isDoorCell := func(x, y, z int) bool {
		return x == p.Door[0] && z == p.Door[2] && (y == floorY+1 || y == floorY+2)
	}
	windowSet := map[[3]int]bool{}
	addSideWindows := func(side string) {
		if side == p.DoorSide {
			return
		}
		switch side {
		case "north", "south":
			z := minZ
			if side == "south" {
				z = maxZ
			}
			for i, x := 0, minX+1; x <= maxX-1; i, x = i+1, x+1 {
				if i%2 == 1 {
					windowSet[[3]int{x, floorY + 2, z}] = true
				}
			}
		default:
			x := minX
			if side == "east" {
				x = maxX
			}
			for i, z := 0, minZ+1; z <= maxZ-1; i, z = i+1, z+1 {
				if i%2 == 1 {
					windowSet[[3]int{x, floorY + 2, z}] = true
				}
			}
		}
	}
	for _, s := range []string{"north", "south", "east", "west"} {
		addSideWindows(s)
	}

	for x := minX; x <= maxX; x++ {
		for z := minZ; z <= maxZ; z++ {
			p.FootprintXZ = append(p.FootprintXZ, [2]int{x, z})
			p.Floor = append(p.Floor, [3]int{x, floorY, z})
			perimeter := x == minX || x == maxX || z == minZ || z == maxZ
			for y := floorY + 1; y <= floorY+h; y++ {
				c := [3]int{x, y, z}
				p.SiteVolume = append(p.SiteVolume, c)
				if !perimeter {
					p.Interior = append(p.Interior, c)
					continue
				}
				if isDoorCell(x, y, z) {
					continue
				}
				if windowSet[c] {
					p.Windows = append(p.Windows, c)
					continue
				}
				p.Walls = append(p.Walls, c)
			}
		}
	}
	for x := minX - 1; x <= maxX+1; x++ {
		for z := minZ - 1; z <= maxZ+1; z++ {
			c := [3]int{x, floorY + h + 1, z}
			p.Roof = append(p.Roof, c)
			p.SiteVolume = append(p.SiteVolume, c)
		}
	}
	for _, f := range p.Floor {
		p.SiteVolume = append(p.SiteVolume, f)
	}
	p.Torches = [][3]int{{minX + 1, floorY + 1, minZ + 1}, {maxX - 1, floorY + 1, maxZ - 1}}
	p.WindowsCount = len(p.Windows)
	return p, ""
}

type houseStep struct {
	Label     string
	Item      string
	Facing    string
	Half      string
	Positions [][3]int
	Clear     bool
}

// materialNeeds returns total block counts per item (floor/walls/roof/windows) excluding foundation fill.
func (p housePlan) materialNeeds(o houseOptions) map[string]int {
	need := map[string]int{}
	need[o.FloorItem] += len(p.Floor)
	need[o.WallItem] += len(p.Walls)
	need[o.RoofItem] += len(p.Roof)
	if o.WindowItem != "" {
		need[o.WindowItem] += len(p.Windows)
	}
	return need
}

// resolveInvMaterial resolves a generic building-material keyword (planks/log/wool/...) to a concrete
// carried item ID; returns the original keyword unchanged when the bag has no matching item.
func resolveInvMaterial(inv map[string]int, kw string) string {
	kw = normalizeItemKeyword(kw)
	if kw == "" {
		return ""
	}
	if inv[kw] > 0 {
		return kw
	}
	var names []string
	for n, c := range inv {
		if c > 0 && world.ItemKeywordMatches(n, kw) {
			names = append(names, n)
		}
	}
	if len(names) > 0 {
		sort.Strings(names)
		return names[0]
	}
	return kw
}

// pickInvItem resolves the first inventory item whose name satisfies pred, preferring exact `prefer`.
func pickInvItem(inv map[string]int, prefer string, pred func(string) bool) string {
	if prefer != "" && inv[prefer] > 0 {
		return prefer
	}
	var names []string
	for k, v := range inv {
		if v > 0 && pred(k) {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	if len(names) > 0 {
		return names[0]
	}
	return ""
}

func (tb *Toolbox) buildHouse(ctx context.Context, args map[string]any) map[string]any {
	from, ok1 := parsePos3(args["from"])
	to, ok2 := parsePos3(args["to"])
	if !ok1 || !ok2 {
		return map[string]any{"ok": false, "reason": "missing_bounds", "hint": "shape=house 需要 from/to 给出地基对角（y 为地板层高度，建议 7x7 左右）。"}
	}
	inv := tb.World.InvSummary()
	wall := resolveInvMaterial(inv, strArg(args, "item"))
	if wall == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "shape=house 需要 item 作为墙体材料（如 oak_planks / cobblestone）。"}
	}
	floorItem := normalizeItemKeyword(strArg(args, "floor_item"))
	if floorItem != "" {
		floorItem = resolveInvMaterial(inv, floorItem)
	}
	roofItem := normalizeItemKeyword(strArg(args, "roof_item"))
	if roofItem != "" {
		roofItem = resolveInvMaterial(inv, roofItem)
	}
	opts := houseOptions{
		WallItem:  wall,
		FloorItem: floorItem,
		RoofItem:  roofItem,
		Height:    intArg(args, "height", 3),
		DoorSide:  strArg(args, "door_side"),
	}
	if opts.FloorItem == "" {
		opts.FloorItem = wall
	}
	if opts.RoofItem == "" {
		opts.RoofItem = wall
		if strings.HasSuffix(wall, "_planks") && inv[strings.TrimSuffix(wall, "_planks")+"_slab"] > 0 {
			opts.RoofItem = strings.TrimSuffix(wall, "_planks") + "_slab"
		}
	}
	opts.WindowItem = normalizeItemKeyword(strArg(args, "window_item"))
	if opts.WindowItem != "" {
		opts.WindowItem = resolveInvMaterial(inv, opts.WindowItem)
	}
	isGlass := func(n string) bool { return strings.HasSuffix(n, "glass_pane") || strings.HasSuffix(n, "glass") }
	if opts.WindowItem == "" {
		opts.WindowItem = pickInvItem(inv, "glass_pane", func(n string) bool { return n == "glass_pane" || n == "glass" })
	}
	if opts.WindowItem != "" && !isGlass(opts.WindowItem) && inv[opts.WindowItem] == 0 {
		opts.WindowItem = ""
	}
	opts.DoorItem = pickInvItem(inv, normalizeItemKeyword(strArg(args, "door_item")), func(n string) bool {
		return strings.HasSuffix(n, "_door") && !strings.Contains(n, "trap") && !strings.HasPrefix(n, "iron_")
	})

	plan, why := planHouse(from, to, opts)
	if why != "" {
		return map[string]any{"ok": false, "reason": "invalid_footprint", "hint": why}
	}

	// Refuse to build over somebody else's / our own unrelated structures.
	allowed := []string{opts.WallItem, opts.FloorItem, opts.RoofItem, opts.WindowItem, opts.DoorItem}
	for _, c := range plan.SiteVolume {
		cur := tb.World.GetBlockName(c[0], c[1], c[2])
		if !isStructuralBlock(cur) {
			continue
		}
		match := false
		for _, a := range allowed {
			if a != "" && (cur == a || strings.Contains(cur, strings.TrimSuffix(a, "_planks"))) {
				match = true
				break
			}
		}
		if !match {
			return map[string]any{"ok": false, "reason": "site_occupied", "block": cur, "pos": c,
				"hint": fmt.Sprintf("选址范围内已有人工建筑方块 %s@%v，请换一块空地（不会自动拆除既有建筑）。", cur, c)}
		}
	}

	// Foundation fill under the floor (levelling by filling, never by digging the surroundings).
	var foundation [][3]int
	for _, xz := range plan.FootprintXZ {
		for dy, y := 1, plan.FloorY-1; dy <= 5; dy, y = dy+1, y-1 {
			cur := tb.World.GetBlockName(xz[0], y, xz[1])
			if cur == "" || !(world.IsPassable(cur) || world.IsReplaceable(cur) || world.IsLiquid(cur)) {
				break
			}
			foundation = append(foundation, [3]int{xz[0], y, xz[1]})
		}
	}
	need := plan.materialNeeds(opts)
	need[opts.WallItem] += len(foundation)
	var missing []map[string]any
	for item, n := range need {
		if item != "" && inv[item] < n {
			missing = append(missing, map[string]any{"item": item, "need": n, "have": inv[item]})
		}
	}
	if len(missing) > 0 {
		sort.Slice(missing, func(i, j int) bool { return missing[i]["item"].(string) < missing[j]["item"].(string) })
		return map[string]any{"ok": false, "reason": "insufficient_materials", "missing": missing,
			"hint": "材料不足以一次盖完整栋房子（避免半拉子工程）；先备齐 missing 里的材料再 build。"}
	}

	// Site clearing: only natural, non-passable blocks inside the house volume (floor layer included).
	dim := tb.World.DimName()
	if dim == "" {
		dim = "overworld"
	}
	var clearCells [][3]int
	for _, c := range append(append([][3]int{}, plan.Floor...), plan.SiteVolume...) {
		cur := tb.World.GetBlockName(c[0], c[1], c[2])
		if cur == "" || world.IsPassable(cur) || isStructuralBlock(cur) || tb.isPlacedBlock(dim, c[0], c[1], c[2]) {
			continue
		}
		clearCells = append(clearCells, c)
	}
	clearCells = dedupePositions(clearCells)

	steps := []houseStep{
		{Label: "整地(仅地基范围内的天然方块)", Clear: true, Positions: clearCells},
		{Label: "地基填充", Item: opts.WallItem, Positions: foundation},
		{Label: "地板", Item: opts.FloorItem, Positions: plan.Floor},
		{Label: "墙体", Item: opts.WallItem, Positions: plan.Walls},
	}
	if opts.WindowItem != "" {
		steps = append(steps, houseStep{Label: "窗户", Item: opts.WindowItem, Positions: plan.Windows})
	} else {
		steps = append(steps, houseStep{Label: "窗洞(无玻璃，以墙补齐)", Item: opts.WallItem, Positions: plan.Windows})
	}
	steps = append(steps, houseStep{Label: "屋顶", Item: opts.RoofItem, Half: roofHalf(opts.RoofItem), Positions: plan.Roof})
	if opts.DoorItem != "" {
		steps = append(steps, houseStep{Label: "房门", Item: opts.DoorItem, Facing: plan.DoorFacing, Positions: [][3]int{plan.Door}})
	}
	if inv["torch"] > 0 {
		steps = append(steps, houseStep{Label: "室内照明", Item: "torch", Positions: plan.Torches})
	}

	// Record the design so maintenance can diff it against the live world later (even if this call is resumed).
	tb.registerStructure(plan.record(dim, opts))

	deadline := time.Now().Add(maxBuildBudget)
	summary := []map[string]any{}
	totalPlaced, totalRemaining := 0, 0
	stopped := ""
	for _, st := range steps {
		if len(st.Positions) == 0 {
			continue
		}
		stepPlaced, stepRemain := 0, 0
		for i := 0; i < len(st.Positions); i += houseChunk {
			if ctx.Err() != nil {
				stopped = "cancelled"
				break
			}
			if time.Now().After(deadline) {
				stopped = "time_budget"
				break
			}
			end := min(i+houseChunk, len(st.Positions))
			raw := make([]any, 0, end-i)
			for _, c := range st.Positions[i:end] {
				raw = append(raw, []any{float64(c[0]), float64(c[1]), float64(c[2])})
			}
			sub := map[string]any{"shape": "blocks", "blocks": raw, "item": st.Item}
			if st.Clear {
				sub["_house_clear"] = true
			}
			if st.Facing != "" {
				sub["facing"] = st.Facing
			}
			if st.Half != "" {
				sub["half"] = st.Half
			}
			res := tb.buildHouseChunk(ctx, sub)
			if n, ok := res["placed"].(int); ok {
				stepPlaced += n
			}
			if n, ok := res["cleared"].(int); ok && st.Clear {
				stepPlaced += n
			}
			if n, ok := res["remaining"].(int); ok {
				stepRemain += n
			}
			if r, _ := res["reason"].(string); r != "" && r != "time_budget" {
				stopped = r
				break
			}
		}
		totalPlaced += stepPlaced
		totalRemaining += stepRemain
		summary = append(summary, map[string]any{"step": st.Label, "done": stepPlaced, "remaining": stepRemain})
		if stopped != "" {
			break
		}
	}
	tb.syncInventoryNow()
	telemetry.Emit("struct_event", map[string]any{"kind": "house_build", "sid": plan.record(dim, opts).ID, "skind": "house", "total": len(plan.Floor) + len(plan.Walls) + len(plan.Windows) + len(plan.Roof), "done": totalPlaced, "remaining": totalRemaining, "detail": stopped, "dur_ms": time.Since(deadline.Add(-maxBuildBudget)).Milliseconds()})
	out := map[string]any{
		"ok":        stopped == "" || stopped == "time_budget",
		"shape":     "house",
		"footprint": fmt.Sprintf("%dx%d", plan.MaxX-plan.MinX+1, plan.MaxZ-plan.MinZ+1),
		"floor_y":   plan.FloorY,
		"door":      plan.Door,
		"door_side": plan.DoorSide,
		"windows":   plan.WindowsCount,
		"placed":    totalPlaced,
		"remaining": totalRemaining,
		"steps":     summary,
	}
	if stopped != "" {
		out["reason"] = stopped
		if stopped == "time_budget" {
			out["hint"] = "本次时间预算用尽；用相同参数再次调用 build(shape=house) 即可从断点继续（已完成的方块会自动跳过）。"
		}
	}
	return out
}

func roofHalf(item string) string {
	if strings.HasSuffix(item, "_slab") {
		return "bottom"
	}
	return ""
}

func dedupePositions(in [][3]int) [][3]int {
	seen := make(map[[3]int]bool, len(in))
	out := make([][3]int, 0, len(in))
	for _, p := range in {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// buildHouseChunk executes one chunk: either a forced explicit clear of site cells or a normal block placement.
func (tb *Toolbox) buildHouseChunk(ctx context.Context, sub map[string]any) map[string]any {
	if forced, _ := sub["_house_clear"].(bool); forced {
		raw, _ := sub["blocks"].([]any)
		cleared, failed := 0, 0
		fctx := withForceDig(ctx)
		for _, e := range raw {
			p, ok := parsePos3(e)
			if !ok {
				continue
			}
			cur := tb.World.GetBlockName(p[0], p[1], p[2])
			if world.IsPassable(cur) {
				continue
			}
			if px, py, pz := tb.World.Pos(); dist3(float64(p[0])+0.5, float64(p[1])+0.5, float64(p[2])+0.5, px, py+1.62, pz) > 4.4 {
				_ = tb.Ctrl.Goto(fctx, float64(p[0])+0.5, float64(p[1]), float64(p[2])+0.5, 3.0, 0)
			}
			if _, reason := tb.digBlockAt(fctx, p[0], p[1], p[2]); reason == "" {
				cleared++
			} else if reason == "interrupted_by_damage" || reason == "cancelled" {
				return map[string]any{"cleared": cleared, "remaining": 1, "reason": reason}
			} else {
				failed++
			}
		}
		return map[string]any{"cleared": cleared, "remaining": failed}
	}
	return tb.Build(ctx, sub)
}

func (p housePlan) record(dim string, o houseOptions) StructureRecord {
	rec := StructureRecord{ID: fmt.Sprintf("house:%d,%d,%d", p.MinX, p.FloorY, p.MinZ), Kind: "house", Dim: dim}
	add := func(cells [][3]int, item, facing, half string) {
		if item == "" {
			return
		}
		for _, c := range cells {
			rec.Blocks = append(rec.Blocks, StructBlock{Pos: c, Item: item, Facing: facing, Half: half})
		}
	}
	add(p.Floor, o.FloorItem, "", "")
	add(p.Walls, o.WallItem, "", "")
	if o.WindowItem != "" {
		add(p.Windows, o.WindowItem, "", "")
	} else {
		add(p.Windows, o.WallItem, "", "")
	}
	add(p.Roof, o.RoofItem, "", roofHalf(o.RoofItem))
	if o.DoorItem != "" {
		add([][3]int{p.Door}, o.DoorItem, p.DoorFacing, "")
	}
	return rec
}
