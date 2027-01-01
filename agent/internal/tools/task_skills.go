package tools

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func parseCardinalDir(dir string, yaw float32) (int, int, string) {
	switch strings.ToLower(strings.TrimSpace(dir)) {
	case "n", "north", "-z":
		return 0, -1, "北(-Z)"
	case "s", "south", "+z":
		return 0, 1, "南(+Z)"
	case "e", "east", "+x":
		return 1, 0, "东(+X)"
	case "w", "west", "-x":
		return -1, 0, "西(-X)"
	}
	// Derive cardinal heading from Minecraft yaw (0=+Z south, 90=-X west, 180=-Z north, -90=+X east).
	rad := float64(yaw) * math.Pi / 180.0
	dx := -math.Sin(rad)
	dz := math.Cos(rad)
	if math.Abs(dx) >= math.Abs(dz) {
		if dx >= 0 {
			return 1, 0, "东(+X)"
		}
		return -1, 0, "西(-X)"
	}
	if dz >= 0 {
		return 0, 1, "南(+Z)"
	}
	return 0, -1, "北(-Z)"
}

func (tb *Toolbox) pickBridgeBlock() string {
	if tb.World == nil {
		return ""
	}
	inv := tb.World.InvSummary()
	isNether := tb.World.DimName() == "the_nether"
	// Single deterministic rule driven purely by MC 26.4.1 BlockRuntimeProps:
	// - Must be a carried, non-falling, full-cube bulk terrain block (no hardcoded block lists).
	// - In the_nether: strictly require BlastResistance >= 4.2 (Ghast-proof); never silently fall back to netherrack!
	// - Tie-break deterministically by (BlastResistance desc, count desc, name asc).
	best := ""
	var bestRes float32 = -1
	bestCnt := -1
	for name, cnt := range inv {
		if cnt <= 0 || !isBulkTerrainBlock(name) || proto.BlockHasTag(name, proto.BlockTagFalling) {
			continue
		}
		bp, ok := proto.BlockProps(name)
		if !ok || !bp.FullCube || bp.HasFluid || bp.Replaceable {
			continue
		}
		if isNether && bp.BlastResistance < 4.2 {
			continue
		}
		if bp.BlastResistance > bestRes ||
			(bp.BlastResistance == bestRes && cnt > bestCnt) ||
			(bp.BlastResistance == bestRes && cnt == bestCnt && (best == "" || name < best)) {
			best = name
			bestRes = bp.BlastResistance
			bestCnt = cnt
		}
	}
	return best
}

func isValuableTunnelOre(name string) bool {
	switch name {
	case "iron_ore", "deepslate_iron_ore",
		"diamond_ore", "deepslate_diamond_ore",
		"gold_ore", "deepslate_gold_ore",
		"coal_ore", "deepslate_coal_ore",
		"emerald_ore", "deepslate_emerald_ore",
		"nether_quartz_ore", "nether_gold_ore",
		"ancient_debris":
		return true
	}
	return false
}

// runBridgeTask builds a continuous 1-wide horizontal bridge/road in a cardinal direction
// completely locally in Go (0 LLM calls per block) using 3-block lookahead burst placement:
// places up to 3 blocks ahead per stride at ~70ms/block before running continuously across them.
func (tb *Toolbox) runBridgeTask(ctx context.Context, tr *TaskRunner, id, dir string, length int) (string, string, map[string]int) {
	if tb.World == nil {
		return "failed", "world_not_ready", nil
	}
	tb.World.Mu.RLock()
	startDeath := tb.World.DeathSeq
	yaw := tb.World.Yaw
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	tb.World.Mu.RUnlock()
	beforeInv := tb.World.InvSummary()

	dx, dz, dirLabel := parseCardinalDir(dir, yaw)
	baseX := int(math.Floor(px))
	baseY := int(math.Floor(py))
	baseZ := int(math.Floor(pz))

	// Proactively ensure we carry a pickaxe before bridging through Nether basalt/blackstone or stone!
	probeBlk := "stone"
	if tb.World.DimName() == "the_nether" {
		probeBlk = "basalt"
	}
	tb.ActionMu.Lock()
	if crafted, ok := tb.EnsureOptimalToolForTarget(ctx, probeBlk, 8); ok && crafted != "" {
		tr.updateProgress(id, 0, length, fmt.Sprintf("铺桥清障前已自动制作 %s", crafted))
	}
	tb.ActionMu.Unlock()

	if tb.Ctrl != nil {
		tb.Ctrl.SetSneak(true)
		defer tb.Ctrl.SetSneak(false)
	}

	built := 0
	for step := 1; step <= length; {
		if ctx.Err() != nil {
			return "cancelled", fmt.Sprintf("向%s搭桥中止（已完成 %d/%d 格）", dirLabel, built, length), tb.diffInvSafe(beforeInv)
		}
		if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
			return "cancelled", why, tb.diffInvSafe(beforeInv)
		}

		// Determine burst window: up to 3 consecutive blocks ahead within player reach (~3.8 blocks).
		burstEnd := step
		maxBurst := step + 2
		if maxBurst > length {
			maxBurst = length
		}

		var toClear [][3]int
		lavaHit := false
		var lavaPos [3]int
		for s := step; s <= maxBurst; s++ {
			nx := baseX + dx*s
			nz := baseZ + dz*s
			if tb.World.GetBlockName(nx, baseY, nz) == "lava" || tb.World.GetBlockName(nx, baseY+1, nz) == "lava" {
				lavaHit = true
				lavaPos = [3]int{nx, baseY, nz}
				break
			}
			if world.IsSolid(tb.World.GetBlockName(nx, baseY, nz)) {
				toClear = append(toClear, [3]int{nx, baseY, nz})
			}
			if world.IsSolid(tb.World.GetBlockName(nx, baseY+1, nz)) {
				toClear = append(toClear, [3]int{nx, baseY + 1, nz})
			}
			burstEnd = s
		}

		if lavaHit && burstEnd < step {
			if built == 0 {
				return "failed", fmt.Sprintf("前方 [%d,%d,%d] 紧邻岩浆，未铺出任何格", lavaPos[0], lavaPos[1], lavaPos[2]), tb.diffInvSafe(beforeInv)
			}
			return "completed", fmt.Sprintf("前方 [%d,%d,%d] 遇到岩浆，安全停在已铺 %d/%d 格处", lavaPos[0], lavaPos[1], lavaPos[2], built, length), tb.diffInvSafe(beforeInv)
		}

		// Batch-clear headroom/feet obstacles in this burst window.
		if len(toClear) > 0 {
			tr.updateProgress(id, built, length, fmt.Sprintf("向%s清障并连铺 (%d/%d)", dirLabel, step, length))
			_ = tb.runPhysicalStep(ctx, "dig", map[string]any{"positions": positionsToAny(toClear)})
		}

		// Pipelined burst-place up to 3 floor blocks ahead in ONE 50ms burst (virtual chained support)!
		placedUpTo := step - 1
		outOfMat := false
		var burstTargets [][3]int
		cpx, cpy, cpz := tb.World.Pos()
		for s := step; s <= burstEnd; s++ {
			nx := baseX + dx*s
			nz := baseZ + dz*s
			if world.IsSolid(tb.World.GetBlockName(nx, baseY-1, nz)) {
				if len(burstTargets) == 0 {
					placedUpTo = s
				}
				continue
			}
			if dist3(float64(nx)+0.5, float64(baseY)-0.5, float64(nz)+0.5, cpx, cpy+1.62, cpz) > 4.3 {
				break
			}
			burstTargets = append(burstTargets, [3]int{nx, baseY - 1, nz})
		}

		if len(burstTargets) > 0 {
			mat := tb.pickBridgeBlock()
			if mat == "" {
				outOfMat = true
			} else {
				tr.updateProgress(id, built, length, fmt.Sprintf("向%s流水线连铺 x%d (%d/%d)", dirLabel, len(burstTargets), step, length))
				tb.ActionMu.Lock()
				_, missed := tb.placeBurstOpts(ctx, mat, burstTargets, "task:bridge", false)
				tb.ActionMu.Unlock()
				// Single diff-retry for any missed block (e.g. if a stack ran out mid-burst and needs next bridge material)
				for _, mp := range missed {
					if world.IsSolid(tb.World.GetBlockName(mp[0], mp[1], mp[2])) {
						continue
					}
					nextMat := tb.pickBridgeBlock()
					if nextMat == "" {
						outOfMat = true
						break
					}
					_ = tb.runPhysicalStep(ctx, "place", map[string]any{
						"item": nextMat, "x": float64(mp[0]), "y": float64(mp[1]), "z": float64(mp[2]),
						"_fast": true, "_no_move": true, "_op_ctx": "task:bridge",
					})
				}
			}
			// Advance placedUpTo across contiguous solid floor tiles
			for s := placedUpTo + 1; s <= burstEnd; s++ {
				if world.IsSolid(tb.World.GetBlockName(baseX+dx*s, baseY-1, baseZ+dz*s)) {
					placedUpTo = s
				} else {
					break
				}
			}
		}

		if placedUpTo < step {
			if outOfMat {
				return "completed", fmt.Sprintf("桥材已用完，共向%s铺设 %d/%d 格", dirLabel, built, length), tb.diffInvSafe(beforeInv)
			}
			return "failed", fmt.Sprintf("在 [%d,%d,%d] 无法放置桥面（已铺 %d/%d 格）", baseX+dx*step, baseY-1, baseZ+dz*step, built, length), tb.diffInvSafe(beforeInv)
		}

		// Stride smoothly in ONE continuous sneak-clamped move across all placed blocks in this burst!
		targetX := baseX + dx*placedUpTo
		targetZ := baseZ + dz*placedUpTo
		res := tb.runPhysicalStep(ctx, "go", map[string]any{
			"x": float64(targetX), "y": float64(baseY), "z": float64(targetZ), "radius": 0.9, "sneak": true,
		})
		if okv, _ := res["ok"].(bool); !okv {
			if built == 0 {
				return "failed", fmt.Sprintf("向%s推进至第 0/%d 格即受阻停步", dirLabel, length), tb.diffInvSafe(beforeInv)
			}
			return "completed", fmt.Sprintf("向%s推进至第 %d/%d 格受阻停步", dirLabel, built, length), tb.diffInvSafe(beforeInv)
		}
		built = placedUpTo
		step = placedUpTo + 1
		tr.updateProgress(id, built, length, fmt.Sprintf("向%s高速连铺 (%d/%d)", dirLabel, built, length))
		if outOfMat {
			return "completed", fmt.Sprintf("桥材已用完，共向%s铺设 %d/%d 格", dirLabel, built, length), tb.diffInvSafe(beforeInv)
		}
		if lavaHit && placedUpTo == burstEnd {
			return "completed", fmt.Sprintf("前方 [%d,%d,%d] 遇到岩浆，安全停在已铺 %d/%d 格处", lavaPos[0], lavaPos[1], lavaPos[2], built, length), tb.diffInvSafe(beforeInv)
		}
	}
	return "completed", fmt.Sprintf("向%s连续铺桥完成（共 %d 格，终点 [%d,%d,%d]）", dirLabel, built, baseX+dx*built, baseY, baseZ+dz*built), tb.diffInvSafe(beforeInv)
}

// runMineTask digs a safe 1x2 tunnel (or staircase descent to targetY when hasTargetY && curY > targetY)
// locally in Go (0 LLM calls), automatically checking for adjacent lava, expanding exposed ore veins,
// bridging floor pits, and placing torches every 7 blocks.
func (tb *Toolbox) runMineTask(ctx context.Context, tr *TaskRunner, id, dir string, length, targetY int, hasTargetY bool, targetPos ...[3]int) (string, string, map[string]int) {
	if tb.World == nil {
		return "failed", "world_not_ready", nil
	}
	if !tb.hasInventoryMatch("pickaxe") {
		tb.ActionMu.Lock()
		crafted, ok := tb.EnsureOptimalToolForTarget(ctx, "stone", length)
		tb.ActionMu.Unlock()
		if !ok || crafted == "" {
			return "failed", "背包里没有镐子且缺少现场制作镐子的原材料，无法执行自动下矿", nil
		}
		tr.updateProgress(id, 0, length, fmt.Sprintf("现场制作 %s 后开始下矿", crafted))
	}
	tb.World.Mu.RLock()
	startDeath := tb.World.DeathSeq
	yaw := tb.World.Yaw
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	tb.World.Mu.RUnlock()
	beforeInv := tb.World.InvSummary()

	dx, dz, dirLabel := parseCardinalDir(dir, yaw)
	curX := int(math.Floor(px))
	curY := int(math.Floor(py))
	curZ := int(math.Floor(pz))
	var tgt *[3]int
	if len(targetPos) > 0 {
		tgt = &targetPos[0]
	}

	dugSteps := 0
	oresMined := 0
	consecutiveFails := 0
	totalBudget := length
	if tgt != nil {
		hdist := absIntLocal(tgt[0]-curX) + absIntLocal(tgt[2]-curZ)
		desc := 0
		if hasTargetY && curY > targetY {
			desc = min(curY-targetY, 48)
		}
		totalBudget = min(128, max(length, hdist+desc+4))
	} else if hasTargetY && curY > targetY {
		descent := curY - targetY
		if descent > 48 {
			descent = 48
		}
		totalBudget += descent
	}
	for step := 1; step <= totalBudget && dugSteps < totalBudget; step++ {
		if ctx.Err() != nil {
			return "cancelled", fmt.Sprintf("向%s掘进中止（已推进 %d/%d 格，顺手采矿 %d 块）", dirLabel, dugSteps, totalBudget, oresMined), tb.diffInvSafe(beforeInv)
		}
		if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
			return "cancelled", why, tb.diffInvSafe(beforeInv)
		}
		if tb.InventoryUsedSlots() >= 34 {
			tb.ActionMu.Lock()
			dropped, _, didDrop := tb.AutoDropLowestClutter(12.0)
			tb.ActionMu.Unlock()
			if didDrop {
				tr.updateProgress(id, dugSteps, totalBudget, fmt.Sprintf("丢弃多余低权杂物 %s，继续掘进", dropped))
			} else {
				return "completed", fmt.Sprintf("背包将满（%d/36），已向%s掘进 %d/%d 格（采矿 %d 块），建议存箱", tb.InventoryUsedSlots(), dirLabel, dugSteps, totalBudget, oresMined), tb.diffInvSafe(beforeInv)
			}
		}

		// When targeting known coordinates, recompute the horizontal direction each step and stop when close.
		if tgt != nil {
			tx, tz := tgt[0]-curX, tgt[2]-curZ
			if absIntLocal(tx) <= 1 && absIntLocal(tz) <= 1 && absIntLocal(tgt[1]-curY) <= 2 {
				break
			}
			dx, dz = 0, 0
			if absIntLocal(tx) >= absIntLocal(tz) {
				if tx > 0 {
					dx = 1
				} else if tx < 0 {
					dx = -1
				} else if tz > 0 {
					dz = 1
				} else if tz < 0 {
					dz = -1
				}
			} else {
				if tz > 0 {
					dz = 1
				} else if tz < 0 {
					dz = -1
				} else if tx > 0 {
					dx = 1
				} else if tx < 0 {
					dx = -1
				}
			}
			if dx > 0 {
				dirLabel = "东"
			} else if dx < 0 {
				dirLabel = "西"
			} else if dz > 0 {
				dirLabel = "南"
			} else if dz < 0 {
				dirLabel = "北"
			}
			if dx == 0 && dz == 0 {
				break
			}
		}
		descending := hasTargetY && curY > targetY
		nx := curX + dx
		ny := curY
		if descending {
			ny = curY - 1
		}
		nz := curZ + dz

		// Lava guard before digging tunnel/staircase slice.
		if tb.hasAdjacentLava(nx, ny, nz) || tb.hasAdjacentLava(nx, ny+1, nz) || (descending && tb.hasAdjacentLava(nx, ny+2, nz)) {
			status := "completed"
			if dugSteps == 0 && oresMined == 0 {
				status = "failed"
			}
			return status, fmt.Sprintf("前方 [%d,%d,%d] 探测到岩浆，安全停掘（已推进 %d 格，采矿 %d 块）", nx, ny, nz, dugSteps, oresMined), tb.diffInvSafe(beforeInv)
		}

		var tunnelSlice [][3]int
		if descending && world.IsSolid(tb.World.GetBlockName(nx, ny+2, nz)) {
			tunnelSlice = append(tunnelSlice, [3]int{nx, ny + 2, nz})
		}
		if world.IsSolid(tb.World.GetBlockName(nx, ny+1, nz)) {
			tunnelSlice = append(tunnelSlice, [3]int{nx, ny + 1, nz})
		}
		if world.IsSolid(tb.World.GetBlockName(nx, ny, nz)) {
			tunnelSlice = append(tunnelSlice, [3]int{nx, ny, nz})
		}
		dugThisSlice := 0
		if len(tunnelSlice) > 0 {
			if descending {
				tr.updateProgress(id, dugSteps, totalBudget, fmt.Sprintf("向%s阶梯下潜至 Y=%d (当前 Y=%d)", dirLabel, targetY, ny))
			} else {
				tr.updateProgress(id, dugSteps, totalBudget, fmt.Sprintf("向%s掘进矿道 (%d/%d)", dirLabel, dugSteps+1, totalBudget))
			}
			digRes := tb.runPhysicalStep(ctx, "dig", map[string]any{"positions": positionsToAny(tunnelSlice)})
			dugThisSlice = countDugResult(digRes)
		}

		// Bridge floor gap so we don't drop into caves/ravines.
		if !world.IsSolid(tb.World.GetBlockName(nx, ny-1, nz)) {
			if mat := tb.pickBridgeBlock(); mat != "" {
				_ = tb.runPhysicalStep(ctx, "place", map[string]any{
					"item": mat, "x": float64(nx), "y": float64(ny - 1), "z": float64(nz),
				})
			}
		}

		goRes := tb.runPhysicalStep(ctx, "go", map[string]any{
			"x": float64(nx), "y": float64(ny), "z": float64(nz), "radius": 1.0,
		})
		movedOK, _ := goRes["ok"].(bool)
		if !movedOK && dugThisSlice == 0 {
			consecutiveFails++
			if consecutiveFails >= 2 {
				break
			}
			continue
		}
		consecutiveFails = 0
		curX, curY, curZ = nx, ny, nz
		dugSteps++

		// Automatically harvest exposed valuable ores in walls/ceiling/floor around current tile!
		var vein [][3]int
		for oy := -1; oy <= 2; oy++ {
			for oz := -1; oz <= 1; oz++ {
				for ox := -1; ox <= 1; ox++ {
					tx, ty, tz := nx+ox, ny+oy, nz+oz
					if isValuableTunnelOre(tb.World.GetBlockName(tx, ty, tz)) && !tb.hasAdjacentLava(tx, ty, tz) {
						vein = append(vein, [3]int{tx, ty, tz})
					}
				}
			}
		}
		if len(vein) > 0 {
			if len(vein) > 6 {
				vein = vein[:6]
			}
			tr.updateProgress(id, dugSteps, totalBudget, fmt.Sprintf("顺手开采矿脉 x%d (%d/%d)", len(vein), dugSteps, totalBudget))
			res := tb.runPhysicalStep(ctx, "dig", map[string]any{"positions": positionsToAny(vein)})
			oresMined += countDugResult(res)
		}

		// Place torch every 7 blocks when torches are available.
		if dugSteps%7 == 0 && tb.World.InvSummary()["torch"] > 0 && tb.World.GetBlockName(nx, ny, nz) == "air" {
			_ = tb.runPhysicalStep(ctx, "place", map[string]any{
				"item": "torch", "x": float64(nx), "y": float64(ny), "z": float64(nz),
			})
		}
		tr.updateProgress(id, dugSteps, totalBudget, fmt.Sprintf("向%s掘进矿道 (%d/%d)", dirLabel, dugSteps, totalBudget))
	}
	if dugSteps == 0 && oresMined == 0 {
		return "failed", fmt.Sprintf("向%s掘进矿道受阻（0 格进展，终点 [%d,%d,%d]）", dirLabel, curX, curY, curZ), tb.diffInvSafe(beforeInv)
	}
	if tgt != nil {
		reach := absIntLocal(tgt[0]-curX)+absIntLocal(tgt[1]-curY)+absIntLocal(tgt[2]-curZ) <= 4
		return "completed", fmt.Sprintf("向目标 [%d,%d,%d] 掘进 %d 格，终点 [%d,%d,%d]（距离目标 %d 格，%s，顺手采矿 %d 块）",
			tgt[0], tgt[1], tgt[2], dugSteps, curX, curY, curZ,
			absIntLocal(tgt[0]-curX)+absIntLocal(tgt[1]-curY)+absIntLocal(tgt[2]-curZ),
			map[bool]string{true: "已进入可达范围", false: "尚未接近"}[reach], oresMined), tb.diffInvSafe(beforeInv)
	}
	return "completed", fmt.Sprintf("向%s自动矿道掘进完成（%d 格，顺手采矿 %d 块，终点 [%d,%d,%d]）", dirLabel, dugSteps, oresMined, curX, curY, curZ), tb.diffInvSafe(beforeInv)
}

func cardinalFacingFromDelta(dx, dz int) (ascendFacing, descendFacing string) {
	switch {
	case dx > 0:
		return "east", "west"
	case dx < 0:
		return "west", "east"
	case dz > 0:
		return "south", "north"
	default:
		return "north", "south"
	}
}

func (tb *Toolbox) pickStairStepItem(preferred string) string {
	if tb.World == nil {
		return ""
	}
	inv := tb.World.InvSummary()
	pref := normalizeItemKeyword(preferred)
	if pref != "" && inv[pref] > 0 {
		return pref
	}
	isNether := tb.World.DimName() == "the_nether"
	// Prefer carried stair blocks (for smooth 0-jump ramps), otherwise fall back to solid bridge blocks.
	bestStair := ""
	bestCnt := 0
	for name, cnt := range inv {
		if cnt <= 0 || !proto.BlockHasTag(name, proto.BlockTagStairs) {
			continue
		}
		if isNether {
			if bp, ok := proto.BlockProps(name); !ok || bp.BlastResistance < 4.2 {
				continue
			}
		}
		if cnt > bestCnt || (cnt == bestCnt && (bestStair == "" || name < bestStair)) {
			bestStair = name
			bestCnt = cnt
		}
	}
	if bestStair != "" {
		return bestStair
	}
	return tb.pickBridgeBlock()
}

// runStairTask constructs a safe ascending ("up") or descending ("down") staircase in a cardinal
// direction completely locally in Go (0 LLM calls per step): clears 3-block headroom so the head
// never bumps, sneak-places under-support + step/stair blocks (even across open air/chasms), and
// advances step-by-step with cliff-edge sneak protection.
func (tb *Toolbox) runStairTask(ctx context.Context, tr *TaskRunner, id, dir, vertical string, steps int, preferredItem string) (string, string, map[string]int) {
	return tb.runStairTaskCore(ctx, tr, id, dir, vertical, steps, preferredItem, true)
}

func (tb *Toolbox) runStairTaskCore(ctx context.Context, tr *TaskRunner, id, dir, vertical string, steps int, preferredItem string, lockActionMu bool) (string, string, map[string]int) {
	if tb.World == nil {
		return "failed", "world_not_ready", nil
	}
	execStep := func(toolName string, stepArgs map[string]any) map[string]any {
		if lockActionMu {
			return tb.runPhysicalStep(ctx, toolName, stepArgs)
		}
		switch toolName {
		case "dig":
			return tb.Dig(ctx, stepArgs)
		case "place":
			return tb.Place(ctx, stepArgs)
		case "go":
			return tb.Go(ctx, stepArgs)
		default:
			return map[string]any{"ok": false}
		}
	}
	if steps < 1 {
		steps = 1
	}
	if steps > 32 {
		steps = 32
	}
	goingDown := strings.EqualFold(strings.TrimSpace(vertical), "down") || strings.Contains(vertical, "下")
	vertLabel := "向上搭梯"
	if goingDown {
		vertLabel = "向下修梯"
	}

	tb.World.Mu.RLock()
	startDeath := tb.World.DeathSeq
	yaw := tb.World.Yaw
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	tb.World.Mu.RUnlock()
	beforeInv := tb.World.InvSummary()

	dx, dz, dirLabel := parseCardinalDir(dir, yaw)
	ascFace, descFace := cardinalFacingFromDelta(dx, dz)
	curX := int(math.Floor(px))
	curY := int(math.Floor(py))
	curZ := int(math.Floor(pz))

	if tb.Ctrl != nil {
		tb.Ctrl.SetSneak(true)
		defer tb.Ctrl.SetSneak(false)
	}

	built := 0
	for s := 1; s <= steps; s++ {
		if ctx.Err() != nil {
			return "cancelled", fmt.Sprintf("向%s%s中止（已完成 %d/%d 级）", dirLabel, vertLabel, built, steps), tb.diffInvSafe(beforeInv)
		}
		if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
			return "cancelled", why, tb.diffInvSafe(beforeInv)
		}

		nx := curX + dx
		nz := curZ + dz
		ny := curY + 1
		if goingDown {
			ny = curY - 1
		}
		if ny < -58 || ny > 316 {
			break
		}

		// Abort cleanly before breaching any lava pocket.
		lavaNear := false
		yLo, yHi := ny-1, ny+2
		for cy := yLo; cy <= yHi; cy++ {
			if tb.World.GetBlockName(nx, cy, nz) == "lava" || tb.hasAdjacentLava(nx, cy, nz) {
				lavaNear = true
				break
			}
		}
		if lavaNear {
			if built == 0 {
				return "failed", fmt.Sprintf("前方 [%d,%d,%d] 紧邻岩浆，已取消%s", nx, ny, nz, vertLabel), tb.diffInvSafe(beforeInv)
			}
			return "completed", fmt.Sprintf("前方遇到岩浆，安全停在第 %d/%d 级 [%d,%d,%d]", built, steps, curX, curY, curZ), tb.diffInvSafe(beforeInv)
		}

		// Clear required 3-block headroom column so jumping/stepping never hits an overhead ceiling.
		var toClear [][3]int
		if !goingDown {
			if world.IsSolid(tb.World.GetBlockName(curX, curY+2, curZ)) {
				toClear = append(toClear, [3]int{curX, curY + 2, curZ})
			}
			if world.IsSolid(tb.World.GetBlockName(nx, curY+1, nz)) {
				toClear = append(toClear, [3]int{nx, curY + 1, nz})
			}
			if world.IsSolid(tb.World.GetBlockName(nx, curY+2, nz)) {
				toClear = append(toClear, [3]int{nx, curY + 2, nz})
			}
		} else {
			for _, cy := range []int{curY + 1, curY, curY - 1} {
				if world.IsSolid(tb.World.GetBlockName(nx, cy, nz)) {
					toClear = append(toClear, [3]int{nx, cy, nz})
				}
			}
		}
		if len(toClear) > 0 {
			if tr != nil {
				tr.updateProgress(id, built, steps, fmt.Sprintf("向%s%s清障 (%d/%d)", dirLabel, vertLabel, s, steps))
			}
			_ = execStep("dig", map[string]any{"positions": positionsToAny(toClear)})
			for _, p := range toClear {
				if world.IsSolid(tb.World.GetBlockName(p[0], p[1], p[2])) {
					if built == 0 {
						return "failed", fmt.Sprintf("无法清理挡路方块 [%d,%d,%d] (%s)", p[0], p[1], p[2], tb.World.GetBlockName(p[0], p[1], p[2])), tb.diffInvSafe(beforeInv)
					}
					return "completed", fmt.Sprintf("在 [%d,%d,%d] 遇到受保护/不可挖结构，已完成 %d/%d 级", p[0], p[1], p[2], built, steps), tb.diffInvSafe(beforeInv)
				}
			}
		}

		// Place solid under-support and step/stair block so open-air / chasm staircases never float unsupported.
		stepY := ny - 1
		if !goingDown {
			// Ascending onto ny = curY+1: step block is at curY, under-support is at curY-1 (adjacent to cur floor!).
			if !world.IsSolid(tb.World.GetBlockName(nx, curY-1, nz)) {
				supMat := tb.pickBridgeBlock()
				if supMat == "" {
					supMat = tb.pickStairStepItem(preferredItem)
				}
				if supMat == "" {
					if built > 0 {
						return "completed", fmt.Sprintf("垫材耗尽，已完成 %d/%d 级阶梯", built, steps), tb.diffInvSafe(beforeInv)
					}
					return "failed", "缺少可用阶梯/垫脚方块材料", tb.diffInvSafe(beforeInv)
				}
				_ = execStep("place", map[string]any{
					"item": supMat, "x": float64(nx), "y": float64(curY - 1), "z": float64(nz), "_fast": true, "_op_ctx": "build:stairs",
				})
			}
		}
		lastPlaceReason := ""
		if !world.IsSolid(tb.World.GetBlockName(nx, stepY, nz)) {
			stepMat := tb.pickStairStepItem(preferredItem)
			if stepMat == "" {
				if built > 0 {
					return "completed", fmt.Sprintf("阶梯材料用尽，已完成 %d/%d 级", built, steps), tb.diffInvSafe(beforeInv)
				}
				return "failed", "背包没有可用于搭建阶梯的实心方块或楼梯", tb.diffInvSafe(beforeInv)
			}
			placeArgs := map[string]any{
				"item": stepMat, "x": float64(nx), "y": float64(stepY), "z": float64(nz), "_fast": true, "_op_ctx": "build:stairs",
			}
			if proto.BlockHasTag(stepMat, proto.BlockTagStairs) {
				if goingDown {
					placeArgs["facing"] = descFace
				} else {
					placeArgs["facing"] = ascFace
				}
				placeArgs["half"] = "bottom"
			}
			pRes := execStep("place", placeArgs)
			lastPlaceReason, _ = pRes["reason"].(string)
			if tb.Ctrl != nil {
				tb.Ctrl.SetSneak(true)
			}
			if !world.IsSolid(tb.World.GetBlockName(nx, stepY, nz)) {
				why := ""
				if lastPlaceReason != "" {
					why = "(" + lastPlaceReason + ")"
				}
				if built == 0 {
					return "failed", fmt.Sprintf("在 [%d,%d,%d] 放置阶梯失败%s", nx, stepY, nz, why), tb.diffInvSafe(beforeInv)
				}
				return "completed", fmt.Sprintf("在 [%d,%d,%d] 无法继续放置%s，已完成 %d/%d 级", nx, stepY, nz, why, built, steps), tb.diffInvSafe(beforeInv)
			}
		}

		goRes := execStep("go", map[string]any{
			"x": float64(nx), "y": float64(ny), "z": float64(nz), "radius": 0.85, "sneak": true,
		})
		if okv, _ := goRes["ok"].(bool); !okv {
			if built == 0 {
				return "failed", fmt.Sprintf("向%s%s在首级 [%d,%d,%d] 推进受阻", dirLabel, vertLabel, nx, ny, nz), tb.diffInvSafe(beforeInv)
			}
			return "completed", fmt.Sprintf("向%s%s推进至第 %d/%d 级停步（终点 [%d,%d,%d]）", dirLabel, vertLabel, built, steps, curX, curY, curZ), tb.diffInvSafe(beforeInv)
		}
		curX, curY, curZ = nx, ny, nz
		built++
		if goingDown && built%6 == 0 && tb.World.InvSummary()["torch"] > 0 && tb.World.GetBlockName(curX, curY, curZ) == "air" {
			_ = execStep("place", map[string]any{
				"item": "torch", "x": float64(curX), "y": float64(curY), "z": float64(curZ), "_fast": true,
			})
		}
		if tr != nil {
			tr.updateProgress(id, built, steps, fmt.Sprintf("向%s%s (%d/%d)", dirLabel, vertLabel, built, steps))
		}
	}
	return "completed", fmt.Sprintf("向%s%s完成（共 %d 级，终点 [%d,%d,%d]）", dirLabel, vertLabel, built, curX, curY, curZ), tb.diffInvSafe(beforeInv)
}
