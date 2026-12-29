package motion

import (
	"math"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

// GoalXZ reaches within Range blocks horizontally of (X, Z) at any Y.
type GoalXZ struct {
	X, Z    int
	RangeSq float64
}

func NewGoalXZ(x, z int, rangeDist float64) GoalXZ {
	if rangeDist < 0 {
		rangeDist = 0
	}
	return GoalXZ{X: x, Z: z, RangeSq: rangeDist * rangeDist}
}

func (g GoalXZ) Heuristic(node BlockPos) float64 {
	return distanceXZ(float64(g.X-node.X), float64(g.Z-node.Z))
}

func (g GoalXZ) IsEnd(node BlockPos) bool {
	dx := float64(g.X - node.X)
	dz := float64(g.Z - node.Z)
	return dx*dx+dz*dz <= g.RangeSq
}

// GoalCompositeAny succeeds when ANY sub-goal is satisfied (picks cheapest-to-reach in one A* pass).
type GoalCompositeAny struct {
	Goals []Goal
}

func (g GoalCompositeAny) Heuristic(node BlockPos) float64 {
	best := math.MaxFloat64
	for _, sub := range g.Goals {
		if h := sub.Heuristic(node); h < best {
			best = h
		}
	}
	if best == math.MaxFloat64 {
		return 0
	}
	return best
}

func (g GoalCompositeAny) IsEnd(node BlockPos) bool {
	for _, sub := range g.Goals {
		if sub.IsEnd(node) {
			return true
		}
	}
	return false
}

// GoalInvert flees away from (X, Y, Z) until at least MinDist blocks away.
type GoalInvert struct {
	X, Y, Z int
	MinDist float64
}

func NewGoalInvert(x, y, z int, minDist float64) GoalInvert {
	if minDist < 4 {
		minDist = 4
	}
	return GoalInvert{X: x, Y: y, Z: z, MinDist: minDist}
}

func (g GoalInvert) Heuristic(node BlockPos) float64 {
	d := math.Hypot(float64(node.X-g.X), float64(node.Z-g.Z))
	rem := g.MinDist - d
	if rem < 0 {
		return 0
	}
	return rem
}

func (g GoalInvert) IsEnd(node BlockPos) bool {
	dx := float64(node.X - g.X)
	dz := float64(node.Z - g.Z)
	return dx*dx+dz*dz >= g.MinDist*g.MinDist
}

// GoalLookAtBlock stands anywhere within MaxReach of block (X, Y, Z) to interact/dig/place.
type GoalLookAtBlock struct {
	X, Y, Z  int
	MaxReach float64
}

func NewGoalLookAtBlock(x, y, z int, maxReach float64) GoalLookAtBlock {
	if maxReach <= 0 {
		maxReach = 4.0
	}
	return GoalLookAtBlock{X: x, Y: y, Z: z, MaxReach: maxReach}
}

func (g GoalLookAtBlock) Heuristic(node BlockPos) float64 {
	d := distanceXZ(float64(g.X-node.X), float64(g.Z-node.Z)) + math.Abs(float64(g.Y-node.Y))
	if d <= g.MaxReach {
		return 0
	}
	return d - g.MaxReach
}

func (g GoalLookAtBlock) IsEnd(node BlockPos) bool {
	// Eye position at node is (node.X+0.5, node.Y+1.62, node.Z+0.5); block center is (g.X+0.5, g.Y+0.5, g.Z+0.5).
	dx := float64(g.X - node.X)
	dy := float64(g.Y) + 0.5 - (float64(node.Y) + 1.62)
	dz := float64(g.Z - node.Z)
	return (dx*dx + dy*dy + dz*dz) <= g.MaxReach*g.MaxReach
}

// GoalSurface guides an underground Overworld agent upward and outward until it reaches
// an open-sky surface cell at or above MinY (instead of wandering aimlessly inside caves).
type GoalSurface struct {
	W       *world.World
	TargetY int
	MinY    int
}

func NewGoalSurface(w *world.World, curY int) GoalSurface {
	targetY := 64
	if curY+14 > targetY {
		targetY = curY + 14
	}
	minY := curY + 2
	if minY > 62 {
		minY = 62
	}
	return GoalSurface{W: w, TargetY: targetY, MinY: minY}
}

func (g GoalSurface) Heuristic(node BlockPos) float64 {
	if g.W != nil && !HasNaturalRoof(g.W, node.X, node.Y, node.Z, 24) && node.Y >= g.MinY {
		return 0
	}
	dy := float64(g.TargetY - node.Y)
	if dy < 0 {
		dy = 0
	}
	return dy * 1.4
}

func (g GoalSurface) IsEnd(node BlockPos) bool {
	if g.W == nil {
		return node.Y >= g.TargetY
	}
	if node.Y < g.MinY {
		return false
	}
	under, _ := IsUnderground(g.W, node)
	return !under
}

// AvoidanceZone represents a Baritone-style spherical repulsion field around a hostile mob.
type AvoidanceZone struct {
	X, Y, Z  float64
	RadiusSq float64
	Radius   float64
	Weight   float64
}

func hasSimpleBlockLOSLocked(w *world.World, x0, y0, z0, x1, y1, z1 float64) bool {
	dx, dy, dz := x1-x0, y1-y0, z1-z0
	dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
	steps := int(math.Ceil(dist / 0.5))
	if steps <= 1 {
		return true
	}
	for i := 1; i < steps; i++ {
		t := float64(i) / float64(steps)
		bx := int(math.Floor(x0 + dx*t))
		by := int(math.Floor(y0 + dy*t))
		bz := int(math.Floor(z0 + dz*t))
		if world.IsSolid(w.GetBlockNameLocked(bx, by, bz)) {
			return false
		}
	}
	return true
}

func isWearingGoldArmorLocked(w *world.World) bool {
	for i := 5; i <= 8; i++ {
		if w.Inv[i].Count > 0 {
			switch w.Inv[i].Name {
			case "golden_helmet", "golden_chestplate", "golden_leggings", "golden_boots":
				return true
			}
		}
	}
	return false
}

// buildHostileAvoidance snapshots nearby hostile entities (plus un-disguised Nether piglins)
// into LoS-weighted repulsion zones so A* naturally routes around visible threats without
// over-reacting to mobs sealed behind solid walls.
func buildHostileAvoidance(w *world.World, goalPos *BlockPos) []AvoidanceZone {
	if w == nil {
		return nil
	}
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	px, py, pz := w.X, w.Y, w.Z
	inNether := w.Dimension == "the_nether" || w.Dimension == "minecraft:the_nether"
	wearingGold := isWearingGoldArmorLocked(w)
	now := time.Now()
	var zones []AvoidanceZone
	for _, e := range w.Entities {
		hostile := w.IsHostileEntityLocked(e, now)
		if !hostile && inNether && !wearingGold && e.TypeName == "piglin" {
			hostile = true
		}
		if !hostile {
			continue
		}
		// Only care about hostiles within 40 blocks of the player.
		dx, dy, dz := e.X-px, e.Y-py, e.Z-pz
		if dx*dx+dy*dy+dz*dz > 40*40 {
			continue
		}
		// If the explicit goal is right next to this mob (e.g. chasing it in combat), skip avoidance.
		if goalPos != nil {
			gx, gz := float64(goalPos.X)+0.5-e.X, float64(goalPos.Z)+0.5-e.Z
			if gx*gx+gz*gz < 3.5*3.5 {
				continue
			}
		}
		r := 5.5
		weight := 6.0
		switch e.TypeName {
		case "creeper":
			r = 7.0
			weight = 14.0
		case "warden":
			r = 14.0
			weight = 24.0
		case "piglin_brute":
			r = 8.0
			weight = 12.0
		case "ghast", "blaze":
			r = 9.5
			weight = 10.0
		}
		// Discount mobs occluded behind solid walls so the bot doesn't panic-detour around sealed rooms.
		if !hasSimpleBlockLOSLocked(w, px, py+1.5, pz, e.X, e.Y+1.2, e.Z) {
			weight *= 0.35
		}
		zones = append(zones, AvoidanceZone{
			X:        e.X,
			Y:        e.Y,
			Z:        e.Z,
			Radius:   r,
			RadiusSq: r * r,
			Weight:   weight,
		})
	}
	return zones
}

func avoidanceCost(pos BlockPos, zones []AvoidanceZone) float64 {
	if len(zones) == 0 {
		return 0
	}
	fx, fy, fz := float64(pos.X)+0.5, float64(pos.Y), float64(pos.Z)+0.5
	total := 0.0
	for _, z := range zones {
		dx, dy, dz := fx-z.X, fy-z.Y, fz-z.Z
		if dy < -3 || dy > 4 {
			continue
		}
		d2 := dx*dx + dz*dz
		if d2 >= z.RadiusSq {
			continue
		}
		ratio := 1.0 - math.Sqrt(d2)/z.Radius
		total += z.Weight * ratio * ratio
	}
	return total
}
