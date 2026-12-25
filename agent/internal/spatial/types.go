package spatial

import (
	"fmt"
	"hash/fnv"
	"strings"
	"sync"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

// Box represents an inclusive 3D integer bounding box [Min..Max].
type Box struct {
	MinX, MinY, MinZ int
	MaxX, MaxY, MaxZ int
}

func (b Box) Normalized() Box {
	if b.MinX > b.MaxX {
		b.MinX, b.MaxX = b.MaxX, b.MinX
	}
	if b.MinY > b.MaxY {
		b.MinY, b.MaxY = b.MaxY, b.MinY
	}
	if b.MinZ > b.MaxZ {
		b.MinZ, b.MaxZ = b.MaxZ, b.MinZ
	}
	return b
}

func (b Box) DX() int { return b.MaxX - b.MinX + 1 }
func (b Box) DY() int { return b.MaxY - b.MinY + 1 }
func (b Box) DZ() int { return b.MaxZ - b.MinZ + 1 }

func (b Box) Volume() int {
	if b.MaxX < b.MinX || b.MaxY < b.MinY || b.MaxZ < b.MinZ {
		return 0
	}
	return b.DX() * b.DY() * b.DZ()
}

func (b Box) Contains(x, y, z int) bool {
	return x >= b.MinX && x <= b.MaxX &&
		y >= b.MinY && y <= b.MaxY &&
		z >= b.MinZ && z <= b.MaxZ
}

func (b Box) Array() [6]int {
	return [6]int{b.MinX, b.MinY, b.MinZ, b.MaxX, b.MaxY, b.MaxZ}
}

// Span is a single standable or liquid surface layer at column (x, z).
type Span struct {
	YFloor      int    `json:"y"`
	FloorBlock  string `json:"floor"`
	Headroom    int    `json:"headroom"`
	CeilingY    int    `json:"ceiling_y,omitempty"`
	SkyExposed  bool   `json:"sky"`
	Hazard      bool   `json:"hazard,omitempty"`
	LiquidDepth int    `json:"liquid_depth,omitempty"`
}

// Heightfield stores all vertical spans for each (x, z) column in Window.
type Heightfield struct {
	Window Box
	DX, DZ int
	Cols   [][]Span // indexed by (z-MinZ)*DX + (x-MinX)
}

func (hf *Heightfield) ColIndex(x, z int) int {
	if x < hf.Window.MinX || x > hf.Window.MaxX || z < hf.Window.MinZ || z > hf.Window.MaxZ {
		return -1
	}
	return (z-hf.Window.MinZ)*hf.DX + (x - hf.Window.MinX)
}

func (hf *Heightfield) SpansAt(x, z int) []Span {
	idx := hf.ColIndex(x, z)
	if idx < 0 {
		return nil
	}
	return hf.Cols[idx]
}

// Portal represents a physical passage or topological opening connecting regions.
type Portal struct {
	Pos      [3]int `json:"pos"`
	Type     string `json:"type"`
	FromRef  string `json:"-"`
	ToRef    string `json:"to"`
	Passable bool   `json:"passable"`
	Open     *bool  `json:"open,omitempty"`
}

// NotableBlock is a physically functional block inside or bounding a region.
type NotableBlock struct {
	Block string `json:"b"`
	Pos   [3]int `json:"pos"`
}

// Region is a contiguous walkable spatial component derived purely from geometry and physics.
type Region struct {
	Ref            string         `json:"ref"`
	Kind           string         `json:"kind"` // "open" or "enclosed"
	Anchor         [3]int         `json:"-"`
	Box            [6]int         `json:"box"`
	Area           int            `json:"area"`
	YRange         [2]int         `json:"y"`
	EnclosureRatio float64        `json:"enclosure,omitempty"`
	Portals        []Portal       `json:"portals,omitempty"`
	Notable        []NotableBlock `json:"notable,omitempty"`
}

// SpatialGraph holds segmented regions and their portal connectivity within Window.
type SpatialGraph struct {
	Window       Box
	Regions      []Region
	CellToRegion map[[3]int]string
	RegionByRef  map[string]*Region
}

// VoxelBox is a lossless compressed axis-aligned box of identical block names.
type VoxelBox struct {
	Block string  `json:"b"`
	Box   *[6]int `json:"box,omitempty"`
	Pos   *[3]int `json:"pos,omitempty"`
}

type graphCacheEntry struct {
	key     cacheKey
	hf      *Heightfield
	graph   *SpatialGraph
	revHash uint64
}

type cacheKey struct {
	box Box
}

type voxelSnapshot struct {
	ID     string
	Box    Box
	Blocks []string
}

// Engine executes on-demand spatial queries over a live world.World with Section.Rev caching.
type Engine struct {
	World *world.World

	mu         sync.Mutex
	cache      []graphCacheEntry
	snapshots  []voxelSnapshot
	nextSnapID int
}

func NewEngine(w *world.World) *Engine {
	return &Engine{World: w}
}

// sectionRevHash computes a fast FNV-64a hash of dimension, chunk revs, and Section.Rev values overlapping box.
func (e *Engine) sectionRevHash(box Box) uint64 {
	h := fnv.New64a()
	e.World.Mu.RLock()
	defer e.World.Mu.RUnlock()

	_, _ = h.Write([]byte(e.World.Dimension))
	_, _ = h.Write([]byte{0})

	minCX := int32(box.MinX >> 4)
	maxCX := int32(box.MaxX >> 4)
	minCZ := int32(box.MinZ >> 4)
	maxCZ := int32(box.MaxZ >> 4)
	var buf [12]byte
	for cx := minCX; cx <= maxCX; cx++ {
		for cz := minCZ; cz <= maxCZ; cz++ {
			ch, ok := e.World.Chunks[world.ChunkKey{X: cx, Z: cz}]
			if !ok {
				continue
			}
			chRev := ch.Rev
			buf[0] = byte(cx)
			buf[1] = byte(cz)
			buf[2] = byte(chRev)
			buf[3] = byte(chRev >> 8)
			buf[4] = byte(chRev >> 16)
			buf[5] = byte(chRev >> 24)
			_, _ = h.Write(buf[:6])
			for si, sec := range ch.Sections {
				if sec == nil {
					continue
				}
				secMinY := ch.MinY + si*16
				secMaxY := secMinY + 15
				if secMaxY < box.MinY-8 || secMinY > box.MaxY+32 {
					continue
				}
				rev := sec.Rev
				buf[0] = byte(cx)
				buf[1] = byte(cz)
				buf[2] = byte(si)
				buf[3] = byte(rev)
				buf[4] = byte(rev >> 8)
				buf[5] = byte(rev >> 16)
				buf[6] = byte(rev >> 24)
				buf[7] = 1
				_, _ = h.Write(buf[:8])
			}
		}
	}
	return h.Sum64()
}

// GetHeightfieldAndGraph returns a cached or freshly computed (Heightfield, SpatialGraph) for box.
func (e *Engine) GetHeightfieldAndGraph(box Box) (*Heightfield, *SpatialGraph) {
	box = box.Normalized()
	rev := e.sectionRevHash(box)

	e.mu.Lock()
	for i := range e.cache {
		if e.cache[i].key.box == box && e.cache[i].revHash == rev {
			hf, g := e.cache[i].hf, e.cache[i].graph
			e.mu.Unlock()
			return hf, g
		}
	}
	e.mu.Unlock()

	hf := BuildHeightfield(e.World, box)
	g := BuildGraph(e.World, hf)

	e.mu.Lock()
	defer e.mu.Unlock()
	const maxCache = 12
	for i := range e.cache {
		if e.cache[i].key.box == box {
			e.cache[i] = graphCacheEntry{key: cacheKey{box: box}, hf: hf, graph: g, revHash: rev}
			return hf, g
		}
	}
	if len(e.cache) >= maxCache {
		copy(e.cache, e.cache[1:])
		e.cache[len(e.cache)-1] = graphCacheEntry{key: cacheKey{box: box}, hf: hf, graph: g, revHash: rev}
	} else {
		e.cache = append(e.cache, graphCacheEntry{key: cacheKey{box: box}, hf: hf, graph: g, revHash: rev})
	}
	return hf, g
}

// Pure physical block classification helpers (zero task-specific hardcoding).

func IsHazardBlock(name string) bool {
	return name == "lava" || name == "fire" || name == "soul_fire" ||
		name == "campfire" || name == "soul_campfire" || name == "magma_block" ||
		name == "cactus" || name == "sweet_berry_bush" || name == "wither_rose" ||
		name == "pointed_dripstone"
}

func IsCanopyBlock(name string) bool {
	return strings.HasSuffix(name, "_leaves") || name == "mangrove_roots"
}

func IsPortalBlock(name string) bool {
	return world.IsDoor(name) || name == "iron_door" || world.IsFenceGate(name) ||
		strings.HasSuffix(name, "_trapdoor") || world.IsClimbable(name)
}

func IsNotableFunctionalBlock(name string) bool {
	if world.IsAir(name) {
		return false
	}
	if world.IsContainer(name) || world.IsFurnace(name) || world.IsBed(name) || IsPortalBlock(name) {
		return true
	}
	switch name {
	case "crafting_table", "enchanting_table", "anvil", "chipped_anvil", "damaged_anvil",
		"grindstone", "smithing_table", "stonecutter", "loom", "cartography_table",
		"brewing_stand", "bell", "composter", "lectern", "cauldron", "water_cauldron",
		"lava_cauldron", "beacon", "respawn_anchor", "lodestone", "nether_portal",
		"end_portal", "end_portal_frame", "spawner", "trial_spawner", "vault",
		"torch", "wall_torch", "lantern", "soul_lantern", "campfire", "soul_campfire":
		return true
	}
	return strings.HasSuffix(name, "_button") || strings.HasSuffix(name, "_pressure_plate") ||
		name == "lever" || strings.HasSuffix(name, "_sign") || strings.HasSuffix(name, "_hanging_sign")
}

// MatchesPredicate evaluates a purely physical or block-name predicate against blockName.
func MatchesPredicate(blockName, pred string) bool {
	p := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(pred)), "minecraft:")
	switch p {
	case "", "any":
		return true
	case "air":
		return world.IsAir(blockName)
	case "solid", "flat":
		return world.IsSolid(blockName)
	case "passable":
		return world.IsPassable(blockName) && !world.IsLiquid(blockName)
	case "replaceable":
		return world.IsReplaceable(blockName)
	case "liquid":
		return world.IsLiquid(blockName)
	case "hazard":
		return IsHazardBlock(blockName)
	case "portal":
		return IsPortalBlock(blockName)
	case "functional":
		return IsNotableFunctionalBlock(blockName)
	default:
		return blockName == p || strings.Contains(blockName, p)
	}
}

// ParseRegionRef parses "region:x,y,z" into [3]int.
func ParseRegionRef(ref string) ([3]int, bool) {
	if !strings.HasPrefix(ref, "region:") {
		return [3]int{}, false
	}
	var x, y, z int
	n, err := fmt.Sscanf(strings.TrimPrefix(ref, "region:"), "%d,%d,%d", &x, &y, &z)
	if err != nil || n != 3 {
		return [3]int{}, false
	}
	return [3]int{x, y, z}, true
}
