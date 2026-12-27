package spatial

import (
	"fmt"
	"math"
	"sort"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// ReadFlatVoxels extracts a flat (y, z, x)-ordered block-name slice for box.
func ReadFlatVoxels(w *world.World, box Box) (blocks []string, unloaded int) {
	box = box.Normalized()
	dx, dy, dz := box.DX(), box.DY(), box.DZ()
	blocks = make([]string, dx*dy*dz)

	w.Mu.RLock()
	defer w.Mu.RUnlock()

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
			lx := x & 15
			colBase := (z-box.MinZ)*dx + (x - box.MinX)
			if ch == nil {
				for ly := 0; ly < dy; ly++ {
					blocks[ly*dz*dx+colBase] = "air"
				}
				unloaded += dy
				continue
			}
			for ly := 0; ly < dy; ly++ {
				blocks[ly*dz*dx+colBase] = proto.BlockNameByState(ch.GetBlockState(lx, box.MinY+ly, lz))
			}
		}
	}
	return blocks, unloaded
}

// DecomposeFlat performs lossless 3D greedy box merging (+X -> +Z -> +Y) over a flat (y,z,x) slice.
func DecomposeFlat(blocks []string, box Box, includeAir bool) []VoxelBox {
	box = box.Normalized()
	dx, dy, dz := box.DX(), box.DY(), box.DZ()
	visited := make([]bool, len(blocks))
	at := func(lx, ly, lz int) int {
		return (ly*dz+lz)*dx + lx
	}

	var out []VoxelBox
	for ly := 0; ly < dy; ly++ {
		for lz := 0; lz < dz; lz++ {
			for lx := 0; lx < dx; lx++ {
				i0 := at(lx, ly, lz)
				if visited[i0] {
					continue
				}
				name := blocks[i0]
				if !includeAir && world.IsAir(name) {
					visited[i0] = true
					continue
				}

				// Expand +X
				x2 := lx
				for x2+1 < dx {
					ni := at(x2+1, ly, lz)
					if visited[ni] || blocks[ni] != name {
						break
					}
					x2++
				}

				// Expand +Z
				z2 := lz
				for z2+1 < dz {
					ok := true
					for x := lx; x <= x2; x++ {
						ni := at(x, ly, z2+1)
						if visited[ni] || blocks[ni] != name {
							ok = false
							break
						}
					}
					if !ok {
						break
					}
					z2++
				}

				// Expand +Y
				y2 := ly
				for y2+1 < dy {
					ok := true
					for z := lz; z <= z2 && ok; z++ {
						for x := lx; x <= x2; x++ {
							ni := at(x, y2+1, z)
							if visited[ni] || blocks[ni] != name {
								ok = false
								break
							}
						}
					}
					if !ok {
						break
					}
					y2++
				}

				for y := ly; y <= y2; y++ {
					for z := lz; z <= z2; z++ {
						for x := lx; x <= x2; x++ {
							visited[at(x, y, z)] = true
						}
					}
				}

				wx1, wy1, wz1 := box.MinX+lx, box.MinY+ly, box.MinZ+lz
				wx2, wy2, wz2 := box.MinX+x2, box.MinY+y2, box.MinZ+z2
				if wx1 == wx2 && wy1 == wy2 && wz1 == wz2 {
					p := [3]int{wx1, wy1, wz1}
					out = append(out, VoxelBox{Block: name, Pos: &p})
				} else {
					b := [6]int{wx1, wy1, wz1, wx2, wy2, wz2}
					out = append(out, VoxelBox{Block: name, Box: &b})
				}
			}
		}
	}

	// Deterministic priority sort: functional blocks first, then largest volume first.
	sort.Slice(out, func(i, j int) bool {
		fi, fj := IsNotableFunctionalBlock(out[i].Block), IsNotableFunctionalBlock(out[j].Block)
		if fi != fj {
			return fi
		}
		vi, vj := voxelBoxVol(out[i]), voxelBoxVol(out[j])
		if vi != vj {
			return vi > vj
		}
		return out[i].Block < out[j].Block
	})
	return out
}

func voxelBoxVol(vb VoxelBox) int {
	if vb.Box == nil {
		return 1
	}
	b := vb.Box
	return (b[3] - b[0] + 1) * (b[4] - b[1] + 1) * (b[5] - b[2] + 1)
}

// DecomposeBoxes reads box from w and returns lossless 3D boxes.
func DecomposeBoxes(w *world.World, box Box, includeAir bool) ([]VoxelBox, int) {
	blocks, unloaded := ReadFlatVoxels(w, box)
	return DecomposeFlat(blocks, box, includeAir), unloaded
}

// DecomposeVisibleBoxes reads box from w, masks any voxel not visible in vis (preventing X-ray),
// and returns lossless 3D boxes of visible blocks.
func DecomposeVisibleBoxes(w *world.World, box Box, vis *VisibilityMask, includeAir bool) ([]VoxelBox, int) {
	box = box.Normalized()
	blocks, unloaded := ReadFlatVoxels(w, box)
	if vis != nil {
		dx, dy, dz := box.DX(), box.DY(), box.DZ()
		for ly := 0; ly < dy; ly++ {
			for lz := 0; lz < dz; lz++ {
				for lx := 0; lx < dx; lx++ {
					if !vis.IsVisible(box.MinX+lx, box.MinY+ly, box.MinZ+lz) {
						idx := (ly*dz+lz)*dx + lx
						if includeAir {
							blocks[idx] = "unseen"
						} else {
							blocks[idx] = "air"
						}
					}
				}
			}
		}
	}
	return DecomposeFlat(blocks, box, includeAir), unloaded
}

// SaveSnapshot stores a voxel snapshot of box in the Engine's 16-slot ring buffer.
func (e *Engine) SaveSnapshot(box Box) (id string, volume int, unloaded int) {
	box = box.Normalized()
	blocks, unloaded := ReadFlatVoxels(e.World, box)

	e.mu.Lock()
	defer e.mu.Unlock()
	e.nextSnapID++
	id = fmt.Sprintf("snap_%d", e.nextSnapID)
	snap := voxelSnapshot{ID: id, Box: box, Blocks: blocks}
	const maxSnaps = 16
	if len(e.snapshots) >= maxSnaps {
		copy(e.snapshots, e.snapshots[1:])
		e.snapshots[len(e.snapshots)-1] = snap
	} else {
		e.snapshots = append(e.snapshots, snap)
	}
	return id, box.Volume(), unloaded
}

// DiffResult summarizes voxel differences between two states or two equal-sized boxes.
type DiffResult struct {
	Added   []VoxelBox `json:"added,omitempty"`
	Removed []VoxelBox `json:"removed,omitempty"`
	Changed []VoxelBox `json:"changed,omitempty"`
	Total   int        `json:"total_diff_voxels"`
}

// DiffSince compares the current live world against a previously saved snapshot.
func (e *Engine) DiffSince(snapID string) (*DiffResult, Box, bool) {
	e.mu.Lock()
	var snap *voxelSnapshot
	for i := range e.snapshots {
		if e.snapshots[i].ID == snapID {
			cp := e.snapshots[i]
			snap = &cp
			break
		}
	}
	e.mu.Unlock()
	if snap == nil {
		return nil, Box{}, false
	}
	cur, _ := ReadFlatVoxels(e.World, snap.Box)
	return diffFlat(snap.Blocks, cur, snap.Box), snap.Box, true
}

// DiffBoxes compares boxA against boxB (must have identical dimensions after optional mirror).
func (e *Engine) DiffBoxes(boxA, boxB Box, mirror string) (*DiffResult, error) {
	boxA = boxA.Normalized()
	boxB = boxB.Normalized()
	if boxA.DX() != boxB.DX() || boxA.DY() != boxB.DY() || boxA.DZ() != boxB.DZ() {
		return nil, fmt.Errorf("box_a (%dx%dx%d) 与 box_b (%dx%dx%d) 尺寸不一致",
			boxA.DX(), boxA.DY(), boxA.DZ(), boxB.DX(), boxB.DY(), boxB.DZ())
	}
	a, _ := ReadFlatVoxels(e.World, boxA)
	b, _ := ReadFlatVoxels(e.World, boxB)
	// Mirror a into b's coordinate frame so diffFlat reports real world coordinates in boxB.
	if mirror == "x" || mirror == "z" {
		dx, dy, dz := boxA.DX(), boxA.DY(), boxA.DZ()
		mirA := make([]string, len(a))
		for ly := 0; ly < dy; ly++ {
			for lz := 0; lz < dz; lz++ {
				for lx := 0; lx < dx; lx++ {
					sx, sz := lx, lz
					if mirror == "x" {
						sx = dx - 1 - lx
					} else if mirror == "z" {
						sz = dz - 1 - lz
					}
					mirA[(ly*dz+lz)*dx+lx] = a[(ly*dz+sz)*dx+sx]
				}
			}
		}
		a = mirA
	}
	return diffFlat(a, b, boxB), nil
}

func diffFlat(before, after []string, outBox Box) *DiffResult {
	n := len(before)
	addFlat := make([]string, n)
	remFlat := make([]string, n)
	chgFlat := make([]string, n)
	total := 0
	for i := 0; i < n; i++ {
		if before[i] == after[i] {
			continue
		}
		bAir := world.IsAir(before[i])
		aAir := world.IsAir(after[i])
		if bAir && aAir {
			continue
		}
		total++
		switch {
		case bAir && !aAir:
			addFlat[i] = after[i]
		case !bAir && aAir:
			remFlat[i] = before[i]
		default:
			chgFlat[i] = before[i] + "->" + after[i]
		}
	}
	return &DiffResult{
		Added:   DecomposeFlat(addFlat, outBox, false),
		Removed: DecomposeFlat(remFlat, outBox, false),
		Changed: DecomposeFlat(chgFlat, outBox, false),
		Total:   total,
	}
}
