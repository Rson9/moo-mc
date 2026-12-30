package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

// Structure guard: first-principles "don't wreck what a builder made" protection.
//
//  1. Artificial/structural blocks (planks, bricks, glass, doors, stairs, containers, beds, ...) are never
//     mined as a side effect of resource gathering or pathfinding.
//  2. Blocks the bot placed through the build tool are remembered (per dimension) and protected the same way.
//  3. Around the base (anchored on remembered beds / chests / workstations) the surrounding terrain is kept
//     intact: farmland, the grass/dirt surface cover and any block that directly supports or abuts a structure
//     are off-limits unless the caller explicitly forces the dig (deliberate demolition / landscaping).

type forceDigKey struct{}

// withForceDig marks ctx as a deliberate demolition so structure protection is bypassed.
func withForceDig(ctx context.Context) context.Context {
	return context.WithValue(ctx, forceDigKey{}, true)
}

func isForceDig(ctx context.Context) bool {
	v, _ := ctx.Value(forceDigKey{}).(bool)
	return v
}

const (
	homeZoneRadiusXZ = 14
	homeZoneBelow    = 10
	homeZoneAbove    = 16
	protectedBreak   = 4000.0 // pathfinder break cost (ticks) for protected blocks: effectively "walk around"
)

// isStructuralBlock reports whether name is a player-built / worked block rather than natural terrain.
func isStructuralBlock(name string) bool {
	if name == "" || world.IsAir(name) {
		return false
	}
	if world.IsContainer(name) || world.IsFurnace(name) || world.IsBed(name) {
		return true
	}
	for _, pre := range []string{"polished_", "smooth_", "cut_", "chiseled_", "stripped_", "waxed_", "cracked_"} {
		if strings.HasPrefix(name, pre) {
			return true
		}
	}
	for _, suf := range []string{
		"_planks", "_slab", "_stairs", "_wall", "_fence", "_fence_gate", "_door", "_trapdoor",
		"_glass", "_glass_pane", "_wool", "_carpet", "_concrete", "_terracotta", "_bricks", "_tiles",
		"_bed", "_sign", "_hanging_sign", "_banner", "_pressure_plate", "_button", "_shelf",
	} {
		if strings.HasSuffix(name, suf) {
			return true
		}
	}
	switch name {
	case "crafting_table", "enchanting_table", "anvil", "chipped_anvil", "damaged_anvil",
		"smithing_table", "brewing_stand", "grindstone", "stonecutter", "loom", "cartography_table",
		"fletching_table", "composter", "cauldron", "bookshelf", "lectern", "bell", "barrel",
		"glass", "glass_pane", "bricks", "iron_bars", "item_frame", "glow_item_frame", "painting",
		"campfire", "soul_campfire", "hay_block", "lantern", "soul_lantern":
		return true
	}
	return false
}

func isTerrainSurfaceCover(name string) bool {
	switch name {
	case "grass_block", "dirt", "coarse_dirt", "podzol", "mycelium", "rooted_dirt", "moss_block":
		return true
	}
	return false
}

type placedKey struct {
	dim     string
	x, y, z int
}

type placedRegistry struct {
	mu     sync.Mutex
	loaded bool
	path   string
	set    map[placedKey]struct{}
	dirty  int
}

const maxPlacedRegistry = 40000

func (tb *Toolbox) placedFile() string {
	if tb.WorldMem != nil && tb.WorldMem.filePath != "" {
		return filepath.Join(filepath.Dir(tb.WorldMem.filePath), "placed_blocks.json")
	}
	return ""
}

func (tb *Toolbox) placedLocked() *placedRegistry {
	r := &tb.placed
	if !r.loaded {
		r.loaded = true
		r.set = make(map[placedKey]struct{})
		r.path = tb.placedFile()
		if r.path != "" {
			if raw, err := os.ReadFile(r.path); err == nil {
				var rows []struct {
					Dim string `json:"dim"`
					Pos [3]int `json:"pos"`
				}
				if json.Unmarshal(raw, &rows) == nil {
					for _, row := range rows {
						r.set[placedKey{row.Dim, row.Pos[0], row.Pos[1], row.Pos[2]}] = struct{}{}
					}
				}
			}
		}
	}
	return r
}

func (r *placedRegistry) saveLocked() {
	if r.path == "" {
		return
	}
	type row struct {
		Dim string `json:"dim"`
		Pos [3]int `json:"pos"`
	}
	rows := make([]row, 0, len(r.set))
	for k := range r.set {
		rows = append(rows, row{k.dim, [3]int{k.x, k.y, k.z}})
	}
	if raw, err := json.Marshal(rows); err == nil {
		_ = os.MkdirAll(filepath.Dir(r.path), 0755)
		tmp := r.path + ".tmp"
		if os.WriteFile(tmp, raw, 0644) == nil {
			_ = os.Rename(tmp, r.path)
		}
	}
	r.dirty = 0
}

// markPlaced remembers blocks placed by the deliberate build tool so they are treated as structure.
func (tb *Toolbox) markPlaced(dim string, ps [][3]int) {
	if tb == nil || len(ps) == 0 {
		return
	}
	tb.placed.mu.Lock()
	defer tb.placed.mu.Unlock()
	r := tb.placedLocked()
	for _, p := range ps {
		if len(r.set) >= maxPlacedRegistry {
			break
		}
		r.set[placedKey{dim, p[0], p[1], p[2]}] = struct{}{}
	}
	r.saveLocked()
}

func (tb *Toolbox) unmarkPlaced(dim string, x, y, z int) {
	if tb == nil {
		return
	}
	tb.placed.mu.Lock()
	defer tb.placed.mu.Unlock()
	r := tb.placedLocked()
	k := placedKey{dim, x, y, z}
	if _, ok := r.set[k]; ok {
		delete(r.set, k)
		r.dirty++
		if r.dirty >= 8 {
			r.saveLocked()
		}
	}
}

func (tb *Toolbox) isPlacedBlock(dim string, x, y, z int) bool {
	tb.placed.mu.Lock()
	defer tb.placed.mu.Unlock()
	_, ok := tb.placedLocked().set[placedKey{dim, x, y, z}]
	return ok
}

type homeAnchorCache struct {
	mu      sync.Mutex
	dim     string
	at      time.Time
	anchors [][3]int
}

// HomeAnchors returns remembered base anchors (beds, workstations, chests) in the overworld.
func (wm *WorldMemoryStore) HomeAnchors(dim string) [][3]int {
	if wm == nil || (dim != "" && dim != "overworld") {
		return nil
	}
	wm.mu.RLock()
	defer wm.mu.RUnlock()
	var out [][3]int
	for _, p := range wm.pois {
		if p.Dim != "overworld" {
			continue
		}
		switch p.Kind {
		case "bed", "workstation", "chest":
			out = append(out, p.Pos)
		}
	}
	return out
}

func (tb *Toolbox) homeAnchors(dim string) [][3]int {
	c := &tb.homeCache
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dim != dim || time.Since(c.at) > 3*time.Second {
		c.anchors = tb.WorldMem.HomeAnchors(dim)
		c.dim = dim
		c.at = time.Now()
	}
	return c.anchors
}

func (tb *Toolbox) inHomeZone(dim string, x, y, z int) bool {
	for _, a := range tb.homeAnchors(dim) {
		dx, dz, dy := x-a[0], z-a[2], y-a[1]
		if dx < 0 {
			dx = -dx
		}
		if dz < 0 {
			dz = -dz
		}
		if dx <= homeZoneRadiusXZ && dz <= homeZoneRadiusXZ && dy >= -homeZoneBelow && dy <= homeZoneAbove {
			return true
		}
	}
	return false
}

func (tb *Toolbox) hasStructuralNeighbor(dim string, x, y, z int) bool {
	for _, off := range [6][3]int{{1, 0, 0}, {-1, 0, 0}, {0, 0, 1}, {0, 0, -1}, {0, 1, 0}, {0, -1, 0}} {
		nx, ny, nz := x+off[0], y+off[1], z+off[2]
		if isStructuralBlock(tb.World.GetBlockName(nx, ny, nz)) || tb.isPlacedBlock(dim, nx, ny, nz) {
			return true
		}
	}
	return false
}

// structureProtection returns a non-empty reason when breaking (x,y,z) would damage a structure or the
// terrain around the base. blk is the current block name at that position.
func (tb *Toolbox) structureProtection(x, y, z int, blk string) string {
	if tb == nil || tb.World == nil || blk == "" || world.IsAir(blk) || world.IsLiquid(blk) {
		return ""
	}
	dim := tb.World.DimName()
	if dim == "" {
		dim = "overworld"
	}
	if blk == "farmland" {
		return "protected_farmland"
	}
	if isStructuralBlock(blk) || tb.isPlacedBlock(dim, x, y, z) {
		return "protected_structure"
	}
	// Plants, crops, torches and other non-colliding blocks are never "structure": harvesting a wheat field
	// next to the base must keep working.
	if world.IsPassable(blk) {
		return ""
	}
	if tb.WorldMem == nil || !tb.inHomeZone(dim, x, y, z) {
		return ""
	}
	// Around the base: keep the grass/dirt surface cover and anything holding up / hugging a structure.
	if isTerrainSurfaceCover(blk) {
		if above := tb.World.GetBlockName(x, y+1, z); above == "" || world.IsPassable(above) {
			return "protected_home_terrain"
		}
	}
	if tb.hasStructuralNeighbor(dim, x, y, z) {
		return "protected_structure_support"
	}
	return ""
}

func protectionHint(reason string) string {
	switch {
	case strings.HasPrefix(reason, "protected_farmland"):
		return "这是农田耕地，不能当作普通方块挖掉；收割请只挖作物本体。确需拆除请传 force=true。"
	case strings.HasPrefix(reason, "protected_structure_support"):
		return "该方块紧贴/支撑着建筑，挖掉会破坏房屋结构；请换一个远离建筑的地点取材，确需拆除请传 force=true。"
	case strings.HasPrefix(reason, "protected_home_terrain"):
		return "基地周边的草皮/泥土表层受保护，避免把家附近地块挖得坑坑洼洼；请到远离基地的地方取土，确需整地请传 force=true。"
	default:
		return "这是人工建筑方块（自己建造或村庄/房屋结构），默认不拆；确需拆除请传 force=true。"
	}
}
