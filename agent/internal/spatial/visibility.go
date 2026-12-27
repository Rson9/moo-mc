package spatial

import (
	"math"
	"sort"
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
	if strings.HasPrefix(name, "potted_") ||
		strings.Contains(name, "glass") ||
		strings.HasSuffix(name, "_fence") ||
		strings.HasSuffix(name, "_wall") ||
		strings.HasSuffix(name, "_slab") ||
		strings.HasSuffix(name, "_stairs") ||
		strings.HasSuffix(name, "_cauldron") ||
		strings.HasSuffix(name, "_lantern") ||
		strings.HasSuffix(name, "_campfire") ||
		strings.HasSuffix(name, "_chain") ||
		strings.HasSuffix(name, "_grate") ||
		strings.HasSuffix(name, "_bars") ||
		strings.HasSuffix(name, "_copper_chest") ||
		strings.HasSuffix(name, "_lightning_rod") ||
		strings.HasSuffix(name, "_copper_golem_statue") ||
		strings.HasSuffix(name, "_shelf") ||
		strings.HasSuffix(name, "_candle_cake") ||
		strings.HasSuffix(name, "_head") ||
		strings.HasSuffix(name, "_skull") ||
		strings.HasSuffix(name, "_shulker_box") ||
		strings.HasSuffix(name, "_amethyst_bud") {
		return true
	}
	switch name {
	case "iron_bars", "iron_chain", "chain", "copper_grate", "copper_bars", "copper_chest",
		"copper_golem_statue", "lightning_rod", "flower_pot", "candle", "cake", "candle_cake",
		"shulker_box", "amethyst_cluster", "pointed_dripstone", "ice_crystal", "icicle", "sulfur_spike",
		"repeater", "comparator", "daylight_detector", "stonecutter", "end_portal_frame",
		"sculk_sensor", "calibrated_sculk_sensor", "sculk_shrieker",
		"azalea", "flowering_azalea", "big_dripleaf", "lily_pad", "cocoa", "chorus_plant", "chorus_flower",
		"sea_pickle", "turtle_egg", "sniffer_egg", "dragon_egg",
		"barrier", "ice", "frosted_ice", "brittle_ice", "slime_block", "honey_block",
		"moving_piston", "piston_head", "conduit", "decorated_pot", "heavy_core", "dried_ghast",
		"composter", "vault", "spawner", "trial_spawner", "cobweb",
		"chest", "trapped_chest", "ender_chest", "anvil", "chipped_anvil", "damaged_anvil",
		"grindstone", "lantern", "campfire", "cauldron", "hopper", "brewing_stand",
		"enchanting_table", "lectern", "bell", "beacon", "end_rod", "bamboo", "cactus",
		"farmland", "dirt_path":
		return true
	}
	return false
}

// IsLightTransmittingState evaluates optical transparency using full MC 26.4.1 block state
// (properly treating double slabs and 8-layer snow as opaque full cubes).
func IsLightTransmittingState(stateID int32) bool {
	if stateID == 0 {
		return true
	}
	if proto.IsStateDoubleSlab(stateID) {
		return false
	}
	name := proto.BlockNameByState(stateID)
	if name == "snow" {
		layers := (proto.BlockFlagsByState(stateID) & proto.BlockFlagSnowMask) >> proto.BlockFlagSnowShift
		if layers >= 8 {
			return false
		}
	}
	return IsLightTransmitting(name)
}

// IsBlockingLOSState reports whether a block state physically blocks line-of-sight / digging rays.
// Open doors, open fence gates, open trapdoors, air, and passable blocks do NOT block LOS.
func IsBlockingLOSState(stateID int32) bool {
	if stateID == 0 {
		return false
	}
	if proto.HasStateOpen(stateID) && proto.IsStateOpen(stateID) {
		return false
	}
	name := proto.BlockNameByState(stateID)
	if name == "snow" {
		layers := (proto.BlockFlagsByState(stateID) & proto.BlockFlagSnowMask) >> proto.BlockFlagSnowShift
		return layers >= 8
	}
	return world.IsSolid(name)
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
	// Always keep at least ±2 Y clearance around eye so thin horizontal slices can see over 1-block steps.
	if win.MinY > eye[1]-2 {
		win.MinY = max(-64, eye[1]-2)
	}
	if win.MaxY < eye[1]+2 {
		win.MaxY = min(319, eye[1]+2)
	}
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
		if ch == nil || y < ch.MinY || y >= ch.MinY+16*len(ch.Sections) {
			return 1 // opaque sentinel (stone) so unloaded chunks & out-of-world Y never X-ray leak!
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
				if IsLightTransmittingState(st) {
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
				if IsLightTransmittingState(st) {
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
				if IsLightTransmittingState(st) {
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
				if IsLightTransmittingState(st) {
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
				if IsLightTransmittingState(st) {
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
				if IsLightTransmittingState(st) {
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
				if IsLightTransmittingState(st) {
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

// VisibleSurfaceSummary aggregates all visible non-filler blocks of a type within a scan window.
type VisibleSurfaceSummary struct {
	Block   string  `json:"b"`
	Count   int     `json:"count"`
	Nearest [3]int  `json:"nearest"`
	Dist    float64 `json:"dist"`
}

func IsBulkFillerBlock(name string) bool {
	if world.IsAir(name) || IsCanopyBlock(name) {
		return true
	}
	switch name {
	case "stone", "cobblestone", "dirt", "coarse_dirt", "rooted_dirt", "grass_block", "dirt_path",
		"podzol", "mycelium", "deepslate", "cobbled_deepslate", "granite", "diorite", "andesite",
		"tuff", "calcite", "gravel", "sand", "red_sand", "sandstone", "red_sandstone", "terracotta",
		"netherrack", "basalt", "blackstone", "soul_sand", "soul_soil", "end_stone", "bedrock",
		"snow", "snow_block", "ice", "packed_ice", "short_grass", "tall_grass", "fern", "large_fern",
		"bush", "leaf_litter", "dead_bush", "seagrass", "tall_seagrass", "kelp", "kelp_plant",
		"dandelion", "poppy", "azure_bluet", "oxeye_daisy", "cornflower", "pink_petals", "wildflowers":
		return true
	}
	return false
}

// SummarizeVisibleSurfaces scans box for all visible non-filler blocks (ores, logs, water, lava, crops,
// workstations, containers, etc.) and returns a compact per-type summary sorted by nearest distance.
func SummarizeVisibleSurfaces(w *world.World, box Box, vis *VisibilityMask, origin [3]int, limit int) []VisibleSurfaceSummary {
	if vis == nil {
		return nil
	}
	box = box.Normalized()
	if limit <= 0 {
		limit = 12
	}

	w.Mu.RLock()
	defer w.Mu.RUnlock()

	type agg struct {
		count   int
		nearest [3]int
		distSq  int
	}
	byBlock := make(map[string]*agg, 16)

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
			for y := box.MinY; y <= box.MaxY; y++ {
				if !vis.IsVisible(x, y, z) {
					continue
				}
				st := ch.GetBlockState(lx, y, lz)
				if st == 0 {
					continue
				}
				name := proto.BlockNameByState(st)
				if IsBulkFillerBlock(name) {
					continue
				}
				dx, dy, dz := x-origin[0], y-origin[1], z-origin[2]
				dSq := dx*dx + dy*dy + dz*dz
				a, exists := byBlock[name]
				if !exists {
					byBlock[name] = &agg{count: 1, nearest: [3]int{x, y, z}, distSq: dSq}
				} else {
					a.count++
					if dSq < a.distSq {
						a.distSq = dSq
						a.nearest = [3]int{x, y, z}
					}
				}
			}
		}
	}

	out := make([]VisibleSurfaceSummary, 0, len(byBlock))
	for name, a := range byBlock {
		out = append(out, VisibleSurfaceSummary{
			Block:   name,
			Count:   a.count,
			Nearest: a.nearest,
			Dist:    math.Round(math.Sqrt(float64(a.distSq))*10) / 10,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dist != out[j].Dist {
			return out[i].Dist < out[j].Dist
		}
		return out[i].Block < out[j].Block
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
