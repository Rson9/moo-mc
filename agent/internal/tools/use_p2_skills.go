package tools

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// findSafeElytraRocketSlot returns an inventory slot (hotbar preferred) holding a plain
// star-free firework_rocket (HasFireworkStar == false). Returns (-1, hasStarRocket).
func (tb *Toolbox) findSafeElytraRocketSlot() (int, bool) {
	if tb.World == nil {
		return -1, false
	}
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	hasStarRocket := false
	for _, rng := range [2][2]int{{36, 44}, {9, 35}} {
		for i := rng[0]; i <= rng[1]; i++ {
			s := tb.World.Inv[i]
			if s.Count <= 0 || s.Name != "firework_rocket" {
				continue
			}
			if s.HasFireworkStar {
				hasStarRocket = true
				continue
			}
			return i, hasStarRocket
		}
	}
	return -1, hasStarRocket
}

// useFly performs Elytra aerodynamic flight toward target (x, y, z) with mandatory
// Firework Star Explosion Guard (refuses rockets containing firework stars that explode on self!).
func (tb *Toolbox) useFly(ctx context.Context, args map[string]any) map[string]any {
	if tb.World == nil || tb.Client == nil || tb.Ctrl == nil {
		return map[string]any{"ok": false, "reason": "world_not_ready"}
	}
	if !hasXYZ(args) {
		return map[string]any{"ok": false, "reason": "missing_coords", "hint": "鞘翅飞行需要目标坐标 x, y, z。"}
	}
	tx, ty, tz := numArg(args, "x", 0), numArg(args, "y", 80), numArg(args, "z", 0)

	// 1. Verify or auto-equip Elytra with safe durability (> 5 so it won't break mid-air!).
	tb.World.Mu.RLock()
	chest := tb.World.Inv[6]
	tb.World.Mu.RUnlock()
	if chest.Name != "elytra" || chest.Count <= 0 {
		eq := tb.useEquipSingle(map[string]any{"item": "elytra", "slot": "chest"})
		if ok, _ := eq["ok"].(bool); !ok {
			return map[string]any{"ok": false, "reason": "no_elytra", "hint": "未穿戴且背包中没有鞘翅 (elytra)。"}
		}
		tb.World.Mu.RLock()
		chest = tb.World.Inv[6]
		tb.World.Mu.RUnlock()
	}
	remDur := 432 - int(chest.Damage)
	if remDur <= 5 {
		return map[string]any{"ok": false, "reason": "elytra_low_durability", "remaining": remDur, "hint": "鞘翅耐久已不足 5 点，禁止起飞防高空失速摔死，请先用幻翼膜修复或经验修补。"}
	}

	// 2. Firework Star Guard: check for plain star-free rockets before taking off!
	rocketSlot, hasStarRocket := tb.findSafeElytraRocketSlot()
	if rocketSlot < 0 && hasStarRocket {
		return map[string]any{
			"ok":     false,
			"reason": "firework_star_hazard",
			"hint":   "背包里的烟花火箭含有烟花之星 (Firework Star)！鞘翅飞行时使用会在自身爆炸造成 5~19 点致命伤害，已拦截。请用纯纸 + 火药合成无星烟花火箭后再起飞。",
		}
	}

	rocketHotbar := -1
	if rocketSlot >= 36 {
		rocketHotbar = rocketSlot - 36
	} else if rocketSlot >= 9 {
		if tb.movePlayerSlot(rocketSlot, 36+tb.World.HeldSlot) {
			rocketHotbar = tb.World.HeldSlot
		}
	}

	// 3. Jump + activate START_FALL_FLYING(6) + optional plain firework boost!
	px, py, pz := tb.World.Pos()
	dx, dz := tx-px, tz-pz
	initYaw := float32(-math.Atan2(dx, dz) * 180.0 / math.Pi)
	tb.Ctrl.LookAngles(initYaw, -18.0)
	tb.Ctrl.Jump(180 * time.Millisecond)
	time.Sleep(160 * time.Millisecond)
	if !tb.Ctrl.StartElytraGlide() {
		return map[string]any{"ok": false, "reason": "glide_failed", "hint": "无法激活鞘翅滑翔（请确认在开阔露天处起飞）。"}
	}
	defer func() {
		tb.Ctrl.StopElytraGlide()
		tb.Ctrl.Stop()
	}()

	tgt := motion.Vec3{X: tx, Y: ty + 8, Z: tz}
	tb.Ctrl.SetTarget(&tgt)

	boosts := 0
	lastBoostAt := time.Time{}
	// Fire an initial plain rocket right after entering FallFlying so ground-level takeoff gains instant thrust!
	if rocketHotbar >= 0 {
		tb.World.Mu.RLock()
		rSlot := tb.World.Inv[36+rocketHotbar]
		curYaw, curPitch := tb.World.Yaw, tb.World.Pitch
		tb.World.Mu.RUnlock()
		if rSlot.Count > 0 && rSlot.Name == "firework_rocket" && !rSlot.HasFireworkStar {
			tb.selectHotbar(rocketHotbar)
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(curYaw), pk.Float(curPitch)))
			tb.Ctrl.ApplyElytraRocketBoost(25)
			boosts++
			lastBoostAt = time.Now()
		}
	}
	maxDur := time.Duration(intArg(args, "max_sec", 25)) * time.Second
	if maxDur > 60*time.Second {
		maxDur = 60 * time.Second
	}
	deadline := time.Now().Add(maxDur)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		cpx, cpy, cpz := tb.World.Pos()
		hDist := math.Hypot(tx-cpx, tz-cpz)
		tb.World.Mu.RLock()
		gliding := tb.World.FallFlying
		onGnd := tb.World.OnGround
		curYaw, curPitch := tb.World.Yaw, tb.World.Pitch
		tb.World.Mu.RUnlock()

		if hDist <= 6.0 {
			// Descend smoothly for landing.
			landTgt := motion.Vec3{X: tx, Y: ty, Z: tz}
			tb.Ctrl.SetTarget(&landTgt)
			if onGnd || math.Abs(cpy-ty) <= 4.0 {
				break
			}
		}
		if !gliding || onGnd {
			break
		}
		// Fire a plain star-free rocket boost when still far or below target altitude.
		if rocketHotbar >= 0 && hDist > 18.0 && (cpy < ty+6.0 || time.Since(lastBoostAt) >= 4*time.Second) && time.Since(lastBoostAt) >= 2200*time.Millisecond {
			tb.World.Mu.RLock()
			rSlot := tb.World.Inv[36+rocketHotbar]
			tb.World.Mu.RUnlock()
			if rSlot.Count > 0 && rSlot.Name == "firework_rocket" && !rSlot.HasFireworkStar {
				tb.selectHotbar(rocketHotbar)
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(curYaw), pk.Float(curPitch)))
				tb.Ctrl.ApplyElytraRocketBoost(25)
				boosts++
				lastBoostAt = time.Now()
			}
		}
		time.Sleep(120 * time.Millisecond)
	}
	fx, fy, fz := tb.World.Pos()
	moved := dist3(px, py, pz, fx, fy, fz)
	remDist := math.Hypot(tx-fx, tz-fz)
	flewOK := moved >= 6.0 || remDist <= 6.0
	res := map[string]any{
		"ok":     flewOK,
		"action": "fly",
		"boosts": boosts,
		"moved":  math.Round(moved*10) / 10,
		"pos":    [3]int{int(math.Floor(fx)), int(math.Floor(fy)), int(math.Floor(fz))},
		"dist":   math.Round(remDist*10) / 10,
	}
	if !flewOK {
		res["reason"] = "stalled_on_takeoff"
		res["hint"] = "起飞滑翔位移不足（平地起飞建议携带无星烟花火箭或从高处跃下）。"
	}
	return res
}

// useBoatTrap places a carried boat directly at a target mob's feet to immobilize
// dangerous/elusive mobs (Enderman, Piglin Brute, Vindicator, Villager) for zero-damage control!
func (tb *Toolbox) useBoatTrap(ctx context.Context, args map[string]any) map[string]any {
	if tb.World == nil || tb.Client == nil || tb.Ctrl == nil {
		return map[string]any{"ok": false, "reason": "world_not_ready"}
	}
	boatSlot := tb.ensureInHotbar(func(n string) bool { return proto.ItemHasTag(n, proto.ItemTagBoat) })
	if boatSlot < 0 {
		return map[string]any{"ok": false, "reason": "no_boat", "hint": "背包里没有木船或竹筏，请先用 5 块木板合成一只船。"}
	}
	want := strings.ToLower(strings.TrimSpace(strArg(args, "target")))
	px, py, pz := tb.World.Pos()
	var tgt *world.Entity
	bestD := 14.0
	tb.World.Mu.RLock()
	for _, e := range tb.World.Entities {
		if e == nil || e.ID == tb.World.EntityID || e.TypeName == "player" || e.TypeName == "item" || e.TypeName == "experience_orb" {
			continue
		}
		if want != "" && !strings.Contains(strings.ToLower(e.TypeName), want) {
			continue
		}
		if want == "" && e.TypeName != "enderman" && e.TypeName != "piglin_brute" && e.TypeName != "vindicator" && e.TypeName != "villager" {
			continue
		}
		if d := dist3(e.X, e.Y, e.Z, px, py, pz); d < bestD {
			bestD = d
			cp := *e
			tgt = &cp
		}
	}
	tb.World.Mu.RUnlock()
	if tgt == nil {
		return map[string]any{"ok": false, "reason": "no_target", "hint": "附近 14 格内没有适合用船困住的目标生物（可传 target 如 enderman/piglin_brute/vindicator/villager）。"}
	}
	if bestD > 4.2 {
		mv := tb.Ctrl.Goto(ctx, tgt.X, tgt.Y, tgt.Z, 3.2, 4000*time.Millisecond)
		if mv.Reason == "interrupted_by_damage" {
			return map[string]any{"ok": false, "reason": "interrupted_by_damage"}
		}
	}
	tb.Ctrl.Stop()
	tb.selectHotbar(boatSlot)

	bx, by, bz := int(math.Floor(tgt.X)), int(math.Floor(tgt.Y))-1, int(math.Floor(tgt.Z))
	tb.Ctrl.LookAt(tgt.X, float64(by)+1.0, tgt.Z)
	time.Sleep(50 * time.Millisecond)
	tb.World.Mu.RLock()
	yaw, pitch := tb.World.Yaw, tb.World.Pitch
	tb.World.Mu.RUnlock()

	_ = tb.Client.WritePacket(pk.Marshal(
		proto.C2SPlayUseItemOn, pk.VarInt(0),
		pk.Long(world.EncodeBlockPos(bx, by, bz)),
		pk.VarInt(1), pk.Float(0.5), pk.Float(1.0), pk.Float(0.5),
		pk.Boolean(false), pk.Boolean(false), pk.VarInt(tb.Ctrl.NextSeq()),
	))
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
	time.Sleep(150 * time.Millisecond)
	return map[string]any{
		"ok":     true,
		"action": "boat_trap",
		"target": tgt.TypeName,
		"pos":    [3]int{bx, by + 1, bz},
		"hint":   fmt.Sprintf("已在 %s 脚下放置木船困怪，可安全保持距离无伤处理。", tgt.TypeName),
	}
}

// canopyPositions computes the 2-block-clearance overhead ceiling coordinates (y+2) centered on (cx, cy, cz):
// blocks 2.4-tall Wither Skeletons and 2.9-tall Endermen while the 1.8-tall player walks freely underneath!
func canopyPositions(cx, cy, cz int, wide bool) [][3]int {
	y := cy + 2
	if !wide {
		return [][3]int{{cx, y, cz}, {cx - 1, y, cz}, {cx + 1, y, cz}}
	}
	var out [][3]int
	for dx := -1; dx <= 1; dx++ {
		for dz := -1; dz <= 1; dz++ {
			out = append(out, [3]int{cx + dx, y, cz + dz})
		}
	}
	return out
}

// useCanopy builds a rapid 2-block-clearance overhead roof (3x3 or 3-wide beam) at y+2
// using blast-resistant blocks so Wither Skeletons (2.4m) and Endermen (2.9m) cannot enter!
func (tb *Toolbox) useCanopy(ctx context.Context, args map[string]any) map[string]any {
	if tb.World == nil {
		return map[string]any{"ok": false, "reason": "world_not_ready"}
	}
	force, _ := args["force"].(bool)
	if !force {
		hasTallThreat := tb.findNearestHostile(20, "enderman") != nil || tb.findNearestHostile(20, "wither_skeleton") != nil
		if !hasTallThreat {
			return map[string]any{
				"ok":      true,
				"action":  "canopy",
				"placed":  0,
				"skipped": "no_tall_hostile",
				"hint":    "附近 20 格内无末影人或凋灵骷髅威胁（潜影弹由反射层挥击拍碎），已跳过头顶搭矮棚以免阻挡攀爬与寻路。",
			}
		}
		tb.World.Mu.RLock()
		hp := tb.World.Health
		highArmor := 0
		for _, slotIdx := range []int{5, 6, 7, 8} {
			nm := tb.World.Inv[slotIdx].Name
			if strings.HasPrefix(nm, "netherite_") || strings.HasPrefix(nm, "diamond_") {
				highArmor++
			}
		}
		tb.World.Mu.RUnlock()
		if highArmor >= 3 && hp >= 10 {
			return map[string]any{
				"ok":      true,
				"action":  "canopy",
				"placed":  0,
				"skipped": "well_armored",
				"hint":    "当前高护甲且血量充足，反射层可直接近战反击末影人/凋灵骷髅，无需在头顶搭矮棚挡路。",
			}
		}
	}
	mat := tb.pickBridgeBlock()
	if mat == "" {
		return map[string]any{"ok": false, "reason": "no_blocks", "hint": "背包缺少可搭顶棚的实心方块（推荐圆石/黑石/玄武岩）。"}
	}
	px, py, pz := tb.World.Pos()
	cx, cy, cz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	wide := strings.ToLower(strArg(args, "op")) != "beam"
	targets := canopyPositions(cx, cy, cz, wide)
	var needed [][3]int
	for _, p := range targets {
		if !world.IsSolid(tb.World.GetBlockName(p[0], p[1], p[2])) {
			needed = append(needed, p)
		}
	}
	if len(needed) == 0 {
		return map[string]any{"ok": true, "action": "canopy", "placed": 0, "hint": "头顶 2 格高防高怪顶棚已完整，可在棚下安全修脚输出凋灵骷髅/末影人。"}
	}
	// Open-field support check: y+2 roof blocks cannot float in mid-air without a neighboring solid block!
	// If none of the target roof blocks currently touches an existing solid block, build a 2-high corner
	// pillar first (at [cx+dx, cy, cz+dz] and [cx+dx, cy+1, cz+dz]) so PlaceBurst attaches cleanly.
	hasRoofSupport := false
	dirs6 := [6][3]int{{1, 0, 0}, {-1, 0, 0}, {0, 1, 0}, {0, -1, 0}, {0, 0, 1}, {0, 0, -1}}
	for _, p := range needed {
		for _, d := range dirs6 {
			if world.IsSolid(tb.World.GetBlockName(p[0]+d[0], p[1]+d[1], p[2]+d[2])) {
				hasRoofSupport = true
				break
			}
		}
		if hasRoofSupport {
			break
		}
	}
	if !hasRoofSupport {
		pillarCands := [][2]int{{1, 1}, {-1, 1}, {1, -1}, {-1, -1}}
		if !wide {
			pillarCands = [][2]int{{1, 0}, {-1, 0}}
		}
		for _, c := range pillarCands {
			px0, pz0 := cx+c[0], cz+c[1]
			if world.IsSolid(tb.World.GetBlockName(px0, cy-1, pz0)) {
				var pillar [][3]int
				if !world.IsSolid(tb.World.GetBlockName(px0, cy, pz0)) {
					pillar = append(pillar, [3]int{px0, cy, pz0})
				}
				if !world.IsSolid(tb.World.GetBlockName(px0, cy+1, pz0)) {
					pillar = append(pillar, [3]int{px0, cy + 1, pz0})
				}
				needed = append(pillar, needed...)
				break
			}
		}
	}
	placed, missed := tb.placeBurstOpts(ctx, mat, needed, "use:canopy", true)
	return map[string]any{
		"ok":     len(placed) > 0,
		"action": "canopy",
		"item":   mat,
		"placed": len(placed),
		"missed": len(missed),
		"hint":   fmt.Sprintf("已在头顶 y=%d 搭起 %d 格 2 格限高防怪棚（凋灵骷髅 2.4m / 末影人 2.9m 均无法钻入）。", cy+2, len(placed)),
	}
}

// useCrossbowAttack loads a carried Crossbow (1.35s vanilla draw) and fires toward target with ballistic lead.
func (tb *Toolbox) useCrossbowAttack(ctx context.Context, target *world.Entity, crossbowSlot int, shots int) map[string]any {
	if tb.Client == nil || tb.World == nil || tb.Ctrl == nil || target == nil {
		return map[string]any{"ok": false, "reason": "client_unavailable"}
	}
	tb.Ctrl.Stop()
	tb.selectHotbar(crossbowSlot)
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

	fired := 0
	for s := 0; s < shots; s++ {
		if ctx.Err() != nil {
			break
		}
		tb.World.Mu.RLock()
		e, exists := tb.World.Entities[target.ID]
		if !exists {
			tb.World.Mu.RUnlock()
			break
		}
		ex, ey, ez := e.X, e.Y, e.Z
		evx, evy, evz := e.VX, e.VY, e.VZ
		freshVel := !e.LastMoveAt.IsZero() && time.Since(e.LastMoveAt) < 400*time.Millisecond
		px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
		tb.World.Mu.RUnlock()

		dist := dist3(ex, ey, ez, px, py, pz)
		if dist > 85 {
			break
		}
		leadX, leadY, leadZ := leadBowTarget(ex, ey+targetCenterHeight(target.TypeName), ez, evx, evy, evz, freshVel, dist)
		yaw, pitch := calcBowAnglesArc(px, py+1.62, pz, leadX, leadY, leadZ, false)
		tb.Ctrl.LookAngles(yaw, pitch)
		if tb.Client != nil {
			time.Sleep(55 * time.Millisecond)
		}
		// Step 1: Load crossbow (~1.35s vanilla base charge time) ONLY if not already charged!
		alreadyCharged := tb.World.HeldItem().ChargedProjectile
		if !alreadyCharged {
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
			select {
			case <-ctx.Done():
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
				break
			case <-time.After(1380 * time.Millisecond):
			}
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
			time.Sleep(80 * time.Millisecond)
		}

		// Step 2: Re-aim at live target position, fire loaded crossbow, and release right-click
		// immediately so server never leaves the player stuck in 0.2x slow-draw state!
		tb.World.Mu.RLock()
		if live, ok := tb.World.Entities[target.ID]; ok {
			ex, ey, ez = live.X, live.Y, live.Z
		}
		px, py, pz = tb.World.X, tb.World.Y, tb.World.Z
		tb.World.Mu.RUnlock()
		yaw, pitch = calcBowAnglesArc(px, py+1.62, pz, ex, ey+targetCenterHeight(target.TypeName), ez, false)
		tb.Ctrl.LookAngles(yaw, pitch)
		if tb.Client != nil {
			time.Sleep(55 * time.Millisecond)
		}
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
		fired++
		time.Sleep(220 * time.Millisecond)
	}
	tb.World.Mu.RLock()
	_, alive := tb.World.Entities[target.ID]
	tb.World.Mu.RUnlock()
	return map[string]any{
		"ok":       fired > 0,
		"mode":     "crossbow",
		"target":   target.TypeName,
		"shots":    fired,
		"defeated": !alive,
	}
}
