package tools

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/spatial"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func (tb *Toolbox) nearbyDrops(radius float64) []map[string]any {
	px, py, pz := tb.World.Pos()
	type dropInfo struct {
		name string
		dist float64
		pos  [3]int
	}
	var found []dropInfo
	tb.World.Mu.RLock()
	for _, e := range tb.World.Entities {
		if e == nil || e.TypeName != "item" {
			continue
		}
		d := dist3(e.X, e.Y, e.Z, px, py, pz)
		if d <= radius {
			nm := e.ItemName
			if nm == "" {
				nm = "item"
			}
			found = append(found, dropInfo{
				name: nm,
				dist: math.Round(d*10) / 10,
				pos:  [3]int{int(math.Floor(e.X)), int(math.Floor(e.Y)), int(math.Floor(e.Z))},
			})
		}
	}
	tb.World.Mu.RUnlock()
	sort.Slice(found, func(i, j int) bool { return found[i].dist < found[j].dist })
	if len(found) > 6 {
		found = found[:6]
	}
	out := make([]map[string]any, 0, len(found))
	for _, d := range found {
		out = append(out, map[string]any{"item": d.name, "pos": d.pos, "dist": d.dist})
	}
	return out
}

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
	spec, ok := world.BlockDigSpecs[blockName]
	if !ok || spec.Tool == world.ToolNone {
		return
	}
	var match func(string) bool
	switch spec.Tool {
	case world.ToolAxe:
		match = func(n string) bool { return strings.HasSuffix(n, "_axe") }
	case world.ToolPickaxe:
		match = func(n string) bool { return strings.HasSuffix(n, "_pickaxe") }
	case world.ToolShovel:
		match = func(n string) bool { return strings.HasSuffix(n, "_shovel") }
	case world.ToolHoe:
		match = func(n string) bool { return strings.HasSuffix(n, "_hoe") }
	case world.ToolShears:
		match = func(n string) bool { return n == "shears" }
	default:
		return
	}
	tiers := []string{"netherite_", "diamond_", "iron_", "copper_", "stone_", "golden_", "wooden_", ""}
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

// hasBlockLOS checks whether the player's eyes have unobstructed line of sight to either
// the target block's center or any exposed face facing the player.
func (tb *Toolbox) hasBlockLOS(eyeX, eyeY, eyeZ float64, bx, by, bz int) (bool, *spatial.NotableBlock) {
	eng := tb.spatialEngine()
	res := eng.RaycastLOS(eyeX, eyeY, eyeZ, bx, by, bz)
	if res.Clear {
		return true, nil
	}
	// Also test exposed face centers facing the eye so ledge/corner blocks remain diggable like vanilla MC.
	cx, cy, cz := float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5
	var faces [][3]float64
	if eyeX < cx-0.5 {
		faces = append(faces, [3]float64{float64(bx) + 0.05, cy, cz})
	} else if eyeX > cx+0.5 {
		faces = append(faces, [3]float64{float64(bx) + 0.95, cy, cz})
	}
	if eyeY < cy-0.5 {
		faces = append(faces, [3]float64{cx, float64(by) + 0.05, cz})
	} else if eyeY > cy+0.5 {
		faces = append(faces, [3]float64{cx, float64(by) + 0.95, cz})
	}
	if eyeZ < cz-0.5 {
		faces = append(faces, [3]float64{cx, cy, float64(bz) + 0.05})
	} else if eyeZ > cz+0.5 {
		faces = append(faces, [3]float64{cx, cy, float64(bz) + 0.95})
	}
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	for _, pt := range faces {
		if rayClearToPointLocked(tb.World, eyeX, eyeY, eyeZ, pt[0], pt[1], pt[2], bx, by, bz) {
			return true, nil
		}
	}
	return false, res.Blocker
}

func rayClearToPointLocked(w *world.World, x0, y0, z0, x1, y1, z1 float64, tx, ty, tz int) bool {
	dx, dy, dz := x1-x0, y1-y0, z1-z0
	dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
	steps := int(math.Ceil(dist / 0.15))
	if steps < 1 {
		return true
	}
	sx, sy, sz := int(math.Floor(x0)), int(math.Floor(y0)), int(math.Floor(z0))
	last := [3]int{sx, sy, sz}
	for i := 1; i < steps; i++ {
		t := float64(i) / float64(steps)
		vx := int(math.Floor(x0 + dx*t))
		vy := int(math.Floor(y0 + dy*t))
		vz := int(math.Floor(z0 + dz*t))
		cur := [3]int{vx, vy, vz}
		if cur == last {
			continue
		}
		last = cur
		if vx == tx && vy == ty && vz == tz {
			return true
		}
		if spatial.IsBlockingLOSState(w.GetBlockStateLocked(vx, vy, vz)) {
			return false
		}
	}
	return true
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
	if clear, blocker := tb.hasBlockLOS(px, py+1.62, pz, bx, by, bz); !clear {
		if blocker != nil {
			return "", fmt.Sprintf("blocked_by_los:%s@[%d,%d,%d]", blocker.Block, blocker.Pos[0], blocker.Pos[1], blocker.Pos[2])
		}
		return "", "blocked_by_los"
	}
	tb.equipBestToolFor(blk)
	tb.World.Mu.RLock()
	isCreative := tb.World.GameMode == "creative"
	onGround := tb.World.OnGround
	hasteLvl := int(tb.World.Effects[world.EffectHaste])
	if conduit := int(tb.World.Effects[world.EffectConduitPower]); conduit > hasteLvl {
		hasteLvl = conduit
	}
	fatigueLvl := int(tb.World.Effects[world.EffectMiningFatigue])
	tb.World.Mu.RUnlock()

	headSt := tb.World.GetBlockState(int(math.Floor(px)), int(math.Floor(py+1.62)), int(math.Floor(pz)))
	headBlk := proto.BlockNameByState(headSt)
	inWater := headBlk == "water" || headBlk == "bubble_column" || proto.IsStateWaterlogged(headSt)

	dur := 0
	if !isCreative {
		dur = world.DigTimeMs(blk, tb.World.HeldItem().Name, 0, hasteLvl, fatigueLvl, onGround, inWater)
		if dur < 0 {
			return "", "unbreakable"
		}
	}
	tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
	packedPos := pk.Long(world.EncodeBlockPos(bx, by, bz))
	tb.World.SetDigging(bx, by, bz, dur)
	defer tb.World.ClearDigging()
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionStartDestroyBlock), packedPos, pk.Byte(1), pk.VarInt(tb.Ctrl.NextSeq())))
	// Swing arm immediately (MC 26.4.1 ServerboundPunchPacket = 0-byte unit packet) and every 250ms while digging like mineflayer.
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPunch))
	tb.World.RecordSwing()
	if dur > 0 {
		totalWait := time.Duration(dur+120) * time.Millisecond
		deadline := time.Now().Add(totalWait)
		swingTicker := time.NewTicker(250 * time.Millisecond)
		defer swingTicker.Stop()
	digWait:
		for {
			rem := time.Until(deadline)
			if rem <= 0 {
				break
			}
			select {
			case <-ctx.Done():
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionAbortDestroyBlock), packedPos, pk.Byte(1), pk.VarInt(tb.Ctrl.NextSeq())))
				return "", "cancelled"
			case <-swingTicker.C:
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPunch))
				tb.World.RecordSwing()
				// Stop early if server already confirmed block broken
				if tb.World.GetBlockName(bx, by, bz) != blk {
					break digWait
				}
			case <-time.After(rem):
				break digWait
			}
		}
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

func (tb *Toolbox) chatSeq() uint64 {
	if tb.World == nil {
		return 0
	}
	tb.World.Mu.RLock()
	seq := tb.World.ChatSeq
	tb.World.Mu.RUnlock()
	return seq
}

func (tb *Toolbox) Dig(ctx context.Context, args map[string]any) map[string]any {
	if tb.isAdventure() {
		return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前处于冒险模式，无法破坏方块。"}
	}

	if positions := parseBatchPositions(args); len(positions) > 0 {
		startChat := tb.chatSeq()
		interruptedByChat := false
		var dug []map[string]any
		var failed []map[string]any
		for _, pos := range positions {
			if ctx.Err() != nil {
				break
			}
			if tb.chatSeq() != startChat {
				interruptedByChat = true
				break
			}
			sub := map[string]any{"x": float64(pos[0]), "y": float64(pos[1]), "z": float64(pos[2])}
			r := tb.Dig(ctx, sub)
			if r["ok"] == true {
				dug = append(dug, map[string]any{"pos": pos, "dug": r["dug"]})
			} else {
				failed = append(failed, map[string]any{"pos": pos, "reason": r["reason"]})
				if r["reason"] == "interrupted_by_chat" {
					interruptedByChat = true
					break
				}
				if r["reason"] == "interrupted_by_damage" || r["reason"] == "adventure_mode" {
					break
				}
			}
		}
		out := map[string]any{"ok": len(dug) > 0, "dug": dug}
		if len(failed) > 0 {
			out["failed"] = failed
		}
		if interruptedByChat {
			out["interrupted"] = "chat"
			out["hint"] = "收到玩家/频道新消息，已提前暂停剩余批量挖掘，请先查看并回应消息。"
		}
		return out
	}

	if hasXYZ(args) {
		bx, by, bz := int(math.Floor(numArg(args, "x", 0))), int(math.Floor(numArg(args, "y", 0))), int(math.Floor(numArg(args, "z", 0)))
		px, py, pz := tb.World.Pos()
		if dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz) > 4.4 {
			if mv := tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 3.0, 0); mv.Reason == "interrupted_by_damage" {
				return map[string]any{"ok": false, "reason": "interrupted_by_damage", "pos": [3]int{bx, by, bz}, "hint": "走近挖掘点途中受到攻击，已中止。"}
			} else if mv.Reason == "interrupted_by_chat" {
				return map[string]any{"ok": false, "reason": "interrupted_by_chat", "pos": [3]int{bx, by, bz}, "hint": "走近挖掘点途中收到玩家/频道新消息，已暂停，请先查看并回应消息。"}
			}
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
			} else if strings.HasPrefix(reason, "blocked_by_los") {
				blockerInfo := strings.TrimPrefix(reason, "blocked_by_los:")
				reason = "blocked_by_los"
				if blockerInfo != "" && blockerInfo != "blocked_by_los" {
					hint = fmt.Sprintf("视线被 %s 挡住，无法隔墙挖掘；请先挖开挡路方块或绕过去。", blockerInfo)
				} else {
					hint = "视线被实心方块挡住，无法隔墙挖掘；请先挖开表层或挡路方块。"
				}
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
		// Give nearby drop 200ms to spawn/be picked up, then report both real inventory delta and any unpicked ground drops.
		time.Sleep(200 * time.Millisecond)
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
		if drops := tb.nearbyDrops(6.0); len(drops) > 0 {
			out["drops"] = drops
		}
		if rev := tb.revealedNeighbors(bx, by, bz); len(rev) > 0 {
			out["revealed"] = rev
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
	} else if maxCount > 12 {
		maxCount = 12
	}

	cands := tb.findBlocksByKeyword(kw, 16, 24)
	if len(cands) == 0 {
		return map[string]any{"ok": false, "reason": "none_dug", "hint": fmt.Sprintf("附近没找到可采集的 %s。", kw)}
	}

	beforeInv := tb.World.InvSummary()
	startChat := tb.chatSeq()
	interruptedByChat := false
	dug := 0
	summary := map[string]int{}
	lastReason := ""
	for _, pos := range cands {
		if dug >= maxCount {
			break
		}
		if tb.chatSeq() != startChat {
			interruptedByChat = true
			lastReason = "interrupted_by_chat"
			break
		}
		blk := tb.World.GetBlockName(pos[0], pos[1], pos[2])
		if world.IsAir(blk) || world.IsLiquid(blk) {
			continue
		}
		px, py, pz := tb.World.Pos()
		if dist3(float64(pos[0])+0.5, float64(pos[1])+0.5, float64(pos[2])+0.5, px, py+1.62, pz) > 4.4 {
			res := tb.Ctrl.Goto(ctx, float64(pos[0])+0.5, float64(pos[1]), float64(pos[2])+0.5, 2.8, 0)
			if res.Reason == "interrupted_by_damage" {
				lastReason = res.Reason
				break
			}
			if res.Reason == "interrupted_by_chat" {
				interruptedByChat = true
				lastReason = res.Reason
				break
			}
			if !res.OK {
				lastReason = res.Reason
				continue
			}
		}
		if tb.isAdventure() {
			lastReason = "adventure_mode"
			break
		}
		dugName, reason := tb.digBlockAt(ctx, pos[0], pos[1], pos[2])
		if reason == "cancelled" {
			lastReason = reason
			break
		}
		if reason == "" {
			dug++
			summary[dugName]++
		} else {
			lastReason = reason
		}
	}
	if dug == 0 {
		if interruptedByChat {
			return map[string]any{"ok": false, "reason": "interrupted_by_chat", "hint": "采集中途收到玩家/频道新消息，已暂停，请先查看并回应消息。"}
		}
		hint := fmt.Sprintf("附近找到 %d 个 %s 但未能成功采集（最后原因: %s）。", len(cands), kw, lastReason)
		if lastReason == "" {
			hint = fmt.Sprintf("附近没找到可采集的 %s。", kw)
		}
		return map[string]any{"ok": false, "reason": "none_dug", "last_reason": lastReason, "hint": hint}
	}
	time.Sleep(200 * time.Millisecond)
	tb.syncInventoryNow()
	afterInv := tb.World.InvSummary()
	gained := map[string]int{}
	for k, v := range afterInv {
		if diff := v - beforeInv[k]; diff > 0 {
			gained[k] = diff
		}
	}
	out := map[string]any{"ok": true, "dug": dug, "broken": summary}
	if len(gained) > 0 {
		out["gained"] = gained
	}
	if drops := tb.nearbyDrops(8.0); len(drops) > 0 {
		out["drops"] = drops
	}
	if interruptedByChat {
		out["interrupted"] = "chat"
		out["hint"] = "收到玩家/频道新消息，已提前暂停剩余采集，请先查看并回应消息。"
	}
	return out
}

// revealedNeighbors inspects the 6 orthogonal neighbors of a freshly dug block (0ms, 6 reads)
// and reports any non-filler blocks immediately exposed (ores, lava, water, chests, spawners, etc.).
func (tb *Toolbox) revealedNeighbors(bx, by, bz int) []spatial.NotableBlock {
	offsets := [6][3]int{{1, 0, 0}, {-1, 0, 0}, {0, 1, 0}, {0, -1, 0}, {0, 0, 1}, {0, 0, -1}}
	var rev []spatial.NotableBlock
	for _, d := range offsets {
		nx, ny, nz := bx+d[0], by+d[1], bz+d[2]
		b := tb.World.GetBlockName(nx, ny, nz)
		if spatial.IsBulkFillerBlock(b) {
			continue
		}
		rev = append(rev, spatial.NotableBlock{Block: b, Pos: [3]int{nx, ny, nz}})
	}
	return rev
}
