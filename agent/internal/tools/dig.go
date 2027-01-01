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
	"github.com/minorcell/moo-mc/agent/internal/spatial"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func (tb *Toolbox) nearbyDrops(radius float64) []map[string]any {
	px, py, pz := tb.World.Pos()
	type dropInfo struct {
		name string
		dist float64
		pos  [3]int
	}
	var found []dropInfo
	tb.World.Mu.RLock()
	for _, e := range tb.World.Entities {
		if e == nil || e.TypeName != "item" {
			continue
		}
		d := dist3(e.X, e.Y, e.Z, px, py, pz)
		if d <= radius {
			nm := e.ItemName
			if nm == "" {
				nm = "item"
			}
			found = append(found, dropInfo{
				name: nm,
				dist: math.Round(d*10) / 10,
				pos:  [3]int{int(math.Floor(e.X)), int(math.Floor(e.Y)), int(math.Floor(e.Z))},
			})
		}
	}
	tb.World.Mu.RUnlock()
	sort.Slice(found, func(i, j int) bool { return found[i].dist < found[j].dist })
	if len(found) > 6 {
		found = found[:6]
	}
	out := make([]map[string]any, 0, len(found))
	for _, d := range found {
		out = append(out, map[string]any{"item": d.name, "pos": d.pos, "dist": d.dist})
	}
	return out
}

func isDropHazardBlock(name string) bool {
	return world.IsDamageHazard(name)
}

// snapshotItemDropIDs records all item entity IDs already on the ground before an action begins,
// so collectNearbyDrops only sweeps up NEW drops produced by the current action.
func (tb *Toolbox) snapshotItemDropIDs() map[int32]bool {
	out := map[int32]bool{}
	if tb.World == nil {
		return out
	}
	tb.World.Mu.RLock()
	for _, e := range tb.World.Entities {
		if e != nil && e.TypeName == "item" {
			out[e.ID] = true
		}
	}
	tb.World.Mu.RUnlock()
	return out
}

// canPickupItemLocked reports whether the player has room to pick up itemName
// (either an empty slot in 9..44 or a partial stack below the item's vanilla maxStackSize).
func (tb *Toolbox) canPickupItemLocked(itemName string) bool {
	maxStk := int32(maxStackSize(itemName))
	for i := 9; i <= 44; i++ {
		s := tb.World.Inv[i]
		if s.Count == 0 || s.Name == "" {
			return true
		}
		if itemName != "" && s.Name == itemName && s.Count < maxStk {
			return true
		}
	}
	return false
}

// collectNearbyDrops walks over to pick up reachable item entities within radius of (cx, cy, cz),
// skipping any pre-existing entity IDs in ignoreIDs so we never backtrack into older tunnels.
func (tb *Toolbox) collectNearbyDrops(ctx context.Context, cx, cy, cz, radius float64, maxItems int, ignoreIDs map[int32]bool) []map[string]any {
	if tb.Ctrl == nil || maxItems <= 0 {
		return tb.nearbyDrops(radius + 1.0)
	}
	startChat := tb.chatSeq()

	tb.World.Mu.RLock()
	hp := tb.World.Health
	tb.World.Mu.RUnlock()
	if hp <= 6 {
		return tb.nearbyDrops(radius + 1.0)
	}

	visited := map[int32]bool{}
	movedAny := false
	for step := 0; step < maxItems; step++ {
		if ctx.Err() != nil || tb.chatSeq() != startChat {
			break
		}
		px, py, pz := tb.World.Pos()
		var bestID int32
		var bestX, bestY, bestZ float64
		bestDist := math.MaxFloat64

		tb.World.Mu.RLock()
		curHP := tb.World.Health
		for _, e := range tb.World.Entities {
			if e == nil || e.TypeName != "item" || visited[e.ID] || ignoreIDs[e.ID] {
				continue
			}
			if tb.isRecentlyDropped(e.ItemName) {
				continue
			}
			if !tb.canPickupItemLocked(e.ItemName) {
				continue
			}
			if dist3(e.X, e.Y, e.Z, cx, cy, cz) > radius {
				continue
			}
			if math.Abs(e.Y-py) > 3.5 {
				continue
			}
			d := dist3(e.X, e.Y, e.Z, px, py, pz)
			if d < bestDist {
				bestDist = d
				bestID = e.ID
				bestX, bestY, bestZ = e.X, e.Y, e.Z
			}
		}
		tb.World.Mu.RUnlock()

		if curHP <= 6 || bestID == 0 {
			break
		}
		visited[bestID] = true

		// Never walk into lava/fire/cactus to chase a drop.
		bx, by, bz := int(math.Floor(bestX)), int(math.Floor(bestY)), int(math.Floor(bestZ))
		if isDropHazardBlock(tb.World.GetBlockName(bx, by, bz)) || isDropHazardBlock(tb.World.GetBlockName(bx, by-1, bz)) {
			continue
		}
		// Already within vanilla pickup magnet range (~1.25 blocks): just let server vacuum it.
		if bestDist <= 1.25 {
			movedAny = true
			continue
		}
		// Fast direct steering for close flat drops OR shallow-water diving when already swimming
		// with plenty of air (physics.go wantDive sinks cleanly to vacuum sunken drops, then Stop()
		// resumes idle water-treading back to the surface).
		tb.World.Mu.RLock()
		airLeft := tb.World.Air
		tb.World.Mu.RUnlock()
		playerBlk := tb.World.GetBlockName(int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz)))
		dropBlk := tb.World.GetBlockName(bx, by, bz)
		shallowDive := (playerBlk == "water" || dropBlk == "water") && airLeft >= 100 && bestDist <= 4.5 && bestY <= py+0.75 && py-bestY <= 3.0
		if (bestDist <= 4.2 && math.Abs(bestY-py) <= 0.75) || shallowDive {
			tgt := motion.Vec3{X: bestX, Y: bestY, Z: bestZ}
			tb.Ctrl.SetTarget(&tgt)
			movedAny = true
			waitDur := 850 * time.Millisecond
			if shallowDive {
				waitDur = 1400 * time.Millisecond
			}
			deadline := time.Now().Add(waitDur)
			for time.Now().Before(deadline) && ctx.Err() == nil && tb.chatSeq() == startChat {
				tb.World.Mu.RLock()
				e, stillThere := tb.World.Entities[bestID]
				curX, curY, curZ := tb.World.X, tb.World.Y, tb.World.Z
				curAir := tb.World.Air
				tb.World.Mu.RUnlock()
				if !stillThere || e == nil {
					break
				}
				if shallowDive && curAir < 80 {
					break
				}
				if dist3(curX, curY, curZ, e.X, e.Y, e.Z) <= 1.05 {
					break
				}
				time.Sleep(45 * time.Millisecond)
			}
			continue
		}
		mv := tb.Ctrl.Goto(ctx, bestX, bestY, bestZ, 0.9, 1400*time.Millisecond)
		movedAny = true
		if mv.Reason == "interrupted_by_damage" || mv.Reason == "interrupted_by_message" || mv.Reason == "cancelled" {
			break
		}
	}
	if movedAny {
		tb.Ctrl.Stop()
		select {
		case <-ctx.Done():
		case <-time.After(80 * time.Millisecond):
		}
	}
	return tb.nearbyDrops(radius + 1.0)
}

// MC 26.4.1 ServerboundPlayerActionPacket$Action enum ordinals
// (26.4 inserted CHANGE_DESTROY_DIRECTION at 1, shifting ABORT..STAB by +1).
const (
	actionStartDestroyBlock = 0
	actionAbortDestroyBlock = 2
	actionStopDestroyBlock  = 3
	actionDropAllItems      = 4
	actionDropItem          = proto.PlayerActionDropItem
	actionReleaseUseItem    = proto.PlayerActionReleaseUseItem
)

func (tb *Toolbox) hasAdjacentLava(x, y, z int) bool {
	if tb.World == nil {
		return false
	}
	for _, off := range [][3]int{{0, 1, 0}, {0, -1, 0}, {1, 0, 0}, {-1, 0, 0}, {0, 0, 1}, {0, 0, -1}} {
		if tb.World.GetBlockName(x+off[0], y+off[1], z+off[2]) == "lava" {
			return true
		}
	}
	return false
}

func (tb *Toolbox) hasAdjacentWater(x, y, z int) bool {
	if tb.World == nil {
		return false
	}
	for _, off := range [][3]int{{0, 1, 0}, {1, 0, 0}, {-1, 0, 0}, {0, 0, 1}, {0, 0, -1}} {
		if tb.World.GetBlockName(x+off[0], y+off[1], z+off[2]) == "water" {
			return true
		}
	}
	return false
}

// isStandingSupport reports whether block (bx,by,bz) lies directly underneath the player's
// 0.6x0.6 horizontal bounding box at floor level (Minecraft Rule #1: never dig straight down!).
func isStandingSupport(px, py, pz float64, bx, by, bz int) bool {
	feetY := int(math.Floor(py + 0.05))
	if by != feetY-1 {
		return false
	}
	minX, maxX := int(math.Floor(px-0.31)), int(math.Floor(px+0.31))
	minZ, maxZ := int(math.Floor(pz-0.31)), int(math.Floor(pz+0.31))
	return bx >= minX && bx <= maxX && bz >= minZ && bz <= maxZ
}

// isUnsafeUnderfootDig returns true when breaking (bx,by,bz) would drop the player into a
// dangerous fall (>= 3 blocks / air void / unloaded cave) or lava/fire/magma below.
func (tb *Toolbox) isUnsafeUnderfootDig(px, py, pz float64, bx, by, bz int) bool {
	if tb.World == nil || !isStandingSupport(px, py, pz, bx, by, bz) {
		return false
	}
	// If the player is standing purely on this block (or on a thin bridge/ledge), inspect 5 blocks below.
	// Allow digging underfoot ONLY when there is a safe solid block immediately below (by-1) or by-2
	// with zero lava/fire/magma hazard.
	for dy := 1; dy <= 5; dy++ {
		below := tb.World.GetBlockName(bx, by-dy, bz)
		if below == "lava" || below == "fire" || below == "soul_fire" || below == "magma_block" || below == "cactus" {
			return true
		}
		if world.IsSolid(below) && !world.IsLiquid(below) {
			// Solid floor at dy==1 or dy==2 is at most a 2-block safe step down (0 fall damage);
			// >= 3 blocks drop or thin single-block ledge over abyss is unsafe!
			return dy >= 3
		}
	}
	// Nothing solid within 5 blocks below -> sheer drop / Nether lava ocean / deep cave!
	return true
}

// pickHardestToolBlock scans a batch of coordinates and returns the block with the highest
// required tool tier / dig hardness so EnsureOptimalToolForTarget crafts the right tool ONCE.
func (tb *Toolbox) pickHardestToolBlock(positions [][3]int) string {
	if tb.World == nil {
		return ""
	}
	bestBlk := ""
	bestScore := -1.0
	for _, p := range positions {
		blk := tb.World.GetBlockName(p[0], p[1], p[2])
		if blk == "" || world.IsAir(blk) || world.IsLiquid(blk) {
			continue
		}
		spec, ok := world.BlockDigSpecs[blk]
		if !ok || spec.Tool == world.ToolNone {
			continue
		}
		sc := float64(spec.MinTier)*100.0 + float64(world.DigTimeMs(blk, "", 0, 0, 0, true, false))/100.0
		if (spec.Flags & world.DigFlagRequiresTool) != 0 {
			sc += 50.0
		}
		if sc > bestScore {
			bestScore = sc
			bestBlk = blk
		}
	}
	return bestBlk
}

func (tb *Toolbox) bestAvailableToolName(blockName string) string {
	spec, ok := world.BlockDigSpecs[blockName]
	if !ok || spec.Tool == world.ToolNone || tb.World == nil {
		return ""
	}
	var match func(string) bool
	switch spec.Tool {
	case world.ToolAxe:
		match = func(n string) bool { return proto.ItemHasTag(n, proto.ItemTagAxe) }
	case world.ToolPickaxe:
		match = func(n string) bool { return proto.ItemHasTag(n, proto.ItemTagPickaxe) }
	case world.ToolShovel:
		match = func(n string) bool { return proto.ItemHasTag(n, proto.ItemTagShovel) }
	case world.ToolHoe:
		match = func(n string) bool { return proto.ItemHasTag(n, proto.ItemTagHoe) }
	case world.ToolShears:
		match = func(n string) bool { return n == "shears" }
	default:
		return ""
	}
	tiers := []string{"netherite_", "diamond_", "iron_", "copper_", "stone_", "golden_", "wooden_", ""}
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	for _, tier := range tiers {
		for i := 9; i <= 44; i++ {
			s := tb.World.Inv[i]
			if s.Count > 0 && !world.IsNearlyBroken(s) && (tier == "" || strings.HasPrefix(s.Name, tier)) && match(s.Name) {
				return s.Name
			}
		}
	}
	return ""
}

func (tb *Toolbox) equipBestToolFor(blockName string) {
	spec, ok := world.BlockDigSpecs[blockName]
	if !ok || spec.Tool == world.ToolNone {
		return
	}
	var match func(string) bool
	switch spec.Tool {
	case world.ToolAxe:
		match = func(n string) bool { return proto.ItemHasTag(n, proto.ItemTagAxe) }
	case world.ToolPickaxe:
		match = func(n string) bool { return proto.ItemHasTag(n, proto.ItemTagPickaxe) }
	case world.ToolShovel:
		match = func(n string) bool { return proto.ItemHasTag(n, proto.ItemTagShovel) }
	case world.ToolHoe:
		match = func(n string) bool { return proto.ItemHasTag(n, proto.ItemTagHoe) }
	case world.ToolShears:
		match = func(n string) bool { return n == "shears" }
	default:
		return
	}
	// Respect the player's currently held tool if it already matches the required tool category,
	// meets the block's harvest tier, and is not nearly broken. This preserves intentional
	// Silk Touch vs Fortune vs plain tool choices (e.g. plain iron_shovel for snowballs/flint).
	held := tb.World.HeldItem()
	if held.Count > 0 && !world.IsNearlyBroken(held) && match(held.Name) {
		_, heldTier, _ := world.ParseToolInfo(held.Name)
		if heldTier >= spec.MinTier {
			return
		}
	}
	tiers := []string{"netherite_", "diamond_", "iron_", "copper_", "stone_", "golden_", "wooden_", ""}
	// Fast check hotbar first without RCON, skipping nearly-broken valuable tools (Baritone itemSaver).
	for _, tier := range tiers {
		tb.World.Mu.RLock()
		found := -1
		for i := 0; i < 9; i++ {
			s := tb.World.Inv[36+i]
			if s.Count > 0 && !world.IsNearlyBroken(s) && (tier == "" || strings.HasPrefix(s.Name, tier)) && match(s.Name) {
				found = i
				break
			}
		}
		tb.World.Mu.RUnlock()
		if found >= 0 {
			tb.selectHotbar(found)
			return
		}
	}
	// Sync inventory ONCE if not in hotbar, then move best match from main inventory.
	tb.syncInventoryNow()
	for _, tier := range tiers {
		pred := func(n string) bool {
			return (tier == "" || strings.HasPrefix(n, tier)) && match(n)
		}
		if invIdx := tb.findAnyPlayerSlot(pred); invIdx >= 0 {
			if slot := tb.ensureInHotbar(pred); slot >= 0 {
				tb.selectHotbar(slot)
			}
			return
		}
	}
}

// hasBlockLOS checks whether the player's eyes have unobstructed line of sight to either
// the target block's center or any exposed face facing the player.
func (tb *Toolbox) hasBlockLOS(eyeX, eyeY, eyeZ float64, bx, by, bz int) (bool, *spatial.NotableBlock) {
	eng := tb.spatialEngine()
	res := eng.RaycastLOS(eyeX, eyeY, eyeZ, bx, by, bz)
	if res.Clear {
		return true, nil
	}
	// Also test exposed face centers facing the eye so ledge/corner blocks remain diggable like vanilla MC.
	cx, cy, cz := float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5
	var faces [][3]float64
	if eyeX < cx-0.5 {
		faces = append(faces, [3]float64{float64(bx) + 0.05, cy, cz})
	} else if eyeX > cx+0.5 {
		faces = append(faces, [3]float64{float64(bx) + 0.95, cy, cz})
	}
	if eyeY < cy-0.5 {
		faces = append(faces, [3]float64{cx, float64(by) + 0.05, cz})
	} else if eyeY > cy+0.5 {
		faces = append(faces, [3]float64{cx, float64(by) + 0.95, cz})
	}
	if eyeZ < cz-0.5 {
		faces = append(faces, [3]float64{cx, cy, float64(bz) + 0.05})
	} else if eyeZ > cz+0.5 {
		faces = append(faces, [3]float64{cx, cy, float64(bz) + 0.95})
	}
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	for _, pt := range faces {
		if rayClearToPointLocked(tb.World, eyeX, eyeY, eyeZ, pt[0], pt[1], pt[2], bx, by, bz) {
			return true, nil
		}
	}
	return false, res.Blocker
}

func rayClearToPointLocked(w *world.World, x0, y0, z0, x1, y1, z1 float64, tx, ty, tz int) bool {
	dx, dy, dz := x1-x0, y1-y0, z1-z0
	dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
	steps := int(math.Ceil(dist / 0.15))
	if steps < 1 {
		return true
	}
	sx, sy, sz := int(math.Floor(x0)), int(math.Floor(y0)), int(math.Floor(z0))
	last := [3]int{sx, sy, sz}
	for i := 1; i < steps; i++ {
		t := float64(i) / float64(steps)
		vx := int(math.Floor(x0 + dx*t))
		vy := int(math.Floor(y0 + dy*t))
		vz := int(math.Floor(z0 + dz*t))
		cur := [3]int{vx, vy, vz}
		if cur == last {
			continue
		}
		last = cur
		if vx == tx && vy == ty && vz == tz {
			return true
		}
		if spatial.IsBlockingLOSState(w.GetBlockStateLocked(vx, vy, vz)) {
			return false
		}
	}
	return true
}

func (tb *Toolbox) digBlockAt(ctx context.Context, bx, by, bz int) (string, string) {
	start := time.Now()
	blkBefore := tb.World.GetBlockName(bx, by, bz)
	dugName, reason := tb.digBlockAtInner(ctx, bx, by, bz)
	tb.emitBlockOp("dig", blkBefore, [3]int{bx, by, bz}, reason == "", reason, "dig", time.Since(start))
	return dugName, reason
}

// isClearableLosObstruction reports whether a line-of-sight blocker is a natural diggable obstruction
// (tree leaves, soil/stone/deepslate/gravel/sand terrain, another log or ore) that can be safely removed
// to reach the requested target, rather than air/liquid/bedrock/man-made or protected blocks.
func isClearableLosObstruction(name string) bool {
	if name == "" || world.IsAir(name) || world.IsLiquid(name) {
		return false
	}
	switch name {
	case "bedrock", "barrier", "command_block", "structure_block", "jigsaw", "spawner", "chest", "trapped_chest", "ender_chest", "barrel", "furnace", "blast_furnace", "smoker", "crafting_table":
		return false
	}
	if strings.HasSuffix(name, "_leaves") {
		return true
	}
	if proto.BlockHasTag(name, proto.BlockTagLog|proto.BlockTagOre|proto.BlockTagReplaceable) {
		return true
	}
	return spatial.IsBulkFillerBlock(name)
}

// digBlockAtWithObstructionClear digs a target block; when line-of-sight is blocked by natural terrain
// (leaves, stone/dirt/gravel, an ore/log in the way), it clears the obstruction first (up to a few layers)
// and retries instead of reporting the target as blocked/exhausted.
func (tb *Toolbox) digBlockAtWithObstructionClear(ctx context.Context, bx, by, bz int) (string, string) {
	targetBlk := tb.World.GetBlockName(bx, by, bz)
	dugName, reason := tb.digBlockAt(ctx, bx, by, bz)
	if reason == "" {
		return dugName, reason
	}
	for i := 0; i < 5 && strings.HasPrefix(reason, "blocked_by_los:"); i++ {
		spec := strings.TrimPrefix(reason, "blocked_by_los:")
		bName, lx, ly, lz, ok := parseBlockerSpec(spec)
		if !ok || bName == targetBlk || !isClearableLosObstruction(bName) {
			break
		}
		if _, lerr := tb.digBlockAt(ctx, lx, ly, lz); lerr != "" {
			break
		}
		dugName, reason = tb.digBlockAt(ctx, bx, by, bz)
	}
	return dugName, reason
}

func isImmatureHarvestCrop(w *world.World, bx, by, bz int, blk string) bool {
	if w == nil || blk == "" {
		return false
	}
	isAgeCrop := (proto.BlockInTag(blk, "crops") && blk != "melon_stem" && blk != "pumpkin_stem") ||
		blk == "nether_wart" || blk == "cocoa"
	if !isAgeCrop {
		return false
	}
	_, isMature, ok := proto.LookupCropAge(w.GetBlockState(bx, by, bz))
	return ok && !isMature
}

func (tb *Toolbox) digBlockAtInner(ctx context.Context, bx, by, bz int) (string, string) {
	blk := tb.World.GetBlockName(bx, by, bz)
	if world.IsAir(blk) || world.IsLiquid(blk) {
		return "", "air"
	}
	if isImmatureHarvestCrop(tb.World, bx, by, bz, blk) {
		return "", "immature_crop"
	}
	if !isForceDig(ctx) {
		if why := tb.structureProtectionCtx(ctx, bx, by, bz, blk); why != "" {
			return "", why
		}
	}
	px, py, pz := tb.World.Pos()
	if tb.isUnsafeUnderfootDig(px, py, pz, bx, by, bz) {
		return "", "unsafe_underfoot_dig"
	}
	if dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz) > 4.6 {
		return "", "out_of_reach"
	}
	if clear, blocker := tb.hasBlockLOS(px, py+1.62, pz, bx, by, bz); !clear {
		if blocker != nil {
			return "", fmt.Sprintf("blocked_by_los:%s@[%d,%d,%d]", blocker.Block, blocker.Pos[0], blocker.Pos[1], blocker.Pos[2])
		}
		return "", "blocked_by_los"
	}
	// Vanilla Piglin aggro guard: mining gold ore / gold blocks / gilded blackstone in front of a Piglin
	// instantly angers all nearby Piglins even when wearing gold armor!
	if isPiglinGuardedGoldBlock(blk) {
		if watching, _ := tb.isPiglinWatching(bx, by, bz); watching {
			return "", "piglin_watching"
		}
	}
	tb.equipBestToolFor(blk)
	// Silk Touch handling driven directly by MC 26.4.1 proto.BlockNeedsSilkTouch:
	// auto-equip a carried Silk Touch tool for fragile blocks that shatter or downgrade (ender_chest,
	// glass, ice, bookshelf, bee_nest, beehive, sculk_*, sea_lantern, glowstone, turtle_egg, etc.),
	// and refuse irreversible destruction of irreplaceable containers/nests when lacking Silk Touch!
	if fb, needsSilk := proto.BlockNeedsSilkTouch(blk); needsSilk {
		wantSilk := (fb == "" && !proto.BlockHasTag(blk, proto.BlockTagLeaves) && blk != "gravel" && blk != "bush" && blk != "short_dry_grass" && blk != "tall_dry_grass") ||
			blk == "ender_chest" || blk == "bookshelf" || blk == "sea_lantern" || blk == "glowstone" || blk == "campfire" || blk == "soul_campfire"
		if wantSilk {
			held := tb.World.HeldItem()
			if held.Enchants["silk_touch"] == 0 {
				tb.World.Mu.RLock()
				silkSlot := -1
				for i := 0; i < 9; i++ {
					s := tb.World.Inv[36+i]
					if s.Count > 0 && s.Enchants["silk_touch"] > 0 {
						silkSlot = i
						break
					}
				}
				tb.World.Mu.RUnlock()
				if silkSlot >= 0 {
					tb.selectHotbar(silkSlot)
				} else if blk == "ender_chest" || blk == "bee_nest" || blk == "beehive" || blk == "turtle_egg" {
					return "", "needs_silk_touch"
				}
			}
		}
	}

	headSt := tb.World.GetBlockState(int(math.Floor(px)), int(math.Floor(py+1.62)), int(math.Floor(pz)))
	headBlk := proto.BlockNameByState(headSt)
	inWater := headBlk == "water" || headBlk == "bubble_column" || proto.IsStateWaterlogged(headSt)

	// Avoid vanilla's 25x underwater+floating mining penalty (0.2x underwater * 0.2x !onGround):
	// if floating underwater with solid ground within 2 blocks below, briefly settle onto the floor first (5x faster!).
	tb.World.Mu.RLock()
	curOnGround := tb.World.OnGround
	tb.World.Mu.RUnlock()
	if inWater && !curOnGround && tb.Ctrl != nil {
		ix, iy, iz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
		if world.IsSolid(tb.World.GetBlockName(ix, iy-1, iz)) || world.IsSolid(tb.World.GetBlockName(ix, iy-2, iz)) {
			tb.Ctrl.SetSinkToFloor(true)
			defer tb.Ctrl.SetSinkToFloor(false)
			tb.Ctrl.Stop()
			settleDeadline := time.Now().Add(450 * time.Millisecond)
			for time.Now().Before(settleDeadline) && ctx.Err() == nil {
				tb.World.Mu.RLock()
				g := tb.World.OnGround
				tb.World.Mu.RUnlock()
				if g {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
	}

	tb.World.Mu.RLock()
	isCreative := tb.World.GameMode == "creative"
	onGround := tb.World.OnGround
	startDmgSeq := tb.World.DamageSeq
	startDeathSeq := tb.World.DeathSeq
	hasteLvl := int(tb.World.Effects[world.EffectHaste])
	if conduit := int(tb.World.Effects[world.EffectConduitPower]); conduit > hasteLvl {
		hasteLvl = conduit
	}
	fatigueLvl := int(tb.World.Effects[world.EffectMiningFatigue])
	hasAquaAffinity := tb.World.Inv[5].Count > 0 && tb.World.Inv[5].Enchants["aqua_affinity"] > 0
	tb.World.Mu.RUnlock()

	dur := 0
	if !isCreative {
		heldNow := tb.World.HeldItem()
		effLvl := heldNow.Enchants["efficiency"]
		dur = world.DigTimeMs(blk, heldNow.Name, effLvl, hasteLvl, fatigueLvl, onGround, inWater && !hasAquaAffinity)
		if dur < 0 {
			return "", "unbreakable"
		}
	}
	tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
	packedPos := pk.Long(world.EncodeBlockPos(bx, by, bz))
	tb.World.SetDigging(bx, by, bz, dur)
	defer tb.World.ClearDigging()
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionStartDestroyBlock), packedPos, pk.Byte(1), pk.VarInt(tb.Ctrl.NextSeq())))
	// Swing arm immediately (MC 26.4.1 ServerboundPunchPacket = 0-byte unit packet) and every 250ms while digging like mineflayer.
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPunch))
	tb.World.RecordSwing()
	if dur > 0 {
		totalWait := time.Duration(dur+120) * time.Millisecond
		deadline := time.Now().Add(totalWait)
		swingTicker := time.NewTicker(250 * time.Millisecond)
		defer swingTicker.Stop()
	digWait:
		for {
			rem := time.Until(deadline)
			if rem <= 0 {
				break
			}
			select {
			case <-ctx.Done():
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionAbortDestroyBlock), packedPos, pk.Byte(1), pk.VarInt(tb.Ctrl.NextSeq())))
				return "", "cancelled"
			case <-swingTicker.C:
				tb.World.Mu.RLock()
				underAttack := tb.World.DamageSeq > startDmgSeq || tb.World.DeathSeq > startDeathSeq
				tb.World.Mu.RUnlock()
				if underAttack {
					_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionAbortDestroyBlock), packedPos, pk.Byte(1), pk.VarInt(tb.Ctrl.NextSeq())))
					return "", "interrupted_by_damage"
				}
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPunch))
				tb.World.RecordSwing()
				// Stop early if server already confirmed block broken
				if tb.World.GetBlockName(bx, by, bz) != blk {
					break digWait
				}
			case <-time.After(rem):
				break digWait
			}
		}
	}
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionStopDestroyBlock), packedPos, pk.Byte(1), pk.VarInt(tb.Ctrl.NextSeq())))
	for i := 0; i < 6; i++ {
		time.Sleep(50 * time.Millisecond)
		if tb.World.GetBlockName(bx, by, bz) != blk {
			dimName := tb.World.DimName()
			if dimName == "" {
				dimName = "overworld"
			}
			tb.unmarkPlaced(dimName, bx, by, bz)
			return blk, ""
		}
	}
	return "", "not_broken"
}

func (tb *Toolbox) chatSeq() uint64 {
	if tb.World == nil {
		return 0
	}
	tb.World.Mu.RLock()
	seq := tb.World.ChatSeq
	tb.World.Mu.RUnlock()
	return seq
}

// sortBatchDigPositions orders batch dig coordinates nearest-(x,z)-column-first,
// and within each column by vertical distance from eye level (py + 1.62) ascending
// (tie-breaking higher Y first). This single geometric invariant unifies upward tree
// trunks (bottom-to-top from eye level), downward shafts (top-to-bottom), and 2-high
// tunnels (head before feet) so nearer blocks are cleared before blocks behind them.
func sortBatchDigPositions(positions [][3]int, px, py, pz float64) {
	eyeY := py + 1.62
	colDistSq := func(p [3]int) float64 {
		dx := float64(p[0]) + 0.5 - px
		dz := float64(p[2]) + 0.5 - pz
		return dx*dx + dz*dz
	}
	sort.SliceStable(positions, func(i, j int) bool {
		a, b := positions[i], positions[j]
		if a[0] == b[0] && a[2] == b[2] {
			ya := math.Abs(float64(a[1]) + 0.5 - eyeY)
			yb := math.Abs(float64(b[1]) + 0.5 - eyeY)
			if math.Abs(ya-yb) > 1e-6 {
				return ya < yb
			}
			return a[1] > b[1]
		}
		da, db := colDistSq(a), colDistSq(b)
		if math.Abs(da-db) > 1e-6 {
			return da < db
		}
		if a[0] != b[0] {
			return a[0] < b[0]
		}
		return a[2] < b[2]
	})
}

func (tb *Toolbox) Dig(ctx context.Context, args map[string]any) map[string]any {
	if force, _ := args["force"].(bool); force {
		ctx = withForceDig(ctx)
	}
	if tb.isAdventure() {
		return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前处于冒险模式，无法破坏方块。"}
	}

	if positions := parseBatchPositions(args); len(positions) > 0 {
		ctx = withExplicitCoordDig(ctx)
		px, py, pz := tb.World.Pos()
		sortBatchDigPositions(positions, px, py, pz)
		// Universal GOAP tool check BEFORE batch digging: find the hardest/tool-requiring block
		// in the batch and craft/equip the optimal tool ONCE (e.g., craft stone_pickaxe from
		// carried cobblestone+sticks instead of fist-mining 5 basalt blocks for 32 seconds!).
		if bestTargetBlk := tb.pickHardestToolBlock(positions); bestTargetBlk != "" {
			_, _ = tb.EnsureOptimalToolForTarget(ctx, bestTargetBlk, len(positions))
		}
		startChat := tb.chatSeq()
		interruptedByChat := false
		interruptedByDamage := false
		beforeInv := tb.World.InvSummary()
		preDrops := tb.snapshotItemDropIDs()
		var dug []map[string]any
		var failed []map[string]any
		for _, pos := range positions {
			if ctx.Err() != nil {
				break
			}
			if tb.chatSeq() != startChat {
				interruptedByChat = true
				break
			}
			sub := map[string]any{"x": float64(pos[0]), "y": float64(pos[1]), "z": float64(pos[2]), "_batch": true}
			r := tb.Dig(ctx, sub)
			if r["ok"] == true {
				dug = append(dug, map[string]any{"pos": pos, "dug": r["dug"]})
			} else {
				failEntry := map[string]any{"pos": pos, "reason": r["reason"]}
				if blocker, ok := r["blocker"].(string); ok && blocker != "" {
					failEntry["blocker"] = blocker
				}
				failed = append(failed, failEntry)
				if r["reason"] == "interrupted_by_chat" {
					interruptedByChat = true
					break
				}
				if r["reason"] == "interrupted_by_damage" {
					interruptedByDamage = true
					break
				}
				if r["reason"] == "adventure_mode" {
					break
				}
			}
		}
		out := map[string]any{"ok": len(dug) > 0, "dug": dug}
		if len(dug) > 0 && !interruptedByChat && !interruptedByDamage {
			select {
			case <-ctx.Done():
			case <-time.After(200 * time.Millisecond):
			}
			px, py, pz := tb.World.Pos()
			drops := tb.collectNearbyDrops(ctx, px, py, pz, 6.0, 6, preDrops)
			tb.syncInventoryNow()
			afterInv := tb.World.InvSummary()
			gained := map[string]int{}
			for k, v := range afterInv {
				if diff := v - beforeInv[k]; diff > 0 {
					gained[k] = diff
				}
			}
			if len(gained) > 0 {
				out["gained"] = gained
			}
			out["drops"] = drops
		}
		if len(failed) > 0 {
			out["failed"] = failed
		}
		if interruptedByChat {
			out["interrupted"] = "chat"
			out["hint"] = "收到玩家/频道新消息，已提前暂停剩余批量挖掘，请先查看并回应消息。"
		}
		return out
	}

	if hasXYZ(args) {
		ctx = withExplicitCoordDig(ctx)
		tb.closeActiveWindow()
		bx, by, bz := int(math.Floor(numArg(args, "x", 0))), int(math.Floor(numArg(args, "y", 0))), int(math.Floor(numArg(args, "z", 0)))
		// GOAP prerequisite check: if target block requires a tool (or stronger tier) and we carry raw materials,
		// automatically craft the optimal tool (placing & reclaiming a crafting table if needed) before digging!
		if isBatch, _ := args["_batch"].(bool); !isBatch {
			if targetBlk := tb.World.GetBlockName(bx, by, bz); targetBlk != "" && !world.IsAir(targetBlk) {
				_, _ = tb.EnsureOptimalToolForTarget(ctx, targetBlk, 1)
			}
		}
		px, py, pz := tb.World.Pos()
		if dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz) > 4.4 {
			if mv := tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 3.0, 0); mv.Reason == "interrupted_by_damage" {
				return map[string]any{"ok": false, "reason": "interrupted_by_damage", "pos": [3]int{bx, by, bz}, "hint": "走近挖掘点途中受到攻击，已中止。"}
			} else if mv.Reason == "interrupted_by_chat" {
				return map[string]any{"ok": false, "reason": "interrupted_by_chat", "pos": [3]int{bx, by, bz}, "hint": "走近挖掘点途中收到玩家/频道新消息，已暂停，请先查看并回应消息。"}
			}
		}
		if tb.isAdventure() {
			return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前处于冒险模式，无法破坏方块。"}
		}
		beforeInv := tb.World.InvSummary()
		preDrops := tb.snapshotItemDropIDs()
		dugName, reason := tb.digBlockAtWithObstructionClear(ctx, bx, by, bz)
		if reason != "" {
			px, py, pz = tb.World.Pos()
			d := math.Round(dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz)*10) / 10
			hint := "未能破坏该方块。"
			blockerVal := ""
			if strings.HasPrefix(reason, "protected_") {
				hint = protectionHint(reason)
			} else if reason == "out_of_reach" {
				hint = fmt.Sprintf("目标距离 %.1f 格（上限 4.5 格），请先走近或先挖脚下/表层方块。", d)
			} else if strings.HasPrefix(reason, "blocked_by_los") {
				blockerInfo := strings.TrimPrefix(reason, "blocked_by_los:")
				reason = "blocked_by_los"
				if blockerInfo != "" && blockerInfo != "blocked_by_los" {
					blockerVal = blockerInfo
					hint = fmt.Sprintf("视线被 %s 挡住，无法隔墙挖掘；请先挖开挡路方块或绕过去。", blockerInfo)
				} else {
					hint = "视线被实心方块挡住，无法隔墙挖掘；请先挖开表层或挡路方块。"
				}
			} else if reason == "immature_crop" {
				hint = "该作物尚未成熟（此时挖掉只返还种子、0 产出并浪费 20 分钟生长期）；严禁强拆青苗，也无需原地留守傻等，请直接推进其他任务或用骨粉催熟。"
			} else if reason == "unsafe_underfoot_dig" {
				hint = "禁止直挖脚下支撑方块（下方是悬崖/深洞/岩浆），请先移步到旁边实体地面再挖侧边方块！"
			} else if reason == "not_broken" {
				hint = "服务端未确认方块被破坏（可能被挡住、距离过远或工具不对），请不要假设已挖通。"
			}
			res := map[string]any{
				"ok":      false,
				"reason":  reason,
				"pos":     [3]int{bx, by, bz},
				"selfPos": [3]int{int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))},
				"dist":    d,
				"hint":    hint,
			}
			if blockerVal != "" {
				res["blocker"] = blockerVal
			}
			return res
		}
		// Batch mode skips per-block sleep & drop collection; batch caller collects once at the end.
		if isBatch, _ := args["_batch"].(bool); isBatch {
			out := map[string]any{"ok": true, "dug": dugName, "pos": [3]int{bx, by, bz}}
			if rev := tb.revealedNeighbors(bx, by, bz); len(rev) > 0 {
				out["revealed"] = rev
			}
			return out
		}
		// Give nearby drop 200ms to spawn; if inventory is critically full, ditch 1 lowest-weight surplus stack
		// (e.g. 3rd+ stack of stone/netherrack) so valuable mined drops aren't left behind.
		_, _, _ = tb.AutoDropLowestClutter(12.0)
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
		drops := tb.collectNearbyDrops(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 4.5, 3, preDrops)
		tb.syncInventoryNow()
		afterInv := tb.World.InvSummary()
		gained := map[string]int{}
		for k, v := range afterInv {
			if diff := v - beforeInv[k]; diff > 0 {
				gained[k] = diff
			}
		}
		out := map[string]any{"ok": true, "dug": dugName, "pos": [3]int{bx, by, bz}}
		if len(gained) > 0 {
			out["gained"] = gained
		} else {
			used := 0
			tb.World.Mu.RLock()
			for i := 9; i <= 44; i++ {
				if tb.World.Inv[i].Count > 0 && tb.World.Inv[i].Name != "" {
					used++
				}
			}
			tb.World.Mu.RUnlock()
			if used >= 36 {
				out["invFull"] = true
				out["lootHint"] = fmt.Sprintf("背包已满(36/36)，掉落物留在 (%d,%d,%d) 地上未捡起。", bx, by, bz)
			}
		}
		if len(drops) > 0 {
			out["drops"] = drops
		}
		if rev := tb.revealedNeighbors(bx, by, bz); len(rev) > 0 {
			out["revealed"] = rev
		}
		return out
	}

	kw := strings.ToLower(strArg(args, "block"))
	if kw == "" {
		return map[string]any{"ok": false, "reason": "missing_target", "hint": "请提供坐标或 block 关键词"}
	}
	maxCount := int(numArg(args, "count", 3))
	if maxCount < 1 {
		maxCount = 1
	} else if maxCount > 12 {
		maxCount = 12
	}

	cands := tb.findBlocksByKeyword(kw, 32, 24)
	// Filter out 3-minute failedBlocks blacklist, lava-adjacent blocks, underfoot support blocks (MC Rule #1),
	// and immature growing crops so dig(block="wheat") only harvests mature stalks!
	px0, py0, pz0 := tb.World.Pos()
	filtered := make([][3]int, 0, len(cands))
	skippedImmature := 0
	for _, p := range cands {
		if tb.IsBlockFailed(p[0], p[1], p[2]) {
			continue
		}
		if tb.hasAdjacentLava(p[0], p[1], p[2]) {
			continue
		}
		if isStandingSupport(px0, py0, pz0, p[0], p[1], p[2]) {
			continue
		}
		if blk := tb.World.GetBlockName(p[0], p[1], p[2]); isImmatureHarvestCrop(tb.World, p[0], p[1], p[2], blk) {
			skippedImmature++
			continue
		}
		filtered = append(filtered, p)
	}
	cands = filtered
	if len(cands) == 0 {
		if skippedImmature > 0 {
			return map[string]any{
				"ok":     false,
				"reason": "immature_crop",
				"hint":   fmt.Sprintf("附近 %d 株 %s 均在生长中尚未成熟（无需原地留守等待，可先去推进探险/建造任务，回来再收）。", skippedImmature, kw),
			}
		}
		return map[string]any{"ok": false, "reason": "none_dug", "hint": fmt.Sprintf("附近没找到安全可采集的 %s（已自动过滤岩浆邻接与近期不可达目标）。", kw)}
	}
	// Universal GOAP tool check BEFORE keyword digging (dig(block=...))!
	if bestTargetBlk := tb.pickHardestToolBlock(cands[:min(len(cands), maxCount)]); bestTargetBlk != "" {
		_, _ = tb.EnsureOptimalToolForTarget(ctx, bestTargetBlk, min(maxCount, len(cands)))
	}

	// Use GoalCompositeAny to move to the cheapest-to-reach candidate first (Baritone MineProcess).
	if len(cands) > 1 {
		px, py, pz := tb.World.Pos()
		nearestInReach := false
		for _, p := range cands {
			if dist3(float64(p[0])+0.5, float64(p[1])+0.5, float64(p[2])+0.5, px, py+1.62, pz) <= 4.4 {
				nearestInReach = true
				break
			}
		}
		if !nearestInReach {
			goals := make([]motion.Goal, 0, min(len(cands), 8))
			for i := 0; i < len(cands) && i < 8; i++ {
				goals = append(goals, motion.NewGoalLookAtBlock(cands[i][0], cands[i][1], cands[i][2], 3.8))
			}
			_ = tb.Ctrl.GotoGoal(ctx, motion.GoalCompositeAny{Goals: goals}, nil, 0, 12*time.Second)
			// Re-sort candidates around our new position so we mine the closest reachable vein first.
			npx, npy, npz := tb.World.Pos()
			sort.Slice(cands, func(i, j int) bool {
				di := dist3(float64(cands[i][0])+0.5, float64(cands[i][1])+0.5, float64(cands[i][2])+0.5, npx, npy+1.62, npz)
				dj := dist3(float64(cands[j][0])+0.5, float64(cands[j][1])+0.5, float64(cands[j][2])+0.5, npx, npy+1.62, npz)
				return di < dj
			})
		}
	}

	beforeInv := tb.World.InvSummary()
	preDrops := tb.snapshotItemDropIDs()
	startChat := tb.chatSeq()
	interruptedByChat := false
	dug := 0
	dugSinceCollect := 0
	summary := map[string]int{}
	lastReason := ""

	remaining := make([][3]int, len(cands))
	copy(remaining, cands)
	removeRem := func(idx int) {
		last := len(remaining) - 1
		remaining[idx] = remaining[last]
		remaining = remaining[:last]
	}

	pickNextDigCand := func(px, py, pz float64) (int, bool) {
		bestInReach := -1
		bestInReachDist := math.Inf(1)
		bestFar := -1
		bestFarDist := math.Inf(1)
		eyeY := py + 1.62
		for i, p := range remaining {
			d := dist3(float64(p[0])+0.5, float64(p[1])+0.5, float64(p[2])+0.5, px, eyeY, pz)
			// Baritone MineProcess rule: heavily prefer dry blocks over submerged/water-adjacent blocks
			// to avoid 5x-25x underwater mining slowdown whenever dry alternatives exist.
			waterPen := 0.0
			if tb.hasAdjacentWater(p[0], p[1], p[2]) {
				waterPen = 24.0
			}
			if d <= 4.4 {
				// Prefer blocks closest to eye level (clears reachable trunk/vein cleanly before walking away).
				score := math.Abs(float64(p[1])+0.5-eyeY)*0.5 + d + waterPen
				if score < bestInReachDist {
					bestInReachDist = score
					bestInReach = i
				}
			} else if d+waterPen < bestFarDist {
				bestFarDist = d + waterPen
				bestFar = i
			}
		}
		if bestInReach >= 0 {
			return bestInReach, true
		}
		return bestFar, false
	}

	for dug < maxCount && len(remaining) > 0 {
		if tb.chatSeq() != startChat {
			interruptedByChat = true
			lastReason = "interrupted_by_chat"
			break
		}
		px, py, pz := tb.World.Pos()
		idx, inReach := pickNextDigCand(px, py, pz)
		if idx < 0 {
			break
		}
		pos := remaining[idx]
		removeRem(idx)

		blk := tb.World.GetBlockName(pos[0], pos[1], pos[2])
		if world.IsAir(blk) || world.IsLiquid(blk) {
			continue
		}

		if !inReach {
			// Before leaving the current tree/vein (> 4.4m away), vacuum drops we just created here!
			if dugSinceCollect > 0 {
				select {
				case <-ctx.Done():
				case <-time.After(300 * time.Millisecond):
				}
				cpx, cpy, cpz := tb.World.Pos()
				_ = tb.collectNearbyDrops(ctx, cpx, cpy, cpz, 6.5, 6, preDrops)
				dugSinceCollect = 0
			}
			// Skip unreachable high canopy blocks (> 5 blocks above current feet) instead of pacing in circles.
			px, py, pz = tb.World.Pos()
			if float64(pos[1]) > py+5.2 {
				tb.MarkBlockFailed(pos[0], pos[1], pos[2])
				lastReason = "out_of_reach"
				continue
			}
			res := tb.Ctrl.GotoGoal(ctx, motion.NewGoalLookAtBlock(pos[0], pos[1], pos[2], 3.8), nil, 0, 5*time.Second)
			if res.Reason == "interrupted_by_damage" {
				lastReason = res.Reason
				break
			}
			if res.Reason == "interrupted_by_chat" || res.Reason == "interrupted_by_message" {
				interruptedByChat = true
				lastReason = res.Reason
				break
			}
			px, py, pz = tb.World.Pos()
			if dist3(float64(pos[0])+0.5, float64(pos[1])+0.5, float64(pos[2])+0.5, px, py+1.62, pz) > 4.5 {
				tb.MarkBlockFailed(pos[0], pos[1], pos[2])
				lastReason = "out_of_reach"
				continue
			}
		}
		if tb.isAdventure() {
			lastReason = "adventure_mode"
			break
		}
		dugName, reason := tb.digBlockAtWithObstructionClear(ctx, pos[0], pos[1], pos[2])
		if reason == "cancelled" {
			lastReason = reason
			break
		}
		if reason == "" {
			dug++
			dugSinceCollect++
			summary[dugName]++
		} else {
			tb.MarkBlockFailed(pos[0], pos[1], pos[2])
			lastReason = reason
		}
	}
	if dug == 0 {
		if interruptedByChat {
			return map[string]any{"ok": false, "reason": "interrupted_by_chat", "hint": "采集中途收到玩家/频道新消息，已暂停，请先查看并回应消息。"}
		}
		hint := fmt.Sprintf("附近找到 %d 个 %s 但未能成功采集（最后原因: %s）。", len(cands), kw, lastReason)
		if lastReason == "" {
			hint = fmt.Sprintf("附近没找到可采集的 %s。", kw)
		}
		return map[string]any{"ok": false, "reason": "none_dug", "last_reason": lastReason, "hint": hint}
	}
	select {
	case <-ctx.Done():
	case <-time.After(350 * time.Millisecond):
	}
	var drops []map[string]any
	if !interruptedByChat && lastReason != "interrupted_by_damage" {
		px, py, pz := tb.World.Pos()
		drops = tb.collectNearbyDrops(ctx, px, py, pz, 8.0, 8, preDrops)
	} else {
		drops = tb.nearbyDrops(8.0)
	}
	tb.syncInventoryNow()
	afterInv := tb.World.InvSummary()
	gained := map[string]int{}
	for k, v := range afterInv {
		if diff := v - beforeInv[k]; diff > 0 {
			gained[k] = diff
		}
	}
	out := map[string]any{"ok": true, "dug": dug, "broken": summary}
	if len(gained) > 0 {
		out["gained"] = gained
	}
	out["drops"] = drops
	if interruptedByChat {
		out["interrupted"] = "chat"
		out["hint"] = "收到玩家/频道新消息，已提前暂停剩余采集，请先查看并回应消息。"
	}
	return out
}

// parseBlockerSpec parses "oak_leaves@[-767,73,493]" returned by digBlockAt on blocked_by_los.
func parseBlockerSpec(spec string) (string, int, int, int, bool) {
	at := strings.Index(spec, "@[")
	if at <= 0 || !strings.HasSuffix(spec, "]") {
		return "", 0, 0, 0, false
	}
	name := spec[:at]
	var x, y, z int
	if n, err := fmt.Sscanf(spec[at+2:len(spec)-1], "%d,%d,%d", &x, &y, &z); err != nil || n != 3 {
		return "", 0, 0, 0, false
	}
	return name, x, y, z, true
}

// revealedNeighbors inspects the 6 orthogonal neighbors of a freshly dug block (0ms, 6 reads)
// and reports any non-filler blocks immediately exposed (ores, lava, water, chests, spawners, etc.).
func (tb *Toolbox) revealedNeighbors(bx, by, bz int) []spatial.NotableBlock {
	offsets := [6][3]int{{1, 0, 0}, {-1, 0, 0}, {0, 1, 0}, {0, -1, 0}, {0, 0, 1}, {0, 0, -1}}
	var rev []spatial.NotableBlock
	for _, d := range offsets {
		nx, ny, nz := bx+d[0], by+d[1], bz+d[2]
		b := tb.World.GetBlockName(nx, ny, nz)
		if spatial.IsBulkFillerBlock(b) {
			continue
		}
		rev = append(rev, spatial.NotableBlock{Block: b, Pos: [3]int{nx, ny, nz}})
	}
	return rev
}
