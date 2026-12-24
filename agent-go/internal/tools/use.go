package tools

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent-go/internal/proto"
	"github.com/minorcell/moo-mc/agent-go/internal/world"
)

var liquidItems = map[string]bool{
	"bucket":       true,
	"water_bucket": true,
	"lava_bucket":  true,
	"glass_bottle": true,
	"fishing_rod":  true,
}

func (tb *Toolbox) Use(ctx context.Context, args map[string]any) map[string]any {
	act := strArg(args, "action")
	switch act {
	case "eat":
		return tb.useEat(ctx)
	case "attack":
		return tb.useAttack(ctx, args)
	case "sleep":
		return tb.useSleep(ctx, args)
	case "chest":
		return tb.useChest(ctx, args)
	case "craft":
		return tb.useCraft(ctx, args)
	case "smelt":
		return tb.useSmelt(ctx, args)
	case "trade":
		return tb.useTrade(ctx, args)
	case "interact":
		return tb.useInteract(ctx, args)
	case "equip":
		return tb.useEquip(args)
	case "drop":
		return tb.useDrop(args)
	case "dismount":
		return tb.useDismount()
	default:
		return map[string]any{"ok": false, "reason": "unknown_use:" + act, "hint": "支持的 action: eat, attack, sleep, chest, craft, smelt, trade, interact, equip, drop, dismount"}
	}
}

func (tb *Toolbox) useEat(ctx context.Context) map[string]any {
	tb.World.Mu.RLock()
	food := tb.World.Food
	tb.World.Mu.RUnlock()
	if food >= 20 {
		return map[string]any{"ok": true, "alreadyFull": true, "food": 20, "hint": "饱食度已满，不用再吃了。"}
	}
	slot := tb.ensureInHotbar(func(n string) bool { return world.FoodNames[n] })
	if slot < 0 {
		return map[string]any{"ok": false, "reason": "no_food", "hint": "背包里没有食物。"}
	}
	tb.Ctrl.Stop()
	tb.selectHotbar(slot)
	ateName := tb.World.HeldItem().Name
	tb.World.Mu.RLock()
	yaw, pitch := tb.World.Yaw, tb.World.Pitch
	tb.World.Mu.RUnlock()

	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
	select {
	case <-ctx.Done():
	case <-time.After(1800 * time.Millisecond):
	}
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
	tb.World.Mu.RLock()
	newFood := tb.World.Food
	tb.World.Mu.RUnlock()
	return map[string]any{"ok": true, "ate": ateName, "food": newFood}
}

func (tb *Toolbox) useAttack(ctx context.Context, args map[string]any) map[string]any {
	wanted := strings.ToLower(strArg(args, "target"))
	target := tb.findNearestHostile(18, wanted)
	if target == nil {
		return map[string]any{"ok": false, "reason": "no_target", "hint": "附近同高度没有敌怪。"}
	}
	if sword := tb.ensureInHotbar(func(n string) bool { return strings.Contains(n, "netherite_sword") || strings.Contains(n, "diamond_sword") }); sword >= 0 {
		tb.selectHotbar(sword)
	} else if sword := tb.ensureInHotbar(func(n string) bool { return strings.Contains(n, "sword") }); sword >= 0 {
		tb.selectHotbar(sword)
	} else if axe := tb.ensureInHotbar(func(n string) bool { return strings.Contains(n, "axe") && !strings.Contains(n, "pickaxe") }); axe >= 0 {
		tb.selectHotbar(axe)
	}

	maxSec := numArg(args, "count", 5)
	if maxSec < 3 {
		maxSec = 3
	} else if maxSec > 10 {
		maxSec = 10
	}
	deadline := time.Now().Add(time.Duration(maxSec*1000) * time.Millisecond)

	hits := 0
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			break
		}
		tb.World.Mu.RLock()
		e, exists := tb.World.Entities[target.ID]
		var ex, ey, ez float64
		if exists {
			ex, ey, ez = e.X, e.Y, e.Z
		}
		px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
		tb.World.Mu.RUnlock()
		if !exists {
			break
		}
		d := dist3(ex, ey, ez, px, py, pz)
		if d > 20 || math.Abs(ey-py) > 5 {
			break
		}
		if d > 3.0 {
			tb.Ctrl.Goto(ctx, ex, ey, ez, 2.5, 2500*time.Millisecond)
		}
		tb.Ctrl.LookAt(ex, ey+1.0, ez)
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayAttack, pk.VarInt(target.ID)))
		hits++
		select {
		case <-ctx.Done():
			break
		case <-time.After(600 * time.Millisecond):
		}
	}

	tb.World.Mu.RLock()
	_, stillAlive := tb.World.Entities[target.ID]
	hp := int(math.Round(float64(tb.World.Health)))
	tb.World.Mu.RUnlock()
	return map[string]any{
		"ok":       true,
		"target":   target.TypeName,
		"hits":     hits,
		"defeated": !stillAlive,
		"hp":       hp,
	}
}

func (tb *Toolbox) useSleep(ctx context.Context, args map[string]any) map[string]any {
	var bx, by, bz int
	found := false
	if hasXYZ(args) {
		rx, ry, rz := int(math.Round(numArg(args, "x", 0))), int(math.Round(numArg(args, "y", 0))), int(math.Round(numArg(args, "z", 0)))
		tb.Ctrl.Goto(ctx, float64(rx)+0.5, float64(ry), float64(rz)+0.5, 2.0, 9*time.Second)
		if world.IsBed(tb.World.GetBlockName(rx, ry, rz)) {
			bx, by, bz = rx, ry, rz
			found = true
		}
	}
	if !found {
		beds := tb.findBlocksByKeyword("_bed", 12, 1)
		if len(beds) > 0 {
			bx, by, bz = beds[0][0], beds[0][1], beds[0][2]
			found = true
			tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 2.5, 9*time.Second)
		}
	}
	if !found {
		return map[string]any{"ok": false, "reason": "not_a_bed", "hint": "附近没有可睡的床。"}
	}
	tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
	_ = tb.Client.WritePacket(pk.Marshal(
		proto.C2SPlayUseItemOn, pk.VarInt(0),
		pk.Long(world.EncodeBlockPos(bx, by, bz)),
		pk.VarInt(1), pk.Float(0.5), pk.Float(0.5), pk.Float(0.5),
		pk.Boolean(false), pk.Boolean(false), pk.VarInt(tb.Ctrl.NextSeq()),
	))
	time.Sleep(600 * time.Millisecond)
	return map[string]any{"ok": true, "bed": [3]int{bx, by, bz}}
}

func (tb *Toolbox) useInteract(ctx context.Context, args map[string]any) map[string]any {
	var equipped string
	if kw := strings.ToLower(strArg(args, "item")); kw != "" {
		slot := tb.ensureInHotbar(func(n string) bool { return n == kw || strings.Contains(n, kw) })
		if slot < 0 {
			return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s", kw)}
		}
		tb.selectHotbar(slot)
		equipped = tb.World.HeldItem().Name
	}

	if tgt := strArg(args, "target"); tgt != "" {
		e := tb.findEntityByName(tgt, 14)
		if e == nil {
			return map[string]any{"ok": false, "reason": "entity_not_found", "hint": fmt.Sprintf("附近 14 格内没找到 %s", tgt)}
		}
		tb.Ctrl.Goto(ctx, e.X, e.Y, e.Z, 2.5, 9*time.Second)
		tb.Ctrl.LookAt(e.X, e.Y+1.0, e.Z)
		_ = tb.Client.WritePacket(pk.Marshal(
			proto.C2SPlayInteract,
			pk.VarInt(e.ID), pk.VarInt(0),
			pk.Float(0), pk.Float(0.5), pk.Float(0),
			pk.Boolean(false),
		))
		time.Sleep(300 * time.Millisecond)
		return map[string]any{
			"ok":      true,
			"action":  "use_on_entity",
			"target":  e.TypeName,
			"item":    equipped,
			"heldNow": tb.World.HeldItem().Name,
		}
	}

	var bx, by, bz int
	hasBlock := false
	if hasXYZ(args) {
		bx, by, bz = int(math.Round(numArg(args, "x", 0))), int(math.Round(numArg(args, "y", 0))), int(math.Round(numArg(args, "z", 0)))
		hasBlock = true
	} else if bkw := strings.ToLower(strArg(args, "block")); bkw != "" {
		found := tb.findBlocksByKeyword(bkw, 12, 1)
		if len(found) == 0 {
			return map[string]any{"ok": false, "reason": "block_not_found", "hint": fmt.Sprintf("附近 12 格内没找到 %s", bkw)}
		}
		bx, by, bz = found[0][0], found[0][1], found[0][2]
		hasBlock = true
	}

	if hasBlock {
		tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 3.0, 9*time.Second)
		fresh := tb.World.GetBlockName(bx, by, bz)
		held := equipped
		if held == "" {
			held = tb.World.HeldItem().Name
		}
		if tb.isAdventure() && (held == "bucket" || held == "water_bucket" || held == "lava_bucket") {
			return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "冒险模式保护区内不能用桶打水或倒水。"}
		}
		tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
		if fresh == "water" || fresh == "lava" || liquidItems[held] {
			tb.World.Mu.RLock()
			yaw, pitch := tb.World.Yaw, tb.World.Pitch
			tb.World.Mu.RUnlock()
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
			time.Sleep(400 * time.Millisecond)
			return map[string]any{"ok": true, "action": "activate_item_on_block", "block": fresh, "pos": [3]int{bx, by, bz}, "item": equipped, "heldNow": tb.World.HeldItem().Name}
		}
		_ = tb.Client.WritePacket(pk.Marshal(
			proto.C2SPlayUseItemOn, pk.VarInt(0),
			pk.Long(world.EncodeBlockPos(bx, by, bz)),
			pk.VarInt(1), pk.Float(0.5), pk.Float(0.5), pk.Float(0.5),
			pk.Boolean(false), pk.Boolean(false), pk.VarInt(tb.Ctrl.NextSeq()),
		))
		time.Sleep(250 * time.Millisecond)
		return map[string]any{"ok": true, "action": "activate_block", "block": fresh, "pos": [3]int{bx, by, bz}, "item": equipped}
	}

	held := equipped
	if held == "" {
		held = tb.World.HeldItem().Name
	}
	if held != "" {
		tb.World.Mu.RLock()
		yaw, pitch := tb.World.Yaw, tb.World.Pitch
		tb.World.Mu.RUnlock()
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
		time.Sleep(350 * time.Millisecond)
		return map[string]any{"ok": true, "action": "activate_item", "item": held}
	}
	return map[string]any{"ok": false, "reason": "missing_target", "hint": "请提供 target、block/坐标 或 item。"}
}

func (tb *Toolbox) useEquip(args map[string]any) map[string]any {
	kw := strings.ToLower(strArg(args, "item"))
	if kw == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "请指定要装备的物品名称。"}
	}
	targetSlot := strings.ToLower(strArg(args, "slot"))
	if targetSlot == "" {
		targetSlot = "hand"
	}

	if targetSlot == "hand" {
		slot := tb.ensureInHotbar(func(n string) bool { return n == kw || strings.Contains(n, kw) })
		if slot < 0 {
			return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s", kw)}
		}
		tb.selectHotbar(slot)
		return map[string]any{"ok": true, "equipped": tb.World.HeldItem().Name, "slot": "hand"}
	}

	dstIdx := -1
	switch targetSlot {
	case "off-hand", "offhand":
		dstIdx = 45
	case "head":
		dstIdx = 5
	case "torso", "chest":
		dstIdx = 6
	case "legs":
		dstIdx = 7
	case "feet":
		dstIdx = 8
	default:
		return map[string]any{"ok": false, "reason": "invalid_slot", "hint": "slot 支持 hand / off-hand / head / torso / legs / feet"}
	}

	tb.syncInventoryNow()
	srcIdx := tb.findAnyPlayerSlot(func(n string) bool { return n == kw || strings.Contains(n, kw) })
	if srcIdx < 0 {
		return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s", kw)}
	}
	tb.World.Mu.RLock()
	itemName := tb.World.Inv[srcIdx].Name
	tb.World.Mu.RUnlock()

	if !tb.movePlayerSlot(srcIdx, dstIdx) {
		return map[string]any{"ok": false, "reason": "equip_failed", "hint": "背包已满或 RCON 不可用，无法交换装备槽位。"}
	}
	return map[string]any{"ok": true, "equipped": itemName, "slot": targetSlot}
}

func (tb *Toolbox) useDrop(args map[string]any) map[string]any {
	if kw := strings.ToLower(strArg(args, "item")); kw != "" {
		slot := tb.ensureInHotbar(func(n string) bool { return n == kw || strings.Contains(n, kw) })
		if slot < 0 {
			return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s", kw)}
		}
		tb.selectHotbar(slot)
	}
	held := tb.World.HeldItem()
	if held.Count <= 0 || held.Name == "" {
		return map[string]any{"ok": false, "reason": "empty_hand", "hint": "手里没有可丢弃的物品。"}
	}
	cnt := int(numArg(args, "count", 1))
	if cnt < 1 {
		cnt = 1
	}
	if cnt > int(held.Count) {
		cnt = int(held.Count)
	}
	if cnt >= int(held.Count) {
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionDropAllItems), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
	} else {
		for i := 0; i < cnt; i++ {
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionDropItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
		}
	}
	time.Sleep(150 * time.Millisecond)
	tb.syncInventoryNow()
	return map[string]any{"ok": true, "dropped": held.Name, "count": cnt}
}

func (tb *Toolbox) useDismount() map[string]any {
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(0x20))) // sneak bit
	time.Sleep(150 * time.Millisecond)
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(0x00)))
	return map[string]any{"ok": true, "dismounted": true}
}
