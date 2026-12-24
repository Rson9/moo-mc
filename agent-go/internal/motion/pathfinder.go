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

type BlockPos struct {
	X, Y, Z int
}

type astarNode struct {
	pos   BlockPos
	g, f  float64
	index int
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

func heuristic(a, b BlockPos) float64 {
	dx := float64(a.X - b.X)
	dy := float64(a.Y - b.Y)
	dz := float64(a.Z - b.Z)
	return math.Sqrt(dx*dx + dy*dy*1.5 + dz*dz)
}

func isWalkableNode(w *world.World, x, y, z int) (ok bool, cost float64) {
	feet := w.GetBlockName(x, y, z)
	head := w.GetBlockName(x, y+1, z)
	below := w.GetBlockName(x, y-1, z)

	if feet == "lava" || head == "lava" || below == "lava" || feet == "fire" || below == "cactus" || below == "magma_block" {
		return false, 0
	}

	feetClear := world.IsPassable(feet) || world.IsDoor(feet) || world.IsFenceGate(feet)
	headClear := world.IsPassable(head) || world.IsDoor(head)
	if !feetClear || !headClear {
		return false, 0
	}

	// Swimming node
	if world.IsLiquid(feet) || world.IsLiquid(below) {
		return true, 2.8
	}
	// Climbable node
	if world.IsClimbable(feet) {
		return true, 1.8
	}
	// Standing on solid ground (avoid standing on fences which are 1.5 blocks tall)
	if world.IsSolid(below) && !world.IsFenceOrWall(below) {
		c := 1.0
		if world.IsDoor(feet) || world.IsFenceGate(feet) {
			c = 1.6
		}
		return true, c
	}
	return false, 0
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
	startNode := &astarNode{pos: start, g: 0, f: heuristic(start, goal)}
	heap.Push(pq, startNode)

	cameFrom := make(map[BlockPos]BlockPos, 512)
	gScore := map[BlockPos]float64{start: 0}
	closed := make(map[BlockPos]bool, 512)

	bestNode := start
	bestDist := heuristic(start, goal)

	dirs := [4][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}

	expanded := 0
	for pq.Len() > 0 && expanded < maxNodes {
		cur := heap.Pop(pq).(*astarNode)
		if closed[cur.pos] {
			continue
		}
		closed[cur.pos] = true
		expanded++

		d := heuristic(cur.pos, goal)
		if d < bestDist {
			bestDist = d
			bestNode = cur.pos
		}
		if d <= rangeDist {
			return reconstruct(cameFrom, cur.pos)
		}

		for _, dir := range dirs {
			nx, nz := cur.pos.X+dir[0], cur.pos.Z+dir[1]
			// Try dy = 0, +1 (jump), -1, -2 (drop)
			for _, dy := range []int{0, 1, -1, -2} {
				ny := cur.pos.Y + dy
				np := BlockPos{X: nx, Y: ny, Z: nz}
				if closed[np] {
					continue
				}
				if dy == 1 {
					// Must have headroom above current pos to jump up
					if !world.IsPassable(w.GetBlockName(cur.pos.X, cur.pos.Y+2, cur.pos.Z)) {
						continue
					}
				}
				if dy < 0 {
					// Must have clearance at cur.pos.Y+1 over target column to step off
					if !world.IsPassable(w.GetBlockName(nx, cur.pos.Y+1, nz)) {
						continue
					}
				}
				ok, moveCost := isWalkableNode(w, nx, ny, nz)
				if !ok {
					continue
				}
				if dy != 0 {
					moveCost += 0.4 * math.Abs(float64(dy))
				}
				tentativeG := cur.g + moveCost
				if prevG, exists := gScore[np]; !exists || tentativeG < prevG {
					cameFrom[np] = cur.pos
					gScore[np] = tentativeG
					heap.Push(pq, &astarNode{
						pos: np,
						g:   tentativeG,
						f:   tentativeG + heuristic(np, goal)*1.15,
					})
				}
				// Prefer flat/step-up over unnecessary drops
				if dy == 0 {
					break
				}
			}
		}
	}

	// Return partial progress path if we got meaningfully closer
	if bestNode != start && bestDist < heuristic(start, goal)-1.5 {
		return reconstruct(cameFrom, bestNode)
	}
	return nil
}

func reconstruct(cameFrom map[BlockPos]BlockPos, cur BlockPos) []BlockPos {
	var rev []BlockPos
	for {
		rev = append(rev, cur)
		prev, ok := cameFrom[cur]
		if !ok {
			break
		}
		cur = prev
	}
	// Reverse and skip start node
	if len(rev) <= 1 {
		return nil
	}
	out := make([]BlockPos, 0, len(rev)-1)
	for i := len(rev) - 2; i >= 0; i-- {
		out = append(out, rev[i])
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
		// If next waypoint has a closed door/fence_gate, right-click it once
		blk := ctl.world.GetBlockName(wp.X, wp.Y, wp.Z)
		if world.IsDoor(blk) || world.IsFenceGate(blk) {
			if time.Since(openedDoors[wp]) > 4*time.Second {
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
		}

		tx, ty, tz := float64(wp.X)+0.5, float64(wp.Y), float64(wp.Z)+0.5
		ctl.SetTarget(&Vec3{X: tx, Y: ty, Z: tz})

		if math.Hypot(cx-tx, cz-tz) < 0.45 && math.Abs(cy-ty) < 1.1 {
			wpIdx++
		}

		// Stuck detection
		if time.Since(lastMoveCheckAt) > 2500*time.Millisecond {
			stepMoved := math.Hypot(cx-lastCheckPos.X, cz-lastCheckPos.Z)
			if stepMoved < 0.35 {
				// Force replan
				path = nil
			}
			lastCheckPos = Vec3{X: cx, Y: cy, Z: cz}
			lastMoveCheckAt = time.Now()
		}

		select {
		case <-ctx.Done():
		case <-time.After(60 * time.Millisecond):
		}
	}
}
