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

type craftRecipe struct {
	Output      string
	Yield       int
	NeedsTable  bool
	Ingredients map[string]int // exact item id, "#tag" from official proto.ItemInTag, or "a|b" alternatives
	Grid        []string       // 4-slot (2x2) or 9-slot (3x3) layout for pure-protocol C2SPlayContainerClick crafting
}

var reClearedItems = regexp.MustCompile(`Removed\s+(\d+)\s+item`)

func matchesRecipeKey(itemName, key string) bool {
	for _, part := range strings.Split(key, "|") {
		if strings.HasPrefix(part, "#") {
			if proto.ItemInTag(itemName, part) {
				return true
			}
		} else if itemName == part {
			return true
		}
	}
	return false
}

// resolveCraftPlan verifies whether inv satisfies recipe*times and returns concrete (itemName -> consumeCount) map.
func resolveCraftPlan(inv map[string]int, rec craftRecipe, times int) (map[string]int, string) {
	consume := make(map[string]int)
	rem := make(map[string]int, len(inv))
	invKeys := make([]string, 0, len(inv))
	for k, v := range inv {
		rem[k] = v
		invKeys = append(invKeys, k)
	}
	sort.Strings(invKeys)

	// Process exact item keys first (sorted), then #tag/| keys (sorted) so tag matching never steals an exact item.
	var exactKeys, tagKeys []string
	for key := range rec.Ingredients {
		if !strings.HasPrefix(key, "#") && !strings.Contains(key, "|") {
			exactKeys = append(exactKeys, key)
		} else {
			tagKeys = append(tagKeys, key)
		}
	}
	sort.Strings(exactKeys)
	sort.Strings(tagKeys)

	for _, key := range exactKeys {
		need := rec.Ingredients[key] * times
		if rem[key] < need {
			return nil, fmt.Sprintf("缺少材料 %s（需要 %d，当前 %d）", key, need, rem[key])
		}
		rem[key] -= need
		consume[key] += need
	}
	for _, key := range tagKeys {
		need := rec.Ingredients[key] * times
		got := 0
		for _, itemName := range invKeys {
			avail := rem[itemName]
			if avail <= 0 || !matchesRecipeKey(itemName, key) {
				continue
			}
			take := min(avail, need-got)
			rem[itemName] -= take
			consume[itemName] += take
			got += take
			if got >= need {
				break
			}
		}
		if got < need {
			return nil, fmt.Sprintf("缺少材料 %s（需要 %d，当前 %d）", strings.TrimPrefix(key, "#"), need, got)
		}
	}
	return consume, ""
}

// diagnoseMissingIngredients ranks all candidate recipes by fewest missing ingredients
// and returns the closest recipe's full missing map + actionable Chinese hint.
func diagnoseMissingIngredients(inv map[string]int, cands []craftRecipe, times int) (map[string]int, string) {
	bestMissingCount := math.MaxInt32
	var bestMissing map[string]int
	var bestNeedsTable bool

	for _, rec := range cands {
		rem := make(map[string]int, len(inv))
		for k, v := range inv {
			rem[k] = v
		}
		missing := make(map[string]int)
		totalMiss := 0
		for key, perCraft := range rec.Ingredients {
			need := perCraft * times
			avail := 0
			if !strings.HasPrefix(key, "#") && !strings.Contains(key, "|") {
				avail = rem[key]
				rem[key] -= min(avail, need)
			} else {
				for itemName, cnt := range rem {
					if cnt > 0 && matchesRecipeKey(itemName, key) {
						take := min(cnt, need-avail)
						rem[itemName] -= take
						avail += take
						if avail >= need {
							break
						}
					}
				}
			}
			if avail < need {
				short := need - avail
				label := strings.TrimPrefix(key, "#")
				missing[label] += short
				totalMiss += short
			}
		}
		if totalMiss < bestMissingCount {
			bestMissingCount = totalMiss
			bestMissing = missing
			bestNeedsTable = rec.NeedsTable
		}
	}
	if len(bestMissing) == 0 {
		return nil, "材料不足。"
	}
	keys := make([]string, 0, len(bestMissing))
	for k := range bestMissing {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s×%d", k, bestMissing[k]))
	}
	hint := "缺少材料：" + strings.Join(parts, "、")
	if bestNeedsTable {
		hint += "（且需要工作台）"
	}
	return bestMissing, hint
}

func findMatchingRecipes(kw string) []craftRecipe {
	kw = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(kw), "minecraft:"))
	var exact, partial []craftRecipe
	for _, r := range survivalRecipes {
		if r.Output == kw {
			exact = append(exact, r)
		} else if strings.Contains(r.Output, kw) {
			partial = append(partial, r)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return partial
}

func verifyClearedCount(resp string, expected int) bool {
	m := reClearedItems.FindStringSubmatch(resp)
	if len(m) < 2 {
		return false
	}
	n, err := strconv.Atoi(m[1])
	return err == nil && n >= expected
}

func (tb *Toolbox) useCraft(ctx context.Context, args map[string]any) map[string]any {
	itemKw := strArg(args, "item")
	if itemKw == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "请指定要合成的物品名称 item。"}
	}
	times := int(numArg(args, "count", 1))
	if times < 1 {
		times = 1
	} else if times > 16 {
		times = 16
	}
	hasRCON := tb.RCON != nil && tb.RCON.Password != ""
	if !hasRCON && tb.Client == nil {
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置且协议客户端不可用，无法执行合成。"}
	}

	cands := findMatchingRecipes(itemKw)
	if len(cands) == 0 {
		return map[string]any{"ok": false, "reason": "unknown_recipe", "item": itemKw, "hint": fmt.Sprintf("暂未收录 %s 的合成配方，可用标准英文物品名（如 torch / chest / bread / iron_pickaxe）。", itemKw)}
	}

	tb.syncInventoryNow()
	inv := tb.World.InvSummary()

	var chosen *craftRecipe
	var consume map[string]int
	for i := range cands {
		plan, errMsg := resolveCraftPlan(inv, cands[i], times)
		if errMsg == "" {
			chosen = &cands[i]
			consume = plan
			break
		}
	}
	if chosen == nil {
		// Rank candidate recipes by fewest missing ingredients and compute recursive raw-material hints
		// (Voyager failedCraftFeedback + Mindcraft getDetailedCraftingPlan).
		bestMissing, bestHint := diagnoseMissingIngredients(inv, cands, times)
		out := map[string]any{
			"ok":     false,
			"reason": "missing_ingredients",
			"item":   cands[0].Output,
			"hint":   bestHint,
		}
		if len(bestMissing) > 0 {
			out["missing"] = bestMissing
		}
		return out
	}

	var tempTablePos *[3]int
	var openWinID int32
	keepTable, _ := args["_keep_table"].(bool)
	if chosen.NeedsTable {
		tables := tb.findBlocksByKeyword("crafting_table", 12, 1)
		if len(tables) == 0 && inv["crafting_table"] > 0 {
			// Auto-place a carried crafting_table nearby (including adjacent wall tops dy=+1,
			// step-downs dy=-1, and 2-block-away bridge cells) and reclaim it after crafting!
			px, py, pz := tb.World.Pos()
			bx, by, bz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
			tableOffsets := [][3]int{
				{1, 0, 0}, {-1, 0, 0}, {0, 0, 1}, {0, 0, -1},
				{1, 0, 1}, {-1, 0, -1}, {1, 0, -1}, {-1, 0, 1},
				{2, 0, 0}, {-2, 0, 0}, {0, 0, 2}, {0, 0, -2},
				{1, 1, 0}, {-1, 1, 0}, {0, 1, 1}, {0, 1, -1},
				{1, -1, 0}, {-1, -1, 0}, {0, -1, 1}, {0, -1, -1},
			}
			for _, off := range tableOffsets {
				tx, ty, tz := bx+off[0], by+off[1], bz+off[2]
				if world.IsPassable(tb.World.GetBlockName(tx, ty, tz)) && !world.IsPassable(tb.World.GetBlockName(tx, ty-1, tz)) {
					res := tb.Place(ctx, map[string]any{"item": "crafting_table", "x": float64(tx), "y": float64(ty), "z": float64(tz), "_fast": true, "_no_move": true})
					if ok, _ := res["ok"].(bool); ok {
						p := [3]int{tx, ty, tz}
						if !keepTable {
							tempTablePos = &p
						} else {
							tb.tempTablePos = &p
						}
						tables = [][3]int{p}
						break
					}
				}
			}
		}
		if len(tables) == 0 {
			return map[string]any{"ok": false, "reason": "no_crafting_table", "item": chosen.Output, "hint": "合成该物品需要工作台，附近 12 格内没有 crafting_table，背包里也没有可临时放置的 crafting_table。"}
		}
		if tempTablePos != nil {
			defer func() {
				tb.closeActiveWindow()
				_, _ = tb.digBlockAt(withForceDig(ctx), tempTablePos[0], tempTablePos[1], tempTablePos[2])
				select {
				case <-ctx.Done():
				case <-time.After(150 * time.Millisecond):
				}
				tb.collectNearbyDrops(ctx, float64(tempTablePos[0])+0.5, float64(tempTablePos[1]), float64(tempTablePos[2])+0.5, 4.0, 2, nil)
				tb.syncInventoryNow()
			}()
		}
		px, py, pz := tb.World.Pos()
		if dist3(float64(tables[0][0])+0.5, float64(tables[0][1])+0.5, float64(tables[0][2])+0.5, px, py+1.62, pz) > 4.4 {
			if mv := tb.Ctrl.Goto(ctx, float64(tables[0][0])+0.5, float64(tables[0][1]), float64(tables[0][2])+0.5, 2.5, 0); mv.Reason == "interrupted_by_damage" {
				return map[string]any{"ok": false, "reason": "interrupted_by_damage", "item": chosen.Output, "hint": "走近工作台途中受到攻击，已中止。"}
			}
		}
		px, py, pz = tb.World.Pos()
		if dist3(float64(tables[0][0])+0.5, float64(tables[0][1])+0.5, float64(tables[0][2])+0.5, px, py+1.62, pz) > 4.6 {
			return map[string]any{"ok": false, "reason": "too_far_from_table", "hint": "走不到工作台旁。"}
		}
		// Reuse already-open crafting table screen when chaining consecutive crafts!
		if winID, opened := tb.ensureBlockWindow(ctx, tables[0][0], tables[0][1], tables[0][2]); opened {
			openWinID = winID
			if !keepTable {
				defer tb.closeWindow(winID)
			}
		} else {
			return map[string]any{"ok": false, "reason": "cannot_open_table", "hint": "无法打开工作台（可能被方块挡住或距离不够）。"}
		}
	}

	if !hasRCON {
		if openWinID == 0 {
			tb.closeActiveWindow()
		}
		return tb.useCraftProto(ctx, *chosen, consume, times, openWinID)
	}

	// Execute clear commands first and verify every ingredient was actually removed before granting output.
	ingNames := make([]string, 0, len(consume))
	for ing := range consume {
		ingNames = append(ingNames, ing)
	}
	sort.Strings(ingNames)
	clearCmds := make([]string, len(ingNames))
	for i, ing := range ingNames {
		clearCmds[i] = fmt.Sprintf("clear %s minecraft:%s %d", tb.Username, ing, consume[ing])
	}
	clearRes, err := tb.RCON.ExecBatch(clearCmds)
	if err != nil {
		if tb.Client != nil {
			return tb.useCraftProto(ctx, *chosen, consume, times, openWinID)
		}
		return map[string]any{"ok": false, "reason": "rcon_error", "error": err.Error()}
	}
	for i, ing := range ingNames {
		if !verifyClearedCount(clearRes[i], consume[ing]) {
			tb.syncInventoryNow()
			return map[string]any{"ok": false, "reason": "ingredient_clear_mismatch", "item": chosen.Output, "hint": fmt.Sprintf("扣除材料 %s 失败（背包可能已变化）。", ing)}
		}
	}

	totalYield := chosen.Yield * times
	if _, err := tb.RCON.ExecOne(fmt.Sprintf("give %s minecraft:%s %d", tb.Username, chosen.Output, totalYield)); err != nil {
		return map[string]any{"ok": false, "reason": "rcon_error", "error": err.Error()}
	}
	// Return vanilla container remainders (e.g. milk_bucket -> bucket for cake, honey_bottle -> glass_bottle).
	if buckets := consume["milk_bucket"] + consume["water_bucket"] + consume["lava_bucket"]; buckets > 0 {
		_, _ = tb.RCON.ExecOne(fmt.Sprintf("give %s minecraft:bucket %d", tb.Username, buckets))
	}
	if bottles := consume["honey_bottle"]; bottles > 0 {
		_, _ = tb.RCON.ExecOne(fmt.Sprintf("give %s minecraft:glass_bottle %d", tb.Username, bottles))
	}
	tb.syncInventoryNow()

	return map[string]any{
		"ok":       true,
		"crafted":  chosen.Output,
		"count":    totalYield,
		"consumed": consume,
	}
}
