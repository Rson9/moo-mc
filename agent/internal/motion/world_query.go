package motion

import (
	"math"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// CollectWorldColliders returns exact 1:1 vanilla Minecraft VoxelShape colliders intersecting queryBB
// (doors, trapdoors, ladders, fence gates, 2-box directional stairs, top/bottom/double slabs, snow layers,
// carpets, and generated BlockProps shapes). Shared across physics, pathfinding, placement, and ballistics.
func CollectWorldColliders(w *world.World, queryBB AABB) []blockCollider {
	if w == nil {
		return nil
	}
	minX := int(math.Floor(queryBB.MinX))
	maxX := int(math.Floor(queryBB.MaxX))
	minY := int(math.Floor(queryBB.MinY)) - 1
	maxY := int(math.Floor(queryBB.MaxY))
	minZ := int(math.Floor(queryBB.MinZ))
	maxZ := int(math.Floor(queryBB.MaxZ))

	out := make([]blockCollider, 0, 16)
	for by := minY; by <= maxY; by++ {
		for bz := minZ; bz <= maxZ; bz++ {
			for bx := minX; bx <= maxX; bx++ {
				st := w.GetBlockState(bx, by, bz)
				if st == 0 {
					continue
				}
				name := proto.BlockNameByState(st)
				flags := proto.BlockFlagsByState(st)

				if world.IsAnyDoor(name) {
					out = append(out, blockCollider{
						bb: doorCollisionBox(bx, by, bz, st),
						bx: bx, by: by, bz: bz,
					})
					continue
				}
				if proto.BlockHasTag(name, proto.BlockTagTrapdoor) {
					out = append(out, blockCollider{
						bb: trapdoorCollisionBox(bx, by, bz, st),
						bx: bx, by: by, bz: bz,
					})
					continue
				}
				if name == "ladder" {
					out = append(out, blockCollider{
						bb: ladderCollisionBox(bx, by, bz, st),
						bx: bx, by: by, bz: bz,
					})
					continue
				}
				if world.IsFenceGate(name) {
					if bb, has := fenceGateCollisionBox(bx, by, bz, st); has {
						out = append(out, blockCollider{
							bb: bb,
							bx: bx, by: by, bz: bz,
						})
					}
					continue
				}
				if proto.BlockHasTag(name, proto.BlockTagStairs) {
					fx, fy, fz := float64(bx), float64(by), float64(bz)
					facing := (flags & proto.BlockFlagFacingMask) >> proto.BlockFlagFacingShift
					isTop := flags&proto.BlockFlagHalfTop != 0

					var baseMinY, baseMaxY, stepMinY, stepMaxY float64
					if isTop {
						baseMinY, baseMaxY = 0.5, 1.0
						stepMinY, stepMaxY = 0.0, 0.5
					} else {
						baseMinY, baseMaxY = 0.0, 0.5
						stepMinY, stepMaxY = 0.5, 1.0
					}
					out = append(out, blockCollider{
						bb: AABB{MinX: fx, MinY: fy + baseMinY, MaxX: fx + 1, MaxY: fy + baseMaxY, MinZ: fz, MaxZ: fz + 1},
						bx: bx, by: by, bz: bz,
					})
					sMinX, sMaxX, sMinZ, sMaxZ := fx, fx+1, fz, fz+1
					switch facing {
					case proto.FacingNorth:
						sMaxZ = fz + 0.5
					case proto.FacingSouth:
						sMinZ = fz + 0.5
					case proto.FacingWest:
						sMaxX = fx + 0.5
					case proto.FacingEast:
						sMinX = fx + 0.5
					}
					out = append(out, blockCollider{
						bb: AABB{MinX: sMinX, MinY: fy + stepMinY, MaxX: sMaxX, MaxY: fy + stepMaxY, MinZ: sMinZ, MaxZ: sMaxZ},
						bx: bx, by: by, bz: bz,
					})
					continue
				}

				bMinY, bMaxY, solid := blockCollisionBounds(name, flags)
				if !solid || bMaxY <= bMinY {
					continue
				}
				full := bMinY == 0 && bMaxY >= 1.0
				occluded := false
				if full {
					stAbove := w.GetBlockState(bx, by+1, bz)
					aMinY, aMaxY, aSolid := blockCollisionBounds(proto.BlockNameByState(stAbove), proto.BlockFlagsByState(stAbove))
					if aSolid && aMinY == 0 && aMaxY >= 1.0 {
						occluded = true
					}
				}
				out = append(out, blockCollider{
					bb: AABB{
						MinX: float64(bx),
						MinY: float64(by) + bMinY,
						MinZ: float64(bz),
						MaxX: float64(bx) + 1.0,
						MaxY: float64(by) + bMaxY,
						MaxZ: float64(bz) + 1.0,
					},
					bx:          bx,
					by:          by,
					bz:          bz,
					fullHeight:  full,
					topOccluded: occluded,
				})
			}
		}
	}
	return out
}

// PointHitsCollider reports whether 3D point (x, y, z) lies inside any solid vanilla VoxelShape collider in w.
func PointHitsCollider(w *world.World, x, y, z float64) (hit bool, blockName string, blockPos [3]int, col AABB) {
	if w == nil {
		return false, "", [3]int{}, AABB{}
	}
	probe := AABB{MinX: x - 1e-4, MinY: y - 1e-4, MinZ: z - 1e-4, MaxX: x + 1e-4, MaxY: y + 1e-4, MaxZ: z + 1e-4}
	for _, c := range CollectWorldColliders(w, probe) {
		if x >= c.bb.MinX && x <= c.bb.MaxX && y >= c.bb.MinY && y <= c.bb.MaxY && z >= c.bb.MinZ && z <= c.bb.MaxZ {
			nm := w.GetBlockName(c.bx, c.by, c.bz)
			if nm == "ladder" {
				// Projectiles and dropped items pass through ladders in vanilla MC (empty ProjectileCollisionShape).
				continue
			}
			return true, nm, [3]int{c.bx, c.by, c.bz}, c.bb
		}
	}
	return false, "", [3]int{}, AABB{}
}

// PlayerFitsAt checks whether the full 0.6x1.8 (or 0.6x1.5 sneaking) player AABB fits at (x, y, z)
// without intersecting any solid VoxelShape collider (ignoring ladders) or lethal hazard block.
func PlayerFitsAt(w *world.World, x, y, z float64, sneak bool) (ok bool, reason string) {
	if w == nil {
		return false, "world_nil"
	}
	bb := getPlayerBBHeight(Vec3{X: x, Y: y, Z: z}, sneak)
	bb.Contract(1e-3, 1e-3, 1e-3)
	for _, c := range CollectWorldColliders(w, bb) {
		if !bb.Intersects(c.bb) {
			continue
		}
		nm := w.GetBlockName(c.bx, c.by, c.bz)
		if nm == "ladder" {
			continue
		}
		return false, "suffocation:" + nm
	}
	minX, maxX := int(math.Floor(bb.MinX)), int(math.Floor(bb.MaxX))
	minY, maxY := int(math.Floor(bb.MinY-0.06)), int(math.Floor(bb.MaxY))
	minZ, maxZ := int(math.Floor(bb.MinZ)), int(math.Floor(bb.MaxZ))
	for by := minY; by <= maxY; by++ {
		for bz := minZ; bz <= maxZ; bz++ {
			for bx := minX; bx <= maxX; bx++ {
				nm := w.GetBlockName(bx, by, bz)
				if nm == "lava" || nm == "magma_block" || nm == "powder_snow" || world.IsDamageHazard(nm) {
					return false, "hazard:" + nm
				}
			}
		}
	}
	return true, ""
}

// MaxVerticalRiseAt computes the exact maximum upward vertical displacement (0..maxRise)
// that the player's 0.6x1.8 (or 0.6x1.5 sneaking) AABB at pos can rise before hitting any
// solid overhead VoxelShape collider (identical to moveEntity step-1 Y collision).
func MaxVerticalRiseAt(w *world.World, pos Vec3, maxRise float64, sneak bool) float64 {
	if w == nil || maxRise <= 0 {
		return 0
	}
	playerBB := getPlayerBBHeight(pos, sneak)
	playerBB.Contract(1e-4, 0, 1e-4)
	queryBB := playerBB.Clone()
	queryBB.Extend(0, maxRise, 0)
	dy := maxRise
	for _, c := range CollectWorldColliders(w, queryBB) {
		dy = c.bb.ComputeOffsetY(playerBB, dy)
	}
	if dy < 0 {
		return 0
	}
	return dy
}

// IsFrontBottomStairStep reports whether (bx, by, bz) is a non-inverted (half=bottom) stair block
// whose lower 0.5m tread faces incoming horizontal travel unit vector (ux, uz), allowing vanilla
// StepHeight (0.6m) to walk smoothly up 0.0 -> 0.5 -> 1.0 without jumping.
func IsFrontBottomStairStep(w *world.World, bx, by, bz int, ux, uz float64) bool {
	if w == nil {
		return false
	}
	st := w.GetBlockState(bx, by, bz)
	if st == 0 {
		return false
	}
	nm := proto.BlockNameByState(st)
	if !proto.BlockHasTag(nm, proto.BlockTagStairs) {
		return false
	}
	flags := proto.BlockFlagsByState(st)
	if flags&proto.BlockFlagHalfTop != 0 {
		return false
	}
	facing := (flags & proto.BlockFlagFacingMask) >> proto.BlockFlagFacingShift
	switch facing {
	case proto.FacingEast:
		return ux > 0.55 && math.Abs(uz) < 0.65
	case proto.FacingWest:
		return ux < -0.55 && math.Abs(uz) < 0.65
	case proto.FacingSouth:
		return uz > 0.55 && math.Abs(ux) < 0.65
	case proto.FacingNorth:
		return uz < -0.55 && math.Abs(ux) < 0.65
	}
	return false
}

// EntityHitbox constructs the exact 3D vanilla entity AABB using official MC 26.4.1 proto.EntityProps.
func EntityHitbox(e *world.Entity) AABB {
	if e == nil {
		return AABB{}
	}
	w, h := 0.6, 1.8
	if ep, ok := proto.EntityProps(e.TypeName); ok && ep.Width > 0 && ep.Height > 0 {
		w = float64(ep.Width)
		h = float64(ep.Height)
	} else {
		switch e.TypeName {
		case "shulker":
			w, h = 1.0, 1.0
		case "enderman":
			w, h = 0.6, 2.9
		case "spider":
			w, h = 1.4, 0.9
		case "cave_spider":
			w, h = 0.7, 0.5
		case "ghast":
			w, h = 4.0, 4.0
		case "chicken", "endermite", "silverfish":
			w, h = 0.4, 0.7
		}
	}
	hw := w * 0.5
	return AABB{
		MinX: e.X - hw,
		MinY: e.Y,
		MinZ: e.Z - hw,
		MaxX: e.X + hw,
		MaxY: e.Y + h,
		MaxZ: e.Z + hw,
	}
}

// EyeToAABB returns the exact vanilla Minecraft Euclidean distance from player eye (eyeX, eyeY, eyeZ)
// to box, plus an inset aim point (aimX, aimY, aimZ) guaranteed to point squarely inside the visible hitbox.
func EyeToAABB(eyeX, eyeY, eyeZ float64, box AABB) (dist, aimX, aimY, aimZ float64) {
	cx := clamp(box.MinX, eyeX, box.MaxX)
	cy := clamp(box.MinY, eyeY, box.MaxY)
	cz := clamp(box.MinZ, eyeZ, box.MaxZ)
	dx, dy, dz := cx-eyeX, cy-eyeY, cz-eyeZ
	dist = math.Sqrt(dx*dx + dy*dy + dz*dz)

	// Inset aim point slightly (up to 0.12m) toward hitbox center so raycast never skims a 0.000m face edge.
	midX := 0.5 * (box.MinX + box.MaxX)
	midY := 0.5 * (box.MinY + box.MaxY)
	midZ := 0.5 * (box.MinZ + box.MaxZ)
	aimX = cx + clamp(-0.12, midX-cx, 0.12)
	aimY = cy + clamp(-0.15, midY-cy, 0.15)
	aimZ = cz + clamp(-0.12, midZ-cz, 0.12)
	return dist, aimX, aimY, aimZ
}

// SimulateItemDrop3D simulates vanilla Player.drop(ItemStack, false) ItemEntity kinematics:
//   - Spawn: (px, py + eyeH - 0.30, pz)
//   - Velocity: (-sin(yaw)*cos(pitch)*0.3, -sin(pitch)*0.3 + 0.1, cos(yaw)*cos(pitch)*0.3)
//   - Gravity: 0.04/tick, Air drag: 0.98/tick, Ground friction: 0.588/tick
//
// Returns where the dropped item settles and whether it lands cleanly without falling into void/lava/water.
func SimulateItemDrop3D(w *world.World, px, py, pz, eyeH float64, yawDeg, pitchDeg float32) (land Vec3, safe bool) {
	yawRad := float64(yawDeg) * math.Pi / 180.0
	pitchRad := float64(pitchDeg) * math.Pi / 180.0
	vx := -math.Sin(yawRad) * math.Cos(pitchRad) * 0.3
	vy := -math.Sin(pitchRad)*0.3 + 0.1
	vz := math.Cos(yawRad) * math.Cos(pitchRad) * 0.3

	pos := Vec3{X: px, Y: py + eyeH - 0.30, Z: pz}
	if w == nil {
		return pos, false
	}
	onGround := false
	const itemHalfW = 0.125
	const itemH = 0.25

	for tick := 0; tick < 60; tick++ {
		bx, by, bz := int(math.Floor(pos.X)), int(math.Floor(pos.Y)), int(math.Floor(pos.Z))
		if pos.Y < -60 || !w.HasChunkAt(bx, bz) {
			return pos, false
		}
		blk := w.GetBlockName(bx, by, bz)
		below := w.GetBlockName(bx, by-1, bz)
		if blk == "lava" || blk == "fire" || blk == "cactus" || below == "lava" {
			return pos, false
		}
		if isWaterLike(blk) {
			return pos, false
		}

		itemBB := AABB{
			MinX: pos.X - itemHalfW, MinY: pos.Y, MinZ: pos.Z - itemHalfW,
			MaxX: pos.X + itemHalfW, MaxY: pos.Y + itemH, MaxZ: pos.Z + itemHalfW,
		}
		queryBB := itemBB.Clone()
		queryBB.Extend(vx, vy, vz)
		cols := CollectWorldColliders(w, queryBB)

		dy := computeOffsetYColliders(cols, itemBB, vy)
		itemBB.Offset(0, dy, 0)
		dx := vx
		for _, c := range cols {
			dx = c.bb.ComputeOffsetX(itemBB, dx)
		}
		itemBB.Offset(dx, 0, 0)
		dz := vz
		for _, c := range cols {
			dz = c.bb.ComputeOffsetZ(itemBB, dz)
		}
		itemBB.Offset(0, 0, dz)

		pos.X = itemBB.MinX + itemHalfW
		pos.Y = itemBB.MinY
		pos.Z = itemBB.MinZ + itemHalfW
		onGround = dy != vy && vy < 0
		if dx != vx {
			vx = 0
		}
		if dz != vz {
			vz = 0
		}
		if dy != vy {
			vy = 0
		}

		vy -= 0.04
		drag := 0.98
		if onGround {
			vx *= 0.588
			vz *= 0.588
			vy *= 0.98
			if math.Hypot(vx, vz) < 0.015 && tick >= 4 {
				return pos, true
			}
		} else {
			vx *= drag
			vy *= drag
			vz *= drag
		}
	}
	return pos, onGround
}
