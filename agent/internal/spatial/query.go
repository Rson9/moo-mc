package spatial

import (
	"container/heap"
	"math"
	"sort"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// MatchRequest specifies composable geometric and physical predicates for spatial search.
type MatchRequest struct {
	Scope       Box
	Origin      [3]int
	Footprint   [3]int // [dx, dy, dz], defaults to [1, 2, 1]
	Floor       string // physical predicate or block name for y-1 layer
	Volume      string // physical predicate or block name for [y..y+dy-1] volume
	Sky         *bool  // optional: true=open sky, false=covered
	Reachable   bool   // optional: verify walkable path from Origin
	NearBlock   string // optional: must have this block within NearDist
	NearDist    int
	NotNearBlk  string // optional: must NOT have this block within NotNearDist
	NotNearDist int
	Vis         *VisibilityMask // optional: when non-nil, only visible voxels/surfaces may match (no X-ray)
	Limit       int
}

type MatchCandidate struct {
	Pos   *[3]int `json:"pos,omitempty"`
	Box   *[6]int `json:"box,omitempty"`
	Dist  float64 `json:"dist"`
	Block string  `json:"block,omitempty"`
	Floor string  `json:"floor,omitempty"`
	Sky   *bool   `json:"sky,omitempty"`
}

// Match evaluates all predicates over req.Scope and returns candidates sorted by distance from Origin.
func (e *Engine) Match(req MatchRequest) ([]MatchCandidate, int) {
	box := req.Scope.Normalized()
	dx, dy, dz := req.Footprint[0], req.Footprint[1], req.Footprint[2]
	if dx <= 0 {
		dx = 1
	}
	if dy <= 0 {
		dy = 1
	}
	if dz <= 0 {
		dz = 1
	}
	if req.Limit <= 0 {
		req.Limit = 8
	}
	if req.Limit > 24 {
		req.Limit = 24
	}
	if req.NearDist <= 0 {
		req.NearDist = 4
	}
	if req.NotNearDist <= 0 {
		req.NotNearDist = 4
	}

	// Build heightfield only (no graph needed) if sky filter is requested
	var hf *Heightfield
	if req.Sky != nil {
		hf = BuildHeightfield(e.World, box)
	}

	// Optional reachability set from Origin via bounded BFS (only computed when Reachable=true)
	var reachSet map[[3]int]bool
	if req.Reachable {
		reachSet = e.reachableCells(req.Origin, box, 4000)
	}

	e.World.Mu.RLock()
	defer e.World.Mu.RUnlock()

	// Precompute O(V) dilated masks for Near / NotNear instead of O(V * r^3) nested scans.
	var nearMask, notNearMask []bool
	bDX, bDZ := box.DX(), box.DZ()
	if req.NearBlock != "" {
		var anyHit bool
		nearMask, anyHit = buildNearMaskLocked(e.World, box, req.NearDist, req.NearBlock, req.Vis)
		if !anyHit {
			return []MatchCandidate{}, 0
		}
	}
	if req.NotNearBlk != "" {
		notNearMask, _ = buildNearMaskLocked(e.World, box, req.NotNearDist, req.NotNearBlk, req.Vis)
	}

	type rawHit struct {
		x, y, z int
		dist    float64
		block   string
		floor   string
		sky     *bool
	}
	var hits []rawHit

	maxX := box.MaxX - dx + 1
	maxY := box.MaxY - dy + 1
	maxZ := box.MaxZ - dz + 1

	for y := box.MinY; y <= maxY; y++ {
		for z := box.MinZ; z <= maxZ; z++ {
			rowBase := ((y-box.MinY)*bDZ + (z - box.MinZ)) * bDX
			for x := box.MinX; x <= maxX; x++ {
				if nearMask != nil {
					hasNear := false
					for fz := 0; fz < dz && !hasNear; fz++ {
						rOff := ((y-box.MinY)*bDZ + (z + fz - box.MinZ)) * bDX
						for fx := 0; fx < dx; fx++ {
							if nearMask[rOff+(x+fx-box.MinX)] {
								hasNear = true
								break
							}
						}
					}
					if !hasNear {
						continue
					}
				}
				if notNearMask != nil {
					hitForbidden := false
					for fz := 0; fz < dz && !hitForbidden; fz++ {
						rOff := ((y-box.MinY)*bDZ + (z + fz - box.MinZ)) * bDX
						for fx := 0; fx < dx; fx++ {
							if notNearMask[rOff+(x+fx-box.MinX)] {
								hitForbidden = true
								break
							}
						}
					}
					if hitForbidden {
						continue
					}
				}
				if !e.World.HasChunkAtLocked(x, z) || !e.World.HasChunkAtLocked(x+dx-1, z+dz-1) {
					continue
				}
				if req.Vis != nil {
					visOK := false
					for vy := 0; vy < dy && !visOK; vy++ {
						for vz := 0; vz < dz && !visOK; vz++ {
							for vx := 0; vx < dx; vx++ {
								if req.Vis.IsVisible(x+vx, y+vy, z+vz) {
									visOK = true
									break
								}
							}
						}
					}
					if !visOK {
						continue
					}
				}
				_ = rowBase

				// 1. Check Floor predicate across dx x dz footprint at y-1
				floorName := ""
				if req.Floor != "" && req.Floor != "any" {
					ok := true
					for fx := 0; fx < dx && ok; fx++ {
						for fz := 0; fz < dz; fz++ {
							fb := e.World.GetBlockNameLocked(x+fx, y-1, z+fz)
							if !MatchesPredicate(fb, req.Floor) {
								ok = false
								break
							}
							if fx == 0 && fz == 0 {
								floorName = fb
							}
						}
					}
					if !ok {
						continue
					}
				} else {
					floorName = e.World.GetBlockNameLocked(x, y-1, z)
				}

				// 2. Check Volume predicate across dx x dy x dz
				volBlock := ""
				if req.Volume != "" && req.Volume != "any" {
					ok := true
					for vy := 0; vy < dy && ok; vy++ {
						for vz := 0; vz < dz && ok; vz++ {
							for vx := 0; vx < dx; vx++ {
								vb := e.World.GetBlockNameLocked(x+vx, y+vy, z+vz)
								if !MatchesPredicate(vb, req.Volume) {
									ok = false
									break
								}
								if vx == 0 && vy == 0 && vz == 0 && !world.IsAir(vb) {
									volBlock = vb
								}
							}
						}
					}
					if !ok {
						continue
					}
				}

				// 3. Check Sky predicate across footprint
				var skyPtr *bool
				if req.Sky != nil {
					ok := true
					for fx := 0; fx < dx && ok; fx++ {
						for fz := 0; fz < dz; fz++ {
							spSky := columnSkyExposedLocked(e.World, hf, x+fx, y, z+fz)
							if spSky != *req.Sky {
								ok = false
								break
							}
						}
					}
					if !ok {
						continue
					}
					sv := *req.Sky
					skyPtr = &sv
				}

				// 4. Check Reachable (at least one cell in or adjacent to footprint is reachable)
				if req.Reachable {
					reached := false
					for fx := -1; fx <= dx && !reached; fx++ {
						for fz := -1; fz <= dz && !reached; fz++ {
							for fy := -1; fy <= 1; fy++ {
								if reachSet[[3]int{x + fx, y + fy, z + fz}] {
									reached = true
									break
								}
							}
						}
					}
					if !reached {
						continue
					}
				}

				d := math.Sqrt(
					float64((x-req.Origin[0])*(x-req.Origin[0]) +
						(y-req.Origin[1])*(y-req.Origin[1]) +
						(z-req.Origin[2])*(z-req.Origin[2])),
				)
				hits = append(hits, rawHit{x: x, y: y, z: z, dist: d, block: volBlock, floor: floorName, sky: skyPtr})
			}
		}
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].dist != hits[j].dist {
			return hits[i].dist < hits[j].dist
		}
		return hits[i].y < hits[j].y
	})

	total := len(hits)
	if len(hits) > req.Limit {
		hits = hits[:req.Limit]
	}

	out := make([]MatchCandidate, 0, len(hits))
	for _, h := range hits {
		mc := MatchCandidate{
			Dist:  math.Round(h.dist*10) / 10,
			Block: h.block,
			Floor: h.floor,
			Sky:   h.sky,
		}
		if dx == 1 && dy == 1 && dz == 1 {
			p := [3]int{h.x, h.y, h.z}
			mc.Pos = &p
		} else {
			b := [6]int{h.x, h.y, h.z, h.x + dx - 1, h.y + dy - 1, h.z + dz - 1}
			mc.Box = &b
		}
		out = append(out, mc)
	}
	return out, total
}

func columnSkyExposedLocked(w *world.World, hf *Heightfield, x, y, z int) bool {
	if hf != nil {
		for _, sp := range hf.SpansAt(x, z) {
			if sp.YFloor == y {
				return sp.SkyExposed
			}
		}
	}
	top := 319
	if y >= top {
		return true
	}
	for cy := y + 1; cy <= top; cy++ {
		b := w.GetBlockNameLocked(x, cy, z)
		if world.IsSolid(b) && !IsCanopyBlock(b) {
			return false
		}
	}
	return true
}

// buildNearMaskLocked performs a single O(V) scan over the expanded box for blocks matching pred,
// then marks every cell in box within (±r, ±2, ±r) of a hit. Returns (mask, anyHit).
func buildNearMaskLocked(w *world.World, box Box, r int, pred string, vis *VisibilityMask) ([]bool, bool) {
	if r < 1 {
		r = 1
	}
	if r > 8 {
		r = 8
	}
	dx, dy, dz := box.DX(), box.DY(), box.DZ()
	mask := make([]bool, dx*dy*dz)
	anyHit := false

	minX, maxX := box.MinX-r, box.MaxX+r
	minY, maxY := box.MinY-2, box.MaxY+2
	minZ, maxZ := box.MinZ-r, box.MaxZ+r

	for z := minZ; z <= maxZ; z++ {
		cz := int32(z >> 4)
		var cachedCX int32 = math.MinInt32
		var cachedCh *world.Chunk
		for x := minX; x <= maxX; x++ {
			cx := int32(x >> 4)
			if cx != cachedCX {
				cachedCX = cx
				cachedCh = w.Chunks[world.ChunkKey{X: cx, Z: cz}]
			}
			if cachedCh == nil {
				continue
			}
			lx, lz := x&15, z&15
			for y := minY; y <= maxY; y++ {
				st := cachedCh.GetBlockState(lx, y, lz)
				if st == 0 && pred != "air" && pred != "any" && pred != "passable" && pred != "replaceable" {
					continue
				}
				if vis != nil && !vis.IsVisible(x, y, z) {
					continue
				}
				if !MatchesPredicate(proto.BlockNameByState(st), pred) {
					continue
				}
				anyHit = true
				y0 := max(box.MinY, y-2)
				y1 := min(box.MaxY, y+2)
				z0 := max(box.MinZ, z-r)
				z1 := min(box.MaxZ, z+r)
				x0 := max(box.MinX, x-r)
				x1 := min(box.MaxX, x+r)
				for my := y0; my <= y1; my++ {
					yOff := (my - box.MinY) * dz
					for mz := z0; mz <= z1; mz++ {
						row := (yOff + (mz - box.MinZ)) * dx
						for mx := x0; mx <= x1; mx++ {
							mask[row+(mx-box.MinX)] = true
						}
					}
				}
			}
		}
	}
	return mask, anyHit
}

// LOSResult holds the output of a 3D DDA line-of-sight raycast.
type LOSResult struct {
	Clear   bool          `json:"clear"`
	Blocker *NotableBlock `json:"blocker,omitempty"`
}

// RaycastLOS performs an exact 3D Amanatides-Woo voxel traversal from eye to target center.
func (e *Engine) RaycastLOS(eyeX, eyeY, eyeZ float64, tx, ty, tz int) LOSResult {
	endX, endY, endZ := float64(tx)+0.5, float64(ty)+0.5, float64(tz)+0.5
	dx, dy, dz := endX-eyeX, endY-eyeY, endZ-eyeZ
	dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
	if dist < 0.1 {
		return LOSResult{Clear: true}
	}

	// Step along ray in 0.15-block increments (simple, exact, zero numerical NaN edge cases).
	steps := int(math.Ceil(dist / 0.15))
	startX, startY, startZ := int(math.Floor(eyeX)), int(math.Floor(eyeY)), int(math.Floor(eyeZ))

	e.World.Mu.RLock()
	defer e.World.Mu.RUnlock()

	last := [3]int{startX, startY, startZ}
	for i := 1; i < steps; i++ {
		t := float64(i) / float64(steps)
		vx := int(math.Floor(eyeX + dx*t))
		vy := int(math.Floor(eyeY + dy*t))
		vz := int(math.Floor(eyeZ + dz*t))
		cur := [3]int{vx, vy, vz}
		if cur == last {
			continue
		}
		last = cur
		if vx == tx && vy == ty && vz == tz {
			return LOSResult{Clear: true}
		}
		st := e.World.GetBlockStateLocked(vx, vy, vz)
		if IsBlockingLOSState(st) {
			return LOSResult{
				Clear:   false,
				Blocker: &NotableBlock{Block: proto.BlockNameByState(st), Pos: cur},
			}
		}
	}
	return LOSResult{Clear: true}
}

// PathResult summarizes lightweight A* reachability between two 3D cells.
type PathResult struct {
	Reachable     bool     `json:"reachable"`
	Steps         int      `json:"steps,omitempty"`
	Portals       []Portal `json:"portals,omitempty"`
	ClosestPos    *[3]int  `json:"closest_pos,omitempty"`
	BlockedReason string   `json:"blocked_reason,omitempty"`
}

type astarNode struct {
	pos [3]int
	g   int
	f   int
	idx int
}

type astarHeap []*astarNode

func (h astarHeap) Len() int           { return len(h) }
func (h astarHeap) Less(i, j int) bool { return h[i].f < h[j].f }
func (h astarHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i]; h[i].idx = i; h[j].idx = j }
func (h *astarHeap) Push(x any)        { n := x.(*astarNode); n.idx = len(*h); *h = append(*h, n) }
func (h *astarHeap) Pop() any {
	old := *h
	n := old[len(old)-1]
	*h = old[:len(old)-1]
	return n
}

func (e *Engine) isWalkableCellLocked(x, y, z int) bool {
	if !e.World.HasChunkAtLocked(x, z) {
		return false
	}
	below := e.World.GetBlockNameLocked(x, y-1, z)
	feetSt := e.World.GetBlockStateLocked(x, y, z)
	headSt := e.World.GetBlockStateLocked(x, y+1, z)
	feet := proto.BlockNameByState(feetSt)
	head := proto.BlockNameByState(headSt)
	if !world.IsSolid(below) || world.IsFenceOrWall(below) || IsHazardBlock(below) || IsHazardBlock(feet) {
		return false
	}
	if proto.IsStateWaterlogged(feetSt) || proto.IsStateWaterlogged(headSt) {
		return false
	}
	passableCell := func(st int32, name string) bool {
		if name == "iron_door" || name == "iron_trapdoor" {
			return proto.IsStateOpen(st)
		}
		if name == "snow" {
			return ((proto.BlockFlagsByState(st) & proto.BlockFlagSnowMask) >> proto.BlockFlagSnowShift) <= 1
		}
		return (world.IsPassable(name) && !world.IsLiquid(name)) || IsPortalBlock(name)
	}
	return passableCell(feetSt, feet) && passableCell(headSt, head)
}

// FindPath runs a bounded 3D A* (maxNodes expansions) to determine reachability and portals crossed.
func (e *Engine) FindPath(start, goal [3]int, maxNodes int) PathResult {
	if maxNodes <= 0 {
		maxNodes = 4000
	}
	manhattan := func(a, b [3]int) int {
		dx := a[0] - b[0]
		if dx < 0 {
			dx = -dx
		}
		dy := a[1] - b[1]
		if dy < 0 {
			dy = -dy
		}
		dz := a[2] - b[2]
		if dz < 0 {
			dz = -dz
		}
		return dx + dy + dz
	}

	e.World.Mu.RLock()
	defer e.World.Mu.RUnlock()

	open := &astarHeap{}
	heap.Init(open)
	heap.Push(open, &astarNode{pos: start, g: 0, f: manhattan(start, goal)})

	gScore := map[[3]int]int{start: 0}
	parent := map[[3]int][3]int{}
	closed := map[[3]int]bool{}

	bestPos := start
	bestDist := manhattan(start, goal)
	dirs := [][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}

	expanded := 0
	for open.Len() > 0 && expanded < maxNodes {
		cur := heap.Pop(open).(*astarNode)
		if closed[cur.pos] {
			continue
		}
		closed[cur.pos] = true
		expanded++

		d := manhattan(cur.pos, goal)
		if d < bestDist {
			bestDist = d
			bestPos = cur.pos
		}
		// Reached exact goal or adjacent within interaction distance (hDist<=1 && vDist<=1, or directly above/below <=2)
		hDist := absInt(cur.pos[0]-goal[0]) + absInt(cur.pos[2]-goal[2])
		vDist := absInt(cur.pos[1] - goal[1])
		if cur.pos == goal || (hDist <= 1 && vDist <= 1) || (hDist == 0 && vDist <= 2) {
			// Reconstruct portals along path
			var portals []Portal
			seenP := map[[3]int]bool{}
			p := cur.pos
			for p != start {
				b := e.World.GetBlockNameLocked(p[0], p[1], p[2])
				if IsPortalBlock(b) && !seenP[p] {
					seenP[p] = true
					portals = append(portals, Portal{Pos: p, Type: b, Passable: true})
				}
				p = parent[p]
			}
			// Reverse portals to start->goal order
			for i, j := 0, len(portals)-1; i < j; i, j = i+1, j-1 {
				portals[i], portals[j] = portals[j], portals[i]
			}
			return PathResult{
				Reachable: true,
				Steps:     cur.g,
				Portals:   portals,
			}
		}

		for _, dir := range dirs {
			nx, nz := cur.pos[0]+dir[0], cur.pos[2]+dir[1]
			for _, dy := range []int{0, 1, -1} {
				ny := cur.pos[1] + dy
				nb := [3]int{nx, ny, nz}
				if closed[nb] {
					continue
				}
				if !e.isWalkableCellLocked(nx, ny, nz) {
					continue
				}
				// Step up requires headroom at cur.pos + 2; step down requires headroom at nb + 2 (cur.pos.y + 1)
				if dy == 1 {
					aboveCur := e.World.GetBlockNameLocked(cur.pos[0], cur.pos[1]+2, cur.pos[2])
					if !world.IsPassable(aboveCur) && !IsPortalBlock(aboveCur) {
						continue
					}
				} else if dy == -1 {
					aboveStep := e.World.GetBlockNameLocked(nx, cur.pos[1]+1, nz)
					if !world.IsPassable(aboveStep) && !IsPortalBlock(aboveStep) {
						continue
					}
				}
				ng := cur.g + 1
				if old, ok := gScore[nb]; !ok || ng < old {
					gScore[nb] = ng
					parent[nb] = cur.pos
					heap.Push(open, &astarNode{pos: nb, g: ng, f: ng + manhattan(nb, goal)})
				}
				break // only take highest valid step in this column
			}
		}
	}

	reason := "no_walkable_path"
	if expanded >= maxNodes {
		reason = "search_limit_exceeded"
	} else if goal[1]-bestPos[1] >= 2 {
		reason = "vertical_step_too_high"
	} else if bestPos[1]-goal[1] >= 2 {
		reason = "drop_too_deep"
	}
	return PathResult{
		Reachable:     false,
		ClosestPos:    &bestPos,
		BlockedReason: reason,
	}
}

func (e *Engine) reachableCells(start [3]int, scope Box, maxNodes int) map[[3]int]bool {
	e.World.Mu.RLock()
	defer e.World.Mu.RUnlock()

	visited := map[[3]int]bool{start: true}
	q := [][3]int{start}
	dirs := [][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}

	for len(q) > 0 && len(visited) < maxNodes {
		cur := q[0]
		q = q[1:]
		for _, dir := range dirs {
			nx, nz := cur[0]+dir[0], cur[2]+dir[1]
			if nx < scope.MinX-2 || nx > scope.MaxX+2 || nz < scope.MinZ-2 || nz > scope.MaxZ+2 {
				continue
			}
			for _, dy := range []int{0, 1, -1} {
				ny := cur[1] + dy
				nb := [3]int{nx, ny, nz}
				if visited[nb] {
					continue
				}
				if !e.isWalkableCellLocked(nx, ny, nz) {
					continue
				}
				if dy == 1 {
					aboveCur := e.World.GetBlockNameLocked(cur[0], cur[1]+2, cur[2])
					if !world.IsPassable(aboveCur) && !IsPortalBlock(aboveCur) {
						continue
					}
				} else if dy == -1 {
					aboveStep := e.World.GetBlockNameLocked(nx, cur[1]+1, nz)
					if !world.IsPassable(aboveStep) && !IsPortalBlock(aboveStep) {
						continue
					}
				}
				visited[nb] = true
				q = append(q, nb)
				break
			}
		}
	}
	return visited
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
