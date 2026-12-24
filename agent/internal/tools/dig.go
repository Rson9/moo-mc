package tools

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// MC 26.4.1 ServerboundPlayerActionPacket$Action enum ordinals
// (26.4 inserted CHANGE_DESTROY_DIRECTION at 1, shifting ABORT..STAB by +1).
const (
	actionStartDestroyBlock = 0
	actionAbortDestroyBlock = 2
	actionStopDestroyBlock  = 3
	actionDropAllItems      = 4
	actionDropItem          = 5
	actionReleaseUseItem    = 6
)

func (tb *Toolbox) equipBestToolFor(blockName string) {
	var match func(string) bool
	switch {
	case strings.Contains(blockName, "log") || strings.Contains(blockName, "plank") || strings.Contains(blockName, "wood") ||
		strings.Contains(blockName, "fence") || strings.Contains(blockName, "door") || strings.Contains(blockName, "chest") ||
		blockName == "barrel" || blockName == "crafting_table" || blockName == "bookshelf" || blockName == "melon" || blockName == "pumpkin":
		match = func(n string) bool { return strings.Contains(n, "axe") && !strings.Contains(n, "pickaxe") }
	case strings.Contains(blockName, "ore") || strings.Contains(blockName, "stone") || strings.Contains(blockName, "cobble") ||
		strings.Contains(blockName, "deepslate") || strings.Contains(blockName, "brick") || strings.Contains(blockName, "obsidian") ||
		strings.Contains(blockName, "netherrack") || strings.Contains(blockName, "basalt") || strings.Contains(blockName, "terracotta") ||
		strings.Contains(blockName, "concrete") || strings.Contains(blockName, "furnace") || strings.Contains(blockName, "ice") ||
		strings.Contains(blockName, "iron_block") || strings.Contains(blockName, "copper"):
		match = func(n string) bool { return strings.Contains(n, "pickaxe") }
	case strings.Contains(blockName, "dirt") || strings.Contains(blockName, "sand") || strings.Contains(blockName, "gravel") ||
		strings.Contains(blockName, "grass") || strings.Contains(blockName, "clay") || strings.Contains(blockName, "snow") ||
		blockName == "farmland" || blockName == "mud" || blockName == "mycelium":
		match = func(n string) bool { return strings.Contains(n, "shovel") }
	case strings.Contains(blockName, "wool") || blockName == "cobweb" || blockName == "vine":
		match = func(n string) bool { return n == "shears" }
	case strings.Contains(blockName, "leaves") || strings.Contains(blockName, "hay") || strings.Contains(blockName, "sculk"):
		match = func(n string) bool { return strings.Contains(n, "hoe") }
	default:
		return
	}
	tiers := []string{"netherite_", "diamond_", "iron_", "stone_", "golden_", "wooden_", ""}
	// Fast check hotbar first without RCON
	for _, tier := range tiers {
		slot := tb.World.FindHotbarSlot(func(n string) bool {
			return (tier == "" || strings.HasPrefix(n, tier)) && match(n)
		})
		if slot >= 0 {
			tb.selectHotbar(slot)
			return
		}
	}
	// Sync inventory ONCE if not in hotbar, then move best match from main inventory.
	tb.syncInventoryNow()
	for _, tier := range tiers {
		pred := func(n string) bool {
			return (tier == "" || strings.HasPrefix(n, tier)) && match(n)
		}
		if invIdx := tb.findAnyPlayerSlot(pred); invIdx >= 0 {
			if slot := tb.ensureInHotbar(pred); slot >= 0 {
				tb.selectHotbar(slot)
			}
			return
		}
	}
}

func (tb *Toolbox) digBlockAt(ctx context.Context, bx, by, bz int) (string, string) {
	blk := tb.World.GetBlockName(bx, by, bz)
	if world.IsAir(blk) || world.IsLiquid(blk) {
		return "", "air"
	}
	px, py, pz := tb.World.Pos()
	if dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz) > 4.6 {
		return "", "out_of_reach"
	}
	tb.equipBestToolFor(blk)
	tb.World.Mu.RLock()
	isCreative := tb.World.GameMode == "creative"
	tb.World.Mu.RUnlock()
	dur := 0
	if !isCreative {
		dur = world.DigDurationMs(blk, tb.World.HeldItem().Name)
		if dur < 0 {
			return "", "unbreakable"
		}
	}
	tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
	packedPos := pk.Long(world.EncodeBlockPos(bx, by, bz))
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionStartDestroyBlock), packedPos, pk.Byte(1), pk.VarInt(tb.Ctrl.NextSeq())))
	select {
	case <-ctx.Done():
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionAbortDestroyBlock), packedPos, pk.Byte(1), pk.VarInt(tb.Ctrl.NextSeq())))
		return "", "cancelled"
	case <-time.After(time.Duration(dur+150) * time.Millisecond):
	}
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionStopDestroyBlock), packedPos, pk.Byte(1), pk.VarInt(tb.Ctrl.NextSeq())))
	for i := 0; i < 6; i++ {
		time.Sleep(50 * time.Millisecond)
		if tb.World.GetBlockName(bx, by, bz) != blk {
			return blk, ""
		}
	}
	return "", "not_broken"
}

func (tb *Toolbox) Dig(ctx context.Context, args map[string]any) map[string]any {
	if tb.isAdventure() {
		return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前处于冒险模式，无法破坏方块。"}
	}

	if hasXYZ(args) {
		bx, by, bz := int(math.Floor(numArg(args, "x", 0))), int(math.Floor(numArg(args, "y", 0))), int(math.Floor(numArg(args, "z", 0)))
		px, py, pz := tb.World.Pos()
		if dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz) > 4.4 {
			tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 3.0, 9*time.Second)
		}
		if tb.isAdventure() {
			return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前处于冒险模式，无法破坏方块。"}
		}
		beforeInv := tb.World.InvSummary()
		dugName, reason := tb.digBlockAt(ctx, bx, by, bz)
		if reason != "" {
			px, py, pz = tb.World.Pos()
			d := math.Round(dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz)*10) / 10
			hint := "未能破坏该方块。"
			if reason == "out_of_reach" {
				hint = fmt.Sprintf("目标距离 %.1f 格（上限 4.5 格），请先走近或先挖脚下/表层方块。", d)
			} else if reason == "not_broken" {
				hint = "服务端未确认方块被破坏（可能被挡住、距离过远或工具不对），请不要假设已挖通。"
			}
			return map[string]any{
				"ok":      false,
				"reason":  reason,
				"pos":     [3]int{bx, by, bz},
				"selfPos": [3]int{int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))},
				"dist":    d,
				"hint":    hint,
			}
		}
		// Give nearby drop 150ms to be picked up, then sync inventory diff so the agent knows what entered its bag.
		time.Sleep(150 * time.Millisecond)
		tb.syncInventoryNow()
		afterInv := tb.World.InvSummary()
		gained := map[string]int{}
		for k, v := range afterInv {
			if diff := v - beforeInv[k]; diff > 0 {
				gained[k] = diff
			}
		}
		out := map[string]any{"ok": true, "dug": dugName, "pos": [3]int{bx, by, bz}}
		if len(gained) > 0 {
			out["gained"] = gained
		} else {
			used := 0
			tb.World.Mu.RLock()
			for i := 9; i <= 44; i++ {
				if tb.World.Inv[i].Count > 0 && tb.World.Inv[i].Name != "" {
					used++
				}
			}
			tb.World.Mu.RUnlock()
			if used >= 36 {
				out["invFull"] = true
				out["lootHint"] = fmt.Sprintf("背包已满(36/36)，掉落物留在 (%d,%d,%d) 地上未捡起。", bx, by, bz)
			}
		}
		return out
	}

	kw := strings.ToLower(strArg(args, "block"))
	if kw == "" {
		return map[string]any{"ok": false, "reason": "missing_target", "hint": "请提供坐标或 block 关键词"}
	}
	maxCount := int(numArg(args, "count", 3))
	if maxCount < 1 {
		maxCount = 1
	} else if maxCount > 6 {
		maxCount = 6
	}

	cands := tb.findBlocksByKeyword(kw, 16, 24)
	if len(cands) == 0 {
		return map[string]any{"ok": false, "reason": "none_dug", "hint": fmt.Sprintf("附近没找到可采集的 %s。", kw)}
	}

	dug := 0
	summary := map[string]int{}
	for _, pos := range cands {
		if dug >= maxCount {
			break
		}
		blk := tb.World.GetBlockName(pos[0], pos[1], pos[2])
		if world.IsAir(blk) || world.IsLiquid(blk) {
			continue
		}
		if blk == "sugar_cane" && tb.World.GetBlockName(pos[0], pos[1]-1, pos[2]) != "sugar_cane" {
			continue
		}
		px, py, pz := tb.World.Pos()
		if dist3(float64(pos[0])+0.5, float64(pos[1])+0.5, float64(pos[2])+0.5, px, py+1.62, pz) > 4.4 {
			res := tb.Ctrl.Goto(ctx, float64(pos[0])+0.5, float64(pos[1]), float64(pos[2])+0.5, 2.8, 7*time.Second)
			if !res.OK {
				continue
			}
		}
		if tb.isAdventure() {
			break
		}
		dugName, reason := tb.digBlockAt(ctx, pos[0], pos[1], pos[2])
		if reason == "cancelled" {
			break
		}
		if reason == "" {
			dug++
			summary[dugName]++
		}
	}
	if dug == 0 {
		return map[string]any{"ok": false, "reason": "none_dug", "hint": fmt.Sprintf("附近没找到可采集的 %s。", kw)}
	}
	return map[string]any{"ok": true, "dug": dug, "items": summary}
}
