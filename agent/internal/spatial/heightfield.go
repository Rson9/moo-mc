package spatial

import "github.com/minorcell/moo-mc/agent/internal/world"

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

	skyScanTop := box.MaxY + 32
	if skyScanTop > 319 {
		skyScanTop = 319
	}

	for z := box.MinZ; z <= box.MaxZ; z++ {
		for x := box.MinX; x <= box.MaxX; x++ {
			if !w.HasChunkAtLocked(x, z) {
				continue
			}

			// Find highest structural (non-canopy) solid block above or inside the column
			// so SkyExposed accurately reflects true overhead cover without misclassifying tree leaves.
			topRoofY := box.MinY - 100
			for y := skyScanTop; y >= box.MinY; y-- {
				b := w.GetBlockNameLocked(x, y, z)
				if world.IsSolid(b) && !IsCanopyBlock(b) {
					topRoofY = y
					break
				}
			}

			var spans []Span
			for y := box.MinY; y <= box.MaxY; y++ {
				below := w.GetBlockNameLocked(x, y-1, z)
				cur := w.GetBlockNameLocked(x, y, z)

				// Liquid surface span
				if world.IsLiquid(below) && world.IsAir(cur) {
					depth := 1
					for d := 2; d <= 8 && y-d >= -64; d++ {
						if world.IsLiquid(w.GetBlockNameLocked(x, y-d, z)) {
							depth = d
						} else {
							break
						}
					}
					spans = append(spans, Span{
						YFloor:      y,
						FloorBlock:  below,
						Headroom:    measureHeadroomLocked(w, x, y, z, skyScanTop),
						SkyExposed:  y > topRoofY,
						Hazard:      IsHazardBlock(below),
						LiquidDepth: depth,
					})
					continue
				}

				// Standable solid surface span (including portal blocks sitting on a solid floor)
				if world.IsSolid(below) && ((world.IsPassable(cur) && !world.IsLiquid(cur)) || IsPortalBlock(cur)) {
					hr, ceilY := measureHeadroomAndCeilingLocked(w, x, y, z, skyScanTop)
					spans = append(spans, Span{
						YFloor:     y,
						FloorBlock: below,
						Headroom:   hr,
						CeilingY:   ceilY,
						SkyExposed: y > topRoofY,
						Hazard:     IsHazardBlock(below) || IsHazardBlock(cur),
					})
				}
			}
			hf.Cols[(z-box.MinZ)*dx+(x-box.MinX)] = spans
		}
	}

	return hf
}

func measureHeadroomLocked(w *world.World, x, y, z, maxY int) int {
	hr, _ := measureHeadroomAndCeilingLocked(w, x, y, z, maxY)
	return hr
}

func measureHeadroomAndCeilingLocked(w *world.World, x, y, z, maxY int) (headroom int, ceilingY int) {
	limit := y + 16
	if limit > maxY {
		limit = maxY
	}
	for cy := y; cy <= limit; cy++ {
		b := w.GetBlockNameLocked(x, cy, z)
		if (world.IsPassable(b) && !world.IsLiquid(b)) || IsPortalBlock(b) {
			headroom++
		} else {
			return headroom, cy
		}
	}
	return headroom, 0
}
