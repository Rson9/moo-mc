package tools

import (
	"context"
	"fmt"
	"math"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// Vanilla Minecraft ThrownEnderpearl (ThrowableItemProjectile) physics constants:
//   - Initial speed: 1.5 blocks/tick (EnderpearlItem.use -> shootFromRotation(..., 0.0F, 1.5F, 1.0F))
//   - Air drag: 0.99 / tick (0.80 / tick in water)
//   - Gravity: 0.03 blocks/tick^2 (ThrowableItemProjectile.getDefaultGravity)
//   - Spawn offset: (px, eyeY - 0.1, pz)
const (
	pearlInitSpeed = 1.5
	pearlAirDrag   = 0.99
	pearlWaterDrag = 0.80
	pearlGravity   = 0.03
	pearlMaxTicks  = 140
)

type pearlSimResult struct {
	Hit        bool
	Safe       bool
	UnsafeWhy  string
	HitBlock   string
	HitBlockAt [3]int
	HitTopFace bool
	HitX       float64
	HitY       float64
	HitZ       float64
	StandX     float64
	StandY     float64
	StandZ     float64
	DropDist   float64
	Ticks      int
	Yaw        float32
	Pitch      float32
}

// simulatePearl2D steps vanilla Ender Pearl drag+gravity physics in the 2D vertical plane
// (horizontal distance r, vertical offset y relative to eyeY) to solve elevation angles accurately.
func simulatePearl2D(elevRad, targetHoriz, targetDY float64) (yAtTarget float64, flightTicks float64, reached bool) {
	vr := math.Cos(elevRad) * pearlInitSpeed
	vy := math.Sin(elevRad) * pearlInitSpeed
	r, y := 0.0, -0.1
	for tick := 1; tick <= pearlMaxTicks; tick++ {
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
		vr *= pearlAirDrag
		vy = vy*pearlAirDrag - pearlGravity
		if vr < 0.03 || (vy < 0 && y < targetDY-35) {
			break
		}
	}
	return y, pearlMaxTicks, false
}

// solvePearlElevation computes the elevation angle (radians) for a vanilla Ender Pearl
// (v0=1.5, drag=0.99, g=0.03) to cross targetHoriz at height targetDY (relative to eyeY).
func solvePearlElevation(targetHoriz, targetDY float64, highArc bool) (float64, bool) {
	if targetHoriz < 0.15 {
		if targetDY > 25.5 {
			return 88.0 * math.Pi / 180.0, false
		}
		if targetDY >= 0 {
			return 88.0 * math.Pi / 180.0, true
		}
		return -88.0 * math.Pi / 180.0, true
	}

	lo, hi := -86.0*math.Pi/180.0, 86.0*math.Pi/180.0
	bestPeakAng := 45.0 * math.Pi / 180.0
	bestPeakY := -1e9
	for deg := -65.0; deg <= 84.0; deg += 3.0 {
		ang := deg * math.Pi / 180.0
		y, _, ok := simulatePearl2D(ang, targetHoriz, targetDY)
		if ok && y > bestPeakY {
			bestPeakY = y
			bestPeakAng = ang
		}
	}
	if bestPeakY < targetDY-0.35 {
		return bestPeakAng, false
	}
	if !highArc {
		hi = bestPeakAng
		for a := hi; a >= lo; a -= 3.0 * math.Pi / 180.0 {
			y, _, ok := simulatePearl2D(a, targetHoriz, targetDY)
			if !ok || y <= targetDY {
				lo = a
				break
			}
		}
		for iter := 0; iter < 18; iter++ {
			mid := 0.5 * (lo + hi)
			y, _, ok := simulatePearl2D(mid, targetHoriz, targetDY)
			if !ok || y < targetDY {
				lo = mid
			} else {
				hi = mid
			}
		}
		return 0.5 * (lo + hi), true
	}

	lo = bestPeakAng
	for a := lo; a <= hi; a += 3.0 * math.Pi / 180.0 {
		y, _, ok := simulatePearl2D(a, targetHoriz, targetDY)
		if !ok || y <= targetDY {
			hi = a
			break
		}
	}
	for iter := 0; iter < 18; iter++ {
		mid := 0.5 * (lo + hi)
		y, _, ok := simulatePearl2D(mid, targetHoriz, targetDY)
		if ok && y > targetDY {
			lo = mid
		} else {
			hi = mid
		}
	}
	return 0.5 * (lo + hi), true
}

// CalcPearlAngles computes drag-compensated Minecraft (yaw, pitch) for an Ender Pearl throw
// (used by both interactive aimed throws and 20Hz Reflex void-fall emergency rescue).
func CalcPearlAngles(eyeX, eyeY, eyeZ, tx, ty, tz float64) (yaw, pitch float32) {
	dx, dy, dz := tx-eyeX, ty-eyeY, tz-eyeZ
	horiz := math.Hypot(dx, dz)
	yaw = float32(math.Atan2(-dx, dz) * 180.0 / math.Pi)
	if horiz < 0.2 {
		if dy >= 0 {
			return yaw, -88
		}
		return yaw, 88
	}
	ang, _ := solvePearlElevation(horiz, dy, false)
	pitch = float32(-ang * 180.0 / math.Pi)
	if pitch < -88 {
		pitch = -88
	} else if pitch > 88 {
		pitch = 88
	}
	return yaw, pitch
}

func pearlBlockYBounds(st int32) (minY, maxY float64, solid bool) {
	if st == 0 {
		return 0, 0, false
	}
	if proto.HasStateOpen(st) && proto.IsStateOpen(st) {
		return 0, 0, false
	}
	name := proto.BlockNameByState(st)
	flags := proto.BlockFlagsByState(st)
	if name == "snow" {
		layers := int((flags & proto.BlockFlagSnowMask) >> proto.BlockFlagSnowShift)
		if layers <= 1 {
			return 0, 0, false
		}
		return 0, float64(layers-1) * 0.125, true
	}
	if proto.BlockHasTag(name, proto.BlockTagSlab) {
		if flags&proto.BlockFlagSlabDouble != 0 {
			return 0, 1.0, true
		}
		if flags&proto.BlockFlagSlabTop != 0 {
			return 0.5, 1.0, true
		}
		return 0, 0.5, true
	}
	if proto.BlockHasTag(name, proto.BlockTagCarpet) {
		return 0, 0.0625, true
	}
	if !world.IsSolid(name) {
		return 0, 0, false
	}
	if p, ok := proto.BlockProps(name); ok && p.HasCollision && !p.EmptyShape {
		return float64(p.MinY), float64(p.MaxY), true
	}
	return 0, 1.0, true
}

func isPearlLandingHazard(name string) bool {
	if name == "lava" || name == "magma_block" || name == "powder_snow" {
		return true
	}
	return world.IsDamageHazard(name)
}

func isSafeStandingSpace(w *world.World, standX, standY, standZ float64) (bool, string) {
	bx := int(math.Floor(standX))
	by := int(math.Floor(standY + 0.03))
	bz := int(math.Floor(standZ))
	floorBlk := w.GetBlockName(bx, int(math.Floor(standY-0.08)), bz)
	if isPearlLandingHazard(floorBlk) {
		return false, "hazard_floor:" + floorBlk
	}
	for dy := 0; dy <= 1; dy++ {
		st := w.GetBlockState(bx, by+dy, bz)
		nm := proto.BlockNameByState(st)
		if isPearlLandingHazard(nm) {
			return false, "hazard_body:" + nm
		}
		bMin, bMax, solid := pearlBlockYBounds(st)
		if !solid {
			continue
		}
		blkLo := float64(by+dy) + bMin
		blkHi := float64(by+dy) + bMax
		// Player standing body spans [standY, standY + 1.79].
		if blkHi > standY+0.05 && blkLo < standY+1.78 {
			return false, "suffocation:" + nm
		}
	}
	return true, ""
}

// simulateEnderPearl3D marches a thrown Ender Pearl through loaded 3D chunk voxels in w
// and evaluates both the exact impact coordinate and whether the resulting teleport landing is safe.
func simulateEnderPearl3D(w *world.World, eyeX, eyeY, eyeZ float64, yawDeg, pitchDeg float32) pearlSimResult {
	res := pearlSimResult{Yaw: yawDeg, Pitch: pitchDeg}
	if w == nil {
		res.UnsafeWhy = "world_nil"
		return res
	}
	yawRad := float64(yawDeg) * math.Pi / 180.0
	pitchRad := float64(pitchDeg) * math.Pi / 180.0
	vx := -math.Sin(yawRad) * math.Cos(pitchRad) * pearlInitSpeed
	vy := -math.Sin(pitchRad) * pearlInitSpeed
	vz := math.Cos(yawRad) * math.Cos(pitchRad) * pearlInitSpeed

	x, y, z := eyeX, eyeY-0.1, eyeZ
	startBX, startBY, startBZ := int(math.Floor(eyeX)), int(math.Floor(eyeY-1.62)), int(math.Floor(eyeZ))
	const substeps = 16

	for tick := 1; tick <= pearlMaxTicks; tick++ {
		prevX, prevY, prevZ := x, y, z
		for sub := 1; sub <= substeps; sub++ {
			frac := float64(sub) / float64(substeps)
			nx := x + vx*frac
			ny := y + vy*frac
			nz := z + vz*frac
			bx, by, bz := int(math.Floor(nx)), int(math.Floor(ny)), int(math.Floor(nz))
			if ny < -60 || !w.HasChunkAt(bx, bz) {
				res.Ticks = tick
				res.UnsafeWhy = "void_or_unloaded"
				return res
			}
			// Ignore thrower's own body cells on tick 1 so standing near a slab/stair floor never self-collides.
			if tick == 1 && bx == startBX && bz == startBZ && (by == startBY || by == startBY+1) {
				prevX, prevY, prevZ = nx, ny, nz
				continue
			}
			st := w.GetBlockState(bx, by, bz)
			bMin, bMax, solid := pearlBlockYBounds(st)
			localY := ny - float64(by)
			if solid && localY >= bMin && localY <= bMax {
				res.Hit = true
				res.Ticks = tick
				res.HitBlock = proto.BlockNameByState(st)
				res.HitBlockAt = [3]int{bx, by, bz}
				res.HitX, res.HitY, res.HitZ = nx, ny, nz

				topY := float64(by) + bMax
				botY := float64(by) + bMin
				// 1. Top-face impact (descending onto upper surface).
				if prevY >= topY-0.04 && vy <= 0.08 {
					res.HitTopFace = true
					res.StandX, res.StandY, res.StandZ = nx, topY, nz
					if ok, why := isSafeStandingSpace(w, res.StandX, res.StandY, res.StandZ); !ok {
						res.UnsafeWhy = why
						return res
					}
					res.Safe = true
					return res
				}

				// 2. Bottom-face / ceiling underside impact (rising into an overhang):
				// vanilla teleports feet to botY so player's 1.8m body embeds straight into (bx,by,bz) -> suffocation + fall!
				if prevY <= botY+0.04 && vy > 0 {
					res.StandX, res.StandY, res.StandZ = prevX, botY, prevZ
					res.UnsafeWhy = "ceiling_underside_suffocation"
					return res
				}

				// 3. Side-face wall impact: safe ONLY if there is a solid ledge or safe water within <=2.6 blocks below prevPos!
				outBX, outBZ := int(math.Floor(prevX)), int(math.Floor(prevZ))
				checkStartY := int(math.Floor(prevY))
				foundLedge := false
				for fy := checkStartY; fy >= checkStartY-3; fy-- {
					fName := w.GetBlockName(outBX, fy, outBZ)
					if isPearlLandingHazard(fName) {
						res.UnsafeWhy = "hazard_below_wall:" + fName
						return res
					}
					if fName == "water" {
						drop := prevY - float64(fy+1)
						if drop <= 3.0 {
							res.StandX, res.StandY, res.StandZ = float64(outBX)+0.5, float64(fy+1), float64(outBZ)+0.5
							res.DropDist = math.Max(0, drop)
							foundLedge = true
							break
						}
					}
					fSt := w.GetBlockState(outBX, fy, outBZ)
					_, fMax, fSolid := pearlBlockYBounds(fSt)
					if fSolid {
						ledgeY := float64(fy) + fMax
						drop := prevY - ledgeY
						if drop >= -0.3 && drop <= 2.6 {
							res.StandX, res.StandY, res.StandZ = float64(outBX)+0.5, ledgeY, float64(outBZ)+0.5
							res.DropDist = math.Max(0, drop)
							foundLedge = true
						}
						break
					}
				}
				if !foundLedge {
					res.StandX, res.StandY, res.StandZ = prevX, prevY, prevZ
					res.UnsafeWhy = "sheer_wall_no_ledge"
					return res
				}
				if ok, why := isSafeStandingSpace(w, res.StandX, res.StandY, res.StandZ); !ok {
					res.UnsafeWhy = why
					return res
				}
				res.Safe = true
				return res
			}
			prevX, prevY, prevZ = nx, ny, nz
		}

		x += vx
		y += vy
		z += vz
		inWater := w.GetBlockName(int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z))) == "water"
		drag := pearlAirDrag
		if inWater {
			drag = pearlWaterDrag
		}
		vx *= drag
		vy = vy*drag - pearlGravity
		vz *= drag
	}
	res.Ticks = pearlMaxTicks
	res.UnsafeWhy = "max_ticks_expired"
	return res
}

// pearlSpreadMarginSafe checks +/-0.75 deg angular jitter (matching vanilla shootFromRotation 1.0F spread)
// so we never gamble on a razor-thin trajectory where slight spread flies into the void or suffocates.
func pearlSpreadMarginSafe(w *world.World, eyeX, eyeY, eyeZ, goalX, goalY, goalZ float64, yaw, pitch float32) bool {
	const jitter = float32(0.75)
	offsets := [4][2]float32{{jitter, 0}, {-jitter, 0}, {0, jitter}, {0, -jitter}}
	for _, off := range offsets {
		pPitch := pitch + off[1]
		if pPitch < -89 {
			pPitch = -89
		} else if pPitch > 89 {
			pPitch = 89
		}
		sim := simulateEnderPearl3D(w, eyeX, eyeY, eyeZ, yaw+off[0], pPitch)
		if !sim.Hit || !sim.Safe {
			// Void/unloaded, lava hazard, or ceiling-underside suffocation on 1-sigma jitter is unacceptable.
			if !sim.Hit || sim.UnsafeWhy == "void_or_unloaded" || sim.UnsafeWhy == "ceiling_underside_suffocation" ||
				len(sim.UnsafeWhy) >= 6 && sim.UnsafeWhy[:6] == "hazard" {
				return false
			}
		}
		if sim.Safe && dist3(sim.StandX, sim.StandY, sim.StandZ, goalX, goalY, goalZ) > 7.5 {
			return false
		}
	}
	return true
}

// solveSafeEnderPearlThrow searches low-arc, high-arc (lob over platform lips), and nearby platform tiles
// for a trajectory proven by 3D voxel ray-marching to land safely within <=4.5m of target (tx, ty, tz).
func solveSafeEnderPearlThrow(w *world.World, px, py, pz, eyeH float64, tx, ty, tz int) (best pearlSimResult, ok bool, failReason string, failDetail map[string]any) {
	eyeX, eyeY, eyeZ := px, py+eyeH, pz
	goalY := float64(ty)
	if st := w.GetBlockState(tx, ty, tz); st != 0 {
		if _, bMax, solid := pearlBlockYBounds(st); solid && !world.IsSolid(w.GetBlockName(tx, ty+1, tz)) {
			goalY = float64(ty) + bMax
		}
	}
	goalX, goalZ := float64(tx)+0.5, float64(tz)+0.5
	startDistToGoal := dist3(px, py, pz, goalX, goalY, goalZ)
	horiz0 := math.Hypot(goalX-eyeX, goalZ-eyeZ)
	dy0 := goalY - eyeY

	// Fast physical range check: vanilla v0=1.5, g=0.03, drag=0.99 peaks around +26.5m vertical / ~54m flat.
	if _, reachable := solvePearlElevation(horiz0, dy0-1.0, false); !reachable && dy0 > 25.5 {
		return pearlSimResult{}, false, "pearl_out_of_range", map[string]any{
			"requested_dy": math.Round(dy0*10) / 10,
			"horiz_dist":   math.Round(horiz0*10) / 10,
			"max_dy":       25,
		}
	}

	bestScore := math.Inf(1)
	var firstFailure pearlSimResult

	tryAngles := func(yaw, pitch float32) {
		sim := simulateEnderPearl3D(w, eyeX, eyeY, eyeZ, yaw, pitch)
		if !sim.Hit || !sim.Safe {
			if firstFailure.UnsafeWhy == "" && (sim.Hit || sim.UnsafeWhy != "") {
				firstFailure = sim
			}
			return
		}
		errDist := dist3(sim.StandX, sim.StandY, sim.StandZ, goalX, goalY, goalZ)
		movedDist := dist3(sim.StandX, sim.StandY, sim.StandZ, px, py, pz)
		if errDist > 4.5 || movedDist < 2.0 {
			if firstFailure.UnsafeWhy == "" {
				cp := sim
				cp.UnsafeWhy = fmt.Sprintf("landing_off_target(%.1fm)", errDist)
				firstFailure = cp
			}
			return
		}
		if startDistToGoal > 4.0 && errDist >= startDistToGoal-1.5 {
			return
		}
		if !pearlSpreadMarginSafe(w, eyeX, eyeY, eyeZ, goalX, goalY, goalZ, yaw, pitch) {
			if firstFailure.UnsafeWhy == "" {
				cp := sim
				cp.UnsafeWhy = "spread_void_or_ceiling_risk"
				firstFailure = cp
			}
			return
		}
		score := errDist*2.0 + sim.DropDist*0.8 + float64(sim.Ticks)*0.02
		if !sim.HitTopFace {
			score += 0.65
		}
		if score < bestScore {
			bestScore = score
			best = sim
			ok = true
		}
	}

	// Candidate aim points: target tile + 8 surrounding 1-block neighbors on the same platform,
	// evaluated with BOTH highArc (lob over balcony rim onto top surface) and lowArc (direct flat shot).
	tileOffsets := [9][2]int{{0, 0}, {-1, 0}, {1, 0}, {0, -1}, {0, 1}, {-1, -1}, {-1, 1}, {1, -1}, {1, 1}}
	yBiases := []float64{0.05, 0.45, 1.05}
	for idx, off := range tileOffsets {
		ax := float64(tx+off[0]) + 0.5
		az := float64(tz+off[1]) + 0.5
		dx := ax - eyeX
		dz := az - eyeZ
		horiz := math.Hypot(dx, dz)
		yaw := float32(math.Atan2(-dx, dz) * 180.0 / math.Pi)
		for _, yb := range yBiases {
			if idx > 0 && yb > 0.5 {
				continue
			}
			ay := goalY + yb
			dy := ay - eyeY
			for _, highArc := range []bool{false, true} {
				if ang, solved := solvePearlElevation(horiz, dy, highArc); solved {
					pitch := float32(-ang * 180.0 / math.Pi)
					if pitch >= -88.5 && pitch <= 88.5 {
						tryAngles(yaw, pitch)
					}
				}
			}
		}
		// Extra high-lob elevation sweep for elevated platforms where direct rays hit the floor slab underside.
		if idx == 0 && dy0 > 2.0 {
			for deg := 52.0; deg <= 84.0; deg += 4.0 {
				tryAngles(yaw, float32(-deg))
			}
		}
	}

	if ok {
		return best, true, "", nil
	}

	if _, reachable := solvePearlElevation(horiz0, dy0, false); !reachable {
		return pearlSimResult{}, false, "pearl_out_of_range", map[string]any{
			"requested_dy": math.Round(dy0*10) / 10,
			"horiz_dist":   math.Round(horiz0*10) / 10,
		}
	}

	detail := map[string]any{
		"predicted_outcome": firstFailure.UnsafeWhy,
	}
	if firstFailure.Hit {
		detail["blocker"] = firstFailure.HitBlock
		detail["predicted_hit"] = firstFailure.HitBlockAt
	}
	return pearlSimResult{}, false, "pearl_blocked", detail
}

// throwEnderPearlAimed validates and solves a safe 3D landing trajectory BEFORE consuming a pearl,
// halts player movement so thrower momentum never skews shootFromRotation, fires C2SPlayUseItem,
// and waits for actual server teleport impact confirmation instead of blindly returning ok=true after 450ms.
func (tb *Toolbox) throwEnderPearlAimed(ctx context.Context, args map[string]any) map[string]any {
	if tb.World == nil {
		return map[string]any{"ok": false, "reason": "world_not_ready"}
	}
	tx := int(math.Round(numArg(args, "x", 0)))
	ty := int(math.Round(numArg(args, "y", 0)))
	tz := int(math.Round(numArg(args, "z", 0)))

	// Wait briefly if the 1-second vanilla pearl cooldown is just finishing; reject if still on cooldown.
	if tb.World.IsItemOnCooldown("ender_pearl") {
		waitEnd := time.Now().Add(850 * time.Millisecond)
		for time.Now().Before(waitEnd) && ctx.Err() == nil && tb.World.IsItemOnCooldown("ender_pearl") {
			time.Sleep(40 * time.Millisecond)
		}
		if tb.World.IsItemOnCooldown("ender_pearl") {
			return map[string]any{
				"ok":     false,
				"reason": "cooldown",
				"item":   "ender_pearl",
				"hint":   "末影珍珠仍在 1 秒冷却中，请稍后再投或直接寻路推进。",
			}
		}
	}

	// Zero out horizontal walking momentum BEFORE throwing: vanilla shootFromRotation adds thrower velocity!
	if tb.Ctrl != nil {
		tb.Ctrl.Stop()
		settleDeadline := time.Now().Add(160 * time.Millisecond)
		for time.Now().Before(settleDeadline) && ctx.Err() == nil {
			tb.World.Mu.RLock()
			spd := math.Hypot(tb.World.VX, tb.World.VZ)
			og := tb.World.OnGround
			tb.World.Mu.RUnlock()
			if spd < 0.03 && og {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	sneaking := tb.World.Sneaking
	preTP := tb.World.LastTeleportAt
	preDeath := tb.World.DeathSeq
	tb.World.Mu.RUnlock()
	eyeH := 1.62
	if sneaking {
		eyeH = 1.27
	}

	plan, ok, failReason, failDetail := solveSafeEnderPearlThrow(tb.World, px, py, pz, eyeH, tx, ty, tz)
	if !ok {
		out := map[string]any{
			"ok":        false,
			"action":    "throw_ender_pearl",
			"reason":    failReason,
			"targetPos": [3]int{tx, ty, tz},
		}
		for k, v := range failDetail {
			out[k] = v
		}
		if failReason == "pearl_out_of_range" {
			out["hint"] = "目标距离或高度超出原版末影珍珠物理射程（初速 1.5/tick，单次垂直最高约 +25 格），已取消投掷免浪费珍珠；请先爬梯/搭斜梯上到中层平台再分段投掷。"
		} else {
			out["hint"] = fmt.Sprintf("三维弹道预测珍珠无法安全落上 [%d,%d,%d]（%v，直接投掷会撞天花板窒息、撞悬空外壁摔落或飞入虚空），已自动拦截保护珍珠与血量；请换到无头顶遮挡的开阔点或改用 build(shape=\"stairs\") 搭斜梯。",
				tx, ty, tz, failDetail["predicted_outcome"])
		}
		return out
	}

	if tb.Client == nil {
		return map[string]any{
			"ok":               true,
			"action":           "throw_ender_pearl",
			"targetPos":        [3]int{tx, ty, tz},
			"predictedLanding": [3]int{int(math.Floor(plan.StandX)), int(math.Round(plan.StandY)), int(math.Floor(plan.StandZ))},
			"predictedTicks":   plan.Ticks,
		}
	}

	if tb.Ctrl != nil {
		tb.Ctrl.LookAnglesFast(plan.Yaw, plan.Pitch)
	}
	time.Sleep(45 * time.Millisecond)
	tb.World.Mu.RLock()
	fyaw, fpitch := tb.World.Yaw, tb.World.Pitch
	seq := int32(0)
	tb.World.Mu.RUnlock()
	if tb.Ctrl != nil {
		seq = tb.Ctrl.NextSeq()
	}
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(seq), pk.Float(fyaw), pk.Float(fpitch)))

	// Wait for actual server impact teleport (predicted flight ticks * 50ms + 900ms network/server margin, capped at 3.8s).
	waitMs := plan.Ticks*50 + 900
	if waitMs < 950 {
		waitMs = 950
	}
	if waitMs > 3800 {
		waitMs = 3800
	}
	deadline := time.Now().Add(time.Duration(waitMs) * time.Millisecond)
	teleported := false
	for time.Now().Before(deadline) && ctx.Err() == nil {
		time.Sleep(30 * time.Millisecond)
		tb.World.Mu.RLock()
		tpNow := tb.World.LastTeleportAt
		died := tb.World.DeathSeq > preDeath
		cx, cy, cz := tb.World.X, tb.World.Y, tb.World.Z
		tb.World.Mu.RUnlock()
		if died {
			return map[string]any{"ok": false, "action": "throw_ender_pearl", "reason": "died_in_flight", "targetPos": [3]int{tx, ty, tz}}
		}
		if tpNow.After(preTP) || dist3(cx, cy, cz, px, py, pz) >= 2.2 {
			teleported = true
			break
		}
	}

	lx, ly, lz := tb.World.Pos()
	landedPos := [3]int{int(math.Floor(lx)), int(math.Floor(ly)), int(math.Floor(lz))}
	moved := math.Round(dist3(lx, ly, lz, px, py, pz)*10) / 10
	targetErr := math.Round(dist3(lx, ly, lz, float64(tx)+0.5, float64(ty), float64(tz)+0.5)*10) / 10
	if !teleported || moved < 1.5 {
		return map[string]any{
			"ok":        false,
			"action":    "throw_ender_pearl",
			"reason":    "pearl_not_landed",
			"targetPos": [3]int{tx, ty, tz},
			"landedPos": landedPos,
			"moved":     moved,
			"hint":      "末影珍珠未触发有效位移（可能被途中移动生物拦截或服务端冷却未就绪），请改走实测路径或调整站位。",
		}
	}
	return map[string]any{
		"ok":               true,
		"action":           "throw_ender_pearl",
		"targetPos":        [3]int{tx, ty, tz},
		"predictedLanding": [3]int{int(math.Floor(plan.StandX)), int(math.Round(plan.StandY)), int(math.Floor(plan.StandZ))},
		"landedPos":        landedPos,
		"moved":            moved,
		"targetErr":        targetErr,
	}
}
