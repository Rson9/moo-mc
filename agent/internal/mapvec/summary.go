// Package mapvec stores the world map as compact vector data instead of raw 3D voxel sections.
//
// A loaded 16x16x384 chunk holds up to 24 sections x 4096 states (~100-200 KB). Once out of view
// (or for fast spatial retrieval while loaded), we maintain two coupled vector representations:
//  1. 8-dim normalized semantic feature vector Feat [8]uint8 (soil, water, lava, plant, crop,
//     structure, mean elevation, elevation roughness) for O(1) similarity / flat-site / biome filtering;
//  2. Quadtree-merged 2D+height vector rectangles (Leaves) that compress uniform regions within
//     +-tol height into ~3 bytes per leaf (~70-180 bytes/chunk, ~1000x smaller than raw voxels).
package mapvec

import (
	"encoding/binary"
	"errors"
	"hash/fnv"
	"strings"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

type Class uint8

const (
	ClassUnknown Class = iota
	ClassStone
	ClassSoil
	ClassSand
	ClassWater
	ClassLava
	ClassSnow
	ClassPlant // logs, leaves, cactus, bamboo: trees / vegetation canopy
	ClassCrop  // farmland and crops
	ClassStructure
	ClassNether
	ClassEnd
	ClassGravel
	ClassOther
	ClassVoid
	numClasses
)

var classNames = [numClasses]string{
	"unknown", "stone", "soil", "sand", "water", "lava", "snow",
	"plant", "crop", "structure", "nether", "end", "gravel", "other", "void",
}

func (c Class) String() string {
	if c < numClasses {
		return classNames[c]
	}
	return "?"
}

// ParseClass maps a user/tool query keyword to a semantic vector surface class.
func ParseClass(s string) (Class, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "stone", "rock", "mountain":
		return ClassStone, true
	case "soil", "dirt", "grass", "land", "meadow":
		return ClassSoil, true
	case "sand", "desert", "beach":
		return ClassSand, true
	case "water", "river", "lake", "ocean", "sea":
		return ClassWater, true
	case "lava", "magma":
		return ClassLava, true
	case "snow", "ice":
		return ClassSnow, true
	case "plant", "tree", "wood", "forest", "log":
		return ClassPlant, true
	case "crop", "farm", "farmland", "wheat":
		return ClassCrop, true
	case "structure", "house", "building", "base":
		return ClassStructure, true
	case "nether":
		return ClassNether, true
	case "end":
		return ClassEnd, true
	case "gravel":
		return ClassGravel, true
	}
	return ClassUnknown, false
}

// Feature vector indices in Summary.Feat (each quantized to 0..255).
const (
	FeatSoil      = 0 // fraction of columns covered by tillable/natural soil & grass
	FeatWater     = 1 // fraction of columns covered by water
	FeatLava      = 2 // fraction of columns covered by lava
	FeatPlant     = 3 // fraction of columns covered by trees / logs / canopy
	FeatCrop      = 4 // fraction of columns covered by farmland / crops
	FeatStructure = 5 // fraction of columns covered by artificial structure blocks
	FeatMeanY     = 6 // normalized mean surface Y: clamp((meanY + 64) * 255 / 384)
	FeatRoughness = 7 // elevation span clamping: min(255, (maxSolidY - minSolidY) * 8)
	FeatDim       = 8
)

// Leaf is a quadtree vector rectangle covering columns [X, X+Size) x [Z, Z+Size) (chunk-local 0..15).
type Leaf struct {
	X, Z, Size uint8
	H          int16
	Class      Class
}

// Summary is the compact vector representation of one 16x16 chunk.
type Summary struct {
	CX, CZ int32
	Digest uint32        // FNV-1a surface hash for O(1) change detection
	Seen   int64         // unix seconds when last verified
	MaxErr uint8         // max |column height - leaf height| from quadtree merging
	Mask   uint16        // bitmask of Classes present in this chunk
	Feat   [FeatDim]byte // 8-dim semantic & topographic embedding vector
	Leaves []Leaf
}

// DefaultTol is the height merge tolerance (1-block steps are walkable without jumping/pillaring).
const DefaultTol = 1

func classify(name string) Class {
	switch name {
	case "water", "bubble_column":
		return ClassWater
	case "lava":
		return ClassLava
	case "grass_block", "dirt", "coarse_dirt", "podzol", "mycelium", "rooted_dirt", "dirt_path", "moss_block", "mud", "clay":
		return ClassSoil
	case "farmland", "wheat", "carrots", "potatoes", "beetroots", "melon", "pumpkin", "sugar_cane":
		return ClassCrop
	case "sand", "red_sand", "sandstone", "red_sandstone", "suspicious_sand":
		return ClassSand
	case "gravel", "suspicious_gravel":
		return ClassGravel
	case "snow", "snow_block", "powder_snow", "ice", "packed_ice", "blue_ice", "frosted_ice":
		return ClassSnow
	case "netherrack", "basalt", "blackstone", "soul_sand", "soul_soil", "crimson_nylium", "warped_nylium", "magma_block", "nether_bricks", "glowstone", "quartz_block":
		return ClassNether
	case "end_stone", "obsidian", "purpur_block", "end_stone_bricks":
		return ClassEnd
	case "stone", "deepslate", "granite", "diorite", "andesite", "tuff", "calcite", "cobblestone", "bedrock", "dripstone_block", "terracotta", "cobbled_deepslate", "smooth_basalt":
		return ClassStone
	case "crafting_table", "furnace", "blast_furnace", "smoker", "chest", "trapped_chest", "barrel",
		"bookshelf", "bricks", "glass", "glass_pane", "hay_block", "anvil", "enchanting_table":
		return ClassStructure
	}
	if strings.HasSuffix(name, "_log") || strings.HasSuffix(name, "_leaves") || strings.HasSuffix(name, "_stem") ||
		strings.HasSuffix(name, "_wood") || name == "cactus" || name == "bamboo" || name == "vine" {
		return ClassPlant
	}
	if strings.HasSuffix(name, "_ore") {
		return ClassStone
	}
	for _, suf := range []string{
		"_planks", "_slab", "_stairs", "_wall", "_fence", "_fence_gate", "_door", "_trapdoor",
		"_wool", "_carpet", "_concrete", "_terracotta", "_bricks", "_bed", "_glass", "_glass_pane",
		"_sign", "_shulker_box",
	} {
		if strings.HasSuffix(name, suf) {
			return ClassStructure
		}
	}
	return ClassOther
}

// sampleColumn extracts the representative surface (height, class) of one 1x1 column,
// skipping empty 16x16x16 air sections in O(1).
func sampleColumn(ch *world.Chunk, lx, lz int, nether bool) (int16, Class) {
	top := ch.MinY + len(ch.Sections)*16 - 1
	start := top
	if nether && start > 118 {
		start = 118
	}
	for y := start; y >= ch.MinY; {
		si := (y - ch.MinY) >> 4
		if si < 0 || si >= len(ch.Sections) {
			y--
			continue
		}
		sec := ch.Sections[si]
		if sec == nil || (sec.Blocks == nil && sec.SingleState == 0) {
			y = ch.MinY + si*16 - 1
			continue
		}
		name := proto.BlockNameByState(ch.GetBlockState(lx, y, lz))
		if name == "air" || name == "cave_air" || name == "void_air" {
			y--
			continue
		}
		if nether {
			if name == "lava" {
				return int16(y), ClassLava
			}
			if world.IsSolid(name) && y+2 <= top &&
				world.IsPassable(proto.BlockNameByState(ch.GetBlockState(lx, y+1, lz))) &&
				world.IsPassable(proto.BlockNameByState(ch.GetBlockState(lx, y+2, lz))) {
				return int16(y), classify(name)
			}
			y--
			continue
		}
		if world.IsLiquid(name) {
			return int16(y), classify(name)
		}
		if name == "wheat" || name == "carrots" || name == "potatoes" || name == "beetroots" {
			return int16(y), ClassCrop
		}
		if world.IsPassable(name) {
			y--
			continue
		}
		return int16(y), classify(name)
	}
	return int16(ch.MinY), ClassVoid
}

// BuildSummary vectorises a chunk's surface into an 8-dim semantic vector + quadtree rectangle leaves.
// Caller must ensure ch is not concurrently mutated (either under w.Mu.RLock or detached on ForgetChunk).
func BuildSummary(ch *world.Chunk, dim string, tol int, nowUnix int64) Summary {
	var hs [256]int16
	var cs [256]Class
	var counts [numClasses]int
	nether := dim == "the_nether"
	hash := fnv.New32a()
	sumY := 0
	minY, maxY := 32767, -32768
	validCols := 0

	for lz := 0; lz < 16; lz++ {
		for lx := 0; lx < 16; lx++ {
			h, c := sampleColumn(ch, lx, lz, nether)
			idx := lz*16 + lx
			hs[idx], cs[idx] = h, c
			counts[c]++
			if c != ClassVoid {
				hy := int(h)
				sumY += hy
				validCols++
				if c != ClassPlant { // canopy tops shouldn't inflate ground roughness
					if hy < minY {
						minY = hy
					}
					if hy > maxY {
						maxY = hy
					}
				}
			}
			_, _ = hash.Write([]byte{byte(h), byte(h >> 8), byte(c)})
		}
	}

	sum := Summary{CX: ch.X, CZ: ch.Z, Digest: hash.Sum32(), Seen: nowUnix}
	qByte := func(cnt int) byte {
		v := (cnt*255 + 128) / 256
		if v > 255 {
			return 255
		}
		return byte(v)
	}
	sum.Feat[FeatSoil] = qByte(counts[ClassSoil])
	sum.Feat[FeatWater] = qByte(counts[ClassWater])
	sum.Feat[FeatLava] = qByte(counts[ClassLava])
	sum.Feat[FeatPlant] = qByte(counts[ClassPlant])
	sum.Feat[FeatCrop] = qByte(counts[ClassCrop])
	sum.Feat[FeatStructure] = qByte(counts[ClassStructure])
	if validCols > 0 {
		meanY := sumY / validCols
		ny := ((meanY + 64) * 255) / 384
		if ny < 0 {
			ny = 0
		} else if ny > 255 {
			ny = 255
		}
		sum.Feat[FeatMeanY] = byte(ny)
	}
	if maxY >= minY {
		rough := (maxY - minY) * 8
		if rough > 255 {
			rough = 255
		}
		sum.Feat[FeatRoughness] = byte(rough)
	}

	var split func(x0, z0, size int)
	split = func(x0, z0, size int) {
		c0 := cs[z0*16+x0]
		minH, maxH := hs[z0*16+x0], hs[z0*16+x0]
		uniform := true
		for z := z0; z < z0+size && uniform; z++ {
			for x := x0; x < x0+size; x++ {
				i := z*16 + x
				if cs[i] != c0 {
					uniform = false
					break
				}
				if hs[i] < minH {
					minH = hs[i]
				}
				if hs[i] > maxH {
					maxH = hs[i]
				}
			}
		}
		if (uniform && int(maxH-minH) <= 2*tol) || size == 1 {
			h := int16((int(minH) + int(maxH)) / 2)
			errv := int(maxH - h)
			if int(h-minH) > errv {
				errv = int(h - minH)
			}
			if uint8(errv) > sum.MaxErr {
				sum.MaxErr = uint8(errv)
			}
			sum.Leaves = append(sum.Leaves, Leaf{X: uint8(x0), Z: uint8(z0), Size: uint8(size), H: h, Class: c0})
			sum.Mask |= 1 << c0
			return
		}
		half := size / 2
		split(x0, z0, half)
		split(x0+half, z0, half)
		split(x0, z0+half, half)
		split(x0+half, z0+half, half)
	}
	split(0, 0, 16)
	return sum
}

func zig(v int64) uint64   { return uint64((v << 1) ^ (v >> 63)) }
func unzig(u uint64) int64 { return int64(u>>1) ^ -int64(u&1) }

func sizeCode(size uint8) uint8 {
	switch size {
	case 1:
		return 0
	case 2:
		return 1
	case 4:
		return 2
	case 8:
		return 3
	}
	return 4
}

// Encode packs a Summary into compact binary v2:
// 1B ver(2) | varint cx,cz | u32 digest | u32 seen | u8 maxErr | u16 mask | 8B feat | varint nLeaves | leaves...
func Encode(s Summary) []byte {
	buf := make([]byte, 0, 32+len(s.Leaves)*3)
	buf = append(buf, 2)
	buf = binary.AppendUvarint(buf, zig(int64(s.CX)))
	buf = binary.AppendUvarint(buf, zig(int64(s.CZ)))
	buf = binary.LittleEndian.AppendUint32(buf, s.Digest)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(s.Seen))
	buf = append(buf, s.MaxErr)
	buf = binary.LittleEndian.AppendUint16(buf, s.Mask)
	buf = append(buf, s.Feat[:]...)
	buf = binary.AppendUvarint(buf, uint64(len(s.Leaves)))
	prev := int64(64)
	for _, l := range s.Leaves {
		buf = append(buf, l.X<<4|l.Z, sizeCode(l.Size)<<4|uint8(l.Class))
		buf = binary.AppendUvarint(buf, zig(int64(l.H)-prev))
		prev = int64(l.H)
	}
	return buf
}

var errCorrupt = errors.New("mapvec: corrupt summary")

func Decode(b []byte) (Summary, error) {
	var s Summary
	if len(b) < 22 || (b[0] != 2 && b[0] != 1) {
		return s, errCorrupt
	}
	ver := b[0]
	p := 1
	u, n := binary.Uvarint(b[p:])
	if n <= 0 {
		return s, errCorrupt
	}
	s.CX, p = int32(unzig(u)), p+n
	u, n = binary.Uvarint(b[p:])
	if n <= 0 {
		return s, errCorrupt
	}
	s.CZ, p = int32(unzig(u)), p+n
	hdrNeed := 11
	if ver >= 2 {
		hdrNeed = 19
	}
	if len(b) < p+hdrNeed {
		return s, errCorrupt
	}
	s.Digest = binary.LittleEndian.Uint32(b[p:])
	s.Seen = int64(binary.LittleEndian.Uint32(b[p+4:]))
	s.MaxErr = b[p+8]
	s.Mask = binary.LittleEndian.Uint16(b[p+9:])
	p += 11
	if ver >= 2 {
		copy(s.Feat[:], b[p:p+FeatDim])
		p += FeatDim
	}
	cnt, n := binary.Uvarint(b[p:])
	if n <= 0 || cnt > 256 {
		return s, errCorrupt
	}
	p += n
	prev := int64(64)
	s.Leaves = make([]Leaf, 0, cnt)
	for i := uint64(0); i < cnt; i++ {
		if len(b) < p+2 {
			return s, errCorrupt
		}
		xz, sc := b[p], b[p+1]
		p += 2
		d, n := binary.Uvarint(b[p:])
		if n <= 0 {
			return s, errCorrupt
		}
		p += n
		prev += unzig(d)
		s.Leaves = append(s.Leaves, Leaf{
			X: xz >> 4, Z: xz & 15,
			Size: 1 << (sc >> 4), H: int16(prev), Class: Class(sc & 15),
		})
	}
	return s, nil
}

// At returns the quadtree leaf covering chunk-local column (lx, lz) in [0..15].
func (s Summary) At(lx, lz int) (Leaf, bool) {
	for _, l := range s.Leaves {
		if lx >= int(l.X) && lx < int(l.X)+int(l.Size) && lz >= int(l.Z) && lz < int(l.Z)+int(l.Size) {
			return l, true
		}
	}
	return Leaf{}, false
}

// MeanY decodes Feat[FeatMeanY] back to approximate world Y coordinate.
func (s Summary) MeanY() int {
	return (int(s.Feat[FeatMeanY])*384)/255 - 64
}
