package motion

import (
	"context"
	"math"
	"sync"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent-go/internal/proto"
	"github.com/minorcell/moo-mc/agent-go/internal/world"
)

const (
	PlayerHalfWidth = 0.29
	PlayerHeight    = 1.80
	WalkSpeed       = 0.215 // ~4.3 blocks/sec
	WaterSpeed      = 0.11
	Gravity         = 0.08
	JumpVel         = 0.42
)

type Vec3 struct {
	X, Y, Z float64
}

type Controller struct {
	client *proto.Client
	world  *world.World

	mu       sync.Mutex
	target   *Vec3
	seq      int32
	tickNum  int64
	paused   bool
	frozen   bool
	lastSent Vec3
	lastYaw  float32
	lastPit  float32
}

func NewController(c *proto.Client, w *world.World) *Controller {
	return &Controller{
		client: c,
		world:  w,
	}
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

func (ctl *Controller) SetFrozen(f bool) {
	ctl.mu.Lock()
	ctl.frozen = f
	ctl.mu.Unlock()
}

func (ctl *Controller) LookAt(tx, ty, tz float64) (float32, float32) {
	x, y, z := ctl.world.Pos()
	dx := tx - x
	dy := ty - (y + 1.62)
	dz := tz - z
	horiz := math.Hypot(dx, dz)
	yaw := float32(-math.Atan2(dx, dz) * 180.0 / math.Pi)
	pitch := float32(-math.Atan2(dy, horiz) * 180.0 / math.Pi)
	if pitch > 90 {
		pitch = 90
	} else if pitch < -90 {
		pitch = -90
	}

	ctl.world.Mu.Lock()
	ctl.world.Yaw = yaw
	ctl.world.Pitch = pitch
	onGround := ctl.world.OnGround
	ctl.world.Mu.Unlock()

	var flags byte
	if onGround {
		flags = 1
	}
	_ = ctl.client.WritePacket(pk.Marshal(
		proto.C2SPlayMovePlayerRot,
		pk.Float(yaw), pk.Float(pitch), pk.Byte(flags),
	))
	return yaw, pitch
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

func (ctl *Controller) step() {
	ctl.mu.Lock()
	tgt := ctl.target
	frozen := ctl.frozen
	ctl.tickNum++
	tick := ctl.tickNum
	ctl.mu.Unlock()

	if frozen {
		return
	}

	ctl.world.Mu.Lock()
	ready := ctl.world.PositionReady
	lastTP := ctl.world.LastTeleportAt
	x, y, z := ctl.world.X, ctl.world.Y, ctl.world.Z
	vy := ctl.world.VY
	yaw, pitch := ctl.world.Yaw, ctl.world.Pitch
	onGround := ctl.world.OnGround
	ctl.world.Mu.Unlock()

	if !ready || time.Since(lastTP) < 120*time.Millisecond || !ctl.world.HasChunkAt(int(math.Floor(x)), int(math.Floor(z))) {
		return
	}

	feetBlock := ctl.world.GetBlockName(int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z)))
	inWater := world.IsLiquid(feetBlock)
	onClimb := world.IsClimbable(feetBlock)

	var vx, vz float64
	if tgt != nil {
		dx := tgt.X - x
		dz := tgt.Z - z
		dist := math.Hypot(dx, dz)
		if dist > 0.05 {
			spd := WalkSpeed
			if inWater {
				spd = WaterSpeed
			}
			if dist < spd {
				spd = dist
			}
			vx = (dx / dist) * spd
			vz = (dz / dist) * spd
			yaw = float32(-math.Atan2(dx, dz) * 180.0 / math.Pi)
			pitch = 0
		}

		// Jump or swim up if target is higher or blocked horizontally at feet
		if inWater {
			if tgt.Y > y+0.1 || world.IsLiquid(ctl.world.GetBlockName(int(math.Floor(x)), int(math.Floor(y+0.8)), int(math.Floor(z)))) {
				vy = 0.14
			}
		} else if onClimb {
			if tgt.Y > y+0.1 {
				vy = 0.2
			} else if tgt.Y < y-0.1 {
				vy = -0.15
			} else {
				vy = 0
			}
		} else if onGround {
			needJump := tgt.Y > y+0.4
			if !needJump && (vx != 0 || vz != 0) {
				if ctl.collides(x+vx*1.6, y, z+vz*1.6) && !ctl.collides(x+vx*1.6, y+1.05, z+vz*1.6) {
					needJump = true
				}
			}
			if needJump {
				vy = JumpVel
				onGround = false
			}
		}
	}

	// Move X with AABB collision
	horizColl := false
	nx := x + vx
	if ctl.collides(nx, y, z) {
		nx = x
		horizColl = true
	}
	// Move Z with AABB collision
	nz := z + vz
	if ctl.collides(nx, y, nz) {
		nz = z
		horizColl = true
	}
	// Move Y with AABB collision (only test the vertical leading slice so side-wall overlap never causes mid-air "landing")
	ny := y + vy
	newOnGround := false
	if vy < 0 {
		footY := int(math.Floor(ny + 0.001))
		if ctl.collidesSliceY(nx, footY, nz) {
			ny = float64(footY) + 1.0
			newOnGround = true
			vy = 0
		}
	} else if vy > 0 {
		headY := int(math.Floor(ny + PlayerHeight - 0.001))
		if ctl.collidesSliceY(nx, headY, nz) {
			ny = float64(headY) - PlayerHeight
			vy = 0
		}
	} else {
		// vy == 0: check if there is solid ground right under feet
		footY := int(math.Floor(ny - 0.05))
		if ctl.collidesSliceY(nx, footY, nz) {
			newOnGround = true
		}
	}

	// Apply gravity/drag for next tick
	if inWater {
		vy = (vy - 0.02) * 0.8
	} else if !onClimb && !newOnGround {
		vy = (vy - Gravity) * 0.98
		if vy < -3.5 {
			vy = -3.5
		}
	}

	ctl.world.Mu.Lock()
	ctl.world.X, ctl.world.Y, ctl.world.Z = nx, ny, nz
	ctl.world.VY = vy
	ctl.world.Yaw, ctl.world.Pitch = yaw, pitch
	ctl.world.OnGround = newOnGround
	ctl.world.Mu.Unlock()

	moved := math.Abs(nx-ctl.lastSent.X) > 1e-4 || math.Abs(ny-ctl.lastSent.Y) > 1e-4 || math.Abs(nz-ctl.lastSent.Z) > 1e-4
	rotated := math.Abs(float64(yaw-ctl.lastYaw)) > 0.5 || math.Abs(float64(pitch-ctl.lastPit)) > 0.5
	if moved || rotated || tick%20 == 0 {
		var flags byte
		if newOnGround {
			flags |= 1
		}
		if horizColl {
			flags |= 2
		}
		_ = ctl.client.WritePacket(pk.Marshal(
			proto.C2SPlayMovePlayerPosRot,
			pk.Double(nx), pk.Double(ny), pk.Double(nz),
			pk.Float(yaw), pk.Float(pitch),
			pk.Byte(flags),
		))
		ctl.lastSent = Vec3{X: nx, Y: ny, Z: nz}
		ctl.lastYaw = yaw
		ctl.lastPit = pitch
	}
	// MC 26.4.1 resets receivedPositionThisTick ONLY on client_tick_end (0x0D).
	_ = ctl.client.WritePacket(pk.Marshal(proto.C2SPlayClientTickEnd))
}

func (ctl *Controller) collides(x, y, z float64) bool {
	minX := int(math.Floor(x - PlayerHalfWidth))
	maxX := int(math.Floor(x + PlayerHalfWidth))
	minY := int(math.Floor(y + 0.001))
	maxY := int(math.Floor(y + PlayerHeight - 0.001))
	minZ := int(math.Floor(z - PlayerHalfWidth))
	maxZ := int(math.Floor(z + PlayerHalfWidth))

	for bx := minX; bx <= maxX; bx++ {
		for by := minY; by <= maxY; by++ {
			for bz := minZ; bz <= maxZ; bz++ {
				name := ctl.world.GetBlockName(bx, by, bz)
				if world.IsSolid(name) && !world.IsDoor(name) && !world.IsFenceGate(name) {
					return true
				}
			}
		}
	}
	return false
}

func (ctl *Controller) collidesSliceY(x float64, by int, z float64) bool {
	minX := int(math.Floor(x - PlayerHalfWidth))
	maxX := int(math.Floor(x + PlayerHalfWidth))
	minZ := int(math.Floor(z - PlayerHalfWidth))
	maxZ := int(math.Floor(z + PlayerHalfWidth))
	for bx := minX; bx <= maxX; bx++ {
		for bz := minZ; bz <= maxZ; bz++ {
			name := ctl.world.GetBlockName(bx, by, bz)
			if world.IsSolid(name) && !world.IsDoor(name) && !world.IsFenceGate(name) {
				return true
			}
		}
	}
	return false
}
