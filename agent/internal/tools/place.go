package tools

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

type placeSupport struct {
	refX, refY, refZ int
	face             int32
	cx, cy, cz       float32
}

func faceName(face int32) string {
	switch face {
	case 0:
		return "bottom"
	case 1:
		return "top"
	case 2:
		return "north"
	case 3:
		return "south"
	case 4:
		return "west"
	case 5:
		return "east"
	default:
		return "unknown"
	}
}

func parseFacing(s string) (yaw float32, pitch float32, hasPitch bool, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "south":
		return 0, 0, false, true
	case "west":
		return 90, 0, false, true
	case "north":
		return 180, 0, false, true
	case "east":
		return -90, 0, false, true
	case "up":
		return 0, 85, true, true
	case "down":
		return 0, -85, true, true
	default:
		return 0, 0, false, false
	}
}

// facingPitchForBlock returns the exact head pitch needed so vertical directional blocks
// (piston/dispenser/dropper/crafter vs observer) land with the requested facing ("up" or "down").
func facingPitchForBlock(heldName, facingArg string) (float32, bool) {
	isObserver := strings.Contains(strings.ToLower(heldName), "observer")
	switch strings.ToLower(strings.TrimSpace(facingArg)) {
	case "up":
		if isObserver {
			return -85, true
		}
		return 85, true
	case "down":
		if isObserver {
			return 85, true
		}
		return -85, true
	default:
		return 0, false
	}
}

// hopperTargetFace maps a desired hopper spout direction ("down", "north", "south", "west", "east")
// to the support face index in findPlaceSupport so clicking that face locks the hopper spout directly into the neighbor.
func hopperTargetFace(facingArg string) int32 {
	switch strings.ToLower(strings.TrimSpace(facingArg)) {
	case "down":
		return 1 // top face of block below (tx, ty-1, tz)
	case "south":
		return 2 // north face of +Z neighbor (tx, ty, tz+1)
	case "north":
		return 3 // south face of -Z neighbor (tx, ty, tz-1)
	case "east":
		return 4 // west face of +X neighbor (tx+1, ty, tz)
	case "west":
		return 5 // east face of -X neighbor (tx-1, ty, tz)
	default:
		return -1
	}
}

func yawToCardinal(yawDeg float32) (name string, dx, dz int) {
	a := math.Mod(float64(yawDeg)+3600.0, 360.0)
	switch {
	case a >= 315 || a < 45:
		return "south", 0, 1
	case a >= 45 && a < 135:
		return "west", -1, 0
	case a >= 135 && a < 225:
		return "north", 0, -1
	default:
		return "east", 1, 0
	}
}

func isNonBlockingEntityType(t string) bool {
	if proto.EntityHasTag(t, proto.EntityTagImpactProjectile) {
		return true
	}
	switch t {
	case "item", "experience_orb", "area_effect_cloud",
		"text_display", "block_display", "item_display", "item_frame", "glow_item_frame", "painting", "leash_knot":
		return true
	default:
		return false
	}
}

func (tb *Toolbox) findBlockingEntity(tx, ty, tz int) (*world.Entity, bool) {
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	for _, e := range tb.World.Entities {
		if e.ID == tb.World.EntityID || isNonBlockingEntityType(e.TypeName) {
			continue
		}
		hw, eh := 0.35, 1.8
		if ep, ok := proto.EntityProps(e.TypeName); ok && ep.Width > 0 && ep.Height > 0 {
			hw = float64(ep.Width) * 0.5
			eh = float64(ep.Height)
		}
		if float64(tx) < e.X+hw && float64(tx+1) > e.X-hw &&
			float64(ty) < e.Y+eh && float64(ty+1) > e.Y &&
			float64(tz) < e.Z+hw && float64(tz+1) > e.Z-hw {
			cp := *e
			return &cp, true
		}
	}
	return nil, false
}

// findPlaceSupport finds an adjacent solid block to place against, preferring the closest visible face to player eyes.
// half may be "", "bottom", or "top" to control click Y on side faces and ceiling/floor preference.
func (tb *Toolbox) findPlaceSupport(tx, ty, tz int, eyeX, eyeY, eyeZ float64, onlyBelow bool, half string) (placeSupport, bool) {
	return tb.findPlaceSupportWithPreference(tx, ty, tz, eyeX, eyeY, eyeZ, onlyBelow, half, -1)
}

func (tb *Toolbox) findPlaceSupportWithPreference(tx, ty, tz int, eyeX, eyeY, eyeZ float64, onlyBelow bool, half string, preferFace int32) (placeSupport, bool) {
	sideY := float32(0.5)
	if half == "top" {
		sideY = 0.75
	} else if half == "bottom" {
		sideY = 0.25
	}
	candidates := []placeSupport{
		{tx, ty - 1, tz, 1, 0.5, 1.0, 0.5}, // Top of block below
	}
	if !onlyBelow {
		candidates = append(candidates,
			placeSupport{tx, ty, tz + 1, 2, 0.5, sideY, 0.0}, // North face of +Z neighbor
			placeSupport{tx, ty, tz - 1, 3, 0.5, sideY, 1.0}, // South face of -Z neighbor
			placeSupport{tx + 1, ty, tz, 4, 0.0, sideY, 0.5}, // West face of +X neighbor
			placeSupport{tx - 1, ty, tz, 5, 1.0, sideY, 0.5}, // East face of -X neighbor
			placeSupport{tx, ty + 1, tz, 0, 0.5, 0.0, 0.5},   // Bottom of block above
		)
	}
	bestIdx := -1
	bestScore := math.MaxFloat64
	for i, c := range candidates {
		blk := tb.World.GetBlockName(c.refX, c.refY, c.refZ)
		if !world.IsSolid(blk) {
			continue
		}
		// Compute hit-point distance from eyes; strongly prefer front-facing faces over occluded back-faces.
		hx := float64(c.refX) + float64(c.cx)
		hy := float64(c.refY) + float64(c.cy)
		hz := float64(c.refZ) + float64(c.cz)
		score := dist3(hx, hy, hz, eyeX, eyeY, eyeZ)
		var nx, ny, nz float64
		switch c.face {
		case 0:
			ny = -1
		case 1:
			ny = 1
		case 2:
			nz = -1
		case 3:
			nz = 1
		case 4:
			nx = -1
		case 5:
			nx = 1
		}
		if (eyeX-hx)*nx+(eyeY-hy)*ny+(eyeZ-hz)*nz < -0.05 {
			score += 2.5
		}
		if preferFace >= 0 && c.face == preferFace {
			// Strongly lock onto the requested target block face (e.g., hopper spout into furnace/chest).
			score -= 100.0
		}
		switch half {
		case "top":
			if c.face == 0 {
				score -= 0.6
			} else if c.face >= 2 && c.face <= 5 {
				score -= 0.4
			}
		case "bottom":
			if c.face == 1 {
				score -= 0.6
			} else if c.face >= 2 && c.face <= 5 {
				score -= 0.2
			}
		default:
			if c.face == 1 {
				score -= 0.4
			}
		}
		if score < bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx >= 0 {
		return candidates[bestIdx], true
	}
	return placeSupport{}, false
}

func (tb *Toolbox) hasPillarHeadroom(px float64, ty int, pz float64) bool {
	if tb == nil || tb.World == nil {
		return false
	}
	minX := int(math.Floor(px - 0.299))
	maxX := int(math.Floor(px + 0.299))
	minZ := int(math.Floor(pz - 0.299))
	maxZ := int(math.Floor(pz + 0.299))
	for by := ty + 1; by <= ty+2; by++ {
		for bz := minZ; bz <= maxZ; bz++ {
			for bx := minX; bx <= maxX; bx++ {
				blk := tb.World.GetBlockName(bx, by, bz)
				if !world.IsPassable(blk) || world.IsDamageHazard(blk) {
					return false
				}
			}
		}
	}
	return true
}

func (tb *Toolbox) tryStepClearOfTarget(ctx context.Context, tx, ty, tz int, px, py, pz float64) (float64, float64, float64, bool) {
	if tb == nil || tb.Ctrl == nil || tb.World == nil {
		return px, py, pz, false
	}
	curBX, curBY, curBZ := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	var goal motion.Vec3
	if (curBX != tx || curBZ != tz) &&
		world.IsSolid(tb.World.GetBlockName(curBX, curBY-1, curBZ)) &&
		world.IsPassable(tb.World.GetBlockName(curBX, curBY, curBZ)) &&
		world.IsPassable(tb.World.GetBlockName(curBX, curBY+1, curBZ)) {
		// Player's 0.6m AABB is straddling across the seam from (curBX, curBZ) into adjacent (tx, tz):
		// retreat slightly past the center of (curBX, curBZ) away from (tx, tz) on already-verified solid footing.
		ox, oz := 0.0, 0.0
		if tx > curBX {
			ox = -0.14
		} else if tx < curBX {
			ox = +0.14
		}
		if tz > curBZ {
			oz = -0.14
		} else if tz < curBZ {
			oz = +0.14
		}
		goal = motion.Vec3{X: float64(curBX) + 0.5 + ox, Y: py, Z: float64(curBZ) + 0.5 + oz}
	} else {
		dx := px - (float64(tx) + 0.5)
		dz := pz - (float64(tz) + 0.5)
		norm := math.Hypot(dx, dz)
		if norm < 0.01 {
			dx, dz, norm = 1, 0, 1
		}
		ux, uz := dx/norm, dz/norm
		goal = motion.Vec3{X: px + ux*0.55, Y: py, Z: pz + uz*0.55}
		gx, gy, gz := int(math.Floor(goal.X)), int(math.Floor(py)), int(math.Floor(goal.Z))
		if !world.IsSolid(tb.World.GetBlockName(gx, gy-1, gz)) ||
			!world.IsPassable(tb.World.GetBlockName(gx, gy, gz)) ||
			!world.IsPassable(tb.World.GetBlockName(gx, gy+1, gz)) {
			return px, py, pz, false
		}
	}
	// Pre-align yaw toward retreat goal so step() accelerates immediately instead of spending 350ms turning 180° in place!
	tb.Ctrl.LookAtFast(goal.X, py+1.62, goal.Z)
	tb.Ctrl.SetSneak(true)
	tb.Ctrl.SetTarget(&goal)
	deadline := time.Now().Add(500 * time.Millisecond)
	cleared := false
	for time.Now().Before(deadline) && ctx.Err() == nil {
		nx, ny, nz := tb.World.Pos()
		overlap := float64(tx) < nx+0.3 && float64(tx+1) > nx-0.3 &&
			float64(ty) < ny+1.8 && float64(ty+1) > ny &&
			float64(tz) < nz+0.3 && float64(tz+1) > nz-0.3
		if !overlap {
			cleared = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	tb.Ctrl.Stop()
	tb.Ctrl.SetSneak(false)
	nx, ny, nz := tb.World.Pos()
	return nx, ny, nz, cleared
}

func (tb *Toolbox) diagnoseNotPlaced(tx, ty, tz int, usedFacing string, fdx, fdz int, sup placeSupport, supName string) map[string]any {
	frontX, frontY, frontZ := tx+fdx, ty, tz+fdz
	frontBlk := tb.World.GetBlockName(frontX, frontY, frontZ)
	frontBelowBlk := tb.World.GetBlockName(frontX, frontY-1, frontZ)
	aboveBlk := tb.World.GetBlockName(tx, ty+1, tz)

	out := map[string]any{
		"ok":          false,
		"reason":      "not_placed",
		"pos":         [3]int{tx, ty, tz},
		"used_facing": usedFacing,
		"support": map[string]any{
			"block": supName,
			"pos":   [3]int{sup.refX, sup.refY, sup.refZ},
			"face":  faceName(sup.face),
		},
		"facing_neighbor": map[string]any{
			"pos":   [3]int{frontX, frontY, frontZ},
			"block": frontBlk,
			"below": frontBelowBlk,
		},
		"above": map[string]any{
			"pos":   [3]int{tx, ty + 1, tz},
			"block": aboveBlk,
		},
	}

	if ent, blocked := tb.findBlockingEntity(frontX, frontY, frontZ); blocked {
		out["facing_entity"] = map[string]any{
			"type": ent.TypeName,
			"pos":  [3]int{int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z))},
		}
		out["hint"] = fmt.Sprintf(
			"服务端拒绝放置：当前朝向 %s，前方相邻格 [%d,%d,%d] 有实体 %s 占位；可传 facing 换个空闲朝向或等实体离开。",
			usedFacing, frontX, frontY, frontZ, ent.TypeName,
		)
		return out
	}

	switch {
	case !world.IsPassable(frontBlk):
		out["hint"] = fmt.Sprintf(
			"服务端拒绝放置：当前朝向 %s，前方相邻格 [%d,%d,%d] 已有 %s（多格/定向方块沿此朝向会被挡住）；可传 facing 换个空闲朝向或换位置。",
			usedFacing, frontX, frontY, frontZ, frontBlk,
		)
	case !world.IsPassable(aboveBlk):
		out["hint"] = fmt.Sprintf(
			"服务端拒绝放置：上方相邻格 [%d,%d,%d] 已有 %s（高 2 格方块会被挡住），或该物品不能放在当前支撑面 %s(%s) 上。",
			tx, ty+1, tz, aboveBlk, supName, faceName(sup.face),
		)
	default:
		out["hint"] = fmt.Sprintf(
			"服务端拒绝放置（朝向 %s，支撑面 %s/%s，前方邻格 %s/下垫 %s）；可能物品不可放置在该表面、缺少足够支撑或视线被遮挡。",
			usedFacing, supName, faceName(sup.face), frontBlk, frontBelowBlk,
		)
	}
	return out
}

// findPlaceSupportWithVirtual extends findPlaceSupport by treating virtualSolid positions
// (blocks already fired earlier in the same pipelined burst) as valid adjacent support faces!
func (tb *Toolbox) findPlaceSupportWithVirtual(tx, ty, tz int, eyeX, eyeY, eyeZ float64, onlyBelow bool, half string, virtualSolid map[[3]int]bool) (placeSupport, bool) {
	if len(virtualSolid) == 0 {
		return tb.findPlaceSupport(tx, ty, tz, eyeX, eyeY, eyeZ, onlyBelow, half)
	}
	sideY := float32(0.5)
	if half == "top" {
		sideY = 0.75
	} else if half == "bottom" {
		sideY = 0.25
	}
	candidates := []placeSupport{
		{tx, ty - 1, tz, 1, 0.5, 1.0, 0.5},
	}
	if !onlyBelow {
		candidates = append(candidates,
			placeSupport{tx, ty, tz + 1, 2, 0.5, sideY, 0.0},
			placeSupport{tx, ty, tz - 1, 3, 0.5, sideY, 1.0},
			placeSupport{tx + 1, ty, tz, 4, 0.0, sideY, 0.5},
			placeSupport{tx - 1, ty, tz, 5, 1.0, sideY, 0.5},
			placeSupport{tx, ty + 1, tz, 0, 0.5, 0.0, 0.5},
		)
	}
	bestIdx := -1
	bestScore := math.MaxFloat64
	for i, c := range candidates {
		isSolid := virtualSolid[[3]int{c.refX, c.refY, c.refZ}] || world.IsSolid(tb.World.GetBlockName(c.refX, c.refY, c.refZ))
		if !isSolid {
			continue
		}
		hx := float64(c.refX) + float64(c.cx)
		hy := float64(c.refY) + float64(c.cy)
		hz := float64(c.refZ) + float64(c.cz)
		score := dist3(hx, hy, hz, eyeX, eyeY, eyeZ)
		if c.face == 1 {
			score -= 0.4
		}
		if score < bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx >= 0 {
		return candidates[bestIdx], true
	}
	return placeSupport{}, false
}

// sortSameColumnAscendingY sorts blocks sharing the same (X, Z) column from lowest Y to highest Y
// while preserving the relative order of distinct columns so vertical pillars build bottom-up.
func sortSameColumnAscendingY(positions [][3]int) {
	cols := make(map[[2]int][]int)
	for i, p := range positions {
		k := [2]int{p[0], p[2]}
		cols[k] = append(cols[k], i)
	}
	for _, idxs := range cols {
		if len(idxs) < 2 {
			continue
		}
		ys := make([]int, len(idxs))
		for k, idx := range idxs {
			ys[k] = positions[idx][1]
		}
		sort.Ints(ys)
		for k, idx := range idxs {
			positions[idx][1] = ys[k]
		}
	}
}

// PlaceBurst pipelines up to 4 in-reach block placements in a single burst (12ms packet spacing,
// zero per-block server round-trip stall, virtual chained support for multi-block bridges),
// followed by a single unified confirmation wait + 1 diff-retry for any missed block!
func (tb *Toolbox) PlaceBurst(ctx context.Context, itemKw string, positions [][3]int) (placed [][3]int, missed [][3]int) {
	return tb.placeBurstOpts(ctx, itemKw, positions, "place:burst", false)
}

func (tb *Toolbox) placeBurstOpts(ctx context.Context, itemKw string, positions [][3]int, opCtx string, allowOverhead bool) (placed [][3]int, missed [][3]int) {
	if len(positions) == 0 || tb.isAdventure() {
		return nil, positions
	}
	if opCtx == "" {
		opCtx = "place:burst"
	}
	burstStart := time.Now()
	tb.closeActiveWindow()
	slot := tb.ensureInHotbarByKeyword(itemKw)
	if slot < 0 {
		return nil, positions
	}
	tb.selectHotbar(slot)

	px, py, pz := tb.World.Pos()
	virtualSolid := make(map[[3]int]bool, len(positions))
	type firedEntry struct {
		pos     [3]int
		prevBlk string
	}
	var fired []firedEntry

	for _, p := range positions {
		if ctx.Err() != nil {
			missed = append(missed, p)
			continue
		}
		tx, ty, tz := p[0], p[1], p[2]
		if dist3(float64(tx)+0.5, float64(ty)+0.5, float64(tz)+0.5, px, py+1.62, pz) > 4.5 {
			missed = append(missed, p)
			continue
		}
		prevBlk := tb.World.GetBlockName(tx, ty, tz)
		if !world.IsReplaceable(prevBlk) {
			if world.IsSolid(prevBlk) {
				placed = append(placed, p)
				virtualSolid[p] = true
			} else {
				missed = append(missed, p)
			}
			continue
		}
		// Never burst-fire blocks overlapping the player's body OR overhead in the player's own (X, Z)
		// column (unless explicitly allowed by canopy): otherwise vertical pillar lists skip feet/head
		// and seal y+2..y+3 onto adjacent shaft walls right above the player's head!
		inOwnCol := float64(tx) < px+0.3 && float64(tx+1) > px-0.3 &&
			float64(tz) < pz+0.3 && float64(tz+1) > pz-0.3
		if inOwnCol && ((float64(ty) < py+1.8 && float64(ty+1) > py) || (!allowOverhead && float64(ty) >= py)) {
			missed = append(missed, p)
			continue
		}
		sup, ok := tb.findPlaceSupportWithVirtual(tx, ty, tz, px, py+1.62, pz, false, "", virtualSolid)
		if !ok {
			missed = append(missed, p)
			continue
		}

		// Fast head aim only toward support point; MC server processes TCP packets strictly FIFO.
		hx := float64(sup.refX) + float64(sup.cx)
		hy := float64(sup.refY) + float64(sup.cy)
		hz := float64(sup.refZ) + float64(sup.cz)
		tb.Ctrl.LookAtFast(hx, hy, hz)

		if tb.Client != nil {
			_ = tb.Client.WritePacket(pk.Marshal(
				proto.C2SPlayUseItemOn,
				pk.VarInt(0),
				pk.Long(world.EncodeBlockPos(sup.refX, sup.refY, sup.refZ)),
				pk.VarInt(sup.face),
				pk.Float(sup.cx), pk.Float(sup.cy), pk.Float(sup.cz),
				pk.Boolean(false), pk.Boolean(false),
				pk.VarInt(tb.Ctrl.NextSeq()),
			))
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPunch))
		}
		tb.World.RecordSwing()
		virtualSolid[p] = true
		fired = append(fired, firedEntry{pos: p, prevBlk: prevBlk})
		time.Sleep(12 * time.Millisecond)
	}

	if len(fired) == 0 {
		return placed, missed
	}

	// Single unified confirmation wait (up to 120ms, exits immediately once all fired blocks land!).
	deadline := time.Now().Add(120 * time.Millisecond)
	for time.Now().Before(deadline) {
		allLanded := true
		for _, fe := range fired {
			if tb.World.GetBlockName(fe.pos[0], fe.pos[1], fe.pos[2]) == fe.prevBlk {
				allLanded = false
				break
			}
		}
		if allLanded {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	var newlyPlaced [][3]int
	perDur := time.Since(burstStart) / time.Duration(max(1, len(fired)))
	for _, fe := range fired {
		if cur := tb.World.GetBlockName(fe.pos[0], fe.pos[1], fe.pos[2]); cur != fe.prevBlk {
			placed = append(placed, fe.pos)
			newlyPlaced = append(newlyPlaced, fe.pos)
			tb.emitBlockOp("place", cur, fe.pos, true, "", opCtx, perDur)
		} else {
			missed = append(missed, fe.pos)
		}
	}
	if len(newlyPlaced) > 0 && tb.World != nil {
		dim := tb.World.DimName()
		if dim == "" {
			dim = "overworld"
		}
		tb.markPlaced(dim, newlyPlaced)
	}
	return placed, missed
}

func (tb *Toolbox) Place(ctx context.Context, args map[string]any) map[string]any {
	placeStart := time.Now()
	opCtx := strArg(args, "_op_ctx")
	if opCtx == "" {
		opCtx = "place"
	}
	allowOverhead, _ := args["_allow_overhead"].(bool)
	tb.closeActiveWindow()
	if tb.isAdventure() {
		return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前处于冒险模式，无法放置方块。"}
	}
	itemKw := strings.ToLower(strArg(args, "item"))
	if itemKw == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "请指定要放置的物品名称。"}
	}

	if positions := parseBatchPositions(args); len(positions) > 0 {
		sortSameColumnAscendingY(positions)
		startChat := tb.chatSeq()
		interruptedByChat := false
		var placed []map[string]any
		var failed []map[string]any
		hasFacingOrHalf := strArg(args, "facing") != "" || strArg(args, "half") != ""
		burstCtx := opCtx
		if burstCtx == "place" {
			burstCtx = "place:burst"
		}

		// Fast pipelined burst path for plain solid blocks in chunks of 4 when no facing/half override is needed!
		if !hasFacingOrHalf && !strings.Contains(itemKw, "seed") && itemKw != "torch" {
			var remaining [][3]int
			for i := 0; i < len(positions); i += 4 {
				if ctx.Err() != nil || tb.chatSeq() != startChat {
					if tb.chatSeq() != startChat {
						interruptedByChat = true
					}
					break
				}
				end := i + 4
				if end > len(positions) {
					end = len(positions)
				}
				okPos, missPos := tb.placeBurstOpts(ctx, itemKw, positions[i:end], burstCtx, allowOverhead)
				for _, p := range okPos {
					placed = append(placed, map[string]any{"pos": p, "placed": tb.World.GetBlockName(p[0], p[1], p[2])})
				}
				remaining = append(remaining, missPos...)
			}
			positions = remaining
		}

		failedColMinY := make(map[[2]int]int)
		for _, pos := range positions {
			if ctx.Err() != nil {
				break
			}
			if tb.chatSeq() != startChat {
				interruptedByChat = true
				break
			}
			colKey := [2]int{pos[0], pos[2]}
			if failY, bad := failedColMinY[colKey]; bad && pos[1] >= failY {
				failed = append(failed, map[string]any{"pos": pos, "reason": "pillar_base_failed"})
				continue
			}
			sub := map[string]any{
				"item":            itemKw,
				"x":               float64(pos[0]),
				"y":               float64(pos[1]),
				"z":               float64(pos[2]),
				"_fast":           true,
				"_op_ctx":         opCtx,
				"_allow_overhead": allowOverhead,
			}
			if f := strArg(args, "facing"); f != "" {
				sub["facing"] = f
			}
			if h := strArg(args, "half"); h != "" {
				sub["half"] = h
			}
			r := tb.Place(ctx, sub)
			if r["ok"] == true {
				placed = append(placed, map[string]any{"pos": pos, "placed": r["placed"]})
			} else {
				failed = append(failed, map[string]any{"pos": pos, "reason": r["reason"]})
				if _, exists := failedColMinY[colKey]; !exists || pos[1] < failedColMinY[colKey] {
					failedColMinY[colKey] = pos[1]
				}
				if r["reason"] == "interrupted_by_chat" {
					interruptedByChat = true
					break
				}
				if r["reason"] == "interrupted_by_damage" || r["reason"] == "no_item" || r["reason"] == "adventure_mode" {
					break
				}
			}
		}
		spx, spy, spz := tb.World.Pos()
		selfPos := [3]int{int(math.Floor(spx)), int(math.Floor(spy)), int(math.Floor(spz))}
		out := map[string]any{
			"ok":     len(placed) > 0,
			"placed": placed,
			"self": map[string]any{
				"pos":    selfPos,
				"around": tb.localAround(selfPos),
			},
		}
		if len(failed) > 0 {
			out["failed"] = failed
		}
		if interruptedByChat {
			out["interrupted"] = "chat"
			out["hint"] = "收到玩家/频道新消息，已提前暂停剩余批量放置，请先查看并回应消息。"
		}
		return out
	}
	facingArg := strings.ToLower(strings.TrimSpace(strArg(args, "facing")))
	var explicitYaw, explicitPitch float32
	hasExplicitFacing := false
	hasExplicitPitch := false
	if facingArg != "" {
		y, p, hp, ok := parseFacing(facingArg)
		if !ok {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": "facing 仅支持 north / south / east / west / up / down。"}
		}
		explicitYaw = y
		explicitPitch = p
		hasExplicitFacing = true
		hasExplicitPitch = hp
	}
	halfArg := strings.ToLower(strings.TrimSpace(strArg(args, "half")))
	if halfArg != "" && halfArg != "bottom" && halfArg != "top" {
		return map[string]any{"ok": false, "reason": "invalid_params", "hint": "half 仅支持 bottom / top。"}
	}

	slot := tb.ensureInHotbarByKeyword(itemKw)
	if slot < 0 {
		return map[string]any{"ok": false, "reason": "no_item", "item": itemKw, "hint": fmt.Sprintf("背包里没有 %s，先 observe 看背包。", itemKw)}
	}
	tb.selectHotbar(slot)
	heldName := tb.World.HeldItem().Name

	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	yawDeg := tb.World.Yaw
	tb.World.Mu.RUnlock()

	isSeed := strings.Contains(heldName, "seed") || heldName == "carrot" || heldName == "potato" || heldName == "pitcher_pod" || heldName == "nether_wart"
	soilBlock := "farmland"
	if heldName == "nether_wart" {
		soilBlock = "soul_sand"
	}
	var tx, ty, tz int
	if isSeed {
		foundSoil := false
		if hasXYZ(args) {
			rx, ry, rz := int(math.Round(numArg(args, "x", 0))), int(math.Round(numArg(args, "y", 0))), int(math.Round(numArg(args, "z", 0)))
			if world.IsAir(tb.World.GetBlockName(rx, ry, rz)) && tb.World.GetBlockName(rx, ry-1, rz) == soilBlock {
				tx, ty, tz = rx, ry, rz
				foundSoil = true
			}
		}
		if !foundSoil {
			for _, s := range tb.findBlocksByKeyword(soilBlock, 6, 24) {
				if world.IsAir(tb.World.GetBlockName(s[0], s[1]+1, s[2])) {
					tx, ty, tz = s[0], s[1]+1, s[2]
					foundSoil = true
					break
				}
			}
		}
		if !foundSoil {
			return map[string]any{"ok": false, "reason": "no_empty_farmland", "hint": "附近 6 格内没有空耕地了。"}
		}
	} else if hasXYZ(args) {
		tx = int(math.Round(numArg(args, "x", px)))
		ty = int(math.Round(numArg(args, "y", py)))
		tz = int(math.Round(numArg(args, "z", pz)))
	} else if heldName == "torch" || strings.HasSuffix(heldName, "_torch") {
		tx, ty, tz = int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	} else {
		rad := float64(yawDeg) * math.Pi / 180.0
		if hasExplicitFacing && !hasExplicitPitch {
			rad = float64(explicitYaw) * math.Pi / 180.0
		}
		tx = int(math.Floor(px - math.Sin(rad)*1.5))
		ty = int(math.Floor(py))
		tz = int(math.Floor(pz + math.Cos(rad)*1.5))
	}

	noMove, _ := args["_no_move"].(bool)
	if !noMove && dist3(float64(tx)+0.5, float64(ty)+0.5, float64(tz)+0.5, px, py+1.62, pz) > 4.4 {
		if mv := tb.Ctrl.Goto(ctx, float64(tx)+0.5, float64(ty), float64(tz)+0.5, 2.5, 0); mv.Reason == "interrupted_by_damage" {
			return map[string]any{"ok": false, "reason": "interrupted_by_damage", "pos": [3]int{tx, ty, tz}, "hint": "走近放置点途中受到攻击，已中止。"}
		}
	}
	if tb.isAdventure() {
		return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前处于冒险模式，无法放置方块。"}
	}

	px, py, pz = tb.World.Pos()
	if dist3(float64(tx)+0.5, float64(ty)+0.5, float64(tz)+0.5, px, py+1.62, pz) > 4.6 {
		return map[string]any{"ok": false, "reason": "out_of_reach", "pos": [3]int{tx, ty, tz}, "hint": "目标坐标超过 4.5 格够不到，请先走近再放置。"}
	}

	prevBlk := tb.World.GetBlockName(tx, ty, tz)
	if !world.IsReplaceable(prevBlk) {
		return map[string]any{"ok": false, "reason": "occupied", "pos": [3]int{tx, ty, tz}, "hint": fmt.Sprintf("目标位置已有 %s，无法覆盖放置。", prevBlk)}
	}
	// If placing a solid block right inside our own feet cell (pillar-up), jump first so it places beneath our feet!
	isNonSolidItem := isSeed || !world.IsSolid(heldName)
	inOwnXZ := float64(tx) < px+0.3 && float64(tx+1) > px-0.3 &&
		float64(tz) < pz+0.3 && float64(tz+1) > pz-0.3
	if !isNonSolidItem && !allowOverhead && inOwnXZ && ty >= int(math.Floor(py))+2 &&
		world.IsPassable(tb.World.GetBlockName(tx, int(math.Floor(py))+1, tz)) {
		tb.emitBlockOp("place", heldName, [3]int{tx, ty, tz}, false, "overhead_self_seal", opCtx, time.Since(placeStart))
		return map[string]any{
			"ok":     false,
			"reason": "overhead_self_seal",
			"pos":    [3]int{tx, ty, tz},
			"hint":   "目标位于你自己正头顶上方，贴侧墙放置会把头顶通道直接封死；若要向上垫脚请对当前脚下坐标单格放置，或改用 build(shape=\"stairs\") 斜向搭梯。",
		}
	}
	if !isNonSolidItem {
		if ent, blocked := tb.findBlockingEntity(tx, ty, tz); blocked {
			tb.emitBlockOp("place", heldName, [3]int{tx, ty, tz}, false, "entity_blocking", opCtx, time.Since(placeStart))
			return map[string]any{
				"ok":         false,
				"reason":     "entity_blocking",
				"pos":        [3]int{tx, ty, tz},
				"entity":     ent.TypeName,
				"entity_pos": [3]int{int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z))},
				"hint":       fmt.Sprintf("目标格被实体 %s 挡住了，等它离开或换个坐标再放。", ent.TypeName),
			}
		}
	}
	preferFace := int32(-1)
	if heldName == "hopper" && hasExplicitFacing {
		preferFace = hopperTargetFace(facingArg)
	}
	sup, ok := tb.findPlaceSupportWithPreference(tx, ty, tz, px, py+1.62, pz, isSeed, halfArg, preferFace)
	if !ok {
		tb.emitBlockOp("place", heldName, [3]int{tx, ty, tz}, false, "no_support", opCtx, time.Since(placeStart))
		return map[string]any{"ok": false, "reason": "no_support", "hint": "目标周围没有实体支撑方块，换个靠地或靠墙的坐标再放。"}
	}

	supName := tb.World.GetBlockName(sup.refX, sup.refY, sup.refZ)
	needSneak := world.IsInteractable(supName)
	if needSneak {
		if tb.Ctrl != nil {
			tb.Ctrl.SetSneak(true)
			defer tb.Ctrl.SetSneak(false)
		}
		if tb.Client != nil {
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(0x20)))
		}
		time.Sleep(60 * time.Millisecond)
		defer func() {
			if tb.Client != nil {
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(0x00)))
			}
		}()
	}

	hx := float64(sup.refX) + float64(sup.cx)
	hy := float64(sup.refY) + float64(sup.cy)
	hz := float64(sup.refZ) + float64(sup.cz)
	fastPlace, _ := args["_fast"].(bool)
	tb.World.Mu.RLock()
	prevYaw, prevPitch := tb.World.Yaw, tb.World.Pitch
	tb.World.Mu.RUnlock()
	var finalYaw, finalPitch float32
	if hasExplicitPitch {
		// Vertical facing ("up"/"down") controls piston/observer/dispenser/dropper/crafter orientation via head pitch.
		if blockPitch, ok := facingPitchForBlock(heldName, facingArg); ok {
			explicitPitch = blockPitch
		}
		finalYaw, finalPitch = tb.Ctrl.LookAnglesFast(prevYaw, explicitPitch)
	} else if hasExplicitFacing {
		// Preserve exact cardinal yaw for directional/multi-block placement while pitching naturally toward support.
		curX, curY, curZ := tb.World.Pos()
		horiz := math.Hypot(hx-curX, hz-curZ)
		targetPitch := float32(-math.Atan2(hy-(curY+1.62), horiz) * 180.0 / math.Pi)
		finalYaw, finalPitch = tb.Ctrl.LookAnglesFast(explicitYaw, targetPitch)
	} else {
		finalYaw, finalPitch = tb.Ctrl.LookAtFast(hx, hy, hz)
	}
	yawDelta := math.Abs(math.Mod(float64(finalYaw-prevYaw)+540.0, 360.0) - 180.0)
	pitchDelta := math.Abs(float64(finalPitch - prevPitch))

	placedAtFeet := false
	inSelfAABB := !isNonSolidItem &&
		float64(tx) < px+0.3 && float64(tx+1) > px-0.3 &&
		float64(ty) < py+1.8 && float64(ty+1) > py &&
		float64(tz) < pz+0.3 && float64(tz+1) > pz-0.3
	if inSelfAABB {
		atFeet := tx == int(math.Floor(px)) && tz == int(math.Floor(pz)) && ty == int(math.Floor(py))
		if atFeet && world.IsSolid(tb.World.GetBlockName(tx, ty-1, tz)) {
			if !tb.hasPillarHeadroom(float64(tx)+0.5, ty, float64(tz)+0.5) {
				tb.emitBlockOp("place", heldName, [3]int{tx, ty, tz}, false, "low_headroom", opCtx, time.Since(placeStart))
				return map[string]any{
					"ok":     false,
					"reason": "low_headroom",
					"pos":    [3]int{tx, ty, tz},
					"hint":   "正上方净空不足 2 格（有方块遮挡），强行原地垫脚会导致卡墙窒息；请先挖开头顶方块或改用斜向阶梯上升。",
				}
			}
			// If adjacent column overhang clips the off-center 0.6m player box, center onto (tx+0.5, tz+0.5) first.
			if !tb.hasPillarHeadroom(px, ty, pz) && tb.Ctrl != nil {
				centerTgt := motion.Vec3{X: float64(tx) + 0.5, Y: py, Z: float64(tz) + 0.5}
				tb.Ctrl.SetSneak(true)
				tb.Ctrl.SetTarget(&centerTgt)
				cDeadline := time.Now().Add(180 * time.Millisecond)
				for time.Now().Before(cDeadline) && ctx.Err() == nil {
					cx, cy, cz := tb.World.Pos()
					if tb.hasPillarHeadroom(cx, ty, cz) {
						px, py, pz = cx, cy, cz
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				tb.Ctrl.Stop()
				tb.Ctrl.SetSneak(false)
				px, py, pz = tb.World.Pos()
			}
			if !tb.hasPillarHeadroom(px, ty, pz) {
				tb.emitBlockOp("place", heldName, [3]int{tx, ty, tz}, false, "low_headroom", opCtx, time.Since(placeStart))
				return map[string]any{
					"ok":     false,
					"reason": "low_headroom",
					"pos":    [3]int{tx, ty, tz},
					"hint":   "周围悬挑方块挡住了头顶跳起空间，已阻止原地垫脚以防窒息；请先清障或改走斜向阶梯。",
				}
			}
			// If still settling from a previous jump, wait briefly to touch ground so Jump() fires reliably.
			if tb.Ctrl != nil {
				gWait := time.Now().Add(180 * time.Millisecond)
				for time.Now().Before(gWait) && ctx.Err() == nil {
					tb.World.Mu.RLock()
					og := tb.World.OnGround
					tb.World.Mu.RUnlock()
					if og {
						break
					}
					time.Sleep(15 * time.Millisecond)
				}
			}
			// Look is already settled toward support BEFORE jumping; jump and fire UseItemOn ONLY once feet clear ty+1.005!
			tb.Ctrl.Jump(260 * time.Millisecond)
			jumpDeadline := time.Now().Add(380 * time.Millisecond)
			for time.Now().Before(jumpDeadline) {
				_, curY, _ := tb.World.Pos()
				if curY >= float64(ty)+1.02 {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			_, curY, _ := tb.World.Pos()
			if curY < float64(ty)+1.005 {
				tb.emitBlockOp("place", heldName, [3]int{tx, ty, tz}, false, "jump_blocked", opCtx, time.Since(placeStart))
				return map[string]any{
					"ok":     false,
					"reason": "jump_blocked",
					"pos":    [3]int{tx, ty, tz},
					"hint":   "跳起高度不足（可能被头顶边缘或效果阻挡），已自动取消脚下放置以防卡进方块窒息。",
				}
			}
			placedAtFeet = true
		} else {
			cleared := false
			if !noMove {
				px, py, pz, cleared = tb.tryStepClearOfTarget(ctx, tx, ty, tz, px, py, pz)
				if cleared {
					if hasExplicitFacing {
						horiz := math.Hypot(hx-px, hz-pz)
						targetPitch := float32(-math.Atan2(hy-(py+1.62), horiz) * 180.0 / math.Pi)
						finalYaw, finalPitch = tb.Ctrl.LookAnglesFast(explicitYaw, targetPitch)
					} else if !hasExplicitPitch {
						finalYaw, finalPitch = tb.Ctrl.LookAtFast(hx, hy, hz)
					}
					time.Sleep(25 * time.Millisecond)
				}
			}
			if !cleared {
				tb.emitBlockOp("place", heldName, [3]int{tx, ty, tz}, false, "self_overlap", opCtx, time.Since(placeStart))
				return map[string]any{"ok": false, "reason": "self_overlap", "pos": [3]int{tx, ty, tz}, "hint": "目标坐标与你自己的身体重叠，请退后一格再放置（或头顶留空后在正脚下垫脚跳）。"}
			}
		}
	} else {
		// Brief settle so MovePlayerPosRot reaches the server before UseItemOn; shorter when head barely moved or fast-bridging.
		if fastPlace || (yawDelta < 20 && pitchDelta < 20) {
			time.Sleep(25 * time.Millisecond)
		} else {
			time.Sleep(45 * time.Millisecond)
		}
	}

	isBoatItem := proto.ItemHasTag(heldName, proto.ItemTagBoat)
	isEntityItem := isBoatItem ||
		strings.Contains(heldName, "minecart") || heldName == "armor_stand" ||
		heldName == "item_frame" || heldName == "glow_item_frame" || heldName == "painting"
	heldCountBefore := tb.World.HeldItem().Count
	if isBoatItem && tb.World.GetBlockName(tx, ty-1, tz) == "water" {
		// Boats are placed by activating on water surface via C2SPlayUseItem.
		tb.Ctrl.LookAt(float64(tx)+0.5, float64(ty)-0.2, float64(tz)+0.5)
		time.Sleep(60 * time.Millisecond)
		tb.World.Mu.RLock()
		byaw, bpitch := tb.World.Yaw, tb.World.Pitch
		tb.World.Mu.RUnlock()
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(byaw), pk.Float(bpitch)))
		time.Sleep(300 * time.Millisecond)
		tb.syncInventoryNow()
		if tb.World.HeldItem().Count < heldCountBefore || tb.World.HeldItem().Name != heldName {
			return map[string]any{"ok": true, "placed": heldName, "pos": [3]int{tx, ty, tz}}
		}
	}

	if tb.Client != nil {
		_ = tb.Client.WritePacket(pk.Marshal(
			proto.C2SPlayUseItemOn,
			pk.VarInt(0),
			pk.Long(world.EncodeBlockPos(sup.refX, sup.refY, sup.refZ)),
			pk.VarInt(sup.face),
			pk.Float(sup.cx), pk.Float(sup.cy), pk.Float(sup.cz),
			pk.Boolean(false), pk.Boolean(false),
			pk.VarInt(tb.Ctrl.NextSeq()),
		))
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPunch))
	}
	tb.World.RecordSwing()

	usedFacing, fdx, fdz := yawToCardinal(finalYaw)
	if hasExplicitPitch {
		usedFacing = facingArg
		fdx, fdz = 0, 0
	}
	for i := 0; i < 20; i++ {
		time.Sleep(15 * time.Millisecond)
		if cur := tb.World.GetBlockName(tx, ty, tz); cur != prevBlk {
			if signText := strArg(args, "text"); signText != "" && strings.Contains(cur, "sign") {
				tb.writeSignLines(tx, ty, tz, signText)
			}
			if placedAtFeet && tb.Ctrl != nil {
				landWait := time.Now().Add(200 * time.Millisecond)
				for time.Now().Before(landWait) && ctx.Err() == nil {
					tb.World.Mu.RLock()
					og := tb.World.OnGround
					cy := tb.World.Y
					tb.World.Mu.RUnlock()
					if og && cy >= float64(ty)+0.95 {
						break
					}
					time.Sleep(15 * time.Millisecond)
				}
			}
			if tb.World != nil {
				dim := tb.World.DimName()
				if dim == "" {
					dim = "overworld"
				}
				tb.markPlaced(dim, [][3]int{{tx, ty, tz}})
			}
			tb.emitBlockOp("place", cur, [3]int{tx, ty, tz}, true, "", opCtx, time.Since(placeStart))
			spx, spy, spz := tb.World.Pos()
			selfPos := [3]int{int(math.Floor(spx)), int(math.Floor(spy)), int(math.Floor(spz))}
			return map[string]any{
				"ok":     true,
				"placed": cur,
				"pos":    [3]int{tx, ty, tz},
				"facing": usedFacing,
				"self": map[string]any{
					"pos":    selfPos,
					"around": tb.localAround(selfPos),
				},
			}
		}
		if isEntityItem {
			h := tb.World.HeldItem()
			if h.Count < heldCountBefore || h.Name != heldName {
				return map[string]any{"ok": true, "placed": heldName, "pos": [3]int{tx, ty, tz}}
			}
		}
	}
	tb.emitBlockOp("place", heldName, [3]int{tx, ty, tz}, false, "not_placed", opCtx, time.Since(placeStart))
	return tb.diagnoseNotPlaced(tx, ty, tz, usedFacing, fdx, fdz, sup, supName)
}
