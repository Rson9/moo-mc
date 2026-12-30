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
	"sync/atomic"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// POI represents an automatically remembered point of interest in long-term spatial memory
// (workstations, chests with last-seen inventory, beds, portals, villages, farms, and exposed ore veins).
// No artificial hard cap is imposed: memories stay archived and surface on-demand via associative recall.
type POI struct {
	Key         string         `json:"key"`
	Dim         string         `json:"dim"`
	Kind        string         `json:"kind"` // chest | workstation | bed | portal | village | spawner | farm | ore
	Block       string         `json:"block"`
	Pos         [3]int         `json:"pos"`
	Items       map[string]int `json:"items,omitempty"`
	UpdatedAt   int64          `json:"updated_at"`
	LastUsedAt  int64          `json:"last_used_at,omitempty"`
	AccessCount int            `json:"access_count,omitempty"`
}

// WorldFact represents a durable, structured milestone or ground-truth world fact
// (e.g. ender_dragon_slain, entered_end, end_portal_active, dragon_egg_seen) that survives
// both context compaction and process restarts.
type WorldFact struct {
	Key       string `json:"key"`
	Value     string `json:"value"`
	Detail    string `json:"detail,omitempty"`
	UpdatedAt int64  `json:"updated_at"`
}

type worldMemoryFile struct {
	POIs  []POI                `json:"pois"`
	Facts map[string]WorldFact `json:"facts,omitempty"`
}

// WorldMemoryStore persists automatically discovered POIs, chest contents, and durable world facts across sessions.
type WorldMemoryStore struct {
	mu            sync.RWMutex
	filePath      string
	pois          map[string]POI
	facts         map[string]WorldFact
	dirty         bool
	OnMilestone   func(key string)
	revMu         sync.Mutex
	scannedRev    map[string]map[world.ChunkKey]uint32
	ChunksScanned atomic.Int64
	ChunksSkipped atomic.Int64
}

func NewWorldMemoryStore(filePath string) *WorldMemoryStore {
	if filePath == "" {
		filePath = "/tmp/moo-agent-world-memory.json"
	}
	wm := &WorldMemoryStore{
		filePath: filePath,
		pois:     make(map[string]POI),
		facts:    make(map[string]WorldFact),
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
				// Migrate legacy mis-classified POIs (spawners were once stored as "village").
				if k, _ := classifyPOIBlock(p.Block); k != "" && k != p.Kind && p.Kind == "village" {
					p.Kind = k
					wm.dirty = true
				}
				wm.pois[p.Key] = p
			}
			for k, fact := range f.Facts {
				if k != "" && fact.Value != "" {
					if fact.Key == "" {
						fact.Key = k
					}
					wm.facts[k] = fact
				}
			}
			wm.pruneLocked()
		}
	}
	return wm
}

// SetFact persists a durable world-state fact on the World-State Blackboard.
func (wm *WorldMemoryStore) SetFact(key, value, detail string) {
	if wm == nil {
		return
	}
	k := strings.TrimSpace(key)
	v := strings.TrimSpace(value)
	d := strings.TrimSpace(detail)
	if k == "" || v == "" {
		return
	}
	wm.mu.Lock()
	defer wm.mu.Unlock()
	if prev, ok := wm.facts[k]; ok && prev.Value == v && prev.Detail == d {
		return
	}
	wm.facts[k] = WorldFact{
		Key:       k,
		Value:     v,
		Detail:    d,
		UpdatedAt: time.Now().Unix(),
	}
	wm.dirty = true
	wm.persistLocked()
}

// GetFact returns a durable fact from the World-State Blackboard.
func (wm *WorldMemoryStore) GetFact(key string) (WorldFact, bool) {
	if wm == nil {
		return WorldFact{}, false
	}
	wm.mu.RLock()
	defer wm.mu.RUnlock()
	f, ok := wm.facts[strings.TrimSpace(key)]
	return f, ok
}

// FormatFacts renders persistent world milestones as a compact single-line summary
// injected at the top of compaction checkpoints and system prompts.
func (wm *WorldMemoryStore) FormatFacts() string {
	if wm == nil {
		return ""
	}
	wm.mu.RLock()
	defer wm.mu.RUnlock()
	if len(wm.facts) == 0 {
		return ""
	}
	keys := make([]string, 0, len(wm.facts))
	for k := range wm.facts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		f := wm.facts[k]
		if f.Detail != "" {
			parts = append(parts, fmt.Sprintf("%s=%s(%s)", f.Key, f.Value, f.Detail))
		} else {
			parts = append(parts, fmt.Sprintf("%s=%s", f.Key, f.Value))
		}
	}
	return strings.Join(parts, "; ")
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
	case "dragon_egg":
		return "milestone", false
	case "bell":
		return "village", false
	case "spawner", "trial_spawner":
		return "spawner", false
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
	case "milestone":
		return 110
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
	case "spawner":
		return 70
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
	raw, err := json.MarshalIndent(worldMemoryFile{POIs: list, Facts: wm.facts}, "", "  ")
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
	// Keep all high-value facilities (portal, milestone, bed, chest, workstation, village) unbounded,
	// while capping noisy transient terrain POIs (ore, farm) by recency so world_memory.json stays compact.
	caps := map[string]int{
		"ore":  180,
		"farm": 120,
	}
	for kind, limit := range caps {
		var entries []POI
		for _, p := range wm.pois {
			if p.Kind == kind {
				entries = append(entries, p)
			}
		}
		if len(entries) <= limit {
			continue
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].UpdatedAt != entries[j].UpdatedAt {
				return entries[i].UpdatedAt > entries[j].UpdatedAt
			}
			return entries[i].Key < entries[j].Key
		})
		for _, evict := range entries[limit:] {
			delete(wm.pois, evict.Key)
			wm.dirty = true
		}
	}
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
	prev := wm.pois[k]
	wm.pois[k] = POI{
		Key:         k,
		Dim:         d,
		Kind:        "chest",
		Block:       block,
		Pos:         pos,
		Items:       copied,
		UpdatedAt:   now,
		LastUsedAt:  now,
		AccessCount: prev.AccessCount + 1,
	}
	wm.dirty = true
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
	dirtyScanned := make(map[world.ChunkKey]uint32)

	w.Mu.RLock()
	if !w.PositionReady || len(w.Chunks) == 0 {
		w.Mu.RUnlock()
		return 0
	}
	dim = normalizeDimName(w.Dimension)
	w.Mu.RUnlock()

	// Snapshot previously verified chunk revisions outside w.Mu to maintain strict lock separation.
	prevRevs := make(map[world.ChunkKey]uint32)
	wm.revMu.Lock()
	if m := wm.scannedRev[dim]; m != nil {
		for k, rv := range m {
			prevRevs[k] = rv
		}
	}
	wm.revMu.Unlock()

	var scannedCnt, skippedCnt int64
	w.Mu.RLock()
	if !w.PositionReady || len(w.Chunks) == 0 {
		w.Mu.RUnlock()
		return 0
	}
	dim = normalizeDimName(w.Dimension)
	pcx := int32(int(math.Floor(w.X)) >> 4)
	pcz := int32(int(math.Floor(w.Z)) >> 4)

	// Scan chunks within 4-chunk radius (64 blocks) of the player, skipping unchanged revisions in O(1).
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
		if prev, known := prevRevs[ck]; known && prev == ch.Rev {
			skippedCnt++
			continue
		}
		scannedCnt++
		dirtyScanned[ck] = ch.Rev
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

	// Only re-validate existing POIs in loaded chunks whose revision changed (or wasn't verified yet).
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
		if _, changed := dirtyScanned[ck]; !changed {
			if _, alreadyVerified := prevRevs[ck]; alreadyVerified {
				continue
			}
		}
		curBlk := w.GetBlockNameLocked(p.Pos[0], p.Pos[1], p.Pos[2])
		curKind, _ := classifyPOIBlock(curBlk)
		if curKind != p.Kind {
			staleKeys = append(staleKeys, k)
		}
	}
	wm.mu.RUnlock()
	w.Mu.RUnlock()

	wm.ChunksScanned.Add(scannedCnt)
	wm.ChunksSkipped.Add(skippedCnt)
	wm.revMu.Lock()
	if wm.scannedRev == nil {
		wm.scannedRev = make(map[string]map[world.ChunkKey]uint32)
	}
	curMap := wm.scannedRev[dim]
	if curMap == nil {
		curMap = make(map[world.ChunkKey]uint32)
		wm.scannedRev[dim] = curMap
	}
	for ck := range curMap {
		if !loadedSet[ck] {
			delete(curMap, ck)
		}
	}
	for ck, rv := range dirtyScanned {
		curMap[ck] = rv
	}
	wm.revMu.Unlock()

	now := time.Now().Unix()
	added := 0
	var newMilestones []string
	wm.mu.Lock()
	for _, sk := range staleKeys {
		delete(wm.pois, sk)
		wm.dirty = true
	}
	for _, d := range discovered {
		// Automatically record high-signal world milestones on the persistent blackboard.
		switch d.block {
		case "dragon_egg":
			_, seenBefore := wm.facts["ender_dragon_slain"]
			wm.facts["dragon_egg_seen"] = WorldFact{
				Key: "dragon_egg_seen", Value: "true",
				Detail:    fmt.Sprintf("%s@[%d,%d,%d]", dim, d.pos[0], d.pos[1], d.pos[2]),
				UpdatedAt: now,
			}
			wm.facts["ender_dragon_slain"] = WorldFact{
				Key: "ender_dragon_slain", Value: "true",
				Detail:    fmt.Sprintf("已见龙蛋于%s@[%d,%d,%d]，无需再刷珍珠/找要塞打龙", dim, d.pos[0], d.pos[1], d.pos[2]),
				UpdatedAt: now,
			}
			wm.dirty = true
			if !seenBefore {
				newMilestones = append(newMilestones, "ender_dragon_slain")
			}
		case "end_portal":
			_, seenBefore := wm.facts["end_portal_active"]
			wm.facts["end_portal_active"] = WorldFact{
				Key: "end_portal_active", Value: "true",
				Detail:    fmt.Sprintf("%s@[%d,%d,%d]", dim, d.pos[0], d.pos[1], d.pos[2]),
				UpdatedAt: now,
			}
			wm.dirty = true
			if !seenBefore {
				newMilestones = append(newMilestones, "end_portal_active")
			}
		}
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
	if dim == "the_nether" {
		if _, exists := wm.facts["entered_nether"]; !exists {
			wm.facts["entered_nether"] = WorldFact{Key: "entered_nether", Value: "true", UpdatedAt: now}
			wm.dirty = true
		}
	} else if dim == "the_end" {
		if _, exists := wm.facts["entered_end"]; !exists {
			wm.facts["entered_end"] = WorldFact{Key: "entered_end", Value: "true", UpdatedAt: now}
			wm.dirty = true
		}
	}
	wm.pruneLocked()
	wm.persistLocked()
	cb := wm.OnMilestone
	wm.mu.Unlock()
	if cb != nil {
		for _, mk := range newMilestones {
			cb(mk)
		}
	}
	return added
}

// FindNearest returns the closest remembered POI matching kind and optional block substring.
func (wm *WorldMemoryStore) FindNearest(dim string, px, py, pz float64, kind, blockSubstr string, maxDist float64) (POI, bool) {
	return wm.FindNearestFiltered(dim, px, py, pz, kind, blockSubstr, maxDist, nil)
}

// FindNearestFiltered returns the closest remembered POI matching kind, optional blockSubstr,
// and optional predicate allow (e.g. skipping recently-full chests!).
func (wm *WorldMemoryStore) FindNearestFiltered(dim string, px, py, pz float64, kind, blockSubstr string, maxDist float64, allow func(POI) bool) (POI, bool) {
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
		if allow != nil && !allow(p) {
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

// expandMemoryQuery maps common Chinese/English survival cues into canonical search tokens
// so associative recall matches both block types and stored chest items naturally.
func expandMemoryQuery(query string) []string {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil
	}
	raw := strings.FieldsFunc(q, func(r rune) bool {
		return r == ' ' || r == ',' || r == '，' || r == '、' || r == '/' || r == ';' || r == '；'
	})
	alias := map[string][]string{
		"箱":   {"chest", "barrel"},
		"箱子":  {"chest", "barrel"},
		"存":   {"chest", "barrel"},
		"炉":   {"furnace", "blast_furnace", "smoker"},
		"熔炉":  {"furnace", "blast_furnace", "smoker"},
		"烧":   {"furnace", "blast_furnace", "smoker"},
		"工作台": {"crafting_table"},
		"合成":  {"crafting_table"},
		"床":   {"bed"},
		"睡":   {"bed"},
		"传送门": {"portal", "nether_portal", "end_portal"},
		"地狱门": {"nether_portal", "portal"},
		"下界":  {"nether_portal", "portal"},
		"农田":  {"farmland", "farm"},
		"种田":  {"farmland", "farm"},
		"麦":   {"farmland", "wheat"},
		"铁":   {"iron"},
		"钻":   {"diamond"},
		"钻石":  {"diamond"},
		"金":   {"gold"},
		"煤":   {"coal"},
		"木":   {"log", "planks"},
		"肉":   {"beef", "porkchop", "mutton", "chicken", "cooked"},
		"食":   {"cooked", "bread", "beef", "porkchop", "apple", "wheat"},
		"村":   {"bell", "village"},
		"附魔":  {"enchanting_table"},
		"铁砧":  {"anvil"},
		"矿":   {"ore", "ancient_debris"},
	}
	seen := map[string]bool{}
	var out []string
	add := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok != "" && !seen[tok] {
			seen[tok] = true
			out = append(out, tok)
		}
	}
	for _, tok := range raw {
		add(tok)
		for k, vals := range alias {
			if strings.Contains(tok, k) {
				for _, v := range vals {
					add(v)
				}
			}
		}
	}
	return out
}

func poiMatchScore(p POI, tokens []string, dist float64) float64 {
	if len(tokens) == 0 {
		return 0
	}
	rel := 0.0
	blk := strings.ToLower(p.Block)
	kind := strings.ToLower(p.Kind)
	for _, tok := range tokens {
		if blk == tok || kind == tok {
			rel += 45
		} else if strings.Contains(blk, tok) || strings.Contains(kind, tok) {
			rel += 28
		}
		for item, cnt := range p.Items {
			if cnt <= 0 {
				continue
			}
			li := strings.ToLower(item)
			if li == tok {
				rel += 55 + math.Min(float64(cnt)*0.2, 15)
			} else if strings.Contains(li, tok) {
				rel += 34 + math.Min(float64(cnt)*0.15, 10)
			}
		}
	}
	if rel <= 0 {
		return 0
	}
	// Reinforce frequently used places and gently prefer closer places.
	familiarity := math.Log1p(float64(p.AccessCount)) * 8.0
	return rel + familiarity - dist*0.18
}

// Recall performs human-like on-demand associative lookup across long-term spatial memory
// and strengthens the recalled nodes' familiarity (AccessCount / LastUsedAt).
func (wm *WorldMemoryStore) Recall(dim string, px, py, pz float64, query string, limit int) []POI {
	if wm == nil {
		return nil
	}
	if limit <= 0 {
		limit = 8
	}
	tokens := expandMemoryQuery(query)
	if len(tokens) == 0 {
		return nil
	}
	d := normalizeDimName(dim)
	type scored struct {
		poi   POI
		score float64
	}
	wm.mu.RLock()
	var localHits []scored
	var otherHits []scored
	for _, p := range wm.pois {
		dist := dist3(px, py, pz, float64(p.Pos[0])+0.5, float64(p.Pos[1])+0.5, float64(p.Pos[2])+0.5)
		sc := poiMatchScore(p, tokens, dist)
		if sc <= 0 {
			continue
		}
		if p.Dim == d {
			localHits = append(localHits, scored{poi: p, score: sc})
		} else {
			otherHits = append(otherHits, scored{poi: p, score: sc - 10})
		}
	}
	wm.mu.RUnlock()

	hits := localHits
	if len(hits) == 0 {
		hits = otherHits
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	if len(hits) > limit {
		hits = hits[:limit]
	}

	now := time.Now().Unix()
	out := make([]POI, 0, len(hits))
	if len(hits) > 0 {
		wm.mu.Lock()
		for _, h := range hits {
			if cur, ok := wm.pois[h.poi.Key]; ok {
				cur.AccessCount++
				cur.LastUsedAt = now
				wm.pois[h.poi.Key] = cur
				wm.dirty = true
				out = append(out, cur)
			} else {
				out = append(out, h.poi)
			}
		}
		wm.persistLocked()
		wm.mu.Unlock()
	}
	return out
}

func formatPOILine(p POI, px, py, pz float64) string {
	dist := dist3(px, py, pz, float64(p.Pos[0])+0.5, float64(p.Pos[1])+0.5, float64(p.Pos[2])+0.5)
	line := fmt.Sprintf("- %s@[%d,%d,%d](%.0fm)", p.Block, p.Pos[0], p.Pos[1], p.Pos[2], dist)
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
	return line
}

// RecallContextual surfaces only the working-memory POIs relevant to the agent's current
// situation (active todos/strategy cues, nearly-full inventory, nighttime, nearby base anchor)
// instead of dumping a fixed static list.
func (wm *WorldMemoryStore) RecallContextual(dim string, px, py, pz float64, contextText string, invUsed int, isNight bool, maxLines int) string {
	if wm == nil {
		return ""
	}
	if maxLines <= 0 {
		maxLines = 8
	}
	var cueParts []string
	if strings.TrimSpace(contextText) != "" {
		cueParts = append(cueParts, contextText)
	}
	if invUsed >= 28 {
		cueParts = append(cueParts, "chest")
	}
	if isNight {
		cueParts = append(cueParts, "bed")
	}
	cueParts = append(cueParts, "portal")

	tokens := expandMemoryQuery(strings.Join(cueParts, " "))
	d := normalizeDimName(dim)

	type scored struct {
		poi   POI
		score float64
	}
	wm.mu.RLock()
	var list []scored
	for _, p := range wm.pois {
		if p.Dim != d {
			continue
		}
		dist := dist3(px, py, pz, float64(p.Pos[0])+0.5, float64(p.Pos[1])+0.5, float64(p.Pos[2])+0.5)
		sc := poiMatchScore(p, tokens, dist)
		// Nearby core anchors (within 24m) stay gently salient in working memory.
		if dist <= 24 && (p.Kind == "chest" || p.Kind == "workstation" || p.Kind == "portal" || p.Kind == "bed") {
			sc += 20 - dist*0.5
		}
		if sc > 0 {
			list = append(list, scored{poi: p, score: sc})
		}
	}
	wm.mu.RUnlock()

	if len(list) == 0 {
		return wm.RenderForPrompt(dim, px, py, pz, maxLines)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].score > list[j].score })
	var sb strings.Builder
	for i := 0; i < len(list) && i < maxLines; i++ {
		sb.WriteString(formatPOILine(list[i].poi, px, py, pz))
		sb.WriteByte('\n')
	}
	return sb.String()
}

// RenderForPrompt returns a compact, distance-sorted summary of remembered POIs and chest contents
// for compaction checkpoints, strategic planning, and situational awareness.
func (wm *WorldMemoryStore) RenderForPrompt(dim string, px, py, pz float64, maxLines int) string {
	if wm == nil {
		return ""
	}
	if maxLines <= 0 {
		maxLines = 10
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
		si := float64(list[i].prio) + math.Log1p(float64(list[i].poi.AccessCount))*8.0 - list[i].dist*0.4
		sj := float64(list[j].prio) + math.Log1p(float64(list[j].poi.AccessCount))*8.0 - list[j].dist*0.4
		if len(list[i].poi.Items) > 0 {
			si += 18
		}
		if len(list[j].poi.Items) > 0 {
			sj += 18
		}
		return si > sj
	})

	var sb strings.Builder
	for i := 0; i < len(list) && i < maxLines; i++ {
		sb.WriteString(formatPOILine(list[i].poi, px, py, pz))
		sb.WriteByte('\n')
	}
	return sb.String()
}
