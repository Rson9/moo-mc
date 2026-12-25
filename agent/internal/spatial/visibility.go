package spatial

import (
	"strings"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// IsLightTransmitting reports whether sight/light can pass through or around blockName.
// Opaque full cubes (stone, dirt, ores, planks, etc.) return false and block vision.
func IsLightTransmitting(name string) bool {
	if world.IsAir(name) || world.IsPassable(name) || world.IsLiquid(name) ||
		IsCanopyBlock(name) || IsPortalBlock(name) || world.IsBed(name) {
		return true
	}
	if strings.Contains(name, "glass") || strings.HasSuffix(name, "_fence") ||
		strings.HasSuffix(name, "_wall") || strings.HasSuffix(name, "_slab") ||
		strings.HasSuffix(name, "_stairs") || strings.HasSuffix(name, "_cauldron") ||
		strings.HasSuffix(name, "_lantern") || strings.HasSuffix(name, "_campfire") {
		return true
	}
	switch name {
	case "iron_bars", "chain", "ice", "frosted_ice", "slime_block", "honey_block",
		"spawner", "trial_spawner", "cobweb", "chest", "trapped_chest", "ender_chest",
		"anvil", "chipped_anvil", "damaged_anvil", "grindstone", "lantern", "campfire",
		"cauldron", "hopper", "brewing_stand", "enchanting_table", "lectern", "bell",
		"beacon", "end_rod", "lightning_rod", "bamboo", "cactus", "farmland", "dirt_path":
		return true
	}
	return false
}

// VisibilityMask marks every voxel in Window as:
//   0 = unseen (buried behind opaque blocks or inside a sealed cavity disconnected from eye)
//   1 = visible opaque surface (touching at least one visible air/transparent voxel)
//   2 = visible air/transparent space (connected to eye)
type VisibilityMask struct {
	Window Box
	DX, DY, DZ int
	Data   []uint8
}

func (v *VisibilityMask) IsVisible(x, y, z int) bool {
	if v == nil || !v.Window.Contains(x, y, z) {
		return false
	}
	idx := ((y-v.Window.MinY)*v.DZ+(z-v.Window.MinZ))*v.DX + (x - v.Window.MinX)
	return v.Data[idx] != 0
}

func (b Box) UnionPoint(p [3]int) Box {
	out := b.Normalized()
	if p[0] < out.MinX {
		out.MinX = p[0]
	}
	if p[0] > out.MaxX {
		out.MaxX = p[0]
	}
	if p[1] < out.MinY {
		out.MinY = p[1]
	}
	if p[1] > out.MaxY {
		out.MaxY = p[1]
	}
	if p[2] < out.MinZ {
		out.MinZ = p[2]
	}
	if p[2] > out.MaxZ {
		out.MaxZ = p[2]
	}
	return out
}

// BuildVisibilityMask computes connected-cavity visibility from eye within box (expanded to include eye).
// Uses a flat chunk-pointer grid and uint8 mask for ~1ms performance with zero Go map lookups in the BFS loop.
func BuildVisibilityMask(w *world.World, box Box, eye [3]int) *VisibilityMask {
	win := box.Normalized().UnionPoint(eye)
	// Clamp excessive union volumes to a bounded region around eye + requested box
	if win.Volume() > 262144 {
		win = box.Normalized()
	}
	dx, dy, dz := win.DX(), win.DY(), win.DZ()
	vm := &VisibilityMask{
		Window: win,
		DX:     dx,
		DY:     dy,
		DZ:     dz,
		Data:   make([]uint8, dx*dy*dz),
	}
	if dx <= 0 || dy <= 0 || dz <= 0 {
		return vm
	}

	w.Mu.RLock()
	defer w.Mu.RUnlock()

	minCX := int32(win.MinX >> 4)
	maxCX := int32(win.MaxX >> 4)
	minCZ := int32(win.MinZ >> 4)
	maxCZ := int32(win.MaxZ >> 4)
	ncx := int(maxCX - minCX + 1)
	ncz := int(maxCZ - minCZ + 1)
	chunks := make([]*world.Chunk, ncx*ncz)
	for cz := minCZ; cz <= maxCZ; cz++ {
		row := int(cz-minCZ) * ncx
		for cx := minCX; cx <= maxCX; cx++ {
			chunks[row+int(cx-minCX)] = w.Chunks[world.ChunkKey{X: cx, Z: cz}]
		}
	}

	getState := func(x, y, z int) int32 {
		ch := chunks[int(int32(z>>4)-minCZ)*ncx+int(int32(x>>4)-minCX)]
		if ch == nil {
			return 0
		}
		return ch.GetBlockState(x&15, y, z&15)
	}

	strideZ := dx
	strideY := dx * dz
	queue := make([]int, 0, 2048)

	seed := func(x, y, z int) {
		if !win.Contains(x, y, z) {
			return
		}
		idx := (y-win.MinY)*strideY + (z-win.MinZ)*strideZ + (x - win.MinX)
		if vm.Data[idx] == 2 {
			return
		}
		vm.Data[idx] = 2
		queue = append(queue, idx)
	}

	if win.Contains(eye[0], eye[1], eye[2]) {
		seed(eye[0], eye[1], eye[2])
		// Also seed feet cell directly below eye in case eye is at ceiling edge
		seed(eye[0], eye[1]-1, eye[2])
	} else {
		// Fallback when box is far from eye: seed sky-open top layer of box
		for z := win.MinZ; z <= win.MaxZ; z++ {
			for x := win.MinX; x <= win.MaxX; x++ {
				st := getState(x, win.MaxY, z)
				if st == 0 || IsLightTransmitting(proto.BlockNameByState(st)) {
					seed(x, win.MaxY, z)
				}
			}
		}
	}

	for head := 0; head < len(queue); head++ {
		idx := queue[head]
		ly := idx / strideY
		rem := idx - ly*strideY
		lz := rem / strideZ
		lx := rem - lz*strideZ
		x, y, z := win.MinX+lx, win.MinY+ly, win.MinZ+lz

		// 6 orthogonal neighbors
		if lx > 0 {
			nidx := idx - 1
			if vm.Data[nidx] == 0 {
				st := getState(x-1, y, z)
				if st == 0 || IsLightTransmitting(proto.BlockNameByState(st)) {
					vm.Data[nidx] = 2
					queue = append(queue, nidx)
				} else {
					vm.Data[nidx] = 1
				}
			}
		}
		if lx+1 < dx {
			nidx := idx + 1
			if vm.Data[nidx] == 0 {
				st := getState(x+1, y, z)
				if st == 0 || IsLightTransmitting(proto.BlockNameByState(st)) {
					vm.Data[nidx] = 2
					queue = append(queue, nidx)
				} else {
					vm.Data[nidx] = 1
				}
			}
		}
		if lz > 0 {
			nidx := idx - strideZ
			if vm.Data[nidx] == 0 {
				st := getState(x, y, z-1)
				if st == 0 || IsLightTransmitting(proto.BlockNameByState(st)) {
					vm.Data[nidx] = 2
					queue = append(queue, nidx)
				} else {
					vm.Data[nidx] = 1
				}
			}
		}
		if lz+1 < dz {
			nidx := idx + strideZ
			if vm.Data[nidx] == 0 {
				st := getState(x, y, z+1)
				if st == 0 || IsLightTransmitting(proto.BlockNameByState(st)) {
					vm.Data[nidx] = 2
					queue = append(queue, nidx)
				} else {
					vm.Data[nidx] = 1
				}
			}
		}
		if ly > 0 {
			nidx := idx - strideY
			if vm.Data[nidx] == 0 {
				st := getState(x, y-1, z)
				if st == 0 || IsLightTransmitting(proto.BlockNameByState(st)) {
					vm.Data[nidx] = 2
					queue = append(queue, nidx)
				} else {
					vm.Data[nidx] = 1
				}
			}
		}
		if ly+1 < dy {
			nidx := idx + strideY
			if vm.Data[nidx] == 0 {
				st := getState(x, y+1, z)
				if st == 0 || IsLightTransmitting(proto.BlockNameByState(st)) {
					vm.Data[nidx] = 2
					queue = append(queue, nidx)
				} else {
					vm.Data[nidx] = 1
				}
			}
		}
	}

	return vm
}
