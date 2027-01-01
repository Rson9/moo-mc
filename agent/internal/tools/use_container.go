package tools

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

var (
	reSlotNum   = regexp.MustCompile(`Slot:\s*(\d+)b`)
	reSlotCount = regexp.MustCompile(`count:\s*(\d+)`)
	reSlotID    = regexp.MustCompile(`id:\s*"minecraft:([^"]+)"`)
)

type containerSlot struct {
	Pos      [3]int
	Slot     int
	Name     string
	Count    int
	HasComps bool
	Detail   string
}

func stripNestedFields(obj string) string {
	var b strings.Builder
	b.Grow(len(obj))
	depth := 0
	inStr := false
	for i := 0; i < len(obj); i++ {
		c := obj[i]
		if c == '"' && (i == 0 || obj[i-1] != '\\') {
			inStr = !inStr
			if depth <= 1 {
				b.WriteByte(c)
			}
			continue
		}
		if inStr {
			if depth <= 1 {
				b.WriteByte(c)
			}
			continue
		}
		if c == '{' || c == '[' {
			depth++
			if depth <= 1 {
				b.WriteByte(c)
			}
		} else if c == '}' || c == ']' {
			if depth <= 1 {
				b.WriteByte(c)
			}
			if depth > 0 {
				depth--
			}
		} else if depth <= 1 {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// parseContainerSlots parses SNBT `data get block ... Items` into per-slot structs at depth 1.
func parseContainerSlots(raw string) []containerSlot {
	return parseContainerSlotsAt(raw, [3]int{})
}

func parseContainerSlotsAt(raw string, pos [3]int) []containerSlot {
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
				top := stripNestedFields(obj)
				ms := reSlotNum.FindStringSubmatch(top)
				mc := reSlotCount.FindStringSubmatch(top)
				mi := reSlotID.FindStringSubmatch(top)
				if len(ms) < 2 || len(mc) < 2 || len(mi) < 2 {
					continue
				}
				slotNum, _ := strconv.Atoi(ms[1])
				cnt, _ := strconv.Atoi(mc[1])
				hasComps := strings.Contains(top, "components:")
				detail := ""
				if hasComps {
					detail = world.ParseSNBTSlotDetail(mi[1], obj)
				}
				out = append(out, containerSlot{
					Pos:      pos,
					Slot:     slotNum,
					Name:     mi[1],
					Count:    cnt,
					HasComps: hasComps,
					Detail:   detail,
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

// chestPositions returns 1 position for a single chest/barrel or 2 positions for a double chest.
func (tb *Toolbox) chestPositions(bx, by, bz int) [][3]int {
	positions := [][3]int{{bx, by, bz}}
	blk := tb.World.GetBlockName(bx, by, bz)
	if blk != "chest" && blk != "trapped_chest" {
		return positions
	}
	for _, d := range [][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}} {
		nx, nz := bx+d[0], bz+d[1]
		if tb.World.GetBlockName(nx, by, nz) == blk {
			positions = append(positions, [3]int{nx, by, nz})
			break
		}
	}
	return positions
}

func (tb *Toolbox) useChest(ctx context.Context, args map[string]any) map[string]any {
	op := strings.ToLower(strArg(args, "op"))
	if op == "" {
		op = strings.ToLower(strArg(args, "chest_op"))
	}
	if op == "" {
		op = "inspect"
	}

	if batch := parseBatchItems(args); len(batch) > 0 && (op == "take" || op == "put") {
		var okList []map[string]any
		var failList []map[string]any
		var lastPos any
		for _, spec := range batch {
			sub := map[string]any{"op": op, "item": spec.Item}
			if hasXYZ(args) {
				sub["x"], sub["y"], sub["z"] = args["x"], args["y"], args["z"]
			}
			// Without explicit coords, let each batch item independently pick a non-full chest (put)
			// or a remembered chest containing it (take) so stacks spill across chests in one call.
			if spec.HasCount {
				sub["count"] = float64(spec.Count)
			}
			r := tb.useChest(ctx, sub)
			if p, ok := r["pos"]; ok {
				lastPos = p
			}
			if r["ok"] == true {
				okList = append(okList, map[string]any{"item": r["item"], "count": r["count"]})
			} else {
				failList = append(failList, map[string]any{"item": spec.Item, "reason": r["reason"]})
				if r["reason"] == "interrupted_by_damage" {
					break
				}
			}
		}
		out := map[string]any{"ok": len(okList) > 0, "op": op, "transferred": okList}
		if lastPos != nil {
			out["pos"] = lastPos
		}
		if len(failList) > 0 {
			out["failed"] = failList
		}
		if len(okList) == 0 && len(failList) > 0 {
			if r, _ := failList[0]["reason"].(string); r != "" {
				out["reason"] = r
			}
			if r, _ := out["reason"].(string); r == "chest_full" || r == "all_chests_full" {
				out["hint"] = "所有已知箱子都已满，无法继续存放；请先取出杂物、制作新箱子或丢弃低价值物品。"
			}
		}
		return out
	}

	var bx, by, bz int
	found := false
	if hasXYZ(args) {
		rx, ry, rz := int(math.Round(numArg(args, "x", 0))), int(math.Round(numArg(args, "y", 0))), int(math.Round(numArg(args, "z", 0)))
		if mv := tb.Ctrl.Goto(ctx, float64(rx)+0.5, float64(ry), float64(rz)+0.5, 2.5, 0); mv.Reason == "interrupted_by_damage" {
			return map[string]any{"ok": false, "reason": "interrupted_by_damage", "pos": [3]int{rx, ry, rz}, "hint": "走近容器途中受到攻击，已中止。"}
		}
		if world.IsContainer(tb.World.GetBlockName(rx, ry, rz)) {
			bx, by, bz = rx, ry, rz
			found = true
		}
	}
	if !found && op == "take" && tb.WorldMem != nil {
		if kw := normalizeItemKeyword(strArg(args, "item")); kw != "" {
			px, py, pz := tb.World.Pos()
			if poi, _, ok := tb.WorldMem.FindChestWithItem(tb.World.DimName(), px, py, pz, kw); ok {
				bx, by, bz = poi.Pos[0], poi.Pos[1], poi.Pos[2]
				if mv := tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 2.5, 0); mv.Reason == "interrupted_by_damage" {
					return map[string]any{"ok": false, "reason": "interrupted_by_damage", "pos": [3]int{bx, by, bz}, "hint": "走近有该物品的记忆箱子途中受到攻击，已中止。"}
				}
				if world.IsContainer(tb.World.GetBlockName(bx, by, bz)) {
					found = true
				}
			}
		}
	}
	if !found {
		cands := tb.findBlocksMatching(world.IsContainer, 12, 1)
		for _, cp := range cands {
			if op == "put" && tb.IsChestFullRecently(cp) {
				continue
			}
			bx, by, bz = cp[0], cp[1], cp[2]
			found = true
			if mv := tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 2.5, 0); mv.Reason == "interrupted_by_damage" {
				return map[string]any{"ok": false, "reason": "interrupted_by_damage", "pos": [3]int{bx, by, bz}, "hint": "走近容器途中受到攻击，已中止。"}
			}
			break
		}
	}
	if !found && tb.WorldMem != nil {
		px, py, pz := tb.World.Pos()
		var allow func(POI) bool
		if op == "put" {
			allow = func(p POI) bool { return !tb.IsChestFullRecently(p.Pos) }
		}
		if poi, ok := tb.WorldMem.FindNearestFiltered(tb.World.DimName(), px, py, pz, "chest", "", 40, allow); ok {
			bx, by, bz = poi.Pos[0], poi.Pos[1], poi.Pos[2]
			if mv := tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 2.5, 0); mv.Reason == "interrupted_by_damage" {
				return map[string]any{"ok": false, "reason": "interrupted_by_damage", "pos": [3]int{bx, by, bz}, "hint": "走近记忆中的箱子途中受到攻击，已中止。"}
			}
			if world.IsContainer(tb.World.GetBlockName(bx, by, bz)) {
				found = true
			}
		}
	}
	if !found {
		if op == "put" && len(tb.findBlocksMatching(world.IsContainer, 12, 1)) > 0 {
			return map[string]any{"ok": false, "op": "put", "reason": "all_chests_full", "hint": "附近/已知箱子近期都已标记为满，无法存物；先取出杂物、制作新箱或丢弃低价值物品。"}
		}
		return map[string]any{"ok": false, "reason": "not_found", "hint": "附近 12 格（及已记忆 40 格范围）内没找到箱子或木桶。"}
	}
	px, py, pz := tb.World.Pos()
	if dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz) > 4.6 {
		return map[string]any{"ok": false, "reason": "too_far", "hint": "走不到箱子旁。"}
	}
	// Vanilla Piglin aggro guard: opening ANY chest/barrel/shulker/ender_chest within a Piglin's LOS
	// in the_nether instantly angers all nearby Piglins even when wearing gold armor!
	if !boolArg(args, "force", false) {
		if watching, pdist := tb.isPiglinWatching(bx, by, bz); watching {
			return map[string]any{
				"ok":     false,
				"reason": "piglin_watching",
				"pos":    [3]int{bx, by, bz},
				"hint":   fmt.Sprintf("下界 %.1fm 内有猪灵正注视该容器！直接开箱会瞬间激怒全体猪灵（即使穿了金甲）。请先用方块隔断猪灵视线、用漏斗抽物、或清怪后再开箱（强开可传 force=true）。", pdist),
			}
		}
	}
	blkName := tb.World.GetBlockName(bx, by, bz)
	hasRCON := tb.RCON != nil && tb.RCON.Password != ""
	// Ender chests store items on player NBT (not block entity `Items`), so ALWAYS use pure protocol window clicks!
	if !hasRCON || blkName == "ender_chest" {
		if tb.Client != nil {
			return tb.useChestProto(ctx, op, bx, by, bz, args)
		}
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置，无法读写箱子。"}
	}

	winID, _ := tb.openBlockWindow(ctx, bx, by, bz)
	defer tb.closeWindow(winID)

	chestPosList := tb.chestPositions(bx, by, bz)
	readCmds := make([]string, len(chestPosList))
	for i, p := range chestPosList {
		readCmds[i] = tb.dimCmd(fmt.Sprintf("data get block %d %d %d Items", p[0], p[1], p[2]))
	}
	rawList, err := tb.RCON.ExecBatch(readCmds)
	if err != nil {
		if tb.Client != nil {
			tb.closeWindow(winID)
			return tb.useChestProto(ctx, op, bx, by, bz, args)
		}
		return map[string]any{"ok": false, "op": op, "reason": "rcon_error", "error": err.Error()}
	}

	var slots []containerSlot
	for i, p := range chestPosList {
		slots = append(slots, parseContainerSlotsAt(rawList[i], p)...)
	}
	total, items := summarizeSlots(slots)
	if tb.WorldMem != nil {
		tb.WorldMem.RecordChestContents(tb.World.DimName(), [3]int{bx, by, bz}, tb.World.GetBlockName(bx, by, bz), items)
	}

	switch op {
	case "inspect":
		res := map[string]any{
			"ok":          true,
			"op":          "inspect",
			"pos":         [3]int{bx, by, bz},
			"doubleChest": len(chestPosList) > 1,
			"total":       total,
			"items":       items,
		}
		var details []string
		for _, s := range slots {
			if s.Detail != "" {
				details = append(details, s.Detail)
			}
		}
		if len(details) > 0 {
			res["details"] = details
		}
		return res

	case "take":
		kw := normalizeItemKeyword(strArg(args, "item"))
		if kw == "" {
			return map[string]any{"ok": false, "op": "take", "reason": "missing_item", "hint": "请指定要拿取的物品名称 item。"}
		}
		want := int(numArg(args, "count", 64))
		if want < 1 {
			want = 1
		}
		tb.syncInventoryNow()

		// Exact match only; if absent, report similar candidates without silently grabbing the wrong item (e.g. coal vs coal_ore).
		hasExact := false
		candSet := map[string]int{}
		for _, s := range slots {
			if s.Name == kw {
				hasExact = true
			} else if strings.Contains(s.Name, kw) {
				candSet[s.Name] += s.Count
			}
		}
		if !hasExact {
			if len(candSet) > 0 {
				return map[string]any{
					"ok":         false,
					"op":         "take",
					"reason":     "no_exact_match",
					"pos":        [3]int{bx, by, bz},
					"candidates": candSet,
					"hint":       fmt.Sprintf("箱子里没有精确叫 %s 的物品，但有相似物品，请确认后用精确英文名再拿。", kw),
				}
			}
			return map[string]any{"ok": false, "op": "take", "reason": "item_not_in_chest", "pos": [3]int{bx, by, bz}, "items": items, "hint": fmt.Sprintf("箱子里没有 %s。", kw)}
		}

		// Prefer taking enchanted/custom-component items (HasComps) before plain duplicates.
		sort.SliceStable(slots, func(i, j int) bool {
			if slots[i].HasComps != slots[j].HasComps {
				return slots[i].HasComps
			}
			return false
		})

		taken := 0
		var takenName string
		var batch []string
		for _, s := range slots {
			if taken >= want {
				break
			}
			if s.Name != kw {
				continue
			}
			need := want - taken
			maxSt := maxStackSize(s.Name)
			if winID != 0 && len(chestPosList) == 1 && !s.HasComps && need >= s.Count && tb.findEmptyPlayerSlot() >= 0 {
				// Pure MC 26.4.1 protocol shift-click transfer (QUICK_MOVE) — sync inv immediately so later iterations never collide.
				beforeCnt := tb.World.InvSummary()[s.Name]
				tb.clickContainerSlot(winID, int16(s.Slot), 0, clickModeQuickMove)
				tb.syncInventoryNow()
				got := tb.World.InvSummary()[s.Name] - beforeCnt
				if got > 0 {
					taken += got
					takenName = s.Name
				}
			} else if need >= s.Count || s.HasComps {
				emptyP := tb.findEmptyPlayerSlot()
				if emptyP < 0 {
					break
				}
				pSlotName := playerInvSlotName(emptyP)
				batch = append(batch,
					tb.dimCmd(fmt.Sprintf("item replace entity %s %s from block %d %d %d container.%d", tb.Username, pSlotName, s.Pos[0], s.Pos[1], s.Pos[2], s.Slot)),
					tb.dimCmd(fmt.Sprintf("item replace block %d %d %d container.%d with air", s.Pos[0], s.Pos[1], s.Pos[2], s.Slot)),
				)
				tb.World.Mu.Lock()
				tb.World.Inv[emptyP] = world.Slot{Name: s.Name, Count: int32(s.Count), HasComps: s.HasComps}
				tb.World.Mu.Unlock()
				taken += s.Count
				takenName = s.Name
			} else {
				// Partial take from plain stackable item: ensure player has space (empty slot or partial stack).
				hasSpace := tb.findEmptyPlayerSlot() >= 0
				if !hasSpace {
					tb.World.Mu.RLock()
					for i := 9; i <= 44; i++ {
						if tb.World.Inv[i].Name == s.Name && !tb.World.Inv[i].HasComps && int(tb.World.Inv[i].Count)+need <= maxSt {
							hasSpace = true
							break
						}
					}
					tb.World.Mu.RUnlock()
				}
				if !hasSpace {
					break
				}
				rem := s.Count - need
				batch = append(batch,
					fmt.Sprintf("give %s minecraft:%s %d", tb.Username, s.Name, need),
					tb.dimCmd(fmt.Sprintf("item replace block %d %d %d container.%d with minecraft:%s %d", s.Pos[0], s.Pos[1], s.Pos[2], s.Slot, s.Name, rem)),
				)
				taken += need
				takenName = s.Name
			}
		}
		if taken == 0 {
			return map[string]any{"ok": false, "op": "take", "reason": "inv_full", "pos": [3]int{bx, by, bz}, "hint": "自己背包已满，腾出空位后再拿。"}
		}
		if _, err := tb.RCON.ExecBatch(batch); err != nil {
			return map[string]any{"ok": false, "op": "take", "reason": "rcon_error", "error": err.Error()}
		}
		tb.syncInventoryNow()
		return map[string]any{"ok": true, "op": "take", "pos": [3]int{bx, by, bz}, "item": takenName, "count": taken}

	case "put":
		kw := strings.TrimPrefix(strings.ToLower(strArg(args, "item")), "minecraft:")
		if kw == "" {
			return map[string]any{"ok": false, "op": "put", "reason": "missing_item", "hint": "请指定要存入的物品名称 item。"}
		}
		want := int(numArg(args, "count", 64))
		if want < 1 {
			want = 1
		}
		tb.syncInventoryNow()

		hasExact := false
		candSet := map[string]int{}
		tb.World.Mu.RLock()
		for i := 9; i <= 44; i++ {
			sl := tb.World.Inv[i]
			if sl.Count <= 0 || sl.Name == "" {
				continue
			}
			if sl.Name == kw {
				hasExact = true
			} else if strings.Contains(sl.Name, kw) {
				candSet[sl.Name] += int(sl.Count)
			}
		}
		tb.World.Mu.RUnlock()
		if !hasExact {
			if len(candSet) > 0 {
				return map[string]any{
					"ok":         false,
					"op":         "put",
					"reason":     "no_exact_match",
					"pos":        [3]int{bx, by, bz},
					"candidates": candSet,
					"hint":       fmt.Sprintf("背包里没有精确叫 %s 的物品，但有相似物品，请用精确英文名再存。", kw),
				}
			}
			return map[string]any{"ok": false, "op": "put", "reason": "item_not_in_inv", "pos": [3]int{bx, by, bz}, "hint": fmt.Sprintf("背包里没有 %s。", kw)}
		}

		// Track occupied slots per chest half for both stack-merging and empty-slot allocation.
		type chestKey struct {
			pos  [3]int
			slot int
		}
		usedMap := make(map[chestKey]*containerSlot, len(slots))
		for i := range slots {
			usedMap[chestKey{slots[i].Pos, slots[i].Slot}] = &slots[i]
		}
		containerSlotCap := func(name string) int {
			switch name {
			case "hopper":
				return 5
			case "dispenser", "dropper", "crafter":
				return 9
			default:
				return 27
			}
		}
		nextChestEmpty := func() ([3]int, int, bool) {
			for _, p := range chestPosList {
				capN := containerSlotCap(tb.World.GetBlockName(p[0], p[1], p[2]))
				for i := 0; i < capN; i++ {
					k := chestKey{p, i}
					if _, ok := usedMap[k]; !ok {
						usedMap[k] = &containerSlot{Pos: p, Slot: i}
						return p, i, true
					}
				}
			}
			return [3]int{}, -1, false
		}

		// Sort candidate slots by ASCENDING quality (unenchanted & most-worn first; main inv before hotbar on tie)
		// so storing duplicates in a chest NEVER offloads enchanted/god-roll gear while plain/worn copies exist!
		order := make([]int, 0, 36)
		tb.World.Mu.RLock()
		for i := 9; i <= 44; i++ {
			if tb.World.Inv[i].Count > 0 && tb.World.Inv[i].Name == kw {
				order = append(order, i)
			}
		}
		sort.Slice(order, func(a, b int) bool {
			ia, ib := order[a], order[b]
			sa := world.SlotQualityScore(tb.World.Inv[ia])
			sb := world.SlotQualityScore(tb.World.Inv[ib])
			if sa != sb {
				return sa < sb
			}
			// On tie, prefer main inventory (9..35) before hotbar (36..44)
			return ia < ib
		})
		tb.World.Mu.RUnlock()

		totalMatching := 0
		tb.World.Mu.RLock()
		for _, idx := range order {
			totalMatching += int(tb.World.Inv[idx].Count)
		}
		tb.World.Mu.RUnlock()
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
			if sl.Name != kw {
				continue
			}
			pSlotName := playerInvSlotName(idx)
			remInPlayer := int(sl.Count)
			need := want - put

			// First, if plain stackable item, try merging into existing partial chest stacks.
			maxSt := maxStackSize(sl.Name)
			if !sl.HasComps && maxSt > 1 {
				for i := range slots {
					if need <= 0 || remInPlayer <= 0 {
						break
					}
					cs := &slots[i]
					if cs.Name == sl.Name && !cs.HasComps && cs.Count < maxSt {
						add := min(maxSt-cs.Count, min(need, remInPlayer))
						if add <= 0 {
							continue
						}
						cs.Count += add
						remInPlayer -= add
						need -= add
						put += add
						putName = sl.Name
						batch = append(batch, tb.dimCmd(fmt.Sprintf("item replace block %d %d %d container.%d with minecraft:%s %d", cs.Pos[0], cs.Pos[1], cs.Pos[2], cs.Slot, sl.Name, cs.Count)))
					}
				}
			}

			// Move remaining items into an empty chest slot.
			if need > 0 && remInPlayer > 0 {
				cPos, cSlot, ok := nextChestEmpty()
				if ok {
					// Only copy via `from entity` when NO prior partial merge happened on this slot
					// (otherwise `from entity` would duplicate the already-merged items!).
					if (need >= remInPlayer && remInPlayer == int(sl.Count)) || sl.HasComps {
						batch = append(batch,
							tb.dimCmd(fmt.Sprintf("item replace block %d %d %d container.%d from entity %s %s", cPos[0], cPos[1], cPos[2], cSlot, tb.Username, pSlotName)),
							fmt.Sprintf("item replace entity %s %s with air", tb.Username, pSlotName),
						)
						put += remInPlayer
						putName = sl.Name
						remInPlayer = 0
					} else {
						moveCnt := min(need, remInPlayer)
						batch = append(batch,
							tb.dimCmd(fmt.Sprintf("item replace block %d %d %d container.%d with minecraft:%s %d", cPos[0], cPos[1], cPos[2], cSlot, sl.Name, moveCnt)),
						)
						remInPlayer -= moveCnt
						put += moveCnt
						putName = sl.Name
					}
				}
			}

			// Update remaining count in player slot if partially merged/moved.
			if remInPlayer < int(sl.Count) && remInPlayer > 0 {
				batch = append(batch, fmt.Sprintf("item replace entity %s %s with minecraft:%s %d", tb.Username, pSlotName, sl.Name, remInPlayer))
			} else if remInPlayer == 0 && !sl.HasComps && len(batch) > 0 && !strings.HasSuffix(batch[len(batch)-1], "with air") {
				batch = append(batch, fmt.Sprintf("item replace entity %s %s with air", tb.Username, pSlotName))
			}
		}
		if put == 0 {
			tb.MarkChestFull([3]int{bx, by, bz})
			return map[string]any{"ok": false, "op": "put", "reason": "chest_full", "pos": [3]int{bx, by, bz}, "hint": "箱子已满，换一个有空位的箱子。"}
		}
		if _, err := tb.RCON.ExecBatch(batch); err != nil {
			return map[string]any{"ok": false, "op": "put", "reason": "rcon_error", "error": err.Error()}
		}
		tb.syncInventoryNow()
		if put < min(want, totalMatching) {
			tb.MarkChestFull([3]int{bx, by, bz})
		}
		return map[string]any{"ok": true, "op": "put", "pos": [3]int{bx, by, bz}, "item": putName, "count": put}

	default:
		return map[string]any{"ok": false, "reason": "unknown_op:" + op, "hint": "chest 的 op 支持 inspect / take / put"}
	}
}

func maxStackSize(name string) int {
	if p, ok := proto.ItemProps(name); ok && p.MaxStack > 0 {
		return int(p.MaxStack)
	}
	return 64
}

func fuelBurnTicks(name string) int32 {
	if p, ok := proto.ItemProps(name); ok && p.FuelBurnTicks > 0 {
		return p.FuelBurnTicks
	}
	return 0
}

func isFuelItem(name string) bool {
	return fuelBurnTicks(name) > 0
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

// smeltBatchSpecs normalizes every accepted smelt argument form into explicit put specs:
// item/input + fuel + fuel_count, items=[{item,count,slot}], and mixed forms. It keeps the
// single-item slot classification unchanged (blank slot auto-detects input vs fuel downstream).
func smeltBatchSpecs(args map[string]any) []batchItemSpec {
	topItem := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(strArg(args, "item"))), "minecraft:")
	topInput := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(strArg(args, "input"))), "minecraft:")
	topFuel := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(strArg(args, "fuel"))), "minecraft:")
	topSlot := strings.ToLower(strings.TrimSpace(strArg(args, "slot")))
	topCount := int(numArg(args, "count", 0))
	if topCount < 0 {
		topCount = 0
	}
	fuelCount := int(numArg(args, "fuel_count", 0))
	if fuelCount < 0 {
		fuelCount = 0
	}

	specs := parseBatchItems(args)
	if len(specs) == 0 {
		inItem := topInput
		if inItem == "" {
			inItem = topItem
		}
		if inItem != "" {
			sp := batchItemSpec{Item: inItem, Slot: topSlot}
			c := topCount
			if strings.EqualFold(sp.Slot, "fuel") && fuelCount > 0 {
				c = fuelCount
			}
			if c > 0 {
				sp.Count = c
				sp.HasCount = true
			}
			specs = append(specs, sp)
		}
		if topFuel != "" {
			sp := batchItemSpec{Item: topFuel, Slot: "fuel"}
			if fuelCount > 0 {
				sp.Count = fuelCount
				sp.HasCount = true
			}
			specs = append(specs, sp)
		}
		return specs
	}

	hasInput, hasFuel := false, false
	for i := range specs {
		if specs[i].Slot == "" && topSlot != "" {
			specs[i].Slot = topSlot
		}
		isFuel := strings.EqualFold(specs[i].Slot, "fuel")
		if !specs[i].HasCount {
			if isFuel && fuelCount > 0 {
				specs[i].Count = fuelCount
				specs[i].HasCount = true
			} else if !isFuel && topCount > 0 {
				specs[i].Count = topCount
				specs[i].HasCount = true
			}
		}
		if isFuel {
			hasFuel = true
		} else {
			hasInput = true
		}
	}
	if topFuel != "" && !hasFuel {
		sp := batchItemSpec{Item: topFuel, Slot: "fuel"}
		if fuelCount > 0 {
			sp.Count = fuelCount
			sp.HasCount = true
		}
		specs = append(specs, sp)
	}
	if !hasInput {
		inItem := topInput
		if inItem == "" {
			inItem = topItem
		}
		if inItem != "" {
			sp := batchItemSpec{Item: inItem, Slot: topSlot}
			if topCount > 0 {
				sp.Count = topCount
				sp.HasCount = true
			}
			specs = append(specs, sp)
		}
	}
	return specs
}

func smeltArgsHaveInput(args map[string]any) bool {
	for _, sp := range smeltBatchSpecs(args) {
		if !strings.EqualFold(sp.Slot, "fuel") {
			return true
		}
	}
	return false
}

// useSmelt is outcome-complete by default for put with a smeltable input:
// it loads the furnace, waits for the batch to finish, and takes all output in one call.
// Pass wait=false to only load and return immediately. If no op is given, any load/fuel
// argument implies put; an empty call inspects the furnace.
func (tb *Toolbox) useSmelt(ctx context.Context, args map[string]any) map[string]any {
	op := strings.ToLower(strArg(args, "op"))
	if op == "" {
		if len(smeltBatchSpecs(args)) > 0 {
			op = "put"
		} else {
			op = "inspect"
		}
		// Materialize the inferred op for downstream useSmeltCore calls without mutating caller's map.
		cp := make(map[string]any, len(args)+1)
		for k, v := range args {
			cp[k] = v
		}
		cp["op"] = op
		args = cp
	}
	if op == "put" && boolArg(args, "wait", true) && smeltArgsHaveInput(args) {
		putRes := tb.useSmeltCore(ctx, args)
		if okv, _ := putRes["ok"].(bool); !okv {
			return putRes
		}
		var bp [3]int
		switch p := putRes["pos"].(type) {
		case [3]int:
			bp = p
		case []int:
			if len(p) >= 3 {
				bp = [3]int{p[0], p[1], p[2]}
			}
		}
		if bp[0] == 0 && bp[1] == 0 && bp[2] == 0 {
			return putRes
		}
		waitSec := intArg(args, "wait_seconds", 90)
		if waitSec < 2 {
			waitSec = 2
		}
		if waitSec > 180 {
			waitSec = 180
		}
		deadline := time.Now().Add(time.Duration(waitSec) * time.Second)
		smelted := 0
		var taken []map[string]any
		timedOut := false
		for time.Now().Before(deadline) && ctx.Err() == nil {
			insp := tb.useSmeltCore(ctx, map[string]any{"op": "inspect", "x": float64(bp[0]), "y": float64(bp[1]), "z": float64(bp[2])})
			if okv, _ := insp["ok"].(bool); !okv {
				break
			}
			inCnt := slotDescCount(strArg(insp, "input"))
			outCnt := slotDescCount(strArg(insp, "output"))
			if outCnt > 0 {
				take := tb.useSmeltCore(ctx, map[string]any{"op": "take", "x": float64(bp[0]), "y": float64(bp[1]), "z": float64(bp[2])})
				if okv, _ := take["ok"].(bool); okv {
					cnt := int(numArg(take, "count", float64(outCnt)))
					if cnt <= 0 {
						cnt = outCnt
					}
					smelted += cnt
					taken = append(taken, map[string]any{"item": take["item"], "count": cnt})
					continue
				}
				break
			}
			if inCnt <= 0 {
				break
			}
			select {
			case <-ctx.Done():
				timedOut = false
			case <-time.After(800 * time.Millisecond):
			}
			if time.Now().After(deadline) {
				timedOut = true
			}
		}
		putRes["op"] = "smelt"
		putRes["auto_collected"] = true
		putRes["smelted_count"] = smelted
		if len(taken) > 0 {
			putRes["taken"] = taken
		}
		if timedOut {
			putRes["wait_timeout"] = true
			putRes["hint"] = fmt.Sprintf("熔炉自动等待 %d 秒后仍有输入未烧完；已同步取出 %d 个产物，可稍后用 task(kind=smelt) 继续。", waitSec, smelted)
		} else {
			putRes["hint"] = fmt.Sprintf("已自动装料、等待并取出熔炉产物共 %d 个。", smelted)
		}
		return putRes
	}
	return tb.useSmeltCore(ctx, args)
}

func (tb *Toolbox) useSmeltCore(ctx context.Context, args map[string]any) map[string]any {
	op := strings.ToLower(strArg(args, "op"))
	if op == "" {
		op = "inspect"
	}
	if op == "put" {
		// Internal recursive calls carry __smelt_normalized so each spec executes as a single put.
		if !boolArg(args, "__smelt_normalized", false) {
			batch := smeltBatchSpecs(args)
			if len(batch) > 0 {
				var okList []map[string]any
				var failList []map[string]any
				var lastPos any
				for _, spec := range batch {
					sub := map[string]any{"op": "put", "item": spec.Item, "__smelt_normalized": true}
					if spec.Slot != "" {
						sub["slot"] = spec.Slot
					}
					if spec.HasCount {
						sub["count"] = float64(spec.Count)
					}
					if hasXYZ(args) {
						sub["x"], sub["y"], sub["z"] = args["x"], args["y"], args["z"]
					} else if lastPos != nil {
						if p, ok := lastPos.([3]int); ok {
							sub["x"], sub["y"], sub["z"] = float64(p[0]), float64(p[1]), float64(p[2])
						}
					}
					r := tb.useSmeltCore(ctx, sub)
					if p, ok := r["pos"]; ok {
						lastPos = p
					}
					if r["ok"] == true {
						okList = append(okList, map[string]any{"item": r["item"], "count": r["count"], "slot": r["slot"]})
					} else {
						fe := map[string]any{"item": spec.Item, "reason": r["reason"]}
						if h, _ := r["hint"].(string); h != "" {
							fe["hint"] = h
						}
						failList = append(failList, fe)
						if r["reason"] == "interrupted_by_damage" {
							break
						}
					}
				}
				out := map[string]any{"ok": len(okList) > 0, "op": "put", "loaded": okList}
				if lastPos != nil {
					out["pos"] = lastPos
				}
				if len(failList) > 0 {
					out["failed"] = failList
					if len(okList) == 0 {
						out["reason"] = failList[0]["reason"]
						if h, _ := failList[0]["hint"].(string); h != "" {
							out["hint"] = h
						}
					}
				}
				return out
			}
		}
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
	hasRCON := tb.RCON != nil && tb.RCON.Password != ""
	if !hasRCON && tb.Client == nil {
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置，无法操作熔炉。"}
	}

	px, py, pz := tb.World.Pos()
	if dist3(float64(bx)+0.5, float64(by), float64(bz)+0.5, px, py, pz) > 2.5 {
		if mv := tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 2.5, 0); mv.Reason == "interrupted_by_damage" {
			return map[string]any{"ok": false, "reason": "interrupted_by_damage", "pos": [3]int{bx, by, bz}, "hint": "走近熔炉途中受到攻击，已中止。"}
		}
		px, py, pz = tb.World.Pos()
	}
	if dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz) > 4.6 {
		return map[string]any{"ok": false, "reason": "too_far", "pos": [3]int{bx, by, bz}, "hint": "走不到熔炉旁。"}
	}
	if !hasRCON {
		return tb.useSmeltProto(ctx, op, bx, by, bz, args)
	}

	winID, _ := tb.openBlockWindow(ctx, bx, by, bz)
	defer tb.closeWindow(winID)

	raw, err := tb.RCON.ExecOne(tb.dimCmd(fmt.Sprintf("data get block %d %d %d Items", bx, by, bz)))
	if err != nil {
		if tb.Client != nil {
			tb.closeWindow(winID)
			return tb.useSmeltProto(ctx, op, bx, by, bz, args)
		}
		return map[string]any{"ok": false, "op": op, "reason": "rcon_error", "error": err.Error()}
	}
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
		srcIdx := tb.findAnyPlayerSlotByKeyword(kw)
		if srcIdx < 0 {
			return map[string]any{"ok": false, "op": "put", "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s。", kw)}
		}
		tb.World.Mu.RLock()
		sl := tb.World.Inv[srcIdx]
		tb.World.Mu.RUnlock()

		stationBlk := tb.World.GetBlockName(bx, by, bz)
		if stationBlk == "" {
			stationBlk = "furnace"
		}
		fSlot := 0
		slotHint := strings.ToLower(strArg(args, "slot"))
		if slotHint == "fuel" || (slotHint == "" && isFuelItem(sl.Name) && !isVanillaSmeltableIn(stationBlk, sl.Name)) {
			fSlot = 1
		}
		if fSlot == 0 && !isVanillaSmeltableIn(stationBlk, sl.Name) {
			return map[string]any{
				"ok":      false,
				"op":      "put",
				"pos":     [3]int{bx, by, bz},
				"station": stationBlk,
				"item":    sl.Name,
				"reason":  "not_smeltable",
				"hint":    fmt.Sprintf("原版 MC 26.4.1 中 %s 不能放入 %s 烧制（高炉仅限矿石/金属装备，烟熏炉仅限食物，加燃料请传 fuel 或 slot=\"fuel\"）。", sl.Name, stationBlk),
			}
		}
		if fSlot == 1 && fuelBurnTicks(sl.Name) <= 0 {
			return map[string]any{
				"ok":     false,
				"op":     "put",
				"pos":    [3]int{bx, by, bz},
				"item":   sl.Name,
				"reason": "not_fuel",
				"hint":   fmt.Sprintf("原版 MC 26.4.1 中 %s 不可作为燃料。", sl.Name),
			}
		}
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

		maxStack := maxStackSize(sl.Name)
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
		if existingCnt+want > maxStack {
			want = maxStack - existingCnt
		}
		if want <= 0 {
			return map[string]any{"ok": false, "op": "put", "reason": "slot_full", "hint": "熔炉该槽位已满。"}
		}

		pSlotName := playerInvSlotName(srcIdx)
		var batch []string
		if existing == nil && want == int(sl.Count) {
			batch = []string{
				tb.dimCmd(fmt.Sprintf("item replace block %d %d %d container.%d from entity %s %s", bx, by, bz, fSlot, tb.Username, pSlotName)),
				fmt.Sprintf("item replace entity %s %s with air", tb.Username, pSlotName),
			}
		} else {
			rem := int(sl.Count) - want
			batch = append(batch, tb.dimCmd(fmt.Sprintf("item replace block %d %d %d container.%d with minecraft:%s %d", bx, by, bz, fSlot, sl.Name, existingCnt+want)))
			if rem == 0 {
				batch = append(batch, fmt.Sprintf("item replace entity %s %s with air", tb.Username, pSlotName))
			} else {
				batch = append(batch, fmt.Sprintf("item replace entity %s %s with minecraft:%s %d", tb.Username, pSlotName, sl.Name, rem))
			}
		}
		if _, err := tb.RCON.ExecBatch(batch); err != nil {
			return map[string]any{"ok": false, "op": "put", "reason": "rcon_error", "error": err.Error()}
		}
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
		if _, err := tb.RCON.ExecBatch([]string{
			tb.dimCmd(fmt.Sprintf("item replace entity %s %s from block %d %d %d container.2", tb.Username, pSlotName, bx, by, bz)),
			tb.dimCmd(fmt.Sprintf("item replace block %d %d %d container.2 with air", bx, by, bz)),
		}); err != nil {
			return map[string]any{"ok": false, "op": "take", "reason": "rcon_error", "error": err.Error()}
		}
		tb.syncInventoryNow()
		return map[string]any{"ok": true, "op": "take", "pos": [3]int{bx, by, bz}, "item": outItem.Name, "count": outItem.Count}

	case "clear_input", "clear":
		var inItem *containerSlot
		for i := range slots {
			if slots[i].Slot == 0 {
				inItem = &slots[i]
				break
			}
		}
		if inItem == nil || inItem.Count <= 0 {
			return map[string]any{"ok": false, "op": op, "reason": "input_empty", "pos": [3]int{bx, by, bz}, "hint": "熔炉输入槽目前为空，无需清理。"}
		}
		tb.syncInventoryNow()
		emptyP := tb.findEmptyPlayerSlot()
		if emptyP < 0 {
			return map[string]any{"ok": false, "op": op, "reason": "inventory_full", "hint": "背包已满，无法取出输入槽物品。"}
		}
		pSlotName := playerInvSlotName(emptyP)
		if _, err := tb.RCON.ExecBatch([]string{
			tb.dimCmd(fmt.Sprintf("item replace entity %s %s from block %d %d %d container.0", tb.Username, pSlotName, bx, by, bz)),
			tb.dimCmd(fmt.Sprintf("item replace block %d %d %d container.0 with air", bx, by, bz)),
		}); err != nil {
			return map[string]any{"ok": false, "op": op, "reason": "rcon_error", "error": err.Error()}
		}
		tb.syncInventoryNow()
		return map[string]any{"ok": true, "op": op, "pos": [3]int{bx, by, bz}, "item": inItem.Name, "count": inItem.Count}

	default:
		return map[string]any{"ok": false, "reason": "unknown_op:" + op, "hint": "smelt 的 op 支持 inspect / put / take / clear_input"}
	}
}
