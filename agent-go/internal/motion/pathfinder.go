package motion

import (
	"container/heap"
	"context"
	"math"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent-go/internal/proto"
	"github.com/minorcell/moo-mc/agent-go/internal/world"
)

const (
	maxDropDown = 2
)

type BlockPos struct {
	X, Y, Z int
}

type astarNode struct {
	pos    BlockPos
	g, h   float64
	f      float64
	parent *astarNode
	index  int
}

type priorityQueue []*astarNode

func (pq priorityQueue) Len() int           { return len(pq) }
func (pq priorityQueue) Less(i, j int) bool { return pq[i].f < pq[j].f }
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

// heuristic computes 3D octile + vertical distance (matching mineflayer-pathfinder GoalNear).
func heuristic(a, b BlockPos) float64 {
	dx := math.Abs(float64(a.X - b.X))
	dz := math.Abs(float64(a.Z - b.Z))
	dy := math.Abs(float64(a.Y - b.Y))
	return math.Abs(dx-dz) + math.Min(dx, dz)*math.Sqrt2 + dy
}

func isHazardousBlock(name string) bool {
	switch name {
	case "lava", "fire", "soul_fire", "cactus", "magma_block",
		"sweet_berry_bush", "wither_rose", "campfire", "soul_campfire",
		"powder_snow", "cobweb":
		return true
	}
	return false
}

func isSafeWater(name string) bool {
	return isWaterLike(name)
}

// isClearSpace returns true if the player can safely occupy (x, y, z) (passable, climbable, water, or openable door/gate).
func isClearSpace(w *world.World, x, y, z int) bool {
	name := w.GetBlockName(x, y, z)
	if isHazardousBlock(name) {
		return false
	}
	return world.IsPassable(name) || world.IsDoor(name) || world.IsFenceGate(name)
}

// isHeadClear returns true if the player's head block can occupy (x, y, z).
func isHeadClear(w *world.World, x, y, z int) bool {
	name := w.GetBlockName(x, y, z)
	if isHazardousBlock(name) {
		return false
	}
	return world.IsPassable(name) || world.IsDoor(name)
}

// isPhysicalFloor returns true if (x, y, z) is a safe solid surface to stand on (excluding fences/walls and hazards).
func isPhysicalFloor(w *world.World, x, y, z int) bool {
	name := w.GetBlockName(x, y, z)
	if isHazardousBlock(name) || world.IsFenceOrWall(name) || world.IsDoor(name) || world.IsFenceGate(name) {
		return false
	}
	return world.IsSolid(name)
}

func blockFloorTop(w *world.World, x, y, z int) float64 {
	h := blockCollisionHeight(w.GetBlockName(x, y, z))
	return float64(y) + h
}

type moveCandidate struct {
	pos  BlockPos
	cost float64
}

var (
	cardinalDirs = [4][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}
	diagonalDirs = [4][2]int{{1, 1}, {1, -1}, {-1, 1}, {-1, -1}}
)

// getNeighbors is a 1:1 translation of mineflayer-pathfinder Movements.getNeighbors (without digging/placing).
func getNeighbors(w *world.World, cur BlockPos) []moveCandidate {
	neighbors := make([]moveCandidate, 0, 16)
	curFeet := w.GetBlockName(cur.X, cur.Y, cur.Z)
	curInWater := isSafeWater(curFeet)
	curClimb := world.IsClimbable(curFeet)
	curFloorTop := blockFloorTop(w, cur.X, cur.Y-1, cur.Z)

	// 1. Cardinal moves: forward, jump up, drop down
	for _, dir := range cardinalDirs {
		dx, dz := dir[0], dir[1]
		nx, nz := cur.X+dx, cur.Z+dz

		// 1a. Move Forward (dy = 0)
		if isClearSpace(w, nx, cur.Y, nz) && isHeadClear(w, nx, cur.Y+1, nz) {
			feetName := w.GetBlockName(nx, cur.Y, nz)
			belowName := w.GetBlockName(nx, cur.Y-1, nz)
			if isPhysicalFloor(w, nx, cur.Y-1, nz) || isSafeWater(feetName) || isSafeWater(belowName) || world.IsClimbable(feetName) {
				cost := 1.0
				if curInWater || isSafeWater(feetName) {
					cost += 1.5
				}
				if world.IsClimbable(feetName) {
					cost += 0.8
				}
				if world.IsDoor(feetName) || world.IsFenceGate(feetName) {
					cost += 0.6
				}
				neighbors = append(neighbors, moveCandidate{
					pos:  BlockPos{X: nx, Y: cur.Y, Z: nz},
					cost: cost,
				})
			}
		}

		// 1b. Jump Up (dy = +1)
		if isPhysicalFloor(w, nx, cur.Y, nz) &&
			isHeadClear(w, cur.X, cur.Y+2, cur.Z) &&
			isClearSpace(w, nx, cur.Y+1, nz) &&
			isHeadClear(w, nx, cur.Y+2, nz) {
			targetTop := blockFloorTop(w, nx, cur.Y, nz)
			// Check jump height feasibility (<= 1.25 blocks; excludes fences at 1.5)
			if targetTop-curFloorTop <= 1.25 {
				cost := 2.0
				feetName := w.GetBlockName(nx, cur.Y+1, nz)
				if curInWater || isSafeWater(feetName) {
					cost += 1.5
				}
				if world.IsDoor(feetName) || world.IsFenceGate(feetName) {
					cost += 0.6
				}
				neighbors = append(neighbors, moveCandidate{
					pos:  BlockPos{X: nx, Y: cur.Y + 1, Z: nz},
					cost: cost,
				})
			}
		}

		// 1c. Drop Down (dy = -1 .. -maxDropDown)
		if isHeadClear(w, nx, cur.Y+1, nz) && isClearSpace(w, nx, cur.Y, nz) && !isSafeWater(w.GetBlockName(nx, cur.Y, nz)) {
			for drop := 1; drop <= maxDropDown; drop++ {
				landY := cur.Y - drop
				if !isClearSpace(w, nx, landY, nz) {
					break
				}
				landFeet := w.GetBlockName(nx, landY, nz)
				if isSafeWater(landFeet) {
					neighbors = append(neighbors, moveCandidate{
						pos:  BlockPos{X: nx, Y: landY, Z: nz},
						cost: 1.0 + 0.4*float64(drop) + 1.5,
					})
					break
				}
				if isPhysicalFloor(w, nx, landY-1, nz) {
					cost := 1.0 + 0.4*float64(drop)
					if world.IsDoor(landFeet) || world.IsFenceGate(landFeet) {
						cost += 0.6
					}
					neighbors = append(neighbors, moveCandidate{
						pos:  BlockPos{X: nx, Y: landY, Z: nz},
						cost: cost,
					})
					break
				}
			}
		}
	}

	// 2. Safe Diagonal moves (both adjacent corner blocks must be passable so 0.6-wide AABB never clips)
	for _, dir := range diagonalDirs {
		dx, dz := dir[0], dir[1]
		nx, nz := cur.X+dx, cur.Z+dz

		c1x, c1z := cur.X+dx, cur.Z
		c2x, c2z := cur.X, cur.Z+dz

		// Check diagonal jump-up (dy = +1) if target block at cur.Y is solid floor
		if isPhysicalFloor(w, nx, cur.Y, nz) {
			targetTop := blockFloorTop(w, nx, cur.Y, nz)
			if targetTop-curFloorTop <= 1.25 &&
				isHeadClear(w, cur.X, cur.Y+2, cur.Z) &&
				isClearSpace(w, c1x, cur.Y+1, c1z) && isHeadClear(w, c1x, cur.Y+2, c1z) &&
				isClearSpace(w, c2x, cur.Y+1, c2z) && isHeadClear(w, c2x, cur.Y+2, c2z) &&
				isClearSpace(w, nx, cur.Y+1, nz) && isHeadClear(w, nx, cur.Y+2, nz) {
				cost := math.Sqrt2 + 1.0
				if curInWater {
					cost += 1.5
				}
				neighbors = append(neighbors, moveCandidate{
					pos:  BlockPos{X: nx, Y: cur.Y + 1, Z: nz},
					cost: cost,
				})
			}
			continue
		}

		// Both corners must be clear at cur.Y and cur.Y+1 for flat or drop-down diagonals
		if !isClearSpace(w, c1x, cur.Y, c1z) || !isHeadClear(w, c1x, cur.Y+1, c1z) ||
			!isClearSpace(w, c2x, cur.Y, c2z) || !isHeadClear(w, c2x, cur.Y+1, c2z) {
			continue
		}
		if !isClearSpace(w, nx, cur.Y, nz) || !isHeadClear(w, nx, cur.Y+1, nz) {
			continue
		}

		feetName := w.GetBlockName(nx, cur.Y, nz)
		// Diagonal flat (dy = 0)
		if isPhysicalFloor(w, nx, cur.Y-1, nz) || isSafeWater(feetName) {
			cost := math.Sqrt2
			if curInWater || isSafeWater(feetName) {
				cost += 1.5
			}
			if world.IsDoor(feetName) || world.IsFenceGate(feetName) {
				cost += 0.6
			}
			neighbors = append(neighbors, moveCandidate{
				pos:  BlockPos{X: nx, Y: cur.Y, Z: nz},
				cost: cost,
			})
		} else if isClearSpace(w, nx, cur.Y-1, nz) {
			// Diagonal drop-down by 1
			dropFeet := w.GetBlockName(nx, cur.Y-1, nz)
			if isPhysicalFloor(w, nx, cur.Y-2, nz) || isSafeWater(dropFeet) {
				cost := math.Sqrt2 + 0.4
				if curInWater || isSafeWater(dropFeet) {
					cost += 1.5
				}
				neighbors = append(neighbors, moveCandidate{
					pos:  BlockPos{X: nx, Y: cur.Y - 1, Z: nz},
					cost: cost,
				})
			}
		}
	}

	// 3. Vertical climb / swim up (dy = +1)
	if (curClimb || curInWater) && isHeadClear(w, cur.X, cur.Y+2, cur.Z) {
		upFeet := w.GetBlockName(cur.X, cur.Y+1, cur.Z)
		if world.IsClimbable(upFeet) || isSafeWater(upFeet) || isClearSpace(w, cur.X, cur.Y+1, cur.Z) {
			cost := 1.4
			if curInWater {
				cost = 1.8
			}
			neighbors = append(neighbors, moveCandidate{
				pos:  BlockPos{X: cur.X, Y: cur.Y + 1, Z: cur.Z},
				cost: cost,
			})
		}
	}

	// 4. Vertical climb / swim down (dy = -1)
	belowName := w.GetBlockName(cur.X, cur.Y-1, cur.Z)
	if (curClimb || curInWater || world.IsClimbable(belowName) || isSafeWater(belowName)) &&
		isClearSpace(w, cur.X, cur.Y-1, cur.Z) {
		cost := 1.4
		if isSafeWater(belowName) {
			cost = 1.8
		}
		neighbors = append(neighbors, moveCandidate{
			pos:  BlockPos{X: cur.X, Y: cur.Y - 1, Z: cur.Z},
			cost: cost,
		})
	}

	return neighbors
}

// FindPath computes a 3D A* path from start to within rangeDist of goal.
func FindPath(w *world.World, start, goal BlockPos, rangeDist float64, maxNodes int) []BlockPos {
	if maxNodes <= 0 {
		maxNodes = 4000
	}
	if rangeDist < 1.0 {
		rangeDist = 1.0
	}

	pq := &priorityQueue{}
	heap.Init(pq)
	startH := heuristic(start, goal)
	startNode := &astarNode{pos: start, g: 0, h: startH, f: startH}
	heap.Push(pq, startNode)

	openMap := map[BlockPos]*astarNode{start: startNode}
	closed := make(map[BlockPos]bool, 512)

	bestNode := startNode

	expanded := 0
	for pq.Len() > 0 && expanded < maxNodes {
		cur := heap.Pop(pq).(*astarNode)
		delete(openMap, cur.pos)
		if closed[cur.pos] {
			continue
		}
		closed[cur.pos] = true
		expanded++

		if cur.h < bestNode.h {
			bestNode = cur
		}
		if cur.h <= rangeDist {
			return reconstructPath(cur)
		}

		for _, nb := range getNeighbors(w, cur.pos) {
			if closed[nb.pos] {
				continue
			}
			tentativeG := cur.g + nb.cost
			h := heuristic(nb.pos, goal)

			existing, ok := openMap[nb.pos]
			if !ok {
				n := &astarNode{
					pos:    nb.pos,
					g:      tentativeG,
					h:      h,
					f:      tentativeG + h*1.05,
					parent: cur,
				}
				openMap[nb.pos] = n
				heap.Push(pq, n)
			} else if tentativeG < existing.g {
				existing.g = tentativeG
				existing.f = tentativeG + h*1.05
				existing.parent = cur
				heap.Fix(pq, existing.index)
			}
		}
	}

	// Return partial progress path if we got meaningfully closer
	if bestNode != startNode && bestNode.h < startH-1.5 {
		return reconstructPath(bestNode)
	}
	return nil
}

func reconstructPath(node *astarNode) []BlockPos {
	var rev []BlockPos
	for cur := node; cur != nil && cur.parent != nil; cur = cur.parent {
		rev = append(rev, cur.pos)
	}
	if len(rev) == 0 {
		return nil
	}
	out := make([]BlockPos, len(rev))
	for i := range rev {
		out[i] = rev[len(rev)-1-i]
	}
	return out
}

type GotoResult struct {
	OK      bool    `json:"ok"`
	Arrived bool    `json:"arrived"`
	Moved   float64 `json:"moved"`
	Pos     [3]int  `json:"pos"`
	Reason  string  `json:"reason,omitempty"`
}

func (ctl *Controller) maybeOpenDoorAt(wp BlockPos, openedDoors map[BlockPos]time.Time) {
	if ctl.client == nil {
		return
	}
	blk := ctl.world.GetBlockName(wp.X, wp.Y, wp.Z)
	if !world.IsDoor(blk) && !world.IsFenceGate(blk) {
		return
	}
	if time.Since(openedDoors[wp]) <= 4*time.Second {
		return
	}
	openedDoors[wp] = time.Now()
	_ = ctl.client.WritePacket(pk.Marshal(
		proto.C2SPlayUseItemOn,
		pk.VarInt(0), // main hand
		pk.Long(world.EncodeBlockPos(wp.X, wp.Y, wp.Z)),
		pk.VarInt(1), // top face
		pk.Float(0.5), pk.Float(0.5), pk.Float(0.5),
		pk.Boolean(false), // inside
		pk.Boolean(false), // worldBorderHit
		pk.VarInt(ctl.NextSeq()),
	))
}

// Goto walks the bot toward (gx, gy, gz) within rangeDist until arrival or timeout.
func (ctl *Controller) Goto(ctx context.Context, gx, gy, gz float64, rangeDist float64, timeout time.Duration) GotoResult {
	if rangeDist < 1.2 {
		rangeDist = 1.2
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	sx, sy, sz := ctl.world.Pos()
	deadline := time.Now().Add(timeout)
	defer ctl.Stop()

	goal := BlockPos{X: int(math.Floor(gx)), Y: int(math.Floor(gy)), Z: int(math.Floor(gz))}
	var path []BlockPos
	wpIdx := 0
	lastPlanAt := time.Time{}
	lastMoveCheckAt := time.Now()
	lastCheckPos := Vec3{X: sx, Y: sy, Z: sz}
	openedDoors := make(map[BlockPos]time.Time)

	for {
		cx, cy, cz := ctl.world.Pos()
		distToGoal := math.Sqrt((cx-gx)*(cx-gx) + (cy-gy)*(cy-gy) + (cz-gz)*(cz-gz))
		moved := math.Sqrt((cx-sx)*(cx-sx) + (cy-sy)*(cy-sy) + (cz-sz)*(cz-sz))
		posInt := [3]int{int(math.Round(cx)), int(math.Round(cy)), int(math.Round(cz))}

		if distToGoal <= rangeDist {
			return GotoResult{OK: true, Arrived: true, Moved: math.Round(moved*10) / 10, Pos: posInt}
		}
		if ctx.Err() != nil {
			return GotoResult{OK: false, Arrived: false, Moved: math.Round(moved*10) / 10, Pos: posInt, Reason: "cancelled"}
		}
		if time.Now().After(deadline) {
			if moved >= 6.0 {
				return GotoResult{OK: true, Arrived: false, Moved: math.Round(moved*10) / 10, Pos: posInt, Reason: "progress_timeout"}
			}
			return GotoResult{OK: false, Arrived: false, Moved: math.Round(moved*10) / 10, Pos: posInt, Reason: "timeout"}
		}

		// Plan or replan path
		if len(path) == 0 || wpIdx >= len(path) || time.Since(lastPlanAt) > 3*time.Second {
			start := BlockPos{X: int(math.Floor(cx)), Y: int(math.Floor(cy)), Z: int(math.Floor(cz))}
			path = FindPath(ctl.world, start, goal, rangeDist, 4500)
			wpIdx = 0
			lastPlanAt = time.Now()
			if len(path) == 0 {
				if moved >= 6.0 {
					return GotoResult{OK: true, Arrived: false, Moved: math.Round(moved*10) / 10, Pos: posInt, Reason: "partial_no_path"}
				}
				return GotoResult{OK: false, Arrived: false, Moved: math.Round(moved*10) / 10, Pos: posInt, Reason: "no_path"}
			}
		}

		wp := path[wpIdx]
		ctl.maybeOpenDoorAt(wp, openedDoors)
		if wpIdx+1 < len(path) {
			ctl.maybeOpenDoorAt(path[wpIdx+1], openedDoors)
		}

		tx, ty, tz := float64(wp.X)+0.5, float64(wp.Y), float64(wp.Z)+0.5
		ctl.SetTarget(&Vec3{X: tx, Y: ty, Z: tz})

		// Advance waypoint when reached
		horizDist := math.Hypot(cx-tx, cz-tz)
		vertDist := math.Abs(cy - ty)
		if horizDist < 0.45 && vertDist < 0.9 {
			wpIdx++
		}

		// Stuck detection & replanning
		if time.Since(lastMoveCheckAt) > 2000*time.Millisecond {
			stepMoved := math.Sqrt(
				(cx-lastCheckPos.X)*(cx-lastCheckPos.X) +
					(cy-lastCheckPos.Y)*(cy-lastCheckPos.Y) +
					(cz-lastCheckPos.Z)*(cz-lastCheckPos.Z),
			)
			if stepMoved < 0.35 {
				path = nil
			}
			lastCheckPos = Vec3{X: cx, Y: cy, Z: cz}
			lastMoveCheckAt = time.Now()
		}

		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
}
