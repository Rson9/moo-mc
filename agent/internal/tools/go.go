package tools

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/spatial"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

var disposableScaffoldBlocks = []string{
	"cobblestone", "cobbled_deepslate", "blackstone", "basalt",
	"stone", "deepslate", "andesite", "diorite", "granite", "tuff",
	"nether_bricks", "end_stone", "sandstone", "dirt", "netherrack",
}

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

func parseCardinalVec(dir string) (float64, float64) {
	switch strings.ToLower(strings.TrimSpace(dir)) {
	case "n", "north", "北":
		return 0, -1
	case "s", "south", "南":
		return 0, 1
	case "e", "east", "东":
		return 1, 0
	case "w", "west", "西":
		return -1, 0
	case "ne", "northeast", "东北":
		return 0.707, -0.707
	case "nw", "northwest", "西北":
		return -0.707, -0.707
	case "se", "southeast", "东南":
		return 0.707, 0.707
	case "sw", "southwest", "西南":
		return -0.707, 0.707
	default:
		return 0, 0
	}
}

func isDisposableScaffold(name string) bool {
	for _, s := range disposableScaffoldBlocks {
		if s == name {
			return true
		}
	}
	return false
}

func (tb *Toolbox) scaffoldBlockAllowed(name string) bool {
	if tb.World != nil && tb.World.DimName() == "the_nether" {
		// In the_nether, A* scaffolding strictly requires Ghast-fireball-proof blocks (BlastResistance >= 4.2,
		// matching pickBridgeBlock) so netherrack/dirt are NEVER placed over lava oceans!
		p, ok := proto.BlockProps(name)
		return ok && p.BlastResistance >= 4.2
	}
	return true
}

func (tb *Toolbox) scaffoldTotalCount() int {
	if tb.World == nil {
		return 0
	}
	inv := tb.World.InvSummary()
	total := 0
	for _, name := range disposableScaffoldBlocks {
		if tb.scaffoldBlockAllowed(name) {
			total += inv[name]
		}
	}
	return total
}

func (tb *Toolbox) findScaffoldItem() string {
	if tb.World == nil {
		return ""
	}
	inv := tb.World.InvSummary()
	for _, name := range disposableScaffoldBlocks {
		if inv[name] > 0 && tb.scaffoldBlockAllowed(name) {
			return name
		}
	}
	return ""
}

// BlockOps returns terrain-modification callbacks (digging, scaffolding, scaffold count &
// tick-calibrated tool-aware break cost) for motion.Controller.
func (tb *Toolbox) BlockOps() *motion.BlockOps {
	return &motion.BlockOps{
		HasScaffold: func() bool {
			return tb.findScaffoldItem() != ""
		},
		ScaffoldCount: func() int {
			return tb.scaffoldTotalCount()
		},
		BreakCostTicks: func(x, y, z int) float64 {
			if tb.World == nil {
				return 0
			}
			blk := tb.World.GetBlockName(x, y, z)
			if blk == "" || world.IsPassable(blk) {
				return 0
			}
			// Never tunnel through structures / base terrain or dig out our own standing support over an abyss/lava.
			if tb.structureProtection(x, y, z, blk) != "" {
				return protectedBreak
			}
			px, py, pz := tb.World.Pos()
			if tb.isUnsafeUnderfootDig(px, py, pz, x, y, z) {
				return protectedBreak
			}
			// Estimate ticks using best hotbar/held tool for this block.
			toolName := tb.bestAvailableToolName(blk)
			ms := world.DigTimeMs(blk, toolName, 0, 0, 0, true, false)
			if ms <= 0 {
				return 2.0
			}
			return float64(ms) / 50.0
		},
		BreakBlock: func(ctx context.Context, x, y, z int) bool {
			if blk := tb.World.GetBlockName(x, y, z); blk != "" && !world.IsPassable(blk) {
				if spec, ok := world.BlockDigSpecs[blk]; ok && spec.Tool != world.ToolNone && tb.bestAvailableToolName(blk) == "" {
					_, _ = tb.EnsureOptimalToolForTarget(ctx, blk, 4)
				}
			}
			_, reason := tb.digBlockAt(ctx, x, y, z)
			return reason == ""
		},
		PlaceBlock: func(ctx context.Context, x, y, z int) bool {
			if tb.World != nil && motion.IsProtectedWaterChannel(tb.World, x, y, z) {
				return false
			}
			item := tb.findScaffoldItem()
			if item == "" {
				return false
			}
			res := tb.Place(ctx, map[string]any{
				"item":     item,
				"x":        float64(x),
				"y":        float64(y),
				"z":        float64(z),
				"_fast":    true,
				"_no_move": true,
				"_op_ctx":  "pathfind",
			})
			ok, _ := res["ok"].(bool)
			return ok
		},
	}
}

// adjustGoTargetToStandable keeps a valid standing target unchanged; if the requested (x,y,z)
// points inside a solid/non-standable cell (e.g. a crafting table/furnace block coordinate or a
// cell with blocked headroom), snaps to the nearest physically standable cell around it.
func (tb *Toolbox) adjustGoTargetToStandable(tx, ty, tz, px, py, pz float64) (float64, float64, float64, bool) {
	if tb == nil || tb.World == nil {
		return tx, ty, tz, false
	}
	wx, wy, wz := int(math.Floor(tx)), int(math.Floor(ty)), int(math.Floor(tz))
	standable := func(x, y, z int) bool {
		feet := tb.World.GetBlockName(x, y, z)
		head := tb.World.GetBlockName(x, y+1, z)
		below := tb.World.GetBlockName(x, y-1, z)
		if world.IsSolid(feet) || world.IsSolid(head) {
			return false
		}
		return world.IsSolid(below) || world.IsLiquid(below) || world.IsClimbable(below)
	}
	if standable(wx, wy, wz) {
		return tx, ty, tz, false
	}
	bestDist := math.MaxFloat64
	best := [3]int{wx, wy, wz}
	found := false
	for r := 1; r <= 2; r++ {
		for dx := -r; dx <= r; dx++ {
			for dz := -r; dz <= r; dz++ {
				if max(absIntLocal(dx), absIntLocal(dz)) != r {
					continue
				}
				for _, dy := range []int{1, 0, -1} {
					x, y, z := wx+dx, wy+dy, wz+dz
					if !standable(x, y, z) {
						continue
					}
					d := math.Hypot(float64(x)+0.5-px, float64(z)+0.5-pz)
					if d < bestDist {
						bestDist = d
						best = [3]int{x, y, z}
						found = true
					}
				}
			}
		}
		if found {
			break
		}
	}
	if !found {
		return tx, ty, tz, false
	}
	return float64(best[0]) + 0.5, float64(best[1]), float64(best[2]) + 0.5, true
}

func (tb *Toolbox) moveResult(mode string, res motion.GotoResult, target ...[3]int) map[string]any {
	if res.OK {
		out := map[string]any{
			"ok":      true,
			"mode":    mode,
			"arrived": res.Arrived,
			"moved":   res.Moved,
			"pos":     res.Pos,
			"near":    tb.nearSummary(),
		}
		if under, roofY := motion.IsUnderground(tb.World, motion.BlockPos{X: res.Pos[0], Y: res.Pos[1], Z: res.Pos[2]}); under {
			out["underground"] = true
			out["roof_y"] = roofY
		}
		if !res.Arrived && res.Moved >= 6 {
			out["hint"] = fmt.Sprintf("已顺利前进 %.0f 格但路途较远尚未抵达，可继续朝目标前进。", res.Moved)
		}
		return out
	}
	if res.Reason == "interrupted_by_damage" {
		return map[string]any{
			"ok":     false,
			"mode":   mode,
			"reason": "interrupted_by_damage",
			"moved":  res.Moved,
			"pos":    res.Pos,
			"hint":   "行进途中受到攻击或死亡，已立即停下，请优先应对威胁。",
		}
	}
	if res.Reason == "interrupted_by_message" {
		return map[string]any{
			"ok":     false,
			"mode":   mode,
			"reason": "interrupted_by_message",
			"moved":  res.Moved,
			"pos":    res.Pos,
			"hint":   "行进途中收到玩家新消息，已停下以便及时响应或调整路线。",
		}
	}
	ways := tb.findWalkableWays()
	hint := "四周暂无直接可走路径。"
	blockedReason := ""
	if len(ways) > 0 {
		hint = "被挡住了。可用 self.ways 里的实测可走坐标绕开。"
	}
	if res.Reason == "no_path" && len(target) > 0 {
		tgt := target[0]
		hDist := math.Hypot(float64(tgt[0]-res.Pos[0]), float64(tgt[2]-res.Pos[2]))
		dy := tgt[1] - res.Pos[1]
		tgtHead := tb.World.GetBlockName(tgt[0], tgt[1]+1, tgt[2])
		switch {
		case !world.IsPassable(tgtHead) && !spatial.IsPortalBlock(tgtHead):
			blockedReason = "low_ceiling"
			hint = fmt.Sprintf("目标位置 [%d,%d,%d] 上方有 %s（净空不足 2 格，人进不去），需先挖开上方方块。", tgt[0], tgt[1], tgt[2], tgtHead)
		case hDist <= 4 && dy < -3:
			blockedReason = "drop_too_deep"
			hint = fmt.Sprintf("目标比你低 %d 格（安全下落上限 3 格），请先挖台阶或绕路下去。", -dy)
		case hDist <= 4 && dy >= 2:
			blockedReason = "vertical_step_too_high"
			hint = fmt.Sprintf("目标比你高 %d 格（单步最多跳 1 格），需垫脚、挖阶梯或找坡道上去。", dy)
		default:
			blockedReason = "blocked_by_terrain"
			if len(ways) == 0 {
				hint = "四周被实心方块围住或无 2 格净空通道，可先挖开挡路方块。"
			}
		}
	}
	out := map[string]any{
		"ok":     false,
		"mode":   mode,
		"reason": res.Reason,
		"moved":  res.Moved,
		"pos":    res.Pos,
		"self": map[string]any{
			"pos":    res.Pos,
			"ways":   ways,
			"around": tb.localAround(res.Pos),
		},
		"hint": hint,
	}
	if d := res.Diag; d != nil {
		out["diagnostic"] = d
		var facts []string
		if d.InWater {
			facts = append(facts, "你在水中")
		}
		if d.Underground {
			if d.RoofY != 0 {
				facts = append(facts, fmt.Sprintf("地下(roof_y=%d)", d.RoofY))
			} else {
				facts = append(facts, "地下")
			}
		}
		facts = append(facts, fmt.Sprintf("头顶净空%d格", d.Headroom))
		if d.NextAction != "" {
			facts = append(facts, fmt.Sprintf("原路径下一步=%s→[%d,%d,%d]", d.NextAction, d.NextBlock[0], d.NextBlock[1], d.NextBlock[2]))
		}
		if len(d.NextBreak) > 0 {
			facts = append(facts, fmt.Sprintf("计划挖块%d个", len(d.NextBreak)))
		}
		if len(d.NextPlace) > 0 {
			facts = append(facts, fmt.Sprintf("计划放块%d个", len(d.NextPlace)))
		}
		if len(d.FailedBlocks) > 0 {
			facts = append(facts, fmt.Sprintf("近期失败格%d个", len(d.FailedBlocks)))
		}
		if d.PathRemaining > 0 {
			facts = append(facts, fmt.Sprintf("剩余路点%d", d.PathRemaining))
		}
		out["hint"] = hint + " 现场事实：" + strings.Join(facts, "，") + "。"
	}
	if under, roofY := motion.IsUnderground(tb.World, motion.BlockPos{X: res.Pos[0], Y: res.Pos[1], Z: res.Pos[2]}); under {
		out["underground"] = true
		out["roof_y"] = roofY
	}
	if blockedReason != "" {
		out["blocked_reason"] = blockedReason
	}
	return out
}

func (tb *Toolbox) isSafeStand(x, y, z int) bool {
	if y < -60 || y > 318 {
		return false
	}
	below := tb.World.GetBlockName(x, y-1, z)
	feet := tb.World.GetBlockName(x, y, z)
	head := tb.World.GetBlockName(x, y+1, z)
	if !world.IsSolid(below) || world.IsLiquid(below) || below == "lava" || below == "cactus" || below == "magma_block" || below == "fire" {
		return false
	}
	if !world.IsPassable(feet) || world.IsLiquid(feet) || feet == "fire" || feet == "sweet_berry_bush" {
		return false
	}
	if !world.IsPassable(head) || head == "lava" || head == "fire" {
		return false
	}
	return true
}

// ensureUnstuckAfterTP waits briefly for the destination chunk to stream in after a teleport,
// and ONLY if the bot is actually suffocating inside solid blocks, nudges it to the nearest 3D safe spot.
// Returns (true, newPos) when a nudge was performed so callers can report it transparently.
func (tb *Toolbox) ensureUnstuckAfterTP() (bool, [3]int) {
	if tb.RCON == nil || tb.RCON.Password == "" {
		return false, [3]int{}
	}
	var ix, iy, iz int
	for i := 0; i < 8; i++ {
		time.Sleep(100 * time.Millisecond)
		nx, ny, nz := tb.World.Pos()
		ix, iy, iz = int(math.Floor(nx)), int(math.Floor(ny)), int(math.Floor(nz))
		if tb.World.HasChunkAt(ix, iz) {
			break
		}
	}
	if !tb.World.HasChunkAt(ix, iz) {
		return false, [3]int{}
	}
	feet := tb.World.GetBlockName(ix, iy, iz)
	head := tb.World.GetBlockName(ix, iy+1, iz)
	suffocating := !world.IsPassable(feet) || !world.IsPassable(head)

	// Also detect mid-air teleportation (no solid ground or water within 3 blocks below),
	// which would cause fatal fall damage (e.g. tp @p 42 95 20 in mid-air above End island).
	midAir := false
	if !suffocating && feet != "water" {
		hasFloorNear := false
		for dy := 1; dy <= 3; dy++ {
			b := tb.World.GetBlockName(ix, iy-dy, iz)
			if !world.IsPassable(b) || b == "water" {
				hasFloorNear = true
				break
			}
		}
		midAir = !hasFloorNear
	}
	if !suffocating && !midAir {
		return false, [3]int{}
	}

	// If teleported into mid-air, snap down onto the highest safe solid ground beneath (within 64 blocks).
	// Start at drop := 3 because a solid floor at iy-4 has standing air at cy = iy-3.
	if midAir {
		for drop := 3; drop <= 64; drop++ {
			cy := iy - drop
			if cy < -60 {
				break
			}
			for r := 0; r <= 2; r++ {
				for dx := -r; dx <= r; dx++ {
					for dz := -r; dz <= r; dz++ {
						if r > 0 && dx != r && dx != -r && dz != r && dz != -r {
							continue
						}
						if tb.isSafeStand(ix+dx, cy, iz+dz) {
							_, _ = tb.RCON.ExecOne(tb.tpCoordsCmd(float64(ix+dx)+0.5, float64(cy), float64(iz+dz)+0.5))
							time.Sleep(150 * time.Millisecond)
							return true, [3]int{ix + dx, cy, iz + dz}
						}
					}
				}
			}
		}
		return false, [3]int{}
	}

	// Search local 3D neighborhood first (dx,dz in [-3,3], dy in [-4,4]) by nearest 3D distance,
	// so adjacent dug chambers are always preferred over jumping dozens of blocks vertically.
	bestFound := false
	bestDist2 := 1 << 30
	var bx, by, bz int
	for dx := -3; dx <= 3; dx++ {
		for dz := -3; dz <= 3; dz++ {
			cx, cz := ix+dx, iz+dz
			if !tb.World.HasChunkAt(cx, cz) {
				continue
			}
			for dy := -4; dy <= 4; dy++ {
				cy := iy + dy
				if cy < -60 || cy > 318 {
					continue
				}
				d2 := dx*dx + dy*dy + dz*dz
				if d2 >= bestDist2 {
					continue
				}
				if tb.isSafeStand(cx, cy, cz) {
					bestFound = true
					bestDist2 = d2
					bx, by, bz = cx, cy, cz
				}
			}
		}
	}

	// Fallback: search vertically outward (nearest |dy| first, max ±16) in the same column.
	if !bestFound {
		for d := 5; d <= 16; d++ {
			if tb.isSafeStand(ix, iy+d, iz) {
				bestFound, bx, by, bz = true, ix, iy+d, iz
				break
			}
			if tb.isSafeStand(ix, iy-d, iz) {
				bestFound, bx, by, bz = true, ix, iy-d, iz
				break
			}
		}
	}
	if !bestFound {
		return false, [3]int{}
	}

	_, _ = tb.RCON.ExecOne(tb.tpCoordsCmd(float64(bx)+0.5, float64(by), float64(bz)+0.5))
	time.Sleep(250 * time.Millisecond)
	return true, [3]int{bx, by, bz}
}

func (tb *Toolbox) currentDimension() string {
	if tb.World == nil {
		return "minecraft:overworld"
	}
	tb.World.Mu.RLock()
	dim := strings.TrimSpace(tb.World.Dimension)
	tb.World.Mu.RUnlock()
	if dim == "" || dim == "overworld" {
		return "minecraft:overworld"
	}
	if !strings.Contains(dim, ":") {
		return "minecraft:" + dim
	}
	return dim
}

// tpCoordsCmd builds an RCON teleport command in the bot's current dimension
// so teleporting inside the Nether or the End never warps the bot back to the Overworld.
func (tb *Toolbox) tpCoordsCmd(x, y, z float64) string {
	dim := tb.currentDimension()
	if dim != "minecraft:overworld" {
		return fmt.Sprintf("execute in %s run tp %s %.1f %.1f %.1f", dim, tb.Username, x, y, z)
	}
	return fmt.Sprintf("tp %s %.1f %.1f %.1f", tb.Username, x, y, z)
}

func (tb *Toolbox) findNearestDroppedItem(keyword string, maxDist float64) *world.Entity {
	return tb.findNearestDroppedItemFiltered(keyword, maxDist, nil)
}

func (tb *Toolbox) findNearestDroppedItemFiltered(keyword string, maxDist float64, skip map[int32]bool) *world.Entity {
	if tb.World == nil {
		return nil
	}
	kw := normalizeItemKeyword(keyword)
	px, py, pz := tb.World.Pos()
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	var best *world.Entity
	bestD := maxDist
	for _, e := range tb.World.Entities {
		if e == nil || e.TypeName != "item" || skip[e.ID] {
			continue
		}
		if kw != "" && !matchesItemKeyword(e.ItemName, kw) {
			continue
		}
		d := dist3(px, py, pz, e.X, e.Y, e.Z)
		if d < bestD {
			bestD = d
			cp := *e
			best = &cp
		}
	}
	return best
}

// goPickupDrop walks or swims to nearby matching dropped item entities and sweeps up all reachable
// stacks in one call (not just the single nearest one), tracking drifting items and skipping items
// that cannot be picked up so one unreachable stack never blocks the rest.
func (tb *Toolbox) goPickupDrop(ctx context.Context, keyword string, maxRadius float64) map[string]any {
	if tb.World == nil || tb.Ctrl == nil {
		return map[string]any{"ok": false, "mode": "pickup", "reason": "not_ready"}
	}
	if maxRadius <= 0 || maxRadius > 32 {
		maxRadius = 24
	}
	if keyword == "item" || keyword == "drop" || keyword == "drops" {
		keyword = ""
	}
	beforeInv := tb.World.InvSummary()
	deadline := time.Now().Add(30 * time.Second)
	failed := map[int32]bool{}
	pickedNames := []string{}
	attempted := 0
	sawDrop := false
	var lastRes motion.GotoResult
	pickedAny := false

	for time.Now().Before(deadline) && ctx.Err() == nil {
		e := tb.findNearestDroppedItemFiltered(keyword, maxRadius, failed)
		if e == nil {
			break
		}
		sawDrop = true
		// Skip item types that cannot fit into the current inventory; mark failed so we still
		// try other nearby stacks in the same sweep.
		tb.World.Mu.RLock()
		room := tb.canPickupItemLocked(e.ItemName)
		tb.World.Mu.RUnlock()
		if !room {
			failed[e.ID] = true
			continue
		}
		attempted++
		itemLabel := e.ItemName
		if itemLabel == "" {
			itemLabel = "item"
		}
		targetID := e.ID
		targetPicked := false
		interrupted := false
		perTargetDeadline := time.Now().Add(7 * time.Second)
		legs := 0
		for time.Now().Before(perTargetDeadline) && time.Now().Before(deadline) && ctx.Err() == nil && legs < 5 {
			legs++
			// 0.65m enters MC's 1.0m pickup magnet hitbox cleanly both on land and swimming in water.
			lastRes = tb.Ctrl.Goto(ctx, e.X, e.Y, e.Z, 0.65, 2500*time.Millisecond)
			time.Sleep(160 * time.Millisecond)

			tb.World.Mu.RLock()
			dead := tb.World.Health <= 0
			cur, stillThere := tb.World.Entities[targetID]
			if stillThere && cur != nil {
				cp := *cur
				e = &cp
			}
			tb.World.Mu.RUnlock()

			if dead {
				interrupted = true
				break
			}
			if !stillThere {
				targetPicked = true
				break
			}
			if lastRes.Reason == "interrupted_by_damage" || lastRes.Reason == "interrupted_by_message" || lastRes.Reason == "cancelled" {
				interrupted = true
				break
			}
			if lastRes.Arrived {
				time.Sleep(220 * time.Millisecond)
				tb.World.Mu.RLock()
				_, stillThere = tb.World.Entities[targetID]
				tb.World.Mu.RUnlock()
				if !stillThere {
					targetPicked = true
				}
				break // joined/arrived: if still present, mark failed and move on to next stack
			}
		}
		if targetPicked {
			pickedAny = true
			pickedNames = append(pickedNames, itemLabel)
		} else {
			failed[targetID] = true
		}
		if interrupted {
			break
		}
	}

	delta := tb.diffInvSafe(beforeInv)
	if len(delta) > 0 {
		pickedAny = true
	}
	if attempted == 0 && !pickedAny {
		if sawDrop {
			return map[string]any{
				"ok":     false,
				"mode":   "pickup",
				"reason": "inventory_full",
				"hint":   "附近有掉落物，但背包没有空位或可叠加空间，先整理/存箱再来捡。",
			}
		}
		return map[string]any{
			"ok":     false,
			"mode":   "pickup",
			"reason": "no_dropped_item",
			"hint":   fmt.Sprintf("附近 %.0f 格内没有匹配的地面或水面掉落物。", maxRadius),
		}
	}
	out := tb.moveResult("pickup", lastRes)
	if len(delta) > 0 {
		out["invDelta"] = delta
	}
	if len(pickedNames) > 0 {
		out["picked"] = pickedNames
		out["picked_count"] = len(pickedNames)
		out["target_item"] = pickedNames[len(pickedNames)-1]
	}
	out["picked_up"] = pickedAny
	if pickedAny {
		out["ok"] = true
		summary := strings.Join(pickedNames, "、")
		if summary == "" {
			summary = "附近掉落物"
		}
		msg := fmt.Sprintf("已拾取附近掉落物：%s。", summary)
		if len(failed) > 0 {
			msg += fmt.Sprintf("另有 %d 个未能拾取（可能不可达或背包已满）。", len(failed))
		}
		out["hint"] = msg
	} else if out["ok"] == true {
		out["ok"] = false
		out["reason"] = "pickup_failed"
		out["hint"] = fmt.Sprintf("已靠近附近掉落物但未能拾取（可能背包已满或被水流冲走）。")
	}
	return out
}

// Go handles all movement modes.
func (tb *Toolbox) Go(ctx context.Context, args map[string]any) map[string]any {
	tb.closeActiveWindow()
	if sneakReq, _ := args["sneak"].(bool); sneakReq && tb.Ctrl != nil {
		tb.Ctrl.SetSneak(true)
		defer tb.Ctrl.SetSneak(false)
	}
	mode := strArg(args, "mode")
	if mode == "" {
		mode = "point"
	}
	px, py, pz := tb.World.Pos()

	switch mode {
	case "turn":
		if _, hasX := args["x"]; hasX {
			tb.Ctrl.LookAt(numArg(args, "x", px), numArg(args, "y", py+1.5), numArg(args, "z", pz))
			return map[string]any{"ok": true, "mode": "turn"}
		}
		deg := float32(numArg(args, "degrees", 90))
		tb.World.Mu.Lock()
		tb.World.Yaw += deg
		tb.World.Mu.Unlock()
		if tb.Client != nil {
			// Let physics.go:Step() transmit the updated yaw paired with ClientTickEnd.
			time.Sleep(55 * time.Millisecond)
		}
		return map[string]any{"ok": true, "mode": "turn", "degrees": deg}

	case "tp":
		return map[string]any{
			"ok":     false,
			"mode":   "tp",
			"reason": "tp_disabled",
			"hint":   "纯原版生存模式下不支持瞬移传送，请使用 mode=point / target / wander 正常行走，或用 place 在脚下垫方块跳出坑。",
		}

	case "pickup":
		return tb.goPickupDrop(ctx, strArg(args, "target"), numArg(args, "radius", 24))

	case "target":
		wanted := strArg(args, "target")
		wantedLow := strings.ToLower(strings.TrimSpace(wanted))
		if wantedLow == "item" || wantedLow == "drop" || wantedLow == "drops" {
			return tb.goPickupDrop(ctx, "", 24)
		}
		var e *world.Entity
		if wanted == "" {
			e = tb.findNearestPlayer(36)
		} else {
			e = tb.findEntityByName(wanted, 36)
		}
		if e == nil && wanted != "" {
			// Fallback: if caller passed a dropped item name (e.g. target="iron_leggings"), go pick it up!
			if dropEnt := tb.findNearestDroppedItem(wanted, 24); dropEnt != nil {
				return tb.goPickupDrop(ctx, wanted, 24)
			}
		}
		if e == nil {
			return map[string]any{"ok": false, "reason": "target_not_found", "hint": "附近 36 格内没找到目标，先 observe 看看。"}
		}
		if e.TypeName == "item" {
			return tb.goPickupDrop(ctx, e.ItemName, 24)
		}
		// Continuously re-track moving targets in 3.5s legs until arrival, target lost, death, stuck, damage interrupt, or 30s cap.
		var res motion.GotoResult
		chaseDeadline := time.Now().Add(30 * time.Second)
		for {
			if time.Now().After(chaseDeadline) {
				break
			}
			res = tb.Ctrl.Goto(ctx, e.X, e.Y, e.Z, 2.2, 3500*time.Millisecond)
			if res.Arrived || ctx.Err() != nil || res.Reason == "stuck" || res.Reason == "no_path" || res.Reason == "interrupted_by_damage" || res.Reason == "interrupted_by_message" {
				break
			}
			tb.World.Mu.RLock()
			dead := tb.World.Health <= 0
			cur, ok := tb.World.Entities[e.ID]
			if ok {
				cp := *cur
				e = &cp
			}
			tb.World.Mu.RUnlock()
			if dead || !ok {
				break
			}
		}
		tb.Ctrl.LookAt(e.X, e.Y+1.4, e.Z)
		return tb.moveResult("target", res)

	case "explore":
		// Environment-aware exploration: if trapped underground in the Overworld, climb out to open sky first
		// instead of wandering aimlessly in dark caves trying to satisfy a horizontal XZ target.
		curBP := motion.BlockPos{X: int(math.Floor(px)), Y: int(math.Floor(py)), Z: int(math.Floor(pz))}
		if under, roofY := motion.IsUnderground(tb.World, curBP); under && curBP.Y < 62 {
			escRes := tb.Ctrl.GotoGoal(ctx, motion.NewGoalSurface(tb.World, curBP.Y), nil, 0, 14*time.Second)
			if escRes.OK || escRes.Moved >= 4 {
				out := tb.moveResult("explore", escRes)
				out["escaped_underground"] = true
				out["prev_roof_y"] = roofY
				out["visitedChunks"] = tb.World.VisitedChunkCount()
				return out
			}
		}

		// Baritone ExploreProcess: spiral outward over chunk grid to find closest unvisited chunks
		// and walk toward them using GoalCompositeAny + GoalXZ (with PreferSurface enabled automatically).
		curCX := int32(int(math.Floor(px)) >> 4)
		curCZ := int32(int(math.Floor(pz)) >> 4)
		var frontierGoals []motion.Goal
		var frontierCoords [][2]int
		for dist := int32(2); dist <= 14 && len(frontierGoals) < 6; dist++ {
			for dx := -dist; dx <= dist && len(frontierGoals) < 6; dx++ {
				for _, dz := range []int32{dist - abs32(dx), -(dist - abs32(dx))} {
					cx, cz := curCX+dx, curCZ+dz
					if !tb.World.IsChunkVisited(cx, cz) {
						wx := int(cx)*16 + 8
						wz := int(cz)*16 + 8
						frontierGoals = append(frontierGoals, motion.NewGoalXZ(wx, wz, 12.0))
						frontierCoords = append(frontierCoords, [2]int{wx, wz})
					}
					if dz == 0 {
						break
					}
				}
			}
		}
		if len(frontierGoals) == 0 {
			// Fallback if all nearby rings visited: push 48 blocks outward in a random cardinal direction.
			dirs := [4][2]int{{48, 0}, {-48, 0}, {0, 48}, {0, -48}}
			d := dirs[rand.Intn(4)]
			frontierGoals = append(frontierGoals, motion.NewGoalXZ(int(math.Floor(px))+d[0], int(math.Floor(pz))+d[1], 10.0))
		}
		res := tb.Ctrl.GotoGoal(ctx, motion.GoalCompositeAny{Goals: frontierGoals}, nil, 0, 22*time.Second)
		out := tb.moveResult("explore", res)
		out["visitedChunks"] = tb.World.VisitedChunkCount()
		if len(frontierCoords) > 0 {
			out["frontierTargetXZ"] = frontierCoords[0]
		}
		return out

	case "search":
		// Voyager exploreUntil: walk along direction (or unvisited frontier) in 24-block legs
		// until target_block or target_entity is spotted, or max_steps reached.
		tgtBlk := strings.ToLower(strArg(args, "target_block"))
		tgtEnt := strings.ToLower(strArg(args, "target_entity"))
		dirStr := strings.ToLower(strArg(args, "direction"))
		maxSteps := int(numArg(args, "max_steps", 4))
		if maxSteps < 1 {
			maxSteps = 1
		} else if maxSteps > 8 {
			maxSteps = 8
		}
		dxDir, dzDir := parseCardinalVec(dirStr)
		if dxDir == 0 && dzDir == 0 {
			// Pick a random direction when omitted.
			ang := rand.Float64() * 2 * math.Pi
			dxDir, dzDir = math.Cos(ang), math.Sin(ang)
		}

		checkFound := func() map[string]any {
			if tgtBlk != "" {
				if cands := tb.findBlocksByKeyword(tgtBlk, 24, 3); len(cands) > 0 {
					return map[string]any{"found": "block", "block": tgtBlk, "pos": cands[0], "matches": cands}
				}
			}
			if tgtEnt != "" {
				if e := tb.findEntityByName(tgtEnt, 32); e != nil {
					return map[string]any{"found": "entity", "entity": e.TypeName, "pos": [3]int{int(math.Floor(e.X)), int(math.Floor(e.Y)), int(math.Floor(e.Z))}}
				}
			}
			return nil
		}

		if hit := checkFound(); hit != nil {
			hit["ok"] = true
			hit["mode"] = "search"
			hit["steps"] = 0
			return hit
		}

		stepsTaken := 0
		consecutiveNoProgress := 0
		var lastRes motion.GotoResult
		for step := 1; step <= maxSteps; step++ {
			if ctx.Err() != nil {
				break
			}
			cpx, _, cpz := tb.World.Pos()
			tx := int(math.Round(cpx + dxDir*24.0))
			tz := int(math.Round(cpz + dzDir*24.0))
			lastRes = tb.Ctrl.GotoGoal(ctx, motion.NewGoalXZ(tx, tz, 6.0), nil, 0, 12*time.Second)
			stepsTaken = step
			if hit := checkFound(); hit != nil {
				hit["ok"] = true
				hit["mode"] = "search"
				hit["steps"] = stepsTaken
				hit["selfPos"] = lastRes.Pos
				return hit
			}
			if lastRes.Reason == "interrupted_by_damage" || lastRes.Reason == "interrupted_by_message" || lastRes.Reason == "cancelled" {
				out := tb.moveResult("search", lastRes)
				out["steps"] = stepsTaken
				return out
			}
			if !lastRes.OK {
				if lastRes.Moved < 1.5 {
					consecutiveNoProgress++
					if consecutiveNoProgress >= 2 {
						break
					}
				} else {
					consecutiveNoProgress = 0
				}
				// Slight yaw jitter to get around obstacles on next leg.
				ang := math.Atan2(dzDir, dxDir) + (rand.Float64()-0.5)*1.2
				dxDir, dzDir = math.Cos(ang), math.Sin(ang)
			} else {
				consecutiveNoProgress = 0
			}
		}
		out := tb.moveResult("search", lastRes)
		out["found"] = false
		out["steps"] = stepsTaken
		out["hint"] = fmt.Sprintf("已连续探索 %d 段但暂未发现目标，可换方向或继续探索。", stepsTaken)
		return out

	case "wander":
		rad := numArg(args, "radius", 16)
		if rad < 6 {
			rad = 6
		} else if rad > 48 {
			rad = 48
		}
		ways := tb.findWalkableWays()
		var tx, tz float64
		if len(ways) > 0 && rand.Float64() < 0.75 {
			pick := ways[rand.Intn(len(ways))]
			dx := float64(pick.X) - px
			dz := float64(pick.Z) - pz
			l := math.Max(1.0, math.Hypot(dx, dz))
			tx = math.Round(px + (dx/l)*rad)
			tz = math.Round(pz + (dz/l)*rad)
		} else {
			tx = math.Round(px + (rand.Float64()*2-1)*rad)
			tz = math.Round(pz + (rand.Float64()*2-1)*rad)
		}
		ty := tb.surfaceY(int(math.Floor(tx)), int(math.Floor(py)), int(math.Floor(tz)))
		res := tb.Ctrl.Goto(ctx, tx, float64(ty), tz, 2.0, 0)
		return tb.moveResult("wander", res)

	default: // point
		_, hasX := args["x"]
		_, hasZ := args["z"]
		var tx, ty, tz float64
		if (!hasX || !hasZ) && strArg(args, "mark") != "" && tb.Marks != nil {
			mName := strArg(args, "mark")
			m, found := tb.Marks.Find(mName)
			if !found {
				return map[string]any{"ok": false, "reason": "mark_not_found", "mark": mName, "marks": tb.Marks.List(), "hint": fmt.Sprintf("未找到名为 %s 的地点书签。", mName)}
			}
			tx, ty, tz = float64(m.Pos[0])+0.5, float64(m.Pos[1]), float64(m.Pos[2])+0.5
		} else {
			if !hasX || !hasZ {
				return map[string]any{"ok": false, "reason": "invalid_coords", "hint": "请提供有效 x、z 坐标或已保存的 mark 名称"}
			}
			tx = math.Floor(numArg(args, "x", px)) + 0.5
			tz = math.Floor(numArg(args, "z", pz)) + 0.5
			if _, hasY := args["y"]; hasY {
				ty = math.Floor(numArg(args, "y", py))
			} else {
				ty = float64(tb.surfaceY(int(math.Floor(tx)), int(math.Floor(py)), int(math.Floor(tz))))
			}
		}
		usedExactY := false
		if _, hasY := args["y"]; hasY || strArg(args, "mark") != "" {
			if ntx, nty, ntz, adjusted := tb.adjustGoTargetToStandable(tx, ty, tz, px, py, pz); adjusted {
				tx, ty, tz = ntx, nty, ntz
				usedExactY = true
			}
		}
		var res motion.GotoResult
		if _, hasY := args["y"]; !hasY && strArg(args, "mark") == "" {
			// When only x & z are specified, use GoalXZ so A* reaches the column at any elevation.
			res = tb.Ctrl.GotoGoal(ctx, motion.NewGoalXZ(int(math.Floor(tx)), int(math.Floor(tz)), 1.5), nil, 0, 0)
		} else {
			arriveRange := 0.45
			if usedExactY {
				arriveRange = 0.9
			}
			res = tb.Ctrl.Goto(ctx, tx, ty, tz, arriveRange, 0)
			if !res.OK && (res.Reason == "no_path" || res.Reason == "stuck") && math.Abs(ty-py) >= 3 && math.Hypot(tx-px, tz-pz) <= 32 {
				if hRes, used := tb.tryHierarchicalFloorGoto(ctx, tx, ty, tz); used {
					res = hRes
				}
			}
		}
		// If we arrived inside a nether_portal / end_portal, dwell up to 5.2s for vanilla 80-tick transit
		// so crossing a portal completes in one go() call instead of requiring 3 manual retries.
		if res.OK && res.Arrived && tb.World != nil {
			feetBlk := tb.World.GetBlockName(res.Pos[0], res.Pos[1], res.Pos[2])
			headBlk := tb.World.GetBlockName(res.Pos[0], res.Pos[1]+1, res.Pos[2])
			if feetBlk == "nether_portal" || headBlk == "nether_portal" || feetBlk == "end_portal" {
				tb.World.Mu.RLock()
				startDim := tb.World.Dimension
				startDmg := tb.World.DamageSeq
				startChat := tb.World.ChatSeq
				tb.World.Mu.RUnlock()
				deadline := time.Now().Add(5200 * time.Millisecond)
				dimChanged := false
				for time.Now().Before(deadline) && ctx.Err() == nil {
					tb.World.Mu.RLock()
					curDim := tb.World.Dimension
					dmg := tb.World.DamageSeq
					chat := tb.World.ChatSeq
					curReady := tb.World.PositionReady
					nx, ny, nz := tb.World.X, tb.World.Y, tb.World.Z
					tb.World.Mu.RUnlock()
					if curDim != startDim && curReady {
						dimChanged = true
						res.Pos = [3]int{int(math.Floor(nx)), int(math.Floor(ny)), int(math.Floor(nz))}
						break
					}
					if dmg > startDmg || chat > startChat {
						break
					}
					time.Sleep(150 * time.Millisecond)
				}
				out := tb.moveResult("point", res, [3]int{int(math.Floor(tx)), int(math.Floor(ty)), int(math.Floor(tz))})
				if dimChanged {
					out["dimensionChanged"] = true
					out["dimension"] = strings.TrimPrefix(tb.currentDimension(), "minecraft:")
				}
				return out
			}
		}
		return tb.moveResult("point", res, [3]int{int(math.Floor(tx)), int(math.Floor(ty)), int(math.Floor(tz))})
	}
}

// dimCmd wraps a positional/block RCON command with `execute in <dim> run` when outside the Overworld.
func (tb *Toolbox) dimCmd(cmd string) string {
	dim := tb.currentDimension()
	if dim == "" || dim == "minecraft:overworld" {
		return cmd
	}
	return fmt.Sprintf("execute in %s run %s", dim, cmd)
}

type walkableWay struct {
	Dir string `json:"dir"`
	X   int    `json:"x"`
	Y   int    `json:"y"`
	Z   int    `json:"z"`
}

func (tb *Toolbox) findWalkableWays() []walkableWay {
	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	yawDeg := tb.World.Yaw
	tb.World.Mu.RUnlock()

	baseY := int(math.Floor(py))
	dirs := []struct {
		name      string
		offsetDeg float64
	}{
		{"front", 0}, {"front_right", 45}, {"right", 90}, {"back_right", 135},
		{"back", 180}, {"back_left", -135}, {"left", -90}, {"front_left", -45},
	}
	ways := make([]walkableWay, 0, 4)
	for _, d := range dirs {
		rad := (float64(yawDeg) + d.offsetDeg) * math.Pi / 180.0
		for _, dist := range []float64{4.0, 2.5} {
			sx := int(math.Floor(px - math.Sin(rad)*dist))
			sz := int(math.Floor(pz + math.Cos(rad)*dist))
			foundY := math.MinInt
			for y := baseY + 1; y >= baseY-2; y-- {
				fl := tb.World.GetBlockName(sx, y-1, sz)
				ft := tb.World.GetBlockName(sx, y, sz)
				hd := tb.World.GetBlockName(sx, y+1, sz)
				if world.IsSolid(fl) && !world.IsLiquid(fl) && world.IsPassable(ft) && !world.IsLiquid(ft) && world.IsPassable(hd) {
					foundY = y
					break
				}
			}
			if foundY != math.MinInt {
				ways = append(ways, walkableWay{Dir: d.name, X: sx, Y: foundY, Z: sz})
				break
			}
		}
		if len(ways) >= 4 {
			break
		}
	}
	return ways
}

func (tb *Toolbox) localAround(pos [3]int) map[string]string {
	x, y, z := pos[0], pos[1], pos[2]
	pair := func(nx, nz int) string {
		f := tb.World.GetBlockName(nx, y, nz)
		h := tb.World.GetBlockName(nx, y+1, nz)
		if f == h {
			return f
		}
		return f + "/" + h
	}
	return map[string]string{
		"n":    pair(x, z-1),
		"s":    pair(x, z+1),
		"e":    pair(x+1, z),
		"w":    pair(x-1, z),
		"up":   tb.World.GetBlockName(x, y+2, z),
		"down": tb.World.GetBlockName(x, y-1, z),
	}
}

func (tb *Toolbox) nearSummary() map[string]any {
	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	bx, by, bz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	eye := [3]int{bx, int(math.Floor(py + 1.62)), bz}
	tb.World.Mu.RUnlock()

	win := spatial.Box{
		MinX: bx - 8, MinY: by - 4, MinZ: bz - 8,
		MaxX: bx + 8, MaxY: by + 5, MaxZ: bz + 8,
	}
	vis := spatial.BuildVisibilityMask(tb.World, win, eye)

	tb.World.Mu.RLock()
	type nearEnt struct {
		Name string `json:"name"`
		Dist int    `json:"dist"`
		Pos  [3]int `json:"pos"`
	}
	var ents []nearEnt
	var drops []nearEnt
	for _, e := range tb.World.Entities {
		if e.ID == tb.World.EntityID || e.TypeName == "experience_orb" {
			continue
		}
		ex, ey, ez := int(math.Floor(e.X)), int(math.Floor(e.Y)), int(math.Floor(e.Z))
		d := math.Sqrt((e.X-px)*(e.X-px) + (e.Y-py)*(e.Y-py) + (e.Z-pz)*(e.Z-pz))
		if e.TypeName == "item" {
			if d <= 8 && (vis.IsVisible(ex, ey, ez) || vis.IsVisible(ex, ey+1, ez)) {
				dropName := e.ItemName
				if dropName == "" {
					dropName = "item"
				}
				drops = append(drops, nearEnt{
					Name: dropName,
					Dist: int(math.Round(d)),
					Pos:  [3]int{int(math.Round(e.X)), int(math.Round(e.Y)), int(math.Round(e.Z))},
				})
			}
			continue
		}
		if d > 12 {
			continue
		}
		if win.Contains(ex, ey, ez) && !vis.IsVisible(ex, ey, ez) && !vis.IsVisible(ex, ey+1, ez) {
			continue
		}
		name := e.TypeName
		if e.TypeName == "player" && e.PlayerName != "" {
			name = e.PlayerName
		}
		ents = append(ents, nearEnt{
			Name: name,
			Dist: int(math.Round(d)),
			Pos:  [3]int{int(math.Round(e.X)), int(math.Round(e.Y)), int(math.Round(e.Z))},
		})
	}
	tb.World.Mu.RUnlock()

	sort.Slice(ents, func(i, j int) bool { return ents[i].Dist < ents[j].Dist })
	if len(ents) > 3 {
		ents = ents[:3]
	}
	sort.Slice(drops, func(i, j int) bool { return drops[i].Dist < drops[j].Dist })
	if len(drops) > 4 {
		drops = drops[:4]
	}

	surfaces := spatial.SummarizeVisibleSurfaces(tb.World, win, vis, [3]int{bx, by, bz}, 4)

	out := map[string]any{}
	if len(ents) > 0 {
		out["entities"] = ents
	}
	if len(drops) > 0 {
		out["drops"] = drops
	}
	if len(surfaces) > 0 {
		out["surfaces"] = surfaces
	}
	return out
}

// tryHierarchicalFloorGoto uses the cached 3D SpatialGraph (regions + portals/openings/ladders)
// to decompose winding multi-story tower/building climbs or descents into intermediate portal
// waypoints whenever flat single-shot A* gets trapped beneath an upper floor ceiling.
func (tb *Toolbox) tryHierarchicalFloorGoto(ctx context.Context, tx, ty, tz float64) (motion.GotoResult, bool) {
	if tb == nil || tb.World == nil || tb.Ctrl == nil {
		return motion.GotoResult{}, false
	}
	px, py, pz := tb.World.Pos()
	sx, sy, sz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	gx, gy, gz := int(math.Floor(tx)), int(math.Floor(ty)), int(math.Floor(tz))

	minX, maxX := min(sx, gx)-10, max(sx, gx)+10
	minY, maxY := max(-60, min(sy, gy)-4), min(318, max(sy, gy)+8)
	minZ, maxZ := min(sz, gz)-10, max(sz, gz)+10
	_, g := tb.spatialEngine().GetHeightfieldAndGraph(spatial.Box{
		MinX: minX, MinY: minY, MinZ: minZ,
		MaxX: maxX, MaxY: maxY, MaxZ: maxZ,
	})
	if g == nil || len(g.Regions) < 2 {
		return motion.GotoResult{}, false
	}

	findClosestRegion := func(x, y, z int, maxDist float64) string {
		if ref, ok := g.CellToRegion[[3]int{x, y, z}]; ok {
			return ref
		}
		bestRef := ""
		bestD := maxDist
		for c, ref := range g.CellToRegion {
			d := math.Sqrt(float64((c[0]-x)*(c[0]-x) + (c[1]-y)*(c[1]-y)*2 + (c[2]-z)*(c[2]-z)))
			if d < bestD {
				bestD = d
				bestRef = ref
			}
		}
		return bestRef
	}

	startRef := findClosestRegion(sx, sy, sz, 3.5)
	if startRef == "" {
		return motion.GotoResult{}, false
	}
	goalRef := findClosestRegion(gx, gy, gz, 8.0)

	type hop struct {
		prevRef   string
		portalPos [3]int
	}
	visited := map[string]hop{startRef: {}}
	queue := []string{startRef}
	bestReachRef := startRef
	bestScore := math.Abs(float64(gy-sy))*3.0 + math.Hypot(float64(gx-sx), float64(gz-sz))

	for len(queue) > 0 {
		curRef := queue[0]
		queue = queue[1:]
		if curRef == goalRef && goalRef != "" {
			bestReachRef = curRef
			break
		}
		reg := g.RegionByRef[curRef]
		if reg == nil {
			continue
		}
		for _, p := range reg.Portals {
			if !p.Passable || p.ToRef == "" {
				continue
			}
			if _, seen := visited[p.ToRef]; seen {
				continue
			}
			visited[p.ToRef] = hop{prevRef: curRef, portalPos: p.Pos}
			queue = append(queue, p.ToRef)
			if nr := g.RegionByRef[p.ToRef]; nr != nil {
				sc := math.Abs(float64(gy-nr.Anchor[1]))*3.0 + math.Hypot(float64(gx-nr.Anchor[0]), float64(gz-nr.Anchor[2]))
				if sc < bestScore-1.5 {
					bestScore = sc
					bestReachRef = p.ToRef
				}
			}
		}
	}

	if bestReachRef == startRef {
		return motion.GotoResult{}, false
	}

	var waypoints [][3]int
	for cur := bestReachRef; cur != startRef && cur != ""; {
		h, ok := visited[cur]
		if !ok {
			break
		}
		waypoints = append(waypoints, h.portalPos)
		cur = h.prevRef
	}
	if len(waypoints) == 0 {
		return motion.GotoResult{}, false
	}
	// Reverse to start -> goal order and cap at 4 intermediate hops.
	for i, j := 0, len(waypoints)-1; i < j; i, j = i+1, j-1 {
		waypoints[i], waypoints[j] = waypoints[j], waypoints[i]
	}
	if len(waypoints) > 4 {
		waypoints = waypoints[:4]
	}

	var lastRes motion.GotoResult
	progressed := false
	for _, wp := range waypoints {
		if ctx.Err() != nil {
			break
		}
		lastRes = tb.Ctrl.Goto(ctx, float64(wp[0])+0.5, float64(wp[1]), float64(wp[2])+0.5, 1.1, 8*time.Second)
		if lastRes.Reason == "interrupted_by_damage" || lastRes.Reason == "interrupted_by_message" || lastRes.Reason == "cancelled" {
			return lastRes, true
		}
		if !lastRes.OK && lastRes.Moved < 1.0 {
			break
		}
		progressed = true
	}
	if !progressed {
		return motion.GotoResult{}, false
	}
	finalRes := tb.Ctrl.Goto(ctx, tx, ty, tz, 0.55, 10*time.Second)
	cx, cy, cz := tb.World.Pos()
	finalRes.Moved = math.Round(dist3(px, py, pz, cx, cy, cz)*10) / 10
	return finalRes, true
}
