package motion

import (
	"context"
	"math"
	"sync"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// Exact vanilla Minecraft / prismarine-physics constants.
const (
	PlayerHalfWidth     = 0.3   // player width = 0.6
	PlayerHeight        = 1.8   // player height = 1.8
	PlayerSneakHeight   = 1.5   // player sneaking height = 1.5 (1.5-block ceiling clearance)
	StepHeight          = 0.6   // max auto-step height (half-slabs, beds, etc.)
	WalkSpeed           = 0.215 // ~4.3 blocks/sec reference speed
	WaterSpeed          = 0.11
	Gravity             = 0.08 // blocks/tick^2
	AirDrag             = 0.98 // 1 - 0.02 vertical air drag
	JumpVel             = 0.42 // vanilla jump impulse
	PlayerSpeed         = 0.1  // base ground movement attribute
	SprintSpeed         = 0.3  // +30% sprint multiplier
	SneakSpeed          = 0.3
	NegligibleVelocity  = 0.003
	DefaultSlipperiness = 0.6
	AirborneInertia     = 0.91
	AirborneAccel       = 0.02
	WaterInertia        = 0.8
	LavaInertia         = 0.5
	LiquidAccel         = 0.02
	WaterGravity        = Gravity / 16.0 // MC 1.13+ proportionalLiquidGravity (0.005)
	LavaGravity         = Gravity / 4.0  // MC 1.13+ proportionalLiquidGravity (0.02)
	OutOfLiquidImpulse  = 0.3
	LadderMaxSpeed      = 0.15
	LadderClimbSpeed    = 0.2
	SoulSandSpeed       = 0.4
	HoneyBlockSpeed     = 0.4
	HoneyBlockJumpSpeed = 0.4
	AutoJumpCooldown    = 10
)

type Vec3 struct {
	X, Y, Z float64
}

// AABB is a 1:1 translation of prismarine-physics/lib/aabb.js.
type AABB struct {
	MinX, MinY, MinZ float64
	MaxX, MaxY, MaxZ float64
}

func (b AABB) Clone() AABB {
	return b
}

func (b *AABB) Extend(dx, dy, dz float64) *AABB {
	if dx < 0 {
		b.MinX += dx
	} else {
		b.MaxX += dx
	}
	if dy < 0 {
		b.MinY += dy
	} else {
		b.MaxY += dy
	}
	if dz < 0 {
		b.MinZ += dz
	} else {
		b.MaxZ += dz
	}
	return b
}

func (b *AABB) Contract(x, y, z float64) *AABB {
	b.MinX += x
	b.MinY += y
	b.MinZ += z
	b.MaxX -= x
	b.MaxY -= y
	b.MaxZ -= z
	return b
}

func (b *AABB) Expand(x, y, z float64) *AABB {
	b.MinX -= x
	b.MinY -= y
	b.MinZ -= z
	b.MaxX += x
	b.MaxY += y
	b.MaxZ += z
	return b
}

func (b *AABB) Offset(x, y, z float64) *AABB {
	b.MinX += x
	b.MinY += y
	b.MinZ += z
	b.MaxX += x
	b.MaxY += y
	b.MaxZ += z
	return b
}

// ComputeOffsetX computes the maximum X offset `other` can move without intersecting `b`.
func (b AABB) ComputeOffsetX(other AABB, offsetX float64) float64 {
	if other.MaxY > b.MinY && other.MinY < b.MaxY && other.MaxZ > b.MinZ && other.MinZ < b.MaxZ {
		if offsetX > 0.0 && other.MaxX <= b.MinX {
			offsetX = math.Min(b.MinX-other.MaxX, offsetX)
		} else if offsetX < 0.0 && other.MinX >= b.MaxX {
			offsetX = math.Max(b.MaxX-other.MinX, offsetX)
		}
	}
	return offsetX
}

// ComputeOffsetY computes the maximum Y offset `other` can move without intersecting `b`.
func (b AABB) ComputeOffsetY(other AABB, offsetY float64) float64 {
	if other.MaxX > b.MinX && other.MinX < b.MaxX && other.MaxZ > b.MinZ && other.MinZ < b.MaxZ {
		if offsetY > 0.0 && other.MaxY <= b.MinY {
			offsetY = math.Min(b.MinY-other.MaxY, offsetY)
		} else if offsetY < 0.0 && other.MinY >= b.MaxY {
			offsetY = math.Max(b.MaxY-other.MinY, offsetY)
		}
	}
	return offsetY
}

// ComputeOffsetZ computes the maximum Z offset `other` can move without intersecting `b`.
func (b AABB) ComputeOffsetZ(other AABB, offsetZ float64) float64 {
	if other.MaxX > b.MinX && other.MinX < b.MaxX && other.MaxY > b.MinY && other.MinY < b.MaxY {
		if offsetZ > 0.0 && other.MaxZ <= b.MinZ {
			offsetZ = math.Min(b.MinZ-other.MaxZ, offsetZ)
		} else if offsetZ < 0.0 && other.MinZ >= b.MaxZ {
			offsetZ = math.Max(b.MaxZ-other.MinZ, offsetZ)
		}
	}
	return offsetZ
}

func (b AABB) Intersects(other AABB) bool {
	return b.MinX < other.MaxX && b.MaxX > other.MinX &&
		b.MinY < other.MaxY && b.MaxY > other.MinY &&
		b.MinZ < other.MaxZ && b.MaxZ > other.MinZ
}

type blockCollider struct {
	bb          AABB
	bx, by, bz  int
	fullHeight  bool
	topOccluded bool
}

type controlInput struct {
	forward float64
	strafe  float64
	jump    bool
	sprint  bool
	sneak   bool
}

type Controller struct {
	client *proto.Client
	world  *world.World

	mu             sync.Mutex
	target         *Vec3
	blockOps       *BlockOps
	onTickReflex   func()
	forceSneak     bool
	lastSneakSent  bool
	lastSprintSent bool
	seq            int32
	tickNum        int64
	paused         bool
	tempPaused     bool
	inGotoWalk     bool
	frozen         bool
	sinkToFloor    bool
	lastSent       Vec3
	lastYaw        float32
	lastPit        float32
	lastOnGround   bool
	lastSeenTP     time.Time

	// Internal physics state (guarded by ctl.mu for race-free OnServerPosition / step access)
	isInWeb          bool
	jumpTicks        int
	jumpUntil        time.Time
	rocketBoostTicks int
}

func NewController(c *proto.Client, w *world.World) *Controller {
	return &Controller{
		client: c,
		world:  w,
	}
}

// SetSinkToFloor disables automatic idle water-treading so underwater mining can settle onto the
// seabed (onGround=true) and eliminate vanilla's 5x floating mining penalty.
func (ctl *Controller) SetSinkToFloor(sink bool) {
	if ctl == nil {
		return
	}
	ctl.mu.Lock()
	ctl.sinkToFloor = sink
	ctl.mu.Unlock()
}

func (ctl *Controller) NextSeq() int32 {
	ctl.mu.Lock()
	defer ctl.mu.Unlock()
	ctl.seq++
	return ctl.seq
}

func (ctl *Controller) SetTarget(t *Vec3) {
	ctl.mu.Lock()
	ctl.target = t
	ctl.mu.Unlock()
}

func (ctl *Controller) Stop() {
	ctl.SetTarget(nil)
}

func (ctl *Controller) SetBlockOps(ops *BlockOps) {
	ctl.mu.Lock()
	ctl.blockOps = ops
	ctl.mu.Unlock()
}

func (ctl *Controller) getBlockOps() *BlockOps {
	ctl.mu.Lock()
	defer ctl.mu.Unlock()
	return ctl.blockOps
}

func (ctl *Controller) SetTickReflex(fn func()) {
	ctl.mu.Lock()
	ctl.onTickReflex = fn
	ctl.mu.Unlock()
}

// PauseForTemporary suspends active Goto movement without cancelling it so a high-priority
// temporary reflex (e.g. eating, short shield block) can run safely and resume cleanly.
func (ctl *Controller) PauseForTemporary() {
	ctl.mu.Lock()
	ctl.tempPaused = true
	ctl.target = nil
	ctl.mu.Unlock()
}

// ResumeFromTemporary releases a temporary reflex pause so Goto resumes smoothly.
func (ctl *Controller) ResumeFromTemporary() {
	ctl.mu.Lock()
	ctl.tempPaused = false
	ctl.mu.Unlock()
}

// IsTempPaused reports whether Goto is currently paused for a temporary reflex.
func (ctl *Controller) IsTempPaused() bool {
	ctl.mu.Lock()
	defer ctl.mu.Unlock()
	return ctl.tempPaused
}

// SetInGotoWalk marks whether GotoGoal is actively walking between waypoints (false during dig/place/idle).
func (ctl *Controller) SetInGotoWalk(v bool) {
	ctl.mu.Lock()
	ctl.inGotoWalk = v
	ctl.mu.Unlock()
}

// IsInGotoWalk reports whether GotoGoal is actively walking between waypoints.
func (ctl *Controller) IsInGotoWalk() bool {
	ctl.mu.Lock()
	defer ctl.mu.Unlock()
	return ctl.inGotoWalk
}

// SafeToCancel reports whether the player is in a stable state (on ground, not mid-jump,
// not hanging over a steep drop or lava) where a temporary reflex can safely pause movement.
func (ctl *Controller) SafeToCancel() bool {
	ctl.world.Mu.RLock()
	onGround := ctl.world.OnGround
	px, py, pz := ctl.world.X, ctl.world.Y, ctl.world.Z
	vy := ctl.world.VY
	ctl.world.Mu.RUnlock()
	if !onGround || math.Abs(vy) > 0.15 {
		return false
	}
	return !ctl.isHangingOverDropOrLava(Vec3{X: px, Y: py, Z: pz})
}

func (ctl *Controller) isHangingOverDropOrLava(pos Vec3) bool {
	bx := int(math.Floor(pos.X))
	by := int(math.Floor(pos.Y))
	bz := int(math.Floor(pos.Z))
	// When standing on a partial-height block (stair lower step at y+0.5, bottom slab, carpet),
	// the supporting block is at (bx, by, bz), not (bx, by-1, bz).
	if pos.Y-float64(by) > 0.05 {
		atFeet := ctl.world.GetBlockName(bx, by, bz)
		if atFeet != "" && !world.IsPassable(atFeet) && atFeet != "lava" {
			return false
		}
	}
	below := ctl.world.GetBlockName(bx, by-1, bz)
	if below != "" && !world.IsPassable(below) && below != "lava" {
		return false
	}
	// Standing edge-over-air or edge-over-lava: check if drop >= 3 or lava within 3 blocks down.
	// Water and climbables (ladder/vine/scaffolding) are safe landings, never lethal cliffs.
	for d := 1; d <= 3; d++ {
		n := ctl.world.GetBlockName(bx, by-d, bz)
		if n == "lava" || proto.BlockHasTag(n, proto.BlockTagFire) {
			return true
		}
		if n == "water" || world.IsClimbable(n) || (n != "" && !world.IsPassable(n)) {
			return false
		}
	}
	return true
}

// isLethalDropColumn reports whether column (bx, bz) starting from feet block Y=by
// drops >= 4 blocks into open air/void or hits lava/fire before any safe solid/water/climbable floor.
func (ctl *Controller) isLethalDropColumn(bx, by, bz int) bool {
	if ctl.world == nil || !ctl.world.HasChunkAt(bx, bz) {
		return false
	}
	for d := 0; d <= 4; d++ {
		n := ctl.world.GetBlockName(bx, by-d, bz)
		if n == "lava" || proto.BlockHasTag(n, proto.BlockTagFire) {
			return true
		}
		if n == "water" || world.IsClimbable(n) || (n != "" && !world.IsPassable(n)) {
			return false
		}
	}
	return true
}

// canStandUpAt reports whether the player can stand at full 1.8m height at pos without colliding
// with a low 1.5m..1.79m ceiling (e.g. top slab, upside-down stair, open top trapdoor).
func (ctl *Controller) canStandUpAt(pos Vec3) bool {
	if ctl.world == nil {
		return true
	}
	upperBB := AABB{
		MinX: pos.X - PlayerHalfWidth + 1e-4,
		MinY: pos.Y + PlayerSneakHeight + 1e-4,
		MinZ: pos.Z - PlayerHalfWidth + 1e-4,
		MaxX: pos.X + PlayerHalfWidth - 1e-4,
		MaxY: pos.Y + PlayerHeight - 1e-4,
		MaxZ: pos.Z + PlayerHalfWidth - 1e-4,
	}
	upperHit := false
	for _, c := range ctl.getSurroundingColliders(upperBB) {
		if upperBB.Intersects(c.bb) {
			upperHit = true
			break
		}
	}
	if !upperHit {
		return true
	}
	lowerBB := getPlayerBBHeight(pos, true)
	lowerBB.Contract(1e-4, 1e-3, 1e-4)
	for _, c := range ctl.getSurroundingColliders(lowerBB) {
		if lowerBB.Intersects(c.bb) {
			// Inside a full suffocation block rather than crouching cleanly under a 1.5m ceiling.
			return true
		}
	}
	return false
}

// shouldAutoEdgeSneak reports whether edge-clamping sneak should engage automatically:
//   - always when idle and overhanging a drop/lava;
//   - while walking horizontally (not jumping or intentionally descending) along a 1-wide narrow
//     bridge over void/ravine/lava, or within 0.24m of a >=4-block cliff/void/lava edge.
func (ctl *Controller) shouldAutoEdgeSneak(pos Vec3, tgt *Vec3, jump, inWater, inLava, onGround bool) bool {
	if ctl.world == nil || inWater || inLava || !onGround || jump || ctl.isOnLadder(pos) {
		return false
	}
	if tgt == nil {
		return ctl.isHangingOverDropOrLava(pos)
	}
	if tgt.Y < pos.Y-0.25 {
		return false
	}
	bx := int(math.Floor(pos.X))
	by := int(math.Floor(pos.Y))
	bz := int(math.Floor(pos.Z))
	// Never clamp sneak when stepping onto an adjacent ladder/vine/scaffolding or water cell:
	// climbables and water have no full floor support collider, so maybeBackOffFromEdge would freeze dx/dz=0!
	tx, ty, tz := int(math.Floor(tgt.X)), int(math.Floor(tgt.Y)), int(math.Floor(tgt.Z))
	if world.IsClimbable(ctl.world.GetBlockName(tx, ty, tz)) ||
		world.IsClimbable(ctl.world.GetBlockName(tx, by, tz)) ||
		isWaterLike(ctl.world.GetBlockName(tx, ty, tz)) ||
		isWaterLike(ctl.world.GetBlockName(tx, by-1, tz)) {
		return false
	}
	if ctl.isHangingOverDropOrLava(pos) {
		return true
	}
	dropW := ctl.isLethalDropColumn(bx-1, by, bz)
	dropE := ctl.isLethalDropColumn(bx+1, by, bz)
	dropN := ctl.isLethalDropColumn(bx, by, bz-1)
	dropS := ctl.isLethalDropColumn(bx, by, bz+1)
	if (dropW && dropE) || (dropN && dropS) {
		return true
	}
	fx := pos.X - float64(bx)
	fz := pos.Z - float64(bz)
	const edgeMargin = 0.24
	return (fx < edgeMargin && dropW) ||
		(fx > 1.0-edgeMargin && dropE) ||
		(fz < edgeMargin && dropN) ||
		(fz > 1.0-edgeMargin && dropS)
}

// applyLavaGuard dampens/nudges velocity away from immediately adjacent lava edges (<0.25m)
// as long as the opposite side is safe solid footing (never pushes off a cliff or into other lava).
func (ctl *Controller) applyLavaGuard(pos Vec3, vel *Vec3, onGround bool) {
	if !onGround {
		return
	}
	bx := int(math.Floor(pos.X))
	by := int(math.Floor(pos.Y))
	bz := int(math.Floor(pos.Z))
	if ctl.world.GetBlockName(bx, by, bz) == "lava" {
		return
	}
	fx := pos.X - float64(bx)
	fz := pos.Z - float64(bz)
	isLavaAt := func(x, y, z int) bool {
		return ctl.world.GetBlockName(x, y, z) == "lava" || ctl.world.GetBlockName(x, y-1, z) == "lava"
	}
	safePushTo := func(nx, nz int) bool {
		if isLavaAt(nx, by, nz) {
			return false
		}
		// Ensure footing within 2 blocks down so we never shove off a cliff.
		for d := 1; d <= 2; d++ {
			n := ctl.world.GetBlockName(nx, by-d, nz)
			if n != "" && !world.IsPassable(n) && n != "lava" {
				return true
			}
		}
		return false
	}
	const margin = 0.25
	const nudge = 0.04
	if fx > 1.0-margin && isLavaAt(bx+1, by, bz) {
		if vel.X > 0 {
			vel.X = 0
		}
		if safePushTo(bx-1, bz) {
			vel.X -= nudge
		}
	}
	if fx < margin && isLavaAt(bx-1, by, bz) {
		if vel.X < 0 {
			vel.X = 0
		}
		if safePushTo(bx+1, bz) {
			vel.X += nudge
		}
	}
	if fz > 1.0-margin && isLavaAt(bx, by, bz+1) {
		if vel.Z > 0 {
			vel.Z = 0
		}
		if safePushTo(bx, bz-1) {
			vel.Z -= nudge
		}
	}
	if fz < margin && isLavaAt(bx, by, bz-1) {
		if vel.Z < 0 {
			vel.Z = 0
		}
		if safePushTo(bx, bz+1) {
			vel.Z += nudge
		}
	}
}

func (ctl *Controller) SetSneak(sneak bool) {
	ctl.mu.Lock()
	ctl.forceSneak = sneak
	ctl.mu.Unlock()
}

func (ctl *Controller) SetFrozen(f bool) {
	ctl.mu.Lock()
	ctl.frozen = f
	ctl.mu.Unlock()
}

// OnServerPosition synchronizes controller physics state after a server teleport/position packet.
func (ctl *Controller) OnServerPosition(x, y, z float64, yaw, pitch float32) {
	now := time.Now()
	ctl.world.Mu.Lock()
	ctl.world.PositionReady = true
	ctl.world.LastTeleportAt = now
	ctl.world.X, ctl.world.Y, ctl.world.Z = x, y, z
	ctl.world.VX, ctl.world.VY, ctl.world.VZ = 0, 0, 0
	ctl.world.Yaw, ctl.world.Pitch = yaw, pitch
	ctl.world.OnGround = false
	ctl.world.Mu.Unlock()

	ctl.mu.Lock()
	ctl.lastSeenTP = now
	ctl.lastSent = Vec3{X: x, Y: y, Z: z}
	ctl.lastYaw = yaw
	ctl.lastPit = pitch
	ctl.lastOnGround = false
	ctl.isInWeb = false
	ctl.jumpTicks = 0
	ctl.mu.Unlock()
}

// stepAngleDeg moves cur toward target by at most maxStep degrees along the shortest arc.
func stepAngleDeg(cur, target, maxStep float32) float32 {
	diff := float32(math.Mod(float64(target-cur)+540.0, 360.0) - 180.0)
	if diff > maxStep {
		return cur + maxStep
	}
	if diff < -maxStep {
		return cur - maxStep
	}
	return target
}

func (ctl *Controller) LookAt(tx, ty, tz float64) (float32, float32) {
	x, y, z := ctl.world.Pos()
	dx := tx - x
	dy := ty - (y + 1.62)
	dz := tz - z
	horiz := math.Hypot(dx, dz)
	targetYaw := float32(-math.Atan2(dx, dz) * 180.0 / math.Pi)
	targetPitch := float32(-math.Atan2(dy, horiz) * 180.0 / math.Pi)
	return ctl.LookAngles(targetYaw, targetPitch)
}

// LookAngles smoothly turns the player's head to the exact target yaw and pitch (degrees).
func (ctl *Controller) LookAngles(targetYaw, targetPitch float32) (float32, float32) {
	if targetPitch > 90 {
		targetPitch = 90
	} else if targetPitch < -90 {
		targetPitch = -90
	}

	// Smooth human-like head turn (~640 deg/s, max ~240ms) instead of 1-tick 180° whip-snap.
	const maxDegPerStep float32 = 32.0
	for i := 0; i < 6; i++ {
		ctl.world.Mu.Lock()
		curYaw, curPitch := ctl.world.Yaw, ctl.world.Pitch
		nextYaw := stepAngleDeg(curYaw, targetYaw, maxDegPerStep)
		nextPitch := stepAngleDeg(curPitch, targetPitch, maxDegPerStep)
		ctl.world.Yaw = nextYaw
		ctl.world.Pitch = nextPitch
		ctl.world.Mu.Unlock()

		yawDiff := math.Abs(math.Mod(float64(targetYaw-nextYaw)+540.0, 360.0) - 180.0)
		pitchDiff := math.Abs(float64(targetPitch - nextPitch))
		if yawDiff < 1.5 && pitchDiff < 1.5 {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}

	ctl.world.Mu.Lock()
	ctl.world.Yaw = targetYaw
	ctl.world.Pitch = targetPitch
	ctl.world.Mu.Unlock()

	// step() emits MovePlayerPosRot + ClientTickEnd on the next 50ms tick, preserving
	// MC 26.4.1's single-position-packet-per-tick invariant.
	return targetYaw, targetPitch
}

// LookAtFast snaps head orientation rapidly toward (tx, ty, tz) for responsive block placement & bridging.
func (ctl *Controller) LookAtFast(tx, ty, tz float64) (float32, float32) {
	x, y, z := ctl.world.Pos()
	dx := tx - x
	dy := ty - (y + 1.62)
	dz := tz - z
	horiz := math.Hypot(dx, dz)
	targetYaw := float32(-math.Atan2(dx, dz) * 180.0 / math.Pi)
	targetPitch := float32(-math.Atan2(dy, horiz) * 180.0 / math.Pi)
	return ctl.LookAnglesFast(targetYaw, targetPitch)
}

// LookAnglesFast turns head quickly (~75 deg / 15ms, max ~30ms) while still avoiding instant 180° snaps.
func (ctl *Controller) LookAnglesFast(targetYaw, targetPitch float32) (float32, float32) {
	if targetPitch > 90 {
		targetPitch = 90
	} else if targetPitch < -90 {
		targetPitch = -90
	}

	const maxDegPerStep float32 = 75.0
	for i := 0; i < 3; i++ {
		ctl.world.Mu.Lock()
		curYaw, curPitch := ctl.world.Yaw, ctl.world.Pitch
		nextYaw := stepAngleDeg(curYaw, targetYaw, maxDegPerStep)
		nextPitch := stepAngleDeg(curPitch, targetPitch, maxDegPerStep)
		ctl.world.Yaw = nextYaw
		ctl.world.Pitch = nextPitch
		ctl.world.Mu.Unlock()

		yawDiff := math.Abs(math.Mod(float64(targetYaw-nextYaw)+540.0, 360.0) - 180.0)
		pitchDiff := math.Abs(float64(targetPitch - nextPitch))
		if yawDiff < 2.0 && pitchDiff < 2.0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	ctl.world.Mu.Lock()
	ctl.world.Yaw = targetYaw
	ctl.world.Pitch = targetPitch
	ctl.world.Mu.Unlock()
	return targetYaw, targetPitch
}

// Run starts the 20 TPS physics and movement sync loop.
func (ctl *Controller) Run(ctx context.Context) {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ctl.step()
		}
	}
}

// Step advances the physics simulation by one 50ms Minecraft tick.
func (ctl *Controller) Step() {
	ctl.step()
}

// Jump triggers a single in-place vertical jump (used for vanilla pillar-up block placement).
func (ctl *Controller) Jump(dur time.Duration) {
	ctl.mu.Lock()
	ctl.target = nil
	ctl.jumpUntil = time.Now().Add(dur)
	ctl.mu.Unlock()
}

func getPlayerBB(pos Vec3) AABB {
	return getPlayerBBHeight(pos, false)
}

func getPlayerBBHeight(pos Vec3, sneak bool) AABB {
	h := PlayerHeight
	if sneak {
		h = PlayerSneakHeight
	}
	return AABB{
		MinX: pos.X - PlayerHalfWidth,
		MinY: pos.Y,
		MinZ: pos.Z - PlayerHalfWidth,
		MaxX: pos.X + PlayerHalfWidth,
		MaxY: pos.Y + h,
		MaxZ: pos.Z + PlayerHalfWidth,
	}
}

func setPositionToBB(bb AABB, pos *Vec3) {
	pos.X = bb.MinX + PlayerHalfWidth
	pos.Y = bb.MinY
	pos.Z = bb.MinZ + PlayerHalfWidth
}

// blockCollisionBounds returns the vertical collision bounds [minY, maxY] in block-local coordinates
// using MC 26.4.1 block state flags (top/bottom/double slabs, open/closed doors & trapdoors, stairs, snow layers)
// and generated vanilla VoxelShape bounds (proto.BlockProps) for all 1,311 blocks.
func blockCollisionBounds(name string, flags uint16) (minY, maxY float64, solid bool) {
	if proto.BlockHasTag(name, proto.BlockTagCarpet) {
		return 0, 0.0625, true
	}
	if name == "snow" {
		layers := int((flags & proto.BlockFlagSnowMask) >> proto.BlockFlagSnowShift)
		if layers <= 1 {
			return 0, 0, false
		}
		return 0, float64(layers-1) * 0.125, true
	}
	if world.IsAnyDoor(name) {
		if flags&proto.BlockFlagOpen != 0 {
			return 0, 0, false
		}
		return 0, 1.0, true
	}
	if world.IsFenceGate(name) {
		if flags&proto.BlockFlagOpen != 0 {
			return 0, 0, false
		}
		return 0, 1.5, true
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
	if proto.BlockHasTag(name, proto.BlockTagStairs) {
		return 0, 1.0, true
	}
	if proto.BlockHasTag(name, proto.BlockTagTrapdoor) {
		if flags&proto.BlockFlagOpen != 0 {
			return 0, 0, false
		}
		if flags&proto.BlockFlagHalfTop != 0 {
			return 0.8125, 1.0, true
		}
		return 0, 0.1875, true
	}
	if !world.IsSolid(name) {
		return 0, 0, false
	}
	if p, ok := proto.BlockProps(name); ok && p.HasCollision && !p.EmptyShape {
		return float64(p.MinY), float64(p.MaxY), true
	}
	return 0, 1.0, true
}

// doorCollisionBox returns the exact 1:1 vanilla Minecraft 3/16 (0.1875) slab AABB
// for both closed and open doors using facing, open, and hinge block state properties.
func doorCollisionBox(bx, by, bz int, st int32) AABB {
	const t = 3.0 / 16.0
	fx, fy, fz := float64(bx), float64(by), float64(bz)
	facing := proto.StateFacing(st)
	open := proto.IsStateOpen(st)
	hingeRight := proto.StateHinge(st) == "right"

	// Map (facing, open, hinge) to which edge of the 1x1 cell the 0.1875 leaf occupies:
	// "west"=[0,t], "east"=[1-t,1], "north"=[0,t], "south"=[1-t,1]
	edge := "south"
	if !open {
		switch facing {
		case "east":
			edge = "west"
		case "west":
			edge = "east"
		case "south":
			edge = "north"
		default: // north
			edge = "south"
		}
	} else {
		switch facing {
		case "east":
			if hingeRight {
				edge = "south"
			} else {
				edge = "north"
			}
		case "west":
			if hingeRight {
				edge = "north"
			} else {
				edge = "south"
			}
		case "south":
			if hingeRight {
				edge = "west"
			} else {
				edge = "east"
			}
		default: // north
			if hingeRight {
				edge = "east"
			} else {
				edge = "west"
			}
		}
	}
	switch edge {
	case "west":
		return AABB{MinX: fx, MinY: fy, MinZ: fz, MaxX: fx + t, MaxY: fy + 1, MaxZ: fz + 1}
	case "east":
		return AABB{MinX: fx + 1 - t, MinY: fy, MinZ: fz, MaxX: fx + 1, MaxY: fy + 1, MaxZ: fz + 1}
	case "north":
		return AABB{MinX: fx, MinY: fy, MinZ: fz, MaxX: fx + 1, MaxY: fy + 1, MaxZ: fz + t}
	default: // south
		return AABB{MinX: fx, MinY: fy, MinZ: fz + 1 - t, MaxX: fx + 1, MaxY: fy + 1, MaxZ: fz + 1}
	}
}

// trapdoorCollisionBox returns the exact 1:1 vanilla Minecraft 3/16 (0.1875) slab AABB
// for both closed (horizontal top/bottom) and open (vertical against facing-opposite edge) trapdoors.
func trapdoorCollisionBox(bx, by, bz int, st int32) AABB {
	const t = 3.0 / 16.0
	fx, fy, fz := float64(bx), float64(by), float64(bz)
	if !proto.IsStateOpen(st) {
		if proto.StateHalf(st) == "top" {
			return AABB{MinX: fx, MinY: fy + 1 - t, MinZ: fz, MaxX: fx + 1, MaxY: fy + 1, MaxZ: fz + 1}
		}
		return AABB{MinX: fx, MinY: fy, MinZ: fz, MaxX: fx + 1, MaxY: fy + t, MaxZ: fz + 1}
	}
	switch proto.StateFacing(st) {
	case "east":
		return AABB{MinX: fx, MinY: fy, MinZ: fz, MaxX: fx + t, MaxY: fy + 1, MaxZ: fz + 1}
	case "west":
		return AABB{MinX: fx + 1 - t, MinY: fy, MinZ: fz, MaxX: fx + 1, MaxY: fy + 1, MaxZ: fz + 1}
	case "south":
		return AABB{MinX: fx, MinY: fy, MinZ: fz, MaxX: fx + 1, MaxY: fy + 1, MaxZ: fz + t}
	default: // north
		return AABB{MinX: fx, MinY: fy, MinZ: fz + 1 - t, MaxX: fx + 1, MaxY: fy + 1, MaxZ: fz + 1}
	}
}

// ladderCollisionBox returns the exact 1:1 vanilla Minecraft 3/16 (0.1875) LadderBlock VoxelShape
// attached to the wall opposite its facing so client & MC 26.4.1 server ladder collisions agree 1:1.
func ladderCollisionBox(bx, by, bz int, st int32) AABB {
	const t = 3.0 / 16.0
	fx, fy, fz := float64(bx), float64(by), float64(bz)
	switch proto.StateFacing(st) {
	case "east":
		return AABB{MinX: fx, MinY: fy, MinZ: fz, MaxX: fx + t, MaxY: fy + 1, MaxZ: fz + 1}
	case "west":
		return AABB{MinX: fx + 1 - t, MinY: fy, MinZ: fz, MaxX: fx + 1, MaxY: fy + 1, MaxZ: fz + 1}
	case "south":
		return AABB{MinX: fx, MinY: fy, MinZ: fz, MaxX: fx + 1, MaxY: fy + 1, MaxZ: fz + t}
	default: // north
		return AABB{MinX: fx, MinY: fy, MinZ: fz + 1 - t, MaxX: fx + 1, MaxY: fy + 1, MaxZ: fz + 1}
	}
}

// fenceGateCollisionBox returns the exact 1:1 vanilla Minecraft collision box for fence gates:
// empty when open, and a centered 0.25-thick, 1.5-tall barrier when closed.
func fenceGateCollisionBox(bx, by, bz int, st int32) (AABB, bool) {
	if proto.IsStateOpen(st) {
		return AABB{}, false
	}
	fx, fy, fz := float64(bx), float64(by), float64(bz)
	switch proto.StateFacing(st) {
	case "east", "west":
		return AABB{MinX: fx + 0.375, MinY: fy, MinZ: fz, MaxX: fx + 0.625, MaxY: fy + 1.5, MaxZ: fz + 1}, true
	default: // north, south
		return AABB{MinX: fx, MinY: fy, MinZ: fz + 0.375, MaxX: fx + 1, MaxY: fy + 1.5, MaxZ: fz + 0.625}, true
	}
}

// doorClearCenterOffset returns the XZ offset from block center (+0.5, +0.5) to the true geometric
// center of the 0.8125-wide clear opening of an open door or open trapdoor (+0.09375 away from the leaf).
func doorClearCenterOffset(st int32) (float64, float64) {
	name := proto.BlockNameByState(st)
	if !proto.IsStateOpen(st) {
		return 0, 0
	}
	var bb AABB
	if world.IsAnyDoor(name) {
		bb = doorCollisionBox(0, 0, 0, st)
	} else if proto.BlockHasTag(name, proto.BlockTagTrapdoor) {
		bb = trapdoorCollisionBox(0, 0, 0, st)
	} else {
		return 0, 0
	}
	const shift = 3.0 / 32.0 // half of 3/16 = 0.09375
	if bb.MaxX <= 0.25 {
		return +shift, 0 // leaf on west edge -> shift east
	}
	if bb.MinX >= 0.75 {
		return -shift, 0 // leaf on east edge -> shift west
	}
	if bb.MaxZ <= 0.25 {
		return 0, +shift // leaf on north edge -> shift south
	}
	if bb.MinZ >= 0.75 {
		return 0, -shift // leaf on south edge -> shift north
	}
	return 0, 0
}

// blockCollisionHeight returns the top collision height of a block (state-less helper for pathfinder/tests).
func blockCollisionHeightState(st int32) float64 {
	name := proto.BlockNameByState(st)
	flags := proto.BlockFlagsByState(st)
	_, maxY, solid := blockCollisionBounds(name, flags)
	if !solid {
		return 0
	}
	return maxY
}

func blockCollisionHeight(name string) float64 {
	_, maxY, solid := blockCollisionBounds(name, 0)
	if !solid {
		return 0
	}
	return maxY
}

func blockSlipperiness(name string) float64 {
	if p, ok := proto.BlockProps(name); ok && p.Friction > 0 {
		return float64(p.Friction)
	}
	return DefaultSlipperiness
}

func isWaterLike(name string) bool {
	return name == "water" || name == "bubble_column" ||
		name == "seagrass" || name == "tall_seagrass" ||
		name == "kelp" || name == "kelp_plant"
}

func (ctl *Controller) getSurroundingColliders(queryBB AABB) []blockCollider {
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
				st := ctl.world.GetBlockState(bx, by, bz)
				name := proto.BlockNameByState(st)
				flags := proto.BlockFlagsByState(st)

				// Exact 1:1 vanilla Minecraft collision shapes for openable thin-slab blocks:
				// doors (0.1875 thick, open & closed via facing+open+hinge), trapdoors (0.1875 horizontal/vertical),
				// and fence gates (0.25 centered barrier when closed, empty when open).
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

				// Exact 2-box vanilla Minecraft / prismarine-physics collision shape for stairs:
				// Box 1: full 0.5-thick base slab; Box 2: 0.5-deep step on the facing side.
				// This lets the player smoothly auto-step 0.0 -> 0.5 -> 1.0 without jumping or server rubberband.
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
						bb: AABB{MinX: fx, MinY: fy + baseMinY, MinZ: fz, MaxX: fx + 1, MaxY: fy + baseMaxY, MaxZ: fz + 1},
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
						bb: AABB{MinX: sMinX, MinY: fy + stepMinY, MinZ: sMinZ, MaxX: sMaxX, MaxY: fy + stepMaxY, MaxZ: sMaxZ},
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
					stAbove := ctl.world.GetBlockState(bx, by+1, bz)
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

func computeOffsetYColliders(colliders []blockCollider, other AABB, offsetY float64) float64 {
	for _, c := range colliders {
		// Never land on an internal top face completely occluded by a solid full block directly above it
		// (prevents mid-air floating when spawned slightly embedded in a vertical wall seam).
		if offsetY < 0 && c.topOccluded && other.MinY >= c.bb.MaxY {
			continue
		}
		offsetY = c.bb.ComputeOffsetY(other, offsetY)
	}
	return offsetY
}

// pushOutOfBlocks mimics vanilla Entity.moveTowardsClosestSpace when spawned inside a block seam
// (e.g. /tp to integer boundary x=260.0 adjacent to a solid wall at x=259), respecting 1.5m crouch height.
func (ctl *Controller) pushOutOfBlocks(pos *Vec3, sneak bool) {
	pBB := getPlayerBBHeight(*pos, sneak)
	// Shrink slightly in Y so standing on a floor never triggers horizontal push.
	checkBB := pBB.Clone()
	checkBB.Contract(0, 0.01, 0)
	colliders := ctl.getSurroundingColliders(checkBB)

	bestAxis := -1 // 0:-X, 1:+X, 2:-Z, 3:+Z
	bestPush := 0.36

	for _, c := range colliders {
		if !checkBB.Intersects(c.bb) {
			continue
		}
		// Compute minimal horizontal push to exit this block into an open neighbor.
		candidates := [4]struct {
			axis int
			dist float64
			nx   int
			nz   int
		}{
			{0, pBB.MaxX - c.bb.MinX, c.bx - 1, c.bz},
			{1, c.bb.MaxX - pBB.MinX, c.bx + 1, c.bz},
			{2, pBB.MaxZ - c.bb.MinZ, c.bx, c.bz - 1},
			{3, c.bb.MaxZ - pBB.MinZ, c.bx, c.bz + 1},
		}
		for _, cand := range candidates {
			if cand.dist <= 0 || cand.dist >= bestPush {
				continue
			}
			// Check that the target neighbor column is clear at block's Y.
			if blockCollisionHeight(ctl.world.GetBlockName(cand.nx, c.by, cand.nz)) == 0 {
				bestPush = cand.dist
				bestAxis = cand.axis
			}
		}
	}

	if bestAxis >= 0 {
		const eps = 0.001
		switch bestAxis {
		case 0:
			pos.X -= bestPush + eps
		case 1:
			pos.X += bestPush + eps
		case 2:
			pos.Z -= bestPush + eps
		case 3:
			pos.Z += bestPush + eps
		}
	}
}

func (ctl *Controller) isInWaterBB(bb AABB) bool {
	minX := int(math.Floor(bb.MinX))
	maxX := int(math.Floor(bb.MaxX))
	minY := int(math.Floor(bb.MinY))
	maxY := int(math.Floor(bb.MaxY))
	minZ := int(math.Floor(bb.MinZ))
	maxZ := int(math.Floor(bb.MaxZ))
	for by := minY; by <= maxY; by++ {
		for bz := minZ; bz <= maxZ; bz++ {
			for bx := minX; bx <= maxX; bx++ {
				st := ctl.world.GetBlockState(bx, by, bz)
				if isWaterLike(proto.BlockNameByState(st)) || proto.BlockFlagsByState(st)&proto.BlockFlagWaterlogged != 0 {
					return true
				}
			}
		}
	}
	return false
}

func (ctl *Controller) isInLavaBB(bb AABB) bool {
	minX := int(math.Floor(bb.MinX))
	maxX := int(math.Floor(bb.MaxX))
	minY := int(math.Floor(bb.MinY))
	maxY := int(math.Floor(bb.MaxY))
	minZ := int(math.Floor(bb.MinZ))
	maxZ := int(math.Floor(bb.MaxZ))
	for by := minY; by <= maxY; by++ {
		for bz := minZ; bz <= maxZ; bz++ {
			for bx := minX; bx <= maxX; bx++ {
				if ctl.world.GetBlockName(bx, by, bz) == "lava" {
					return true
				}
			}
		}
	}
	return false
}

func (ctl *Controller) doesNotCollide(pos Vec3) bool {
	pBB := getPlayerBB(pos)
	for _, c := range ctl.getSurroundingColliders(pBB) {
		if pBB.Intersects(c.bb) {
			return false
		}
	}
	return !ctl.isInWaterBB(pBB)
}

func (ctl *Controller) isOnLadder(pos Vec3) bool {
	return world.IsClimbable(ctl.world.GetBlockName(
		int(math.Floor(pos.X)),
		int(math.Floor(pos.Y)),
		int(math.Floor(pos.Z)),
	))
}

func applyHeading(vel *Vec3, yawDeg float32, strafe, forward, multiplier float64) {
	speed := math.Hypot(strafe, forward)
	if speed < 0.01 {
		return
	}
	if speed < 1.0 {
		speed = 1.0
	}
	scale := multiplier / speed
	strafe *= scale
	forward *= scale

	// MC protocol yawDeg: 0=+Z (South), -90=+X (East), 90=-X (West), 180=-Z (North).
	yawRad := float64(yawDeg) * math.Pi / 180.0
	sinYaw := math.Sin(yawRad)
	cosYaw := math.Cos(yawRad)

	vel.X += strafe*cosYaw - forward*sinYaw
	vel.Z += forward*cosYaw + strafe*sinYaw
}

func clamp(lo, v, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// hasSupportBelow reports whether playerBB shifted down by StepHeight intersects any solid block collider.
func (ctl *Controller) hasSupportBelow(bb AABB) bool {
	probe := bb.Clone()
	probe.Offset(0, -StepHeight, 0)
	for _, c := range ctl.getSurroundingColliders(probe) {
		if probe.Intersects(c.bb) {
			return true
		}
	}
	return false
}

// maybeBackOffFromEdge mirrors vanilla Player.maybeBackOffFromEdge:
// when sneaking on ground, clamps dx/dz in 0.05-block increments so the player never slides off a ledge.
func (ctl *Controller) maybeBackOffFromEdge(playerBB AABB, dx, dz float64) (float64, float64) {
	const step = 0.05
	shrink := func(v float64) float64 {
		if v < step && v >= -step {
			return 0
		}
		if v > 0 {
			return v - step
		}
		return v + step
	}
	for dx != 0 {
		test := playerBB.Clone()
		test.Offset(dx, 0, 0)
		if ctl.hasSupportBelow(test) {
			break
		}
		dx = shrink(dx)
	}
	for dz != 0 {
		test := playerBB.Clone()
		test.Offset(0, 0, dz)
		if ctl.hasSupportBelow(test) {
			break
		}
		dz = shrink(dz)
	}
	for dx != 0 && dz != 0 {
		test := playerBB.Clone()
		test.Offset(dx, 0, dz)
		if ctl.hasSupportBelow(test) {
			break
		}
		dx = shrink(dx)
		dz = shrink(dz)
	}
	return dx, dz
}

// moveEntity is a 1:1 translation of prismarine-physics moveEntity with Y -> X -> Z swept AABB
// collision resolution, vanilla sneak cliff-edge clamping, and stepHeight = 0.6 auto-stepping.
func (ctl *Controller) moveEntity(pos, vel *Vec3, dx, dy, dz float64, onGround *bool, sneak bool) (horizColl, vertColl bool) {
	ctl.mu.Lock()
	inWeb := ctl.isInWeb
	if inWeb {
		ctl.isInWeb = false
	}
	ctl.mu.Unlock()
	if inWeb {
		dx *= 0.25
		dy *= 0.05
		dz *= 0.25
		vel.X, vel.Y, vel.Z = 0, 0, 0
	}

	playerBB := getPlayerBBHeight(*pos, sneak)
	if sneak && *onGround && dy <= 0 && (dx != 0 || dz != 0) {
		dx, dz = ctl.maybeBackOffFromEdge(playerBB, dx, dz)
	}

	oldVelX := dx
	oldVelY := dy
	oldVelZ := dz

	queryBB := playerBB.Clone()
	queryBB.Extend(dx, dy, dz)
	colliders := ctl.getSurroundingColliders(queryBB)
	oldBB := playerBB.Clone()

	// 1. Resolve Y first (exact vanilla Entity.collide order)
	dy = computeOffsetYColliders(colliders, playerBB, dy)
	playerBB.Offset(0, dy, 0)

	// 2. Resolve X second
	for _, c := range colliders {
		dx = c.bb.ComputeOffsetX(playerBB, dx)
	}
	playerBB.Offset(dx, 0, 0)

	// 3. Resolve Z third
	for _, c := range colliders {
		dz = c.bb.ComputeOffsetZ(playerBB, dz)
	}
	playerBB.Offset(0, 0, dz)

	// 4. Step on block if height <= StepHeight (0.6)
	if StepHeight > 0 &&
		(*onGround || (dy != oldVelY && oldVelY < 0)) &&
		(dx != oldVelX || dz != oldVelZ) {
		oldVelXCol := dx
		oldVelYCol := dy
		oldVelZCol := dz
		oldBBCol := playerBB.Clone()

		stepDY := StepHeight
		stepQuery := oldBB.Clone()
		stepQuery.Extend(oldVelX, stepDY, oldVelZ)
		stepColliders := ctl.getSurroundingColliders(stepQuery)

		bb1 := oldBB.Clone()
		bb2 := oldBB.Clone()
		bbXZ := bb1.Clone()
		bbXZ.Extend(dx, 0, dz)

		dy1 := stepDY
		dy2 := stepDY
		for _, c := range stepColliders {
			dy1 = c.bb.ComputeOffsetY(bbXZ, dy1)
			dy2 = c.bb.ComputeOffsetY(bb2, dy2)
		}
		bb1.Offset(0, dy1, 0)
		bb2.Offset(0, dy2, 0)

		dx1 := oldVelX
		dx2 := oldVelX
		for _, c := range stepColliders {
			dx1 = c.bb.ComputeOffsetX(bb1, dx1)
			dx2 = c.bb.ComputeOffsetX(bb2, dx2)
		}
		bb1.Offset(dx1, 0, 0)
		bb2.Offset(dx2, 0, 0)

		dz1 := oldVelZ
		dz2 := oldVelZ
		for _, c := range stepColliders {
			dz1 = c.bb.ComputeOffsetZ(bb1, dz1)
			dz2 = c.bb.ComputeOffsetZ(bb2, dz2)
		}
		bb1.Offset(0, 0, dz1)
		bb2.Offset(0, 0, dz2)

		norm1 := dx1*dx1 + dz1*dz1
		norm2 := dx2*dx2 + dz2*dz2

		if norm1 > norm2 {
			dx = dx1
			dy = -dy1
			dz = dz1
			playerBB = bb1
		} else {
			dx = dx2
			dy = -dy2
			dz = dz2
			playerBB = bb2
		}

		dy = computeOffsetYColliders(stepColliders, playerBB, dy)
		playerBB.Offset(0, dy, 0)

		if oldVelXCol*oldVelXCol+oldVelZCol*oldVelZCol >= dx*dx+dz*dz {
			dx = oldVelXCol
			dy = oldVelYCol
			dz = oldVelZCol
			playerBB = oldBBCol
		}
	}

	// Update position and collision flags
	setPositionToBB(playerBB, pos)
	horizColl = dx != oldVelX || dz != oldVelZ
	vertColl = dy != oldVelY
	*onGround = vertColl && oldVelY < 0

	blockAtFeet := ctl.world.GetBlockName(
		int(math.Floor(pos.X)),
		int(math.Floor(pos.Y-0.2)),
		int(math.Floor(pos.Z)),
	)

	if dx != oldVelX {
		vel.X = 0
	}
	if dz != oldVelZ {
		vel.Z = 0
	}
	if dy != oldVelY {
		if blockAtFeet == "slime_block" && !sneak {
			vel.Y = -vel.Y
		} else {
			vel.Y = 0
		}
	}

	// Apply block collisions (cobweb, soul_sand, honey_block)
	innerBB := playerBB.Clone()
	innerBB.Contract(0.001, 0.001, 0.001)
	minX := int(math.Floor(innerBB.MinX))
	maxX := int(math.Floor(innerBB.MaxX))
	minY := int(math.Floor(innerBB.MinY))
	maxY := int(math.Floor(innerBB.MaxY))
	minZ := int(math.Floor(innerBB.MinZ))
	maxZ := int(math.Floor(innerBB.MaxZ))
	foundWeb := false
	for by := minY; by <= maxY; by++ {
		for bz := minZ; bz <= maxZ; bz++ {
			for bx := minX; bx <= maxX; bx++ {
				if ctl.world.GetBlockName(bx, by, bz) == "cobweb" {
					foundWeb = true
				}
			}
		}
	}
	if foundWeb {
		ctl.mu.Lock()
		ctl.isInWeb = true
		ctl.mu.Unlock()
	}

	// MC 1.15+ velocityBlocksOnTop (driven by MC 26.4.1 BlockRuntimeProps.SpeedFactor)
	blockBelow := ctl.world.GetBlockName(
		int(math.Floor(pos.X)),
		int(math.Floor(math.Floor(pos.Y)-0.5)),
		int(math.Floor(pos.Z)),
	)
	if bp, ok := proto.BlockProps(blockBelow); ok && bp.SpeedFactor > 0 && bp.SpeedFactor < 0.999 {
		if blockBelow != "soul_sand" || ctl.world.BootEnchantLevel("soul_speed") == 0 {
			vel.X *= float64(bp.SpeedFactor)
			vel.Z *= float64(bp.SpeedFactor)
		}
	}

	return horizColl, vertColl
}

func (ctl *Controller) step() {
	ctl.mu.Lock()
	tgt := ctl.target
	frozen := ctl.frozen
	ctl.tickNum++
	tick := ctl.tickNum
	lastSeenTP := ctl.lastSeenTP
	ctl.mu.Unlock()

	if frozen {
		return
	}

	ctl.world.Mu.Lock()
	ready := ctl.world.PositionReady
	lastTP := ctl.world.LastTeleportAt
	pos := Vec3{X: ctl.world.X, Y: ctl.world.Y, Z: ctl.world.Z}
	vel := Vec3{X: ctl.world.VX, Y: ctl.world.VY, Z: ctl.world.VZ}
	yaw, pitch := ctl.world.Yaw, ctl.world.Pitch
	onGround := ctl.world.OnGround
	wasSneaking := ctl.world.Sneaking
	ctl.world.Mu.Unlock()
	// Respect PositionReady, 120ms teleport cooldown, and loaded chunks for all 4 AABB corners.
	if !ready || (!lastTP.IsZero() && time.Since(lastTP) < 120*time.Millisecond) {
		return
	}
	pBBCheck := getPlayerBB(pos)
	if !ctl.world.HasChunkAt(int(math.Floor(pBBCheck.MinX)), int(math.Floor(pBBCheck.MinZ))) ||
		!ctl.world.HasChunkAt(int(math.Floor(pBBCheck.MaxX)), int(math.Floor(pBBCheck.MinZ))) ||
		!ctl.world.HasChunkAt(int(math.Floor(pBBCheck.MinX)), int(math.Floor(pBBCheck.MaxZ))) ||
		!ctl.world.HasChunkAt(int(math.Floor(pBBCheck.MaxX)), int(math.Floor(pBBCheck.MaxZ))) {
		return
	}

	// Detect server teleport updates written directly to World.
	if !lastTP.Equal(lastSeenTP) {
		vel.X, vel.Z = 0, 0
		ctl.mu.Lock()
		ctl.isInWeb = false
		ctl.jumpTicks = 0
		ctl.rocketBoostTicks = 0
		ctl.lastSeenTP = lastTP
		ctl.lastSent = pos
		ctl.lastYaw = yaw
		ctl.lastPit = pitch
		ctl.mu.Unlock()
	}

	// Anti-stuck: if spawned inside a block seam (e.g. x=260.0 next to wall at x=259), push out cleanly.
	ctl.mu.Lock()
	forceSneakEarly := ctl.forceSneak
	ctl.mu.Unlock()
	ctl.pushOutOfBlocks(&pos, wasSneaking || forceSneakEarly || !ctl.canStandUpAt(pos))

	// Liquid detection (exact prismarine-physics AABB contractions)
	waterBB := getPlayerBB(pos)
	waterBB.Contract(0.001, 0.401, 0.001)
	lavaBB := getPlayerBB(pos)
	lavaBB.Contract(0.1, 0.4, 0.1)
	inWater := ctl.isInWaterBB(waterBB)
	inLava := ctl.isInLavaBB(lavaBB)
	onClimb := ctl.isOnLadder(pos)

	// Negligible velocity cutoff
	if math.Abs(vel.X) < NegligibleVelocity {
		vel.X = 0
	}
	if math.Abs(vel.Y) < NegligibleVelocity {
		vel.Y = 0
	}
	if math.Abs(vel.Z) < NegligibleVelocity {
		vel.Z = 0
	}

	// Vehicle / Boat / Mount steering: when riding an entity, send C2SPlayPlayerInput
	// directional bits (+ C2SPlayPaddleBoat for boats) instead of on-foot walking physics.
	ctl.world.Mu.RLock()
	ridingID := ctl.world.RidingID
	var ridingType string
	if ridingID != 0 {
		if re, ok := ctl.world.Entities[ridingID]; ok && re != nil {
			ridingType = re.TypeName
		}
	}
	ctl.world.Mu.RUnlock()
	if ridingID != 0 && ctl.client != nil {
		ctl.mu.Lock()
		wantDismount := ctl.forceSneak
		ctl.mu.Unlock()
		var inFlags byte
		if wantDismount {
			inFlags |= 0x20 // shift/dismount
		}
		paddleL, paddleR := false, false
		if !wantDismount && tgt != nil {
			dx, dz := tgt.X-pos.X, tgt.Z-pos.Z
			if math.Hypot(dx, dz) > 0.8 {
				desiredYaw := float32(-math.Atan2(dx, dz) * 180.0 / math.Pi)
				yaw = stepAngleDeg(yaw, desiredYaw, 20.0)
				inFlags |= 0x01 // forward
				paddleL, paddleR = true, true
			}
		}
		_ = ctl.client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(inFlags)))
		if proto.EntityHasTag(ridingType, proto.EntityTagBoat) || proto.ItemHasTag(ridingType, proto.ItemTagBoat) {
			_ = ctl.client.WritePacket(pk.Marshal(proto.C2SPlayPaddleBoat, pk.Boolean(paddleL), pk.Boolean(paddleR)))
		}
		ctl.world.Mu.Lock()
		ctl.world.Yaw = yaw
		ctl.world.Mu.Unlock()
		_ = ctl.client.WritePacket(pk.Marshal(proto.C2SPlayMovePlayerRot, pk.Float(yaw), pk.Float(pitch), pk.Byte(0)))
		_ = ctl.client.WritePacket(pk.Marshal(proto.C2SPlayClientTickEnd))
		return
	}

	// Elytra aerodynamic fall-flying tick (vanilla LivingEntity.travelFallFlying).
	ctl.world.Mu.RLock()
	fallFlying := ctl.world.FallFlying
	chestSlot := ctl.world.Inv[6]
	hasElytra := chestSlot.Count > 0 && chestSlot.Name == "elytra" && (432-chestSlot.Damage) > 1
	slowFalling := ctl.world.Effects[world.EffectSlowFalling] > 0
	ctl.world.Mu.RUnlock()
	if fallFlying {
		if onGround || inWater || inLava || !hasElytra {
			ctl.world.Mu.Lock()
			ctl.world.FallFlying = false
			ctl.world.Mu.Unlock()
		} else {
			if tgt != nil {
				dx, dy, dz := tgt.X-pos.X, tgt.Y-pos.Y, tgt.Z-pos.Z
				horiz := math.Hypot(dx, dz)
				if horiz > 1.0 {
					desiredYaw := float32(-math.Atan2(dx, dz) * 180.0 / math.Pi)
					yaw = stepAngleDeg(yaw, desiredYaw, 15.0)
				}
				// Gentle glide pitch: descend slightly (-2°..+12°) toward destination or pull up (-25°) when climbing.
				desiredPitch := float32(6.0)
				if dy > 4.0 && horiz > 8.0 {
					desiredPitch = -22.0
				} else if horiz < 12.0 && dy < -2.0 {
					desiredPitch = 15.0
				}
				pitch = stepAngleDeg(pitch, desiredPitch, 8.0)
			}
			ctl.mu.Lock()
			boosting := ctl.rocketBoostTicks > 0
			if boosting {
				ctl.rocketBoostTicks--
			}
			ctl.mu.Unlock()
			if boosting {
				// Vanilla FireworkRocketEntity.tick() Elytra thrust:
				// vel += look*0.1 + (look*1.5 - vel)*0.5 (client-side prediction, since server sends no SetEntityMotion).
				yawRad := float64(yaw) * math.Pi / 180.0
				pitchRad := float64(pitch) * math.Pi / 180.0
				cosP := math.Cos(pitchRad)
				lx := -math.Sin(yawRad) * cosP
				ly := -math.Sin(pitchRad)
				lz := math.Cos(yawRad) * cosP
				vel.X += lx*0.1 + (lx*1.5-vel.X)*0.5
				vel.Y += ly*0.1 + (ly*1.5-vel.Y)*0.5
				vel.Z += lz*0.1 + (lz*1.5-vel.Z)*0.5
			}
			vel = StepElytraVelocity(vel, yaw, pitch, slowFalling)
			hColl, _ := ctl.moveEntity(&pos, &vel, vel.X, vel.Y, vel.Z, &onGround, false)
			if onGround || hColl {
				ctl.world.Mu.Lock()
				ctl.world.FallFlying = false
				ctl.world.Mu.Unlock()
			}
			ctl.world.Mu.Lock()
			ctl.world.X, ctl.world.Y, ctl.world.Z = pos.X, pos.Y, pos.Z
			ctl.world.VX, ctl.world.VY, ctl.world.VZ = vel.X, vel.Y, vel.Z
			ctl.world.Yaw, ctl.world.Pitch = yaw, pitch
			ctl.world.OnGround = onGround
			ctl.world.Sneaking = false
			ctl.world.Mu.Unlock()
			if ctl.client != nil {
				var flags byte
				if onGround {
					flags |= 1
				}
				if hColl {
					flags |= 2
				}
				_ = ctl.client.WritePacket(pk.Marshal(
					proto.C2SPlayMovePlayerPosRot,
					pk.Double(pos.X), pk.Double(pos.Y), pk.Double(pos.Z),
					pk.Float(yaw), pk.Float(pitch), pk.Byte(flags),
				))
				_ = ctl.client.WritePacket(pk.Marshal(proto.C2SPlayClientTickEnd))
			}
			return
		}
	}

	// Derive control inputs from target waypoint
	var ctrl controlInput
	ctl.mu.Lock()
	forcedJump := time.Now().Before(ctl.jumpUntil)
	ctl.mu.Unlock()
	if forcedJump {
		ctrl.jump = true
	}
	if tgt != nil {
		dx := tgt.X - pos.X
		dz := tgt.Z - pos.Z
		dist := math.Hypot(dx, dz)
		var turningInPlace bool
		if dist > 0.05 {
			desiredYaw := float32(-math.Atan2(dx, dz) * 180.0 / math.Pi)
			yawErr := math.Abs(math.Mod(float64(desiredYaw-yaw)+540.0, 360.0) - 180.0)
			yaw = stepAngleDeg(yaw, desiredYaw, 26.0)
			pitch = stepAngleDeg(pitch, 0, 18.0)
			if yawErr > 45.0 {
				// Turn in place before accelerating forward so we never orbit/jump in circles around a waypoint!
				ctrl.forward = 0
				turningInPlace = true
			} else {
				fwd := 0.98
				if yawErr > 15.0 {
					fwd *= math.Cos(yawErr * math.Pi / 180.0)
				}
				if dist < 0.2 {
					fwd *= dist / 0.2
				}
				ctrl.forward = fwd
				// Auto-sprint during normal travel when hungry enough (>6) and aligned with target.
				ctl.world.Mu.RLock()
				curFood := ctl.world.Food
				ctl.world.Mu.RUnlock()
				if fwd >= 0.85 && dist > 1.2 && curFood > 6 && !inWater && !inLava && !onClimb {
					ctrl.sprint = true
				}
			}
		}

		if inWater || inLava {
			ctl.world.Mu.RLock()
			airLeft := ctl.world.Air
			ctl.world.Mu.RUnlock()
			ctl.mu.Lock()
			sinkNow := ctl.sinkToFloor
			ctl.mu.Unlock()
			ix, iy, iz := int(math.Floor(pos.X)), int(math.Floor(pos.Y)), int(math.Floor(pos.Z))
			overheadCapped := world.IsSolid(ctl.world.GetBlockName(ix, iy+1, iz)) || world.IsSolid(ctl.world.GetBlockName(ix, iy+2, iz))
			wantDive := !inLava && (sinkNow || (tgt.Y < pos.Y-0.5 && airLeft >= 60) || (overheadCapped && dist > 0.4))
			if !wantDive && (tgt.Y > pos.Y+0.1 || isWaterLike(ctl.world.GetBlockName(ix, int(math.Floor(pos.Y+0.8)), iz))) {
				ctrl.jump = true
			}
		} else if onClimb {
			if tgt.Y > pos.Y+0.1 {
				ctrl.jump = true
			} else if tgt.Y >= pos.Y-0.1 && dist <= 0.25 {
				// Only sneak-hold when stationary on the ladder; sneaking while exiting
				// horizontally triggers cliff-edge clamping and locks the player in the ladder.
				ctrl.sneak = true
			}
		} else if onGround && !turningInPlace {
			needJump := tgt.Y > pos.Y+StepHeight
			feetFloor := ctl.world.GetBlockName(
				int(math.Floor(pos.X)),
				int(math.Floor(pos.Y-0.2)),
				int(math.Floor(pos.Z)),
			)
			if !needJump && dist > 0.05 && feetFloor != "farmland" {
				// Probe slightly ahead in world-Y space so partial-height floors (farmland/dirt_path=0.9375,
				// soul_sand=0.875, bottom slabs=0.5) never mistake an adjacent y-level block (stepUp <= 0.6)
				// for a wall and bunny-hop/trample farmland.
				ux, uz := dx/dist, dz/dist
				probeX := pos.X + ux*0.45
				probeZ := pos.Z + uz*0.45
				bx := int(math.Floor(probeX))
				bz := int(math.Floor(probeZ))
				yBase := int(math.Floor(pos.Y))
				yTop := int(math.Floor(pos.Y + StepHeight))
				for by := yBase; by <= yTop; by++ {
					st0 := ctl.world.GetBlockState(bx, by, bz)
					nm0 := proto.BlockNameByState(st0)
					if nm0 == "farmland" {
						continue
					}
					_, h0, s0 := blockCollisionBounds(nm0, proto.BlockFlagsByState(st0))
					if !s0 || h0 > 1.0 {
						continue
					}
					stepUp := (float64(by) + h0) - pos.Y
					if stepUp <= StepHeight || stepUp > 1.25 {
						continue
					}
					st1 := ctl.world.GetBlockState(bx, by+1, bz)
					_, _, s1 := blockCollisionBounds(proto.BlockNameByState(st1), proto.BlockFlagsByState(st1))
					st2 := ctl.world.GetBlockState(bx, by+2, bz)
					_, _, s2 := blockCollisionBounds(proto.BlockNameByState(st2), proto.BlockFlagsByState(st2))
					if !s1 && !s2 {
						needJump = true
						break
					}
				}
			}
			if needJump {
				ctrl.jump = true
			}
		}
	} else {
		// Idle safety: tread water unless explicitly sinking to seabed to dig, and hold position on ladders.
		ctl.mu.Lock()
		sinkNow := ctl.sinkToFloor
		ctl.mu.Unlock()
		if (inWater && !sinkNow) || inLava {
			ctrl.jump = true
		} else if onClimb {
			ctrl.sneak = true
		}
	}

	// Handle jump / swim-up input (1:1 prismarine-physics simulatePlayer)
	ctl.mu.Lock()
	jumpTicks := ctl.jumpTicks
	ctl.mu.Unlock()
	if ctrl.jump {
		if jumpTicks > 0 {
			jumpTicks--
		}
		if inWater || inLava {
			vel.Y += 0.04
		} else if onGround && jumpTicks == 0 {
			blockBelow := ctl.world.GetBlockName(
				int(math.Floor(pos.X)),
				int(math.Floor(math.Floor(pos.Y)-0.5)),
				int(math.Floor(pos.Z)),
			)
			jumpMul := 1.0
			if bp, ok := proto.BlockProps(blockBelow); ok && bp.JumpFactor > 0 && bp.JumpFactor != 1.0 {
				jumpMul = float64(bp.JumpFactor)
			}
			vel.Y = float64(float32(JumpVel)) * jumpMul
			if jumpBoost := ctl.world.EffectLevel(world.EffectJumpBoost); jumpBoost > 0 {
				vel.Y += 0.1 * float64(jumpBoost)
			}
			if ctrl.sprint {
				yawRad := float64(yaw) * math.Pi / 180.0
				vel.X -= math.Sin(yawRad) * 0.2
				vel.Z += math.Cos(yawRad) * 0.2
			}
			jumpTicks = AutoJumpCooldown
		}
	} else {
		jumpTicks = 0
	}
	ctl.mu.Lock()
	ctl.jumpTicks = jumpTicks
	ctl.mu.Unlock()

	// Evaluate forceSneak, 1.5m low-ceiling hold, magma guard & narrow-bridge/cliff edge guard
	// BEFORE sprint/sneak speed scaling and START_SPRINTING!
	ctl.mu.Lock()
	forceSneakNow := ctl.forceSneak
	ctl.mu.Unlock()
	onMagmaBlock := onGround && ctl.world != nil &&
		ctl.world.GetBlockName(int(math.Floor(pos.X)), int(math.Floor(pos.Y-0.2)), int(math.Floor(pos.Z))) == "magma_block"
	lowCeilingSneak := !inWater && !inLava && !ctl.canStandUpAt(pos)
	edgeSneak := ctl.shouldAutoEdgeSneak(pos, tgt, ctrl.jump, inWater, inLava, onGround)
	if forceSneakNow || onMagmaBlock || lowCeilingSneak || edgeSneak {
		ctrl.sneak = true
	}

	strafe := ctrl.strafe
	forward := ctrl.forward
	if ctrl.sneak {
		ctrl.sprint = false
		ctl.world.Mu.RLock()
		srvSneak := ctl.world.SneakingSpeed
		ctl.world.Mu.RUnlock()
		sneakMul := SneakSpeed
		if srvSneak > 0 {
			sneakMul = math.Min(1.0, srvSneak)
		} else if swiftLvl := ctl.world.LeggingEnchantLevel("swift_sneak"); swiftLvl > 0 {
			sneakMul = math.Min(1.0, SneakSpeed+0.15*float64(swiftLvl))
		}
		strafe *= sneakMul
		forward *= sneakMul
	}

	// Vanilla LocalPlayer.aiStep: raising a shield, eating, or drawing a bow forbids sprinting
	// and scales horizontal movement input to 0.2x so the server never rubberbands or cancels blocking!
	ctl.world.Mu.RLock()
	usingItem := ctl.world.ReflexShieldUp || ctl.world.UsingMainHand
	ctl.world.Mu.RUnlock()
	if usingItem {
		ctrl.sprint = false
		strafe *= 0.2
		forward *= 0.2
	}

	// Sync sprinting state with server via MC 26.4.1 C2SPlayPlayerCommand (1=START_SPRINTING, 2=STOP_SPRINTING).
	if ctl.client != nil && ctrl.sprint != ctl.lastSprintSent {
		ctl.world.Mu.RLock()
		eid := ctl.world.EntityID
		ctl.world.Mu.RUnlock()
		if eid != 0 {
			act := int32(2)
			if ctrl.sprint {
				act = 1
			}
			_ = ctl.client.WritePacket(pk.Marshal(proto.C2SPlayPlayerCommand, pk.VarInt(eid), pk.VarInt(act), pk.VarInt(0)))
			ctl.lastSprintSent = ctrl.sprint
		}
	}

	// moveEntityWithHeading (1:1 prismarine-physics)
	var horizColl bool
	if inWater || inLava {
		lastY := pos.Y
		inertia := LavaInertia
		liqGrav := LavaGravity
		liqAccel := LiquidAccel
		if inWater {
			inertia = WaterInertia
			if ctl.world.EffectLevel(world.EffectDolphinsGrace) > 0 {
				inertia = 0.96
			}
			// Vanilla Depth Strider / server water_movement_efficiency (0..1): interpolates water movement up to land walking speed!
			ctl.world.Mu.RLock()
			wEff := ctl.world.WaterMovementEfficiency
			ctl.world.Mu.RUnlock()
			if wEff <= 0 {
				if dsLvl := ctl.world.BootEnchantLevel("depth_strider"); dsLvl > 0 {
					wEff = math.Min(1.0, float64(dsLvl)/3.0)
				}
			}
			if !onGround {
				wEff *= 0.5
			}
			if wEff > 0 {
				inertia += (0.54600006 - inertia) * wEff
				liqAccel += (PlayerSpeed - liqAccel) * wEff
			}
			liqGrav = WaterGravity
		}
		applyHeading(&vel, yaw, strafe, forward, liqAccel)
		// Vanilla bubble_column vertical buoyancy/drag: read exact `drag` block-state property directly
		// (works at ANY ocean depth, including >16m deep ocean ravines!).
		bcX, bcY, bcZ := int(math.Floor(pos.X)), int(math.Floor(pos.Y)), int(math.Floor(pos.Z))
		if bcSt := ctl.world.GetBlockState(bcX, bcY, bcZ); proto.BlockNameByState(bcSt) == "bubble_column" {
			if proto.IsStateBubbleDrag(bcSt) {
				vel.Y = math.Max(-0.3, vel.Y-0.03)
			} else {
				vel.Y = math.Min(0.7, vel.Y+0.06)
			}
		}
		ctl.mu.Lock()
		forceSneak := ctl.forceSneak
		ctl.mu.Unlock()
		if forceSneak {
			ctrl.sneak = true
		}
		if ctl.client != nil && ctrl.sneak != ctl.lastSneakSent {
			var inFlags byte
			if ctrl.sneak {
				inFlags = 0x20
			}
			_ = ctl.client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(inFlags)))
			ctl.lastSneakSent = ctrl.sneak
		}

		horizColl, _ = ctl.moveEntity(&pos, &vel, vel.X, vel.Y, vel.Z, &onGround, ctrl.sneak)
		vel.Y *= inertia
		vel.Y -= liqGrav
		vel.X *= inertia
		vel.Z *= inertia

		if horizColl && ctl.doesNotCollide(Vec3{
			X: pos.X + vel.X,
			Y: pos.Y + vel.Y + 0.6 - pos.Y + lastY,
			Z: pos.Z + vel.Z,
		}) {
			vel.Y = OutOfLiquidImpulse
		}
	} else {
		var accel, inertia float64
		if onGround {
			blockUnder := ctl.world.GetBlockName(
				int(math.Floor(pos.X)),
				int(math.Floor(pos.Y-1.0)),
				int(math.Floor(pos.Z)),
			)
			ctl.world.Mu.RLock()
			srvSpeed := ctl.world.MovementSpeed
			ctl.world.Mu.RUnlock()
			attrSpeed := PlayerSpeed
			if srvSpeed > 0 {
				// Server-authoritative movement_speed already includes Speed/Slowness/SoulSpeed/Sprinting modifiers!
				attrSpeed = srvSpeed
			} else {
				if ctrl.sprint {
					attrSpeed *= 1.0 + SprintSpeed
				}
				if blockUnder == "soul_sand" || blockUnder == "soul_soil" {
					if ssLvl := ctl.world.BootEnchantLevel("soul_speed"); ssLvl > 0 {
						attrSpeed += 0.03 * (1.0 + 0.35*float64(ssLvl))
					}
				}
				if spd := ctl.world.EffectLevel(world.EffectSpeed); spd > 0 {
					attrSpeed *= 1.0 + 0.2*float64(spd)
				}
				if slow := ctl.world.EffectLevel(world.EffectSlowness); slow > 0 {
					attrSpeed *= math.Max(0, 1.0-0.15*float64(slow))
				}
			}
			inertia = blockSlipperiness(blockUnder) * 0.91
			accel = attrSpeed * (0.1627714 / (inertia * inertia * inertia))
			if accel < 0 {
				accel = 0
			}
		} else {
			accel = AirborneAccel
			inertia = AirborneInertia
			if ctrl.sprint {
				accel += AirborneAccel * 0.3
			}
		}

		applyHeading(&vel, yaw, strafe, forward, accel)

		if onClimb {
			vel.X = clamp(-LadderMaxSpeed, vel.X, LadderMaxSpeed)
			vel.Z = clamp(-LadderMaxSpeed, vel.Z, LadderMaxSpeed)
			if ctrl.jump {
				vel.Y = LadderClimbSpeed
			} else {
				minVY := -LadderMaxSpeed
				if ctrl.sneak || (tgt != nil && tgt.Y >= pos.Y-0.1) {
					minVY = 0
				}
				if vel.Y < minVY {
					vel.Y = minVY
				}
			}
		}

		ctl.mu.Lock()
		forceSneak := ctl.forceSneak
		ctl.mu.Unlock()
		if forceSneak || onMagmaBlock || lowCeilingSneak || ctl.shouldAutoEdgeSneak(pos, tgt, ctrl.jump, false, false, onGround) {
			ctrl.sneak = true
		}
		ctl.applyLavaGuard(pos, &vel, onGround)
		if ctl.client != nil && ctrl.sneak != ctl.lastSneakSent {
			var inFlags byte
			if ctrl.sneak {
				inFlags = 0x20
			}
			_ = ctl.client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(inFlags)))
			ctl.lastSneakSent = ctrl.sneak
		}

		horizColl, _ = ctl.moveEntity(&pos, &vel, vel.X, vel.Y, vel.Z, &onGround, ctrl.sneak)

		if ctl.isOnLadder(pos) && horizColl {
			vel.Y = LadderClimbSpeed
		}

		// Vanilla gravity, levitation, slow falling & drag
		if lev := ctl.world.EffectLevel(world.EffectLevitation); lev > 0 {
			vel.Y += (0.05*float64(lev) - vel.Y) * 0.2
		} else if vel.Y <= 0 && ctl.world.EffectLevel(world.EffectSlowFalling) > 0 {
			vel.Y -= 0.01
		} else {
			vel.Y -= Gravity
		}
		vel.Y *= float64(float32(AirDrag))
		vel.X *= inertia
		vel.Z *= inertia
	}

	ctl.world.Mu.Lock()
	// Abort write-back if a server teleport/correction arrived mid-step so we never overwrite the new server position.
	if !ctl.world.LastTeleportAt.Equal(lastTP) {
		ctl.world.Mu.Unlock()
		return
	}
	ctl.world.X, ctl.world.Y, ctl.world.Z = pos.X, pos.Y, pos.Z
	ctl.world.VX, ctl.world.VY, ctl.world.VZ = vel.X, vel.Y, vel.Z
	ctl.world.Yaw, ctl.world.Pitch = yaw, pitch
	ctl.world.OnGround = onGround
	ctl.world.Sneaking = ctrl.sneak
	ctl.world.Mu.Unlock()

	if ctl.client == nil {
		return
	}

	// Run 20Hz tick reflex BEFORE sending this tick's MovePlayerPosRot so any reflex look/shield
	// updates share the single per-tick movement packet (no duplicate MovePlayer packets).
	ctl.mu.Lock()
	reflexFn := ctl.onTickReflex
	ctl.mu.Unlock()
	if reflexFn != nil {
		reflexFn()
		ctl.world.Mu.RLock()
		yaw, pitch = ctl.world.Yaw, ctl.world.Pitch
		ctl.world.Mu.RUnlock()
	}

	ctl.mu.Lock()
	prevSent := ctl.lastSent
	prevYaw := ctl.lastYaw
	prevPit := ctl.lastPit
	prevOnGround := ctl.lastOnGround
	ctl.mu.Unlock()

	moved := math.Abs(pos.X-prevSent.X) > 1e-4 || math.Abs(pos.Y-prevSent.Y) > 1e-4 || math.Abs(pos.Z-prevSent.Z) > 1e-4
	rotated := math.Abs(float64(yaw-prevYaw)) > 0.5 || math.Abs(float64(pitch-prevPit)) > 0.5
	groundChanged := onGround != prevOnGround
	var flags byte
	if onGround {
		flags |= 1
	}
	if horizColl {
		flags |= 2
	}
	if moved || rotated || tick%20 == 0 {
		_ = ctl.client.WritePacket(pk.Marshal(
			proto.C2SPlayMovePlayerPosRot,
			pk.Double(pos.X), pk.Double(pos.Y), pk.Double(pos.Z),
			pk.Float(yaw), pk.Float(pitch),
			pk.Byte(flags),
		))
		ctl.mu.Lock()
		ctl.lastSent = pos
		ctl.lastYaw = yaw
		ctl.lastPit = pitch
		ctl.lastOnGround = onGround
		ctl.mu.Unlock()
	} else if groundChanged {
		_ = ctl.client.WritePacket(pk.Marshal(
			proto.C2SPlayMovePlayerStatusOnly,
			pk.Byte(flags),
		))
		ctl.mu.Lock()
		ctl.lastOnGround = onGround
		ctl.mu.Unlock()
	}

	// MC 26.4.1 resets receivedPositionThisTick ONLY on client_tick_end (0x0D).
	_ = ctl.client.WritePacket(pk.Marshal(proto.C2SPlayClientTickEnd))
}

// StepElytraVelocity computes one 50ms tick of vanilla Java Edition LivingEntity.travelFallFlying
// aerodynamic glide physics (gravity, pitch-lift conversion, dive acceleration, and air drag).
func StepElytraVelocity(vel Vec3, yawDeg, pitchDeg float32, slowFalling bool) Vec3 {
	gravity := 0.08
	if slowFalling && vel.Y <= 0 {
		gravity = 0.01
	}
	yawRad := float64(yawDeg) * math.Pi / 180.0
	pitchRad := float64(pitchDeg) * math.Pi / 180.0

	cosPitch := math.Cos(pitchRad)
	lookX := -math.Sin(yawRad) * cosPitch
	lookZ := math.Cos(yawRad) * cosPitch

	lookHoriz := math.Hypot(lookX, lookZ)
	velHoriz := math.Hypot(vel.X, vel.Z)
	cos2 := cosPitch * cosPitch

	vel.Y += gravity * (-1.0 + cos2*0.75)
	if vel.Y < 0 && lookHoriz > 0 {
		lift := vel.Y * -0.1 * cos2
		vel.Y += lift
		vel.X += lookX * lift / lookHoriz
		vel.Z += lookZ * lift / lookHoriz
	}
	if pitchRad < 0 && lookHoriz > 0 {
		climb := velHoriz * -math.Sin(pitchRad) * 0.04
		vel.Y += climb * 3.2
		vel.X -= lookX * climb / lookHoriz
		vel.Z -= lookZ * climb / lookHoriz
	}
	if lookHoriz > 0 {
		vel.X += (lookX/lookHoriz*velHoriz - vel.X) * 0.1
		vel.Z += (lookZ/lookHoriz*velHoriz - vel.Z) * 0.1
	}
	vel.X *= 0.99
	vel.Y *= 0.98
	vel.Z *= 0.99
	return vel
}

// StartElytraGlide sends MC 26.4.1 ServerboundPlayerCommand(START_FALL_FLYING=6) and enables
// aerodynamic fall-flying in the 20Hz physics loop. Caller must be airborne with Elytra equipped.
func (ctl *Controller) StartElytraGlide() bool {
	if ctl == nil || ctl.world == nil {
		return false
	}
	ctl.world.Mu.Lock()
	eid := ctl.world.EntityID
	chest := ctl.world.Inv[6]
	if chest.Count <= 0 || chest.Name != "elytra" || (432-chest.Damage) <= 1 {
		ctl.world.Mu.Unlock()
		return false
	}
	ctl.world.FallFlying = true
	ctl.world.Mu.Unlock()
	if ctl.client != nil && eid != 0 {
		_ = ctl.client.WritePacket(pk.Marshal(proto.C2SPlayPlayerCommand, pk.VarInt(eid), pk.VarInt(6), pk.VarInt(0)))
	}
	return true
}

// ApplyElytraRocketBoost enables vanilla FireworkRocketEntity thrust in the 20Hz Elytra physics loop.
func (ctl *Controller) ApplyElytraRocketBoost(durationTicks int) {
	if ctl == nil || durationTicks <= 0 {
		return
	}
	ctl.mu.Lock()
	ctl.rocketBoostTicks = durationTicks
	ctl.mu.Unlock()
}

// StopElytraGlide exits aerodynamic gliding mode cleanly.
func (ctl *Controller) StopElytraGlide() {
	if ctl == nil || ctl.world == nil {
		return
	}
	ctl.mu.Lock()
	ctl.rocketBoostTicks = 0
	ctl.mu.Unlock()
	ctl.world.Mu.Lock()
	ctl.world.FallFlying = false
	ctl.world.Mu.Unlock()
}
