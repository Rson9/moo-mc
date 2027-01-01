package motion

import (
	"container/heap"
	"context"
	"math"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

const (
	defaultThinkTimeout     = 500 * time.Millisecond
	defaultMaxDropDown      = 3
	doorInteractRange       = 3.5
	doorReopenCooldown      = 1500 * time.Millisecond
	waypointHorizThreshold  = 0.35
	doorWayptHorizThreshold = 0.12
	waypointVertThreshold   = 1.0
	stuckReplanThreshold    = 3500 * time.Millisecond
	stuckAbortThreshold     = 4500 * time.Millisecond
	progressMoveThreshold   = 0.35
)

// BlockPos represents an integer block coordinate in the world.
type BlockPos struct {
	X, Y, Z int
}

// ============================================================================
// Goals (1:1 translation of mineflayer-pathfinder/lib/goals.js)
// ============================================================================

// Goal defines a pathfinding target with heuristic and termination check.
type Goal interface {
	Heuristic(node BlockPos) float64
	IsEnd(node BlockPos) bool
}

// GoalNear matches mineflayer-pathfinder GoalNear: reach within range of (X, Y, Z).
type GoalNear struct {
	X, Y, Z int
	RangeSq float64
}

func newGoalNear(x, y, z, rangeDist float64) GoalNear {
	if rangeDist < 0 {
		rangeDist = 0
	}
	return GoalNear{
		X:       int(math.Floor(x)),
		Y:       int(math.Floor(y)),
		Z:       int(math.Floor(z)),
		RangeSq: rangeDist * rangeDist,
	}
}

func distanceXZ(dx, dz float64) float64 {
	dx = math.Abs(dx)
	dz = math.Abs(dz)
	return math.Abs(dx-dz) + math.Min(dx, dz)*math.Sqrt2
}

func (g GoalNear) Heuristic(node BlockPos) float64 {
	dx := float64(g.X - node.X)
	dy := float64(g.Y - node.Y)
	dz := float64(g.Z - node.Z)
	return distanceXZ(dx, dz) + math.Abs(dy)
}

func (g GoalNear) IsEnd(node BlockPos) bool {
	dx := float64(g.X - node.X)
	dy := float64(g.Y - node.Y)
	dz := float64(g.Z - node.Z)
	return (dx*dx + dy*dy + dz*dz) <= g.RangeSq
}

// ============================================================================
// Move & Movements (1:1 translation of mineflayer-pathfinder/lib/move.js & movements.js)
// ============================================================================

type placeAction struct {
	pos    BlockPos
	useOne bool // true => interact/open (doors, fence gates) rather than placing a block
}

// BlockOps provides terrain-modification callbacks (digging / scaffolding) so
// the pathfinder can transparently dig through terrain, pillar up, or bridge gaps
// when a walk-only path does not exist.
type BlockOps struct {
	BreakBlock     func(ctx context.Context, x, y, z int) bool
	PlaceBlock     func(ctx context.Context, x, y, z int) bool
	HasScaffold    func() bool
	ScaffoldCount  func() int
	BreakCostTicks func(x, y, z int) float64
}

// Move matches mineflayer-pathfinder lib/move.js.
type Move struct {
	pos     BlockPos
	cost    float64
	toBreak []BlockPos
	toPlace []placeAction
	sneak   bool
}

type blockInfo struct {
	pos       BlockPos
	name      string
	safe      bool
	physical  bool
	liquid    bool
	climbable bool
	openable  bool
	height    float64
}

// Movements matches mineflayer-pathfinder lib/movements.js.
type Movements struct {
	w                              *world.World
	CanDig                         bool
	CanPlace                       bool
	Allow1By1Towers                bool
	AllowSprinting                 bool
	AllowParkour                   bool
	CanOpenDoors                   bool
	MaxDropDown                    int
	InfiniteLiquidDropdownDistance bool
	LiquidCost                     float64
	DigCost                        float64
	PlaceCost                      float64
	MinY                           int
	ScaffoldCount                  int
	BreakCostFn                    func(x, y, z int) float64
	Avoidance                      []AvoidanceZone
	PreferSurface                  bool
	RetreatSafe                    bool
	VisitedPenalty                 map[BlockPos]int
	FailedBlocks                   map[BlockPos]bool
	AllowWaterBreak                bool // allow digging water-adjacent blocks while already submerged/flooded
	blockCache                     map[BlockPos]blockInfo
}

func isNaturalRoofBlock(name string) bool {
	if !world.IsSolid(name) {
		return false
	}
	// Exclude foliage/canopy blocks so walking under trees does not count as being underground.
	if strings.HasSuffix(name, "_leaves") || strings.HasSuffix(name, "_log") ||
		strings.HasSuffix(name, "_wood") || strings.HasSuffix(name, "_planks") ||
		strings.HasSuffix(name, "_slab") || strings.HasSuffix(name, "_stairs") {
		return false
	}
	return true
}

// HasNaturalRoof reports whether there is a natural terrain ceiling (stone/dirt/deepslate/etc.)
// within maxScan blocks above (x, y+1, z).
func HasNaturalRoof(w *world.World, x, y, z, maxScan int) bool {
	if w == nil || !w.HasChunkAt(x, z) {
		return false
	}
	for dy := 2; dy <= maxScan; dy++ {
		by := y + dy
		if by > 319 {
			break
		}
		if isNaturalRoofBlock(w.GetBlockName(x, by, z)) {
			return true
		}
	}
	return false
}

// IsUnderground reports whether pos is inside an Overworld cave/tunnel/pit covered by natural
// terrain overhead (requiring both the current column and >= 2 adjacent columns to have a roof
// so single overhangs or trees never false-trigger).
func IsUnderground(w *world.World, pos BlockPos) (bool, int) {
	if w == nil {
		return false, 0
	}
	if dim := w.DimName(); dim != "" && dim != "overworld" {
		return false, 0
	}
	if !w.HasChunkAt(pos.X, pos.Z) {
		return false, 0
	}
	roofY := -999
	for dy := 2; dy <= 40; dy++ {
		by := pos.Y + dy
		if by > 319 {
			break
		}
		if isNaturalRoofBlock(w.GetBlockName(pos.X, by, pos.Z)) {
			roofY = by
			break
		}
	}
	if roofY == -999 {
		return false, 0
	}
	adjRoof := 0
	for _, d := range cardinalDirections {
		if HasNaturalRoof(w, pos.X+d[0], pos.Y, pos.Z+d[1], 40) {
			adjRoof++
		}
	}
	if adjRoof < 2 {
		return false, 0
	}
	return true, roofY
}

// envPenalty adds environment-aware terrain shaping costs to A* edges:
// lava/fire proximity, sheer cliff edges, slow soul-sand/honey footing, underground roof
// penalties when preferring open surface, and anti-oscillation revisit penalties.
func (m *Movements) envPenalty(pos BlockPos) float64 {
	if m.w == nil {
		return 0
	}
	pen := 0.0
	if len(m.VisitedPenalty) > 0 {
		if cnt := m.VisitedPenalty[pos]; cnt > 0 {
			if cnt > 5 {
				cnt = 5
			}
			pen += float64(cnt) * 3.5
		}
	}

	below := m.w.GetBlockName(pos.X, pos.Y-1, pos.Z)
	if below == "soul_sand" || below == "honey_block" {
		pen += 1.6
	}
	if below == "magma_block" {
		// Magma blocks deal 1 HP/0.5s burn damage and interrupt navigation; strongly avoid stepping on them!
		if m.RetreatSafe {
			pen += 1000.0
		} else {
			pen += 35.0
		}
	}
	if below == "brittle_ice" || below == "pointed_dripstone" || below == "icicle" || below == "sulfur_spike" {
		// MC 26.4 environmental hazards: brittle_ice shatters into abyss; dripstone/icicle double fall damage!
		if m.RetreatSafe {
			pen += 1000.0
		} else {
			pen += 80.0
		}
	}
	if below == "farmland" {
		// Avoid cutting through farmland crop beds during transit when a border path exists.
		pen += 6.5
	}
	feetSt := m.w.GetBlockState(pos.X, pos.Y, pos.Z)
	feet := proto.BlockNameByState(feetSt)
	if isWaterLike(feet) {
		if IsProtectedWaterChannel(m.w, pos.X, pos.Y, pos.Z) {
			// Never use farm irrigation trenches or 1-block canals as walkways / standing spots.
			pen += 18.0
		} else {
			pen += 5.0
		}
	}
	if feet == "pointed_dripstone" || feet == "icicle" || feet == "sulfur_spike" {
		if m.RetreatSafe {
			pen += 1000.0
		} else {
			pen += 80.0
		}
	}
	if feet == "bubble_column" && proto.IsStateBubbleDrag(feetSt) {
		// Lethal downward magma-block whirlpool (exact `drag=true` block state at ANY ocean depth!).
		if m.RetreatSafe {
			pen += 500.0
		} else {
			pen += 50.0
		}
	}

	isEnd := m.w.DimName() == "the_end"
	// Inspect the 4 cardinal neighbors for lava/fire hazards and sheer cliffs (>= 4-block drop).
	lavaNear := false
	cliffEdges := 0
	voidEdges := 0
	for _, d := range cardinalDirections {
		nx, nz := pos.X+d[0], pos.Z+d[1]
		if !m.w.HasChunkAt(nx, nz) {
			continue
		}
		b0 := m.w.GetBlockName(nx, pos.Y, nz)
		b1 := m.w.GetBlockName(nx, pos.Y-1, nz)
		b2 := m.w.GetBlockName(nx, pos.Y-2, nz)
		if b0 == "lava" || b1 == "lava" || b2 == "lava" || b0 == "fire" || b1 == "fire" {
			lavaNear = true
		}
		if world.IsPassable(b0) && world.IsPassable(b1) && world.IsPassable(b2) {
			b3 := m.w.GetBlockName(nx, pos.Y-3, nz)
			b4 := m.w.GetBlockName(nx, pos.Y-4, nz)
			if world.IsPassable(b3) && world.IsPassable(b4) {
				cliffEdges++
				if isEnd {
					voidDrop := true
					for dy := 5; dy <= 10; dy++ {
						if !world.IsPassable(m.w.GetBlockName(nx, pos.Y-dy, nz)) {
							voidDrop = false
							break
						}
					}
					if voidDrop {
						voidEdges++
					}
				}
			}
		}
	}
	if lavaNear {
		if m.RetreatSafe {
			// During crisis retreat, NEVER route alongside lava/fire!
			pen += 1000.0
		} else {
			pen += 3.5
		}
	}
	if voidEdges > 0 {
		pen += 6.0 * float64(voidEdges)
	}
	if cliffEdges > 0 && cliffEdges < 4 {
		if m.RetreatSafe {
			pen += 150.0 * float64(cliffEdges)
		} else {
			// Mildly prefer wide safe terrain over scraping cliff/ledge edges without blocking narrow bridges.
			pen += 0.9 * float64(cliffEdges)
		}
	}

	// When navigating on the Overworld surface (explore/wander/GoalXZ), penalize diving under cave roofs.
	if m.PreferSurface && HasNaturalRoof(m.w, pos.X, pos.Y, pos.Z, 14) {
		pen += 1.8
	}
	return pen
}

func newDefaultMovements(w *world.World) *Movements {
	return &Movements{
		w:                              w,
		CanDig:                         false,
		CanPlace:                       false,
		Allow1By1Towers:                false,
		AllowSprinting:                 false,
		AllowParkour:                   true,
		CanOpenDoors:                   true,
		MaxDropDown:                    defaultMaxDropDown,
		InfiniteLiquidDropdownDistance: true,
		LiquidCost:                     1.0,
		DigCost:                        10.0,
		PlaceCost:                      12.0,
		MinY:                           world.OverworldMinY,
		blockCache:                     make(map[BlockPos]blockInfo, 512),
	}
}

var (
	cardinalDirections = [4][2]int{
		{-1, 0}, // West
		{1, 0},  // East
		{0, -1}, // North
		{0, 1},  // South
	}
	diagonalDirections = [4][2]int{
		{-1, -1},
		{-1, 1},
		{1, -1},
		{1, 1},
	}
)

func isBlockToAvoid(name string) bool {
	return world.IsDamageHazard(name) || world.IsMovementTrap(name)
}

func isCarpetLike(name string) bool {
	return name == "snow" || proto.BlockHasTag(name, proto.BlockTagCarpet)
}

func isAnyDoor(name string) bool {
	return world.IsAnyDoor(name)
}

func isOpenableBlock(name string) bool {
	return world.IsDoor(name) || world.IsFenceGate(name)
}

func isSafeWater(name string) bool {
	return isWaterLike(name)
}

func isFarmCropOrSoil(name string) bool {
	if name == "farmland" || name == "sugar_cane" || proto.BlockHasTag(name, proto.BlockTagCrop) {
		return true
	}
	return !world.IsSolid(name) && !world.IsFenceGate(name) && proto.BlockInTag(name, "maintains_farmland")
}

// IsProtectedWaterChannel reports whether a water cell at (x, y, z) hydrates nearby farmland/crops
// (within vanilla's 4-block hydration radius) or forms a 1-block-wide enclosed canal/trough between
// solid banks. Scaffolding must never plug these water sources, and navigation should walk around them.
func IsProtectedWaterChannel(w *world.World, x, y, z int) bool {
	if w == nil || !w.HasChunkAt(x, z) {
		return false
	}
	if !isWaterLike(w.GetBlockName(x, y, z)) {
		return false
	}
	if (world.IsSolid(w.GetBlockName(x-1, y, z)) && world.IsSolid(w.GetBlockName(x+1, y, z))) ||
		(world.IsSolid(w.GetBlockName(x, y, z-1)) && world.IsSolid(w.GetBlockName(x, y, z+1))) {
		return true
	}
	for dx := -4; dx <= 4; dx++ {
		for dz := -4; dz <= 4; dz++ {
			if !w.HasChunkAt(x+dx, z+dz) {
				continue
			}
			for dy := -1; dy <= 2; dy++ {
				if isFarmCropOrSoil(w.GetBlockName(x+dx, y+dy, z+dz)) {
					return true
				}
			}
		}
	}
	return false
}

// getBlock mirrors Movements.getBlock in lib/movements.js.
func (m *Movements) getBlock(pos BlockPos, dx, dy, dz int) blockInfo {
	bx, by, bz := pos.X+dx, pos.Y+dy, pos.Z+dz
	bp := BlockPos{X: bx, Y: by, Z: bz}
	if m.blockCache != nil {
		if bi, ok := m.blockCache[bp]; ok {
			return bi
		}
	}
	st, loaded := m.w.GetBlockStateChecked(bx, by, bz)
	if !loaded {
		bi := blockInfo{pos: bp, height: float64(by)}
		if m.blockCache != nil && len(m.blockCache) < 65536 {
			m.blockCache[bp] = bi
		}
		return bi
	}
	cacheable := m.blockCache != nil && len(m.blockCache) < 65536
	flags := proto.BlockFlagsByState(st)
	name := proto.BlockNameByState(st)
	avoid := isBlockToAvoid(name)
	climbable := world.IsClimbable(name)
	liquid := isWaterLike(name) || name == "lava" || proto.IsStateWaterlogged(st)
	fence := world.IsFenceOrWall(name)
	openable := isOpenableBlock(name)
	carpet := isCarpetLike(name)
	anyDoor := isAnyDoor(name)
	fenceGate := world.IsFenceGate(name)
	trapdoor := proto.BlockHasTag(name, proto.BlockTagTrapdoor)
	isOpenPortal := (anyDoor || fenceGate || trapdoor) && proto.IsStateOpen(st)

	passable := world.IsPassable(name) || isOpenPortal
	if name == "snow" {
		if ((flags & proto.BlockFlagSnowMask) >> proto.BlockFlagSnowShift) >= 2 {
			passable = false
		}
	}
	safe := (passable || climbable || carpet) && !avoid
	physical := !passable && !avoid && !fence && !anyDoor && !fenceGate

	h := float64(by)
	if name == "snow" {
		if layers := (flags & proto.BlockFlagSnowMask) >> proto.BlockFlagSnowShift; layers >= 2 {
			if layers >= 8 {
				h = float64(by) + 1.0
			} else {
				h = float64(by) + float64(layers-1)/8.0
			}
		}
	} else if proto.IsStateDoubleSlab(st) || (world.IsSlab(name) && flags&proto.BlockFlagSlabTop != 0) {
		h = float64(by) + 1.0
	} else if colH := blockCollisionHeightState(st); colH > 0 {
		h = float64(by) + colH
	} else if carpet {
		h = float64(by) + 0.0625
	}

	bi := blockInfo{
		pos:       bp,
		name:      name,
		safe:      safe,
		physical:  physical,
		liquid:    liquid,
		climbable: climbable,
		openable:  openable,
		height:    h,
	}
	if cacheable {
		m.blockCache[bp] = bi
	}
	return bi
}

const nonDiggableBlockTags = proto.BlockTagDoor |
	proto.BlockTagTrapdoor |
	proto.BlockTagFence |
	proto.BlockTagFenceGate |
	proto.BlockTagWall |
	proto.BlockTagSlab |
	proto.BlockTagStairs |
	proto.BlockTagBed |
	proto.BlockTagSign |
	proto.BlockTagBanner |
	proto.BlockTagButton |
	proto.BlockTagPressurePlate |
	proto.BlockTagRail |
	proto.BlockTagCarpet |
	proto.BlockTagWool |
	proto.BlockTagShulkerBox |
	proto.BlockTagCopperChest |
	proto.BlockTagLantern |
	proto.BlockTagCampfire |
	proto.BlockTagCauldron |
	proto.BlockTagCandle |
	proto.BlockTagOre |
	proto.BlockTagAnvil |
	proto.BlockTagFlowerPot |
	proto.BlockTagIce

// isSafeDiggableTerrain uses MC 26.4.1 official terrain tags + BlockDigSpecs hardness + BlockRuntimeProps
// so ALL natural terrain & canopies across every biome are diggable while player builds & block entities stay protected.
func isSafeDiggableTerrain(name string) bool {
	if !world.IsSolid(name) || proto.BlockHasTag(name, nonDiggableBlockTags) {
		return false
	}
	if world.IsContainer(name) || world.IsFurnace(name) || world.IsWorkstation(name) ||
		world.HasBlockEntity(name) || world.IsDamageHazard(name) || world.IsMovementTrap(name) {
		return false
	}
	spec, ok := world.BlockDigSpecs[name]
	if !ok || spec.Flags&world.DigFlagUnbreakable != 0 || spec.Hardness <= 0 || spec.Hardness > 3.5 {
		return false
	}
	if world.IsNaturalTerrain(name) {
		return true
	}
	return name == "nether_bricks" || name == "red_nether_bricks"
}

func isFallingBlock(name string) bool {
	return proto.BlockHasTag(name, proto.BlockTagFalling)
}

// safeToBreak ensures digging never breaches adjacent lava/water pockets or triggers falling blocks.
func (m *Movements) safeToBreak(b blockInfo) bool {
	if !b.physical || !isSafeDiggableTerrain(b.name) {
		return false
	}
	if m.FailedBlocks[b.pos] {
		return false
	}
	// Never break a block touching lava, and normally avoid breaching water pockets too.
	// Exception (AllowWaterBreak): when the player is already submerged in a flooded cave,
	// digging through water-adjacent stone can no longer flood a dry area and is needed to escape.
	for _, off := range [5][3]int{{1, 0, 0}, {-1, 0, 0}, {0, 0, 1}, {0, 0, -1}, {0, 1, 0}} {
		nb := m.getBlock(b.pos, off[0], off[1], off[2])
		if nb.liquid || nb.name == "lava" {
			if nb.name == "lava" {
				return false
			}
			if !m.AllowWaterBreak {
				return false
			}
		}
		if off[1] == 1 && isFallingBlock(nb.name) {
			return false
		}
		// Baritone avoidUpdatingFallingBlocks: don't break a block next to an unsupported falling block.
		if off[1] == 0 && isFallingBlock(nb.name) {
			belowNb := m.getBlock(nb.pos, 0, -1, 0)
			if !belowNb.physical {
				return false
			}
		}
	}
	// Never break ice (melts into water), infested blocks (spawns silverfish), or pointed_dripstone.
	if b.name == "ice" || strings.HasPrefix(b.name, "infested_") || b.name == "pointed_dripstone" {
		return false
	}
	return true
}

func (m *Movements) digBlockCost(pos BlockPos) float64 {
	if m.BreakCostFn != nil {
		if ticks := m.BreakCostFn(pos.X, pos.Y, pos.Z); ticks > 0 {
			// Convert break ticks (~4.6 ticks = 1 walk block) + mild safety overhead.
			return 2.0 + ticks/4.6
		}
	}
	return m.DigCost
}

// safeOrBreak mirrors Movements.safeOrBreak in mineflayer-pathfinder.
func (m *Movements) safeOrBreak(b blockInfo, toBreak *[]BlockPos) float64 {
	if b.safe {
		return 0
	}
	if m.CanDig && toBreak != nil && m.safeToBreak(b) {
		*toBreak = append(*toBreak, b.pos)
		return m.digBlockCost(b.pos)
	}
	return 100
}

// passOrOpen checks if block b is safe to walk through, openable (door/gate), or safely diggable.
func (m *Movements) passOrOpen(b blockInfo, toPlace *[]placeAction, toBreak *[]BlockPos) float64 {
	if b.safe {
		return 0
	}
	if m.CanOpenDoors && b.openable {
		// Avoid duplicate useOne actions on the same XZ column (e.g. door lower + upper half).
		for _, act := range *toPlace {
			if act.useOne && act.pos.X == b.pos.X && act.pos.Z == b.pos.Z {
				return 0
			}
		}
		*toPlace = append(*toPlace, placeAction{pos: b.pos, useOne: true})
		return 0.5
	}
	if m.CanDig && toBreak != nil && m.safeToBreak(b) {
		*toBreak = append(*toBreak, b.pos)
		return m.digBlockCost(b.pos)
	}
	return 100
}

// effectiveStandingHeight returns the standing surface Y for node, accounting for water buoyancy,
// ladders, and parent-move scaffolded floor blocks at (node.X, node.Y-1, node.Z).
func (m *Movements) effectiveStandingHeight(node BlockPos, block0 blockInfo) float64 {
	cur := m.getBlock(node, 0, 0, 0)
	if !block0.physical {
		if cur.liquid || cur.climbable || m.CanPlace {
			return float64(node.Y)
		}
	}
	return block0.height
}

func isScaffoldReplaceable(w *world.World, b blockInfo, allowLava bool) bool {
	if b.name != "air" && b.name != "cave_air" && b.name != "void_air" &&
		b.name != "fire" && !isWaterLike(b.name) && !(allowLava && b.name == "lava") {
		return false
	}
	if isWaterLike(b.name) && IsProtectedWaterChannel(w, b.pos.X, b.pos.Y, b.pos.Z) {
		return false
	}
	return true
}

// ceilingClearance evaluates true vertical headroom from standY up to block b's bottom collision surface:
//   - >= PlayerHeight (1.8m): clears standing with needSneak=false
//   - >= PlayerSneakHeight (1.5m): clears crouching with needSneak=true (e.g. top half-slab, standing on bottom slab/stair)
func (m *Movements) ceilingClearance(standY float64, b blockInfo) (clears bool, needSneak bool) {
	if b.safe {
		return true, false
	}
	if m.w == nil || !m.w.HasChunkAt(b.pos.X, b.pos.Z) || isBlockToAvoid(b.name) || b.liquid {
		return false, false
	}
	st := m.w.GetBlockState(b.pos.X, b.pos.Y, b.pos.Z)
	nm := proto.BlockNameByState(st)
	fl := proto.BlockFlagsByState(st)
	minY, _, solid := blockCollisionBounds(nm, fl)
	if !solid {
		return true, false
	}
	// Upside-down stairs (half=top) have a 0.5m upper base across half the cell, giving 1.5m crouch clearance on the open half.
	if proto.BlockHasTag(nm, proto.BlockTagStairs) && fl&proto.BlockFlagHalfTop != 0 {
		minY = 0.5
	}
	gap := (float64(b.pos.Y) + minY) - standY
	if gap >= PlayerHeight-1e-4 {
		return true, false
	}
	if gap >= PlayerSneakHeight-1e-4 {
		return true, true
	}
	return false, false
}

// getMoveForward mirrors Movements.getMoveForward in lib/movements.js.
func (m *Movements) getMoveForward(node BlockPos, dir [2]int, neighbors *[]Move) {
	blockB := m.getBlock(node, dir[0], 1, dir[1])
	blockC := m.getBlock(node, dir[0], 0, dir[1])
	blockD := m.getBlock(node, dir[0], -1, dir[1])

	cost := 1.0 // move cost
	var toBreak []BlockPos
	var toPlace []placeAction
	needSneak := false
	placedFloor := false

	if !blockD.physical && !blockC.liquid && !blockC.climbable {
		if !m.CanPlace || m.FailedBlocks[blockD.pos] {
			return // no scaffolding blocks or block previously failed placement
		}
		if !isScaffoldReplaceable(m.w, blockD, true) {
			return
		}
		toPlace = append(toPlace, placeAction{pos: blockD.pos, useOne: false})
		cost += m.PlaceCost
		placedFloor = true
	}

	// Open doors/fence gates at feet first so upper door half reuses the same door column.
	cost += m.passOrOpen(blockC, &toPlace, &toBreak)
	if cost > 100 {
		return
	}

	standY := float64(blockC.pos.Y)
	if !placedFloor && blockD.physical && blockD.height > standY {
		standY = blockD.height
	}
	if len(toBreak) == 0 && blockC.height > standY {
		standY = blockC.height
	}
	if !blockB.openable && !blockC.liquid {
		if clears, sneak := m.ceilingClearance(standY, blockB); clears {
			if sneak {
				needSneak = true
				cost += 0.6
			}
		} else {
			cost += m.passOrOpen(blockB, &toPlace, &toBreak)
			if cost > 100 {
				return
			}
		}
	} else {
		cost += m.passOrOpen(blockB, &toPlace, &toBreak)
		if cost > 100 {
			return
		}
	}

	curLiquid := m.getBlock(node, 0, 0, 0).liquid
	if curLiquid {
		cost += m.LiquidCost
	} else if blockC.liquid {
		cost += 10.0
	}

	*neighbors = append(*neighbors, Move{
		pos:     blockC.pos,
		cost:    cost,
		toBreak: toBreak,
		toPlace: toPlace,
		sneak:   needSneak,
	})
}

// getMoveJumpUp mirrors Movements.getMoveJumpUp in lib/movements.js,
// upgraded with diagonal step & free-standing sky-staircase block placement ([blockC] or [blockD, blockC]).
func (m *Movements) getMoveJumpUp(node BlockPos, dir [2]int, neighbors *[]Move) {
	blockA := m.getBlock(node, 0, 2, 0)
	blockH := m.getBlock(node, dir[0], 2, dir[1])
	blockB := m.getBlock(node, dir[0], 1, dir[1])
	blockC := m.getBlock(node, dir[0], 0, dir[1])

	cost := 2.0 // move cost (move+jump)
	var toBreak []BlockPos
	var toPlace []placeAction

	block0 := m.getBlock(node, 0, -1, 0)
	placedStep := false
	if !blockC.physical {
		cur := m.getBlock(node, 0, 0, 0)
		if !m.CanPlace || m.FailedBlocks[blockC.pos] || cur.liquid || cur.climbable {
			return
		}
		if !isScaffoldReplaceable(m.w, blockC, false) {
			return
		}
		blockD := m.getBlock(node, dir[0], -1, dir[1])
		if !blockD.physical {
			if m.FailedBlocks[blockD.pos] || !isScaffoldReplaceable(m.w, blockD, true) {
				return
			}
			toPlace = append(toPlace, placeAction{pos: blockD.pos, useOne: false})
			cost += m.PlaceCost
		}
		toPlace = append(toPlace, placeAction{pos: blockC.pos, useOne: false})
		cost += m.PlaceCost
		placedStep = true
	}

	baseH := m.effectiveStandingHeight(node, block0)
	stepTopH := blockC.height
	if placedStep {
		stepTopH = float64(blockC.pos.Y) + 1.0
	}
	if stepTopH-baseH > 1.2 {
		return // Too high to jump (excludes fences/walls at 1.5 and full-block jumps from half-slabs)
	}
	if !placedStep && blockC.name == "farmland" && !m.RetreatSafe {
		cost += 35.0
	}

	needSneak := false
	// Check both node.Y+1 (for bottom-slab start nodes where head is in dy=1) and blockA (node.Y+2):
	// ascending to stepTopH keeps the trailing 0.10..0.30m of the 0.6m player AABB inside node's column
	// until feet reach stepTopH, so node's column MUST have clearance at standY = stepTopH!
	blockHead1 := m.getBlock(node, 0, 1, 0)
	if !blockHead1.safe {
		if clears1, sneak1 := m.ceilingClearance(stepTopH, blockHead1); clears1 && (!sneak1 || stepTopH-baseH <= StepHeight) {
			if sneak1 {
				needSneak = true
			}
		} else {
			cost += m.safeOrBreak(blockHead1, &toBreak)
			if cost > 100 {
				return
			}
		}
	}
	isLowAutoStep := !placedStep && (stepTopH-baseH <= StepHeight ||
		IsFrontBottomStairStep(m.w, blockC.pos.X, blockC.pos.Y, blockC.pos.Z, float64(dir[0]), float64(dir[1])))
	if isLowAutoStep {
		// Low slab (<=0.6m) or front-facing bottom stair climbs via StepHeight without a 1.25m jump arc,
		// but still requires full body clearance at stepTopH before the trailing AABB edge exits node.
		if clears, sneak := m.ceilingClearance(stepTopH, blockA); clears {
			if sneak {
				needSneak = true
				cost += 0.4
			}
		} else {
			cost += m.safeOrBreak(blockA, &toBreak)
			if cost > 100 {
				return
			}
		}
	} else if clears, sneak := m.ceilingClearance(stepTopH, blockA); clears && !sneak {
		// Full vertical jump requires standing jump clearance (>= stepTopH + 1.8m) above takeoff node.
	} else {
		cost += m.safeOrBreak(blockA, &toBreak)
		if cost > 100 {
			return
		}
	}
	cost += m.passOrOpen(blockB, &toPlace, &toBreak)
	if cost > 100 {
		return
	}
	if !blockH.openable {
		if clears, sneak := m.ceilingClearance(stepTopH, blockH); clears {
			if sneak {
				needSneak = true
				cost += 0.6
			}
		} else {
			cost += m.passOrOpen(blockH, &toPlace, &toBreak)
			if cost > 100 {
				return
			}
		}
	} else {
		cost += m.passOrOpen(blockH, &toPlace, &toBreak)
		if cost > 100 {
			return
		}
	}

	if m.getBlock(node, 0, 0, 0).liquid {
		cost += m.LiquidCost
	}

	*neighbors = append(*neighbors, Move{
		pos:     blockB.pos,
		cost:    cost,
		toBreak: toBreak,
		toPlace: toPlace,
		sneak:   needSneak,
	})
}

// getMoveDiagonal mirrors Movements.getMoveDiagonal in lib/movements.js,
// allowing diagonal step-up onto stairs/slabs (e.g. End City spiral staircases) when corner clearance holds.
func (m *Movements) getMoveDiagonal(node BlockPos, dir [2]int, neighbors *[]Move) {
	// Never cut diagonally into or out of a door / fence-gate / trapdoor cell:
	// their 0.1875 leaf and doorframe require cardinal alignment.
	curBlk := m.getBlock(node, 0, 0, 0)
	if isPortalShapeBlock(curBlk.name) {
		return
	}
	cost := math.Sqrt2

	y := 0
	block0 := m.getBlock(node, 0, -1, 0)
	baseH := m.effectiveStandingHeight(node, block0)
	blockC := m.getBlock(node, dir[0], 0, dir[1])
	if blockC.physical {
		// Allow diagonal step-up ONLY onto low slabs (<= StepHeight = 0.6); stairs have 1.0m corner risers
		// and must be climbed cardinally so the player never snags or jumps under a corner overhang.
		isSteppable := world.IsSlab(blockC.name) && blockC.height > baseH && blockC.height-baseH <= StepHeight
		if !isSteppable {
			return
		}
		y = 1
	}
	dstBlk := m.getBlock(node, dir[0], y, dir[1])
	if isPortalShapeBlock(dstBlk.name) {
		return
	}

	// Corner 1: (0, y, dir.z)
	cost1 := 0.0
	blockB1 := m.getBlock(node, 0, y+1, dir[1])
	blockC1 := m.getBlock(node, 0, y, dir[1])
	blockD1 := m.getBlock(node, 0, y-1, dir[1])
	cost1 += m.safeOrBreak(blockB1, nil)
	cost1 += m.safeOrBreak(blockC1, nil)
	if blockD1.height-baseH > 1.2 {
		cost1 += m.safeOrBreak(blockD1, nil)
	}

	// Corner 2: (dir.x, y, 0)
	cost2 := 0.0
	blockB2 := m.getBlock(node, dir[0], y+1, 0)
	blockC2 := m.getBlock(node, dir[0], y, 0)
	blockD2 := m.getBlock(node, dir[0], y-1, 0)
	cost2 += m.safeOrBreak(blockB2, nil)
	cost2 += m.safeOrBreak(blockC2, nil)
	if blockD2.height-baseH > 1.2 {
		cost2 += m.safeOrBreak(blockD2, nil)
	}

	// Both corners must be clear to prevent AABB corner clipping.
	if cost1 >= 100 || cost2 >= 100 {
		return
	}
	cost += cost1 + cost2
	if cost > 100 {
		return
	}

	cost += m.safeOrBreak(m.getBlock(node, dir[0], y, dir[1]), nil)
	if cost > 100 {
		return
	}
	cost += m.safeOrBreak(m.getBlock(node, dir[0], y+1, dir[1]), nil)
	if cost > 100 {
		return
	}

	if m.getBlock(node, 0, 0, 0).liquid {
		cost += m.LiquidCost
	}

	blockD := m.getBlock(node, dir[0], -1, dir[1])
	if y == 1 { // Step up diagonally onto a <=0.6m slab
		if clears, sneak := m.ceilingClearance(blockC.height, m.getBlock(node, 0, 2, 0)); !clears || sneak {
			return
		}
		if clears, sneak := m.ceilingClearance(blockC.height, m.getBlock(node, dir[0], 2, dir[1])); !clears || sneak {
			return
		}
		cost += 1.0
		*neighbors = append(*neighbors, Move{
			pos:  BlockPos{X: blockC.pos.X, Y: blockC.pos.Y + 1, Z: blockC.pos.Z},
			cost: cost,
		})
	} else if blockD.physical || blockC.liquid {
		*neighbors = append(*neighbors, Move{
			pos:  blockC.pos,
			cost: cost,
		})
	} else if m.getBlock(node, dir[0], -2, dir[1]).physical || blockD.liquid {
		if !blockD.safe {
			return // don't self-immolate
		}
		dropFloor := m.getBlock(node, dir[0], -2, dir[1])
		if dropFloor.physical && dropFloor.name == "farmland" && !m.RetreatSafe {
			return // 1-block drop onto 0.9375 farmland has fallDistance 1.0625 > 0.5 and tramples crops
		}
		if !m.getBlock(node, 0, 0, 0).liquid && blockD.liquid {
			cost += 3.5
		}
		*neighbors = append(*neighbors, Move{
			pos:  BlockPos{X: blockC.pos.X, Y: blockC.pos.Y - 1, Z: blockC.pos.Z},
			cost: cost,
		})
	}
}

// getLandingBlock mirrors Movements.getLandingBlock in lib/movements.js.
// Returns the landing air/water block if within maxDropDown (or infinite water drop).
func (m *Movements) getLandingBlock(node BlockPos, dir [2]int) (blockInfo, bool) {
	blockLand := m.getBlock(node, dir[0], -2, dir[1])
	for blockLand.pos.Y > m.MinY {
		if !m.w.HasChunkAt(blockLand.pos.X, blockLand.pos.Z) {
			return blockInfo{}, false
		}
		if blockLand.liquid && blockLand.safe {
			return blockLand, true
		}
		if blockLand.physical {
			if blockLand.name == "farmland" && !m.RetreatSafe {
				// Any >= 1-block drop onto farmland exceeds vanilla's 0.5 fallDistance trample threshold.
				return blockInfo{}, false
			}
			landAirY := blockLand.pos.Y + 1
			if node.Y-landAirY <= m.MaxDropDown {
				return m.getBlock(blockLand.pos, 0, 1, 0), true
			}
			return blockInfo{}, false
		}
		if !blockLand.safe {
			return blockInfo{}, false
		}
		blockLand = m.getBlock(blockLand.pos, 0, -1, 0)
	}
	return blockInfo{}, false
}

// getMoveDropDown mirrors Movements.getMoveDropDown in lib/movements.js.
func (m *Movements) getMoveDropDown(node BlockPos, dir [2]int, neighbors *[]Move) {
	blockB := m.getBlock(node, dir[0], 1, dir[1])
	blockC := m.getBlock(node, dir[0], 0, dir[1])
	blockD := m.getBlock(node, dir[0], -1, dir[1])

	cost := 1.0 // move cost
	var toBreak []BlockPos
	var toPlace []placeAction

	blockLand, ok := m.getLandingBlock(node, dir)
	if !ok {
		return
	}
	if !m.InfiniteLiquidDropdownDistance && (node.Y-blockLand.pos.Y) > m.MaxDropDown {
		return // Don't drop down into deep water
	}

	cost += m.passOrOpen(blockC, &toPlace, &toBreak)
	if cost > 100 {
		return
	}
	cost += m.passOrOpen(blockB, &toPlace, &toBreak)
	if cost > 100 {
		return
	}
	cost += m.safeOrBreak(blockD, &toBreak)
	if cost > 100 {
		return
	}

	if blockC.liquid {
		return // dont go underwater
	}
	if !m.getBlock(node, 0, 0, 0).liquid && blockLand.liquid {
		// Dropping into a water pit is risky and often hard to climb out of; prefer land/stairs/bridges
		// unless water is genuinely required.
		cost += 14.0
	}
	if drop := node.Y - blockLand.pos.Y; drop >= 1 {
		// Any drop can trap the bot in a pit (needing jump/stairs/water-exit to get back out). A 1-block
		// drop previously cost only 1.0 — cheaper than walking around a single blocked tile (2 steps),
		// so A* repeatedly chose drop-ins over trivial detours. Price drops above flat detours.
		cost += 2.5 + float64(drop-1)*2.0
	}

	*neighbors = append(*neighbors, Move{
		pos:     blockLand.pos,
		cost:    cost,
		toBreak: toBreak,
		toPlace: toPlace,
	})
}

// getMoveDown mirrors Movements.getMoveDown in lib/movements.js, plus step-by-step ladder descent and safe dig-down.
func (m *Movements) getMoveDown(node BlockPos, neighbors *[]Move) {
	block0 := m.getBlock(node, 0, -1, 0)
	cost := 1.0
	var toBreak []BlockPos
	cost += m.safeOrBreak(block0, &toBreak)
	if cost > 100 {
		return
	}

	cur := m.getBlock(node, 0, 0, 0)

	// Ladder / climbable descent (1 block at a time so tall ladders work even when > maxDropDown).
	if len(toBreak) == 0 && (cur.climbable || block0.climbable) {
		*neighbors = append(*neighbors, Move{
			pos:  block0.pos,
			cost: 1.0,
		})
		return
	}

	if len(toBreak) == 0 && cur.liquid {
		// Allow controlled 1-block diving descent inside normal water columns,
		// but never plan downward through a bubble_column (soul-sand upward lift).
		if cur.name != "bubble_column" && block0.name != "bubble_column" && block0.liquid && block0.safe {
			*neighbors = append(*neighbors, Move{
				pos:  block0.pos,
				cost: 1.0 + m.LiquidCost,
			})
		}
		return
	}

	blockLand, ok := m.getLandingBlock(node, [2]int{0, 0})
	if !ok {
		return
	}

	*neighbors = append(*neighbors, Move{
		pos:     blockLand.pos,
		cost:    cost,
		toBreak: toBreak,
	})
}

// getMoveUp handles climbables, water swim-up (including digging flooded ceilings), and 1x1 pillaring
// (including digging headroom through a ceiling when CanDig is enabled).
func (m *Movements) getMoveUp(node BlockPos, neighbors *[]Move) {
	block1 := m.getBlock(node, 0, 0, 0)
	block2 := m.getBlock(node, 0, 2, 0)
	blockAbove := m.getBlock(node, 0, 1, 0)

	cost := 1.0
	var toBreak []BlockPos
	cost += m.safeOrBreak(block2, &toBreak)
	if cost > 100 {
		return
	}

	// Water swim-up: if the cell above is water (or we can break its ceiling and let adjacent water fill it),
	// rise one block.
	if block1.liquid && block1.safe {
		if blockAbove.safe && blockAbove.liquid {
			*neighbors = append(*neighbors, Move{
				pos:     BlockPos{X: node.X, Y: node.Y + 1, Z: node.Z},
				cost:    cost + m.LiquidCost,
				toBreak: toBreak,
			})
			return
		}
		if m.CanDig && m.safeToBreak(blockAbove) {
			cost += m.digBlockCost(blockAbove.pos)
			toBreak = append(toBreak, blockAbove.pos)
			*neighbors = append(*neighbors, Move{
				pos:     BlockPos{X: node.X, Y: node.Y + 1, Z: node.Z},
				cost:    cost + m.LiquidCost,
				toBreak: toBreak,
			})
			return
		}
	}

	if block1.climbable {
		*neighbors = append(*neighbors, Move{
			pos:     BlockPos{X: node.X, Y: node.Y + 1, Z: node.Z},
			cost:    cost,
			toBreak: toBreak,
		})
		return
	}

	// 1x1 pillar up when Allow1By1Towers & CanPlace are enabled (any expanded node already has solid footing).
	if m.Allow1By1Towers && m.CanPlace && !m.FailedBlocks[node] && block1.safe && node.Y < 318 {
		if !blockAbove.safe {
			if !(m.CanDig && m.safeToBreak(blockAbove)) {
				return
			}
			cost += m.digBlockCost(blockAbove.pos)
			toBreak = append(toBreak, blockAbove.pos)
		}
		*neighbors = append(*neighbors, Move{
			pos:     BlockPos{X: node.X, Y: node.Y + 1, Z: node.Z},
			cost:    cost + m.PlaceCost + 2.0,
			toBreak: toBreak,
			toPlace: []placeAction{{pos: node, useOne: false}},
		})
	}
}

// getMoveWaterExit allows stepping directly from a water surface cell (x,y,z)
// onto an adjacent shore block (x+dx, y+1, z+dz) without generating a floating air node.
func (m *Movements) getMoveWaterExit(node BlockPos, dir [2]int, neighbors *[]Move) {
	cur := m.getBlock(node, 0, 0, 0)
	if !cur.liquid || !cur.safe {
		return
	}
	blockAbove := m.getBlock(node, 0, 1, 0)
	if !blockAbove.safe || blockAbove.liquid {
		return
	}
	blockC := m.getBlock(node, dir[0], 0, dir[1])
	if !blockC.physical {
		return
	}
	blockB := m.getBlock(node, dir[0], 1, dir[1])
	blockH := m.getBlock(node, dir[0], 2, dir[1])
	var toPlace []placeAction
	var toBreak []BlockPos
	cost := 2.0 + m.LiquidCost
	if blockC.name == "farmland" && !m.RetreatSafe {
		cost += 35.0
	}
	// Exiting water raises the feet to the shore block's top while the trailing AABB edge is still
	// over the water column. Without enough vertical clearance in the TAKEOFF column (e.g. a 1-block
	// flooded tunnel with stone at node.Y+2), the swim/jump is physically blocked even though the
	// destination air cell looks valid. Require/dig that clearance so A* never plans an impossible exit.
	needSneak := false
	if clears, sneak := m.ceilingClearance(blockC.height, m.getBlock(node, 0, 2, 0)); clears {
		if sneak {
			needSneak = true
			cost += 0.4
		}
	} else {
		cost += m.safeOrBreak(m.getBlock(node, 0, 2, 0), &toBreak)
		if cost > 100 {
			return
		}
	}
	cost += m.passOrOpen(blockB, &toPlace, &toBreak)
	if cost > 100 {
		return
	}
	cost += m.passOrOpen(blockH, &toPlace, &toBreak)
	if cost > 100 {
		return
	}
	*neighbors = append(*neighbors, Move{
		pos:     blockB.pos,
		cost:    cost,
		toBreak: toBreak,
		toPlace: toPlace,
		sneak:   needSneak,
	})
}

// getMoveParkour allows clean 1-block horizontal gap jumps (distance 2 along a cardinal axis)
// when takeoff & landing footing are solid, headroom is clear, and the gap itself is open air/water
// (not lava/void), avoiding unnecessary 12-cost scaffolding or long detours.
func (m *Movements) getMoveParkour(node BlockPos, dir [2]int, neighbors *[]Move) {
	if !m.AllowParkour {
		return
	}
	cur := m.getBlock(node, 0, 0, 0)
	takeoffFloor := m.getBlock(node, 0, -1, 0)
	if cur.liquid || cur.climbable || !takeoffFloor.physical || takeoffFloor.name == "farmland" {
		return
	}
	// Require solid headroom above takeoff (y+2) and over the 1-block gap (y, y+1, y+2).
	if !m.getBlock(node, 0, 2, 0).safe {
		return
	}
	gapFloor := m.getBlock(node, dir[0], -1, dir[1])
	if gapFloor.physical || gapFloor.name == "lava" {
		return // already walkable or lava hazard below gap
	}
	if !m.getBlock(node, dir[0], 0, dir[1]).safe ||
		!m.getBlock(node, dir[0], 1, dir[1]).safe ||
		!m.getBlock(node, dir[0], 2, dir[1]).safe {
		return
	}
	// Never parkour over an End void chasm.
	if m.w != nil && m.w.DimName() == "the_end" && !m.getBlock(node, dir[0], -2, dir[1]).physical && !m.getBlock(node, dir[0], -3, dir[1]).physical {
		return
	}
	landFloor := m.getBlock(node, dir[0]*2, -1, dir[1]*2)
	if !landFloor.physical || landFloor.name == "farmland" {
		return
	}
	landFeet := m.getBlock(node, dir[0]*2, 0, dir[1]*2)
	landHead := m.getBlock(node, dir[0]*2, 1, dir[1]*2)
	if !landFeet.safe || !landHead.safe || landFeet.liquid {
		return
	}
	*neighbors = append(*neighbors, Move{
		pos:  landFeet.pos,
		cost: 2.6,
	})
}

// GetNeighbors mirrors Movements.getNeighbors in lib/movements.js.
func (m *Movements) GetNeighbors(node BlockPos) []Move {
	neighbors := make([]Move, 0, 16)

	for _, dir := range cardinalDirections {
		m.getMoveForward(node, dir, &neighbors)
		m.getMoveJumpUp(node, dir, &neighbors)
		m.getMoveDropDown(node, dir, &neighbors)
		m.getMoveWaterExit(node, dir, &neighbors)
		m.getMoveParkour(node, dir, &neighbors)
	}

	for _, dir := range diagonalDirections {
		m.getMoveDiagonal(node, dir, &neighbors)
	}

	m.getMoveDown(node, &neighbors)
	m.getMoveUp(node, &neighbors)

	// Filter out neighbors outside active world border.
	if len(neighbors) > 0 && m.w != nil {
		kept := neighbors[:0]
		for _, mv := range neighbors {
			if m.w.InWorldBorder(float64(mv.pos.X)+0.5, float64(mv.pos.Z)+0.5) {
				kept = append(kept, mv)
			}
		}
		neighbors = kept
	}

	// Apply Baritone-style hostile mob avoidance + environment terrain costs (lava/cliffs/underground/revisit).
	for i := range neighbors {
		if len(m.Avoidance) > 0 {
			if pen := avoidanceCost(neighbors[i].pos, m.Avoidance); pen > 0 {
				neighbors[i].cost += pen
			}
		}
		if epen := m.envPenalty(neighbors[i].pos); epen > 0 {
			neighbors[i].cost += epen
		}
	}

	return neighbors
}

// ============================================================================
// A* Search (1:1 translation of mineflayer-pathfinder/lib/astar.js)
// ============================================================================

type astarNode struct {
	data        Move
	g, h        float64
	f           float64
	remScaffold int
	parent      *astarNode
	index       int
}

type priorityQueue []*astarNode

func (pq priorityQueue) Len() int { return len(pq) }
func (pq priorityQueue) Less(i, j int) bool {
	if pq[i].f != pq[j].f {
		return pq[i].f < pq[j].f
	}
	// Tie-break toward the goal (smaller h) and deeper nodes (larger g) for faster convergence in 3D caves.
	if pq[i].h != pq[j].h {
		return pq[i].h < pq[j].h
	}
	return pq[i].g > pq[j].g
}
func (pq priorityQueue) Swap(i, j int) {
	pq[i], pq[j] = pq[j], pq[i]
	pq[i].index = i
	pq[j].index = j
}
func (pq *priorityQueue) Push(x any) {
	n := x.(*astarNode)
	n.index = len(*pq)
	*pq = append(*pq, n)
}
func (pq *priorityQueue) Pop() any {
	old := *pq
	n := len(old)
	item := old[n-1]
	old[n-1] = nil
	*pq = old[:n-1]
	return item
}

type astarResult struct {
	status         string // "success", "timeout", "noPath"
	cost           float64
	elapsed        time.Duration
	visitedNodes   int
	generatedNodes int
	path           []Move
}

var bestSoFarCoeffs = [7]float64{1.5, 2.0, 2.5, 3.0, 4.0, 5.0, 10.0}

type astarSearch struct {
	startTime time.Time
	startPos  BlockPos
	movements *Movements
	goal      Goal
	timeout   time.Duration
	maxNodes  int

	closedDataSet map[BlockPos]struct{}
	openHeap      priorityQueue
	openDataMap   map[BlockPos]*astarNode
	bestNode      *astarNode
	bestSoFar     [7]*astarNode
	bestHeuristic [7]float64
}

func newAStar(start Move, movements *Movements, goal Goal, timeout time.Duration, maxNodes int) *astarSearch {
	if timeout <= 0 {
		timeout = defaultThinkTimeout
	}
	if maxNodes <= 0 {
		maxNodes = 4000
	}
	startH := goal.Heuristic(start.pos)
	initScaf := movements.ScaffoldCount
	if initScaf <= 0 && movements.CanPlace {
		initScaf = 64 // fallback when caller didn't supply exact count
	}
	startNode := &astarNode{
		data:        start,
		g:           0,
		h:           startH,
		f:           startH,
		remScaffold: initScaf,
	}
	a := &astarSearch{
		startTime:     time.Now(),
		startPos:      start.pos,
		movements:     movements,
		goal:          goal,
		timeout:       timeout,
		maxNodes:      maxNodes,
		closedDataSet: make(map[BlockPos]struct{}, 512),
		openHeap:      make(priorityQueue, 0, 256),
		openDataMap:   make(map[BlockPos]*astarNode, 256),
		bestNode:      startNode,
	}
	for i := range bestSoFarCoeffs {
		a.bestSoFar[i] = startNode
		a.bestHeuristic[i] = startH
	}
	heap.Push(&a.openHeap, startNode)
	a.openDataMap[start.pos] = startNode
	return a
}

func (a *astarSearch) updateBestSoFar(n *astarNode) {
	if n.h < a.bestNode.h {
		a.bestNode = n
	}
	for i, coeff := range bestSoFarCoeffs {
		score := n.h + n.g/coeff
		if score < a.bestHeuristic[i] {
			a.bestHeuristic[i] = score
			a.bestSoFar[i] = n
		}
	}
}

func (a *astarSearch) pickBestPartial() *astarNode {
	// Baritone multi-coefficient selection: pick the lowest-coefficient bestSoFar that made
	// meaningful progress (> 4 blocks from start), avoiding extreme-cost detours.
	for i := range bestSoFarCoeffs {
		cand := a.bestSoFar[i]
		if cand != nil {
			dx := float64(cand.data.pos.X - a.startPos.X)
			dy := float64(cand.data.pos.Y - a.startPos.Y)
			dz := float64(cand.data.pos.Z - a.startPos.Z)
			if dx*dx+dy*dy+dz*dz >= 16.0 {
				return cand
			}
		}
	}
	return a.bestNode
}

func reconstructMoves(node *astarNode) []Move {
	var rev []Move
	for cur := node; cur != nil && cur.parent != nil; cur = cur.parent {
		rev = append(rev, cur.data)
	}
	if len(rev) == 0 {
		return nil
	}
	out := make([]Move, len(rev))
	for i := range rev {
		out[i] = rev[len(rev)-1-i]
	}
	return out
}

func (a *astarSearch) makeResult(status string, node *astarNode) astarResult {
	return astarResult{
		status:         status,
		cost:           node.g,
		elapsed:        time.Since(a.startTime),
		visitedNodes:   len(a.closedDataSet),
		generatedNodes: len(a.closedDataSet) + a.openHeap.Len(),
		path:           reconstructMoves(node),
	}
}

func (a *astarSearch) compute() astarResult {
	iters := 0
	for a.openHeap.Len() > 0 {
		if iters&63 == 0 && time.Since(a.startTime) > a.timeout {
			return a.makeResult("timeout", a.pickBestPartial())
		}
		if len(a.closedDataSet) >= a.maxNodes {
			return a.makeResult("timeout", a.pickBestPartial())
		}
		iters++

		node := heap.Pop(&a.openHeap).(*astarNode)
		if a.goal.IsEnd(node.data.pos) {
			return a.makeResult("success", node)
		}

		delete(a.openDataMap, node.data.pos)
		a.closedDataSet[node.data.pos] = struct{}{}

		neighbors := a.movements.GetNeighbors(node.data.pos)
		for _, neighborData := range neighbors {
			if _, closed := a.closedDataSet[neighborData.pos]; closed {
				continue
			}
			// Track remaining scaffolding blocks inside A* search state so we never plan
			// a bridge/pillar longer than the bot's actual inventory stack.
			placedCount := 0
			for _, act := range neighborData.toPlace {
				if !act.useOne {
					placedCount++
				}
			}
			nextScaf := node.remScaffold - placedCount
			if placedCount > 0 && nextScaf < 0 {
				continue
			}

			gFromThisNode := node.g + neighborData.cost
			h := a.goal.Heuristic(neighborData.pos)

			neighborNode, exists := a.openDataMap[neighborData.pos]
			if !exists {
				neighborNode = &astarNode{
					data:        neighborData,
					g:           gFromThisNode,
					h:           h,
					f:           gFromThisNode + h,
					remScaffold: nextScaf,
					parent:      node,
				}
				a.openDataMap[neighborData.pos] = neighborNode
				a.updateBestSoFar(neighborNode)
				heap.Push(&a.openHeap, neighborNode)
			} else if gFromThisNode < neighborNode.g {
				neighborNode.data = neighborData
				neighborNode.g = gFromThisNode
				neighborNode.h = h
				neighborNode.f = gFromThisNode + h
				neighborNode.remScaffold = nextScaf
				neighborNode.parent = node
				a.updateBestSoFar(neighborNode)
				heap.Fix(&a.openHeap, neighborNode.index)
			}
		}
	}
	return a.makeResult("noPath", a.pickBestPartial())
}

// ============================================================================
// Path Post-Processing & Follow State Machine (1:1 translation of index.js)
// ============================================================================

type pathWaypoint struct {
	pos     Vec3
	block   BlockPos
	toBreak []BlockPos
	toPlace []placeAction
	sneak   bool
}

// getPositionOnTopOf mirrors index.js getPositionOnTopOf(block).
func getPositionOnTopOf(w *world.World, x, y, z int) (Vec3, bool) {
	if !w.HasChunkAt(x, z) {
		return Vec3{}, false
	}
	st := w.GetBlockState(x, y, z)
	h := blockCollisionHeightState(st)
	if h <= 0 {
		return Vec3{}, false
	}
	return Vec3{
		X: float64(x) + 0.5,
		Y: float64(y) + h,
		Z: float64(z) + 0.5,
	}, true
}

func computeWaypointPos(w *world.World, bp BlockPos, descendingLadder bool, willBreakFeet bool) Vec3 {
	name := w.GetBlockName(bp.X, bp.Y, bp.Z)
	if isSafeWater(name) || (world.IsClimbable(name) && descendingLadder) {
		return Vec3{
			X: float64(bp.X) + 0.5,
			Y: float64(bp.Y),
			Z: float64(bp.Z) + 0.5,
		}
	}
	// If bp itself is scheduled to be broken before stepping into it, never stand on top of it (bp.Y+1).
	if !willBreakFeet {
		if top, ok := getPositionOnTopOf(w, bp.X, bp.Y, bp.Z); ok {
			return top
		}
	}
	if top, ok := getPositionOnTopOf(w, bp.X, bp.Y-1, bp.Z); ok {
		return top
	}
	return Vec3{
		X: float64(bp.X) + 0.5,
		Y: float64(bp.Y),
		Z: float64(bp.Z) + 0.5,
	}
}

// postProcessPath mirrors index.js postProcessPath(path).
func postProcessPath(w *world.World, moves []Move) []pathWaypoint {
	out := make([]pathWaypoint, len(moves))
	for i, mv := range moves {
		bp := mv.pos
		descendingLadder := i+1 < len(moves) && moves[i+1].pos.Y < bp.Y
		willBreakFeet := false
		for _, tb := range mv.toBreak {
			if tb == bp {
				willBreakFeet = true
				break
			}
		}
		wp := computeWaypointPos(w, bp, descendingLadder, willBreakFeet)
		out[i] = pathWaypoint{
			pos:     wp,
			block:   bp,
			toBreak: mv.toBreak,
			toPlace: mv.toPlace,
			sneak:   mv.sneak,
		}
	}
	return out
}

func distSq3(a, b Vec3) float64 {
	dx := a.X - b.X
	dy := a.Y - b.Y
	dz := a.Z - b.Z
	return dx*dx + dy*dy + dz*dz
}

// waypointReached mirrors index.js & lib/physics.js getReached:
// Math.abs(dx) <= 0.35 && Math.abs(dz) <= 0.35 && Math.abs(dy) < 1
func waypointReached(pos, target Vec3) bool {
	return math.Abs(target.X-pos.X) <= waypointHorizThreshold &&
		math.Abs(target.Z-pos.Z) <= waypointHorizThreshold &&
		math.Abs(target.Y-pos.Y) < waypointVertThreshold
}

// pathFromPlayer mirrors index.js pathFromPlayer(path).
func pathFromPlayer(pos Vec3, path []pathWaypoint) []pathWaypoint {
	if len(path) == 0 {
		return path
	}
	minI := 0
	minDist := math.MaxFloat64
	for i, wp := range path {
		if len(wp.toPlace) > 0 || len(wp.toBreak) > 0 {
			break
		}
		d := distSq3(pos, wp.pos)
		if d < minDist {
			minDist = d
			minI = i
		}
	}
	n1 := path[minI]
	reached := waypointReached(pos, n1.pos)
	if minI+1 < len(path) && len(n1.toPlace) == 0 && len(n1.toBreak) == 0 {
		n2 := path[minI+1]
		// Never shortcut past n1 via d12 > d2 across an elevation change (jump-up / drop-down) or sneak move:
		// dy=+1 inflates d12=1^2+1^2=2.0, which otherwise skips the flat pre-jump waypoint that exits a 2-block ceiling!
		sameElevation := math.Abs(n2.pos.Y-n1.pos.Y) <= 0.2 && math.Abs(n1.pos.Y-pos.Y) <= 0.35 && !n1.sneak
		d2 := distSq3(pos, n2.pos)
		d12 := distSq3(n1.pos, n2.pos)
		if reached || (sameElevation && d12 > d2) {
			minI++
		}
	}
	return path[minI:]
}

// fullStop mirrors index.js fullStop(): clears target and zeros horizontal velocity.
func (ctl *Controller) fullStop() {
	ctl.Stop()
	ctl.world.Mu.Lock()
	ctl.world.VX = 0
	ctl.world.VZ = 0
	ctl.world.Mu.Unlock()
}

// openDoorAt opens a closed wooden door or fence gate at bp when within 3.5 blocks.
// Keyed by 2D column [2]int{X, Z} and checks BlockFlagOpen so we never double-tap/close an already-open door.
func (ctl *Controller) openDoorAt(bp BlockPos, curPos Vec3, openedDoors map[[2]int]time.Time) bool {
	st := ctl.world.GetBlockState(bp.X, bp.Y, bp.Z)
	blk := proto.BlockNameByState(st)
	if !isOpenableBlock(blk) {
		return false
	}
	if proto.BlockFlagsByState(st)&proto.BlockFlagOpen != 0 {
		return false
	}
	col := [2]int{bp.X, bp.Z}
	if last, ok := openedDoors[col]; ok && time.Since(last) <= doorReopenCooldown {
		return false
	}
	doorCenter := Vec3{
		X: float64(bp.X) + 0.5,
		Y: float64(bp.Y) + 0.5,
		Z: float64(bp.Z) + 0.5,
	}
	eyePos := Vec3{X: curPos.X, Y: curPos.Y + 1.0, Z: curPos.Z}
	if math.Sqrt(distSq3(eyePos, doorCenter)) > doorInteractRange {
		return false
	}

	openedDoors[col] = time.Now()
	ctl.fullStop()
	ctl.LookAt(doorCenter.X, doorCenter.Y, doorCenter.Z)
	if ctl.client != nil {
		// Pick the horizontal face pointing back toward the player (2=North, 3=South, 4=West, 5=East).
		dx := curPos.X - doorCenter.X
		dz := curPos.Z - doorCenter.Z
		face := int32(1)
		if math.Abs(dx) >= math.Abs(dz) {
			if dx < 0 {
				face = 4 // West
			} else {
				face = 5 // East
			}
		} else {
			if dz < 0 {
				face = 2 // North
			} else {
				face = 3 // South
			}
		}
		_ = ctl.client.WritePacket(pk.Marshal(
			proto.C2SPlayUseItemOn,
			pk.VarInt(0), // main hand
			pk.Long(world.EncodeBlockPos(bp.X, bp.Y, bp.Z)),
			pk.VarInt(face),
			pk.Float(0.5), pk.Float(0.5), pk.Float(0.5),
			pk.Boolean(false), // inside
			pk.Boolean(false), // worldBorderHit
			pk.VarInt(ctl.NextSeq()),
		))
		// Wait up to 250ms for the server BlockUpdate to confirm the door is open before walking in.
		deadline := time.Now().Add(250 * time.Millisecond)
		for time.Now().Before(deadline) {
			if proto.BlockFlagsByState(ctl.world.GetBlockState(bp.X, bp.Y, bp.Z))&proto.BlockFlagOpen != 0 {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	return true
}

func (ctl *Controller) checkWaypointDoors(wp pathWaypoint, curPos Vec3, openedDoors map[[2]int]time.Time) bool {
	for _, act := range wp.toPlace {
		if act.useOne {
			if ctl.openDoorAt(act.pos, curPos, openedDoors) {
				return true
			}
		}
	}
	return ctl.openDoorAt(wp.block, curPos, openedDoors)
}

// GotoResult reports the outcome of a Goto navigation request.
type GotoResult struct {
	OK      bool      `json:"ok"`
	Arrived bool      `json:"arrived"`
	Moved   float64   `json:"moved"`
	Pos     [3]int    `json:"pos"`
	Reason  string    `json:"reason,omitempty"`
	Diag    *GotoDiag `json:"diag,omitempty"`
}

// GotoDiag carries structured, factual diagnostics when path following fails or stalls,
// so the brain can decide an alternative strategy (waypoints, mining, stairs, retreat, ...).
type GotoDiag struct {
	InWater       bool     `json:"in_water,omitempty"`
	Underground   bool     `json:"underground,omitempty"`
	RoofY         int      `json:"roof_y,omitempty"`
	Headroom      int      `json:"headroom"`
	NextBlock     [3]int   `json:"next_block,omitempty"`
	NextAction    string   `json:"next_action,omitempty"` // walk/jump/sneak/swim/break/place
	NextBreak     [][3]int `json:"next_break,omitempty"`
	NextPlace     [][3]int `json:"next_place,omitempty"`
	FailedBlocks  [][3]int `json:"failed_blocks,omitempty"`
	PathRemaining int      `json:"path_remaining,omitempty"`
	Replans       int      `json:"replans,omitempty"`
	NodesExpanded int      `json:"nodes_expanded,omitempty"`
	PlanMs        int64    `json:"plan_ms,omitempty"`
}

func (ctl *Controller) startBlockForPos(cx, cy, cz float64) BlockPos {
	px, py, pz := int(math.Floor(cx)), int(math.Floor(cy)), int(math.Floor(cz))
	dy := cy - float64(py)
	ctl.world.Mu.RLock()
	onGround := ctl.world.OnGround
	ctl.world.Mu.RUnlock()
	// Mirror index.js getPathFromTo: offset by +1 if standing on a non-full solid block (e.g. half-slab).
	if dy > 0.001 && onGround && blockCollisionHeight(ctl.world.GetBlockName(px, py, pz)) > 0 {
		py++
	}
	return BlockPos{X: px, Y: py, Z: pz}
}

func isPortalShapeBlock(name string) bool {
	return world.IsDoor(name) || world.IsFenceGate(name) || strings.HasSuffix(name, "_trapdoor")
}

func (ctl *Controller) isPortalWaypoint(wp pathWaypoint) bool {
	st := ctl.world.GetBlockState(wp.block.X, wp.block.Y, wp.block.Z)
	if isPortalShapeBlock(proto.BlockNameByState(st)) {
		return true
	}
	stHead := ctl.world.GetBlockState(wp.block.X, wp.block.Y+1, wp.block.Z)
	return isPortalShapeBlock(proto.BlockNameByState(stHead))
}

func ladderWallHugOffset(st int32) (float64, float64) {
	name := proto.BlockNameByState(st)
	if name != "ladder" && name != "vine" {
		return 0, 0
	}
	const hug = 0.20
	switch proto.StateFacing(st) {
	case "north":
		return 0, +hug // attached to south (+Z) wall
	case "south":
		return 0, -hug // attached to north (-Z) wall
	case "west":
		return +hug, 0 // attached to east (+X) wall
	case "east":
		return -hug, 0 // attached to west (-X) wall
	}
	return 0, 0
}

func (ctl *Controller) adjustedWaypointTarget(wp pathWaypoint) Vec3 {
	st := ctl.world.GetBlockState(wp.block.X, wp.block.Y, wp.block.Z)
	dx, dz := doorClearCenterOffset(st)
	if dx == 0 && dz == 0 {
		stHead := ctl.world.GetBlockState(wp.block.X, wp.block.Y+1, wp.block.Z)
		dx, dz = doorClearCenterOffset(stHead)
	}
	if dx == 0 && dz == 0 {
		dx, dz = ladderWallHugOffset(st)
	}
	return Vec3{X: wp.pos.X + dx, Y: wp.pos.Y, Z: wp.pos.Z + dz}
}

func waypointReachedTol(cur, target Vec3, horizTol float64) bool {
	dx := cur.X - target.X
	dz := cur.Z - target.Z
	dy := math.Abs(cur.Y - target.Y)
	return (dx*dx+dz*dz) <= horizTol*horizTol && dy <= waypointVertThreshold
}

// WakeUp sends MC 26.4.1 ServerboundPlayerCommand(STOP_SLEEPING=0) if the bot is currently
// lying in bed so subsequent movement packets are accepted by the server.
func (ctl *Controller) WakeUp() {
	if ctl.world == nil {
		return
	}
	ctl.world.Mu.Lock()
	wasSleeping := ctl.world.Sleeping
	eid := ctl.world.EntityID
	if wasSleeping {
		ctl.world.Sleeping = false
	}
	ctl.world.Mu.Unlock()
	if !wasSleeping || ctl.client == nil {
		return
	}
	_ = ctl.client.WritePacket(pk.Marshal(
		proto.C2SPlayPlayerCommand,
		pk.VarInt(eid),
		pk.VarInt(0), // MC 1.21.6+ / 26.4.1 STOP_SLEEPING
		pk.VarInt(0),
	))
	time.Sleep(120 * time.Millisecond)
}

// closePassedDoors closes wooden doors/fence gates that we opened once we have walked >1.4 blocks past them.
func (ctl *Controller) closePassedDoors(curPos Vec3, openedDoors map[[2]int]time.Time, openedDoorPos map[[2]int]BlockPos) {
	if ctl.client == nil || len(openedDoorPos) == 0 {
		return
	}
	for col, bp := range openedDoorPos {
		t, ok := openedDoors[col]
		if !ok || time.Since(t) < 600*time.Millisecond {
			continue
		}
		cx, cz := float64(bp.X)+0.5, float64(bp.Z)+0.5
		hDist := math.Hypot(curPos.X-cx, curPos.Z-cz)
		if hDist < 1.4 {
			continue
		}
		if hDist > 4.2 {
			delete(openedDoorPos, col)
			continue
		}
		st := ctl.world.GetBlockState(bp.X, bp.Y, bp.Z)
		blk := proto.BlockNameByState(st)
		if isOpenableBlock(blk) && proto.BlockFlagsByState(st)&proto.BlockFlagOpen != 0 {
			_ = ctl.client.WritePacket(pk.Marshal(
				proto.C2SPlayUseItemOn,
				pk.VarInt(0),
				pk.Long(world.EncodeBlockPos(bp.X, bp.Y, bp.Z)),
				pk.VarInt(1),
				pk.Float(0.5), pk.Float(0.5), pk.Float(0.5),
				pk.Boolean(false), pk.Boolean(false),
				pk.VarInt(ctl.NextSeq()),
			))
		}
		delete(openedDoorPos, col)
	}
}

func (ctl *Controller) snapshotPathStates(path []pathWaypoint) map[BlockPos]int32 {
	limit := len(path)
	if limit > 5 {
		limit = 5
	}
	states := make(map[BlockPos]int32, limit*3)
	for i := 0; i < limit; i++ {
		bp := path[i].block
		if len(path[i].toBreak) > 0 || len(path[i].toPlace) > 0 {
			continue
		}
		for dy := -1; dy <= 1; dy++ {
			p := BlockPos{X: bp.X, Y: bp.Y + dy, Z: bp.Z}
			states[p] = ctl.world.GetBlockState(p.X, p.Y, p.Z)
		}
	}
	return states
}

func (ctl *Controller) isPathInvalidated(expected map[BlockPos]int32) bool {
	for p, st := range expected {
		cur := ctl.world.GetBlockState(p.X, p.Y, p.Z)
		if cur != st {
			if isOpenableBlock(proto.BlockNameByState(st)) || isOpenableBlock(proto.BlockNameByState(cur)) {
				continue
			}
			return true
		}
	}
	return false
}

func shouldPreferSurface(w *world.World, start BlockPos, goal Goal, goalHint *BlockPos) bool {
	if w == nil {
		return false
	}
	if dim := w.DimName(); dim != "" && dim != "overworld" {
		return false
	}
	switch goal.(type) {
	case GoalXZ, GoalCompositeAny, GoalSurface:
		return true
	}
	if goalHint != nil && goalHint.Y >= 58 && !HasNaturalRoof(w, goalHint.X, goalHint.Y, goalHint.Z, 16) {
		return true
	}
	return start.Y >= 58 && !HasNaturalRoof(w, start.X, start.Y, start.Z, 16)
}

func (ctl *Controller) planTwoStage(startBlock BlockPos, goal Goal, goalHint *BlockPos, visited map[BlockPos]int, failedBlocks map[BlockPos]bool, forceTerrain bool) (astarResult, bool) {
	return ctl.planTwoStageWithTimeout(startBlock, goal, goalHint, visited, failedBlocks, forceTerrain, defaultThinkTimeout)
}

func (ctl *Controller) planTwoStageWithTimeout(startBlock BlockPos, goal Goal, goalHint *BlockPos, visited map[BlockPos]int, failedBlocks map[BlockPos]bool, forceTerrain bool, thinkTimeout time.Duration) (astarResult, bool) {
	if thinkTimeout <= 0 {
		thinkTimeout = defaultThinkTimeout
	}
	startH := goal.Heuristic(startBlock)
	inWaterNow := false
	if ctl.world != nil {
		ctl.world.Mu.RLock()
		wx, wy, wz := ctl.world.X, ctl.world.Y, ctl.world.Z
		ix, iy, iz := int(math.Floor(wx)), int(math.Floor(wy)), int(math.Floor(wz))
		feetB := ctl.world.GetBlockNameLocked(ix, iy, iz)
		headB := ctl.world.GetBlockNameLocked(ix, iy+1, iz)
		ctl.world.Mu.RUnlock()
		inWaterNow = isWaterLike(feetB) || isWaterLike(headB)
	}
	avoid := buildHostileAvoidance(ctl.world, goalHint)
	preferSurf := shouldPreferSurface(ctl.world, startBlock, goal, goalHint)
	retreatSafe := false
	if ctl.world != nil {
		ctl.world.Mu.RLock()
		retreatSafe = ctl.world.Retreating
		ctl.world.Mu.RUnlock()
	}

	var res astarResult
	usable := false
	endH1 := startH
	if !forceTerrain {
		movements := newDefaultMovements(ctl.world)
		movements.Avoidance = avoid
		movements.PreferSurface = preferSurf
		movements.RetreatSafe = retreatSafe
		movements.VisitedPenalty = visited
		if retreatSafe {
			movements.MaxDropDown = 2
		}
		res = newAStar(Move{pos: startBlock}, movements, goal, thinkTimeout, 6000).compute()
		if len(res.path) > 0 {
			endH1 = goal.Heuristic(res.path[len(res.path)-1].pos)
		}
		if res.status == "success" && len(res.path) > 0 {
			return res, true
		}
		usable = len(res.path) > 0 && endH1 < startH-1.5
	}

	// Stage 2 (Baritone-style dig/place/tower): whenever walk-only did NOT reach the goal
	// (including when it only found a short partial walk into a dead-end basalt crater!)
	// or when replanning after a stuck event, also evaluate terrain-modifying pathing and
	// pick it if it reaches the goal or advances strictly closer than walk-only!
	if ops := ctl.getBlockOps(); ops != nil {
		scafCount := 0
		if ops.ScaffoldCount != nil {
			scafCount = ops.ScaffoldCount()
		} else if ops.HasScaffold != nil && ops.HasScaffold() {
			scafCount = 64
		}
		hasScaf := ops.PlaceBlock != nil && scafCount > 0
		tm := newDefaultMovements(ctl.world)
		tm.Avoidance = avoid
		tm.PreferSurface = preferSurf
		tm.RetreatSafe = retreatSafe
		tm.VisitedPenalty = visited
		tm.FailedBlocks = failedBlocks
		tm.AllowWaterBreak = inWaterNow
		if retreatSafe {
			tm.MaxDropDown = 2
			// Never stop to dig/tower while fleeing lethal hostiles!
			tm.CanDig = false
			tm.CanPlace = false
			tm.Allow1By1Towers = false
		} else {
			tm.CanDig = ops.BreakBlock != nil
			tm.CanPlace = hasScaf
			tm.Allow1By1Towers = hasScaf
		}
		tm.ScaffoldCount = scafCount
		tm.BreakCostFn = ops.BreakCostTicks
		if tm.CanDig || tm.CanPlace {
			maxNodes2 := 8000
			timeout2 := thinkTimeout
			if forceTerrain || (goalHint != nil && math.Abs(float64(goalHint.Y-startBlock.Y)) >= 3) {
				maxNodes2 = 10000
				if timeout2 < 900*time.Millisecond {
					timeout2 = thinkTimeout * 2
					if timeout2 > 1200*time.Millisecond {
						timeout2 = 1200 * time.Millisecond
					}
				}
			}
			res2 := newAStar(Move{pos: startBlock}, tm, goal, timeout2, maxNodes2).compute()
			if len(res2.path) > 0 {
				endH2 := goal.Heuristic(res2.path[len(res2.path)-1].pos)
				usable2 := res2.status == "success" || endH2 < startH-1.5
				if res2.status == "success" {
					return res2, true
				}
				if usable2 && (!usable || forceTerrain || endH2 < endH1-0.8) {
					return res2, true
				}
			}
		}
	}
	return res, usable && len(res.path) > 0
}

// Goto walks the bot toward (gx, gy, gz) within rangeDist until arrival, stuck early-abort,
// damage/death interrupt, context cancellation, or optional positive timeout.
func (ctl *Controller) Goto(ctx context.Context, gx, gy, gz float64, rangeDist float64, timeout time.Duration) GotoResult {
	if rangeDist <= 0 {
		rangeDist = 1.2
	}
	gp := Vec3{X: gx, Y: gy, Z: gz}
	return ctl.GotoGoal(ctx, newGoalNear(gx, gy, gz, rangeDist), &gp, rangeDist, timeout)
}

const (
	navFailedTTL = 60 * time.Second
	navStuckTTL  = 90 * time.Second
)

// navFailSnapshots returns non-expired failed break/place blocks and recently-stuck cells.
func (ctl *Controller) navFailSnapshots(now time.Time) (map[BlockPos]bool, map[BlockPos]int) {
	ctl.navMu.Lock()
	defer ctl.navMu.Unlock()
	failed := make(map[BlockPos]bool)
	for bp, exp := range ctl.navFailed {
		if now.Before(exp) {
			failed[bp] = true
		} else {
			delete(ctl.navFailed, bp)
		}
	}
	visited := make(map[BlockPos]int)
	for bp, exp := range ctl.navStuck {
		if now.Before(exp) {
			visited[bp] = 4
		} else {
			delete(ctl.navStuck, bp)
		}
	}
	return failed, visited
}

func (ctl *Controller) markNavFailed(bp BlockPos) {
	if ctl == nil {
		return
	}
	ctl.navMu.Lock()
	if ctl.navFailed == nil {
		ctl.navFailed = make(map[BlockPos]time.Time)
	}
	ctl.navFailed[bp] = time.Now().Add(navFailedTTL)
	ctl.navDirty = true
	ctl.navMu.Unlock()
}

func (ctl *Controller) markNavStuck(bp BlockPos) {
	if ctl == nil {
		return
	}
	ctl.navMu.Lock()
	if ctl.navStuck == nil {
		ctl.navStuck = make(map[BlockPos]time.Time)
	}
	ctl.navStuck[bp] = time.Now().Add(navStuckTTL)
	ctl.navDirty = true
	ctl.navMu.Unlock()
}

// GotoGoal navigates toward any Goal implementation (GoalNear, GoalXZ, GoalCompositeAny,
// GoalInvert, GoalLookAtBlock) with hostility avoidance, 50ms path-cell invalidation,
// background lookahead path splicing, cooperative temporary reflex pausing, and door closing.
func (ctl *Controller) GotoGoal(ctx context.Context, goal Goal, goalPos *Vec3, rangeDist float64, timeout time.Duration) (ret GotoResult) {
	ctl.WakeUp()

	gotoStart := time.Now()
	sx, sy, sz := ctl.world.Pos()
	startPos := Vec3{X: sx, Y: sy, Z: sz}
	startBP := BlockPos{X: int(math.Floor(sx)), Y: int(math.Floor(sy)), Z: int(math.Floor(sz))}
	startUnderground, _ := IsUnderground(ctl.world, startBP)
	var goalHint *BlockPos
	var goalInt [3]int
	initDist := goal.Heuristic(startBP)
	if goalPos != nil {
		gp := BlockPos{X: int(math.Floor(goalPos.X)), Y: int(math.Floor(goalPos.Y)), Z: int(math.Floor(goalPos.Z))}
		goalHint = &gp
		goalInt = [3]int{gp.X, gp.Y, gp.Z}
		initDist = math.Sqrt(distSq3(startPos, *goalPos))
	}
	var (
		totalReplans       int
		totalNodesExpanded int
		totalPlanMs        int64
		blocksBroken       int
		blocksPlaced       int
	)

	ctl.world.Mu.RLock()
	startDmgSeq := ctl.world.DamageSeq
	startDeathSeq := ctl.world.DeathSeq
	startChatSeq := ctl.world.ChatSeq
	dimName := strings.TrimPrefix(ctl.world.Dimension, "minecraft:")
	if dimName == "" {
		dimName = "overworld"
	}
	ctl.world.Mu.RUnlock()

	// No-op navigation must not emit pathfind telemetry or run the whole planning loop:
	// internal tools (smelt wait polling, chest/craft proximity checks) call Goto repeatedly while
	// already in range; previously each poll created a fake pathfind row.
	if goalPos != nil && rangeDist > 0 && math.Sqrt(distSq3(startPos, *goalPos)) <= rangeDist {
		return GotoResult{OK: true, Arrived: true, Moved: 0, Pos: [3]int{startBP.X, startBP.Y, startBP.Z}}
	}
	if goal.IsEnd(startBP) {
		return GotoResult{OK: true, Arrived: true, Moved: 0, Pos: [3]int{startBP.X, startBP.Y, startBP.Z}}
	}
	var deadline time.Time
	hasDeadline := timeout > 0
	if hasDeadline {
		deadline = time.Now().Add(timeout)
	}
	sneakingForMagma := false
	sneakingForPath := false
	var path []pathWaypoint
	var failedBlocks map[BlockPos]bool
	defer func() {
		ctl.SetInGotoWalk(false)
		if sneakingForMagma || sneakingForPath {
			ctl.SetSneak(false)
		}
		ctl.fullStop()
		if ret.Reason == "stuck" || ret.Reason == "no_path" {
			px, py, pz := ctl.world.Pos()
			curBP := BlockPos{X: int(math.Floor(px)), Y: int(math.Floor(py)), Z: int(math.Floor(pz))}
			ctl.markNavStuck(curBP)
			// Also penalize the failed next waypoint itself so retries don't pick the same
			// stuck edge/corridor (e.g. farm<=>camp detour through a wet pit) over and over.
			if len(path) > 0 {
				nb := path[0].block
				if nb != curBP {
					ctl.markNavStuck(nb)
				}
			}
		}
		ctl.saveNavMemory()
		if !ret.OK || ret.Reason != "" {
			cx, cy, cz := ctl.world.Pos()
			ix, iy, iz := int(math.Floor(cx)), int(math.Floor(cy)), int(math.Floor(cz))
			feetB := ctl.world.GetBlockName(ix, iy, iz)
			headB := ctl.world.GetBlockName(ix, iy+1, iz)
			d := &GotoDiag{
				InWater:       isWaterLike(feetB) || isWaterLike(headB),
				Headroom:      0,
				PathRemaining: len(path),
				Replans:       totalReplans,
				NodesExpanded: totalNodesExpanded,
				PlanMs:        totalPlanMs,
			}
			under, roof := IsUnderground(ctl.world, BlockPos{X: ix, Y: iy, Z: iz})
			d.Underground, d.RoofY = under, roof
			for dy := 1; dy <= 8; dy++ {
				if world.IsSolid(ctl.world.GetBlockName(ix, iy+dy, iz)) {
					break
				}
				d.Headroom++
			}
			if len(path) > 0 {
				wp := path[0]
				d.NextBlock = [3]int{wp.block.X, wp.block.Y, wp.block.Z}
				switch {
				case len(wp.toBreak) > 0:
					d.NextAction = "break"
					for i, bp := range wp.toBreak {
						if i >= 3 {
							break
						}
						d.NextBreak = append(d.NextBreak, [3]int{bp.X, bp.Y, bp.Z})
					}
				case len(wp.toPlace) > 0:
					d.NextAction = "place"
					for i, act := range wp.toPlace {
						if i >= 3 {
							break
						}
						if !act.useOne {
							d.NextPlace = append(d.NextPlace, [3]int{act.pos.X, act.pos.Y, act.pos.Z})
						}
					}
				case wp.sneak:
					d.NextAction = "sneak"
				case d.InWater:
					d.NextAction = "swim"
				default:
					d.NextAction = "walk"
				}
			}
			for bp := range failedBlocks {
				if len(d.FailedBlocks) >= 5 {
					break
				}
				d.FailedBlocks = append(d.FailedBlocks, [3]int{bp.X, bp.Y, bp.Z})
			}
			ret.Diag = d
		}
		telemetry.Emit("pathfind", map[string]any{
			"dim":            dimName,
			"start":          [3]int{startBP.X, startBP.Y, startBP.Z},
			"goal":           goalInt,
			"dist":           math.Round(initDist*10) / 10,
			"moved":          ret.Moved,
			"underground":    startUnderground,
			"ok":             ret.OK,
			"arrived":        ret.Arrived,
			"reason":         ret.Reason,
			"replans":        totalReplans,
			"nodes_expanded": totalNodesExpanded,
			"plan_ms":        totalPlanMs,
			"exec_ms":        time.Since(gotoStart).Milliseconds(),
			"blocks_broken":  blocksBroken,
			"blocks_placed":  blocksPlaced,
		})
	}()

	var expectedStates map[BlockPos]int32
	lastNodeTime := time.Now()
	lastProgressTime := time.Now()
	lastProgressPos := startPos
	bestGoalH := goal.Heuristic(BlockPos{X: int(math.Floor(sx)), Y: int(math.Floor(sy)), Z: int(math.Floor(sz))})
	lastNetProgressTime := time.Now()
	stuckReplans := 0
	openedDoors := make(map[[2]int]time.Time)
	openedDoorPos := make(map[[2]int]BlockPos)
	persistFailed, persistStuck := ctl.navFailSnapshots(time.Now())
	visitedCounts := persistStuck
	if visitedCounts == nil {
		visitedCounts = make(map[BlockPos]int, 64)
	}
	failedBlocks = persistFailed
	if failedBlocks == nil {
		failedBlocks = make(map[BlockPos]bool)
	}
	lastVisitedCell := BlockPos{X: math.MinInt32}

	type spliceResult struct {
		anchor BlockPos
		wps    []pathWaypoint
	}
	var spliceCh chan spliceResult
	spliceRequestedAnchor := BlockPos{X: math.MinInt32}

	for {
		now := time.Now()
		// Cooperative temporary pause for high-priority non-lethal reflex (Baritone isTemporary).
		if ctl.IsTempPaused() {
			lastProgressTime = now
			lastNodeTime = now
			lastNetProgressTime = now
			select {
			case <-ctx.Done():
				return GotoResult{OK: false, Arrived: false, Reason: "cancelled"}
			case <-time.After(50 * time.Millisecond):
			}
			continue
		}

		cx, cy, cz := ctl.world.Pos()
		curPos := Vec3{X: cx, Y: cy, Z: cz}
		floored := BlockPos{X: int(math.Floor(cx)), Y: int(math.Floor(cy)), Z: int(math.Floor(cz))}
		if floored != lastVisitedCell {
			visitedCounts[floored]++
			lastVisitedCell = floored
		}

		distToGoal := goal.Heuristic(floored)
		if goalPos != nil {
			distToGoal = math.Sqrt(distSq3(curPos, *goalPos))
		}
		curH := goal.Heuristic(floored)
		moved := math.Sqrt(distSq3(curPos, startPos))
		movedRounded := math.Round(moved*10) / 10
		posInt := [3]int{floored.X, floored.Y, floored.Z}

		ctl.closePassedDoors(curPos, openedDoors, openedDoorPos)

		if (goalPos != nil && rangeDist > 0 && distToGoal <= rangeDist) || goal.IsEnd(floored) {
			return GotoResult{OK: true, Arrived: true, Moved: movedRounded, Pos: posInt}
		}
		if ctx.Err() != nil {
			return GotoResult{OK: false, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "cancelled"}
		}
		// Auto-sneak when currently standing on magma_block (vanilla MC takes 0 magma damage while sneaking!).
		belowCur := ctl.world.GetBlockName(floored.X, floored.Y-1, floored.Z)
		onMagma := belowCur == "magma_block"
		if onMagma && !sneakingForMagma {
			ctl.SetSneak(true)
			sneakingForMagma = true
		} else if !onMagma && sneakingForMagma {
			sneakingForMagma = false
			if !sneakingForPath {
				ctl.SetSneak(false)
			}
		}

		ctl.world.Mu.RLock()
		curDmgSeq := ctl.world.DamageSeq
		died := ctl.world.DeathSeq > startDeathSeq
		hurt := curDmgSeq > startDmgSeq
		onFireNow := ctl.world.OnFire
		hasEntityAttacker := ctl.world.LastDamageAttackerID != 0 && time.Since(ctl.world.LastDamageAt) <= 2*time.Second
		newChat := ctl.world.ChatSeq > startChatSeq
		ctl.world.Mu.RUnlock()
		passiveBurn := (onMagma || onFireNow) && !hasEntityAttacker
		if died || (hurt && !passiveBurn) {
			return GotoResult{OK: false, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "interrupted_by_damage"}
		}
		if hurt && passiveBurn {
			// Do NOT deadlock in place on magma_block or during 1s passive on-fire ticks:
			// consume the burn tick and keep walking to safety/water!
			startDmgSeq = curDmgSeq
		}
		if newChat {
			return GotoResult{OK: false, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "interrupted_by_message"}
		}
		if hasDeadline && now.After(deadline) {
			if moved >= 6.0 {
				return GotoResult{OK: true, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "progress_timeout"}
			}
			return GotoResult{OK: false, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "timeout"}
		}

		levitating := ctl.world != nil && ctl.world.EffectLevel(world.EffectLevitation) > 0
		if math.Sqrt(distSq3(curPos, lastProgressPos)) >= progressMoveThreshold || (levitating && math.Abs(curPos.Y-lastProgressPos.Y) >= 0.15) {
			lastProgressPos = curPos
			lastProgressTime = now
			stuckReplans = 0
		}
		if curH < bestGoalH-progressMoveThreshold {
			bestGoalH = curH
			lastNetProgressTime = now
		} else if levitating {
			// While under Shulker Levitation, vertical upward drift is involuntary: suppress false "stuck"
			// timeouts and keep steering horizontally toward high platforms / goals!
			lastNodeTime = now
			lastNetProgressTime = now
		}

		// 50ms event-driven path-cell invalidation: replan immediately when upcoming terrain changes.
		if len(path) > 0 && len(expectedStates) > 0 && ctl.isPathInvalidated(expectedStates) {
			path = nil
			expectedStates = nil
			spliceCh = nil
			lastNodeTime = now
			ctl.fullStop()
		}

		// Consume background lookahead splice result if ready.
		if spliceCh != nil {
			select {
			case sr := <-spliceCh:
				spliceCh = nil
				if len(sr.wps) > 0 && len(path) > 0 && path[len(path)-1].block == sr.anchor {
					path = append(path, sr.wps...)
					expectedStates = ctl.snapshotPathStates(path)
				}
			default:
			}
		}

		stuckDur := now.Sub(lastProgressTime)
		nodeDur := now.Sub(lastNodeTime)
		if stuckDur >= stuckAbortThreshold || now.Sub(lastNetProgressTime) >= 12*time.Second {
			return GotoResult{OK: false, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "stuck"}
		}
		if len(path) > 0 && stuckReplans == 0 && (nodeDur > stuckReplanThreshold || stuckDur >= stuckReplanThreshold) {
			stuckReplans++
			path = nil
			expectedStates = nil
			spliceCh = nil
			lastNodeTime = now
			ctl.fullStop()
		} else if len(path) > 0 && stuckReplans >= 1 && nodeDur > stuckReplanThreshold {
			return GotoResult{OK: false, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "stuck"}
		}

		if len(path) == 0 {
			startBlock := ctl.startBlockForPos(cx, cy, cz)
			res, usable := ctl.planTwoStage(startBlock, goal, goalHint, visitedCounts, failedBlocks, stuckReplans > 0)
			totalReplans++
			totalNodesExpanded += res.visitedNodes
			totalPlanMs += res.elapsed.Milliseconds()
			if !usable || len(res.path) == 0 {
				if moved >= 1.0 && distToGoal <= 1.5 {
					return GotoResult{OK: true, Arrived: true, Moved: movedRounded, Pos: posInt}
				}
				if stuckReplans > 0 {
					return GotoResult{OK: false, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "stuck"}
				}
				if moved >= 6.0 {
					return GotoResult{OK: true, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "partial_no_path"}
				}
				return GotoResult{OK: false, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "no_path"}
			}
			path = pathFromPlayer(curPos, postProcessPath(ctl.world, res.path))
			expectedStates = ctl.snapshotPathStates(path)
			spliceCh = nil
			spliceRequestedAnchor = BlockPos{X: math.MinInt32}
			lastNodeTime = time.Now()
			if len(path) == 0 {
				// Already within waypoint tolerance of path tail: treat as arrived if close,
				// otherwise backoff & cap retries so empty post-processed paths NEVER spin 9,500+ replans!
				if (goalPos != nil && rangeDist > 0 && distToGoal <= rangeDist) || goal.IsEnd(floored) || distToGoal <= 1.5 {
					return GotoResult{OK: true, Arrived: true, Moved: movedRounded, Pos: posInt}
				}
				stuckReplans++
				if stuckReplans >= 3 {
					return GotoResult{OK: false, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "stuck"}
				}
				select {
				case <-ctx.Done():
					return GotoResult{OK: false, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "cancelled"}
				case <-time.After(150 * time.Millisecond):
				}
				continue
			}
		}

		// Background lookahead replanning + path splicing when <= 6 waypoints remain.
		if len(path) > 0 && len(path) <= 6 && spliceCh == nil {
			tail := path[len(path)-1].block
			if !goal.IsEnd(tail) && tail != spliceRequestedAnchor {
				spliceRequestedAnchor = tail
				ch := make(chan spliceResult, 1)
				spliceCh = ch
				visitedSnap := make(map[BlockPos]int, len(visitedCounts))
				for k, v := range visitedCounts {
					visitedSnap[k] = v
				}
				failedSnap := make(map[BlockPos]bool, len(failedBlocks))
				for k, v := range failedBlocks {
					failedSnap[k] = v
				}
				go func(anchor BlockPos, vs map[BlockPos]int, fb map[BlockPos]bool) {
					res, ok := ctl.planTwoStage(anchor, goal, goalHint, vs, fb, false)
					if ok && len(res.path) > 0 {
						ch <- spliceResult{anchor: anchor, wps: postProcessPath(ctl.world, res.path)}
					} else {
						ch <- spliceResult{anchor: anchor}
					}
				}(tail, visitedSnap, failedSnap)
			}
		}

		if ops := ctl.getBlockOps(); ops != nil && (len(path[0].toBreak) > 0 || len(path[0].toPlace) > 0) {
			ctl.SetInGotoWalk(false)
			modified := false
			failedOp := false
			if len(path[0].toBreak) > 0 && ops.BreakBlock != nil {
				for _, bp := range path[0].toBreak {
					if !world.IsPassable(ctl.world.GetBlockName(bp.X, bp.Y, bp.Z)) {
						ctl.fullStop()
						if !ops.BreakBlock(ctx, bp.X, bp.Y, bp.Z) {
							failedBlocks[bp] = true
							ctl.markNavFailed(bp)
							failedOp = true
							break
						}
						blocksBroken++
						modified = true
					}
				}
				path[0].toBreak = nil
			}
			if !failedOp && len(path[0].toPlace) > 0 && ops.PlaceBlock != nil {
				var remaining []placeAction
				for _, act := range path[0].toPlace {
					if act.useOne {
						remaining = append(remaining, act)
						continue
					}
					if world.IsPassable(ctl.world.GetBlockName(act.pos.X, act.pos.Y, act.pos.Z)) {
						ctl.fullStop()
						edgeBridgePlace := act.pos.Y == floored.Y-1 &&
							(absInt(act.pos.X-floored.X)+absInt(act.pos.Z-floored.Z) == 1)
						if edgeBridgePlace {
							ctl.sneakNudgeTowardEdge(ctx, floored, act.pos)
						}
						okPlace := ops.PlaceBlock(ctx, act.pos.X, act.pos.Y, act.pos.Z)
						if edgeBridgePlace && !sneakingForMagma && !sneakingForPath {
							ctl.SetSneak(false)
						}
						if !okPlace {
							failedBlocks[act.pos] = true
							ctl.markNavFailed(act.pos)
							failedOp = true
							break
						}
						blocksPlaced++
						modified = true
					}
				}
				path[0].toPlace = remaining
			}
			if failedOp {
				path = nil
				expectedStates = nil
				spliceCh = nil
				stuckReplans++
				lastNodeTime = time.Now()
				if stuckReplans >= 3 {
					return GotoResult{OK: false, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "stuck"}
				}
				select {
				case <-ctx.Done():
					return GotoResult{OK: false, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "cancelled"}
				case <-time.After(150 * time.Millisecond):
				}
				continue
			}
			if modified {
				desc := len(path) > 1 && path[1].block.Y < path[0].block.Y
				path[0].pos = computeWaypointPos(ctl.world, path[0].block, desc, false)
				expectedStates = ctl.snapshotPathStates(path)
				nowMod := time.Now()
				lastProgressTime = nowMod
				lastNodeTime = nowMod
				lastNetProgressTime = nowMod
				continue
			}
		}

		nextPoint := path[0]
		nearDoor := ctl.isPortalWaypoint(nextPoint) || (len(path) > 1 && ctl.isPortalWaypoint(path[1]))
		nextTarget := ctl.adjustedWaypointTarget(nextPoint)
		horizTol := waypointHorizThreshold
		if nearDoor {
			horizTol = doorWayptHorizThreshold
		}
		if waypointReachedTol(curPos, nextTarget, horizTol) {
			lastNodeTime = now
			path = path[1:]
			expectedStates = ctl.snapshotPathStates(path)
			if len(path) == 0 {
				ctl.fullStop()
				if (goalPos != nil && rangeDist > 0 && distToGoal <= rangeDist) || goal.IsEnd(floored) {
					return GotoResult{OK: true, Arrived: true, Moved: movedRounded, Pos: posInt}
				}
				// Guard against 1-node partial-path spin (e.g. target block directly beneath feet):
				// never jump back into A* replanning with zero sleep when popping the final waypoint didn't reach goal.
				stuckReplans++
				if stuckReplans >= 3 {
					return GotoResult{OK: movedRounded >= 0.75, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "no_path"}
				}
				select {
				case <-ctx.Done():
					return GotoResult{OK: false, Arrived: false, Moved: movedRounded, Pos: posInt, Reason: "cancelled"}
				case <-time.After(60 * time.Millisecond):
				}
				continue
			}
			nextPoint = path[0]
			nextTarget = ctl.adjustedWaypointTarget(nextPoint)
		}

		doorOpened := ctl.checkWaypointDoors(nextPoint, curPos, openedDoors)
		if doorOpened {
			openedDoorPos[[2]int{nextPoint.block.X, nextPoint.block.Z}] = nextPoint.block
		} else if len(path) > 1 {
			doorOpened = ctl.checkWaypointDoors(path[1], curPos, openedDoors)
			if doorOpened {
				openedDoorPos[[2]int{path[1].block.X, path[1].block.Z}] = path[1].block
			}
		}
		if doorOpened {
			select {
			case <-ctx.Done():
			case <-time.After(50 * time.Millisecond):
			}
			continue
		}

		target := nextTarget
		if levitating && goalPos != nil && goalPos.Y >= cy-1.0 {
			// Ride Shulker Levitation smoothly toward elevated goal XZ (e.g. upper End City balcony/ledge)!
			target = Vec3{X: goalPos.X, Y: math.Max(goalPos.Y, cy+0.5), Z: goalPos.Z}
		}
		wantPathSneak := !levitating && (nextPoint.sneak || (len(path) > 1 && path[1].sneak && distSq3(curPos, nextTarget) < 1.44))
		if wantPathSneak && !sneakingForPath {
			ctl.SetSneak(true)
			sneakingForPath = true
		} else if !wantPathSneak && sneakingForPath {
			sneakingForPath = false
			if !sneakingForMagma {
				ctl.SetSneak(false)
			}
		}
		ctl.SetInGotoWalk(true)
		ctl.SetTarget(&target)

		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// sneakNudgeTowardEdge holds sneak (activating vanilla maybeBackOffFromEdge) and nudges the player
// slightly toward the outer edge of `floored` facing `targetLower` so side-face bridge/stair support
// placement has a direct unobstructed ray onto the outer face without any void fall risk.
func (ctl *Controller) sneakNudgeTowardEdge(ctx context.Context, floored, targetLower BlockPos) {
	if ctl == nil || ctl.world == nil {
		return
	}
	ctl.SetSneak(true)
	ctl.world.Mu.RLock()
	onGround := ctl.world.OnGround
	cy := ctl.world.Y
	ctl.world.Mu.RUnlock()
	if !onGround {
		return
	}
	ux := float64(targetLower.X - floored.X)
	uz := float64(targetLower.Z - floored.Z)
	cx0 := float64(floored.X) + 0.5
	cz0 := float64(floored.Z) + 0.5
	edgeTarget := Vec3{X: cx0 + ux*0.62, Y: cy, Z: cz0 + uz*0.62}
	ctl.SetTarget(&edgeTarget)
	deadline := time.Now().Add(150 * time.Millisecond)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		nx, _, nz := ctl.world.Pos()
		if (nx-cx0)*ux+(nz-cz0)*uz >= 0.36 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	ctl.fullStop()
}
