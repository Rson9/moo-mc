package tools

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent-go/internal/proto"
	"github.com/minorcell/moo-mc/agent-go/internal/world"
)

var (
	reSlotNum   = regexp.MustCompile(`Slot:\s*(\d+)b`)
	reSlotCount = regexp.MustCompile(`count:\s*(\d+)`)
	reSlotID    = regexp.MustCompile(`id:\s*"minecraft:([^"]+)"`)
)

type containerSlot struct {
	Slot       int
	Name       string
	Count      int
	HasComps   bool
}

// parseContainerSlots parses SNBT `data get block ... Items` into per-slot structs.
func parseContainerSlots(raw string) []containerSlot {
	var out []containerSlot
	depth := 0
	start := -1
	inStr := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == '"' && (i == 0 || raw[i-1] != '\\') {
			inStr = !inStr
			continue
		}
		if inStr {
			continue
		}
		if c == '{' {
			if depth == 0 {
				start = i
			}
			depth++
		} else if c == '}' {
			depth--
			if depth == 0 && start >= 0 {
				obj := raw[start : i+1]
				start = -1
				ms := reSlotNum.FindStringSubmatch(obj)
				mc := reSlotCount.FindStringSubmatch(obj)
				mi := reSlotID.FindStringSubmatch(obj)
				if len(ms) < 2 || len(mc) < 2 || len(mi) < 2 {
					continue
				}
				slotNum, _ := strconv.Atoi(ms[1])
				cnt, _ := strconv.Atoi(mc[1])
				out = append(out, containerSlot{
					Slot:     slotNum,
					Name:     mi[1],
					Count:    cnt,
					HasComps: strings.Contains(obj, "components:"),
				})
			}
		}
	}
	return out
}

func summarizeSlots(slots []containerSlot) (int, map[string]int) {
	items := make(map[string]int)
	total := 0
	for _, s := range slots {
		items[s.Name] += s.Count
		total += s.Count
	}
	return total, items
}

func findEmptyContainerSlot(slots []containerSlot, maxSlots int) int {
	used := make(map[int]bool, len(slots))
	for _, s := range slots {
		used[s.Slot] = true
	}
	for i := 0; i < maxSlots; i++ {
		if !used[i] {
			return i
		}
	}
	return -1
}

func (tb *Toolbox) useChest(ctx context.Context, args map[string]any) map[string]any {
	op := strings.ToLower(strArg(args, "op"))
	if op == "" {
		op = strings.ToLower(strArg(args, "chest_op"))
	}
	if op == "" {
		op = "inspect"
	}

	var bx, by, bz int
	found := false
	if hasXYZ(args) {
		rx, ry, rz := int(math.Round(numArg(args, "x", 0))), int(math.Round(numArg(args, "y", 0))), int(math.Round(numArg(args, "z", 0)))
		tb.Ctrl.Goto(ctx, float64(rx)+0.5, float64(ry)+1.0, float64(rz)+0.5, 2.5, 9*time.Second)
		if world.IsContainer(tb.World.GetBlockName(rx, ry, rz)) {
			bx, by, bz = rx, ry, rz
			found = true
		}
	}
	if !found {
		cands := tb.findBlocksMatching(world.IsContainer, 12, 1)
		if len(cands) > 0 {
			bx, by, bz = cands[0][0], cands[0][1], cands[0][2]
			found = true
			tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by)+1.0, float64(bz)+0.5, 2.5, 9*time.Second)
		}
	}
	if !found {
		return map[string]any{"ok": false, "reason": "not_found", "hint": "附近 12 格内没找到箱子或木桶。"}
	}
	px, py, pz := tb.World.Pos()
	if dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py, pz) > 4.5 {
		return map[string]any{"ok": false, "reason": "too_far", "hint": "走不到箱子旁。"}
	}
	if tb.RCON == nil || tb.RCON.Password == "" {
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置，无法读写箱子。"}
	}

	// Open chest physically in the world so nearby players see/hear the animation.
	tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
	_ = tb.Client.WritePacket(pk.Marshal(
		proto.C2SPlayUseItemOn, pk.VarInt(0),
		pk.Long(world.EncodeBlockPos(bx, by, bz)),
		pk.VarInt(1), pk.Float(0.5), pk.Float(0.5), pk.Float(0.5),
		pk.Boolean(false), pk.Boolean(false), pk.VarInt(tb.Ctrl.NextSeq()),
	))
	time.Sleep(250 * time.Millisecond)

	defer func() {
		tb.World.Mu.RLock()
		winID := tb.World.OpenWindowID
		tb.World.Mu.RUnlock()
		if winID != 0 {
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayContainerClose, pk.VarInt(winID)))
		}
	}()

	raw := tb.RCON.ExecOne(fmt.Sprintf("data get block %d %d %d Items", bx, by, bz))
	slots := parseContainerSlots(raw)
	total, items := summarizeSlots(slots)

	switch op {
	case "inspect":
		return map[string]any{
			"ok":    true,
			"op":    "inspect",
			"pos":   [3]int{bx, by, bz},
			"total": total,
			"items": items,
		}

	case "take":
		kw := strings.ToLower(strArg(args, "item"))
		if kw == "" {
			return map[string]any{"ok": false, "op": "take", "reason": "missing_item", "hint": "请指定要拿取的物品名称 item。"}
		}
		want := int(numArg(args, "count", 64))
		if want < 1 {
			want = 1
		}
		tb.syncInventoryNow()

		taken := 0
		var takenName string
		var batch []string
		for _, s := range slots {
			if taken >= want {
				break
			}
			if s.Name != kw && !strings.Contains(s.Name, kw) {
				continue
			}
			need := want - taken
			if need >= s.Count || s.HasComps {
				// Move entire slot atomically preserving all enchantments & data components.
				emptyP := tb.findEmptyPlayerSlot()
				if emptyP < 0 {
					break
				}
				pSlotName := playerInvSlotName(emptyP)
				batch = append(batch,
					fmt.Sprintf("item replace entity %s %s from block %d %d %d container.%d", tb.Username, pSlotName, bx, by, bz, s.Slot),
					fmt.Sprintf("item replace block %d %d %d container.%d with air", bx, by, bz, s.Slot),
				)
				// Mark locally occupied so subsequent iterations in this loop pick a different slot.
				tb.World.Mu.Lock()
				tb.World.Inv[emptyP] = world.Slot{Name: s.Name, Count: int32(s.Count)}
				tb.World.Mu.Unlock()
				taken += s.Count
				takenName = s.Name
			} else {
				// Partial take from plain stackable item.
				rem := s.Count - need
				batch = append(batch,
					fmt.Sprintf("give %s minecraft:%s %d", tb.Username, s.Name, need),
					fmt.Sprintf("item replace block %d %d %d container.%d with minecraft:%s %d", bx, by, bz, s.Slot, s.Name, rem),
				)
				taken += need
				takenName = s.Name
			}
		}
		if taken == 0 {
			return map[string]any{"ok": false, "op": "take", "reason": "item_not_in_chest", "pos": [3]int{bx, by, bz}, "items": items, "hint": fmt.Sprintf("箱子里没有 %s 或背包已满。", kw)}
		}
		tb.RCON.ExecBatch(batch)
		tb.syncInventoryNow()
		return map[string]any{"ok": true, "op": "take", "pos": [3]int{bx, by, bz}, "item": takenName, "count": taken}

	case "put":
		kw := strings.ToLower(strArg(args, "item"))
		if kw == "" {
			return map[string]any{"ok": false, "op": "put", "reason": "missing_item", "hint": "请指定要存入的物品名称 item。"}
		}
		want := int(numArg(args, "count", 64))
		if want < 1 {
			want = 1
		}
		tb.syncInventoryNow()

		usedChest := make(map[int]bool, len(slots))
		for _, s := range slots {
			usedChest[s.Slot] = true
		}
		nextChestEmpty := func() int {
			for i := 0; i < 27; i++ {
				if !usedChest[i] {
					usedChest[i] = true
					return i
				}
			}
			return -1
		}

		// Search main inventory first (9..35) then hotbar (36..44) so hotbar tools aren't disturbed unless needed.
		order := make([]int, 0, 36)
		for i := 9; i <= 35; i++ {
			order = append(order, i)
		}
		for i := 36; i <= 44; i++ {
			order = append(order, i)
		}

		put := 0
		var putName string
		var batch []string
		for _, idx := range order {
			if put >= want {
				break
			}
			tb.World.Mu.RLock()
			sl := tb.World.Inv[idx]
			tb.World.Mu.RUnlock()
			if sl.Count <= 0 || sl.Name == "" {
				continue
			}
			if sl.Name != kw && !strings.Contains(sl.Name, kw) {
				continue
			}
			cSlot := nextChestEmpty()
			if cSlot < 0 {
				break
			}
			pSlotName := playerInvSlotName(idx)
			need := want - put
			if need >= int(sl.Count) {
				batch = append(batch,
					fmt.Sprintf("item replace block %d %d %d container.%d from entity %s %s", bx, by, bz, cSlot, tb.Username, pSlotName),
					fmt.Sprintf("item replace entity %s %s with air", tb.Username, pSlotName),
				)
				put += int(sl.Count)
				putName = sl.Name
			} else {
				rem := int(sl.Count) - need
				batch = append(batch,
					fmt.Sprintf("item replace block %d %d %d container.%d with minecraft:%s %d", bx, by, bz, cSlot, sl.Name, need),
					fmt.Sprintf("item replace entity %s %s with minecraft:%s %d", tb.Username, pSlotName, sl.Name, rem),
				)
				put += need
				putName = sl.Name
			}
		}
		if put == 0 {
			return map[string]any{"ok": false, "op": "put", "reason": "cannot_put", "pos": [3]int{bx, by, bz}, "hint": fmt.Sprintf("背包里没有 %s 或箱子已满。", kw)}
		}
		tb.RCON.ExecBatch(batch)
		tb.syncInventoryNow()
		return map[string]any{"ok": true, "op": "put", "pos": [3]int{bx, by, bz}, "item": putName, "count": put}

	default:
		return map[string]any{"ok": false, "reason": "unknown_op:" + op, "hint": "chest 的 op 支持 inspect / take / put"}
	}
}

var fuelItems = map[string]bool{
	"coal": true, "charcoal": true, "coal_block": true, "blaze_rod": true,
	"lava_bucket": true, "dried_kelp_block": true, "stick": true, "bamboo": true,
}

func isFuelItem(name string) bool {
	if fuelItems[name] {
		return true
	}
	return strings.HasSuffix(name, "_planks") || strings.HasSuffix(name, "_log") || strings.HasSuffix(name, "_wood")
}

func parseFurnaceSNBT(raw string) (input, fuel, output any) {
	for _, s := range parseContainerSlots(raw) {
		label := fmt.Sprintf("%sx%d", s.Name, s.Count)
		switch s.Slot {
		case 0:
			input = label
		case 1:
			fuel = label
		case 2:
			output = label
		}
	}
	return input, fuel, output
}

func (tb *Toolbox) useSmelt(ctx context.Context, args map[string]any) map[string]any {
	op := strings.ToLower(strArg(args, "op"))
	if op == "" {
		op = "inspect"
	}
	var bx, by, bz int
	found := false
	if hasXYZ(args) {
		rx, ry, rz := int(math.Round(numArg(args, "x", 0))), int(math.Round(numArg(args, "y", 0))), int(math.Round(numArg(args, "z", 0)))
		if world.IsFurnace(tb.World.GetBlockName(rx, ry, rz)) {
			bx, by, bz = rx, ry, rz
			found = true
		}
	}
	if !found {
		cands := tb.findBlocksMatching(world.IsFurnace, 12, 1)
		if len(cands) > 0 {
			bx, by, bz = cands[0][0], cands[0][1], cands[0][2]
			found = true
		}
	}
	if !found {
		return map[string]any{"ok": false, "reason": "no_furnace", "hint": "附近 12 格内没找到熔炉。"}
	}
	if tb.RCON == nil || tb.RCON.Password == "" {
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置，无法操作熔炉。"}
	}

	tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 2.5, 9*time.Second)
	tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
	_ = tb.Client.WritePacket(pk.Marshal(
		proto.C2SPlayUseItemOn, pk.VarInt(0),
		pk.Long(world.EncodeBlockPos(bx, by, bz)),
		pk.VarInt(1), pk.Float(0.5), pk.Float(0.5), pk.Float(0.5),
		pk.Boolean(false), pk.Boolean(false), pk.VarInt(tb.Ctrl.NextSeq()),
	))
	time.Sleep(250 * time.Millisecond)

	defer func() {
		tb.World.Mu.RLock()
		winID := tb.World.OpenWindowID
		tb.World.Mu.RUnlock()
		if winID != 0 {
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayContainerClose, pk.VarInt(winID)))
		}
	}()

	raw := tb.RCON.ExecOne(fmt.Sprintf("data get block %d %d %d Items", bx, by, bz))
	slots := parseContainerSlots(raw)
	inSlot, fuelSlot, outSlot := parseFurnaceSNBT(raw)

	switch op {
	case "inspect":
		return map[string]any{
			"ok":     true,
			"op":     "inspect",
			"pos":    [3]int{bx, by, bz},
			"input":  inSlot,
			"fuel":   fuelSlot,
			"output": outSlot,
		}

	case "put":
		kw := strings.ToLower(strArg(args, "item"))
		if kw == "" {
			return map[string]any{"ok": false, "op": "put", "reason": "missing_item", "hint": "请指定要放入熔炉的物品 item。"}
		}
		tb.syncInventoryNow()
		srcIdx := tb.findAnyPlayerSlot(func(n string) bool { return n == kw || strings.Contains(n, kw) })
		if srcIdx < 0 {
			return map[string]any{"ok": false, "op": "put", "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s。", kw)}
		}
		tb.World.Mu.RLock()
		sl := tb.World.Inv[srcIdx]
		tb.World.Mu.RUnlock()

		fSlot := 0 // input by default
		slotHint := strings.ToLower(strArg(args, "slot"))
		if slotHint == "fuel" || (slotHint == "" && isFuelItem(sl.Name)) {
			fSlot = 1
		}
		// Check if target furnace slot already holds a different item
		var existing *containerSlot
		for i := range slots {
			if slots[i].Slot == fSlot {
				existing = &slots[i]
				break
			}
		}
		if existing != nil && existing.Name != sl.Name {
			return map[string]any{"ok": false, "op": "put", "reason": "slot_occupied", "hint": fmt.Sprintf("熔炉该槽位已有 %s。", existing.Name)}
		}

		want := int(numArg(args, "count", float64(sl.Count)))
		if want < 1 {
			want = 1
		}
		if want > int(sl.Count) {
			want = int(sl.Count)
		}
		existingCnt := 0
		if existing != nil {
			existingCnt = existing.Count
		}
		if existingCnt+want > 64 {
			want = 64 - existingCnt
		}
		if want <= 0 {
			return map[string]any{"ok": false, "op": "put", "reason": "slot_full", "hint": "熔炉该槽位已满。"}
		}

		pSlotName := playerInvSlotName(srcIdx)
		var batch []string
		if existing == nil && want == int(sl.Count) {
			batch = []string{
				fmt.Sprintf("item replace block %d %d %d container.%d from entity %s %s", bx, by, bz, fSlot, tb.Username, pSlotName),
				fmt.Sprintf("item replace entity %s %s with air", tb.Username, pSlotName),
			}
		} else {
			rem := int(sl.Count) - want
			batch = append(batch, fmt.Sprintf("item replace block %d %d %d container.%d with minecraft:%s %d", bx, by, bz, fSlot, sl.Name, existingCnt+want))
			if rem == 0 {
				batch = append(batch, fmt.Sprintf("item replace entity %s %s with air", tb.Username, pSlotName))
			} else {
				batch = append(batch, fmt.Sprintf("item replace entity %s %s with minecraft:%s %d", tb.Username, pSlotName, sl.Name, rem))
			}
		}
		tb.RCON.ExecBatch(batch)
		tb.syncInventoryNow()
		slotLabel := "input"
		if fSlot == 1 {
			slotLabel = "fuel"
		}
		return map[string]any{"ok": true, "op": "put", "pos": [3]int{bx, by, bz}, "slot": slotLabel, "item": sl.Name, "count": want}

	case "take":
		var outItem *containerSlot
		for i := range slots {
			if slots[i].Slot == 2 {
				outItem = &slots[i]
				break
			}
		}
		if outItem == nil || outItem.Count <= 0 {
			return map[string]any{"ok": false, "op": "take", "reason": "no_output", "pos": [3]int{bx, by, bz}, "hint": "熔炉产物槽目前为空。"}
		}
		tb.syncInventoryNow()
		emptyP := tb.findEmptyPlayerSlot()
		if emptyP < 0 {
			return map[string]any{"ok": false, "op": "take", "reason": "inventory_full", "hint": "背包已满，无法取出产物。"}
		}
		pSlotName := playerInvSlotName(emptyP)
		tb.RCON.ExecBatch([]string{
			fmt.Sprintf("item replace entity %s %s from block %d %d %d container.2", tb.Username, pSlotName, bx, by, bz),
			fmt.Sprintf("item replace block %d %d %d container.2 with air", bx, by, bz),
		})
		tb.syncInventoryNow()
		return map[string]any{"ok": true, "op": "take", "pos": [3]int{bx, by, bz}, "item": outItem.Name, "count": outItem.Count}

	default:
		return map[string]any{"ok": false, "reason": "unknown_op:" + op, "hint": "smelt 的 op 支持 inspect / put / take"}
	}
}
