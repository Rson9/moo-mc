package spatial

import (
	"math"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// BuildHeightfield extracts all standable and liquid surface spans within box.
func BuildHeightfield(w *world.World, box Box) *Heightfield {
	box = box.Normalized()
	dx, dz := box.DX(), box.DZ()
	hf := &Heightfield{
		Window: box,
		DX:     dx,
		DZ:     dz,
		Cols:   make([][]Span, dx*dz),
	}
	if dx <= 0 || dz <= 0 || box.DY() <= 0 {
		return hf
	}

	w.Mu.RLock()
	defer w.Mu.RUnlock()

	// Scan all the way up to world height (319) so underground caves never falsely report sky=true.
	// Chunk.GetBlockState skips nil/empty sections in O(1), keeping this fast.
	const skyScanTop = 319

	for z := box.MinZ; z <= box.MaxZ; z++ {
		cz := int32(z >> 4)
		lz := z & 15
		var cachedCX int32 = math.MinInt32
		var ch *world.Chunk
		for x := box.MinX; x <= box.MaxX; x++ {
			cx := int32(x >> 4)
			if cx != cachedCX {
				cachedCX = cx
				ch = w.Chunks[world.ChunkKey{X: cx, Z: cz}]
			}
			if ch == nil {
				continue
			}
			lx := x & 15

			// Find highest structural (non-canopy) solid block above or inside the column
			topRoofY := box.MinY - 100
			for y := skyScanTop; y >= box.MinY; y-- {
				st := ch.GetBlockState(lx, y, lz)
				if st == 0 {
					continue
				}
				b := proto.BlockNameByState(st)
				if world.IsSolid(b) && !IsCanopyBlock(b) {
					topRoofY = y
					break
				}
			}

			var spans []Span
			below := proto.BlockNameByState(ch.GetBlockState(lx, box.MinY-1, lz))
			for y := box.MinY; y <= box.MaxY; y++ {
				cur := proto.BlockNameByState(ch.GetBlockState(lx, y, lz))

				// Liquid surface span
				if world.IsLiquid(below) && world.IsAir(cur) {
					depth := 1
					for d := 2; d <= 8 && y-d >= -64; d++ {
						if world.IsLiquid(proto.BlockNameByState(ch.GetBlockState(lx, y-d, lz))) {
							depth = d
						} else {
							break
						}
					}
					hr, _ := measureHeadroomChunk(ch, lx, y, lz, skyScanTop)
					spans = append(spans, Span{
						YFloor:      y,
						FloorBlock:  below,
						Headroom:    hr,
						SkyExposed:  y > topRoofY,
						Hazard:      IsHazardBlock(below),
						LiquidDepth: depth,
					})
					below = cur
					continue
				}

				// Standable solid surface span (excluding 1.5-tall fences/walls)
				if world.IsSolid(below) && !world.IsFenceOrWall(below) && ((world.IsPassable(cur) && !world.IsLiquid(cur)) || IsPortalBlock(cur)) {
					hr, ceilY := measureHeadroomChunk(ch, lx, y, lz, skyScanTop)
					spans = append(spans, Span{
						YFloor:     y,
						FloorBlock: below,
						Headroom:   hr,
						CeilingY:   ceilY,
						SkyExposed: y > topRoofY,
						Hazard:     IsHazardBlock(below) || IsHazardBlock(cur),
					})
				}
				below = cur
			}
			hf.Cols[(z-box.MinZ)*dx+(x-box.MinX)] = spans
		}
	}

	return hf
}

func measureHeadroomChunk(ch *world.Chunk, lx, y, lz, maxY int) (headroom int, ceilingY int) {
	limit := y + 16
	if limit > maxY {
		limit = maxY
	}
	for cy := y; cy <= limit; cy++ {
		st := ch.GetBlockState(lx, cy, lz)
		if st == 0 {
			headroom++
			continue
		}
		b := proto.BlockNameByState(st)
		if (world.IsPassable(b) && !world.IsLiquid(b)) || IsPortalBlock(b) {
			headroom++
		} else {
			return headroom, cy
		}
	}
	return headroom, 0
}
