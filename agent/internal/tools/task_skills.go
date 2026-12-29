package tools

import (
	"context"
	"fmt"
	"math"
	"strings"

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
	prefs := []string{
		"cobblestone", "cobbled_deepslate", "netherrack", "blackstone", "basalt",
		"dirt", "stone", "andesite", "diorite", "granite", "tuff",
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
		"ancient_debris":
		return true
	}
	return false
}

// runBridgeTask builds a continuous 1-wide horizontal bridge/road in a cardinal direction
// completely locally in Go (0 LLM calls per block), clearing headroom obstacles and bridging gaps.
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

	built := 0
	for step := 1; step <= length; step++ {
		if ctx.Err() != nil {
			return "cancelled", fmt.Sprintf("向%s搭桥中止（已完成 %d/%d 格）", dirLabel, built, length), tb.diffInvSafe(beforeInv)
		}
		if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
			return "cancelled", why, tb.diffInvSafe(beforeInv)
		}

		nx := baseX + dx*step
		nz := baseZ + dz*step

		// Safety guard: never bridge straight into lava at body/head height.
		if tb.World.GetBlockName(nx, baseY, nz) == "lava" || tb.World.GetBlockName(nx, baseY+1, nz) == "lava" {
			return "completed", fmt.Sprintf("前方 [%d,%d,%d] 遇到岩浆，安全停在已铺 %d/%d 格处", nx, baseY, nz, built, length), tb.diffInvSafe(beforeInv)
		}

		// Clear solid headroom/feet obstacles ahead (e.g. basalt/netherrack walls).
		var toClear [][3]int
		if world.IsSolid(tb.World.GetBlockName(nx, baseY, nz)) {
			toClear = append(toClear, [3]int{nx, baseY, nz})
		}
		if world.IsSolid(tb.World.GetBlockName(nx, baseY+1, nz)) {
			toClear = append(toClear, [3]int{nx, baseY + 1, nz})
		}
		if len(toClear) > 0 {
			tr.updateProgress(id, built, length, fmt.Sprintf("向%s清障并铺桥 (%d/%d)", dirLabel, step, length))
			_ = tb.runPhysicalStep(ctx, "dig", map[string]any{"positions": positionsToAny(toClear)})
		}

		// Place floor block if missing or liquid.
		floorBlk := tb.World.GetBlockName(nx, baseY-1, nz)
		if !world.IsSolid(floorBlk) {
			mat := tb.pickBridgeBlock()
			if mat == "" {
				return "completed", fmt.Sprintf("桥材已用完，共向%s铺设 %d/%d 格", dirLabel, built, length), tb.diffInvSafe(beforeInv)
			}
			tr.updateProgress(id, built, length, fmt.Sprintf("向%s连续铺桥 (%d/%d)", dirLabel, step, length))
			res := tb.runPhysicalStep(ctx, "place", map[string]any{
				"item": mat, "x": float64(nx), "y": float64(baseY - 1), "z": float64(nz),
			})
			if okv, _ := res["ok"].(bool); !okv && !world.IsSolid(tb.World.GetBlockName(nx, baseY-1, nz)) {
				return "failed", fmt.Sprintf("在 [%d,%d,%d] 无法放置桥面（已铺 %d/%d 格）", nx, baseY-1, nz, built, length), tb.diffInvSafe(beforeInv)
			}
		}

		// Step forward smoothly onto the new bridge tile.
		res := tb.runPhysicalStep(ctx, "go", map[string]any{
			"x": float64(nx), "y": float64(baseY), "z": float64(nz), "radius": 0.9,
		})
		if okv, _ := res["ok"].(bool); !okv {
			return "completed", fmt.Sprintf("向%s推进至第 %d/%d 格受阻停步", dirLabel, built, length), tb.diffInvSafe(beforeInv)
		}
		built++
		tr.updateProgress(id, built, length, fmt.Sprintf("向%s连续铺桥 (%d/%d)", dirLabel, built, length))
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
		return "failed", "背包里没有镐子，无法执行自动下矿", nil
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
			return "completed", fmt.Sprintf("背包将满（%d/36），已向%s掘进 %d/%d 格（采矿 %d 块），建议存箱", tb.InventoryUsedSlots(), dirLabel, dugSteps, length, oresMined), tb.diffInvSafe(beforeInv)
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
