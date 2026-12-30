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
	// In the Nether, Ghast fireballs (power 1) destroy blocks with BlastResistance < 4.0 (e.g. netherrack=0.4).
	// Strictly prefer blast-resistant blocks (BlastResistance >= 4.2: cobblestone/cobbled_deepslate/blackstone/basalt/stone)
	// from MC 26.4.1 BlockRuntimeProps before ever falling back to fragile terrain blocks!
	blastSafePrefs := []string{
		"cobblestone", "cobbled_deepslate", "blackstone", "basalt",
		"stone", "deepslate", "andesite", "diorite", "granite", "tuff", "stone_bricks",
		"nether_bricks", "polished_blackstone", "smooth_basalt",
	}
	if isNether {
		for _, p := range blastSafePrefs {
			if inv[p] > 0 {
				if bp, ok := proto.BlockProps(p); ok && bp.BlastResistance >= 4.2 {
					return p
				}
			}
		}
		// Any other carried full-cube blast-resistant stone/brick block (excluding valuable ores/containers).
		for name, cnt := range inv {
			if cnt <= 0 || !isBulkTerrainBlock(name) {
				continue
			}
			if bp, ok := proto.BlockProps(name); ok && bp.FullCube && bp.BlastResistance >= 4.2 {
				return name
			}
		}
	}
	prefs := []string{
		"cobblestone", "cobbled_deepslate", "blackstone", "basalt",
		"stone", "andesite", "diorite", "granite", "tuff", "dirt", "netherrack",
		"oak_planks", "spruce_planks", "birch_planks", "cherry_planks", "stone_bricks",
	}
	for _, p := range prefs {
		if inv[p] > 0 {
			return p
		}
	}
	return ""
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
				_, missed := tb.PlaceBurst(ctx, mat, burstTargets)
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
						"_fast": true, "_no_move": true,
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

		// Stride smoothly in ONE continuous move across all placed blocks in this burst!
		targetX := baseX + dx*placedUpTo
		targetZ := baseZ + dz*placedUpTo
		res := tb.runPhysicalStep(ctx, "go", map[string]any{
			"x": float64(targetX), "y": float64(baseY), "z": float64(targetZ), "radius": 0.9,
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

// runMineTask digs a safe 1x2 horizontal branch-mining tunnel locally in Go (0 LLM calls),
// automatically checking for adjacent lava, expanding exposed ore veins, bridging floor pits,
// and placing torches every 7 blocks.
func (tb *Toolbox) runMineTask(ctx context.Context, tr *TaskRunner, id, dir string, length int) (string, string, map[string]int) {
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
	baseX := int(math.Floor(px))
	baseY := int(math.Floor(py))
	baseZ := int(math.Floor(pz))

	dugSteps := 0
	oresMined := 0
	for step := 1; step <= length; step++ {
		if ctx.Err() != nil {
			return "cancelled", fmt.Sprintf("向%s掘进中止（已推进 %d/%d 格，顺手采矿 %d 块）", dirLabel, dugSteps, length, oresMined), tb.diffInvSafe(beforeInv)
		}
		if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
			return "cancelled", why, tb.diffInvSafe(beforeInv)
		}
		if tb.InventoryUsedSlots() >= 34 {
			tb.ActionMu.Lock()
			dropped, _, didDrop := tb.AutoDropLowestClutter(12.0)
			tb.ActionMu.Unlock()
			if didDrop {
				tr.updateProgress(id, dugSteps, length, fmt.Sprintf("丢弃多余低权杂物 %s，继续掘进", dropped))
			} else {
				return "completed", fmt.Sprintf("背包将满（%d/36），已向%s掘进 %d/%d 格（采矿 %d 块），建议存箱", tb.InventoryUsedSlots(), dirLabel, dugSteps, length, oresMined), tb.diffInvSafe(beforeInv)
			}
		}

		nx := baseX + dx*step
		nz := baseZ + dz*step

		// Lava guard before digging tunnel slice.
		if tb.hasAdjacentLava(nx, baseY, nz) || tb.hasAdjacentLava(nx, baseY+1, nz) {
			return "completed", fmt.Sprintf("前方 [%d,%d,%d] 探测到岩浆，安全停掘（已推进 %d/%d 格，采矿 %d 块）", nx, baseY, nz, dugSteps, length, oresMined), tb.diffInvSafe(beforeInv)
		}

		var tunnelSlice [][3]int
		if world.IsSolid(tb.World.GetBlockName(nx, baseY+1, nz)) {
			tunnelSlice = append(tunnelSlice, [3]int{nx, baseY + 1, nz})
		}
		if world.IsSolid(tb.World.GetBlockName(nx, baseY, nz)) {
			tunnelSlice = append(tunnelSlice, [3]int{nx, baseY, nz})
		}
		if len(tunnelSlice) > 0 {
			tr.updateProgress(id, dugSteps, length, fmt.Sprintf("向%s掘进矿道 (%d/%d)", dirLabel, step, length))
			_ = tb.runPhysicalStep(ctx, "dig", map[string]any{"positions": positionsToAny(tunnelSlice)})
		}

		// Bridge floor gap so we don't drop into caves/ravines.
		if !world.IsSolid(tb.World.GetBlockName(nx, baseY-1, nz)) {
			if mat := tb.pickBridgeBlock(); mat != "" {
				_ = tb.runPhysicalStep(ctx, "place", map[string]any{
					"item": mat, "x": float64(nx), "y": float64(baseY - 1), "z": float64(nz),
				})
			}
		}

		_ = tb.runPhysicalStep(ctx, "go", map[string]any{
			"x": float64(nx), "y": float64(baseY), "z": float64(nz), "radius": 1.0,
		})
		dugSteps++

		// Automatically harvest exposed valuable ores in walls/ceiling/floor around current tile!
		var vein [][3]int
		for oy := -1; oy <= 2; oy++ {
			for oz := -1; oz <= 1; oz++ {
				for ox := -1; ox <= 1; ox++ {
					tx, ty, tz := nx+ox, baseY+oy, nz+oz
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
			tr.updateProgress(id, dugSteps, length, fmt.Sprintf("顺手开采矿脉 x%d (%d/%d)", len(vein), dugSteps, length))
			res := tb.runPhysicalStep(ctx, "dig", map[string]any{"positions": positionsToAny(vein)})
			oresMined += countDugResult(res)
		}

		// Place torch every 7 blocks when torches are available.
		if dugSteps%7 == 0 && tb.World.InvSummary()["torch"] > 0 && tb.World.GetBlockName(nx, baseY, nz) == "air" {
			_ = tb.runPhysicalStep(ctx, "place", map[string]any{
				"item": "torch", "x": float64(nx), "y": float64(baseY), "z": float64(nz),
			})
		}
		tr.updateProgress(id, dugSteps, length, fmt.Sprintf("向%s掘进矿道 (%d/%d)", dirLabel, dugSteps, length))
	}
	return "completed", fmt.Sprintf("向%s自动矿道掘进完成（%d 格，顺手采矿 %d 块）", dirLabel, dugSteps, oresMined), tb.diffInvSafe(beforeInv)
}
