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

// mapPlayerSlotToContainer converts a player window-0 slot (9..44) to an open container's
// slot index given containerSlotCount (the number of non-player slots at the top of the screen).
func mapPlayerSlotToContainer(playerSlot int, containerSlotCount int) int16 {
	return int16(containerSlotCount + (playerSlot - 9))
}

func (tb *Toolbox) openWorkstation(ctx context.Context, keywords []string, args map[string]any) (int32, [3]int, string, map[string]any) {
	var bx, by, bz int
	var blockName string
	found := false
	if hasXYZ(args) {
		bx = int(math.Floor(numArg(args, "x", 0)))
		by = int(math.Floor(numArg(args, "y", 0)))
		bz = int(math.Floor(numArg(args, "z", 0)))
		blockName = tb.World.GetBlockName(bx, by, bz)
		for _, kw := range keywords {
			if strings.Contains(blockName, kw) {
				found = true
				break
			}
		}
	}
	if !found {
		for _, kw := range keywords {
			if cands := tb.findBlocksByKeyword(kw, 14, 1); len(cands) > 0 {
				bx, by, bz = cands[0][0], cands[0][1], cands[0][2]
				blockName = tb.World.GetBlockName(bx, by, bz)
				found = true
				break
			}
		}
	}
	if !found {
		return 0, [3]int{}, "", map[string]any{
			"ok":     false,
			"reason": "workstation_not_found",
			"hint":   fmt.Sprintf("附近 14 格内未找到 %s。", strings.Join(keywords, "/")),
		}
	}

	if mv := tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 2.6, 0); mv.Reason == "interrupted_by_damage" || mv.Reason == "interrupted_by_message" {
		return 0, [3]int{bx, by, bz}, blockName, map[string]any{"ok": false, "reason": mv.Reason}
	}
	tb.Ctrl.Stop()
	px, py, pz := tb.World.Pos()
	if dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz) > 4.8 {
		return 0, [3]int{bx, by, bz}, blockName, map[string]any{"ok": false, "reason": "too_far", "pos": [3]int{bx, by, bz}}
	}

	tb.syncInventoryNow()
	winID, opened := tb.openBlockWindow(ctx, bx, by, bz)
	if !opened {
		return 0, [3]int{bx, by, bz}, blockName, map[string]any{
			"ok":     false,
			"reason": "cannot_open_screen",
			"block":  blockName,
			"pos":    [3]int{bx, by, bz},
			"hint":   fmt.Sprintf("无法打开 %s 界面（可能被阻挡或距离过远）。", blockName),
		}
	}
	// Give server 120ms to deliver initial ContainerSetContent / ContainerSetData packets.
	time.Sleep(120 * time.Millisecond)
	return winID, [3]int{bx, by, bz}, blockName, nil
}

// moveItemToContainerSlot picks up a matching item from player inventory (slots 9..44)
// and places it into targetSlot inside an open container window.
func (tb *Toolbox) moveItemToContainerSlot(winID int32, containerSlotCount int, itemKw string, targetSlot int16) (string, bool) {
	itemKw = normalizeItemKeyword(itemKw)
	if itemKw == "" {
		return "", false
	}
	playerSlot := tb.findAnyPlayerSlotByKeyword(itemKw)
	if playerSlot < 9 || playerSlot > 44 {
		return "", false
	}
	tb.World.Mu.RLock()
	name := tb.World.Inv[playerSlot].Name
	tb.World.Mu.RUnlock()

	src := mapPlayerSlotToContainer(playerSlot, containerSlotCount)
	// Pickup stack from player slot, place into targetSlot; if anything remains on cursor, put back.
	tb.clickContainerSlot(winID, src, 0, clickModePickup)
	tb.clickContainerSlot(winID, targetSlot, 0, clickModePickup)
	tb.clickContainerSlot(winID, src, 0, clickModePickup)
	time.Sleep(100 * time.Millisecond)
	// Sync cached playerSlot from the live open container slot (so partial moves like 1 book out of a stack
	// preserve the remaining stack count instead of wiping the whole slot!).
	tb.World.Mu.Lock()
	if int(src) < len(tb.World.OpenSlots) {
		tb.World.Inv[playerSlot] = tb.World.OpenSlots[src]
	} else {
		tb.World.Inv[playerSlot] = world.Slot{}
	}
	tb.World.Mu.Unlock()
	return name, true
}

func (tb *Toolbox) takeContainerSlot(winID int32, slot int16) {
	tb.clickContainerSlot(winID, slot, 0, clickModeQuickMove)
	time.Sleep(100 * time.Millisecond)
}

func (tb *Toolbox) readWindowProps() map[int16]int16 {
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	out := make(map[int16]int16, len(tb.World.OpenWindowProps))
	for k, v := range tb.World.OpenWindowProps {
		out[k] = v
	}
	return out
}

// isVanillaEnchantable returns true if item can be enchanted on a vanilla Minecraft enchanting table.
func isVanillaEnchantable(item string) bool {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(item)), "minecraft:")
	if name == "" {
		return false
	}
	switch name {
	case "book", "bow", "crossbow", "trident", "fishing_rod", "shield", "elytra", "mace",
		"flint_and_steel", "shears", "brush", "carrot_on_a_stick", "warped_fungus_on_a_stick",
		"compass", "recovery_compass", "carved_pumpkin", "turtle_helmet":
		return true
	}
	for _, suf := range []string{"_sword", "_pickaxe", "_axe", "_shovel", "_hoe", "_helmet", "_chestplate", "_leggings", "_boots"} {
		if strings.HasSuffix(name, suf) {
			return true
		}
	}
	return false
}

// useEnchant supports inspecting all 3 enchantment table offers (levels + preview clue)
// and applying option 1/2/3 via C2SPlayContainerButtonClick.
func (tb *Toolbox) useEnchant(ctx context.Context, args map[string]any) map[string]any {
	itemKw := strArg(args, "item")
	if itemKw == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "请指定要附魔的装备或书 item。"}
	}
	if tb.World != nil {
		if slot := tb.findAnyPlayerSlotByKeyword(itemKw); slot >= 9 && slot <= 44 {
			tb.World.Mu.RLock()
			foundName := tb.World.Inv[slot].Name
			tb.World.Mu.RUnlock()
			if foundName != "" && !isVanillaEnchantable(foundName) {
				return map[string]any{
					"ok":     false,
					"reason": "not_enchantable",
					"item":   foundName,
					"hint":   fmt.Sprintf("原版 Minecraft 中 %s 不可在附魔台附魔（仅支持工具/武器/护甲/弓/弩/三叉戟/鱼竿/鞘翅/书等）。", foundName),
				}
			}
		}
	}
	op := strings.ToLower(strArg(args, "op"))
	if op == "" {
		if numArg(args, "option", 0) > 0 {
			op = "apply"
		} else {
			op = "inspect"
		}
	}

	winID, pos, _, errRes := tb.openWorkstation(ctx, []string{"enchanting_table"}, args)
	if errRes != nil {
		return errRes
	}
	defer func() {
		tb.takeContainerSlot(winID, 0)
		tb.takeContainerSlot(winID, 1)
		tb.closeWindow(winID)
		tb.syncInventoryNow()
	}()

	placedItem, ok := tb.moveItemToContainerSlot(winID, 2, itemKw, 0)
	if !ok {
		return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s。", itemKw)}
	}
	lapisName, hasLapis := tb.moveItemToContainerSlot(winID, 2, "lapis_lazuli", 1)
	time.Sleep(220 * time.Millisecond)

	props := tb.readWindowProps()
	var options []map[string]any
	for i := 0; i < 3; i++ {
		reqLvl := int(props[int16(i)])
		clueID := int(props[int16(4+i)])
		clueLvl := int(props[int16(7+i)])
		opt := map[string]any{
			"option":        i + 1,
			"requiredLevel": reqLvl,
			"lapisCost":     i + 1,
		}
		if clueID >= 0 {
			opt["clueEnchantId"] = clueID
			opt["clueLevel"] = clueLvl
		}
		options = append(options, opt)
	}

	tb.World.Mu.RLock()
	expLvl := tb.World.ExpLevel
	tb.World.Mu.RUnlock()

	if op == "inspect" {
		return map[string]any{
			"ok":       true,
			"action":   "enchant_inspect",
			"pos":      pos,
			"item":     placedItem,
			"hasLapis": hasLapis && lapisName != "",
			"expLevel": expLvl,
			"options":  options,
			"hint":     "可传 op=\"apply\" 与 option=1/2/3 执行对应档位附魔。",
		}
	}

	optIdx := int(numArg(args, "option", 3))
	if optIdx < 1 || optIdx > 3 {
		return map[string]any{"ok": false, "reason": "invalid_option", "options": options, "hint": "option 需为 1、2 或 3。"}
	}
	if !hasLapis {
		return map[string]any{"ok": false, "reason": "no_lapis", "options": options, "hint": "附魔需要青金石 (lapis_lazuli)。"}
	}
	reqLvl := int(props[int16(optIdx-1)])
	if reqLvl <= 0 {
		return map[string]any{"ok": false, "reason": "not_enchantable", "item": placedItem, "options": options, "hint": "该物品无法在附魔台附魔（可能已有附魔或不支持附魔）。"}
	}
	if int(expLvl) < reqLvl {
		return map[string]any{"ok": false, "reason": "insufficient_xp", "expLevel": expLvl, "requiredLevel": reqLvl, "options": options, "hint": fmt.Sprintf("经验等级不足（当前 %d 级，需要 %d 级）。", expLvl, reqLvl)}
	}

	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayContainerButtonClick, pk.VarInt(winID), pk.VarInt(optIdx-1)))
	time.Sleep(250 * time.Millisecond)

	tb.World.Mu.RLock()
	afterExp := tb.World.ExpLevel
	tb.World.Mu.RUnlock()
	return map[string]any{
		"ok":       true,
		"action":   "enchant_apply",
		"pos":      pos,
		"item":     placedItem,
		"option":   optIdx,
		"expLevel": afterExp,
		"details":  tb.World.InvDetails(),
	}
}

// useAnvil combines/repairs/enchants two items (or renames) on an anvil.
// Automatically unequips worn armor/offhand items (slots 5..8, 45) into inventory before opening
// the anvil and re-equips the repaired item afterward so worn gear can always be repaired cleanly.
func (tb *Toolbox) useAnvil(ctx context.Context, args map[string]any) map[string]any {
	item1 := strArg(args, "item")
	item2 := strArg(args, "second_item")
	rename := strArg(args, "rename")
	if item1 == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "铁砧需要指定主物品 item，以及可选副物品 second_item 或 rename。"}
	}

	// Auto-unequip worn item1 (or item2) if it isn't in main inventory (9..44) but is currently equipped.
	autoUnequippedSlot := -1
	autoUnequippedName := ""
	tb.syncInventoryNow()
	if tb.findAnyPlayerSlotByKeyword(item1) < 0 {
		if eqSlot := tb.findEquippedSlotByKeyword(item1); eqSlot >= 0 {
			name, _, ok := tb.unequipSlotToInv(eqSlot)
			if !ok {
				return map[string]any{
					"ok":     false,
					"reason": "inv_full",
					"item":   name,
					"hint":   fmt.Sprintf("%s 正穿在身上，但背包已满无法自动卸下到铁砧修复；请先存箱或腾出 1 个空位。", name),
				}
			}
			autoUnequippedSlot = eqSlot
			autoUnequippedName = name
		}
	}
	if autoUnequippedSlot >= 0 {
		defer func(origSlot int, origName string) {
			tb.syncInventoryNow()
			// Re-equip repaired item back to its original armor/offhand slot if still empty.
			tb.World.Mu.RLock()
			slotEmpty := tb.World.Inv[origSlot].Count == 0
			tb.World.Mu.RUnlock()
			if slotEmpty {
				if src := tb.findAnyPlayerSlotByKeyword(origName); src >= 9 {
					_ = tb.movePlayerSlot(src, origSlot)
				}
			}
		}(autoUnequippedSlot, autoUnequippedName)
	}

	winID, pos, _, errRes := tb.openWorkstation(ctx, []string{"anvil"}, args)
	if errRes != nil {
		return errRes
	}
	defer func() {
		tb.takeContainerSlot(winID, 0)
		tb.takeContainerSlot(winID, 1)
		tb.closeWindow(winID)
		tb.syncInventoryNow()
	}()

	placed1, ok1 := tb.moveItemToContainerSlot(winID, 3, item1, 0)
	if !ok1 {
		return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s。", item1)}
	}
	placed2 := ""
	if item2 != "" {
		var ok2 bool
		placed2, ok2 = tb.moveItemToContainerSlot(winID, 3, item2, 1)
		if !ok2 {
			return map[string]any{"ok": false, "reason": "no_second_item", "hint": fmt.Sprintf("背包里没有副物品 %s。", item2)}
		}
	}
	if rename != "" {
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayRenameItem, pk.String(rename)))
		time.Sleep(120 * time.Millisecond)
	}
	time.Sleep(180 * time.Millisecond)
	props := tb.readWindowProps()
	cost := int(props[0])
	tb.World.Mu.RLock()
	expLvl := int(tb.World.ExpLevel)
	tb.World.Mu.RUnlock()

	if strings.EqualFold(strArg(args, "op"), "inspect") {
		return map[string]any{"ok": true, "action": "anvil_inspect", "pos": pos, "item": placed1, "secondItem": placed2, "xpCost": cost, "expLevel": expLvl}
	}
	if cost <= 0 {
		return map[string]any{"ok": false, "reason": "invalid_anvil_recipe", "item": placed1, "secondItem": placed2, "xpCost": cost, "hint": "铁砧无法合并/修复这两件物品（配方不匹配、已满耐久或超过 39 级上限 Too Expensive）。"}
	}
	if expLvl < cost {
		return map[string]any{"ok": false, "reason": "insufficient_xp", "xpCost": cost, "expLevel": expLvl, "hint": fmt.Sprintf("铁砧合成需要 %d 级经验（当前 %d 级）。", cost, expLvl)}
	}
	tb.takeContainerSlot(winID, 2)
	return map[string]any{
		"ok":         true,
		"action":     "anvil",
		"pos":        pos,
		"item":       placed1,
		"secondItem": placed2,
		"xpCost":     cost,
	}
}

// useSmith upgrades gear on a smithing_table (template + base item + addition material).
func (tb *Toolbox) useSmith(ctx context.Context, args map[string]any) map[string]any {
	templateKw := strArg(args, "template")
	itemKw := strArg(args, "item")
	matKw := strArg(args, "second_item")
	if templateKw == "" {
		templateKw = "smithing_template"
	}
	if itemKw == "" || matKw == "" {
		return map[string]any{"ok": false, "reason": "missing_args", "hint": "锻造台需要 item（基础装备）、second_item（升级材料如 netherite_ingot）和可选 template。"}
	}
	// Template preservation guardrail: NEVER consume the last netherite_upgrade_smithing_template without
	// duplicating it first (7 diamonds + 1 netherrack + 1 template -> 2 templates on crafting_table)!
	if !boolArg(args, "allow_last_template", false) {
		tb.syncInventoryNow()
		netheriteTemplates := tb.countInvItem("netherite_upgrade_smithing_template")
		wantNetherite := strings.Contains(strings.ToLower(templateKw), "netherite") ||
			strings.Contains(strings.ToLower(matKw), "netherite") ||
			(templateKw == "smithing_template" && netheriteTemplates > 0)
		if wantNetherite && netheriteTemplates == 1 {
			return map[string]any{
				"ok":     false,
				"reason": "last_template_guard",
				"hint":   "身上仅剩最后 1 张 netherite_upgrade_smithing_template！严禁直接消耗最后一张，请先在工作台用 7 钻石 + 1 下界岩 + 模板复制出第 2 张保种（或显式传 allow_last_template=true 强制使用）。",
			}
		}
	}
	winID, pos, _, errRes := tb.openWorkstation(ctx, []string{"smithing_table"}, args)
	if errRes != nil {
		return errRes
	}
	defer func() {
		tb.takeContainerSlot(winID, 0)
		tb.takeContainerSlot(winID, 1)
		tb.takeContainerSlot(winID, 2)
		tb.closeWindow(winID)
		tb.syncInventoryNow()
	}()

	tName, ok0 := tb.moveItemToContainerSlot(winID, 4, templateKw, 0)
	if !ok0 {
		return map[string]any{"ok": false, "reason": "no_template", "hint": fmt.Sprintf("背包里没有锻造模板 %s。", templateKw)}
	}
	bName, ok1 := tb.moveItemToContainerSlot(winID, 4, itemKw, 1)
	if !ok1 {
		return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有装备 %s。", itemKw)}
	}
	mName, ok2 := tb.moveItemToContainerSlot(winID, 4, matKw, 2)
	if !ok2 {
		return map[string]any{"ok": false, "reason": "no_material", "hint": fmt.Sprintf("背包里没有材料 %s。", matKw)}
	}
	time.Sleep(180 * time.Millisecond)
	tb.World.Mu.RLock()
	var outSlot world.Slot
	if len(tb.World.OpenSlots) > 3 {
		outSlot = tb.World.OpenSlots[3]
	}
	tb.World.Mu.RUnlock()
	if outSlot.Count <= 0 || outSlot.Name == "" {
		return map[string]any{"ok": false, "reason": "invalid_smith_recipe", "pos": pos, "template": tName, "item": bName, "material": mName, "hint": "锻造台无有效产物，请检查模板、基础装备与材料是否匹配（如升级下界合金需钻石装+下界合金锭+下界合金升级模板）。"}
	}
	tb.takeContainerSlot(winID, 3)
	return map[string]any{"ok": true, "action": "smith", "pos": pos, "template": tName, "item": bName, "material": mName, "output": outSlot.Name}
}

// useBrew operates a brewing_stand (inspect / put fuel, ingredient & bottles / take finished potions).
func (tb *Toolbox) useBrew(ctx context.Context, args map[string]any) map[string]any {
	op := strings.ToLower(strArg(args, "op"))
	if op == "" {
		op = "inspect"
	}
	winID, pos, _, errRes := tb.openWorkstation(ctx, []string{"brewing_stand"}, args)
	if errRes != nil {
		return errRes
	}
	defer func() {
		tb.closeWindow(winID)
		tb.syncInventoryNow()
	}()

	props := tb.readWindowProps()
	if op == "inspect" {
		return map[string]any{
			"ok":        true,
			"action":    "brew_inspect",
			"pos":       pos,
			"brewTicks": int(props[0]),
			"fuel":      int(props[1]),
		}
	}
	if op == "take" {
		tb.takeContainerSlot(winID, 0)
		tb.takeContainerSlot(winID, 1)
		tb.takeContainerSlot(winID, 2)
		return map[string]any{"ok": true, "action": "brew_take", "pos": pos}
	}
	// op == "put": load blaze_powder (slot 4), ingredient (slot 3), and up to 3 potions/water bottles (slots 0..2).
	loaded := make(map[string]int)
	if int(props[1]) <= 0 {
		if _, ok := tb.moveItemToContainerSlot(winID, 5, "blaze_powder", 4); ok {
			loaded["blaze_powder"]++
		}
	}
	if ing := strArg(args, "item"); ing != "" {
		if name, ok := tb.moveItemToContainerSlot(winID, 5, ing, 3); ok {
			loaded[name]++
		}
	}
	bottleKw := strArg(args, "second_item")
	if bottleKw == "" {
		bottleKw = "potion"
	}
	for s := int16(0); s < 3; s++ {
		if name, ok := tb.moveItemToContainerSlot(winID, 5, bottleKw, s); ok {
			loaded[name]++
		} else {
			break
		}
	}
	return map[string]any{"ok": len(loaded) > 0, "action": "brew_put", "pos": pos, "loaded": loaded}
}

// useGrind disenchants or repairs items on a grindstone.
func (tb *Toolbox) useGrind(ctx context.Context, args map[string]any) map[string]any {
	item1 := strArg(args, "item")
	if item1 == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "砂轮需要指定物品 item。"}
	}
	winID, pos, _, errRes := tb.openWorkstation(ctx, []string{"grindstone"}, args)
	if errRes != nil {
		return errRes
	}
	defer func() {
		tb.takeContainerSlot(winID, 0)
		tb.takeContainerSlot(winID, 1)
		tb.closeWindow(winID)
		tb.syncInventoryNow()
	}()
	p1, ok1 := tb.moveItemToContainerSlot(winID, 3, item1, 0)
	if !ok1 {
		return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s。", item1)}
	}
	if item2 := strArg(args, "second_item"); item2 != "" {
		_, _ = tb.moveItemToContainerSlot(winID, 3, item2, 1)
	}
	time.Sleep(150 * time.Millisecond)
	tb.takeContainerSlot(winID, 2)
	return map[string]any{"ok": true, "action": "grind", "pos": pos, "item": p1}
}

// useStonecut cuts stone/copper blocks on a stonecutter using recipe option index.
func (tb *Toolbox) useStonecut(ctx context.Context, args map[string]any) map[string]any {
	itemKw := strArg(args, "item")
	if itemKw == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "切石机需要指定原材料 item 与 recipe_index（从 0 开始）。"}
	}
	recipeIdx := int(numArg(args, "option", 0))
	if recipeIdx < 0 {
		recipeIdx = 0
	}
	winID, pos, _, errRes := tb.openWorkstation(ctx, []string{"stonecutter"}, args)
	if errRes != nil {
		return errRes
	}
	defer func() {
		tb.takeContainerSlot(winID, 0)
		tb.closeWindow(winID)
		tb.syncInventoryNow()
	}()
	p1, ok1 := tb.moveItemToContainerSlot(winID, 2, itemKw, 0)
	if !ok1 {
		return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s。", itemKw)}
	}
	time.Sleep(120 * time.Millisecond)
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayContainerButtonClick, pk.VarInt(winID), pk.VarInt(recipeIdx)))
	time.Sleep(120 * time.Millisecond)
	tb.takeContainerSlot(winID, 1)
	return map[string]any{"ok": true, "action": "stonecut", "pos": pos, "item": p1, "option": recipeIdx}
}
