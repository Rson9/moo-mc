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
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func isBundleItem(name string) bool {
	return name == "bundle" || strings.HasSuffix(name, "_bundle")
}

// useBundle packs scattered partial clutter stacks into a carried Bundle (or unpacks items out)
// using MC 26.4.1 inventory container clicks (winID=0) to eliminate 36-slot fragmentation.
func (tb *Toolbox) useBundle(args map[string]any) map[string]any {
	if tb.Client == nil || tb.World == nil {
		return map[string]any{"ok": false, "reason": "client_unavailable"}
	}
	op := strings.ToLower(strings.TrimSpace(strArg(args, "op")))
	if op == "" {
		op = "pack"
	}
	tb.syncInventoryNow()

	// Locate a bundle in player inventory (slots 9..44).
	tb.World.Mu.RLock()
	bundleSlot := -1
	bundleName := ""
	for i := 9; i <= 44; i++ {
		if tb.World.Inv[i].Count > 0 && isBundleItem(tb.World.Inv[i].Name) {
			bundleSlot = i
			bundleName = tb.World.Inv[i].Name
			break
		}
	}
	tb.World.Mu.RUnlock()
	if bundleSlot < 0 {
		return map[string]any{
			"ok":     false,
			"reason": "no_bundle",
			"hint":   "背包里没有收纳袋 (bundle)。可用 1 个线 (string) + 1 个皮革 (leather) 直接在 2×2 合成栏合成 bundle。",
		}
	}

	// Ensure no other container window is open before clicking winID=0 player inventory.
	tb.World.Mu.RLock()
	openWin := tb.World.OpenWindowID
	tb.World.Mu.RUnlock()
	if openWin != 0 {
		tb.closeWindow(openWin)
	}

	switch op {
	case "unpack", "take":
		// Right-click on the bundle slot with empty cursor pops the top item onto cursor, then put in an empty slot.
		tb.World.Mu.RLock()
		emptySlot := -1
		for i := 9; i <= 44; i++ {
			if tb.World.Inv[i].Count == 0 {
				emptySlot = i
				break
			}
		}
		tb.World.Mu.RUnlock()
		if emptySlot < 0 {
			return map[string]any{"ok": false, "reason": "inv_full", "hint": "背包没有空位，无法从收纳袋取出物品。"}
		}
		tb.clickContainerSlot(0, int16(bundleSlot), 1, clickModePickup)
		time.Sleep(80 * time.Millisecond)
		tb.clickContainerSlot(0, int16(emptySlot), 0, clickModePickup)
		time.Sleep(100 * time.Millisecond)
		tb.syncInventoryNow()
		tb.World.Mu.RLock()
		unpacked := tb.World.Inv[emptySlot]
		tb.World.Mu.RUnlock()
		if unpacked.Count <= 0 {
			return map[string]any{"ok": false, "reason": "bundle_empty", "hint": "收纳袋里没有可取出的物品。"}
		}
		return map[string]any{
			"ok":     true,
			"op":     "unpack",
			"bundle": bundleName,
			"item":   unpacked.Name,
			"count":  int(unpacked.Count),
		}

	case "pack", "put":
		itemKw := strings.ToLower(strings.TrimSpace(strArg(args, "item")))
		var candSlots []int
		tb.World.Mu.RLock()
		for i := 9; i <= 44; i++ {
			if i == bundleSlot {
				continue
			}
			s := tb.World.Inv[i]
			if s.Count <= 0 || s.Name == "" || isBundleItem(s.Name) || proto.BlockHasTag(s.Name, proto.BlockTagShulkerBox) {
				continue
			}
			if itemKw != "" {
				if matchesItemKeyword(s.Name, itemKw) {
					candSlots = append(candSlots, i)
				}
				continue
			}
			// Auto-pack mode: ONLY pack small partial low-value clutter stacks (<= 16, stackable >= 16)
			// so arrows, ender pearls, fireworks, smithing templates, ingots, ores, tools, and food
			// are NEVER hidden inside a bundle where bows/crafting/inventory checks can't see them!
			maxStk := maxStackSize(s.Name)
			if maxStk < 16 || int(s.Count) > 16 {
				continue
			}
			if !isLowValueClutter(s.Name) {
				continue
			}
			candSlots = append(candSlots, i)
		}
		tb.World.Mu.RUnlock()

		if len(candSlots) == 0 {
			return map[string]any{
				"ok":     false,
				"reason": "no_packable_items",
				"hint":   "没有可装入收纳袋的零散物品（可指定 item，或仅针对 <=16 的零散堆叠自动打包）。",
			}
		}

		var packed []map[string]any
		for _, src := range candSlots {
			tb.World.Mu.RLock()
			before := tb.World.Inv[src]
			tb.World.Mu.RUnlock()
			if before.Count <= 0 {
				continue
			}
			// Vanilla 1.21.2+: pick up source stack -> left-click bundle slot to insert -> click source slot to put any remainder back!
			tb.clickContainerSlot(0, int16(src), 0, clickModePickup)
			time.Sleep(60 * time.Millisecond)
			tb.clickContainerSlot(0, int16(bundleSlot), 0, clickModePickup)
			time.Sleep(60 * time.Millisecond)
			tb.clickContainerSlot(0, int16(src), 0, clickModePickup)
			time.Sleep(80 * time.Millisecond)

			tb.World.Mu.RLock()
			after := tb.World.Inv[src]
			tb.World.Mu.RUnlock()
			moved := int(before.Count) - int(after.Count)
			if moved > 0 {
				packed = append(packed, map[string]any{"item": before.Name, "count": moved})
			} else if itemKw == "" {
				// Bundle likely reached its 64-weight capacity; stop auto-packing cleanly.
				break
			}
		}
		tb.syncInventoryNow()
		if len(packed) == 0 {
			return map[string]any{
				"ok":     false,
				"reason": "bundle_full",
				"bundle": bundleName,
				"hint":   "收纳袋容量已满（单袋上限 64 权重，16 堆叠物品占 4 权重/个）。",
			}
		}
		return map[string]any{
			"ok":         true,
			"op":         "pack",
			"bundle":     bundleName,
			"packed":     packed,
			"slotsUsed":  tb.InventoryUsedSlots(),
		}
	default:
		return map[string]any{"ok": false, "reason": "invalid_op", "hint": "bundle 仅支持 op=pack 或 op=unpack。"}
	}
}

// breedingFoodsForSpecies returns vanilla MC 26.4.1 breeding/lure foods for common farm animals.
func breedingFoodsForSpecies(species string) []string {
	switch strings.ToLower(strings.TrimSpace(species)) {
	case "cow", "mooshroom", "sheep", "goat":
		return []string{"wheat"}
	case "pig":
		return []string{"carrot", "potato", "beetroot"}
	case "chicken":
		return []string{"wheat_seeds", "beetroot_seeds", "melon_seeds", "pumpkin_seeds", "torchflower_seeds", "pitcher_pod"}
	case "rabbit":
		return []string{"carrot", "golden_carrot", "dandelion"}
	default:
		return nil
	}
}

// useBreed feeds a pair of nearby livestock animals with their vanilla breeding food to sustainably
// grow farm herds instead of hunting local animals to extinction.
func (tb *Toolbox) useBreed(ctx context.Context, args map[string]any) map[string]any {
	if tb.World == nil || tb.Client == nil || tb.Ctrl == nil {
		return map[string]any{"ok": false, "reason": "world_not_ready"}
	}
	wantSpecies := strings.ToLower(strings.TrimSpace(strArg(args, "target")))
	px, py, pz := tb.World.Pos()
	inv := tb.World.InvSummary()

	speciesOrder := []string{"cow", "sheep", "pig", "chicken", "mooshroom", "rabbit"}
	if wantSpecies != "" {
		speciesOrder = []string{wantSpecies}
	}

	type candPair struct {
		species string
		food    string
		mobs    []world.Entity
	}
	var chosen *candPair

	tb.World.Mu.RLock()
	for _, sp := range speciesOrder {
		foods := breedingFoodsForSpecies(sp)
		if len(foods) == 0 {
			continue
		}
		availFood := ""
		for _, f := range foods {
			if inv[f] >= 2 {
				availFood = f
				break
			}
		}
		if availFood == "" {
			continue
		}
		var list []world.Entity
		for _, e := range tb.World.Entities {
			if e == nil || e.TypeName != sp {
				continue
			}
			if dist3(e.X, e.Y, e.Z, px, py, pz) <= 24.0 {
				list = append(list, *e)
			}
		}
		if len(list) >= 2 {
			sort.Slice(list, func(i, j int) bool {
				return dist3(list[i].X, list[i].Y, list[i].Z, px, py, pz) < dist3(list[j].X, list[j].Y, list[j].Z, px, py, pz)
			})
			chosen = &candPair{species: sp, food: availFood, mobs: list}
			break
		}
	}
	tb.World.Mu.RUnlock()

	if chosen == nil {
		hint := "附近 24 格内缺少成对（>=2只）可繁殖动物，或背包缺少 >=2 份对应繁殖饲料（牛羊=wheat，猪=carrot/potato/beetroot，鸡=任意种子）。"
		return map[string]any{"ok": false, "reason": "cannot_breed", "hint": hint}
	}

	slot := tb.ensureInHotbar(func(n string) bool { return n == chosen.food })
	if slot < 0 {
		return map[string]any{"ok": false, "reason": "no_food", "food": chosen.food}
	}
	tb.selectHotbar(slot)

	fed := 0
	for i := 0; i < len(chosen.mobs) && fed < 2; i++ {
		if ctx.Err() != nil {
			break
		}
		mob := chosen.mobs[i]
		// Refresh live position before walking up.
		tb.World.Mu.RLock()
		if live, ok := tb.World.Entities[mob.ID]; ok {
			mob = *live
		}
		tb.World.Mu.RUnlock()

		cpx, cpy, cpz := tb.World.Pos()
		if dist3(mob.X, mob.Y, mob.Z, cpx, cpy, cpz) > 3.2 {
			mv := tb.Ctrl.Goto(ctx, mob.X, mob.Y, mob.Z, 2.5, 5000*time.Millisecond)
			if mv.Reason == "interrupted_by_damage" {
				return map[string]any{"ok": fed > 0, "reason": "interrupted_by_damage", "species": chosen.species, "fed": fed}
			}
		}
		tb.Ctrl.Stop()
		tb.World.Mu.RLock()
		if live, ok := tb.World.Entities[mob.ID]; ok {
			mob = *live
		}
		tb.World.Mu.RUnlock()
		cpx, cpy, cpz = tb.World.Pos()
		if dist3(mob.X, mob.Y, mob.Z, cpx, cpy, cpz) > 4.2 {
			continue
		}
		tb.Ctrl.LookAt(mob.X, mob.Y+0.6, mob.Z)
		time.Sleep(50 * time.Millisecond)
		_ = tb.Client.WritePacket(pk.Marshal(
			proto.C2SPlayInteract,
			pk.VarInt(mob.ID),
			pk.VarInt(0), // INTERACT
			pk.VarInt(0), // main hand
			pk.Boolean(false),
		))
		fed++
		time.Sleep(220 * time.Millisecond)
	}
	tb.syncInventoryNow()
	return map[string]any{
		"ok":      fed >= 2,
		"action":  "breed",
		"species": chosen.species,
		"food":    chosen.food,
		"fed":     fed,
		"hint":    fmt.Sprintf("已向 %d 只 %s 投喂 %s 繁殖（保留 >=2 只种畜可永续产肉与皮革）。", fed, chosen.species, chosen.food),
	}
}

// isPiglinWatching reports whether any adult piglin in the_nether is within 16m with clear LOS
// to the player (vanilla PiglinAi checks BehaviorUtils.canSee(piglin, player)) or the target block,
// in which case opening containers or mining gold blocks triggers mass Piglin aggro!
func (tb *Toolbox) isPiglinWatching(x, y, z int) (bool, float64) {
	if tb == nil || tb.World == nil || tb.World.DimName() != "the_nether" {
		return false, 0
	}
	px, py, pz := tb.World.Pos()
	pix, piy, piz := int(math.Floor(px)), int(math.Floor(py+1.0)), int(math.Floor(pz))
	tx, ty, tz := float64(x)+0.5, float64(y)+0.5, float64(z)+0.5
	var piglins []world.Entity
	tb.World.Mu.RLock()
	for _, e := range tb.World.Entities {
		if e != nil && e.TypeName == "piglin" {
			dp := dist3(e.X, e.Y+1.5, e.Z, px, py+1.0, pz)
			db := dist3(e.X, e.Y+1.5, e.Z, tx, ty, tz)
			if dp <= 16.0 || db <= 16.0 {
				piglins = append(piglins, *e)
			}
		}
	}
	tb.World.Mu.RUnlock()
	if len(piglins) == 0 {
		return false, 0
	}
	eng := tb.spatialEngine()
	closest := 99.0
	for _, p := range piglins {
		dp := dist3(p.X, p.Y+1.5, p.Z, px, py+1.0, pz)
		db := dist3(p.X, p.Y+1.5, p.Z, tx, ty, tz)
		if (dp <= 16.0 && eng.RaycastLOS(p.X, p.Y+1.5, p.Z, pix, piy, piz).Clear) ||
			(db <= 16.0 && eng.RaycastLOS(p.X, p.Y+1.5, p.Z, x, y, z).Clear) {
			d := math.Min(dp, db)
			if d < closest {
				closest = d
			}
		}
	}
	if closest < 99.0 {
		return true, math.Round(closest*10) / 10
	}
	return false, 0
}

func isPiglinGuardedGoldBlock(name string) bool {
	switch name {
	case "nether_gold_ore", "gold_ore", "deepslate_gold_ore", "gold_block", "raw_gold_block", "gilded_blackstone":
		return true
	}
	return false
}

// useBarter tosses gold_ingot to a nearby neutral Piglin (requiring worn gold armor for safety),
// waits for the vanilla 6s inspection cycle, and collects the bartered loot drop.
func (tb *Toolbox) useBarter(ctx context.Context, args map[string]any) map[string]any {
	if tb.World == nil || tb.Client == nil || tb.Ctrl == nil {
		return map[string]any{"ok": false, "reason": "world_not_ready"}
	}
	tb.World.Mu.RLock()
	invSnap := tb.World.Inv
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	var target *world.Entity
	bestD := 20.0
	for _, e := range tb.World.Entities {
		if e != nil && e.TypeName == "piglin" {
			if d := dist3(e.X, e.Y, e.Z, px, py, pz); d < bestD {
				bestD = d
				cp := *e
				target = &cp
			}
		}
	}
	tb.World.Mu.RUnlock()

	if !IsWearingGoldArmor(invSnap) && !boolArg(args, "force", false) {
		return map[string]any{
			"ok":     false,
			"reason": "no_gold_armor",
			"hint":   "身上未穿戴任何金护甲，靠近猪灵交易会直接触发猪灵敌对！请先 equip 至少一件金护甲（如 golden_boots / golden_helmet）。",
		}
	}
	if target == nil {
		return map[string]any{"ok": false, "reason": "no_piglin", "hint": "附近 20 格内没有成年猪灵可易物。"}
	}
	goldCnt := tb.countInvItem("gold_ingot")
	if goldCnt <= 0 {
		return map[string]any{"ok": false, "reason": "no_gold_ingot", "hint": "背包里没有金锭 (gold_ingot)，无法与猪灵易物。"}
	}
	want := int(numArg(args, "count", 1))
	if want < 1 {
		want = 1
	} else if want > 4 {
		want = 4
	}
	if want > goldCnt {
		want = goldCnt
	}

	if bestD > 5.0 {
		mv := tb.Ctrl.Goto(ctx, target.X, target.Y, target.Z, 4.0, 5000*time.Millisecond)
		if mv.Reason == "interrupted_by_damage" {
			return map[string]any{"ok": false, "reason": "interrupted_by_damage"}
		}
	}
	tb.Ctrl.Stop()

	preInv := tb.World.InvSummary()
	preDrops := tb.snapshotItemDropIDs()

	slot := tb.ensureInHotbar(func(n string) bool { return n == "gold_ingot" })
	if slot < 0 {
		return map[string]any{"ok": false, "reason": "no_gold_ingot"}
	}
	tb.selectHotbar(slot)

	tb.World.Mu.RLock()
	startDmg := tb.World.DamageSeq
	startDeath := tb.World.DeathSeq
	tb.World.Mu.RUnlock()

	tossed := 0
	abortedReason := ""
	for i := 0; i < want; i++ {
		if ctx.Err() != nil {
			abortedReason = "cancelled"
			break
		}
		// Refresh live Piglin position and toss 1 gold ingot at a time (vanilla Piglin rejects extra
		// ingots during its 120-tick / 6s inspection window, and tossing all at once lets us re-pickup!).
		tb.World.Mu.RLock()
		if live, ok := tb.World.Entities[target.ID]; ok {
			target = &world.Entity{ID: live.ID, X: live.X, Y: live.Y, Z: live.Z}
		}
		tb.World.Mu.RUnlock()
		tb.Ctrl.LookAt(target.X, target.Y+1.0, target.Z)
		time.Sleep(60 * time.Millisecond)

		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionDropItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
		tb.markDropped("gold_ingot")
		tossed++

		// Interruptible 6.4s wait (in 200ms slices) watching for combat damage, death, or cancellation.
		waitEnd := time.Now().Add(6400 * time.Millisecond)
		for time.Now().Before(waitEnd) {
			if ctx.Err() != nil {
				abortedReason = "cancelled"
				break
			}
			tb.World.Mu.RLock()
			dmgNow, deathNow := tb.World.DamageSeq, tb.World.DeathSeq
			tb.World.Mu.RUnlock()
			if deathNow > startDeath {
				abortedReason = "died"
				break
			}
			if dmgNow > startDmg {
				abortedReason = "interrupted_by_damage"
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if abortedReason != "" {
			break
		}
		_ = tb.collectNearbyDrops(ctx, target.X, target.Y, target.Z, 7.0, 4, preDrops)
	}

	remDrops := tb.collectNearbyDrops(ctx, target.X, target.Y, target.Z, 7.0, 6, preDrops)
	tb.syncInventoryNow()
	postInv := tb.World.InvSummary()
	gained := map[string]int{}
	for k, v := range postInv {
		if k == "gold_ingot" {
			continue
		}
		if diff := v - preInv[k]; diff > 0 {
			gained[k] = diff
		}
	}
	res := map[string]any{
		"ok":          abortedReason == "" && tossed > 0,
		"action":      "barter",
		"goldUsed":    tossed,
		"gained":      gained,
		"drops":       remDrops,
		"tableSize":   len(proto.PiglinBarterTable),
	}
	if abortedReason != "" {
		res["reason"] = abortedReason
	}
	return res
}
