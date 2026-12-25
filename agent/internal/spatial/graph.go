package spatial

import (
	"fmt"
	"math"
	"sort"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

type cellNode struct {
	pos      [3]int
	span     Span
	isPortal bool
	portalTy string
	shelted  bool // true when covered by a non-canopy solid ceiling
}

// BuildGraph segments a Heightfield into open/enclosed Regions connected by physical Portals
// and topological openings using pure geometry and walkability physics.
func BuildGraph(w *world.World, hf *Heightfield) *SpatialGraph {
	g := &SpatialGraph{
		Window:       hf.Window,
		CellToRegion: make(map[[3]int]string),
		RegionByRef:  make(map[string]*Region),
	}

	w.Mu.RLock()
	defer w.Mu.RUnlock()

	// 1. Collect all walkable cells (headroom >= 2, non-liquid surface) and portal cells in deterministic (z,x,y) order.
	cells := make(map[[3]int]*cellNode, hf.DX*hf.DZ)
	var orderedCells []*cellNode
	var portalCells []*cellNode
	for z := hf.Window.MinZ; z <= hf.Window.MaxZ; z++ {
		for x := hf.Window.MinX; x <= hf.Window.MaxX; x++ {
			for _, sp := range hf.SpansAt(x, z) {
				if sp.LiquidDepth > 0 || sp.Headroom < 2 {
					continue
				}
				pos := [3]int{x, sp.YFloor, z}
				curBlk := w.GetBlockNameLocked(x, sp.YFloor, z)
				node := &cellNode{
					pos:      pos,
					span:     sp,
					isPortal: IsPortalBlock(curBlk),
					portalTy: curBlk,
					shelted:  !sp.SkyExposed,
				}
				cells[pos] = node
				orderedCells = append(orderedCells, node)
				if node.isPortal {
					portalCells = append(portalCells, node)
				}
			}
		}
	}

	dirs4 := [][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}

	findNeighbor := func(p [3]int, dx, dz int) *cellNode {
		nx, nz := p[0]+dx, p[2]+dz
		for _, dy := range []int{0, 1, -1} {
			if nb, ok := cells[[3]int{nx, p[1] + dy, nz}]; ok {
				return nb
			}
		}
		return nil
	}

	// 2. Preliminary BFS over non-portal cells grouped by raw sheltered bit.
	compOf := make(map[[3]int]int, len(cells))
	type rawComp struct {
		id       int
		shelted  bool
		enclosed bool
		encRatio float64
		members  []*cellNode
	}
	var rawComps []*rawComp

	for _, start := range orderedCells {
		pos := start.pos
		if start.isPortal {
			continue
		}
		if _, visited := compOf[pos]; visited {
			continue
		}
		cid := len(rawComps)
		rc := &rawComp{id: cid, shelted: start.shelted}
		q := []*cellNode{start}
		compOf[pos] = cid
		for len(q) > 0 {
			cur := q[0]
			q = q[1:]
			rc.members = append(rc.members, cur)
			for _, d := range dirs4 {
				nb := findNeighbor(cur.pos, d[0], d[1])
				if nb == nil || nb.isPortal || nb.shelted != start.shelted {
					continue
				}
				if _, seen := compOf[nb.pos]; !seen {
					compOf[nb.pos] = cid
					q = append(q, nb)
				}
			}
		}
		rawComps = append(rawComps, rc)
	}

	// 3. Classify sheltered components using pure geometric horizontal enclosure ratio.
	//    Open overhangs / awnings with few walls stay "open"; high-enclosure rooms & caves become "enclosed".
	for _, rc := range rawComps {
		if !rc.shelted {
			continue
		}
		walled, openEdge := 0, 0
		for _, c := range rc.members {
			for _, d := range dirs4 {
				nx, nz := c.pos[0]+d[0], c.pos[2]+d[1]
				if nb := findNeighbor(c.pos, d[0], d[1]); nb != nil && !nb.isPortal && compOf[nb.pos] == rc.id {
					continue
				}
				b0 := w.GetBlockNameLocked(nx, c.pos[1], nz)
				b1 := w.GetBlockNameLocked(nx, c.pos[1]+1, nz)
				if world.IsSolid(b0) || world.IsSolid(b1) || IsPortalBlock(b0) {
					walled++
				} else {
					openEdge++
				}
			}
		}
		if walled+openEdge > 0 {
			rc.encRatio = float64(walled) / float64(walled+openEdge)
		}
		// Require >= 45% perimeter enclosure and at least 2 walkable cells (avoid 1-cell alcoves).
		if rc.encRatio >= 0.45 && len(rc.members) >= 2 {
			rc.enclosed = true
		}
	}

	// 4. Final BFS merging reclassified non-enclosed sheltered cells back into adjacent open regions.
	isEnclosedCell := func(c *cellNode) bool {
		if c.isPortal {
			return false
		}
		cid, ok := compOf[c.pos]
		return ok && rawComps[cid].enclosed
	}

	finalComp := make(map[[3]int]int, len(cells))
	type finalRegion struct {
		id       int
		enclosed bool
		encRatio float64
		members  []*cellNode
		ref      string
		anchor   [3]int
	}
	var finals []*finalRegion

	for _, start := range orderedCells {
		pos := start.pos
		if start.isPortal {
			continue
		}
		if _, visited := finalComp[pos]; visited {
			continue
		}
		enc := isEnclosedCell(start)
		fid := len(finals)
		fr := &finalRegion{id: fid, enclosed: enc}
		if enc {
			fr.encRatio = rawComps[compOf[pos]].encRatio
		}
		q := []*cellNode{start}
		finalComp[pos] = fid
		for len(q) > 0 {
			cur := q[0]
			q = q[1:]
			fr.members = append(fr.members, cur)
			for _, d := range dirs4 {
				nb := findNeighbor(cur.pos, d[0], d[1])
				if nb == nil || nb.isPortal || isEnclosedCell(nb) != enc {
					continue
				}
				if _, seen := finalComp[nb.pos]; !seen {
					finalComp[nb.pos] = fid
					q = append(q, nb)
				}
			}
		}
		finals = append(finals, fr)
	}

	// 5. Compute deterministic anchor refs, bounding boxes, and notable blocks for each region.
	regions := make([]Region, len(finals))
	for i, fr := range finals {
		var sumX, sumY, sumZ float64
		minX, minY, minZ := math.MaxInt, math.MaxInt, math.MaxInt
		maxX, maxY, maxZ := math.MinInt, math.MinInt, math.MinInt
		for _, c := range fr.members {
			p := c.pos
			sumX += float64(p[0])
			sumY += float64(p[1])
			sumZ += float64(p[2])
			if p[0] < minX {
				minX = p[0]
			}
			if p[0] > maxX {
				maxX = p[0]
			}
			if p[1] < minY {
				minY = p[1]
			}
			if p[1] > maxY {
				maxY = p[1]
			}
			if p[2] < minZ {
				minZ = p[2]
			}
			if p[2] > maxZ {
				maxZ = p[2]
			}
		}
		n := float64(len(fr.members))
		cx, cy, cz := sumX/n, sumY/n, sumZ/n
		bestDist := math.MaxFloat64
		anchor := fr.members[0].pos
		for _, c := range fr.members {
			p := c.pos
			d := (float64(p[0])-cx)*(float64(p[0])-cx) +
				(float64(p[1])-cy)*(float64(p[1])-cy) +
				(float64(p[2])-cz)*(float64(p[2])-cz)
			if d < bestDist || (d == bestDist && (p[0] < anchor[0] || (p[0] == anchor[0] && p[2] < anchor[2]))) {
				bestDist = d
				anchor = p
			}
		}
		fr.anchor = anchor
		fr.ref = fmt.Sprintf("region:%d,%d,%d", anchor[0], anchor[1], anchor[2])

		kind := "open"
		if fr.enclosed {
			kind = "enclosed"
		}
		reg := Region{
			Ref:            fr.ref,
			Kind:           kind,
			Anchor:         anchor,
			Box:            [6]int{minX, minY, minZ, maxX, maxY + 2, maxZ},
			Area:           len(fr.members),
			YRange:         [2]int{minY, maxY},
			EnclosureRatio: math.Round(fr.encRatio*100) / 100,
		}

		// Scan notable functional blocks inside or directly adjacent to walkable cells (deduped).
		seenNotable := map[[3]int]bool{}
		for _, c := range fr.members {
			g.CellToRegion[c.pos] = fr.ref
			// Check cell itself (y, y+1) and 4 horizontal neighbors at y
			checkPts := [][3]int{
				c.pos,
				{c.pos[0], c.pos[1] + 1, c.pos[2]},
				{c.pos[0] + 1, c.pos[1], c.pos[2]},
				{c.pos[0] - 1, c.pos[1], c.pos[2]},
				{c.pos[0], c.pos[1], c.pos[2] + 1},
				{c.pos[0], c.pos[1], c.pos[2] - 1},
			}
			for _, pt := range checkPts {
				if seenNotable[pt] {
					continue
				}
				b := w.GetBlockNameLocked(pt[0], pt[1], pt[2])
				if IsNotableFunctionalBlock(b) && !IsPortalBlock(b) {
					seenNotable[pt] = true
					reg.Notable = append(reg.Notable, NotableBlock{Block: b, Pos: pt})
				}
			}
		}
		sort.Slice(reg.Notable, func(a, b int) bool {
			if reg.Notable[a].Block != reg.Notable[b].Block {
				return reg.Notable[a].Block < reg.Notable[b].Block
			}
			if reg.Notable[a].Pos[0] != reg.Notable[b].Pos[0] {
				return reg.Notable[a].Pos[0] < reg.Notable[b].Pos[0]
			}
			if reg.Notable[a].Pos[1] != reg.Notable[b].Pos[1] {
				return reg.Notable[a].Pos[1] < reg.Notable[b].Pos[1]
			}
			return reg.Notable[a].Pos[2] < reg.Notable[b].Pos[2]
		})
		if len(reg.Notable) > 12 {
			reg.Notable = reg.Notable[:12]
		}
		regions[i] = reg
	}

	// 6. Discover explicit physical Portals (including multi-cell portal passages like door+trapdoor/ladder).
	type edgeKey struct {
		from, to int
		typ      string
	}
	seenEdges := map[edgeKey]bool{}
	visitedPortal := map[[3]int]bool{}

	for _, pc := range portalCells {
		if visitedPortal[pc.pos] {
			continue
		}
		pq := []*cellNode{pc}
		visitedPortal[pc.pos] = true
		touchedSet := map[int]bool{}
		for len(pq) > 0 {
			cur := pq[0]
			pq = pq[1:]
			for _, d := range dirs4 {
				nb := findNeighbor(cur.pos, d[0], d[1])
				if nb == nil {
					continue
				}
				if nb.isPortal {
					if !visitedPortal[nb.pos] {
						visitedPortal[nb.pos] = true
						pq = append(pq, nb)
					}
					continue
				}
				if fid, ok := finalComp[nb.pos]; ok {
					touchedSet[fid] = true
				}
			}
		}
		var touched []int
		for fid := range touchedSet {
			touched = append(touched, fid)
		}
		sort.Ints(touched)
		for i := 0; i < len(touched); i++ {
			for j := i + 1; j < len(touched); j++ {
				a, b := touched[i], touched[j]
				k1 := edgeKey{a, b, pc.portalTy}
				if !seenEdges[k1] {
					seenEdges[k1] = true
					pSt := w.GetBlockStateLocked(pc.pos[0], pc.pos[1], pc.pos[2])
					var openPtr *bool
					passable := true
					if proto.HasStateOpen(pSt) {
						ov := proto.IsStateOpen(pSt)
						openPtr = &ov
						if (pc.portalTy == "iron_door" || pc.portalTy == "iron_trapdoor") && !ov {
							passable = false
						}
					}
					regions[a].Portals = append(regions[a].Portals, Portal{
						Pos: pc.pos, Type: pc.portalTy, FromRef: regions[a].Ref, ToRef: regions[b].Ref, Passable: passable, Open: openPtr,
					})
					regions[b].Portals = append(regions[b].Portals, Portal{
						Pos: pc.pos, Type: pc.portalTy, FromRef: regions[b].Ref, ToRef: regions[a].Ref, Passable: passable, Open: openPtr,
					})
				}
			}
		}
	}

	// 7. Discover implicit topological openings (doorless doorways / cave mouths between enclosed and open regions).
	for _, fr := range finals {
		if !fr.enclosed {
			continue
		}
		for _, c := range fr.members {
			for _, d := range dirs4 {
				nb := findNeighbor(c.pos, d[0], d[1])
				if nb == nil || nb.isPortal {
					continue
				}
				otherID, ok := finalComp[nb.pos]
				if !ok || otherID == fr.id {
					continue
				}
				k := edgeKey{fr.id, otherID, "opening"}
				if !seenEdges[k] {
					seenEdges[k] = true
					seenEdges[edgeKey{otherID, fr.id, "opening"}] = true
					regions[fr.id].Portals = append(regions[fr.id].Portals, Portal{
						Pos: c.pos, Type: "opening", FromRef: regions[fr.id].Ref, ToRef: regions[otherID].Ref, Passable: true,
					})
					regions[otherID].Portals = append(regions[otherID].Portals, Portal{
						Pos: nb.pos, Type: "opening", FromRef: regions[otherID].Ref, ToRef: regions[fr.id].Ref, Passable: true,
					})
				}
			}
		}
	}

	g.Regions = regions
	for i := range g.Regions {
		g.RegionByRef[g.Regions[i].Ref] = &g.Regions[i]
	}
	return g
}
