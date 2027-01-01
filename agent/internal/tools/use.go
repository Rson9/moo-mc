package tools

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/spatial"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func isLiquidItem(name string) bool {
	if name == "powder_snow_bucket" || name == "milk_bucket" {
		// powder_snow_bucket is a SolidBucketItem (placed via C2SPlayUseItemOn); milk_bucket is drinkable.
		return false
	}
	return name == "bucket" || strings.HasSuffix(name, "_bucket") || name == "glass_bottle"
}

// isBlockTransformerItem uses MC 26.4.1 generated item component + block_transformer metadata
// (covering every hoe, axe, shovel, and honeycomb directly from official reports/JAR).
func isBlockTransformerItem(name string) bool {
	p, ok := proto.ItemProps(name)
	return ok && p.HasBlockTransformer
}

func (tb *Toolbox) hasBlockingOffhandItem() bool {
	if tb == nil || tb.World == nil {
		return false
	}
	tb.World.Mu.RLock()
	off := tb.World.Inv[45]
	tb.World.Mu.RUnlock()
	if off.Count <= 0 {
		return false
	}
	p, ok := proto.ItemProps(off.Name)
	return ok && p.BlocksAttacks
}

func holdUseDuration(itemName string) time.Duration {
	switch itemName {
	case "brush":
		return 4800 * time.Millisecond
	case "crossbow":
		return 1350 * time.Millisecond
	case "spyglass", "goat_horn":
		return 1000 * time.Millisecond
	default:
		return 0
	}
}

func (tb *Toolbox) writeSignLines(bx, by, bz int, text string) {
	rawLines := strings.Split(text, "\n")
	var lines [4]string
	for i := 0; i < 4 && i < len(rawLines); i++ {
		lines[i] = truncateRunes(strings.TrimSpace(rawLines[i]), 32)
	}
	// MC 26.4.1 ServerboundSignUpdatePacket: BlockPos (Long), 4x String, SignTextSlot (VarInt: 0=BACK, 1=FRONT).
	_ = tb.Client.WritePacket(pk.Marshal(
		proto.C2SPlaySignUpdate,
		pk.Long(world.EncodeBlockPos(bx, by, bz)),
		pk.String(lines[0]),
		pk.String(lines[1]),
		pk.String(lines[2]),
		pk.String(lines[3]),
		pk.VarInt(1),
	))
}

func (tb *Toolbox) Use(ctx context.Context, args map[string]any) map[string]any {
	act := strArg(args, "action")
	switch act {
	case "eat":
		return tb.useEat(ctx, args)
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
	case "enchant":
		return tb.useEnchant(ctx, args)
	case "anvil":
		return tb.useAnvil(ctx, args)
	case "smith":
		return tb.useSmith(ctx, args)
	case "brew":
		return tb.useBrew(ctx, args)
	case "grind":
		return tb.useGrind(ctx, args)
	case "stonecut":
		return tb.useStonecut(ctx, args)
	case "bundle":
		return tb.useBundle(args)
	case "breed":
		return tb.useBreed(ctx, args)
	case "barter":
		return tb.useBarter(ctx, args)
	case "fly":
		return tb.useFly(ctx, args)
	case "boat_trap":
		return tb.useBoatTrap(ctx, args)
	case "canopy":
		return tb.useCanopy(ctx, args)
	case "interact":
		return tb.useInteract(ctx, args)
	case "equip":
		return tb.useEquip(args)
	case "drop":
		return tb.useDrop(ctx, args)
	case "dismount":
		return tb.useDismount()
	default:
		return map[string]any{"ok": false, "reason": "unknown_use:" + act, "hint": "支持的 action: eat, attack, sleep, chest, craft, smelt, trade, enchant, anvil, smith, brew, grind, stonecut, bundle, breed, barter, fly, boat_trap, canopy, interact, equip, drop, dismount"}
	}
}

// foodPriority ranks all vanilla MC 26.4.1 foods directly from generated ItemRuntimeProps
// (minecraft:food + minecraft:consumable components), preferring high-saturation foods for rapid
// combat healing while STRICTLY rejecting items with HasHarmfulEffect (pufferfish, spider_eye,
// poisonous_potato, rotten_flesh, raw chicken) or TeleportOnConsume (chorus_fruit).
func foodPriority(name string) int {
	if p, ok := proto.ItemProps(name); ok && p.FoodNutrition > 0 && p.ConsumeSeconds > 0 {
		if p.HasHarmfulEffect || p.TeleportOnConsume {
			return 0
		}
		// Reserve golden_apple slightly below top staple meals so we don't waste it on normal hunger,
		// while still ranking it above raw/low-saturation snacks (emergency reflex eats it directly).
		if name == "golden_apple" || name == "enchanted_golden_apple" {
			return 70
		}
		return int(p.FoodSaturation*10) + int(p.FoodNutrition*4)
	}
	return 0
}

func (tb *Toolbox) bestFoodName() string {
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	bestName := ""
	bestScore := 0
	for i := 9; i <= 44; i++ {
		s := tb.World.Inv[i]
		if s.Count <= 0 || s.Name == "" {
			continue
		}
		if sc := foodPriority(s.Name); sc > bestScore {
			bestScore = sc
			bestName = s.Name
		}
	}
	return bestName
}

func drinkDuration(itemName string) time.Duration {
	if p, ok := proto.ItemProps(itemName); ok && p.IsDrink && p.ConsumeSeconds > 0 {
		return time.Duration(math.Round(float64(p.ConsumeSeconds)*1000))*time.Millisecond + 150*time.Millisecond
	}
	return 0
}

func compassDirection(dx, dz float64) (string, int) {
	deg := math.Atan2(dx, -dz) * 180 / math.Pi
	if deg < 0 {
		deg += 360
	}
	bearing := int(math.Round(deg)) % 360
	dirs := [8]string{"北 (N)", "东北 (NE)", "东 (E)", "东南 (SE)", "南 (S)", "西南 (SW)", "西 (W)", "西北 (NW)"}
	idx := int(math.Floor((deg+22.5)/45.0)) % 8
	return dirs[idx], bearing
}

func (tb *Toolbox) countInvItem(name string) int {
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	total := 0
	for i := 9; i <= 45; i++ {
		if tb.World.Inv[i].Name == name {
			total += int(tb.World.Inv[i].Count)
		}
	}
	return total
}

func (tb *Toolbox) drinkHeldItem(ctx context.Context, itemName string, maxWait time.Duration) map[string]any {
	tb.Ctrl.Stop()
	heldBefore := tb.World.HeldItem()
	tb.World.Mu.RLock()
	yaw, pitch := tb.World.Yaw, tb.World.Pitch
	tb.World.Mu.RUnlock()

	// Lower reflex offhand shield if raised, and mark main hand busy so 20Hz tick reflex never cancels drinking.
	tb.World.Mu.Lock()
	wasShield := tb.World.ReflexShieldUp
	tb.World.ReflexShieldUp = false
	tb.World.UsingMainHand = true
	tb.World.Mu.Unlock()
	if wasShield {
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(proto.PlayerActionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
		time.Sleep(40 * time.Millisecond)
	}
	defer func() {
		tb.World.Mu.Lock()
		tb.World.UsingMainHand = false
		tb.World.Mu.Unlock()
	}()

	tb.World.SetEating(int(maxWait.Milliseconds()))
	defer tb.World.ClearEating()
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))

	deadline := time.Now().Add(maxWait)
	consumed := false
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			break
		}
		cur := tb.World.HeldItem()
		if cur.Name != heldBefore.Name || cur.Count < heldBefore.Count {
			consumed = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
	time.Sleep(120 * time.Millisecond)
	tb.syncInventoryNow()
	heldAfter := tb.World.HeldItem()
	if heldAfter.Name != heldBefore.Name || heldAfter.Count < heldBefore.Count {
		consumed = true
	}
	return map[string]any{
		"ok":       consumed,
		"action":   "drink",
		"item":     itemName,
		"heldNow":  heldAfter.Name,
		"consumed": consumed,
	}
}

func (tb *Toolbox) activateEnderEye(ctx context.Context) map[string]any {
	heldBefore := tb.World.HeldItem()
	tb.World.Mu.RLock()
	yaw, pitch := tb.World.Yaw, tb.World.Pitch
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	existingEyes := make(map[int32]bool)
	for id, e := range tb.World.Entities {
		if e.TypeName == "eye_of_ender" {
			existingEyes[id] = true
		}
	}
	tb.World.Mu.RUnlock()
	preDrops := tb.snapshotItemDropIDs()

	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))

	// Track the newly spawned eye_of_ender entity through its full ~3.5-4s flight until it despawns.
	var trackedID int32 = -1
	var startPos, endPos [3]float64
	var minY, maxY float64
	samples := 0
	spawnDeadline := time.Now().Add(1200 * time.Millisecond)
	flightDeadline := time.Now().Add(5500 * time.Millisecond)

	for time.Now().Before(flightDeadline) {
		if ctx.Err() != nil {
			break
		}
		tb.World.Mu.RLock()
		if trackedID < 0 {
			for id, e := range tb.World.Entities {
				if e.TypeName == "eye_of_ender" && !existingEyes[id] {
					trackedID = id
					startPos = [3]float64{e.X, e.Y, e.Z}
					endPos = startPos
					minY, maxY = e.Y, e.Y
					samples = 1
					break
				}
			}
		} else {
			e, exists := tb.World.Entities[trackedID]
			if exists {
				endPos = [3]float64{e.X, e.Y, e.Z}
				if e.Y < minY {
					minY = e.Y
				}
				if e.Y > maxY {
					maxY = e.Y
				}
				samples++
			} else {
				tb.World.Mu.RUnlock()
				break
			}
		}
		tb.World.Mu.RUnlock()

		if trackedID < 0 && time.Now().After(spawnDeadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	tb.syncInventoryNow()
	eyesLeft := tb.countInvItem("ender_eye")

	if trackedID < 0 {
		heldAfter := tb.World.HeldItem()
		if heldAfter.Name == heldBefore.Name && heldAfter.Count == heldBefore.Count {
			return map[string]any{
				"ok":       false,
				"action":   "throw_ender_eye",
				"reason":   "no_stronghold_in_dimension",
				"eyesLeft": eyesLeft,
				"hint":     "末影之眼未飞出（当前维度可能没有要塞，或操作被阻挡）。",
			}
		}
		return map[string]any{
			"ok":       false,
			"action":   "throw_ender_eye",
			"reason":   "eye_not_observed",
			"eyesLeft": eyesLeft,
			"hint":     "已投出末影之眼，但未能观测到飞行轨迹。",
		}
	}

	// Wait briefly for drop spawn if the eye survived instead of shattering.
	select {
	case <-ctx.Done():
	case <-time.After(220 * time.Millisecond):
	}

	var dropPos *[3]int
	tb.World.Mu.RLock()
	for id, e := range tb.World.Entities {
		if e.TypeName == "item" && !preDrops[id] && dist3(e.X, e.Y, e.Z, endPos[0], endPos[1], endPos[2]) <= 8.0 {
			p := [3]int{int(math.Floor(e.X)), int(math.Floor(e.Y)), int(math.Floor(e.Z))}
			dropPos = &p
			break
		}
	}
	tb.World.Mu.RUnlock()

	dx := endPos[0] - startPos[0]
	dy := endPos[1] - startPos[1]
	dz := endPos[2] - startPos[2]
	horizDist := math.Hypot(dx, dz)
	dirLabel, bearing := compassDirection(dx, dz)
	goingDown := dy < -1.5 || (endPos[1] < py && horizDist < 6.0)

	res := map[string]any{
		"ok":         true,
		"action":     "throw_ender_eye",
		"startPos":   [3]float64{math.Round(startPos[0]*10) / 10, math.Round(startPos[1]*10) / 10, math.Round(startPos[2]*10) / 10},
		"endPos":     [3]float64{math.Round(endPos[0]*10) / 10, math.Round(endPos[1]*10) / 10, math.Round(endPos[2]*10) / 10},
		"dx":         math.Round(dx*10) / 10,
		"dy":         math.Round(dy*10) / 10,
		"dz":         math.Round(dz*10) / 10,
		"horizDist":  math.Round(horizDist*10) / 10,
		"direction":  dirLabel,
		"bearingDeg": bearing,
		"goingDown":  goingDown,
		"samples":    samples,
		"eyesLeft":   eyesLeft,
	}

	if dropPos != nil {
		res["shattered"] = false
		res["dropPos"] = *dropPos
		// Auto-collect the dropped ender_eye if it's close and reachable.
		if dist3(float64(dropPos[0])+0.5, float64(dropPos[1]), float64(dropPos[2])+0.5, px, py, pz) <= 18.0 {
			remaining := tb.collectNearbyDrops(ctx, float64(dropPos[0])+0.5, float64(dropPos[1]), float64(dropPos[2])+0.5, 5.0, 2, preDrops)
			res["collectedDrop"] = len(remaining) == 0
			res["eyesLeft"] = tb.countInvItem("ender_eye")
		}
	} else {
		res["shattered"] = true
	}

	if goingDown {
		res["hint"] = fmt.Sprintf("末影之眼向地下俯冲（终点 [%.0f,%.0f,%.0f]，dy=%.1f）。", endPos[0], endPos[1], endPos[2], dy)
	} else if horizDist >= 1.0 {
		res["hint"] = fmt.Sprintf("末影之眼飞向 %s（方位角 %d°，水平位移 dx=%.1f, dz=%.1f）。", dirLabel, bearing, dx, dz)
	} else {
		res["hint"] = "末影之眼几乎在原地悬停。"
	}
	return res
}

func isBeneficialPotion(potion string) bool {
	p := strings.TrimPrefix(strings.TrimPrefix(potion, "long_"), "strong_")
	switch p {
	case "healing", "regeneration", "swiftness", "fire_resistance", "slow_falling",
		"strength", "invisibility", "night_vision", "water_breathing", "leaping", "turtle_master", "luck":
		return true
	default:
		return false
	}
}

func (tb *Toolbox) throwSplashPotion(args map[string]any) map[string]any {
	held := tb.World.HeldItem()
	aimMode := "forward"
	if isBeneficialPotion(held.Potion) || strings.EqualFold(strArg(args, "target"), "self") {
		tb.World.Mu.RLock()
		yaw := tb.World.Yaw
		tb.World.Mu.RUnlock()
		tb.Ctrl.LookAngles(yaw, 82.0)
		aimMode = "self_feet"
	} else if tgt := strArg(args, "target"); tgt != "" {
		if e := tb.findEntityByName(tgt, 14); e != nil {
			tb.Ctrl.LookAt(e.X, e.Y+1.0, e.Z)
			aimMode = "target:" + e.TypeName
		}
	} else if e := tb.findNearestHostile(12, ""); e != nil {
		tb.Ctrl.LookAt(e.X, e.Y+1.0, e.Z)
		aimMode = "hostile:" + e.TypeName
	}
	time.Sleep(60 * time.Millisecond)
	tb.World.Mu.RLock()
	yaw, pitch := tb.World.Yaw, tb.World.Pitch
	tb.World.Mu.RUnlock()
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
	time.Sleep(350 * time.Millisecond)
	tb.syncInventoryNow()
	return map[string]any{
		"ok":      true,
		"action":  "throw_potion",
		"item":    held.Name,
		"potion":  held.Potion,
		"aimMode": aimMode,
	}
}

func (tb *Toolbox) useFishingRod(ctx context.Context) map[string]any {
	tb.Ctrl.Stop()
	tb.World.Mu.RLock()
	yaw, pitch := tb.World.Yaw, tb.World.Pitch
	existing := make(map[int32]bool)
	for id, e := range tb.World.Entities {
		if e.TypeName == "fishing_bobber" {
			existing[id] = true
		}
	}
	tb.World.Mu.RUnlock()
	preInv := tb.World.InvSummary()

	// Cast line.
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))

	var bobberID int32 = -1
	var settledY float64
	settled := false
	bite := false
	castAt := time.Now()
	deadline := castAt.Add(22 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			break
		}
		tb.World.Mu.RLock()
		if bobberID < 0 {
			for id, e := range tb.World.Entities {
				if e.TypeName == "fishing_bobber" && !existing[id] {
					bobberID = id
					settledY = e.Y
					break
				}
			}
		} else {
			e, exists := tb.World.Entities[bobberID]
			if !exists {
				tb.World.Mu.RUnlock()
				break
			}
			if !settled && time.Since(castAt) > 1500*time.Millisecond && math.Abs(e.VY) < 0.04 {
				settled = true
				settledY = e.Y
			} else if settled && (e.VY < -0.18 || (settledY-e.Y) >= 0.25) {
				bite = true
				tb.World.Mu.RUnlock()
				break
			}
		}
		tb.World.Mu.RUnlock()
		if bobberID < 0 && time.Since(castAt) > 2*time.Second {
			break
		}
		time.Sleep(60 * time.Millisecond)
	}

	// Reel in.
	tb.World.Mu.RLock()
	ryaw, rpitch := tb.World.Yaw, tb.World.Pitch
	tb.World.Mu.RUnlock()
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(ryaw), pk.Float(rpitch)))
	time.Sleep(450 * time.Millisecond)
	tb.syncInventoryNow()
	gained := diffInvSummary(preInv, tb.World.InvSummary())
	return map[string]any{
		"ok":     bite || len(gained) > 0,
		"action": "fish",
		"bite":   bite,
		"gained": gained,
	}
}

// useEat eats one item by default; until_full=true or count>1 loops locally until full/requested
// count/context cancellation/no food remains, avoiding repeated LLM eat calls.
func (tb *Toolbox) useEat(ctx context.Context, args map[string]any) map[string]any {
	untilFull := boolArg(args, "until_full", false)
	count := intArg(args, "count", 1)
	if untilFull {
		count = 64
	}
	if count < 1 {
		count = 1
	}
	if count > 64 {
		count = 64
	}
	if count == 1 && !untilFull {
		return tb.useEatOnce(ctx, args)
	}
	ateItems := []string{}
	var last map[string]any
	for i := 0; i < count; i++ {
		if ctx.Err() != nil {
			break
		}
		if untilFull {
			tb.World.Mu.RLock()
			curFood := tb.World.Food
			tb.World.Mu.RUnlock()
			if curFood >= 20 {
				break
			}
		}
		res := tb.useEatOnce(ctx, args)
		last = res
		if okv, _ := res["ok"].(bool); !okv {
			if len(ateItems) == 0 {
				return res
			}
			break
		}
		if already, _ := res["alreadyFull"].(bool); already {
			break
		}
		if nm, _ := res["ate"].(string); nm != "" {
			ateItems = append(ateItems, nm)
		}
		if count == 1 {
			break
		}
	}
	if len(ateItems) == 0 {
		if last != nil {
			return last
		}
		return map[string]any{"ok": false, "reason": "no_food", "hint": "没有可食用食物。"}
	}
	tb.World.Mu.RLock()
	finalFood := tb.World.Food
	tb.World.Mu.RUnlock()
	out := map[string]any{"ok": true, "ate": ateItems[len(ateItems)-1], "ate_items": ateItems, "count": len(ateItems), "food": finalFood}
	if last != nil {
		if fv, ok := last["food"]; ok {
			out["food"] = fv
		}
	}
	return out
}

func (tb *Toolbox) useEatOnce(ctx context.Context, args map[string]any) map[string]any {
	tb.World.Mu.RLock()
	oldFood := tb.World.Food
	tb.World.Mu.RUnlock()
	reqFood := normalizeItemKeyword(strArg(args, "item"))
	if reqFood != "" {
		if slot := tb.ensureInHotbar(func(n string) bool { return drinkDuration(n) > 0 && world.ItemKeywordMatches(n, reqFood) }); slot >= 0 {
			tb.selectHotbar(slot)
			held := tb.World.HeldItem().Name
			if dur := drinkDuration(held); dur > 0 {
				return tb.drinkHeldItem(ctx, held, dur)
			}
		}
	}
	canEatWhenFull := reqFood == "golden_apple" || reqFood == "enchanted_golden_apple" || reqFood == "chorus_fruit" || reqFood == "milk_bucket" || reqFood == "honey_bottle"
	if oldFood >= 20 && !canEatWhenFull {
		return map[string]any{"ok": true, "alreadyFull": true, "food": 20, "hint": "饱食度已满，不用再吃了。"}
	}
	slot := -1
	if kw := reqFood; kw != "" {
		slot = tb.ensureInHotbar(func(n string) bool { return world.FoodNames[n] && n == kw })
		if slot < 0 {
			slot = tb.ensureInHotbar(func(n string) bool { return world.FoodNames[n] && world.ItemKeywordMatches(n, kw) })
		}
	}
	if slot < 0 && reqFood != "" {
		// Explicit item was requested: report factual inventory instead of silently eating something else.
		type fc struct {
			n string
			c int
		}
		var avail []fc
		for n, c := range tb.World.InvSummary() {
			if c > 0 && world.FoodNames[n] {
				avail = append(avail, fc{n, c})
			}
		}
		sort.Slice(avail, func(i, j int) bool { return avail[i].n < avail[j].n })
		var parts []string
		for i, a := range avail {
			if i >= 8 {
				break
			}
			parts = append(parts, fmt.Sprintf("%s×%d", a.n, a.c))
		}
		hint := fmt.Sprintf("背包里没有 %s。", reqFood)
		if len(parts) > 0 {
			hint += "现有可食用物品：" + strings.Join(parts, "、") + "；可换用其中一种或留空 item 让我选最优食物。"
		} else {
			hint += "背包里也没有其他可食用物品。"
		}
		return map[string]any{"ok": false, "reason": "no_food", "item": reqFood, "hint": hint}
	}
	if slot < 0 {
		if best := tb.bestFoodName(); best != "" {
			slot = tb.ensureInHotbar(func(n string) bool { return n == best })
		}
	}
	if slot < 0 {
		slot = tb.ensureInHotbar(func(n string) bool { return foodPriority(n) > 0 })
	}
	if slot < 0 {
		return map[string]any{"ok": false, "reason": "no_food", "hint": "背包里没有安全可食用的食物（已自动过滤腐肉/蜘蛛眼/毒马铃薯/河豚等负面食物）。"}
	}
	tb.Ctrl.Stop()
	tb.selectHotbar(slot)
	heldBefore := tb.World.HeldItem()
	ateName := heldBefore.Name
	tb.World.Mu.RLock()
	yaw, pitch := tb.World.Yaw, tb.World.Pitch
	tb.World.Mu.RUnlock()

	maxWait := 1900 * time.Millisecond
	if ateName == "honey_bottle" {
		maxWait = 2300 * time.Millisecond
	} else if ateName == "dried_kelp" {
		maxWait = 1050 * time.Millisecond
	}

	// Lower reflex offhand shield if raised, and mark main hand busy so 20Hz tick reflex never cancels eating.
	tb.World.Mu.Lock()
	wasShield := tb.World.ReflexShieldUp
	tb.World.ReflexShieldUp = false
	tb.World.UsingMainHand = true
	tb.World.Mu.Unlock()
	if wasShield {
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(proto.PlayerActionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
		time.Sleep(40 * time.Millisecond)
	}
	defer func() {
		tb.World.Mu.Lock()
		tb.World.UsingMainHand = false
		tb.World.Mu.Unlock()
	}()

	tb.World.SetEating(int(maxWait.Milliseconds()))
	defer tb.World.ClearEating()
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			break
		}
		tb.World.Mu.RLock()
		curFood := tb.World.Food
		tb.World.Mu.RUnlock()
		curHeld := tb.World.HeldItem()
		if curFood > oldFood || curHeld.Name != heldBefore.Name || curHeld.Count < heldBefore.Count {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
	time.Sleep(80 * time.Millisecond)
	tb.World.Mu.RLock()
	newFood := tb.World.Food
	tb.World.Mu.RUnlock()
	curHeld := tb.World.HeldItem()
	consumed := curHeld.Name != heldBefore.Name || curHeld.Count < heldBefore.Count
	if newFood <= oldFood && !consumed {
		return map[string]any{"ok": false, "reason": "eat_failed", "item": ateName, "food": newFood, "hint": "进食未生效（可能被打断或当前不可食用）。"}
	}
	return map[string]any{"ok": true, "ate": ateName, "food": newFood}
}

// simulateBow2D steps vanilla MC full-draw arrow physics (v0=3.0, drag=0.99/tick, g=0.05/tick^2)
// in the vertical plane (horiz distance r, vertical offset y from eyeY-0.1) and returns the arrow's
// vertical height y when it reaches horizontal distance targetHoriz (with linear interpolation on the
// crossing tick), plus whether it reached targetHoriz before falling well below targetY.
func simulateBow2D(elevRad, targetHoriz, targetDY float64) (yAtTarget float64, flightTicks float64, reached bool) {
	const v0 = 3.0
	vr := math.Cos(elevRad) * v0
	vy := math.Sin(elevRad) * v0
	r, y := 0.0, -0.1
	for tick := 1; tick <= 120; tick++ {
		pr, py := r, y
		r += vr
		y += vy
		if r >= targetHoriz {
			frac := 1.0
			if r > pr {
				frac = (targetHoriz - pr) / (r - pr)
			}
			return py + (y-py)*frac, float64(tick-1) + frac, true
		}
		vr *= 0.99
		vy = vy*0.99 - 0.05
		if vr < 0.05 || (vy < 0 && y < targetDY-30) {
			break
		}
	}
	return y, 120, false
}

// solveBowElevation refines a vanilla drag+gravity elevation angle (radians) so the arrow
// crosses targetHoriz at height targetDY (relative to eyeY). If highArc is false it solves
// the flat/direct trajectory; if highArc is true it solves the lobbing trajectory over cover.
func solveBowElevation(targetHoriz, targetDY float64, highArc bool) (float64, bool) {
	const v = 3.0
	const g = 0.05
	v2 := v * v
	v4 := v2 * v2
	disc := v4 - g*(g*targetHoriz*targetHoriz+2*targetDY*v2)

	// Bracket search over elevation angles using exact vanilla drag+gravity simulation.
	// Find the elevation that maximizes y at targetHoriz (~45° in vacuum, ~40-44° with drag),
	// then bisect either below it (low arc) or above it (high arc).
	lo, hi := -85.0*math.Pi/180.0, 85.0*math.Pi/180.0
	bestPeakAng := 42.0 * math.Pi / 180.0
	bestPeakY := -1e9
	for deg := -60.0; deg <= 82.0; deg += 4.0 {
		ang := deg * math.Pi / 180.0
		y, _, ok := simulateBow2D(ang, targetHoriz, targetDY)
		if ok && y > bestPeakY {
			bestPeakY = y
			bestPeakAng = ang
		}
	}
	if bestPeakY < targetDY-0.5 {
		if disc >= 0 && !highArc {
			return math.Atan((v2 - math.Sqrt(disc)) / (g * targetHoriz)), false
		}
		return bestPeakAng, false
	}
	if !highArc {
		hi = bestPeakAng
		// Find a lower bound whose y <= targetDY
		for a := hi; a >= lo; a -= 4.0 * math.Pi / 180.0 {
			y, _, ok := simulateBow2D(a, targetHoriz, targetDY)
			if !ok || y <= targetDY {
				lo = a
				break
			}
		}
		for iter := 0; iter < 16; iter++ {
			mid := 0.5 * (lo + hi)
			y, _, ok := simulateBow2D(mid, targetHoriz, targetDY)
			if !ok || y < targetDY {
				lo = mid
			} else {
				hi = mid
			}
		}
		return 0.5 * (lo + hi), true
	}
	// High arc: y decreases as angle increases above bestPeakAng.
	lo = bestPeakAng
	for a := lo; a <= hi; a += 4.0 * math.Pi / 180.0 {
		y, _, ok := simulateBow2D(a, targetHoriz, targetDY)
		if !ok || y <= targetDY {
			hi = a
			break
		}
	}
	for iter := 0; iter < 16; iter++ {
		mid := 0.5 * (lo + hi)
		y, _, ok := simulateBow2D(mid, targetHoriz, targetDY)
		if ok && y > targetDY {
			lo = mid
		} else {
			hi = mid
		}
	}
	return 0.5 * (lo + hi), true
}

func calcBowAnglesArc(eyeX, eyeY, eyeZ, targetX, targetY, targetZ float64, highArc bool) (yaw, pitch float32) {
	dx := targetX - eyeX
	dy := targetY - eyeY
	dz := targetZ - eyeZ
	horiz := math.Hypot(dx, dz)
	yaw = float32(math.Atan2(-dx, dz) * 180.0 / math.Pi)
	if horiz < 0.1 {
		if dy >= 0 {
			return yaw, -90
		}
		return yaw, 90
	}
	angleRad, _ := solveBowElevation(horiz, dy, highArc)
	pitch = float32(-angleRad * 180.0 / math.Pi)
	if pitch < -89 {
		pitch = -89
	} else if pitch > 89 {
		pitch = 89
	}
	return yaw, pitch
}

// checkBowArcClear simulates the vanilla full-draw arrow parabola (v0=3.0, drag=0.99/tick, g=0.05/tick^2)
// with 2 substeps per tick to verify the arrow will not clip a ceiling, wall, or pillar rim along its actual arc.
func checkBowArcClear(w *world.World, eyeX, eyeY, eyeZ, targetX, targetY, targetZ float64, yawDeg, pitchDeg float32) (bool, *spatial.NotableBlock) {
	targetDist := dist3(targetX, targetY, targetZ, eyeX, eyeY, eyeZ)
	if w == nil || targetDist <= 1.2 {
		return true, nil
	}
	targetHoriz := math.Hypot(targetX-eyeX, targetZ-eyeZ)
	yawRad := float64(yawDeg) * math.Pi / 180.0
	pitchRad := float64(pitchDeg) * math.Pi / 180.0
	const v0 = 3.0
	vx := -math.Sin(yawRad) * math.Cos(pitchRad) * v0
	vy := -math.Sin(pitchRad) * v0
	vz := math.Cos(yawRad) * math.Cos(pitchRad) * v0

	x, y, z := eyeX, eyeY-0.1, eyeZ
	stopHoriz := targetHoriz - 0.65
	if stopHoriz < 0.3 {
		stopHoriz = 0.3
	}
	maxTicks := int(math.Ceil(targetDist/1.6)) + 16
	if maxTicks > 100 {
		maxTicks = 100
	}
	const substeps = 6
	for tick := 0; tick < maxTicks; tick++ {
		for sub := 0; sub < substeps; sub++ {
			x += vx / substeps
			y += vy / substeps
			z += vz / substeps
			if dist3(x, y, z, targetX, targetY, targetZ) <= 0.9 {
				return true, nil
			}
			horizTraveled := math.Hypot(x-eyeX, z-eyeZ)
			if targetHoriz > 1.0 && horizTraveled >= stopHoriz {
				return true, nil
			}
			bx, by, bz := int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z))
			st := w.GetBlockState(bx, by, bz)
			if spatial.IsBlockingLOSState(st) {
				return false, &spatial.NotableBlock{
					Block: proto.BlockNameByState(st),
					Pos:   [3]int{bx, by, bz},
				}
			}
		}
		vx *= 0.99
		vy = vy*0.99 - 0.05
		vz *= 0.99
	}
	return true, nil
}

// leadBowTarget applies first-order velocity lead for moving targets.
func leadBowTarget(ex, aimY, ez, vx, vy, vz float64, freshVel bool, dist float64) (float64, float64, float64) {
	if !freshVel || dist < 3.0 {
		return ex, aimY, ez
	}
	flightTicks := dist / 2.7
	if flightTicks > 18.0 {
		flightTicks = 18.0
	}
	return ex + vx*flightTicks, aimY + vy*flightTicks, ez + vz*flightTicks
}

func targetCenterHeight(typeName string) float64 {
	if p, ok := proto.EntityProps(typeName); ok && p.Height > 0 {
		h := float64(p.Height) * 0.52
		if h > 2.2 {
			h = 2.2
		}
		return h
	}
	return 0.9
}

// findRangedTarget locates a hostile (or explicitly named) entity within maxDist with NO altitude cap.
func (tb *Toolbox) findRangedTarget(maxDist float64, wanted string) *world.Entity {
	px, py, pz := tb.World.Pos()
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	if refID, ok := parseEntityRefID(wanted); ok {
		if e, exists := tb.World.Entities[refID]; exists && e != nil && e.ID != tb.World.EntityID &&
			e.TypeName != "player" && e.TypeName != "item" && e.TypeName != "experience_orb" {
			if dist3(e.X, e.Y, e.Z, px, py, pz) <= maxDist {
				cp := *e
				return &cp
			}
		}
		return nil
	}
	var best *world.Entity
	bestDist := maxDist
	for _, e := range tb.World.Entities {
		if e.ID == tb.World.EntityID || e.TypeName == "player" || e.TypeName == "item" || e.TypeName == "experience_orb" {
			continue
		}
		if wanted != "" {
			if !strings.Contains(strings.ToLower(e.TypeName), wanted) {
				continue
			}
		} else if !world.HostileNames[e.TypeName] && e.TypeName != "ender_dragon" && e.TypeName != "ghast" && e.TypeName != "end_crystal" {
			continue
		}
		d := dist3(e.X, e.Y, e.Z, px, py, pz)
		if d < bestDist {
			bestDist = d
			cp := *e
			best = &cp
		}
	}
	return best
}

func (tb *Toolbox) countArrowsInInv() int {
	inv := tb.World.InvSummary()
	return inv["arrow"] + inv["spectral_arrow"] + inv["tipped_arrow"]
}

func (tb *Toolbox) hasArrowsInInv() bool {
	return tb.countArrowsInInv() > 0
}

func (tb *Toolbox) useBowAttack(ctx context.Context, target *world.Entity, bowSlot int, maxShots int) map[string]any {
	preDrops := tb.snapshotItemDropIDs()
	tb.World.Mu.Lock()
	wasShield := tb.World.ReflexShieldUp
	tb.World.ReflexShieldUp = false
	tb.World.UsingMainHand = true
	tb.World.Mu.Unlock()
	if wasShield && tb.Client != nil && tb.Ctrl != nil {
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(proto.PlayerActionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
		time.Sleep(40 * time.Millisecond)
	}
	defer func() {
		tb.World.Mu.Lock()
		tb.World.UsingMainHand = false
		tb.World.Mu.Unlock()
	}()
	shots := 0
	var lastDist float64
	lastEX, lastEY, lastEZ := target.X, target.Y, target.Z
	var losBlocker any
	losBlocked := false
	selectedBow := false

	for i := 0; i < maxShots; i++ {
		if ctx.Err() != nil {
			break
		}
		if tb.countArrowsInInv() <= 0 {
			break
		}
		tb.World.Mu.RLock()
		e, exists := tb.World.Entities[target.ID]
		var ex, ey, ez, evx, evy, evz float64
		freshVel := false
		if exists {
			ex, ey, ez = e.X, e.Y, e.Z
			evx, evy, evz = e.VX, e.VY, e.VZ
			freshVel = !e.LastMoveAt.IsZero() && time.Since(e.LastMoveAt) < 400*time.Millisecond
		}
		px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
		tb.World.Mu.RUnlock()
		if !exists {
			break
		}
		lastEX, lastEY, lastEZ = ex, ey, ez
		lastDist = dist3(ex, ey, ez, px, py, pz)
		if lastDist > 105 {
			break
		}

		aimY := ey + targetCenterHeight(target.TypeName)
		leadX, leadY, leadZ := leadBowTarget(ex, aimY, ez, evx, evy, evz, freshVel, lastDist)
		useHighArc := false
		yaw, pitch := calcBowAnglesArc(px, py+1.62, pz, leadX, leadY, leadZ, false)
		if tb.World != nil {
			// Arrows travel in a parabolic arc, NOT a straight line: validate the actual ballistic
			// trajectory directly (avoiding false los_blocked rejections from pillar rims / cover edges).
			// If the direct low arc clips an obstacle at medium/long range, try a practical high-arc lob (<= 62°).
			if arcClear, arcBlocker := checkBowArcClear(tb.World, px, py+1.62, pz, leadX, leadY, leadZ, yaw, pitch); !arcClear {
				horiz := math.Hypot(leadX-px, leadZ-pz)
				hy, hp := calcBowAnglesArc(px, py+1.62, pz, leadX, leadY, leadZ, true)
				highClear := false
				if horiz >= 10 && hp >= -62 {
					highClear, _ = checkBowArcClear(tb.World, px, py+1.62, pz, leadX, leadY, leadZ, hy, hp)
				}
				if highClear {
					yaw, pitch = hy, hp
					useHighArc = true
				} else {
					losBlocked = true
					losBlocker = arcBlocker
					if shots == 0 {
						return map[string]any{
							"ok":         false,
							"reason":     "arc_blocked",
							"mode":       "bow",
							"target":     target.TypeName,
							"dist":       math.Round(lastDist*10) / 10,
							"blocker":    arcBlocker,
							"arrowsLeft": tb.countArrowsInInv(),
							"hint":       "箭矢抛物线被方块遮挡，请换开阔站位或挖开遮挡方块。",
						}
					}
					break
				}
			}
		}

		if !selectedBow {
			tb.selectHotbar(bowSlot)
			time.Sleep(80 * time.Millisecond)
			selectedBow = true
		}

		tb.World.Mu.Lock()
		tb.World.Yaw, tb.World.Pitch = yaw, pitch
		tb.World.Mu.Unlock()
		if tb.Client != nil {
			// Wait 1 physics tick so physics.go:Step() sends the single per-tick MovePlayerPosRot + ClientTickEnd
			// (MC 26.4.1 kicks with invalid_player_movement if >=2 MovePlayer packets arrive before ClientTickEnd!).
			time.Sleep(55 * time.Millisecond)
		}
		// Start drawing bow (main hand = 0); C2SPlayUseItem also embeds exact (yaw, pitch).
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))

		// Hold draw for 1.05s (full charge = 20 ticks), tracking target's live motion mid-draw.
		for tick := 0; tick < 5; tick++ {
			select {
			case <-ctx.Done():
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
				goto doneBow
			case <-time.After(210 * time.Millisecond):
			}
			tb.World.Mu.RLock()
			if live, ok := tb.World.Entities[target.ID]; ok {
				ex, ey, ez = live.X, live.Y, live.Z
				evx, evy, evz = live.VX, live.VY, live.VZ
				freshVel = !live.LastMoveAt.IsZero() && time.Since(live.LastMoveAt) < 400*time.Millisecond
			}
			px, py, pz = tb.World.X, tb.World.Y, tb.World.Z
			tb.World.Mu.RUnlock()
			liveDist := dist3(ex, ey, ez, px, py, pz)
			leadX, leadY, leadZ = leadBowTarget(ex, ey+targetCenterHeight(target.TypeName), ez, evx, evy, evz, freshVel, liveDist)
			yaw, pitch = calcBowAnglesArc(px, py+1.62, pz, leadX, leadY, leadZ, useHighArc)
			tb.World.Mu.Lock()
			tb.World.Yaw, tb.World.Pitch = yaw, pitch
			tb.World.Mu.Unlock()
		}

		// Release fully charged arrow!
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
		shots++
		// Brief pause for arrow flight / hit registration
		select {
		case <-ctx.Done():
			goto doneBow
		case <-time.After(450 * time.Millisecond):
		}
	}

doneBow:
	tb.World.Mu.RLock()
	_, stillAlive := tb.World.Entities[target.ID]
	hp := world.DisplayHP(tb.World.Health)
	tb.World.Mu.RUnlock()
	res := map[string]any{
		"ok":         shots > 0 || !stillAlive,
		"mode":       "bow",
		"target":     target.TypeName,
		"shots":      shots,
		"defeated":   !stillAlive,
		"hp":         hp,
		"arrowsLeft": tb.countArrowsInInv(),
	}
	if losBlocked {
		res["losBlocked"] = true
		res["blocker"] = losBlocker
	}
	if !stillAlive && lastDist <= 10 && hp > 6 && tb.Ctrl != nil {
		remaining := tb.collectNearbyDrops(ctx, lastEX, lastEY, lastEZ, 6.0, 5, preDrops)
		if len(remaining) > 0 {
			res["drops"] = remaining
		}
	}
	return res
}

// weaponAttackCooldown returns exact vanilla MC 26.4.1 full-charge melee attack cooldown
// derived directly from ItemRuntimeProps.AttackSpeed (base 4.0 attacks/sec + item modifier).
func weaponAttackCooldown(held string) time.Duration {
	h := strings.TrimPrefix(strings.ToLower(held), "minecraft:")
	if p, ok := proto.ItemProps(h); ok && p.AttackSpeed != 0 {
		effSpeed := 4.0 + float64(p.AttackSpeed)
		if effSpeed < 0.25 {
			effSpeed = 0.25
		}
		return time.Duration(math.Round(1000.0/effSpeed)) * time.Millisecond
	}
	return 250 * time.Millisecond // bare hand / 4.0 attacks/sec
}

func isCloseMeleeMobType(t string) bool {
	switch t {
	case "zombie", "husk", "drowned", "zombie_villager", "creeper", "spider", "cave_spider",
		"slime", "magma_cube", "silverfish", "endermite", "vindicator", "zombified_piglin",
		"piglin", "hoglin", "zoglin", "wolf", "polar_bear", "enderman", "wither_skeleton":
		return true
	}
	return false
}

func shouldUseBowAttack(targetType string, initDist, dy float64, canShoot, wantBow, wantMelee bool) bool {
	if !canShoot || wantMelee || targetType == "enderman" || targetType == "breeze" {
		return false
	}
	if wantBow {
		return true
	}
	switch targetType {
	case "ghast", "ender_dragon", "phantom", "end_crystal":
		return true
	}
	// Never stand still drawing a 1.1s bow while a ground melee mob rushes into our face!
	// Engage ground melee mobs with sword/axe knockback up to 9.0m on level terrain.
	if isCloseMeleeMobType(targetType) && initDist <= 9.0 && math.Abs(dy) <= 2.5 {
		return false
	}
	// For ranged mobs (skeleton/blaze/pillager), prefer melee once already in close quarters.
	if initDist <= 4.8 && math.Abs(dy) <= 2.5 {
		return false
	}
	return true
}

func (tb *Toolbox) useAttack(ctx context.Context, args map[string]any) map[string]any {
	if tb.World != nil {
		tb.World.Mu.RLock()
		dead := tb.World.Health <= 0
		tb.World.Mu.RUnlock()
		if dead {
			return map[string]any{
				"ok":     false,
				"reason": "dead",
				"hp":     0,
				"hint":   "当前已死亡，无法发起攻击。",
			}
		}
	}
	wanted := strings.ToLower(strArg(args, "target"))
	reqItem := normalizeItemKeyword(strArg(args, "item"))
	wantBow := reqItem == "bow"
	wantCrossbow := reqItem == "crossbow"
	wantMelee := reqItem != "" && reqItem != "bow" && reqItem != "crossbow"
	bowSlot := tb.ensureInHotbar(func(n string) bool { return n == "bow" })
	crossbowSlot := tb.ensureInHotbar(func(n string) bool { return n == "crossbow" })
	hasArrows := tb.hasArrowsInInv()
	// Fail-fast on explicit ranged weapon request when weapon or ammunition is missing (never silently
	// mutate into melee and return a contradictory "out_of_melee_reach: please use a bow" hint!).
	if wantBow {
		if bowSlot < 0 {
			return map[string]any{"ok": false, "reason": "no_weapon", "item": "bow", "hint": "背包里没有弓（bow），请改用近战武器或先制作弓。"}
		}
		if !hasArrows {
			return map[string]any{"ok": false, "reason": "no_arrows", "item": "bow", "hint": "背包里没有箭矢（arrow），无法使用弓远程射击；请改用近战武器贴近攻击或先补充箭矢。"}
		}
	}
	if wantCrossbow {
		if crossbowSlot < 0 {
			return map[string]any{"ok": false, "reason": "no_weapon", "item": "crossbow", "hint": "背包里没有弩（crossbow），请改用近战武器或先获取弩。"}
		}
		if !hasArrows {
			return map[string]any{"ok": false, "reason": "no_arrows", "item": "crossbow", "hint": "背包里没有箭矢（arrow），无法给弩装填射击；请改用近战武器或先补充箭矢。"}
		}
	}
	canShoot := (bowSlot >= 0 || crossbowSlot >= 0) && hasArrows

	// 1. Prefer melee-range target first; if none (or flying/distant), search full 3D 64-block ranged sphere!
	target := tb.findNearestHostile(18, wanted)
	if target == nil && wanted != "" {
		if e := tb.findEntityByName(wanted, 18); e != nil && e.TypeName != "player" && e.TypeName != "item" && e.TypeName != "experience_orb" {
			target = e
		}
	}
	if target == nil && canShoot {
		target = tb.findRangedTarget(100, wanted)
	}
	if target == nil {
		// Short-circuit Brain-Reflex combat race: if local reflex already killed this target
		// during LLM think latency, report clean success immediately instead of failing.
		if killedType, ok := tb.WasRecentlyKilledByReflex(wanted); ok {
			return map[string]any{
				"ok":                         true,
				"defeated":                   true,
				"already_defeated_by_reflex": true,
				"target":                     killedType,
				"hint":                       fmt.Sprintf("目标 %s 刚已被本地反射层击杀，无需重复攻击。", killedType),
			}
		}
		// Check if there IS a flying/distant target out of melee reach when lacking bow/arrows.
		if far := tb.findRangedTarget(100, wanted); far != nil {
			px, py, pz := tb.World.Pos()
			return map[string]any{
				"ok":     false,
				"reason": "out_of_melee_reach",
				"target": far.TypeName,
				"dist":   math.Round(dist3(far.X, far.Y, far.Z, px, py, pz)*10) / 10,
				"dy":     math.Round((far.Y-py)*10) / 10,
				"hint":   "目标在空中或较远处，需要背包里有弓（bow）和箭（arrow）才能远程射击。",
			}
		}
		return map[string]any{"ok": false, "reason": "no_target", "hint": "附近 100 格内没有可攻击目标。"}
	}

	// MC 1.21.4+ Creaking is completely invincible to direct damage; staring at it freezes it while you
	// locate and axe its creaking_heart block inside pale_oak logs!
	if target.TypeName == "creaking" {
		if tb.Ctrl != nil {
			tb.Ctrl.LookAt(target.X, target.Y+1.6, target.Z)
		}
		return map[string]any{
			"ok":     false,
			"reason": "creaking_invincible",
			"target": "creaking",
			"pos":    [3]int{int(math.Floor(target.X)), int(math.Floor(target.Y)), int(math.Floor(target.Z))},
			"hint":   "嘎枝 (creaking) 本体免疫一切伤害！请保持面向它（视线注视即可使其定身），不要背身逃跑，用 observe 寻找附近苍白橡木内的 creaking_heart（嘎枝之心）并用斧头挖除即可消灭它。",
		}
	}

	if wantBow && target.TypeName == "enderman" {
		return map[string]any{
			"ok":     false,
			"reason": "arrow_immune",
			"target": "enderman",
			"hint":   "末影人会瞬移躲避箭矢（免疫弓箭），请靠近后改用近战武器（剑/斧）攻击。",
		}
	}

	px, py, pz := tb.World.Pos()
	initDist := dist3(target.X, target.Y, target.Z, px, py, pz)
	// Wither becomes arrow-immune below 50% HP (Wither Armor phase).
	witherShielded := target.TypeName == "wither" && tb.World.BossHealth("wither") >= 0 && tb.World.BossHealth("wither") < 0.5
	if !witherShielded && (wantCrossbow || (bowSlot < 0 && crossbowSlot >= 0 && shouldUseBowAttack(target.TypeName, initDist, target.Y-py, canShoot, true, wantMelee))) {
		shots := int(numArg(args, "count", 2))
		if shots < 1 {
			shots = 1
		}
		if shots > 5 {
			shots = 5
		}
		return tb.useCrossbowAttack(ctx, target, crossbowSlot, shots)
	}
	if !witherShielded && bowSlot >= 0 && shouldUseBowAttack(target.TypeName, initDist, target.Y-py, canShoot, wantBow, wantMelee) {
		shots := int(numArg(args, "count", 3))
		if shots < 1 {
			shots = 1
		} else if shots > 6 {
			shots = 6
		}
		bowRes := tb.useBowAttack(ctx, target, bowSlot, shots)
		// If bow shot was blocked by terrain/cover and target is reachable on foot, seamlessly fall back
		// to sword/axe melee rush instead of giving up with arc_blocked!
		if bowRes["ok"] == true || wantBow || bowRes["reason"] != "arc_blocked" || initDist > 18 || math.Abs(target.Y-py) > 4.5 {
			return bowRes
		}
	}

	if sword := tb.ensureInHotbar(func(n string) bool { return n == "netherite_sword" || n == "diamond_sword" }); sword >= 0 {
		tb.selectHotbar(sword)
	} else if sword := tb.ensureInHotbar(func(n string) bool { return proto.ItemHasTag(n, proto.ItemTagSword) || n == "trident" || n == "mace" }); sword >= 0 {
		tb.selectHotbar(sword)
	} else if spear := tb.ensureInHotbar(func(n string) bool { return proto.ItemHasTag(n, proto.ItemTagSpear) }); spear >= 0 {
		tb.selectHotbar(spear)
	} else if axe := tb.ensureInHotbar(func(n string) bool { return proto.ItemHasTag(n, proto.ItemTagAxe) }); axe >= 0 {
		tb.selectHotbar(axe)
	}

	swingDelay := weaponAttackCooldown(tb.World.HeldItem().Name) + 25*time.Millisecond

	tb.World.Mu.RLock()
	startDeathSeq := tb.World.DeathSeq
	tb.World.Mu.RUnlock()
	preDrops := tb.snapshotItemDropIDs()

	isStaticNonLiving := target.TypeName == "item_frame" || target.TypeName == "glow_item_frame" ||
		target.TypeName == "painting" || target.TypeName == "armor_stand" || target.TypeName == "leash_knot"
	attackDeadline := time.Now().Add(25 * time.Second)

	hits := 0
	lastHitAt := time.Now()
	lastDist := initDist
	lastTargetPos := [3]int{int(math.Floor(target.X)), int(math.Floor(target.Y)), int(math.Floor(target.Z))}
	lastMoveBlocked := false
	deadStop := false

	// Natural combat termination: target defeated, self dead/respawned, target escaped, self low HP (<=6),
	// non-living entity hit cap, 25s total combat cap, or unable to land a hit for 4.5s continuously.
	for {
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
		curHP := tb.World.Health
		curDeathSeq := tb.World.DeathSeq
		tb.World.Mu.RUnlock()
		if !exists {
			break
		}
		if curHP <= 0 || curDeathSeq > startDeathSeq {
			deadStop = true
			break
		}
		if isStaticNonLiving && hits >= 2 {
			break
		}
		if time.Now().After(attackDeadline) {
			break
		}
		// Count nearby active hostiles so melee combat adapts dynamically:
		// - Safe 1v1 (HP >= 12, 1 hostile, outer reach) -> jump-crit (+50% dmg)
		// - Multi-mob / low HP / creeper / close-in -> W-Tap sprint-knockback + active S-Tap kiting + shield weave!
		nearbyHostileCnt := 0
		hasOffhandShield := false
		tb.World.Mu.RLock()
		for _, other := range tb.World.Entities {
			if other == nil || other.ID == tb.World.EntityID {
				continue
			}
			if (world.HostileNames[other.TypeName] || other.TypeName == "ender_dragon") &&
				dist3(other.X, other.Y, other.Z, px, py, pz) <= 8.0 {
				nearbyHostileCnt++
			}
		}
		hasOffhandShield = tb.World.Inv[45].Count > 0 && tb.World.Inv[45].Name == "shield" && !tb.World.IsItemOnCooldownLocked("shield", time.Now())
		tb.World.Mu.RUnlock()

		if time.Since(lastHitAt) >= 4500*time.Millisecond {
			break
		}
		tb.World.Mu.RLock()
		onGndNow := tb.World.OnGround
		sneakNow := tb.World.Sneaking
		tb.World.Mu.RUnlock()
		eyeH := 1.62
		if sneakNow {
			eyeH = 1.27
		}
		d, aimX, aimY, aimZ := motion.EyeToAABB(px, py+eyeH, pz, motion.EntityHitbox(e))
		lastDist = d
		lastTargetPos = [3]int{int(math.Floor(ex)), int(math.Floor(ey)), int(math.Floor(ez))}
		if d > 20 || math.Abs(ey-py) > 6.5 {
			break
		}
		heldWeaponName := tb.World.HeldItem().Name
		isSpear := proto.ItemHasTag(heldWeaponName, proto.ItemTagSpear)
		isMace := heldWeaponName == "mace"
		// Vanilla entity_interaction_range = 3.0m measured from player eye to target entity AABB!
		meleeApproach := 2.75
		meleeSwingMax := 3.05
		if isSpear {
			meleeApproach = 3.25
			meleeSwingMax = 3.65
		}
		if target.TypeName == "ender_dragon" {
			meleeApproach = 4.8
			meleeSwingMax = 5.8
		}
		ix0, iy0, iz0 := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
		canJumpSlashOverhead := onGndNow && ey >= py+2.0 && d <= meleeSwingMax+1.05 &&
			world.IsPassable(tb.World.GetBlockName(ix0, iy0+2, iz0))
		if d > meleeApproach && !canJumpSlashOverhead {
			if !onGndNow {
				// Wait briefly to land instead of running 4,000 Hz A* queries mid-air.
				landWait := time.Now().Add(350 * time.Millisecond)
				for time.Now().Before(landWait) && ctx.Err() == nil {
					tb.World.Mu.RLock()
					og := tb.World.OnGround
					tb.World.Mu.RUnlock()
					if og {
						break
					}
					time.Sleep(25 * time.Millisecond)
				}
			}
			prevDist := d
			stopRange := meleeApproach - 0.2
			if stopRange < 2.0 {
				stopRange = 2.0
			}
			mv := tb.Ctrl.Goto(ctx, ex, ey, ez, stopRange, 2500*time.Millisecond)
			lastMoveBlocked = !mv.OK && mv.Reason != "interrupted_by_damage"
			tb.World.Mu.RLock()
			e, exists = tb.World.Entities[target.ID]
			if exists {
				ex, ey, ez = e.X, e.Y, e.Z
			}
			px, py, pz = tb.World.X, tb.World.Y, tb.World.Z
			tb.World.Mu.RUnlock()
			if !exists {
				break
			}
			d, aimX, aimY, aimZ = motion.EyeToAABB(px, py+eyeH, pz, motion.EntityHitbox(e))
			lastDist = d
			lastTargetPos = [3]int{int(math.Floor(ex)), int(math.Floor(ey)), int(math.Floor(ez))}
			// Monotonic progress contract: never spin a dead Goto loop when unreachable terrain blocked approach!
			if d > meleeSwingMax && lastMoveBlocked && d >= prevDist-0.4 {
				break
			}
		}
		if d > meleeSwingMax && !canJumpSlashOverhead {
			break
		}
		lastMoveBlocked = false
		tb.Ctrl.LookAt(aimX, aimY, aimZ)

		// Release any active offhand shield cleanly BEFORE swinging (vanilla suppresses attacks while blocking!).
		tb.World.Mu.Lock()
		wasShield := tb.World.ReflexShieldUp
		tb.World.ReflexShieldUp = false
		tb.World.Mu.Unlock()
		if wasShield {
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(proto.PlayerActionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
			time.Sleep(40 * time.Millisecond)
		}

		// Pro melee technique selection:
		// - Creepers, multi-mob crowds, low HP (<12), or too-close enemies (d<=2.4m):
		//   W-Tap sprint-reset knockback pushes threats cleanly out of bite/blast range.
		// - Safe 1v1 at healthy HP (>=12) with outer spacing: jump-crit (+50% vanilla damage).
		tb.World.Mu.RLock()
		selfID := tb.World.EntityID
		onGnd := tb.World.OnGround
		spx, spy, spz := tb.World.X, tb.World.Y, tb.World.Z
		tb.World.Mu.RUnlock()
		ix, iy, iz := int(math.Floor(spx)), int(math.Floor(spy)), int(math.Floor(spz))
		feetBlk := tb.World.GetBlockName(ix, iy, iz)
		headroomOK := world.IsPassable(tb.World.GetBlockName(ix, iy+2, iz))

		useWTap := !isStaticNonLiving && !canJumpSlashOverhead && (target.TypeName == "creeper" || nearbyHostileCnt >= 2 || curHP < 12 || d <= 2.1 || !headroomOK)
		useCrit := (!isStaticNonLiving && !useWTap && onGnd && headroomOK &&
			!world.IsLiquid(feetBlk) && !world.IsClimbable(feetBlk) && tb.Ctrl != nil) || canJumpSlashOverhead

		if isMace && onGnd && !world.IsLiquid(feetBlk) && tb.Ctrl != nil {
			// MC 1.21+ Mace Smash: prefer Wind Charge launch (>2.5m fall -> massive smash + 0 fall damage!) or jump-smash!
			if wcSlot := tb.ensureInHotbar(func(n string) bool { return n == "wind_charge" }); wcSlot >= 0 && curHP >= 12 {
				origSlot := tb.World.HeldSlot
				tb.selectHotbar(wcSlot)
				tb.Ctrl.LookAngles(tb.World.Yaw, 88.0)
				tb.Ctrl.Jump(160 * time.Millisecond)
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(tb.World.Yaw), pk.Float(88.0)))
				tb.selectHotbar(origSlot)
				// Wait through the apex and descend into melee reach (<=3.6m and <=ey+2.2m) so Mace Smash
				// actually hits near landing instead of whiffing at the 8m apex!
				smashDeadline := time.Now().Add(1400 * time.Millisecond)
				for time.Now().Before(smashDeadline) && ctx.Err() == nil {
					tb.World.Mu.RLock()
					if live, ok := tb.World.Entities[target.ID]; ok {
						ex, ey, ez = live.X, live.Y, live.Z
					}
					cpx, cpy, cpz := tb.World.X, tb.World.Y, tb.World.Z
					falling := !tb.World.OnGround && tb.World.VY < -0.15
					landed := tb.World.OnGround
					tb.World.Mu.RUnlock()
					if landed {
						break
					}
					if falling && dist3(ex, ey, ez, cpx, cpy, cpz) <= 3.6 && cpy <= ey+2.2 {
						break
					}
					time.Sleep(30 * time.Millisecond)
				}
				tb.Ctrl.LookAt(ex, ey+1.0, ez)
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayAttack, pk.VarInt(target.ID)))
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPunch))
			} else {
				useCrit = true
				useWTap = false
			}
		}
		if isSpear && !isMace {
			// Spear kinetic momentum lunge benefits strongly from sprint approach (W-Tap).
			useWTap = !isStaticNonLiving && !world.IsLiquid(feetBlk)
		}
		if !(isMace && onGnd && !world.IsLiquid(feetBlk) && tb.Ctrl != nil && !useCrit) {
			if useWTap {
				// W-Tap: brief START_SPRINTING right before attack for full vanilla sprint-knockback,
				// then STOP_SPRINTING immediately so the next swing resets sprint-knockback too.
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerCommand, pk.VarInt(selfID), pk.VarInt(1), pk.VarInt(0)))
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayAttack, pk.VarInt(target.ID)))
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPunch))
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerCommand, pk.VarInt(selfID), pk.VarInt(2), pk.VarInt(0)))
			} else if useCrit {
				// Ensure not sprinting (vanilla forbids crits while sprinting), jump, wait until descending (VY < 0), then strike!
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerCommand, pk.VarInt(selfID), pk.VarInt(2), pk.VarInt(0)))
				tb.Ctrl.Jump(140 * time.Millisecond)
				critDeadline := time.Now().Add(260 * time.Millisecond)
				for time.Now().Before(critDeadline) && ctx.Err() == nil {
					tb.World.Mu.RLock()
					falling := !tb.World.OnGround && tb.World.VY < -0.04
					tb.World.Mu.RUnlock()
					if falling {
						break
					}
					time.Sleep(25 * time.Millisecond)
				}
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayAttack, pk.VarInt(target.ID)))
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPunch))
			} else {
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayAttack, pk.VarInt(target.ID)))
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPunch))
			}
		}
		tb.World.RecordSwing()
		hits++
		lastHitAt = time.Now()

		// Pro S-Tap spacing + shield weaving during the swing cooldown:
		// Never stand frozen for 625ms letting melee mobs walk into bite range!
		needKite := !isStaticNonLiving && tb.Ctrl != nil && (target.TypeName == "creeper" || d < 3.0 || nearbyHostileCnt >= 2)
		if needKite {
			dx, dz := px-ex, pz-ez
			horiz := math.Hypot(dx, dz)
			if horiz < 0.1 {
				dx, dz, horiz = 1, 0, 1
			}
			stepDist := 1.8
			if target.TypeName == "creeper" {
				stepDist = 3.0
			} else if nearbyHostileCnt >= 2 {
				stepDist = 2.4
			}
			bx := px + (dx/horiz)*stepDist
			bz := pz + (dz/horiz)*stepDist
			// Only backstep if destination isn't lava, fire, or a deep drop!
			bix, biy, biz := int(math.Floor(bx)), int(math.Floor(py)), int(math.Floor(bz))
			safeBack := !world.IsLiquid(tb.World.GetBlockName(bix, biy, biz)) &&
				tb.World.GetBlockName(bix, biy-1, biz) != "lava" &&
				(world.IsSolid(tb.World.GetBlockName(bix, biy-1, biz)) || world.IsSolid(tb.World.GetBlockName(bix, biy-2, biz)))
			if safeBack {
				back := motion.Vec3{X: bx, Y: py, Z: bz}
				tb.Ctrl.SetTarget(&back)
			}
			// Shield-weave during cooldown when holding offhand shield (and not on 5s axe-disable cooldown):
			// - For creepers within 3.8m (or cornered when !safeBack), face it and raise shield to block 100% blast dmg!
			// - Skip axe-disabling vindicators/piglin_brutes AND witches (whose magic splash potions bypass shields!).
			raisedShield := false
			wantShieldWeave := hasOffhandShield && target.TypeName != "vindicator" && target.TypeName != "piglin_brute" && target.TypeName != "witch" && swingDelay >= 350*time.Millisecond &&
				((target.TypeName == "creeper" && (d <= 3.8 || !safeBack)) ||
					(target.TypeName != "creeper" && (d <= 2.8 || nearbyHostileCnt >= 2)))
			if wantShieldWeave {
				tb.Ctrl.LookAt(ex, ey+1.0, ez)
				tb.World.Mu.Lock()
				syaw, spitch := tb.World.Yaw, tb.World.Pitch
				tb.World.ReflexShieldUp = true
				tb.World.Mu.Unlock()
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(1), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(syaw), pk.Float(spitch)))
				raisedShield = true
			}
			waitDur := swingDelay
			if raisedShield {
				waitDur = swingDelay - 100*time.Millisecond
				if waitDur < 260*time.Millisecond {
					// Vanilla shield needs 5 ticks (250ms) warmup before it actually blocks damage!
					waitDur = 260 * time.Millisecond
				}
			}
			select {
			case <-ctx.Done():
				tb.Ctrl.Stop()
			case <-time.After(waitDur):
				tb.Ctrl.Stop()
			}
			if raisedShield {
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(proto.PlayerActionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
				tb.World.Mu.Lock()
				tb.World.ReflexShieldUp = false
				tb.World.Mu.Unlock()
				time.Sleep(50 * time.Millisecond)
			}
		} else {
			select {
			case <-ctx.Done():
				break
			case <-time.After(swingDelay):
			}
		}
	}

	tb.World.Mu.RLock()
	_, stillAlive := tb.World.Entities[target.ID]
	hp := world.DisplayHP(tb.World.Health)
	tb.World.Mu.RUnlock()
	res := map[string]any{
		"ok":       hits > 0 || !stillAlive,
		"target":   target.TypeName,
		"hits":     hits,
		"defeated": !stillAlive,
		"hp":       hp,
	}
	if !stillAlive {
		// Wait briefly for Minecraft death drops to spawn, then sweep reachable drops around the kill site
		// so invDelta reflects everything collected and drops:[] confirms nothing was left behind.
		select {
		case <-ctx.Done():
		case <-time.After(250 * time.Millisecond):
		}
		remaining := tb.collectNearbyDrops(ctx, float64(lastTargetPos[0])+0.5, float64(lastTargetPos[1]), float64(lastTargetPos[2])+0.5, 6.0, 5, preDrops)
		res["drops"] = remaining
	}
	if deadStop {
		res["ok"] = false
		res["reason"] = "dead"
		res["hint"] = "攻击过程中已死亡/重生，已中止攻击。"
	} else if hits == 0 && stillAlive {
		res["dist"] = math.Round(lastDist*10) / 10
		res["targetPos"] = lastTargetPos
		if lastMoveBlocked {
			res["reason"] = "blocked_by_terrain"
			res["hint"] = "追击路径被地形挡住，未能进入近战范围；请绕路、挖开障碍或改用弓箭。"
		} else {
			res["reason"] = "out_of_melee_reach"
			res["hint"] = "目标保持在近战范围外（如边退边射），可继续贴近、利用掩体或改用弓箭。"
		}
	}
	return res
}

func sleepOverlaySuccess(msg string) bool {
	l := strings.ToLower(msg)
	return strings.Contains(l, "skipping_night") || strings.Contains(l, "sleep.skipped")
}

func sleepOverlayReject(msg string) bool {
	l := strings.ToLower(msg)
	return strings.Contains(l, "no_sleep") || strings.Contains(l, "not_possible") ||
		strings.Contains(l, "too_far") || strings.Contains(l, "obstructed") ||
		strings.Contains(l, "occupied") || strings.Contains(l, "not_enough_players")
}

func (tb *Toolbox) noteRespawnBed(bx, by, bz int) {
	if tb.WorldMem == nil {
		return
	}
	tb.WorldMem.SetFact("respawn_bed", fmt.Sprintf("[%d,%d,%d]", bx, by, bz), "最近成功睡眠的床与重生点")
}

// knownBedFacts summarizes remembered beds and the last known respawn bed so a failed sleep
// reports where to go instead of a dead-end "附近没有空床".
func (tb *Toolbox) knownBedFacts(dim string) ([]map[string]any, string) {
	if tb.WorldMem == nil || tb.World == nil {
		return nil, ""
	}
	px, py, pz := tb.World.Pos()
	type bedFact struct {
		pos     [3]int
		block   string
		dist    float64
		respawn bool
	}
	var rPos [3]int
	hasR := false
	if f, ok := tb.WorldMem.GetFact("respawn_bed"); ok {
		var rx, ry, rz int
		if _, err := fmt.Sscanf(f.Value, "[%d,%d,%d]", &rx, &ry, &rz); err == nil {
			rPos = [3]int{rx, ry, rz}
			hasR = true
		}
	}
	closeTo := func(a, b [3]int) bool {
		dx, dy, dz := a[0]-b[0], a[1]-b[1], a[2]-b[2]
		return dx*dx+dy*dy+dz*dz <= 4
	}
	var list []bedFact
	for _, p := range tb.WorldMem.NearbyBeds(dim, px, py, pz, 512, 4) {
		bf := bedFact{pos: p.Pos, block: p.Block, dist: math.Hypot(float64(p.Pos[0])+0.5-px, float64(p.Pos[2])+0.5-pz)}
		if hasR && closeTo(p.Pos, rPos) {
			bf.respawn = true
		}
		list = append(list, bf)
	}
	if hasR {
		found := false
		for _, bf := range list {
			if bf.respawn {
				found = true
				break
			}
		}
		if !found {
			list = append(list, bedFact{pos: rPos, block: "bed", dist: math.Hypot(float64(rPos[0])+0.5-px, float64(rPos[2])+0.5-pz), respawn: true})
		}
	}
	if len(list) == 0 {
		return nil, ""
	}
	sort.Slice(list, func(i, j int) bool { return list[i].dist < list[j].dist })
	if len(list) > 3 {
		list = list[:3]
	}
	out := make([]map[string]any, 0, len(list))
	parts := make([]string, 0, len(list))
	for _, bf := range list {
		out = append(out, map[string]any{
			"pos": [3]int{bf.pos[0], bf.pos[1], bf.pos[2]}, "block": bf.block,
			"dist": int(math.Round(bf.dist)), "respawn": bf.respawn,
		})
		tag := ""
		if bf.respawn {
			tag = "，重生点"
		}
		parts = append(parts, fmt.Sprintf("%s[%d,%d,%d] 约%d格%s", bf.block, bf.pos[0], bf.pos[1], bf.pos[2], int(math.Round(bf.dist)), tag))
	}
	hint := "已知床位置：" + strings.Join(parts, "；") + "。需要时先走到床边再 sleep，或传 x/y/z 指定。"
	return out, hint
}

func (tb *Toolbox) useSleep(ctx context.Context, args map[string]any) map[string]any {
	tb.World.Mu.RLock()
	dim := strings.TrimPrefix(tb.World.Dimension, "minecraft:")
	alreadySleeping := tb.World.Sleeping
	tb.World.Mu.RUnlock()
	if dim != "" && dim != "overworld" {
		return map[string]any{"ok": false, "reason": "wrong_dimension", "hint": "下界或末地不能睡床（会爆炸）！"}
	}
	if alreadySleeping {
		return map[string]any{"ok": true, "sleeping": true, "alreadySleeping": true, "hint": "你已经在睡觉中，无需重复上床；夜晚会自动跳过。"}
	}

	var bx, by, bz int
	found := false
	occupiedFound := false

	isUnoccupiedBed := func(x, y, z int) bool {
		st := tb.World.GetBlockState(x, y, z)
		if !world.IsBed(proto.BlockNameByState(st)) {
			return false
		}
		if proto.BlockFlagsByState(st)&proto.BlockFlagOccupied != 0 {
			occupiedFound = true
			return false
		}
		return true
	}

	if hasXYZ(args) {
		rx, ry, rz := int(math.Round(numArg(args, "x", 0))), int(math.Round(numArg(args, "y", 0))), int(math.Round(numArg(args, "z", 0)))
		if isUnoccupiedBed(rx, ry, rz) {
			bx, by, bz = rx, ry, rz
			found = true
		}
	}
	if !found {
		beds := tb.findBlocksByKeyword("_bed", 14, 12)
		for _, b := range beds {
			if isUnoccupiedBed(b[0], b[1], b[2]) {
				bx, by, bz = b[0], b[1], b[2]
				found = true
				break
			}
		}
	}
	if !found {
		if occupiedFound {
			return map[string]any{"ok": false, "reason": "bed_occupied", "hint": "附近的床都被占用了，找另一张空床或等别人起床。"}
		}
		res := map[string]any{"ok": false, "reason": "not_a_bed", "hint": "附近 14 格内没有空床。"}
		if beds, extra := tb.knownBedFacts(dim); len(beds) > 0 {
			res["known_beds"] = beds
			res["hint"] = "附近 14 格内没有空床。" + extra
		}
		return res
	}

	if mv := tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 2.2, 0); mv.Reason == "interrupted_by_damage" {
		return map[string]any{"ok": false, "reason": "interrupted_by_damage", "bed": [3]int{bx, by, bz}, "hint": "走去床边途中受到攻击，已中止。"}
	}
	tb.Ctrl.Stop()

	px, py, pz := tb.World.Pos()
	if dist3(float64(bx)+0.5, float64(by)+0.3, float64(bz)+0.5, px, py+1.62, pz) > 3.6 {
		return map[string]any{"ok": false, "reason": "too_far", "bed": [3]int{bx, by, bz}, "hint": "走不到床边（距离超过 3 格够不到）。"}
	}

	if boolArg(args, "wait_until_night", false) {
		tb.World.Mu.RLock()
		waitStartDmg := tb.World.DamageSeq
		waitStartDeath := tb.World.DeathSeq
		tb.World.Mu.RUnlock()
		for {
			if ctx.Err() != nil {
				return map[string]any{"ok": false, "reason": "cancelled", "bed": [3]int{bx, by, bz}, "hint": "等待天黑入睡被取消。"}
			}
			tb.World.Mu.RLock()
			mod := ((tb.World.DayTime % 24000) + 24000) % 24000
			thunder := tb.World.ThunderLvl > 0
			hurt := tb.World.DamageSeq > waitStartDmg || tb.World.DeathSeq > waitStartDeath
			tb.World.Mu.RUnlock()
			if hurt {
				return map[string]any{"ok": false, "reason": "interrupted_by_damage", "bed": [3]int{bx, by, bz}, "hint": "等待天黑期间受到攻击/死亡，已中止睡眠。"}
			}
			if mod >= 12500 || thunder {
				break
			}
			select {
			case <-ctx.Done():
				return map[string]any{"ok": false, "reason": "cancelled", "bed": [3]int{bx, by, bz}, "hint": "等待天黑入睡被取消。"}
			case <-time.After(2 * time.Second):
			}
		}
	}
	tb.World.Mu.RLock()
	startDmgSeq := tb.World.DamageSeq
	startDeathSeq := tb.World.DeathSeq
	beforeDayMod := ((tb.World.DayTime % 24000) + 24000) % 24000
	tb.World.Mu.RUnlock()
	clickAt := time.Now()
	tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.3, float64(bz)+0.5)
	time.Sleep(60 * time.Millisecond)

	// Send UseItemOn targeting top face of the bed (height 0.5625)
	_ = tb.Client.WritePacket(pk.Marshal(
		proto.C2SPlayUseItemOn, pk.VarInt(0),
		pk.Long(world.EncodeBlockPos(bx, by, bz)),
		pk.VarInt(1), pk.Float(0.5), pk.Float(0.5625), pk.Float(0.5),
		pk.Boolean(false), pk.Boolean(false), pk.VarInt(tb.Ctrl.NextSeq()),
	))
	time.Sleep(450 * time.Millisecond)

	// Single-player / multiplayer anti-phantom touch-bed mode (op="reset_insomnia"):
	// Simply lying down on a bed for ~0.5s resets vanilla TIME_SINCE_REST (preventing Phantoms for 3 MC days)
	// without needing all online players to sleep at once!
	if strings.EqualFold(strArg(args, "op"), "reset_insomnia") {
		time.Sleep(250 * time.Millisecond)
		if tb.Ctrl != nil {
			tb.Ctrl.WakeUp()
		}
		tb.World.Mu.Lock()
		tb.World.Sleeping = false
		tb.World.Mu.Unlock()
		tb.noteRespawnBed(bx, by, bz)
		return map[string]any{
			"ok":            true,
			"insomniaReset": true,
			"sleeping":      false,
			"bed":           [3]int{bx, by, bz},
			"hint":          "已单人摸床并起身，幻翼失眠计时 (TIME_SINCE_REST) 与重生点已重置。",
		}
	}

	// Verify whether the server actually put Moo_Agent into bed (or sent an overlay rejection message).
	tb.World.Mu.RLock()
	overlayMsg := ""
	if tb.World.LastOverlayAt.After(clickAt) {
		overlayMsg = tb.World.LastOverlayMsg
	}
	tb.World.Mu.RUnlock()

	if tb.RCON != nil && tb.RCON.Password != "" {
		if raw, err := tb.RCON.ExecOne("data get entity " + tb.Username + " sleeping_pos"); err == nil {
			if strings.Contains(raw, "[I;") {
				// Mark local sleeping state immediately so the wait loop never falsely trips on
				// stale pre-metadata Sleeping==false before the server's pose packet arrives.
				tb.World.Mu.Lock()
				tb.World.Sleeping = true
				startDmgSeq := tb.World.DamageSeq
				startDeathSeq := tb.World.DeathSeq
				startChatSeq := tb.World.ChatSeq
				tb.World.Mu.Unlock()
				waitDeadline := time.Now().Add(8 * time.Second)
				wokeUp := false
				for time.Now().Before(waitDeadline) {
					if ctx.Err() != nil {
						break
					}
					tb.World.Mu.RLock()
					hurt := tb.World.DamageSeq > startDmgSeq || tb.World.DeathSeq > startDeathSeq
					chatted := tb.World.ChatSeq > startChatSeq
					stillSleeping := tb.World.Sleeping
					dtNow := ((tb.World.DayTime % 24000) + 24000) % 24000
					tb.World.Mu.RUnlock()
					if hurt {
						return map[string]any{"ok": false, "reason": "interrupted_by_damage", "bed": [3]int{bx, by, bz}, "hint": "睡眠中途受到攻击，已惊醒。"}
					}
					if !stillSleeping || dtNow < 12000 {
						wokeUp = true
						break
					}
					if chatted {
						break
					}
					time.Sleep(150 * time.Millisecond)
				}
				out := map[string]any{"ok": true, "sleeping": !wokeUp, "wokeUp": wokeUp, "bed": [3]int{bx, by, bz}}
				if !wokeUp {
					tb.World.Mu.RLock()
					sleepingNames := map[string]bool{}
					for _, e := range tb.World.Entities {
						if e.TypeName == "player" && e.Sleeping && e.PlayerName != "" {
							sleepingNames[strings.ToLower(e.PlayerName)] = true
						}
					}
					var waitingFor []string
					for _, pName := range tb.World.Players {
						if pName == "" || strings.EqualFold(pName, tb.Username) {
							continue
						}
						if !sleepingNames[strings.ToLower(pName)] {
							waitingFor = append(waitingFor, pName)
						}
					}
					latestOverlay := ""
					if tb.World.LastOverlayAt.After(clickAt) {
						latestOverlay = tb.World.LastOverlayMsg
					}
					tb.World.Mu.RUnlock()
					if latestOverlay != "" {
						out["serverMsg"] = latestOverlay
					}
					if len(waitingFor) > 0 {
						out["waitingForPlayers"] = waitingFor
						out["hint"] = fmt.Sprintf("你已成功躺在床上，但还有其他在线玩家未入睡（%s），需要等他们也上床才能跳过夜晚（并非附近有怪）。", strings.Join(waitingFor, ", "))
					} else {
						out["hint"] = "你已成功躺在床上，正在等待夜晚跳过。"
					}
				}
				tb.noteRespawnBed(bx, by, bz)
				return out
			}
			if sleepOverlaySuccess(overlayMsg) {
				tb.noteRespawnBed(bx, by, bz)
				return map[string]any{"ok": true, "sleeping": true, "bed": [3]int{bx, by, bz}, "serverMsg": overlayMsg, "hint": "已躺上床，正在跳过夜晚。"}
			}
			// Not sleeping: return exact server reason + nearby hostiles within 8 blocks!
			var nearbyHostiles []string
			tb.World.Mu.RLock()
			dt := tb.World.DayTime
			for _, e := range tb.World.Entities {
				if world.HostileNames[e.TypeName] &&
					math.Abs(e.X-(float64(bx)+0.5)) <= 8.5 &&
					math.Abs(e.Z-(float64(bz)+0.5)) <= 8.5 &&
					math.Abs(e.Y-float64(by)) <= 5.5 {
					nearbyHostiles = append(nearbyHostiles, e.TypeName)
				}
			}
			tb.World.Mu.RUnlock()
			clock, phase := formatWorldClock(dt)
			hint := "未能躺上床。"
			if overlayMsg != "" {
				hint = "服务端拒绝睡觉：" + overlayMsg
			} else if len(nearbyHostiles) > 0 {
				hint = fmt.Sprintf("附近 8 格内有敌对生物(%s)，清理后再睡。", strings.Join(nearbyHostiles, ","))
			} else if phase == "day" {
				hint = fmt.Sprintf("现在是白天（当前时间 %s），需要等到夜晚或雷暴才能睡。", clock)
			} else {
				hint = "未能躺上床（可能是床被占用或有遮挡）。"
			}
			res := map[string]any{"ok": false, "reason": "sleep_rejected", "bed": [3]int{bx, by, bz}, "time": clock, "hint": hint}
			if overlayMsg != "" {
				res["serverMsg"] = overlayMsg
			}
			if len(nearbyHostiles) > 0 {
				res["nearbyHostiles"] = nearbyHostiles
			}
			return res
		}
	}
	// No RCON: verify via world state / overlay messages. In vanilla singleplayer the server sends
	// "sleep.skipping_night" (a SUCCESS overlay) when sleep starts, plus sleeping state or a day-time jump.
	successSeen := sleepOverlaySuccess(overlayMsg)
	wokeByDaySkip := false
	sleepingNow := false
	overlayLatest := overlayMsg
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			break
		}
		tb.World.Mu.RLock()
		if tb.World.LastOverlayAt.After(clickAt) {
			overlayLatest = tb.World.LastOverlayMsg
		}
		sleepingNow = tb.World.Sleeping
		dt := tb.World.DayTime
		hurt := tb.World.DamageSeq > startDmgSeq || tb.World.DeathSeq > startDeathSeq
		tb.World.Mu.RUnlock()
		if hurt {
			return map[string]any{"ok": false, "reason": "interrupted_by_damage", "bed": [3]int{bx, by, bz}, "hint": "睡眠中途受到攻击，已惊醒。"}
		}
		if sleepOverlaySuccess(overlayLatest) {
			successSeen = true
		}
		mod := ((dt % 24000) + 24000) % 24000
		// Time jumped into morning (or backward from night) => night was skipped.
		if beforeDayMod >= 12000 && mod < 12000 {
			wokeByDaySkip = true
			break
		}
		if successSeen {
			if !sleepingNow || mod < 12000 {
				break
			}
		} else if sleepingNow {
			successSeen = true
		} else if sleepOverlayReject(overlayLatest) {
			break
		}
		time.Sleep(120 * time.Millisecond)
	}
	if successSeen || wokeByDaySkip || sleepingNow {
		out := map[string]any{"ok": true, "sleeping": sleepingNow && !wokeByDaySkip, "wokeUp": wokeByDaySkip, "bed": [3]int{bx, by, bz}}
		if overlayLatest != "" {
			out["serverMsg"] = overlayLatest
		}
		if wokeByDaySkip {
			out["hint"] = "已睡觉跳过夜晚并醒来，重生点已设置。"
		} else {
			out["hint"] = "已躺上床，正在跳过夜晚。"
		}
		tb.noteRespawnBed(bx, by, bz)
		return out
	}
	if sleepOverlayReject(overlayLatest) {
		// Give concrete actionable reason using current day time / nearby hostiles.
		var nearbyHostiles []string
		tb.World.Mu.RLock()
		dt := tb.World.DayTime
		for _, e := range tb.World.Entities {
			if world.HostileNames[e.TypeName] &&
				math.Abs(e.X-(float64(bx)+0.5)) <= 8.5 &&
				math.Abs(e.Z-(float64(bz)+0.5)) <= 8.5 &&
				math.Abs(e.Y-float64(by)) <= 5.5 {
				nearbyHostiles = append(nearbyHostiles, e.TypeName)
			}
		}
		tb.World.Mu.RUnlock()
		clock, phase := formatWorldClock(dt)
		hint := "服务端提示：" + overlayLatest
		if phase == "day" {
			hint = fmt.Sprintf("现在是白天（当前时间 %s），需要等到夜晚或雷暴才能睡。", clock)
		} else if len(nearbyHostiles) > 0 {
			hint = fmt.Sprintf("附近 8 格内有敌对生物(%s)，清理后再睡。", strings.Join(nearbyHostiles, ","))
		}
		res := map[string]any{"ok": false, "reason": "sleep_rejected", "bed": [3]int{bx, by, bz}, "time": clock, "serverMsg": overlayLatest, "hint": hint}
		if len(nearbyHostiles) > 0 {
			res["nearbyHostiles"] = nearbyHostiles
		}
		return res
	}
	if overlayLatest != "" {
		return map[string]any{"ok": false, "reason": "sleep_rejected", "bed": [3]int{bx, by, bz}, "serverMsg": overlayLatest, "hint": "服务端提示：" + overlayLatest}
	}
	return map[string]any{"ok": true, "bed": [3]int{bx, by, bz}}
}

func (tb *Toolbox) useInteract(ctx context.Context, args map[string]any) map[string]any {
	// Outcome-complete batch interaction: one call can till/plant/bonemeal/water many coordinates
	// with the same held item instead of forcing the LLM to repeat one coordinate per turn.
	if positions := parseBatchPositions(args); len(positions) > 0 {
		if len(positions) > 32 {
			positions = positions[:32]
		}
		if itemKw := normalizeItemKeyword(strArg(args, "item")); itemKw != "" {
			tb.World.Mu.RLock()
			prevSlot := tb.World.HeldSlot
			tb.World.Mu.RUnlock()
			slot := tb.ensureInHotbarByKeyword(itemKw)
			if slot < 0 {
				return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s", itemKw)}
			}
			tb.selectHotbar(slot)
			if prevSlot >= 0 && prevSlot != slot {
				defer tb.selectHotbar(prevSlot)
			}
		}
		results := make([]map[string]any, 0, len(positions))
		okCount, failCount := 0, 0
		for _, p := range positions {
			if ctx.Err() != nil {
				break
			}
			sub := make(map[string]any, len(args))
			for k, v := range args {
				if k == "positions" {
					continue
				}
				sub[k] = v
			}
			sub["x"], sub["y"], sub["z"] = float64(p[0]), float64(p[1]), float64(p[2])
			sub["_no_restore"] = true
			res := tb.useInteract(ctx, sub)
			okv, _ := res["ok"].(bool)
			if okv {
				okCount++
			} else {
				failCount++
			}
			itemRes := map[string]any{
				"pos": p,
				"ok":  okv,
			}
			for _, k := range []string{"reason", "block", "action", "hint", "blockChanged", "itemChanged", "heldNow"} {
				if v, exists := res[k]; exists {
					itemRes[k] = v
				}
			}
			results = append(results, itemRes)
			if r, _ := res["reason"].(string); r == "interrupted_by_damage" || r == "cancelled" || r == "respawned" {
				break
			}
		}
		out := map[string]any{
			"ok":       okCount > 0,
			"action":   "batch_interact",
			"total":    len(results),
			"ok_count": okCount,
			"failed":   failCount,
			"results":  results,
		}
		if okCount > 0 {
			out["hint"] = fmt.Sprintf("批量交互完成 %d/%d 个坐标。", okCount, len(results))
		} else {
			out["reason"] = "batch_all_failed"
			out["hint"] = "批量交互没有坐标成功，请查看 results 里的首个失败原因。"
		}
		return out
	}
	var equipped string
	itemKw := normalizeItemKeyword(strArg(args, "item"))
	if itemKw != "" {
		slot := tb.ensureInHotbarByKeyword(itemKw)
		if slot < 0 {
			return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s", itemKw)}
		}
		if !boolArg(args, "_no_restore", false) {
			tb.World.Mu.RLock()
			prevSlot := tb.World.HeldSlot
			tb.World.Mu.RUnlock()
			tb.selectHotbar(slot)
			if prevSlot >= 0 && prevSlot != slot {
				defer tb.selectHotbar(prevSlot)
			}
		} else {
			tb.selectHotbar(slot)
		}
		equipped = tb.World.HeldItem().Name
	}

	blockFallback := ""
	if tgt := strArg(args, "target"); tgt != "" {
		e := tb.findEntityByName(tgt, 14)
		if e == nil {
			// If caller passed a block name in `target` (e.g. target="grass_block" with x,y,z or nearby block),
			// gracefully route to block interaction instead of failing with entity_not_found!
			if hasXYZ(args) || strArg(args, "block") != "" || len(tb.findBlocksByKeyword(tgt, 12, 1)) > 0 {
				blockFallback = tgt
			} else {
				return map[string]any{"ok": false, "reason": "entity_not_found", "hint": fmt.Sprintf("附近 14 格内没找到 %s", tgt)}
			}
		} else {
			if mv := tb.Ctrl.Goto(ctx, e.X, e.Y, e.Z, 2.5, 0); mv.Reason == "interrupted_by_damage" {
				return map[string]any{"ok": false, "reason": "interrupted_by_damage", "target": e.TypeName, "hint": "走近目标途中受到攻击，已中止。"}
			}
			tb.World.Mu.RLock()
			if cur, ok := tb.World.Entities[e.ID]; ok {
				cp := *cur
				e = &cp
			}
			px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
			tb.World.Mu.RUnlock()
			if dist3(e.X, e.Y+0.8, e.Z, px, py+1.62, pz) > 4.6 {
				return map[string]any{"ok": false, "reason": "too_far", "target": e.TypeName, "hint": "走不到目标实体身旁。"}
			}
			tb.Ctrl.LookAt(e.X, e.Y+1.0, e.Z)
			time.Sleep(60 * time.Millisecond)
			// MC 26.4.1 ServerboundInteractPacket: (entityId VarInt, hand VarInt, location LpVec3, usingSecondaryAction Bool)
			_ = tb.Client.WritePacket(pk.Marshal(
				proto.C2SPlayInteract,
				pk.VarInt(e.ID),
				pk.VarInt(0),
				proto.LpVec3{X: 0, Y: 0.5, Z: 0},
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
	}

	// Handle aimed ender_pearl throw BEFORE hasBlock takes ownership of hasXYZ(args)!
	if (equipped == "ender_pearl" || (equipped == "" && tb.World.HeldItem().Name == "ender_pearl")) && hasXYZ(args) {
		return tb.throwEnderPearlAimed(ctx, args)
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
	} else if blockFallback != "" {
		found := tb.findBlocksByKeyword(strings.ToLower(blockFallback), 12, 1)
		if len(found) == 0 {
			return map[string]any{"ok": false, "reason": "block_not_found", "hint": fmt.Sprintf("附近 12 格内没找到 %s", blockFallback)}
		}
		bx, by, bz = found[0][0], found[0][1], found[0][2]
		hasBlock = true
	}

	if hasBlock {
		tb.closeActiveWindow()
		held := equipped
		if held == "" {
			held = tb.World.HeldItem().Name
		}
		// Route fishing_rod with target water coordinates directly to the bobber bite state machine
		// instead of treating it as a 400ms one-shot block click!
		if held == "fishing_rod" || itemKw == "fishing_rod" {
			px, py, pz := tb.World.Pos()
			if dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz) > 6.5 {
				if mv := tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by+1), float64(bz)+0.5, 4.2, 8*time.Second); mv.Reason == "interrupted_by_damage" {
					return map[string]any{"ok": false, "reason": "interrupted_by_damage", "pos": [3]int{bx, by, bz}, "hint": "走近水面途中受到攻击，已中止。"}
				}
			}
			tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.6, float64(bz)+0.5)
			time.Sleep(65 * time.Millisecond)
			return tb.useFishingRod(ctx)
		}

		isHoe := proto.ItemHasTag(held, proto.ItemTagHoe) || proto.ItemHasTag(itemKw, proto.ItemTagHoe)
		// Auto-snap off-by-one y+1 air coordinates onto the tillable soil directly below (e.g. y=70 air over y=69 grass_block).
		if isHoe && world.IsAir(tb.World.GetBlockName(bx, by, bz)) && isHoeTillable(tb.World.GetBlockName(bx, by-1, bz)) {
			by--
		}
		// Outcome-complete planting: accept either the soil block or the air cell right above it.
		// If the support block is raw dirt/grass, return the exact missing precondition once instead of
		// a generic no_effect retry loop.
		heldLow := strings.ToLower(held)
		isSeedUse := strings.HasSuffix(heldLow, "_seeds") || heldLow == "carrot" || heldLow == "potato" ||
			heldLow == "beetroot_seeds" || heldLow == "pitcher_pod" || heldLow == "torchflower_seeds" || heldLow == "nether_wart"
		if isSeedUse {
			soil := "farmland"
			if heldLow == "nether_wart" {
				soil = "soul_sand"
			}
			targetName := tb.World.GetBlockName(bx, by, bz)
			belowName := tb.World.GetBlockName(bx, by-1, bz)
			if world.IsAir(targetName) {
				if belowName == soil {
					by--
					targetName = soil
				} else if belowName == "dirt" || belowName == "grass_block" || belowName == "rooted_dirt" || belowName == "coarse_dirt" {
					return map[string]any{
						"ok":     false,
						"reason": "needs_farmland",
						"action": "activate_block",
						"block":  belowName,
						"pos":    [3]int{bx, by - 1, bz},
						"item":   equipped,
						"hint":   fmt.Sprintf("种子目标下方 [%d,%d,%d] 是 %s，不是 %s：先用锄头翻成%s再播种。", bx, by-1, bz, belowName, soil, soil),
					}
				}
			} else if isAnyCropBlock(targetName) && belowName == soil {
				return map[string]any{"ok": true, "action": "activate_block", "already_planted": true, "block": targetName, "pos": [3]int{bx, by, bz}, "item": equipped, "hint": "该耕地已经有作物，无需重复播种。"}
			}
			if targetName == soil {
				above := tb.World.GetBlockName(bx, by+1, bz)
				if above != "" && !world.IsAir(above) {
					if isAnyCropBlock(above) {
						return map[string]any{"ok": true, "action": "activate_block", "already_planted": true, "block": above, "pos": [3]int{bx, by, bz}, "item": equipped, "hint": "该耕地已经有作物，无需重复播种。"}
					}
					return map[string]any{"ok": false, "action": "activate_block", "reason": "above_occupied", "block": above, "pos": [3]int{bx, by, bz}, "item": equipped, "hint": fmt.Sprintf("耕地上方 [%d,%d,%d] 被 %s 占用，无法播种。", bx, by+1, bz, above)}
				}
			}
		} else if strings.HasSuffix(heldLow, "_sapling") || heldLow == "mangrove_propagule" {
			isSaplingSoil := func(n string) bool {
				switch n {
				case "grass_block", "dirt", "coarse_dirt", "rooted_dirt", "podzol", "mycelium", "moss_block", "mud":
					return true
				}
				return false
			}
			targetName := tb.World.GetBlockName(bx, by, bz)
			belowName := tb.World.GetBlockName(bx, by-1, bz)
			if world.IsAir(targetName) {
				if isSaplingSoil(belowName) {
					by--
				} else if belowName == "leaf_litter" || belowName == "farmland" {
					return map[string]any{"ok": false, "reason": "needs_soil", "action": "activate_block", "block": belowName, "pos": [3]int{bx, by - 1, bz}, "item": equipped, "hint": fmt.Sprintf("树苗下方 [%d,%d,%d] 是 %s，需要草地/泥土类方块。", bx, by-1, bz, belowName)}
				}
			} else if !isSaplingSoil(targetName) && targetName != "air" {
				// clicking a non-soil block with a sapling cannot plant; return exact fact early
				if targetName == "leaf_litter" || targetName == "stick" || world.IsPassable(targetName) {
					return map[string]any{"ok": false, "reason": "needs_soil", "action": "activate_block", "block": targetName, "pos": [3]int{bx, by, bz}, "item": equipped, "hint": fmt.Sprintf("目标方块是 %s，不是可种树苗的土壤；请点击草地/泥土方块本身。", targetName)}
				}
			}
		}

		approachRange := 2.4
		if isHoe {
			approachRange = 1.75
		}
		if mv := tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by+1), float64(bz)+0.5, approachRange, 0); mv.Reason == "interrupted_by_damage" {
			return map[string]any{"ok": false, "reason": "interrupted_by_damage", "pos": [3]int{bx, by, bz}, "hint": "走近方块途中受到攻击，已中止。"}
		}
		px, py, pz := tb.World.Pos()
		if dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz) > 4.6 {
			return map[string]any{"ok": false, "reason": "too_far", "pos": [3]int{bx, by, bz}, "hint": "距离方块太远够不到。"}
		}
		fresh := tb.World.GetBlockName(bx, by, bz)
		if held == "" {
			held = tb.World.HeldItem().Name
		}
		if isHoe && fresh == "farmland" {
			return map[string]any{"ok": true, "action": "activate_block", "already_tilled": true, "block": fresh, "pos": [3]int{bx, by, bz}, "item": equipped, "hint": "该方块已经是耕地，无需重复锄地。"}
		}
		if world.IsAir(fresh) && !isLiquidItem(held) {
			return map[string]any{
				"ok":     false,
				"reason": "target_is_air",
				"block":  "air",
				"pos":    [3]int{bx, by, bz},
				"item":   equipped,
				"hint":   fmt.Sprintf("目标坐标 [%d,%d,%d] 是空气而非实体方块（若要耕地或交互地面，请传地面土块本身的 y 坐标）。", bx, by, bz),
			}
		}
		if fresh == "iron_door" || fresh == "iron_trapdoor" {
			return map[string]any{
				"ok":     false,
				"reason": "redstone_only",
				"block":  fresh,
				"pos":    [3]int{bx, by, bz},
				"hint":   fmt.Sprintf("%s 无法徒手开关，需要按钮、拉杆或踏板等红石信号驱动。", fresh),
			}
		}
		isBlockSwitch := world.IsDoor(fresh) || world.IsFenceGate(fresh) ||
			(proto.BlockHasTag(fresh, proto.BlockTagTrapdoor) && fresh != "iron_trapdoor") ||
			proto.BlockHasTag(fresh, proto.BlockTagButton|proto.BlockTagCauldron) ||
			fresh == "lever" || fresh == "bell" || fresh == "note_block"
		if tb.isAdventure() && !isBlockSwitch && (held == "bucket" || held == "water_bucket" || held == "lava_bucket") {
			return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前处于冒险模式，不能用桶打水或倒水。"}
		}
		if fresh == "respawn_anchor" && tb.World.DimName() != "the_nether" {
			return map[string]any{
				"ok":     false,
				"reason": "wrong_dimension",
				"block":  fresh,
				"pos":    [3]int{bx, by, bz},
				"hint":   "在主世界或末地使用充能的重生锚会直接爆炸！仅下界可安全使用重生锚。",
			}
		}
		// Tilling needs AIR directly above the soil (vanilla BlockTransformer hoe.json) and the player not standing
		// right on top of the tile being converted to 0.9375-high farmland or bobbing in an irrigation trench.
		isHoe = proto.ItemHasTag(held, proto.ItemTagHoe) || proto.ItemHasTag(itemKw, proto.ItemTagHoe)
		if isHoe && isHoeTillable(fresh) {
			tb.stepBesideTillTarget(ctx, bx, by, bz)
			if reason, hint := tb.prepareTillSpot(ctx, bx, by, bz); reason != "" {
				return map[string]any{"ok": false, "reason": reason, "block": fresh, "pos": [3]int{bx, by, bz}, "item": equipped, "hint": hint}
			}
		}
		// Lower reflex offhand shield if raised and mark main hand busy BEFORE either C2SPlayUseItem (bucket)
		// or C2SPlayUseItemOn so 20Hz tick reflex never blocks interaction or steals rotation / HeldSlot mid-click.
		tb.World.Mu.Lock()
		wasShield := tb.World.ReflexShieldUp
		tb.World.ReflexShieldUp = false
		tb.World.UsingMainHand = true
		tb.World.Mu.Unlock()
		if wasShield && tb.Client != nil {
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(proto.PlayerActionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
			time.Sleep(55 * time.Millisecond)
		}
		defer func() {
			tb.World.Mu.Lock()
			tb.World.UsingMainHand = false
			tb.World.Mu.Unlock()
		}()

		// Goto, prepareTillSpot (digBlockAt), or 20Hz Reflex can switch HeldSlot away from itemKw before packet send.
		// Always re-assert the requested item in hotbar right before firing C2SPlayUseItem / C2SPlayUseItemOn!
		equipSlot := -1
		if itemKw != "" {
			equipSlot = tb.ensureInHotbarByKeyword(itemKw)
			if equipSlot < 0 {
				return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s", itemKw)}
			}
			tb.World.Mu.Lock()
			changed := tb.World.HeldSlot != equipSlot
			tb.World.HeldSlot = equipSlot
			tb.World.Mu.Unlock()
			if tb.Client != nil {
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlaySetCarriedItem, pk.Short(equipSlot)))
			}
			if changed {
				time.Sleep(55 * time.Millisecond)
			}
			equipped = tb.World.HeldItem().Name
			held = equipped
			isHoe = proto.ItemHasTag(held, proto.ItemTagHoe)
		}
		if !isBlockSwitch && (fresh == "water" || fresh == "lava" || isLiquidItem(held)) {
			// Empty bucket can ONLY scoop full static fluid source blocks (water/lava[level=0]).
			// Reject flowing/falling fluid (level 1..15) upfront with nearest real source hint!
			if held == "bucket" && (fresh == "water" || fresh == "lava") {
				st := tb.World.GetBlockState(bx, by, bz)
				if !proto.IsFluidSource(st) {
					lvl, _ := proto.StateLevel(st)
					res := map[string]any{
						"ok":     false,
						"reason": "not_fluid_source",
						"block":  fresh,
						"level":  lvl,
						"pos":    [3]int{bx, by, bz},
						"item":   equipped,
						"hint":   fmt.Sprintf("[%d,%d,%d] 是流动/下落 %s（level=%d），不是完整源块（level=0），空桶无法舀起。", bx, by, bz, fresh, lvl),
					}
					bestDist2 := 999
					var nearestSrc [3]int
					foundSrc := false
					for dx := -6; dx <= 6; dx++ {
						for dy := -3; dy <= 3; dy++ {
							for dz := -6; dz <= 6; dz++ {
								tx, ty, tz := bx+dx, by+dy, bz+dz
								tst := tb.World.GetBlockState(tx, ty, tz)
								if proto.BlockNameByState(tst) == fresh && proto.IsFluidSource(tst) {
									d2 := dx*dx + dy*dy + dz*dz
									if d2 < bestDist2 {
										bestDist2 = d2
										nearestSrc = [3]int{tx, ty, tz}
										foundSrc = true
									}
								}
							}
						}
					}
					if foundSrc {
						res["nearestSource"] = nearestSrc
						res["hint"] = fmt.Sprintf("[%d,%d,%d] 是流动 %s（level=%d），空桶无法舀起；附近完整源块(level=0)在 [%d,%d,%d]。",
							bx, by, bz, fresh, lvl, nearestSrc[0], nearestSrc[1], nearestSrc[2])
					}
					return res
				}
			}
			// Vanilla BucketItem.use() raycasts from eyes along (Yaw, Pitch): when pouring a liquid onto a
			// solid block whose top is open, aim at its exposed top face (by+0.98) instead of buried center
			// (by+0.5) so shallow-angle rays never clip the rim of a 1x1 irrigation pit!
			stateBefore := tb.World.GetBlockState(bx, by, bz)
			aboveBefore := tb.World.GetBlockState(bx, by+1, bz)
			heldBefore := tb.World.HeldItem()
			aimY := float64(by) + 0.5
			if world.IsSolid(fresh) && world.IsPassable(tb.World.GetBlockName(bx, by+1, bz)) {
				aimY = float64(by) + 0.98
			}
			tb.Ctrl.LookAt(float64(bx)+0.5, aimY, float64(bz)+0.5)
			time.Sleep(70 * time.Millisecond)
			tb.World.Mu.RLock()
			yaw, pitch := tb.World.Yaw, tb.World.Pitch
			tb.World.Mu.RUnlock()
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
			time.Sleep(400 * time.Millisecond)
			tb.syncInventoryNow()
			heldAfter := tb.World.HeldItem()
			stateAfter := tb.World.GetBlockState(bx, by, bz)
			aboveAfter := tb.World.GetBlockState(bx, by+1, bz)
			changed := heldAfter.Name != heldBefore.Name || heldAfter.Count != heldBefore.Count || stateAfter != stateBefore || aboveAfter != aboveBefore
			if (held == "bucket" || strings.HasSuffix(held, "_bucket")) && !changed {
				return map[string]any{
					"ok":      false,
					"reason":  "no_effect",
					"action":  "activate_item_on_block",
					"block":   tb.World.GetBlockName(bx, by, bz),
					"pos":     [3]int{bx, by, bz},
					"item":    equipped,
					"heldNow": heldAfter.Name,
					"hint":    "使用桶后物品栏与目标格均未变化（视线被遮挡、目标不是完整水源/岩浆源或距离受限）。",
				}
			}
			return map[string]any{"ok": true, "action": "activate_item_on_block", "block": tb.World.GetBlockName(bx, by, bz), "pos": [3]int{bx, by, bz}, "item": equipped, "heldNow": heldAfter.Name}
		}

		// Vanilla MC 26.4.1 BlockTransformer.playerHasBlockingItemUseIntent returns PASS for ALL
		// hoe / axe / shovel / honeycomb main-hand block transforms whenever a shield is in offhand
		// UNLESS player.isSecondaryUseActive() (sneak) is true! Hold sneak cleanly across UseItemOn.
		sneakForTransformer := isBlockTransformerItem(held) && tb.hasBlockingOffhandItem()
		if sneakForTransformer {
			if tb.Ctrl != nil {
				tb.Ctrl.SetSneak(true)
				defer tb.Ctrl.SetSneak(false)
			}
			if tb.Client != nil {
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(0x20)))
				defer func() {
					_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(0x00)))
				}()
			}
		}
		aimY := float64(by) + 0.5
		hitY := float32(0.5)
		if !isBlockSwitch {
			if fresh == "dirt_path" || fresh == "farmland" {
				aimY = float64(by) + 0.9375
				hitY = 0.9375
			} else {
				aimY = float64(by) + 1.0
				hitY = 1.0
			}
		}
		syncAimAndSend := func(face int32, cx, cy, cz float32) {
			hx := float64(bx) + float64(cx)
			hy := float64(by) + float64(cy)
			hz := float64(bz) + float64(cz)
			tb.Ctrl.LookAtFast(hx, hy, hz)
			if tb.Client == nil {
				return
			}
			// Never write C2SPlayMovePlayer* outside physics.go:Step()! MC 26.4.1 enforces at most 1 MovePlayer
			// packet per ClientTickEnd (0x0D) and kicks with invalid_player_movement on duplicate move packets.
			// Sleeping >=75ms guarantees at least one 50ms Step() tick transmits both C2SPlayPlayerInput (sneak)
			// and the updated look + ClientTickEnd cleanly before UseItemOn arrives.
			waitMs := 60 * time.Millisecond
			if sneakForTransformer {
				waitMs = 75 * time.Millisecond
			}
			time.Sleep(waitMs)
			_ = tb.Client.WritePacket(pk.Marshal(
				proto.C2SPlayUseItemOn, pk.VarInt(0),
				pk.Long(world.EncodeBlockPos(bx, by, bz)),
				pk.VarInt(face), pk.Float(cx), pk.Float(cy), pk.Float(cz),
				pk.Boolean(false), pk.Boolean(false), pk.VarInt(tb.Ctrl.NextSeq()),
			))
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPunch))
			tb.World.RecordSwing()
		}
		_ = aimY
		preDrops := tb.snapshotItemDropIDs()
		stateBefore := tb.World.GetBlockState(bx, by, bz)
		aboveBefore := tb.World.GetBlockState(bx, by+1, bz)
		heldBefore := tb.World.HeldItem()
		initFace, initCX, initCY, initCZ := int32(1), float32(0.5), hitY, float32(0.5)
		if !world.IsPassable(tb.World.GetBlockName(bx, by+1, bz)) {
			epx, _, epz := tb.World.Pos()
			bestD := math.MaxFloat64
			for _, so := range []struct {
				face       int32
				nx, nz     int
				cx, cy, cz float32
			}{
				{2, 0, -1, 0.5, 0.5, 0.0},
				{3, 0, 1, 0.5, 0.5, 1.0},
				{4, -1, 0, 0.0, 0.5, 0.5},
				{5, 1, 0, 1.0, 0.5, 0.5},
			} {
				if world.IsPassable(tb.World.GetBlockName(bx+so.nx, by, bz+so.nz)) {
					d := math.Hypot(float64(bx)+float64(so.cx)-epx, float64(bz)+float64(so.cz)-epz)
					if d < bestD {
						bestD = d
						initFace, initCX, initCY, initCZ = so.face, so.cx, so.cy, so.cz
					}
				}
			}
		}
		syncAimAndSend(initFace, initCX, initCY, initCZ)
		time.Sleep(220 * time.Millisecond)
		if isHoe && isHoeTillable(fresh) {
			for i := 0; i < 3 && tb.World.GetBlockState(bx, by, bz) == stateBefore; i++ {
				time.Sleep(70 * time.Millisecond)
			}
			// Retry once via best exposed side face (or center cursor 0.5) if top-face click didn't register.
			if tb.World.GetBlockState(bx, by, bz) == stateBefore && equipSlot >= 0 {
				if tb.Client != nil {
					_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(proto.PlayerActionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
					_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlaySetCarriedItem, pk.Short(equipSlot)))
				}
				tb.World.Mu.Lock()
				tb.World.HeldSlot = equipSlot
				tb.World.Mu.Unlock()
				time.Sleep(55 * time.Millisecond)
				rFace, rcx, rcy, rcz := int32(1), float32(0.5), hitY, float32(0.5)
				epx, _, epz := tb.World.Pos()
				type sideOpt struct {
					face       int32
					nx, nz     int
					cx, cy, cz float32
				}
				bestD := math.MaxFloat64
				for _, so := range []sideOpt{
					{2, 0, -1, 0.5, 0.5, 0.0},
					{3, 0, 1, 0.5, 0.5, 1.0},
					{4, -1, 0, 0.0, 0.5, 0.5},
					{5, 1, 0, 1.0, 0.5, 0.5},
				} {
					if world.IsPassable(tb.World.GetBlockName(bx+so.nx, by, bz+so.nz)) {
						d := math.Hypot(float64(bx)+float64(so.cx)-epx, float64(bz)+float64(so.cz)-epz)
						if d < bestD {
							bestD = d
							rFace, rcx, rcy, rcz = so.face, so.cx, so.cy, so.cz
						}
					}
				}
				syncAimAndSend(rFace, rcx, rcy, rcz)
				for i := 0; i < 4 && tb.World.GetBlockState(bx, by, bz) == stateBefore; i++ {
					time.Sleep(80 * time.Millisecond)
				}
			}
		}
		if text := strArg(args, "text"); text != "" && proto.BlockHasTag(fresh, proto.BlockTagSign) {
			tb.writeSignLines(bx, by, bz, text)
		}
		stateAfter := tb.World.GetBlockState(bx, by, bz)
		aboveAfter := tb.World.GetBlockState(bx, by+1, bz)
		heldAfter := tb.World.HeldItem()
		blockChanged := stateAfter != stateBefore || aboveAfter != aboveBefore
		itemChanged := heldAfter.Name != heldBefore.Name || heldAfter.Count != heldBefore.Count || heldAfter.Damage != heldBefore.Damage || heldAfter.HasComps != heldBefore.HasComps
		if fresh == "composter" && blockChanged && !itemChanged && tb.Ctrl != nil {
			_ = tb.collectNearbyDrops(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 5.5, 2, preDrops)
		}
		isInteractiveStation := isBlockSwitch || world.IsContainer(fresh) || world.IsFurnace(fresh) ||
			fresh == "crafting_table" || fresh == "enchanting_table" || fresh == "anvil" ||
			fresh == "chipped_anvil" || fresh == "damaged_anvil" || fresh == "grindstone" ||
			fresh == "smithing_table" || fresh == "stonecutter" || fresh == "loom" ||
			fresh == "cartography_table" || fresh == "brewing_stand" || fresh == "beacon" ||
			proto.BlockHasTag(fresh, proto.BlockTagSign|proto.BlockTagBed)
		if !blockChanged && !itemChanged && ((equipped != "" && equipped != "compass") || !isInteractiveStation) {
			return map[string]any{
				"ok":        false,
				"reason":    "no_effect",
				"action":    "activate_block",
				"block":     tb.World.GetBlockName(bx, by, bz),
				"pos":       [3]int{bx, by, bz},
				"item":      equipped,
				"heldCount": heldAfter.Count,
				"hint":      "服务端未产生任何方块状态或物品消耗变化（该物品可能无法作用于此方块，或空手对普通地形右键无效）。",
			}
		}
		res := map[string]any{
			"ok":           true,
			"action":       "activate_block",
			"block":        tb.World.GetBlockName(bx, by, bz),
			"pos":          [3]int{bx, by, bz},
			"item":         equipped,
			"heldNow":      heldAfter.Name,
			"blockChanged": blockChanged,
			"itemChanged":  itemChanged,
		}
		if props := proto.StatePropsMap(stateAfter); len(props) > 0 {
			res["props"] = props
		}
		return res
	}

	held := equipped
	if held == "" {
		held = tb.World.HeldItem().Name
	}
	if held != "" {
		if held == "ender_eye" {
			return tb.activateEnderEye(ctx)
		}
		if held == "fishing_rod" {
			return tb.useFishingRod(ctx)
		}
		if held == "splash_potion" || held == "lingering_potion" {
			return tb.throwSplashPotion(args)
		}
		if held == "ender_pearl" && hasXYZ(args) {
			return tb.throwEnderPearlAimed(ctx, args)
		}
		if dur := drinkDuration(held); dur > 0 {
			return tb.drinkHeldItem(ctx, held, dur)
		}
		// Hold-and-release items (crossbow load, brush archaeology, spyglass, goat_horn) so we never
		// leave the player stuck in slow-walk using state!
		if holdDur := holdUseDuration(held); holdDur > 0 {
			tb.World.Mu.RLock()
			yaw, pitch := tb.World.Yaw, tb.World.Pitch
			tb.World.Mu.RUnlock()
			tb.World.Mu.Lock()
			tb.World.UsingMainHand = true
			tb.World.Mu.Unlock()
			defer func() {
				tb.World.Mu.Lock()
				tb.World.UsingMainHand = false
				tb.World.Mu.Unlock()
			}()
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
			select {
			case <-ctx.Done():
			case <-time.After(holdDur):
			}
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
			time.Sleep(100 * time.Millisecond)
			return map[string]any{"ok": true, "action": "hold_use_item", "item": held}
		}
		if requiresInteractTarget(held) {
			return map[string]any{
				"ok":     false,
				"reason": "missing_target",
				"item":   held,
				"hint":   fmt.Sprintf("%s 不能对着空气右键激活，请提供目标方块坐标 (x,y,z) 或目标实体 target（翻地请对 grass_block/dirt 传坐标使用锄头，再 place 种子）。", held),
			}
		}
		tb.World.Mu.RLock()
		yaw, pitch := tb.World.Yaw, tb.World.Pitch
		tb.World.Mu.RUnlock()
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
		time.Sleep(350 * time.Millisecond)
		return map[string]any{"ok": true, "action": "activate_item", "item": held}
	}
	return map[string]any{"ok": false, "reason": "missing_target", "hint": "请提供 target、block/坐标 或 item。"}
}

// requiresInteractTarget reports items that only perform an action when aimed at a specific
// block or entity (not mid-air right-click via C2SPlayUseItem).
func requiresInteractTarget(item string) bool {
	if proto.ItemHasTag(item, proto.ItemTagHoe|proto.ItemTagShovel|proto.ItemTagAxe|proto.ItemTagPickaxe) {
		return true
	}
	if strings.HasSuffix(item, "_seeds") || strings.HasSuffix(item, "_sapling") || strings.HasSuffix(item, "_bucket") {
		return item != "milk_bucket"
	}
	switch item {
	case "bucket", "flint_and_steel", "bone_meal", "shears", "name_tag", "lead", "saddle",
		"wheat", "carrot", "potato", "beetroot", "nether_wart":
		return true
	}
	return false
}

func isValidForArmorSlot(itemName, slot string) bool {
	if p, ok := proto.ItemProps(itemName); ok && p.EquipSlot != "" {
		switch slot {
		case "head":
			return p.EquipSlot == "head"
		case "torso", "chest":
			return p.EquipSlot == "chest"
		case "legs":
			return p.EquipSlot == "legs"
		case "feet":
			return p.EquipSlot == "feet"
		default:
			return true
		}
	}
	switch slot {
	case "head":
		return proto.ItemHasTag(itemName, proto.ItemTagHeadArmor|proto.ItemTagSkull) || itemName == "carved_pumpkin"
	case "torso", "chest":
		return proto.ItemHasTag(itemName, proto.ItemTagChestArmor) || itemName == "elytra"
	case "legs":
		return proto.ItemHasTag(itemName, proto.ItemTagLegArmor)
	case "feet":
		return proto.ItemHasTag(itemName, proto.ItemTagFootArmor)
	default:
		return true
	}
}

func inferDefaultEquipSlot(itemName string) string {
	if p, ok := proto.ItemProps(itemName); ok && p.EquipSlot != "" {
		switch p.EquipSlot {
		case "head":
			return "head"
		case "chest":
			return "torso"
		case "legs":
			return "legs"
		case "feet":
			return "feet"
		}
	}
	switch {
	case itemName == "shield", itemName == "totem_of_undying":
		return "off-hand"
	default:
		return "hand"
	}
}

func (tb *Toolbox) useEquip(args map[string]any) map[string]any {
	kw := strings.ToLower(strings.TrimSpace(strArg(args, "item")))
	if kw == "best" || boolArg(args, "auto", false) || strings.EqualFold(strArg(args, "op"), "best") {
		upgraded := tb.AutoEquipBestGear()
		out := map[string]any{"ok": true, "equipped": upgraded}
		if len(upgraded) == 0 {
			out["already_best"] = true
			out["hint"] = "当前已穿的护甲/副手已是最优，无需更换。"
		}
		return out
	}
	if batch := parseBatchItems(args); len(batch) > 0 {
		var equipped []map[string]any
		var failed []map[string]any
		for _, spec := range batch {
			sub := map[string]any{"item": spec.Item}
			if spec.Slot != "" {
				sub["slot"] = spec.Slot
			} else {
				sub["slot"] = inferDefaultEquipSlot(spec.Item)
			}
			r := tb.useEquipSingle(sub)
			if r["ok"] == true {
				equipped = append(equipped, map[string]any{"item": r["equipped"], "slot": r["slot"]})
			} else {
				failed = append(failed, map[string]any{"item": spec.Item, "reason": r["reason"]})
			}
		}
		out := map[string]any{"ok": len(equipped) > 0, "equipped": equipped}
		if len(failed) > 0 {
			out["failed"] = failed
		}
		return out
	}
	return tb.useEquipSingle(args)
}

func (tb *Toolbox) findEquippedSlotByKeyword(kw string) int {
	kw = normalizeItemKeyword(kw)
	if kw == "" || tb.World == nil {
		return -1
	}
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	for _, idx := range []int{5, 6, 7, 8, 45} {
		s := tb.World.Inv[idx]
		if s.Count > 0 && s.Name != "" && world.ItemKeywordMatches(s.Name, kw) {
			return idx
		}
	}
	return -1
}

func (tb *Toolbox) findEmptyMainInvSlot() int {
	if tb.World == nil {
		return -1
	}
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	for i := 9; i <= 44; i++ {
		if tb.World.Inv[i].Count == 0 || tb.World.Inv[i].Name == "" {
			return i
		}
	}
	return -1
}

// unequipSlotToInv moves a worn armor/offhand item (slots 5..8 or 45) into an empty main-inventory slot.
func (tb *Toolbox) unequipSlotToInv(slotIdx int) (string, int, bool) {
	if slotIdx < 5 || (slotIdx > 8 && slotIdx != 45) {
		return "", -1, false
	}
	tb.syncInventoryNow()
	tb.World.Mu.RLock()
	cur := tb.World.Inv[slotIdx]
	tb.World.Mu.RUnlock()
	if cur.Count <= 0 || cur.Name == "" {
		return "", -1, false
	}
	emptyIdx := tb.findEmptyMainInvSlot()
	if emptyIdx < 0 {
		return cur.Name, -1, false
	}
	if !tb.movePlayerSlot(slotIdx, emptyIdx) {
		return cur.Name, -1, false
	}
	return cur.Name, emptyIdx, true
}

func (tb *Toolbox) useEquipSingle(args map[string]any) map[string]any {
	op := strings.ToLower(strings.TrimSpace(strArg(args, "op")))
	kw := strings.ToLower(strArg(args, "item"))
	targetSlot := strings.ToLower(strArg(args, "slot"))
	if targetSlot == "" {
		if kw != "" && kw != "none" && kw != "air" {
			targetSlot = inferDefaultEquipSlot(kw)
		} else {
			targetSlot = "hand"
		}
	}

	// Support explicit unequip (op="unequip" or item="none"/"air") for armor/offhand slots.
	if op == "unequip" || kw == "none" || kw == "air" {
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
			if kw != "" && kw != "none" && kw != "air" {
				dstIdx = tb.findEquippedSlotByKeyword(kw)
			}
		}
		if dstIdx < 0 {
			return map[string]any{"ok": false, "reason": "invalid_slot", "hint": "卸下装备需要指定 slot（head / torso / legs / feet / off-hand）或已穿戴的装备名。"}
		}
		name, movedTo, ok := tb.unequipSlotToInv(dstIdx)
		if !ok {
			if name == "" {
				return map[string]any{"ok": false, "reason": "slot_empty", "slot": targetSlot, "hint": "该装备槽当前为空。"}
			}
			return map[string]any{"ok": false, "reason": "inv_full", "item": name, "slot": targetSlot, "hint": "背包已满，请先腾出至少 1 个空位再卸下装备。"}
		}
		return map[string]any{"ok": true, "unequipped": name, "slot": targetSlot, "invSlot": movedTo}
	}

	if kw == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "请指定要装备的物品名称。"}
	}

	if targetSlot == "hand" {
		tb.syncInventoryNow()
		slot := tb.ensureInHotbarByKeyword(kw)
		if slot < 0 {
			return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s", kw)}
		}
		tb.selectHotbar(slot)
		held := tb.World.HeldItem()
		out := map[string]any{"ok": true, "equipped": held.Name, "slot": "hand"}
		if d := world.FormatSlotDetail(held); d != "" {
			out["detail"] = d
		}
		return out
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
	// Choose the best matching armor piece in the bag for the requested slot (not arbitrary slot order).
	srcIdx := -1
	bestScore := -1.0
	tb.World.Mu.RLock()
	for i := 9; i <= 44; i++ {
		sl := tb.World.Inv[i]
		if sl.Count <= 0 || sl.Name == "" || !world.ItemKeywordMatches(sl.Name, kw) {
			continue
		}
		if !isValidForArmorSlot(sl.Name, targetSlot) {
			continue
		}
		if sc := armorSlotScore(sl); sc > bestScore {
			bestScore = sc
			srcIdx = i
		}
	}
	worn := tb.World.Inv[dstIdx]
	tb.World.Mu.RUnlock()
	if srcIdx < 0 {
		// Idempotent equip: if the requested item is already worn in this slot (e.g. auto-equip race),
		// report success instead of no_item (which previously triggered duplicate crafting).
		if worn.Count > 0 && worn.Name != "" && world.ItemKeywordMatches(worn.Name, kw) {
			out := map[string]any{"ok": true, "equipped": worn.Name, "slot": targetSlot, "alreadyEquipped": true}
			if d := world.FormatSlotDetail(worn); d != "" {
				out["detail"] = d
			}
			return out
		}
		// If an item with that exact keyword exists but does not fit this slot, say so explicitly.
		if badIdx := tb.findAnyPlayerSlotByKeyword(kw); badIdx >= 0 {
			tb.World.Mu.RLock()
			badName := tb.World.Inv[badIdx].Name
			tb.World.Mu.RUnlock()
			return map[string]any{"ok": false, "reason": "incompatible_slot", "item": badName, "slot": targetSlot, "hint": fmt.Sprintf("%s 不能装备到 %s 槽位。", badName, targetSlot)}
		}
		return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s", kw)}
	}
	tb.World.Mu.RLock()
	itemName := tb.World.Inv[srcIdx].Name
	tb.World.Mu.RUnlock()

	if !isValidForArmorSlot(itemName, targetSlot) {
		return map[string]any{"ok": false, "reason": "incompatible_slot", "item": itemName, "slot": targetSlot, "hint": fmt.Sprintf("%s 不能装备到 %s 槽位。", itemName, targetSlot)}
	}

	if !tb.movePlayerSlot(srcIdx, dstIdx) {
		return map[string]any{"ok": false, "reason": "equip_failed", "hint": "背包已满或 RCON 不可用，无法交换装备槽位。"}
	}
	tb.World.Mu.RLock()
	eqSlot := tb.World.Inv[dstIdx]
	tb.World.Mu.RUnlock()
	out := map[string]any{"ok": true, "equipped": itemName, "slot": targetSlot}
	if d := world.FormatSlotDetail(eqSlot); d != "" {
		out["detail"] = d
	}
	return out
}

type dropRecipient struct {
	hasRecipient bool
	entityID     int32
	name         string
	x, y, z      float64
}

func mentionsTeammateDelivery(desc string) bool {
	dl := strings.ToLower(desc)
	for _, kw := range []string{"队友", "同伴", "丢给", "分给", "交给", "留给", "送给", "放到队友", "给moo"} {
		if strings.Contains(dl, kw) {
			return true
		}
	}
	return false
}

func (tb *Toolbox) resolveDropRecipient(args map[string]any) (rec dropRecipient, errOut map[string]any) {
	if tb.World == nil {
		return rec, nil
	}
	px, py, pz := tb.World.Pos()
	targetArg := strings.TrimSpace(strArg(args, "target"))
	desc := strArg(args, "description")

	playerDisplayName := func(e *world.Entity) string {
		if e == nil {
			return ""
		}
		if e.PlayerName != "" {
			return e.PlayerName
		}
		if tb.World != nil {
			if n := tb.World.Players[e.UUID]; n != "" {
				return n
			}
		}
		return ""
	}

	findNearestPlayer := func(matchName string, refX, refY, refZ, maxDist float64) (*world.Entity, string) {
		tb.World.Mu.RLock()
		defer tb.World.Mu.RUnlock()
		var best *world.Entity
		var bestName string
		bestD := maxDist
		ml := strings.ToLower(matchName)
		for _, e := range tb.World.Entities {
			if e == nil || e.ID == tb.World.EntityID || e.TypeName != "player" {
				continue
			}
			pName := playerDisplayName(e)
			if ml != "" && ml != "player" && ml != "teammate" && ml != "队友" &&
				!strings.EqualFold(pName, matchName) && fmt.Sprintf("entity:%d", e.ID) != ml {
				continue
			}
			d := dist3(e.X, e.Y, e.Z, refX, refY, refZ)
			if d <= bestD {
				cp := *e
				best = &cp
				bestName = pName
				if bestName == "" {
					bestName = "player"
				}
				bestD = d
			}
		}
		return best, bestName
	}

	if targetArg != "" {
		if p, pName := findNearestPlayer(targetArg, px, py, pz, 96.0); p != nil {
			return dropRecipient{hasRecipient: true, entityID: p.ID, name: pName, x: p.X, y: p.Y, z: p.Z}, nil
		}
		if e := tb.findEntityByName(targetArg, 48.0); e != nil {
			return dropRecipient{hasRecipient: true, entityID: e.ID, name: e.TypeName, x: e.X, y: e.Y, z: e.Z}, nil
		}
		return rec, map[string]any{
			"ok":     false,
			"reason": "recipient_not_nearby",
			"target": targetArg,
			"hint":   fmt.Sprintf("附近可见范围内未找到 %s，请先汇合到同一位置再当面丢物品。", targetArg),
		}
	}

	if hasXYZ(args) {
		tx := numArg(args, "x", px) + 0.5
		ty := numArg(args, "y", py)
		tz := numArg(args, "z", pz) + 0.5
		if p, pName := findNearestPlayer("", tx, ty, tz, 3.5); p != nil {
			return dropRecipient{hasRecipient: true, entityID: p.ID, name: pName, x: p.X, y: p.Y, z: p.Z}, nil
		}
		return dropRecipient{hasRecipient: true, name: "target_pos", x: tx, y: ty, z: tz}, nil
	}

	// Detect implicit teammate delivery (e.g. description="把面包丢给moo" / "给队友留口粮") so food is never tossed behind our own back!
	tb.World.Mu.RLock()
	var namedPlayer *world.Entity
	var namedStr string
	dl := strings.ToLower(desc)
	for _, e := range tb.World.Entities {
		if e == nil || e.ID == tb.World.EntityID || e.TypeName != "player" {
			continue
		}
		pName := playerDisplayName(e)
		if pName != "" && strings.Contains(dl, strings.ToLower(pName)) {
			cp := *e
			namedPlayer = &cp
			namedStr = pName
			break
		}
	}
	tb.World.Mu.RUnlock()
	if namedPlayer != nil {
		return dropRecipient{hasRecipient: true, entityID: namedPlayer.ID, name: namedStr, x: namedPlayer.X, y: namedPlayer.Y, z: namedPlayer.Z}, nil
	}
	if mentionsTeammateDelivery(desc) {
		if p, pName := findNearestPlayer("", px, py, pz, 64.0); p != nil {
			return dropRecipient{hasRecipient: true, entityID: p.ID, name: pName, x: p.X, y: p.Y, z: p.Z}, nil
		}
		return rec, map[string]any{
			"ok":     false,
			"reason": "recipient_not_nearby",
			"hint":   "附近 64 格内没有队友实体，原地丢弃对方拿不到；请先汇合到同一位置再当面丢物品。",
		}
	}
	return rec, nil
}

// solveDropAimToTarget searches throw pitches along the yaw toward (rx, ry, rz) using 3D ItemEntity
// trajectory simulation so the thrown item settles right inside the recipient's pickup magnet (<=1.85m).
func (tb *Toolbox) solveDropAimToTarget(px, py, pz, eyeH, rx, ry, rz float64) (yaw, pitch float32, land motion.Vec3, ok bool) {
	dx, dz := rx-px, rz-pz
	horiz := math.Hypot(dx, dz)
	if horiz < 0.08 {
		yaw = tb.World.Yaw
	} else {
		yaw = float32(-math.Atan2(dx, dz) * 180.0 / math.Pi)
	}
	bestDist := math.Inf(1)
	for deg := -24.0; deg <= 48.0; deg += 6.0 {
		p := float32(deg)
		pt, safe := motion.SimulateItemDrop3D(tb.World, px, py, pz, eyeH, yaw, p)
		if !safe {
			continue
		}
		hErr := math.Hypot(pt.X-rx, pt.Z-rz)
		vErr := math.Abs(pt.Y - ry)
		d := hErr + vErr*0.8
		if hErr <= 1.85 && vErr <= 1.9 && d < bestDist {
			bestDist = d
			pitch = p
			land = pt
			ok = true
		}
	}
	return yaw, pitch, land, ok
}

func (tb *Toolbox) prepareDropAim(ctx context.Context, rec dropRecipient) (landedAt *[3]int, errOut map[string]any) {
	if tb.Ctrl == nil || tb.World == nil {
		return nil, nil
	}
	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	sneak := tb.World.Sneaking
	tb.World.Mu.RUnlock()
	eyeH := 1.62
	if sneak {
		eyeH = 1.27
	}

	if rec.hasRecipient {
		yaw, pitch, land, ok := tb.solveDropAimToTarget(px, py, pz, eyeH, rec.x, rec.y, rec.z)
		if !ok {
			// Walk within 2.0m throw range of the recipient first!
			mv := tb.Ctrl.Goto(ctx, rec.x, rec.y, rec.z, 2.0, 8*time.Second)
			if mv.Reason == "interrupted_by_damage" {
				return nil, map[string]any{"ok": false, "reason": "interrupted_by_damage", "hint": "走近丢物品目标途中受到攻击，已中止。"}
			}
			tb.World.Mu.RLock()
			px, py, pz = tb.World.X, tb.World.Y, tb.World.Z
			if rec.entityID != 0 {
				if live, exists := tb.World.Entities[rec.entityID]; exists && live != nil {
					rec.x, rec.y, rec.z = live.X, live.Y, live.Z
				}
			}
			tb.World.Mu.RUnlock()
			yaw, pitch, land, ok = tb.solveDropAimToTarget(px, py, pz, eyeH, rec.x, rec.y, rec.z)
		}
		if !ok {
			return nil, map[string]any{
				"ok":           false,
				"reason":       "recipient_unreachable",
				"recipient":    rec.name,
				"recipientPos": [3]int{int(math.Floor(rec.x)), int(math.Floor(rec.y)), int(math.Floor(rec.z))},
				"hint":         "当前与目标隔着楼板或地形无法走近（物品抛投仅约 2.5 格），原地丢弃会落在你自己脚下对方捡不到；请先下楼/汇合到同一层 2.5 格无遮挡距离内再丢。",
			}
		}
		tb.Ctrl.Stop()
		tb.Ctrl.LookAnglesFast(yaw, pitch)
		time.Sleep(55 * time.Millisecond)
		lp := [3]int{int(math.Floor(land.X)), int(math.Floor(land.Y)), int(math.Floor(land.Z))}
		return &lp, nil
	}

	// Discard mode (no recipient): pick the safest dry horizontal throw trajectory via SimulateItemDrop3D.
	bestYaw := tb.World.Yaw
	bestScore := math.Inf(-1)
	var bestLand motion.Vec3
	hasBest := false
	for deg := 0.0; deg < 360.0; deg += 45.0 {
		candYaw := float32(deg)
		pt, safe := motion.SimulateItemDrop3D(tb.World, px, py, pz, eyeH, candYaw, -8.5)
		if !safe {
			continue
		}
		d := math.Hypot(pt.X-px, pt.Z-pz) - math.Abs(pt.Y-py)*0.6
		if d > bestScore {
			bestScore = d
			bestYaw = candYaw
			bestLand = pt
			hasBest = true
		}
	}
	tb.Ctrl.Stop()
	if hasBest {
		tb.Ctrl.LookAnglesFast(bestYaw, -8.5)
		time.Sleep(50 * time.Millisecond)
		lp := [3]int{int(math.Floor(bestLand.X)), int(math.Floor(bestLand.Y)), int(math.Floor(bestLand.Z))}
		return &lp, nil
	}
	tb.aimForDrop()
	return nil, nil
}

func (tb *Toolbox) useDrop(ctx context.Context, args map[string]any) map[string]any {
	tb.closeActiveWindow()
	rec, errOut := tb.resolveDropRecipient(args)
	if errOut != nil {
		return errOut
	}
	landedAt, errOut := tb.prepareDropAim(ctx, rec)
	if errOut != nil {
		return errOut
	}

	if batch := parseBatchItems(args); len(batch) > 0 {
		var dropped []map[string]any
		var failed []map[string]any
		defaultBatchCnt := 64
		if rec.hasRecipient {
			// When handing items to a teammate, bare item strings default to 1 rather than dumping our whole food stack!
			defaultBatchCnt = 1
		}
		for _, spec := range batch {
			sub := map[string]any{"item": spec.Item}
			if spec.HasCount {
				sub["count"] = float64(spec.Count)
			} else {
				sub["count"] = float64(defaultBatchCnt)
			}
			r := tb.dropPreparedItem(sub)
			if r["ok"] == true {
				dropped = append(dropped, map[string]any{"item": r["dropped"], "count": r["count"]})
			} else {
				failed = append(failed, map[string]any{"item": spec.Item, "reason": r["reason"]})
			}
		}
		out := map[string]any{"ok": len(dropped) > 0, "dropped": dropped}
		if rec.hasRecipient {
			out["recipient"] = rec.name
		}
		if landedAt != nil {
			out["dropPos"] = *landedAt
		}
		if len(failed) > 0 {
			out["failed"] = failed
		}
		return out
	}
	res := tb.dropPreparedItem(args)
	if res["ok"] == true {
		if rec.hasRecipient {
			res["recipient"] = rec.name
		}
		if landedAt != nil {
			res["dropPos"] = *landedAt
		}
	}
	return res
}

// aimForDrop turns toward the safest dry, open horizontal direction (avoiding water, lava,
// and deep cliffs!) so thrown items land on reachable dry ground instead of drifting away in a river.
func (tb *Toolbox) aimForDrop() {
	if tb.Ctrl == nil || tb.World == nil {
		return
	}
	px, py, pz := tb.World.Pos()
	bx, by, bz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	bestDX, bestDZ := tb.pickBestDropDir(bx, by, bz)
	// Slight upward throw arc (eyeY + 0.45 at 3 blocks ≈ -8.5° pitch) clears the 1.25-block pickup magnet.
	tb.Ctrl.LookAt(px+float64(bestDX)*3.0, py+2.07, pz+float64(bestDZ)*3.0)
	time.Sleep(60 * time.Millisecond)
}

func (tb *Toolbox) pickBestDropDir(bx, by, bz int) (int, int) {
	dirs := [4][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}
	bestDX, bestDZ := 1, 0
	bestScore := math.Inf(-1)
	for _, d := range dirs {
		score := 0.0
		for step := 1; step <= 3; step++ {
			nx, nz := bx+d[0]*step, bz+d[1]*step
			foot := tb.World.GetBlockName(nx, by, nz)
			eye := tb.World.GetBlockName(nx, by+1, nz)
			if !world.IsPassable(foot) || !world.IsPassable(eye) {
				break
			}
			below1 := tb.World.GetBlockName(nx, by-1, nz)
			below2 := tb.World.GetBlockName(nx, by-2, nz)
			if world.IsLiquid(foot) || world.IsLiquid(below1) || world.IsLiquid(below2) {
				// Strongly avoid throwing items into rivers, lakes, or lava!
				score -= 100.0
			} else if foot == "fire" || below1 == "fire" || below1 == "cactus" || below1 == "magma_block" {
				score -= 120.0
			} else if world.IsSolid(below1) {
				score += 20.0
			} else if world.IsSolid(below2) {
				score += 10.0
			} else {
				// Deep drop / cliff
				score -= 40.0
			}
		}
		if score > bestScore {
			bestScore = score
			bestDX, bestDZ = d[0], d[1]
		}
	}
	return bestDX, bestDZ
}

// throwSlotPacket emits vanilla C2SPlayContainerClick(mode=4 THROW) from any player inventory slot (9..44),
// throwing along the player's current (Yaw, Pitch) even when all 37 inventory+hotbar slots are 100% full!
func (tb *Toolbox) throwSlotPacket(srcIdx int, dropEntireSlot bool) {
	if tb.Client == nil || tb.World == nil {
		return
	}
	tb.World.Mu.RLock()
	stateID := tb.World.PlayerWindowStateID
	tb.World.Mu.RUnlock()
	btn := byte(0)
	if dropEntireSlot {
		btn = 1
	}
	var buf bytes.Buffer
	_, _ = pk.VarInt(0).WriteTo(&buf)            // window_id = 0 (player inventory)
	_, _ = pk.VarInt(stateID).WriteTo(&buf)      // state_id
	_, _ = pk.Short(int16(srcIdx)).WriteTo(&buf) // slot
	_, _ = pk.Byte(btn).WriteTo(&buf)            // 0 = throw 1 item, 1 = throw full slot stack
	_, _ = pk.VarInt(4).WriteTo(&buf)            // mode 4 = ClickType.THROW
	_, _ = pk.VarInt(0).WriteTo(&buf)            // changed_slots len = 0
	_, _ = pk.Boolean(false).WriteTo(&buf)       // carried_item = empty
	_ = tb.Client.WritePacket(pk.Packet{ID: proto.C2SPlayContainerClick, Data: buf.Bytes()})
}

func (tb *Toolbox) dropPreparedItem(args map[string]any) map[string]any {
	kw := normalizeItemKeyword(strArg(args, "item"))
	if kw != "" {
		tb.syncInventoryNow()
		// Always drop the LOWEST-quality matching stack (unenchanted / most-worn first).
		worstIdx := tb.findWorstPlayerSlotByKeyword(kw)
		if worstIdx < 0 {
			return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s", kw)}
		}
		tb.World.Mu.RLock()
		sl := tb.World.Inv[worstIdx]
		heldIdx := 36 + int(tb.World.HeldSlot)
		tb.World.Mu.RUnlock()
		cnt := int(numArg(args, "count", 1))
		if cnt < 1 {
			cnt = 1
		}
		if cnt > int(sl.Count) {
			cnt = int(sl.Count)
		}
		if worstIdx == heldIdx && tb.Client != nil {
			if cnt >= int(sl.Count) {
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionDropAllItems), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
			} else {
				for i := 0; i < cnt; i++ {
					_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionDropItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
				}
			}
		} else {
			if cnt >= int(sl.Count) {
				tb.throwSlotPacket(worstIdx, true)
			} else {
				for i := 0; i < cnt; i++ {
					tb.throwSlotPacket(worstIdx, false)
				}
			}
		}
		tb.World.Mu.Lock()
		if tb.World.Inv[worstIdx].Count <= int32(cnt) {
			tb.World.Inv[worstIdx] = world.Slot{}
		} else {
			tb.World.Inv[worstIdx].Count -= int32(cnt)
		}
		tb.World.Mu.Unlock()
		tb.markDropped(sl.Name)
		time.Sleep(120 * time.Millisecond)
		tb.syncInventoryNow()
		return map[string]any{"ok": true, "dropped": sl.Name, "count": cnt}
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
	if tb.Client != nil {
		if cnt >= int(held.Count) {
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionDropAllItems), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
		} else {
			for i := 0; i < cnt; i++ {
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionDropItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
			}
		}
	}
	tb.markDropped(held.Name)
	time.Sleep(120 * time.Millisecond)
	tb.syncInventoryNow()
	return map[string]any{"ok": true, "dropped": held.Name, "count": cnt}
}

func (tb *Toolbox) useDismount() map[string]any {
	tb.Ctrl.SetSneak(true)
	defer tb.Ctrl.SetSneak(false)
	time.Sleep(160 * time.Millisecond)
	tb.World.Mu.RLock()
	stillRiding := tb.World.RidingID != 0
	tb.World.Mu.RUnlock()
	return map[string]any{"ok": !stillRiding, "dismounted": !stillRiding}
}
