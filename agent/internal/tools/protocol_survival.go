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

func matchesItemKeyword(itemName, kw string) bool {
	return world.ItemKeywordMatches(itemName, kw)
}

// useChestProto implements chest/barrel/shulker inspect, take, and put over pure MC 26.4.1
// protocol (C2SPlayUseItemOn + S2CPlayContainerSetContent + C2SPlayContainerClick) with zero RCON.
func (tb *Toolbox) useChestProto(ctx context.Context, op string, bx, by, bz int, args map[string]any) map[string]any {
	if tb.Client == nil {
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置且协议客户端不可用，无法读写箱子。"}
	}
	// Reuse already-open chest window at (bx,by,bz) instead of closing & reopening on every call!
	winID, opened := tb.ensureBlockWindow(ctx, bx, by, bz)
	if !opened {
		return map[string]any{"ok": false, "op": op, "pos": [3]int{bx, by, bz}, "reason": "cannot_open_chest", "hint": "无法打开箱子（可能上方被实心方块挡住或距离过远）。"}
	}
	// Only close immediately if caller explicitly requested close; otherwise keep warm for follow-up take/put ops
	// (automatically closed when moving away, digging, placing, or opening another container).
	if closeAfter, _ := args["close"].(bool); closeAfter {
		defer tb.closeWindow(winID)
	}

	// Wait briefly for S2CPlayContainerSetContent to populate OpenSlots.
	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		tb.World.Mu.RLock()
		sc := tb.World.OpenSlotCount
		tb.World.Mu.RUnlock()
		if sc > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	tb.World.Mu.RLock()
	totalSlots := tb.World.OpenSlotCount
	chestSize := totalSlots - 36
	if chestSize <= 0 {
		chestSize = 27
	}
	if chestSize > len(tb.World.OpenSlots) {
		chestSize = len(tb.World.OpenSlots)
	}
	snap := make([]world.Slot, chestSize)
	copy(snap, tb.World.OpenSlots[:chestSize])
	tb.World.Mu.RUnlock()

	summarize := func(slots []world.Slot) (int, map[string]int) {
		tot := 0
		m := map[string]int{}
		for _, s := range slots {
			if s.Count > 0 && s.Name != "" {
				tot += int(s.Count)
				m[s.Name] += int(s.Count)
			}
		}
		return tot, m
	}

	recordChestMem := func() {
		if tb.WorldMem == nil {
			return
		}
		tb.World.Mu.RLock()
		curLen := chestSize
		if curLen > len(tb.World.OpenSlots) {
			curLen = len(tb.World.OpenSlots)
		}
		curSnap := make([]world.Slot, curLen)
		copy(curSnap, tb.World.OpenSlots[:curLen])
		tb.World.Mu.RUnlock()
		_, curItems := summarize(curSnap)
		tb.WorldMem.RecordChestContents(tb.World.DimName(), [3]int{bx, by, bz}, tb.World.GetBlockName(bx, by, bz), curItems)
	}

	switch op {
	case "inspect":
		tot, items := summarize(snap)
		if tb.WorldMem != nil {
			tb.WorldMem.RecordChestContents(tb.World.DimName(), [3]int{bx, by, bz}, tb.World.GetBlockName(bx, by, bz), items)
		}
		res := map[string]any{
			"ok":          true,
			"op":          "inspect",
			"pos":         [3]int{bx, by, bz},
			"doubleChest": chestSize > 27,
			"total":       tot,
			"items":       items,
		}
		if tot == 0 {
			res["hint"] = "箱子是空的。"
		}
		return res

	case "take":
		reqs := parseChestTransferReqs(args, 64)
		if len(reqs) == 0 {
			return map[string]any{"ok": false, "op": "take", "reason": "missing_item", "hint": "请指定要取出的物品 item（或批量 items）。"}
		}
		var transferred []map[string]any
		var failed []map[string]any
		for _, req := range reqs {
			rem := req.Count
			moved := 0
			lastName := ""
			tb.World.Mu.RLock()
			curSlots := make([]world.Slot, chestSize)
			copy(curSlots, tb.World.OpenSlots[:chestSize])
			tb.World.Mu.RUnlock()

			hasExact := false
			for _, s := range curSlots {
				if s.Count > 0 && normalizeItemKeyword(s.Name) == normalizeItemKeyword(req.Item) {
					hasExact = true
					break
				}
			}

			for i := 0; i < len(curSlots) && rem > 0; i++ {
				s := curSlots[i]
				if s.Count <= 0 {
					continue
				}
				if hasExact {
					if normalizeItemKeyword(s.Name) != normalizeItemKeyword(req.Item) {
						continue
					}
				} else if !matchesItemKeyword(s.Name, req.Item) {
					continue
				}
				lastName = s.Name
				beforeTotal := tb.World.InvSummary()[s.Name]
				tb.clickContainerSlot(winID, int16(i), 0, clickModeQuickMove)
				// Closed-loop verification: confirm item actually entered player inventory!
				realDelta := 0
				dl := time.Now().Add(240 * time.Millisecond)
				for time.Now().Before(dl) {
					if d := tb.World.InvSummary()[s.Name] - beforeTotal; d > 0 {
						realDelta = d
						break
					}
					time.Sleep(15 * time.Millisecond)
				}
				if realDelta <= 0 {
					continue
				}
				moved += realDelta
				rem -= realDelta
			}
			if moved > 0 {
				transferred = append(transferred, map[string]any{"item": lastName, "count": moved})
			} else {
				failed = append(failed, map[string]any{"item": req.Item, "reason": "item_not_in_chest_or_inv_full"})
			}
		}
		out := map[string]any{"ok": len(transferred) > 0, "op": "take", "pos": [3]int{bx, by, bz}}
		if len(transferred) > 0 {
			recordChestMem()
			out["transferred"] = transferred
		}
		if len(failed) > 0 {
			out["failed"] = failed
		}
		if len(transferred) == 0 {
			out["reason"] = "item_not_in_chest"
			out["hint"] = "箱子里没有匹配的物品（或背包已满，未能实际取出）。"
		}
		return out

	case "put":
		reqs := parseChestTransferReqs(args, 64)
		if len(reqs) == 0 {
			return map[string]any{"ok": false, "op": "put", "reason": "missing_item", "hint": "请指定要存入的物品 item（或批量 items）。"}
		}
		var transferred []map[string]any
		var failed []map[string]any
		chestAppearsFull := false
		for _, req := range reqs {
			rem := req.Count
			moved := 0
			lastName := ""
			attempted := 0
			tb.World.Mu.RLock()
			var pInv [46]world.Slot
			pInv = tb.World.Inv
			tb.World.Mu.RUnlock()

			hasExact := false
			for invIdx := 9; invIdx <= 44; invIdx++ {
				s := pInv[invIdx]
				if s.Count > 0 && normalizeItemKeyword(s.Name) == normalizeItemKeyword(req.Item) {
					hasExact = true
					break
				}
			}

			// Player inventory slots 9..44 map to open-container slots [chestSize .. chestSize+35].
			for invIdx := 9; invIdx <= 44 && rem > 0; invIdx++ {
				s := pInv[invIdx]
				if s.Count <= 0 {
					continue
				}
				if hasExact {
					if normalizeItemKeyword(s.Name) != normalizeItemKeyword(req.Item) {
						continue
					}
				} else if !matchesItemKeyword(s.Name, req.Item) {
					continue
				}
				lastName = s.Name
				attempted++
				beforeSlotCnt := s.Count
				winSlot := int16(chestSize + (invIdx - 9))
				tb.clickContainerSlot(winID, winSlot, 0, clickModeQuickMove)
				// Closed-loop postcondition check: measure ACTUAL items removed from player's slot!
				realPut := 0
				dl := time.Now().Add(240 * time.Millisecond)
				for time.Now().Before(dl) {
					tb.World.Mu.RLock()
					curSl := tb.World.Inv[invIdx]
					tb.World.Mu.RUnlock()
					if curSl.Name != s.Name {
						realPut = int(beforeSlotCnt)
						break
					}
					if curSl.Count < beforeSlotCnt {
						realPut = int(beforeSlotCnt - curSl.Count)
						break
					}
					time.Sleep(15 * time.Millisecond)
				}
				if realPut <= 0 {
					chestAppearsFull = true
					break // Chest refused this stack -> stop spamming clicks on a full chest!
				}
				moved += realPut
				rem -= realPut
			}
			if moved > 0 {
				transferred = append(transferred, map[string]any{"item": lastName, "count": moved})
			} else if attempted > 0 && chestAppearsFull {
				failed = append(failed, map[string]any{"item": req.Item, "reason": "chest_full"})
			} else {
				failed = append(failed, map[string]any{"item": req.Item, "reason": "no_item"})
			}
		}
		out := map[string]any{"ok": len(transferred) > 0, "op": "put", "pos": [3]int{bx, by, bz}}
		if len(transferred) > 0 {
			recordChestMem()
			out["transferred"] = transferred
		}
		if len(failed) > 0 {
			out["failed"] = failed
		}
		if len(transferred) == 0 {
			if chestAppearsFull {
				tb.MarkChestFull([3]int{bx, by, bz})
				out["reason"] = "chest_full"
				out["hint"] = "箱子已满，实际存入 0 件物品；请换其他箱子、新造箱子或丢弃低权重多余石材。"
			} else {
				out["reason"] = "no_item"
				out["hint"] = "背包里没有匹配的可存入物品。"
			}
		}
		return out

	default:
		return map[string]any{"ok": false, "op": op, "reason": "invalid_op", "hint": "箱子操作 op 仅支持 inspect / take / put。"}
	}
}

type chestTransferReq struct {
	Item  string
	Count int
}

func parseChestTransferReqs(args map[string]any, defaultCount int) []chestTransferReq {
	var reqs []chestTransferReq
	if rawList, ok := args["items"].([]any); ok && len(rawList) > 0 {
		for _, elem := range rawList {
			switch v := elem.(type) {
			case string:
				if kw := strings.ToLower(strings.TrimSpace(v)); kw != "" {
					reqs = append(reqs, chestTransferReq{Item: kw, Count: defaultCount})
				}
			case map[string]any:
				if kw := strings.ToLower(strings.TrimSpace(strArg(v, "item"))); kw != "" {
					cnt := int(numArg(v, "count", float64(defaultCount)))
					if cnt <= 0 {
						cnt = defaultCount
					}
					reqs = append(reqs, chestTransferReq{Item: kw, Count: cnt})
				}
			}
		}
		return reqs
	}
	if kw := strings.ToLower(strings.TrimSpace(strArg(args, "item"))); kw != "" {
		cnt := int(numArg(args, "count", float64(defaultCount)))
		if cnt <= 0 {
			cnt = defaultCount
		}
		reqs = append(reqs, chestTransferReq{Item: kw, Count: cnt})
	}
	return reqs
}

// isVanillaSmeltable returns true if item is a valid vanilla Minecraft 26.4.1 smelting/cooking input
// in any furnace-family workstation (backed 100% by codegen proto/smelting_gen.go from official JAR).
func isVanillaSmeltable(item string) bool {
	return proto.IsSmeltableAny(item)
}

// isVanillaSmeltableIn returns true if item is a valid vanilla MC 26.4.1 input for the specific station
// ("furnace", "blast_furnace", "smoker", "campfire", "soul_campfire").
func isVanillaSmeltableIn(station, item string) bool {
	return proto.CanSmeltIn(station, item)
}

// useSmeltProto implements furnace/blast_furnace/smoker inspect, put, take, and clear_input over pure MC 26.4.1
// protocol (slots 0=input, 1=fuel, 2=output, 3..38=player inv 9..44) with zero RCON.
func (tb *Toolbox) useSmeltProto(ctx context.Context, op string, bx, by, bz int, args map[string]any) map[string]any {
	if tb.Client == nil {
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置且协议客户端不可用，无法操作熔炉。"}
	}
	winID, opened := tb.ensureBlockWindow(ctx, bx, by, bz)
	if !opened {
		return map[string]any{"ok": false, "op": op, "pos": [3]int{bx, by, bz}, "reason": "cannot_open_furnace", "hint": "无法打开熔炉（可能被遮挡或距离过远）。"}
	}
	defer tb.closeWindow(winID)

	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		tb.World.Mu.RLock()
		sc := tb.World.OpenSlotCount
		tb.World.Mu.RUnlock()
		if sc > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	readSlotDesc := func(idx int) string {
		tb.World.Mu.RLock()
		defer tb.World.Mu.RUnlock()
		if idx < 0 || idx >= len(tb.World.OpenSlots) {
			return ""
		}
		s := tb.World.OpenSlots[idx]
		if s.Count <= 0 || s.Name == "" {
			return ""
		}
		return fmt.Sprintf("%s×%d", s.Name, s.Count)
	}

	// Furnace container-data properties: 0 litTime, 1 litDuration, 2 cookingProgress, 3 cookingTotalTime.
	waitTimingProps := func() {
		deadline := time.Now().Add(180 * time.Millisecond)
		for time.Now().Before(deadline) {
			tb.World.Mu.RLock()
			hasInput := len(tb.World.OpenSlots) > 0 && tb.World.OpenSlots[0].Count > 0
			_, hasTotal := tb.World.OpenWindowProps[3]
			tb.World.Mu.RUnlock()
			if !hasInput || hasTotal {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	readTiming := func() map[string]any {
		tb.World.Mu.RLock()
		var inCnt int
		inName := ""
		if len(tb.World.OpenSlots) > 0 {
			if sl := tb.World.OpenSlots[0]; sl.Count > 0 && sl.Name != "" {
				inCnt = int(sl.Count)
				inName = sl.Name
			}
		}
		prog, total := 0, 0
		if tb.World.OpenWindowProps != nil {
			prog = int(tb.World.OpenWindowProps[2])
			total = int(tb.World.OpenWindowProps[3])
		}
		tb.World.Mu.RUnlock()
		out := map[string]any{}
		if inCnt > 0 {
			out["input_items"] = inCnt
			if inName != "" {
				out["smelting_item"] = inName
			}
			if total > 0 {
				if prog < 0 {
					prog = 0
				}
				if prog > total {
					prog = total
				}
				remTicks := (inCnt-1)*total + (total - prog)
				out["cook_progress_ticks"] = prog
				out["cook_total_ticks"] = total
				out["eta_seconds"] = int(math.Round(float64(remTicks) / 20.0))
			}
		}
		return out
	}

	switch op {
	case "inspect":
		waitTimingProps()
		out := map[string]any{
			"ok":     true,
			"op":     "inspect",
			"pos":    [3]int{bx, by, bz},
			"input":  readSlotDesc(0),
			"fuel":   readSlotDesc(1),
			"output": readSlotDesc(2),
		}
		for k, v := range readTiming() {
			out[k] = v
		}
		return out

	case "clear_input", "clear":
		tb.World.Mu.RLock()
		var inSlot, outSlot world.Slot
		if len(tb.World.OpenSlots) > 0 {
			inSlot = tb.World.OpenSlots[0]
		}
		if len(tb.World.OpenSlots) > 2 {
			outSlot = tb.World.OpenSlots[2]
		}
		tb.World.Mu.RUnlock()
		var cleared []map[string]any
		if inSlot.Count > 0 && inSlot.Name != "" {
			tb.clickContainerSlot(winID, 0, 0, clickModeQuickMove)
			time.Sleep(100 * time.Millisecond)
			cleared = append(cleared, map[string]any{"slot": "input", "item": inSlot.Name, "count": int(inSlot.Count)})
		}
		if op == "clear" && outSlot.Count > 0 && outSlot.Name != "" {
			tb.clickContainerSlot(winID, 2, 0, clickModeQuickMove)
			time.Sleep(100 * time.Millisecond)
			cleared = append(cleared, map[string]any{"slot": "output", "item": outSlot.Name, "count": int(outSlot.Count)})
		}
		if len(cleared) == 0 {
			return map[string]any{"ok": false, "op": op, "pos": [3]int{bx, by, bz}, "reason": "input_empty", "hint": "熔炉输入槽目前为空，无需清理。"}
		}
		return map[string]any{
			"ok":      true,
			"op":      op,
			"pos":     [3]int{bx, by, bz},
			"cleared": cleared,
		}

	case "take":
		tb.World.Mu.RLock()
		var outSlot world.Slot
		if len(tb.World.OpenSlots) > 2 {
			outSlot = tb.World.OpenSlots[2]
		}
		tb.World.Mu.RUnlock()
		if (outSlot.Count <= 0 || outSlot.Name == "") && boolArg(args, "wait", false) {
			maxWait := time.Duration(intArg(args, "wait_seconds", 30)) * time.Second
			if maxWait < 2*time.Second {
				maxWait = 2 * time.Second
			}
			if maxWait > 90*time.Second {
				maxWait = 90 * time.Second
			}
			waitEnd := time.Now().Add(maxWait)
			for time.Now().Before(waitEnd) && ctx.Err() == nil {
				time.Sleep(250 * time.Millisecond)
				tb.World.Mu.RLock()
				if len(tb.World.OpenSlots) > 2 {
					outSlot = tb.World.OpenSlots[2]
				}
				var inSlot world.Slot
				if len(tb.World.OpenSlots) > 0 {
					inSlot = tb.World.OpenSlots[0]
				}
				tb.World.Mu.RUnlock()
				if (outSlot.Count > 0 && outSlot.Name != "") || inSlot.Count <= 0 {
					break
				}
			}
		}
		if outSlot.Count <= 0 || outSlot.Name == "" {
			return map[string]any{"ok": false, "op": "take", "pos": [3]int{bx, by, bz}, "reason": "no_output", "hint": "熔炉产物槽目前为空。"}
		}
		tb.clickContainerSlot(winID, 2, 0, clickModeQuickMove)
		waitTimingProps()
		out := map[string]any{
			"ok":    true,
			"op":    "take",
			"pos":   [3]int{bx, by, bz},
			"item":  outSlot.Name,
			"count": int(outSlot.Count),
		}
		for k, v := range readTiming() {
			out[k] = v
		}
		if _, ok := out["eta_seconds"]; ok {
			out["timer_suggestion_seconds"] = int(out["eta_seconds"].(int)) + 2
		}
		return out

	case "put":
		itemKw := strings.ToLower(strings.TrimSpace(strArg(args, "item")))
		fuelKw := strings.ToLower(strings.TrimSpace(strArg(args, "fuel")))
		slotArg := strings.ToLower(strings.TrimSpace(strArg(args, "slot")))
		if itemKw == "" && fuelKw == "" {
			return map[string]any{"ok": false, "op": "put", "reason": "missing_item", "hint": "请指定要放入熔炉的物品 item 或燃料 fuel。"}
		}
		stationBlk := tb.World.GetBlockName(bx, by, bz)
		if stationBlk == "" {
			stationBlk = "furnace"
		}

		// Pre-validate input & fuel against MC 26.4.1 official station recipe & fuel tables.
		targetItemSlot := int16(0)
		if slotArg == "fuel" {
			targetItemSlot = 1
		}
		tb.World.Mu.RLock()
		var pSlots [36]world.Slot
		if len(tb.World.OpenSlots) >= 39 {
			copy(pSlots[:], tb.World.OpenSlots[3:39])
		} else {
			copy(pSlots[:], tb.World.Inv[9:45])
		}
		var curInSlot world.Slot
		if len(tb.World.OpenSlots) > 0 {
			curInSlot = tb.World.OpenSlots[0]
		}
		tb.World.Mu.RUnlock()

		findMatchingInv := func(kw string) (string, int) {
			if kw == "" {
				return "", 0
			}
			for i := 0; i < 36; i++ {
				if pSlots[i].Count > 0 && matchesItemKeyword(pSlots[i].Name, kw) {
					return pSlots[i].Name, int(pSlots[i].Count)
				}
			}
			return "", 0
		}

		var fuelTip string
		if itemKw != "" && targetItemSlot == 0 {
			matchedName, _ := findMatchingInv(itemKw)
			if matchedName != "" {
				if slotArg == "" && isFuelItem(matchedName) && !isVanillaSmeltableIn(stationBlk, matchedName) {
					targetItemSlot = 1
				} else if !isVanillaSmeltableIn(stationBlk, matchedName) {
					hint := fmt.Sprintf("原版 MC 26.4.1 中 %s 不能放入 %s 烧制。", matchedName, stationBlk)
					if isVanillaSmeltable(matchedName) {
						hint += "该物品只能在匹配的炉灶烧制（高炉 blast_furnace 仅限矿石/金属装备，烟熏炉 smoker 仅限食物，普通熔炉 furnace 支持全品类）。"
					} else {
						hint += "加燃料请传 fuel 或 slot=\"fuel\"。"
					}
					return map[string]any{
						"ok":      false,
						"op":      "put",
						"pos":     [3]int{bx, by, bz},
						"station": stationBlk,
						"item":    matchedName,
						"reason":  "not_smeltable",
						"hint":    hint,
					}
				}
			}
		}

		// Validate fuel item against official FuelBurnTicks (blocks non-flammable Nether wood & guards lava_bucket waste).
		checkFuel := func(kw string, plannedInputCount int) map[string]any {
			matchedFuel, _ := findMatchingInv(kw)
			if matchedFuel == "" {
				return nil
			}
			bt := fuelBurnTicks(matchedFuel)
			if bt <= 0 {
				return map[string]any{
					"ok":     false,
					"op":     "put",
					"pos":    [3]int{bx, by, bz},
					"item":   matchedFuel,
					"reason": "not_fuel",
					"hint":   fmt.Sprintf("原版 MC 26.4.1 中 %s 不可作为燃料（下界绯红/诡异木燃烧时间为 0）。请使用煤炭/木炭/主世界木板/干海带块等合法燃料。", matchedFuel),
				}
			}
			if matchedFuel == "lava_bucket" && plannedInputCount > 0 && plannedInputCount < 32 {
				// Only block lava_bucket waste if player carries another cheaper fuel!
				for i := 0; i < 36; i++ {
					if pSlots[i].Count > 0 && pSlots[i].Name != "lava_bucket" && fuelBurnTicks(pSlots[i].Name) > 0 {
						return map[string]any{
							"ok":     false,
							"op":     "put",
							"pos":    [3]int{bx, by, bz},
							"item":   matchedFuel,
							"reason": "fuel_waste_guard",
							"hint":   fmt.Sprintf("岩浆桶可烧 100 件物品，当前仅烧约 %d 件且背包有其他燃料（如 %s），已拦截防止浪费 70%%+ 火力。", plannedInputCount, pSlots[i].Name),
						}
					}
				}
			}
			if proto.BlockHasTag(matchedFuel, proto.BlockTagLog) {
				fuelTip = "提示：1 个原木仅烧 1.5 件，先合成为 4 块木板可烧 6 件（热值翻 4 倍）。"
			}
			return nil
		}

		plannedInputCnt := int(curInSlot.Count)
		if itemKw != "" && targetItemSlot == 0 {
			if _, cnt := findMatchingInv(itemKw); cnt > 0 {
				want := int(numArg(args, "count", float64(cnt)))
				if want > 0 && want < cnt {
					cnt = want
				}
				plannedInputCnt += cnt
			}
		}
		if targetItemSlot == 1 && itemKw != "" {
			if errResp := checkFuel(itemKw, plannedInputCnt); errResp != nil {
				return errResp
			}
		}
		if fuelKw != "" {
			if errResp := checkFuel(fuelKw, plannedInputCnt); errResp != nil {
				return errResp
			}
		}

		// Auto-eject any non-smeltable junk stuck in furnace slot 0 before loading a valid smeltable item.
		if itemKw != "" && targetItemSlot == 0 {
			if curInSlot.Count > 0 && curInSlot.Name != "" && !isVanillaSmeltableIn(stationBlk, curInSlot.Name) {
				tb.clickContainerSlot(winID, 0, 0, clickModeQuickMove)
				time.Sleep(100 * time.Millisecond)
			}
		}

		placeIntoFurnace := func(kw string, targetSlot int16, wantCount int) (string, int) {
			if kw == "" {
				return "", 0
			}
			// Read live player slots directly from open furnace window (slots 3..38) so indices always match server.
			tb.World.Mu.RLock()
			var pSlots [36]world.Slot
			if len(tb.World.OpenSlots) >= 39 {
				copy(pSlots[:], tb.World.OpenSlots[3:39])
			} else {
				copy(pSlots[:], tb.World.Inv[9:45])
			}
			beforeTarget := world.Slot{}
			if int(targetSlot) < len(tb.World.OpenSlots) {
				beforeTarget = tb.World.OpenSlots[targetSlot]
			}
			tb.World.Mu.RUnlock()

			for i := 0; i < 36; i++ {
				s := pSlots[i]
				if s.Count <= 0 || !matchesItemKeyword(s.Name, kw) {
					continue
				}
				winSlot := int16(3 + i)
				// Prefer atomic Shift-click (clickModeQuickMove) for full stack transfers so cursor stays empty.
				if wantCount <= 0 || wantCount >= int(s.Count) {
					tb.clickContainerSlot(winID, winSlot, 0, clickModeQuickMove)
				} else {
					tb.clickContainerSlot(winID, winSlot, 0, clickModePickup)
					for k := 0; k < wantCount; k++ {
						tb.clickContainerSlot(winID, targetSlot, 1, clickModePickup)
					}
					tb.clickContainerSlot(winID, winSlot, 0, clickModePickup)
				}
				time.Sleep(100 * time.Millisecond)
				tb.World.Mu.RLock()
				afterTarget := world.Slot{}
				if int(targetSlot) < len(tb.World.OpenSlots) {
					afterTarget = tb.World.OpenSlots[targetSlot]
				}
				afterSrc := world.Slot{}
				if int(winSlot) < len(tb.World.OpenSlots) {
					afterSrc = tb.World.OpenSlots[winSlot]
				}
				tb.World.Mu.RUnlock()

				delta := int(afterTarget.Count) - int(beforeTarget.Count)
				if delta <= 0 && afterSrc.Count < s.Count {
					delta = int(s.Count) - int(afterSrc.Count)
				}
				if delta > 0 {
					return s.Name, delta
				}
				// If quick-move didn't place into targetSlot (e.g. slot occupied), try explicit pickup->place once.
				if wantCount <= 0 || wantCount >= int(s.Count) {
					tb.clickContainerSlot(winID, winSlot, 0, clickModePickup)
					tb.clickContainerSlot(winID, targetSlot, 0, clickModePickup)
					time.Sleep(100 * time.Millisecond)
					tb.World.Mu.RLock()
					if int(targetSlot) < len(tb.World.OpenSlots) {
						afterTarget = tb.World.OpenSlots[targetSlot]
					}
					tb.World.Mu.RUnlock()
					if int(afterTarget.Count) > int(beforeTarget.Count) {
						return s.Name, int(afterTarget.Count) - int(beforeTarget.Count)
					}
				}
			}
			return "", 0
		}

		var loaded []map[string]any
		wantCnt := int(numArg(args, "count", 0))
		if itemKw != "" {
			if name, cnt := placeIntoFurnace(itemKw, targetItemSlot, wantCnt); cnt > 0 {
				loaded = append(loaded, map[string]any{"slot": targetItemSlot, "item": name, "count": cnt})
			}
		}
		if fuelKw != "" {
			fuelCnt := int(numArg(args, "fuel_count", 0))
			if name, cnt := placeIntoFurnace(fuelKw, 1, fuelCnt); cnt > 0 {
				loaded = append(loaded, map[string]any{"slot": 1, "item": name, "count": cnt})
			}
		}
		if len(loaded) == 0 {
			return map[string]any{"ok": false, "op": "put", "pos": [3]int{bx, by, bz}, "reason": "no_item", "hint": "背包里没有匹配的可放入材料/燃料。"}
		}
		out := map[string]any{
			"ok":      true,
			"op":      "put",
			"pos":     [3]int{bx, by, bz},
			"station": stationBlk,
			"loaded":  loaded,
		}
		if fuelTip != "" {
			out["tip"] = fuelTip
		}
		waitTimingProps()
		for k, v := range readTiming() {
			out[k] = v
		}
		if _, ok := out["eta_seconds"]; ok {
			out["timer_suggestion_seconds"] = int(out["eta_seconds"].(int)) + 2
		}
		return out

	default:
		return map[string]any{"ok": false, "op": op, "reason": "invalid_op", "hint": "熔炉操作 op 仅支持 inspect / put / take / clear_input。"}
	}
}

// useTradeProto implements villager/wandering_trader list and buy over pure MC 26.4.1 protocol
// (C2SPlayInteract + S2CPlayMerchantOffers + C2SPlaySelectTrade + C2SPlayContainerClick).
func (tb *Toolbox) useTradeProto(ctx context.Context, v *world.Entity, op string, args map[string]any) map[string]any {
	if tb.Client == nil {
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置且协议客户端不可用，无法执行村民交易。"}
	}
	tb.World.Mu.Lock()
	tb.World.OpenWindowID = 0
	tb.World.MerchantOffers = nil
	tb.World.Mu.Unlock()

	// Interact with villager entity (hand=0, action=0=INTERACT).
	_ = tb.Client.WritePacket(pk.Marshal(
		proto.C2SPlayInteract,
		pk.VarInt(v.ID),
		pk.VarInt(0), // INTERACT
		pk.VarInt(0), // main hand
		pk.Boolean(false),
	))

	var winID int32
	deadline := time.Now().Add(900 * time.Millisecond)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return map[string]any{"ok": false, "reason": "cancelled"}
		}
		tb.World.Mu.RLock()
		wid := tb.World.OpenWindowID
		hasOffers := len(tb.World.MerchantOffers) > 0
		tb.World.Mu.RUnlock()
		if wid != 0 {
			winID = wid
			if hasOffers {
				break
			}
		}
		time.Sleep(35 * time.Millisecond)
	}
	if winID == 0 {
		return map[string]any{
			"ok":          false,
			"reason":      "cannot_open_trade",
			"villagerPos": [3]int{int(math.Round(v.X)), int(math.Round(v.Y)), int(math.Round(v.Z))},
			"hint":        "无法打开村民交易界面（可能是无业/幼年村民或距离不够）。",
		}
	}
	defer tb.closeWindow(winID)

	tb.World.Mu.RLock()
	offers := append([]world.MerchantOffer(nil), tb.World.MerchantOffers...)
	tb.World.Mu.RUnlock()
	if len(offers) == 0 {
		return map[string]any{
			"ok":          false,
			"reason":      "no_trades",
			"villagerPos": [3]int{int(math.Round(v.X)), int(math.Round(v.Y)), int(math.Round(v.Z))},
			"hint":        "这个村民目前没有可交易的配方。",
		}
	}

	if op == "list" {
		list := make([]map[string]any, 0, len(offers))
		for _, o := range offers {
			effA := o.BuyACount + o.SpecialPriceDiff
			if effA < 1 {
				effA = 1
			}
			entry := map[string]any{
				"index":     o.Index,
				"buy":       fmt.Sprintf("%s×%d", o.BuyA, effA),
				"sell":      fmt.Sprintf("%s×%d", o.Sell, o.SellCount),
				"remaining": o.MaxUses - o.Uses,
			}
			if o.BuyB != "" && o.BuyBCount > 0 {
				entry["buy2"] = fmt.Sprintf("%s×%d", o.BuyB, o.BuyBCount)
			}
			list = append(list, entry)
		}
		return map[string]any{
			"ok":          true,
			"op":          "list",
			"villagerPos": [3]int{int(math.Round(v.X)), int(math.Round(v.Y)), int(math.Round(v.Z))},
			"trades":      list,
		}
	}
	if op != "buy" {
		return map[string]any{"ok": false, "op": op, "reason": "invalid_op", "hint": "村民交易 op 仅支持 list 或 buy。"}
	}

	wantIdx := int(numArg(args, "trade_index", -1))
	wantItem := strings.ToLower(strings.TrimSpace(strArg(args, "item")))
	times := int(numArg(args, "count", 1))
	if times < 1 {
		times = 1
	} else if times > 16 {
		times = 16
	}

	var chosen *world.MerchantOffer
	if wantIdx >= 0 && wantIdx < len(offers) {
		chosen = &offers[wantIdx]
	} else if wantItem != "" {
		for i := range offers {
			if matchesItemKeyword(offers[i].Sell, wantItem) && !offers[i].OutOfStock && offers[i].Uses < offers[i].MaxUses {
				chosen = &offers[i]
				break
			}
		}
	}
	if chosen == nil {
		return map[string]any{"ok": false, "op": "buy", "reason": "trade_not_found", "hint": "未找到匹配的可用村民交易，请先 op=list 查看索引。"}
	}

	// Select trade via C2SPlaySelectTrade (server auto-populates merchant slots 0 & 1 from player inv).
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlaySelectTrade, pk.VarInt(chosen.Index)))
	time.Sleep(120 * time.Millisecond)

	bought := 0
	for k := 0; k < times; k++ {
		tb.clickContainerSlot(winID, 2, 0, clickModeQuickMove)
		bought++
	}
	return map[string]any{
		"ok":     true,
		"op":     "buy",
		"index":  chosen.Index,
		"bought": chosen.Sell,
		"count":  chosen.SellCount * bought,
	}
}

// useCraftProto executes any 2x2 (window 0) or 3x3 (crafting_table openWinID) recipe over pure
// MC 26.4.1 C2SPlayContainerClick with zero RCON dependency.
func (tb *Toolbox) useCraftProto(ctx context.Context, rec craftRecipe, consume map[string]int, times int, openWinID int32) map[string]any {
	if tb.Client == nil {
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置且协议客户端不可用，无法执行合成。"}
	}
	if len(rec.Grid) == 0 {
		return map[string]any{"ok": false, "reason": "missing_grid", "item": rec.Output, "hint": "该配方暂不支持纯协议网格合成。"}
	}

	winID := int32(0)
	invBase := 9 // Player window 0: crafting grid 1..4, output 0, player inv 9..44
	if rec.NeedsTable {
		winID = openWinID
		invBase = 10 // Crafting table window: crafting grid 1..9, output 0, player inv 10..45
		// Wait for S2CPlayContainerSetContent to deliver fresh crafting table stateID & OpenSlots!
		deadline := time.Now().Add(400 * time.Millisecond)
		for time.Now().Before(deadline) {
			tb.World.Mu.RLock()
			sc := tb.World.OpenSlotCount
			tb.World.Mu.RUnlock()
			if sc >= 46 {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	readCraftInv := func() [36]world.Slot {
		tb.World.Mu.RLock()
		defer tb.World.Mu.RUnlock()
		var out [36]world.Slot
		if winID > 0 && len(tb.World.OpenSlots) >= invBase+36 {
			copy(out[:], tb.World.OpenSlots[invBase:invBase+36])
		} else {
			copy(out[:], tb.World.Inv[9:45])
		}
		return out
	}
	countItemInSlots := func(slots [36]world.Slot, name string) int {
		tot := 0
		for _, s := range slots {
			if s.Count > 0 && s.Name == name {
				tot += int(s.Count)
			}
		}
		return tot
	}

	beforeCount := countItemInSlots(readCraftInv(), rec.Output)

	// Keep the actual grid placement aligned with resolveCraftPlan's concrete `consume` assignment,
	// so #tag / a|b variants with multiple matching stacks consume exactly what is reported.
	remaining := make(map[string]int, len(consume))
	for k, v := range consume {
		remaining[k] = v
	}

	// Place `times` items into each required grid slot (1..4 or 1..9) from live window slots.
	for cellIdx, key := range rec.Grid {
		if key == "" {
			continue
		}
		if ctx.Err() != nil {
			return map[string]any{"ok": false, "reason": "cancelled"}
		}
		gridSlot := int16(cellIdx + 1)
		need := times

		for need > 0 {
			liveSlots := readCraftInv()
			srcIdx := -1
			srcCount := 0
			for i := 0; i < 36; i++ {
				s := liveSlots[i]
				if s.Count > 0 && matchesRecipeKey(s.Name, key) && remaining[s.Name] > 0 {
					srcIdx = i
					srcCount = int(s.Count)
					break
				}
			}
			if srcIdx < 0 {
				return map[string]any{"ok": false, "reason": "missing_ingredients", "item": rec.Output, "hint": fmt.Sprintf("背包中缺少配方材料 %s。", key)}
			}
			picked := liveSlots[srcIdx].Name
			winSlot := int16(invBase + srcIdx)
			tb.clickContainerSlot(winID, winSlot, 0, clickModePickup)
			drop := need
			if rem := remaining[picked]; drop > rem {
				drop = rem
			}
			if drop > srcCount {
				drop = srcCount
			}
			if drop <= 0 {
				return map[string]any{"ok": false, "reason": "missing_ingredients", "item": rec.Output, "hint": fmt.Sprintf("背包中缺少配方材料 %s。", key)}
			}
			remaining[picked] -= drop
			for k := 0; k < drop; k++ {
				tb.clickContainerSlot(winID, gridSlot, 1, clickModePickup)
			}
			if drop < srcCount {
				// Return remaining carried stack back to its source slot.
				tb.clickContainerSlot(winID, winSlot, 0, clickModePickup)
			}
			need -= drop
		}
	}

	// Shift-click output slot 0 to craft all `times` items into player inventory.
	time.Sleep(100 * time.Millisecond)
	tb.clickContainerSlot(winID, 0, 0, clickModeQuickMove)

	// Wait briefly for server to sync crafted output into inventory.
	afterCount := beforeCount
	waitEnd := time.Now().Add(320 * time.Millisecond)
	for time.Now().Before(waitEnd) {
		afterCount = countItemInSlots(readCraftInv(), rec.Output)
		if afterCount > beforeCount {
			break
		}
		time.Sleep(35 * time.Millisecond)
	}

	// Return any leftover items in 2x2 grid (window 0 has no close-auto-return on server!).
	if winID == 0 {
		for cellIdx, key := range rec.Grid {
			if key == "" {
				continue
			}
			tb.clickContainerSlot(0, int16(cellIdx+1), 0, clickModeQuickMove)
		}
	}

	gained := afterCount - beforeCount
	if gained <= 0 {
		return map[string]any{
			"ok":      false,
			"reason":  "craft_not_confirmed",
			"crafted": rec.Output,
			"hint":    fmt.Sprintf("服务端未确认生成 %s（可能是背包已满或工作台窗口状态未就绪，请先留出空位或重试）。", rec.Output),
		}
	}
	return map[string]any{
		"ok":       true,
		"crafted":  rec.Output,
		"count":    gained,
		"consumed": consume,
	}
}
