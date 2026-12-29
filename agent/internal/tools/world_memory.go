package tools

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

const maxWorldMemoryPOIs = 96

// POI represents an automatically remembered point of interest in the Minecraft world
// (workstations, chests with last-seen inventory, beds, portals, villages, farms, and ore veins).
type POI struct {
	Key       string         `json:"key"`
	Dim       string         `json:"dim"`
	Kind      string         `json:"kind"` // chest | workstation | bed | portal | village | farm | ore
	Block     string         `json:"block"`
	Pos       [3]int         `json:"pos"`
	Items     map[string]int `json:"items,omitempty"`
	UpdatedAt int64          `json:"updated_at"`
}

type worldMemoryFile struct {
	POIs []POI `json:"pois"`
}

// WorldMemoryStore persists automatically discovered POIs and chest contents across sessions.
type WorldMemoryStore struct {
	mu       sync.RWMutex
	filePath string
	pois     map[string]POI
	dirty    bool
}

func NewWorldMemoryStore(filePath string) *WorldMemoryStore {
	if filePath == "" {
		filePath = "/tmp/moo-agent-world-memory.json"
	}
	wm := &WorldMemoryStore{
		filePath: filePath,
		pois:     make(map[string]POI),
	}
	// Drop legacy noisy/untracked POIs from disk on load if their block is no longer tracked.
	if raw, err := os.ReadFile(filePath); err == nil {
		var f worldMemoryFile
		if json.Unmarshal(raw, &f) == nil {
			for _, p := range f.POIs {
				if k, _ := classifyPOIBlock(p.Block); k == "" && len(p.Items) == 0 {
					wm.dirty = true
					continue
				}
				if p.Key == "" {
					p.Key = poiKey(p.Dim, p.Pos)
				}
				wm.pois[p.Key] = p
			}
			wm.pruneLocked()
		}
	}
	return wm
}

func poiKey(dim string, pos [3]int) string {
	return fmt.Sprintf("%s:%d,%d,%d", normalizeDimName(dim), pos[0], pos[1], pos[2])
}

func normalizeDimName(dim string) string {
	d := strings.TrimPrefix(strings.TrimSpace(dim), "minecraft:")
	if d == "" {
		return "overworld"
	}
	return d
}

// classifyPOIBlock classifies a MC block into a tracked POI category, returning ("", false)
// for ordinary terrain blocks. Uses generated protocol tags + canonical MC facility names.
func classifyPOIBlock(name string) (kind string, perChunk bool) {
	if name == "" || name == "air" || name == "cave_air" || name == "void_air" {
		return "", false
	}
	if world.IsContainer(name) || name == "ender_chest" {
		return "chest", false
	}
	switch name {
	case "crafting_table", "furnace", "blast_furnace", "smoker",
		"enchanting_table", "anvil", "chipped_anvil", "damaged_anvil",
		"smithing_table", "brewing_stand", "grindstone", "stonecutter",
		"loom", "cartography_table", "composter", "cauldron", "water_cauldron", "lava_cauldron":
		return "workstation", false
	case "nether_portal", "end_portal", "end_portal_frame", "respawn_anchor", "lodestone":
		return "portal", false
	case "bell", "spawner", "trial_spawner":
		return "village", false
	case "farmland":
		return "farm", true
	case "iron_ore", "deepslate_iron_ore", "diamond_ore", "deepslate_diamond_ore", "ancient_debris":
		return "ore", true
	}
	if proto.BlockHasTag(name, proto.BlockTagBed) {
		return "bed", false
	}
	return "", false
}

func poiPriority(kind string) int {
	switch kind {
	case "portal":
		return 100
	case "bed":
		return 95
	case "chest":
		return 90
	case "workstation":
		return 85
	case "village":
		return 80
	case "farm":
		return 60
	case "ore":
		return 40
	default:
		return 10
	}
}

func (wm *WorldMemoryStore) persistLocked() {
	if wm == nil || !wm.dirty || wm.filePath == "" {
		return
	}
	list := make([]POI, 0, len(wm.pois))
	for _, p := range wm.pois {
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Dim != list[j].Dim {
			return list[i].Dim < list[j].Dim
		}
		if list[i].Kind != list[j].Kind {
			return list[i].Kind < list[j].Kind
		}
		return list[i].Key < list[j].Key
	})
	raw, err := json.MarshalIndent(worldMemoryFile{POIs: list}, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(wm.filePath), 0755)
	tmp := wm.filePath + ".tmp"
	if os.WriteFile(tmp, raw, 0644) == nil {
		if os.Rename(tmp, wm.filePath) == nil {
			wm.dirty = false
		}
	}
}

func (wm *WorldMemoryStore) pruneLocked() {
	if len(wm.pois) <= maxWorldMemoryPOIs {
		return
	}
	list := make([]POI, 0, len(wm.pois))
	for _, p := range wm.pois {
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool {
		pi, pj := poiPriority(list[i].Kind), poiPriority(list[j].Kind)
		if pi != pj {
			return pi > pj
		}
		return list[i].UpdatedAt > list[j].UpdatedAt
	})
	keep := make(map[string]POI, maxWorldMemoryPOIs)
	for i := 0; i < maxWorldMemoryPOIs && i < len(list); i++ {
		keep[list[i].Key] = list[i]
	}
	wm.pois = keep
	wm.dirty = true
}

// RecordChestContents updates the remembered contents of a chest/barrel/shulker and persists to disk.
func (wm *WorldMemoryStore) RecordChestContents(dim string, pos [3]int, block string, items map[string]int) {
	if wm == nil {
		return
	}
	d := normalizeDimName(dim)
	if block == "" {
		block = "chest"
	}
	copied := make(map[string]int, len(items))
	for k, v := range items {
		if v > 0 {
			copied[k] = v
		}
	}
	k := poiKey(d, pos)
	now := time.Now().Unix()
	wm.mu.Lock()
	wm.pois[k] = POI{
		Key:       k,
		Dim:       d,
		Kind:      "chest",
		Block:     block,
		Pos:       pos,
		Items:     copied,
		UpdatedAt: now,
	}
	wm.dirty = true
	wm.pruneLocked()
	wm.persistLocked()
	wm.mu.Unlock()
}

// ScanLoadedChunks indexes POIs from chunks around the player without ever holding w.Mu across
// store locks or disk I/O, and prunes stale POIs whose loaded blocks were broken/changed.
func (wm *WorldMemoryStore) ScanLoadedChunks(w *world.World) int {
	if wm == nil || w == nil {
		return 0
	}

	type foundEntry struct {
		kind     string
		block    string
		pos      [3]int
		perChunk bool
		chunkKey [2]int32
	}

	var discovered []foundEntry
	var dim string
	loadedSet := make(map[world.ChunkKey]bool)

	w.Mu.RLock()
	if !w.PositionReady || len(w.Chunks) == 0 {
		w.Mu.RUnlock()
		return 0
	}
	dim = normalizeDimName(w.Dimension)
	pcx := int32(int(math.Floor(w.X)) >> 4)
	pcz := int32(int(math.Floor(w.Z)) >> 4)

	// Scan chunks within 4-chunk radius (64 blocks) of the player.
	for ck, ch := range w.Chunks {
		if ch == nil {
			continue
		}
		loadedSet[ck] = true
		dx := ck.X - pcx
		dz := ck.Z - pcz
		if dx < -4 || dx > 4 || dz < -4 || dz > 4 {
			continue
		}
		seenChunkKind := make(map[string]bool)
		baseX := int(ck.X) * 16
		baseZ := int(ck.Z) * 16
		for sIdx, sec := range ch.Sections {
			if sec == nil {
				continue
			}
			// Fast-skip uniform sections whose single state isn't a POI.
			if sec.Blocks == nil {
				name := proto.BlockNameByState(int32(sec.SingleState))
				if k, _ := classifyPOIBlock(name); k == "" {
					continue
				}
			}
			secBaseY := ch.MinY + sIdx*16
			for ly := 0; ly < 16; ly++ {
				wy := secBaseY + ly
				for lz := 0; lz < 16; lz++ {
					for lx := 0; lx < 16; lx++ {
						st := sec.Get(lx, ly, lz)
						if st == 0 {
							continue
						}
						bname := proto.BlockNameByState(st)
						kind, perChunk := classifyPOIBlock(bname)
						if kind == "" {
							continue
						}
						// Only remember exposed ores (touching air/cave_air) to avoid x-raying buried blocks or flooding memory.
						if kind == "ore" {
							wx, wz := baseX+lx, baseZ+lz
							exposed := false
							for _, d := range [][3]int{{1, 0, 0}, {-1, 0, 0}, {0, 1, 0}, {0, -1, 0}, {0, 0, 1}, {0, 0, -1}} {
								nb := w.GetBlockNameLocked(wx+d[0], wy+d[1], wz+d[2])
								if nb == "" || nb == "air" || nb == "cave_air" || nb == "void_air" {
									exposed = true
									break
								}
							}
							if !exposed {
								continue
							}
						}
						if perChunk {
							ckey := kind + ":" + bname
							if seenChunkKind[ckey] {
								continue
							}
							seenChunkKind[ckey] = true
						}
						discovered = append(discovered, foundEntry{
							kind:     kind,
							block:    bname,
							pos:      [3]int{baseX + lx, wy, baseZ + lz},
							perChunk: perChunk,
							chunkKey: [2]int32{ck.X, ck.Z},
						})
					}
				}
			}
		}
	}

	// Collect existing POIs in currently loaded chunks to validate freshness under RLock.
	wm.mu.RLock()
	var staleKeys []string
	for k, p := range wm.pois {
		if p.Dim != dim {
			continue
		}
		ck := world.ChunkKey{X: int32(p.Pos[0] >> 4), Z: int32(p.Pos[2] >> 4)}
		if !loadedSet[ck] {
			continue
		}
		curBlk := w.GetBlockNameLocked(p.Pos[0], p.Pos[1], p.Pos[2])
		curKind, _ := classifyPOIBlock(curBlk)
		if curKind != p.Kind {
			staleKeys = append(staleKeys, k)
		}
	}
	wm.mu.RUnlock()
	w.Mu.RUnlock()

	now := time.Now().Unix()
	added := 0
	wm.mu.Lock()
	for _, sk := range staleKeys {
		delete(wm.pois, sk)
		wm.dirty = true
	}
	for _, d := range discovered {
		k := poiKey(dim, d.pos)
		if existing, ok := wm.pois[k]; ok {
			if existing.Block != d.block || existing.Kind != d.kind {
				existing.Block = d.block
				existing.Kind = d.kind
				existing.UpdatedAt = now
				wm.pois[k] = existing
				wm.dirty = true
			}
			continue
		}
		// Spatial clustering: merge identical non-chest blocks within 6 blocks (e.g. a 12-block nether portal -> 1 POI).
		clusterRadiusSq := 36
		if d.kind == "chest" {
			clusterRadiusSq = 2 // collapse double chest (1 block apart) into 1 entry unless distinct contents
		}
		clustered := false
		for _, existing := range wm.pois {
			if existing.Dim != dim || existing.Kind != d.kind || existing.Block != d.block {
				continue
			}
			if d.perChunk && int32(existing.Pos[0]>>4) == d.chunkKey[0] && int32(existing.Pos[2]>>4) == d.chunkKey[1] {
				clustered = true
				break
			}
			dx := existing.Pos[0] - d.pos[0]
			dy := existing.Pos[1] - d.pos[1]
			dz := existing.Pos[2] - d.pos[2]
			if dx*dx+dy*dy+dz*dz <= clusterRadiusSq {
				clustered = true
				break
			}
		}
		if clustered {
			continue
		}
		wm.pois[k] = POI{
			Key:       k,
			Dim:       dim,
			Kind:      d.kind,
			Block:     d.block,
			Pos:       d.pos,
			UpdatedAt: now,
		}
		wm.dirty = true
		added++
	}
	wm.pruneLocked()
	wm.persistLocked()
	wm.mu.Unlock()
	return added
}

// FindNearest returns the closest remembered POI matching kind and optional block substring.
func (wm *WorldMemoryStore) FindNearest(dim string, px, py, pz float64, kind, blockSubstr string, maxDist float64) (POI, bool) {
	if wm == nil {
		return POI{}, false
	}
	d := normalizeDimName(dim)
	blockSubstr = strings.ToLower(strings.TrimSpace(blockSubstr))
	bestDist := math.Inf(1)
	var best POI
	found := false

	wm.mu.RLock()
	defer wm.mu.RUnlock()
	for _, p := range wm.pois {
		if p.Dim != d {
			continue
		}
		if kind != "" && p.Kind != kind {
			continue
		}
		if blockSubstr != "" && !strings.Contains(strings.ToLower(p.Block), blockSubstr) {
			continue
		}
		dist := dist3(px, py, pz, float64(p.Pos[0])+0.5, float64(p.Pos[1])+0.5, float64(p.Pos[2])+0.5)
		if maxDist > 0 && dist > maxDist {
			continue
		}
		if dist < bestDist {
			bestDist = dist
			best = p
			found = true
		}
	}
	return best, found
}

// FindChestWithItem returns the nearest remembered chest that contains an item matching kw.
func (wm *WorldMemoryStore) FindChestWithItem(dim string, px, py, pz float64, kw string) (POI, int, bool) {
	if wm == nil || strings.TrimSpace(kw) == "" {
		return POI{}, 0, false
	}
	d := normalizeDimName(dim)
	bestDist := math.Inf(1)
	var best POI
	bestCnt := 0
	found := false

	wm.mu.RLock()
	defer wm.mu.RUnlock()
	for _, p := range wm.pois {
		if p.Dim != d || p.Kind != "chest" || len(p.Items) == 0 {
			continue
		}
		cnt := 0
		for name, n := range p.Items {
			if n > 0 && matchesItemKeyword(name, kw) {
				cnt += n
			}
		}
		if cnt <= 0 {
			continue
		}
		dist := dist3(px, py, pz, float64(p.Pos[0])+0.5, float64(p.Pos[1])+0.5, float64(p.Pos[2])+0.5)
		if dist < bestDist {
			bestDist = dist
			best = p
			bestCnt = cnt
			found = true
		}
	}
	return best, bestCnt, found
}

// List returns all remembered POIs in the given dimension (or all if dim == "").
func (wm *WorldMemoryStore) List(dim string) []POI {
	if wm == nil {
		return nil
	}
	wm.mu.RLock()
	defer wm.mu.RUnlock()
	filter := ""
	if dim != "" {
		filter = normalizeDimName(dim)
	}
	out := make([]POI, 0, len(wm.pois))
	for _, p := range wm.pois {
		if filter != "" && p.Dim != filter {
			continue
		}
		out = append(out, p)
	}
	return out
}

// RenderForPrompt returns a compact, distance-sorted summary of remembered POIs and chest contents
// for compaction checkpoints, strategic planning, and situational awareness.
func (wm *WorldMemoryStore) RenderForPrompt(dim string, px, py, pz float64, maxLines int) string {
	if wm == nil {
		return ""
	}
	if maxLines <= 0 {
		maxLines = 14
	}
	d := normalizeDimName(dim)
	type scored struct {
		poi  POI
		dist float64
		prio int
	}
	wm.mu.RLock()
	var list []scored
	for _, p := range wm.pois {
		if p.Dim != d {
			continue
		}
		dist := dist3(px, py, pz, float64(p.Pos[0])+0.5, float64(p.Pos[1])+0.5, float64(p.Pos[2])+0.5)
		list = append(list, scored{poi: p, dist: dist, prio: poiPriority(p.Kind)})
	}
	wm.mu.RUnlock()
	if len(list) == 0 {
		return ""
	}
	sort.Slice(list, func(i, j int) bool {
		// Prioritize facilities/chests with known items and nearby POIs.
		si := float64(list[i].prio) - list[i].dist*0.4
		sj := float64(list[j].prio) - list[j].dist*0.4
		if len(list[i].poi.Items) > 0 {
			si += 18
		}
		if len(list[j].poi.Items) > 0 {
			sj += 18
		}
		return si > sj
	})

	// Deduplicate identical workstation/bed/chest types right next to each other (within 2 blocks)
	// except keep chests with known items distinct.
	var sb strings.Builder
	emitted := 0
	for _, s := range list {
		if emitted >= maxLines {
			break
		}
		p := s.poi
		line := fmt.Sprintf("- %s@[%d,%d,%d](%.0fm)", p.Block, p.Pos[0], p.Pos[1], p.Pos[2], s.dist)
		if len(p.Items) > 0 {
			type kv struct {
				k string
				v int
			}
			var kvs []kv
			for k, v := range p.Items {
				if v > 0 {
					kvs = append(kvs, kv{k, v})
				}
			}
			sort.Slice(kvs, func(i, j int) bool {
				if kvs[i].v != kvs[j].v {
					return kvs[i].v > kvs[j].v
				}
				return kvs[i].k < kvs[j].k
			})
			parts := make([]string, 0, 5)
			for i := 0; i < len(kvs) && i < 5; i++ {
				parts = append(parts, fmt.Sprintf("%s×%d", kvs[i].k, kvs[i].v))
			}
			if len(kvs) > 5 {
				parts = append(parts, fmt.Sprintf("等%d种", len(kvs)))
			}
			line += " 内含: " + strings.Join(parts, ", ")
		}
		sb.WriteString(line)
		sb.WriteByte('\n')
		emitted++
	}
	return sb.String()
}
