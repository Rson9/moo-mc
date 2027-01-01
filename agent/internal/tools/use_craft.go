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
// Real synthesis recipes are preferred over dye/recolor variants; union alternatives are rendered readably.
func diagnoseMissingIngredients(inv map[string]int, cands []craftRecipe, times int) (map[string]int, string) {
	bestScore := math.MaxInt32
	var bestMissing map[string]int
	bestOutput := ""

	for _, rec := range cands {
		rem := make(map[string]int, len(inv))
		for k, v := range inv {
			rem[k] = v
		}
		missing := make(map[string]int)
		totalMiss := 0

		// Deterministic order: exact item keys first, then #tag / a|b alternative keys.
		var exactKeys, altKeys []string
		for key := range rec.Ingredients {
			if !strings.HasPrefix(key, "#") && !strings.Contains(key, "|") {
				exactKeys = append(exactKeys, key)
			} else {
				altKeys = append(altKeys, key)
			}
		}
		sort.Strings(exactKeys)
		sort.Strings(altKeys)
		keys := append(exactKeys, altKeys...)

		for _, key := range keys {
			need := rec.Ingredients[key] * times
			avail := 0
			if !strings.HasPrefix(key, "#") && !strings.Contains(key, "|") {
				take := min(rem[key], need)
				rem[key] -= take
				avail = take
			} else {
				names := make([]string, 0, len(rem))
				for name := range rem {
					names = append(names, name)
				}
				sort.Strings(names)
				for _, name := range names {
					cnt := rem[name]
					if cnt <= 0 || !matchesRecipeKey(name, key) {
						continue
					}
					take := min(cnt, need-avail)
					rem[name] -= take
					avail += take
					if avail >= need {
						break
					}
				}
			}
			if avail < need {
				label := readableIngredientKey(key)
				missing[label] += need - avail
				totalMiss += need - avail
			}
		}

		score := totalMiss
		if isDyeRecipe(rec) {
			// Dye/recolor variants are secondary fallbacks; only use them when no synthesis recipe exists.
			score += 100000
		}
		if score < bestScore {
			bestScore = score
			bestMissing = missing
			bestOutput = rec.Output
		}
	}

	if len(bestMissing) == 0 {
		return nil, "材料不足。"
	}
	labels := make([]string, 0, len(bestMissing))
	for k := range bestMissing {
		labels = append(labels, k)
	}
	sort.Strings(labels)
	parts := make([]string, 0, len(labels))
	for _, k := range labels {
		parts = append(parts, fmt.Sprintf("%s×%d", k, bestMissing[k]))
	}
	hint := "缺少材料：" + strings.Join(parts, "、")
	if bestOutput != "" {
		hint += "（最接近配方：" + bestOutput + "）"
	}
	return bestMissing, hint
}

// isDyeRecipe reports whether a recipe is a dye/recolor transformation (uses a *_dye ingredient)
// rather than crafting the item from raw materials.
func isDyeRecipe(rec craftRecipe) bool {
	for key := range rec.Ingredients {
		if strings.HasPrefix(key, "#") || strings.Contains(key, "|") {
			continue
		}
		if strings.HasSuffix(key, "_dye") {
			return true
		}
	}
	return false
}

// readableIngredientKey renders an ingredient key (exact id, #tag, or a|b|c union) for human-readable hints.
func readableIngredientKey(key string) string {
	if strings.Contains(key, "|") {
		parts := strings.Split(key, "|")
		if len(parts) > 4 {
			// Collapse long color-family unions, e.g. 15 beds -> "任意其他颜色的bed(15种)".
			var common []string
			tokens := strings.Split(parts[0], "_")
			for n := len(tokens); n > 0; n-- {
				suffix := strings.Join(tokens[len(tokens)-n:], "_")
				all := true
				for _, p := range parts[1:] {
					if !strings.HasSuffix(p, "_"+suffix) && p != suffix {
						all = false
						break
					}
				}
				if all {
					common = tokens[len(tokens)-n:]
					break
				}
			}
			if len(common) > 0 {
				return fmt.Sprintf("任意其他颜色的%s（%d种）", strings.Join(common, "_"), len(parts))
			}
			return fmt.Sprintf("任意以下之一（%d种）", len(parts))
		}
		labels := make([]string, len(parts))
		for i, p := range parts {
			labels[i] = readableIngredientKey(p)
		}
		return strings.Join(labels, " 或 ")
	}
	if strings.HasPrefix(key, "#") {
		tag := strings.TrimPrefix(key, "#")
		switch tag {
		case "planks":
			return "任意木板(planks)"
		case "wooden_tool_materials":
			return "任意木板"
		case "logs":
			return "任意原木(logs)"
		case "wooden_slabs":
			return "任意木台阶"
		case "stone_crafting_materials":
			return "任意圆石/石头"
		case "coals":
			return "木炭或煤炭"
		case "mushrooms":
			return "任意蘑菇"
		default:
			if strings.HasSuffix(tag, "_logs") {
				return "任意" + strings.TrimSuffix(tag, "_logs") + " 原木类"
			}
			return "任意" + tag
		}
	}
	return key
}

var minecraftColorPrefixes = []string{
	"light_blue_", "light_gray_", "black_", "blue_", "brown_", "cyan_", "gray_", "green_",
	"lime_", "magenta_", "orange_", "pink_", "purple_", "red_", "white_", "yellow_",
}

func stripColorPrefix(name string) string {
	for _, p := range minecraftColorPrefixes {
		if strings.HasPrefix(name, p) {
			return strings.TrimPrefix(name, p)
		}
	}
	return name
}

// recipeTagCandidates maps a generic keyword to candidate official item-tag names
// (e.g. bed -> beds, sword -> swords, wool_slab -> wool_slabs).
func recipeTagCandidates(kw string) []string {
	out := []string{kw}
	if !strings.HasSuffix(kw, "s") {
		out = append(out, kw+"s")
	}
	if strings.HasSuffix(kw, "y") {
		out = append(out, strings.TrimSuffix(kw, "y")+"ies")
	}
	return out
}

func recipeTagMembers(kw string) map[string]bool {
	for _, tag := range recipeTagCandidates(kw) {
		members := proto.ItemTagMembers(tag)
		if len(members) == 0 {
			continue
		}
		set := make(map[string]bool, len(members))
		for _, m := range members {
			set[strings.TrimPrefix(m, "minecraft:")] = true
		}
		return set
	}
	return nil
}

// recipeOutputFamilyMatch matches color/suffix families such as white_cushion against keyword "cushion",
// without letting "door" match "trapdoor" or "sign" match "hanging_sign".
func recipeOutputFamilyMatch(out, kw string) bool {
	rem := stripColorPrefix(out)
	base := strings.TrimSuffix(kw, "s")
	if rem == kw || (base != "" && rem == base) {
		return true
	}
	if strings.HasSuffix(rem, "_"+kw) || (base != "" && strings.HasSuffix(rem, "_"+base)) {
		return true
	}
	return false
}

func sortCraftCandidates(in []craftRecipe) []craftRecipe {
	out := append([]craftRecipe(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		di, dj := isDyeRecipe(out[i]), isDyeRecipe(out[j])
		if di != dj {
			return !di
		}
		return false
	})
	return out
}

func findMatchingRecipes(kw string) []craftRecipe {
	kw = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(kw)), "minecraft:")
	if kw == "" {
		return nil
	}
	var exact []craftRecipe
	for _, r := range survivalRecipes {
		if r.Output == kw {
			exact = append(exact, r)
		}
	}
	if len(exact) > 0 {
		return sortCraftCandidates(exact)
	}
	// Resolve generic family keywords via official vanilla item tags first (bed/wool/planks/log/sword/coal/...).
	if members := recipeTagMembers(kw); len(members) > 0 {
		var fam []craftRecipe
		for _, r := range survivalRecipes {
			if members[r.Output] {
				fam = append(fam, r)
			}
		}
		if len(fam) > 0 {
			return sortCraftCandidates(fam)
		}
	}
	// Then try structured color/suffix families (cushion/harness/slab/stairs/helmet/...),
	// falling back to substring matching only when no structured family exists.
	var fam, partial []craftRecipe
	for _, r := range survivalRecipes {
		if recipeOutputFamilyMatch(r.Output, kw) {
			fam = append(fam, r)
		} else if strings.Contains(r.Output, kw) {
			partial = append(partial, r)
		}
	}
	if len(fam) > 0 {
		return sortCraftCandidates(fam)
	}
	return sortCraftCandidates(partial)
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
	return tb.useCraftInternal(ctx, args, 0, map[string]bool{})
}

// missingConcreteForRecipe computes missing ingredient counts for one concrete recipe, using exact
// keys for craftable intermediates and tag/alternative keys for unresolved group requirements.
func missingConcreteForRecipe(inv map[string]int, rec craftRecipe, times int) map[string]int {
	rem := make(map[string]int, len(inv))
	for k, v := range inv {
		rem[k] = v
	}
	missing := make(map[string]int)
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
			missing[key] += need - rem[key]
			rem[key] = 0
		} else {
			rem[key] -= need
		}
	}
	names := make([]string, 0, len(rem))
	for name := range rem {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, key := range tagKeys {
		need := rec.Ingredients[key] * times
		got := 0
		for _, itemName := range names {
			avail := rem[itemName]
			if avail <= 0 || !matchesRecipeKey(itemName, key) {
				continue
			}
			take := min(avail, need-got)
			rem[itemName] -= take
			got += take
			if got >= need {
				break
			}
		}
		if got < need {
			missing[key] += need - got
		}
	}
	return missing
}

func (tb *Toolbox) useCraftInternal(ctx context.Context, args map[string]any, depth int, seen map[string]bool) map[string]any {
	itemKw := normalizeItemKeyword(strArg(args, "item"))
	if itemKw == "" {
		if _, hasItems := args["items"]; hasItems {
			return map[string]any{"ok": false, "reason": "missing_item", "hint": "craft 一次只合成一种物品，请用 item（英文物品名）+ count 指定，不要用 items 数组。"}
		}
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "请指定要合成的物品名称 item。"}
	}
	if seen[itemKw] {
		return map[string]any{"ok": false, "reason": "craft_cycle", "item": itemKw, "hint": "检测到循环合成依赖，已停止递归合成。"}
	}
	seen[itemKw] = true
	times := int(numArg(args, "count", 1))
	if times < 1 {
		times = 1
	} else if times > 64 {
		times = 64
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
	autoCrafted := []string{}
	if chosen == nil && depth < 4 {
		// Outcome-complete crafting: recursively craft missing intermediate items that themselves
		// have crafting recipes (planks/sticks/tools/etc.) so the LLM doesn't need multiple craft calls.
		bestIdx := -1
		bestScore := math.MaxInt32
		var bestMiss map[string]int
		for i := range cands {
			miss := missingConcreteForRecipe(inv, cands[i], times)
			score := 0
			for _, v := range miss {
				score += v
			}
			if isDyeRecipe(cands[i]) {
				score += 100000
			}
			if score < bestScore {
				bestScore = score
				bestIdx = i
				bestMiss = miss
			}
		}
		if bestIdx >= 0 {
			names := make([]string, 0, len(bestMiss))
			for name := range bestMiss {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				if strings.HasPrefix(name, "#") || strings.Contains(name, "|") {
					continue
				}
				need := bestMiss[name]
				if need <= 0 || seen[name] {
					continue
				}
				subCands := findMatchingRecipes(name)
				if len(subCands) == 0 {
					continue
				}
				yield := subCands[0].Yield
				if yield < 1 {
					yield = 1
				}
				subTimes := (need + yield - 1) / yield
				sub := tb.useCraftInternal(ctx, map[string]any{"item": name, "count": float64(subTimes)}, depth+1, seen)
				if okv, _ := sub["ok"].(bool); okv {
					if cnt, ok := sub["count"]; ok {
						autoCrafted = append(autoCrafted, fmt.Sprintf("%s×%v", name, cnt))
					} else {
						autoCrafted = append(autoCrafted, name)
					}
					tb.syncInventoryNow()
					inv = tb.World.InvSummary()
				}
			}
			if len(autoCrafted) > 0 {
				for i := range cands {
					plan, errMsg := resolveCraftPlan(inv, cands[i], times)
					if errMsg == "" {
						chosen = &cands[i]
						consume = plan
						break
					}
				}
			}
		}
	}
	if chosen == nil {
		// Rank candidate recipes by fewest missing ingredients and compute recursive raw-material hints
		// (Voyager failedCraftFeedback + Mindcraft getDetailedCraftingPlan).
		bestMissing, bestHint := diagnoseMissingIngredients(inv, cands, times)
		if len(autoCrafted) > 0 {
			bestHint += "；已自动合成中间材料：" + strings.Join(autoCrafted, "、")
		}
		// Add factual acquisition context (e.g. nearby furnace + carried smelt precursors) so the brain
		// can pick the next concrete step instead of retrying the same craft blindly.
		var facts []string
		for k := range bestMissing {
			if inputs := proto.SmeltInputsFor(k); len(inputs) > 0 {
				var carried []string
				for _, in := range inputs {
					if c := inv[in]; c > 0 {
						carried = append(carried, fmt.Sprintf("%s×%d", in, c))
					}
				}
				if len(carried) > 0 {
					nearFurnace := len(tb.findBlocksByKeyword("furnace", 12, 1)) > 0 || inv["furnace"] > 0
					furn := "附近无熔炉"
					if nearFurnace {
						furn = "附近有熔炉"
					}
					facts = append(facts, fmt.Sprintf("%s 可用背包原料熔炼：%s（%s）", k, strings.Join(carried, "、"), furn))
				}
			}
		}
		hint := bestHint
		if len(facts) > 0 {
			hint += "；" + strings.Join(facts, "；")
		}
		out := map[string]any{
			"ok":     false,
			"reason": "missing_ingredients",
			"item":   itemKw,
			"hint":   hint,
		}
		if len(bestMissing) > 0 {
			out["missing"] = bestMissing
		}
		if len(facts) > 0 {
			out["acquisition_facts"] = facts
		}
		return out
	}

	var tempTablePos *[3]int
	var openWinID int32
	keepTable, _ := args["_keep_table"].(bool)
	if chosen.NeedsTable {
		tables := tb.findBlocksByKeyword("crafting_table", 12, 1)
		if len(tables) == 0 && inv["crafting_table"] == 0 && depth < 4 && !seen["crafting_table"] {
			// Outcome-complete: if we lack a nearby table but can craft one from carried materials, do it once.
			sub := tb.useCraftInternal(ctx, map[string]any{"item": "crafting_table", "count": 1}, depth+1, seen)
			if okv, _ := sub["ok"].(bool); okv {
				tb.syncInventoryNow()
				inv = tb.World.InvSummary()
			}
		}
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
