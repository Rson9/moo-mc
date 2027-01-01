package tools

import (
	"fmt"
	"math"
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
// For production patches such as "farm", Vec stores a compact state peg [farmland, growing, mature, hydrated]
// refreshed on arrival so the agent never loses track of base facilities after walking away.
type POI struct {
	Key         string         `json:"key"`
	Dim         string         `json:"dim"`
	Kind        string         `json:"kind"` // chest | workstation | bed | portal | village | spawner | farm | ore
	Block       string         `json:"block"`
	Pos         [3]int         `json:"pos"`
	Inspected   bool           `json:"inspected,omitempty"`
	Vec         [4]int         `json:"vec,omitempty"`
	Items       map[string]int `json:"items,omitempty"`
	UpdatedAt   int64          `json:"updated_at"`
	LastUsedAt  int64          `json:"last_used_at,omitempty"`
	AccessCount int            `json:"access_count,omitempty"`
}

// PeerStatus tracks a teammate's lightweight status peg in the Memory Palace
// (dimension, last-seen coordinates, held item, readiness tags such as food=ready, and stated intent).
type PeerStatus struct {
	Name      string            `json:"name"`
	Dim       string            `json:"dim,omitempty"`
	Pos       [3]int            `json:"pos,omitempty"`
	HasPos    bool              `json:"has_pos,omitempty"`
	HeldItem  string            `json:"held_item,omitempty"`
	Tags      map[string]string `json:"tags,omitempty"`
	Ready     bool              `json:"ready,omitempty"`
	Intent    string            `json:"intent,omitempty"`
	LastChat  string            `json:"last_chat,omitempty"`
	UpdatedAt int64             `json:"updated_at"`
}

// PalaceLocus groups nearby facilities within ~36m XZ and <=16m vertical Y into a single 3D Memory Palace room/anchor
// so high-altitude End Ships (Y=135) never collapse into ground towers (Y=93), while explicitly surfacing uninspected treasure chests.
type PalaceLocus struct {
	Dim               string   `json:"dim"`
	Center            [3]int   `json:"center"`
	DistM             int      `json:"dist_m"`
	Chests            int      `json:"chests"`
	ChestPos          [3]int   `json:"chest_pos,omitempty"`
	UninspectedChests int      `json:"uninspected_chests,omitempty"`
	UninspectedPos    [3]int   `json:"uninspected_pos,omitempty"`
	Workstations      []string `json:"workstations,omitempty"`
	Beds              int      `json:"beds,omitempty"`
	Portals           []string `json:"portals,omitempty"`
	FarmPos           *[3]int  `json:"farm_pos,omitempty"`
	FarmVec           [4]int   `json:"farm_vec,omitempty"`
	FarmStatus        string   `json:"farm_status,omitempty"`
	FarmUpdatedAt     int64    `json:"farm_updated_at,omitempty"`
	TopStock          []string `json:"top_stock,omitempty"`
}

type ChestStockHit struct {
	Dim     string         `json:"dim"`
	Block   string         `json:"block"`
	Pos     [3]int         `json:"pos"`
	DistM   int            `json:"dist_m"`
	Matched map[string]int `json:"matched"`
}

type PatchHit struct {
	Dim    string `json:"dim"`
	Kind   string `json:"kind"`
	Block  string `json:"block"`
	Pos    [3]int `json:"pos"`
	DistM  int    `json:"dist_m"`
	Vec    [4]int `json:"vec,omitempty"`
	Status string `json:"status,omitempty"`
}

// ResourceFourTuple answers any item/domain keyword query with the unified 4-source state:
// Self (carried) + Peers (teammate status) + Chests (inverted stock coordinates) + Patches (farm/workstation/ore vectors).
type ResourceFourTuple struct {
	Query   string          `json:"query"`
	Self    map[string]int  `json:"self,omitempty"`
	Peers   []PeerStatus    `json:"peers,omitempty"`
	Chests  []ChestStockHit `json:"chests,omitempty"`
	Patches []PatchHit      `json:"patches,omitempty"`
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
	POIs  []POI                 `json:"pois"`
	Facts map[string]WorldFact  `json:"facts,omitempty"`
	Peers map[string]PeerStatus `json:"peers,omitempty"`
}

// WorldMemoryStore persists automatically discovered POIs, inverted chest item indexes, teammate pegs,
// and durable world facts in SQLite WAL (state.db) with synchronized O(1) in-memory secondary indexes.
type WorldMemoryStore struct {
	mu            sync.RWMutex
	sdb           *StateDB
	pois          map[string]POI
	byDim         map[string]map[string]struct{} // dim -> poiKey set
	itemIndex     map[string]map[string]int      // lower(item) -> poiKey -> count
	facts         map[string]WorldFact
	peers         map[string]PeerStatus
	OnMilestone   func(key string)
	revMu         sync.Mutex
	scannedRev    map[string]map[world.ChunkKey]uint32
	ChunksScanned atomic.Int64
	ChunksSkipped atomic.Int64
}

func NewWorldMemoryStore(pathOrDir string) *WorldMemoryStore {
	sdb := OpenStateDB(pathOrDir)
	wm := &WorldMemoryStore{
		sdb:       sdb,
		pois:      make(map[string]POI),
		byDim:     make(map[string]map[string]struct{}),
		itemIndex: make(map[string]map[string]int),
		facts:     make(map[string]WorldFact),
		peers:     make(map[string]PeerStatus),
	}
	wm.loadFromDBLocked()
	wm.coalesceFarmPatchesLocked()
	wm.pruneLocked()
	return wm
}

func (wm *WorldMemoryStore) putMemLocked(p POI) {
	p.Dim = normalizeDimName(p.Dim)
	if p.Key == "" {
		p.Key = poiKey(p.Dim, p.Pos)
	}
	if old, existed := wm.pois[p.Key]; existed && len(old.Items) > 0 {
		for item := range old.Items {
			li := strings.ToLower(item)
			if m := wm.itemIndex[li]; m != nil {
				delete(m, p.Key)
				if len(m) == 0 {
					delete(wm.itemIndex, li)
				}
			}
		}
	}
	wm.pois[p.Key] = p
	dm := wm.byDim[p.Dim]
	if dm == nil {
		dm = make(map[string]struct{})
		wm.byDim[p.Dim] = dm
	}
	dm[p.Key] = struct{}{}
	for item, cnt := range p.Items {
		if cnt <= 0 || item == "" {
			continue
		}
		li := strings.ToLower(item)
		im := wm.itemIndex[li]
		if im == nil {
			im = make(map[string]int)
			wm.itemIndex[li] = im
		}
		im[p.Key] = cnt
	}
}

func (wm *WorldMemoryStore) delMemLocked(k string) (POI, bool) {
	old, ok := wm.pois[k]
	if !ok {
		return POI{}, false
	}
	delete(wm.pois, k)
	if dm := wm.byDim[old.Dim]; dm != nil {
		delete(dm, k)
	}
	for item := range old.Items {
		li := strings.ToLower(item)
		if im := wm.itemIndex[li]; im != nil {
			delete(im, k)
			if len(im) == 0 {
				delete(wm.itemIndex, li)
			}
		}
	}
	return old, true
}

func (wm *WorldMemoryStore) loadFromDBLocked() {
	if wm.sdb == nil || wm.sdb.db == nil {
		return
	}
	db := wm.sdb.db
	itemsByKey := make(map[string]map[string]int)
	if irows, err := db.Query(`SELECT dim, x, y, z, item, count FROM poi_items WHERE count > 0`); err == nil {
		for irows.Next() {
			var dim, item string
			var x, y, z, cnt int
			if irows.Scan(&dim, &x, &y, &z, &item, &cnt) == nil && item != "" && cnt > 0 {
				k := poiKey(dim, [3]int{x, y, z})
				m := itemsByKey[k]
				if m == nil {
					m = make(map[string]int)
					itemsByKey[k] = m
				}
				m[item] = cnt
			}
		}
		irows.Close()
	}

	var dropPos [][4]any
	if rows, err := db.Query(`SELECT dim, x, y, z, kind, block, inspected, v0, v1, v2, v3, updated_at, last_used_at, access_count FROM pois`); err == nil {
		for rows.Next() {
			var p POI
			var insp int
			if rows.Scan(&p.Dim, &p.Pos[0], &p.Pos[1], &p.Pos[2], &p.Kind, &p.Block, &insp,
				&p.Vec[0], &p.Vec[1], &p.Vec[2], &p.Vec[3], &p.UpdatedAt, &p.LastUsedAt, &p.AccessCount) != nil {
				continue
			}
			p.Dim = normalizeDimName(p.Dim)
			p.Key = poiKey(p.Dim, p.Pos)
			p.Inspected = insp != 0
			p.Items = itemsByKey[p.Key]
			if len(p.Items) > 0 {
				p.Inspected = true
			}
			if k, _ := classifyPOIBlock(p.Block); k == "" && len(p.Items) == 0 {
				dropPos = append(dropPos, [4]any{p.Dim, p.Pos[0], p.Pos[1], p.Pos[2]})
				continue
			} else if k != "" && k != p.Kind && p.Kind == "village" {
				p.Kind = k
			}
			wm.putMemLocked(p)
		}
		rows.Close()
	}
	for _, dp := range dropPos {
		_, _ = db.Exec(`DELETE FROM pois WHERE dim=? AND x=? AND y=? AND z=?`, dp[0], dp[1], dp[2], dp[3])
	}

	if frows, err := db.Query(`SELECT key, value, detail, updated_at FROM world_facts`); err == nil {
		for frows.Next() {
			var f WorldFact
			if frows.Scan(&f.Key, &f.Value, &f.Detail, &f.UpdatedAt) == nil && f.Key != "" {
				wm.facts[f.Key] = f
			}
		}
		frows.Close()
	}

	if prows, err := db.Query(`SELECT key, name, dim, x, y, z, has_pos, held_item, food_tag, ready, intent, last_chat, updated_at FROM peers`); err == nil {
		for prows.Next() {
			var k, foodTag string
			var p PeerStatus
			var hasPos, ready int
			if prows.Scan(&k, &p.Name, &p.Dim, &p.Pos[0], &p.Pos[1], &p.Pos[2], &hasPos, &p.HeldItem, &foodTag, &ready, &p.Intent, &p.LastChat, &p.UpdatedAt) == nil && k != "" {
				p.HasPos = hasPos != 0
				p.Ready = ready != 0
				if foodTag != "" {
					p.Tags = map[string]string{"food": foodTag}
				}
				if p.Name == "" {
					p.Name = k
				}
				wm.peers[k] = p
			}
		}
		prows.Close()
	}
}

func (wm *WorldMemoryStore) dbUpsertPOIsLocked(upserts []POI, deletes []POI, syncItems bool) {
	if wm.sdb == nil || wm.sdb.db == nil || (len(upserts) == 0 && len(deletes) == 0) {
		return
	}
	tx, err := wm.sdb.db.Begin()
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()

	for _, d := range deletes {
		_, _ = tx.Exec(`DELETE FROM pois WHERE dim=? AND x=? AND y=? AND z=?`, d.Dim, d.Pos[0], d.Pos[1], d.Pos[2])
		_, _ = tx.Exec(`DELETE FROM poi_items WHERE dim=? AND x=? AND y=? AND z=?`, d.Dim, d.Pos[0], d.Pos[1], d.Pos[2])
	}
	if len(upserts) > 0 {
		stmt, err := tx.Prepare(`INSERT OR REPLACE INTO pois (dim, x, y, z, kind, block, inspected, v0, v1, v2, v3, updated_at, last_used_at, access_count) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return
		}
		defer stmt.Close()
		for _, p := range upserts {
			insp := 0
			if p.Inspected {
				insp = 1
			}
			if _, err := stmt.Exec(p.Dim, p.Pos[0], p.Pos[1], p.Pos[2], p.Kind, p.Block, insp, p.Vec[0], p.Vec[1], p.Vec[2], p.Vec[3], p.UpdatedAt, p.LastUsedAt, p.AccessCount); err != nil {
				return
			}
			if syncItems {
				_, _ = tx.Exec(`DELETE FROM poi_items WHERE dim=? AND x=? AND y=? AND z=?`, p.Dim, p.Pos[0], p.Pos[1], p.Pos[2])
				for item, cnt := range p.Items {
					if cnt > 0 && item != "" {
						_, _ = tx.Exec(`INSERT INTO poi_items (dim, x, y, z, item, count) VALUES (?, ?, ?, ?, ?, ?)`, p.Dim, p.Pos[0], p.Pos[1], p.Pos[2], item, cnt)
					}
				}
			}
		}
	}
	_ = tx.Commit()
}

func (wm *WorldMemoryStore) dbUpsertFactLocked(f WorldFact) {
	if wm.sdb == nil || wm.sdb.db == nil || f.Key == "" {
		return
	}
	_, _ = wm.sdb.db.Exec(`INSERT OR REPLACE INTO world_facts (key, value, detail, updated_at) VALUES (?, ?, ?, ?)`,
		f.Key, f.Value, f.Detail, f.UpdatedAt)
}

func (wm *WorldMemoryStore) dbUpsertPeerLocked(nk string, p PeerStatus) {
	if wm.sdb == nil || wm.sdb.db == nil || nk == "" {
		return
	}
	hasPos, ready := 0, 0
	if p.HasPos {
		hasPos = 1
	}
	if p.Ready {
		ready = 1
	}
	foodTag := ""
	if p.Tags != nil {
		foodTag = p.Tags["food"]
	}
	_, _ = wm.sdb.db.Exec(`INSERT OR REPLACE INTO peers (key, name, dim, x, y, z, has_pos, held_item, food_tag, ready, intent, last_chat, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		nk, p.Name, p.Dim, p.Pos[0], p.Pos[1], p.Pos[2], hasPos, p.HeldItem, foodTag, ready, p.Intent, p.LastChat, p.UpdatedAt)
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
	f := WorldFact{
		Key:       k,
		Value:     v,
		Detail:    d,
		UpdatedAt: time.Now().Unix(),
	}
	wm.facts[k] = f
	wm.dbUpsertFactLocked(f)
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
// for ordinary terrain blocks. Uses generated MC 26.4.1 Bootstrap classes & vanilla tags.
func classifyPOIBlock(name string) (kind string, perChunk bool) {
	if name == "" || world.IsAir(name) {
		return "", false
	}
	if world.IsContainer(name) {
		return "chest", false
	}
	if world.IsWorkstation(name) {
		return "workstation", false
	}
	if proto.BlockHasTag(name, proto.BlockTagBed) {
		return "bed", false
	}
	if proto.BlockInTag(name, "iron_ores") || proto.BlockInTag(name, "diamond_ores") || name == "ancient_debris" {
		return "ore", true
	}
	switch name {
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
	}
	return "", false
}

func poiPriority(kind string) int {
	switch kind {
	case "death":
		return 120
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

func (wm *WorldMemoryStore) pruneLocked() {
	// Keep all high-value facilities (portal, milestone, bed, chest, workstation, village) unbounded,
	// while capping noisy transient terrain POIs (ore, farm) by recency.
	caps := map[string]int{
		"ore":  180,
		"farm": 120,
	}
	var deleted []POI
	nowUnix := time.Now().Unix()
	for k, p := range wm.pois {
		if deathPOIStale(p, nowUnix) {
			if old, ok := wm.delMemLocked(k); ok {
				deleted = append(deleted, old)
			}
		}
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
			if old, ok := wm.delMemLocked(evict.Key); ok {
				deleted = append(deleted, old)
			}
		}
	}
	if len(deleted) > 0 {
		wm.dbUpsertPOIsLocked(nil, deleted, false)
	}
}

// RecordChestContents updates the remembered contents of a chest/barrel/shulker in SQLite poi_items inverted index.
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
	updated := POI{
		Key:         k,
		Dim:         d,
		Kind:        "chest",
		Block:       block,
		Pos:         pos,
		Inspected:   true,
		Items:       copied,
		UpdatedAt:   now,
		LastUsedAt:  now,
		AccessCount: prev.AccessCount + 1,
	}
	wm.putMemLocked(updated)
	wm.dbUpsertPOIsLocked([]POI{updated}, nil, true)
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
	for k := range wm.byDim[dim] {
		p := wm.pois[k]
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
		if p.Kind == "farm" {
			// A farm patch centroid may sit on its central irrigation water block; only prune when
			// no farmland remains anywhere within ±5 XZ / ±1 Y of the patch anchor.
			hasAnyFarmland := false
			for dy := -1; dy <= 1 && !hasAnyFarmland; dy++ {
				for dz := -5; dz <= 5 && !hasAnyFarmland; dz++ {
					for dx := -5; dx <= 5; dx++ {
						if w.GetBlockNameLocked(p.Pos[0]+dx, p.Pos[1]+dy, p.Pos[2]+dz) == "farmland" {
							hasAnyFarmland = true
							break
						}
					}
				}
			}
			if !hasAnyFarmland {
				staleKeys = append(staleKeys, k)
			}
			continue
		}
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
	var deletedPOIs []POI
	var upsertedPOIs []POI
	var upsertedFacts []WorldFact
	wm.mu.Lock()
	for _, sk := range staleKeys {
		if old, ok := wm.delMemLocked(sk); ok {
			deletedPOIs = append(deletedPOIs, old)
		}
	}
	for _, d := range discovered {
		// Automatically record high-signal world milestones on the persistent blackboard.
		switch d.block {
		case "dragon_egg":
			_, seenBefore := wm.facts["ender_dragon_slain"]
			f1 := WorldFact{
				Key: "dragon_egg_seen", Value: "true",
				Detail:    fmt.Sprintf("%s@[%d,%d,%d]", dim, d.pos[0], d.pos[1], d.pos[2]),
				UpdatedAt: now,
			}
			f2 := WorldFact{
				Key: "ender_dragon_slain", Value: "true",
				Detail:    fmt.Sprintf("已见龙蛋于%s@[%d,%d,%d]，无需再刷珍珠/找要塞打龙", dim, d.pos[0], d.pos[1], d.pos[2]),
				UpdatedAt: now,
			}
			wm.facts["dragon_egg_seen"] = f1
			wm.facts["ender_dragon_slain"] = f2
			upsertedFacts = append(upsertedFacts, f1, f2)
			if !seenBefore {
				newMilestones = append(newMilestones, "ender_dragon_slain")
			}
		case "end_portal":
			_, seenBefore := wm.facts["end_portal_active"]
			f := WorldFact{
				Key: "end_portal_active", Value: "true",
				Detail:    fmt.Sprintf("%s@[%d,%d,%d]", dim, d.pos[0], d.pos[1], d.pos[2]),
				UpdatedAt: now,
			}
			wm.facts["end_portal_active"] = f
			upsertedFacts = append(upsertedFacts, f)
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
				wm.putMemLocked(existing)
				upsertedPOIs = append(upsertedPOIs, existing)
			}
			continue
		}
		// Spatial clustering: merge identical non-chest blocks within 6 blocks (e.g. a 12-block nether portal -> 1 POI),
		// and merge contiguous farmland blocks within 24 blocks into a single farm patch room.
		clusterRadiusSq := 36
		if d.kind == "chest" {
			clusterRadiusSq = 2 // collapse double chest (1 block apart) into 1 entry unless distinct contents
		} else if d.kind == "farm" {
			clusterRadiusSq = 24 * 24
		}
		clustered := false
		for ek := range wm.byDim[dim] {
			existing := wm.pois[ek]
			if existing.Kind != d.kind || existing.Block != d.block {
				continue
			}
			if d.perChunk && d.kind != "farm" && int32(existing.Pos[0]>>4) == d.chunkKey[0] && int32(existing.Pos[2]>>4) == d.chunkKey[1] {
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
		np := POI{
			Key:       k,
			Dim:       dim,
			Kind:      d.kind,
			Block:     d.block,
			Pos:       d.pos,
			UpdatedAt: now,
		}
		wm.putMemLocked(np)
		upsertedPOIs = append(upsertedPOIs, np)
		added++
	}
	if dim == "the_nether" {
		if _, exists := wm.facts["entered_nether"]; !exists {
			f := WorldFact{Key: "entered_nether", Value: "true", UpdatedAt: now}
			wm.facts["entered_nether"] = f
			upsertedFacts = append(upsertedFacts, f)
		}
	} else if dim == "the_end" {
		if _, exists := wm.facts["entered_end"]; !exists {
			f := WorldFact{Key: "entered_end", Value: "true", UpdatedAt: now}
			wm.facts["entered_end"] = f
			upsertedFacts = append(upsertedFacts, f)
		}
	}
	wm.dbUpsertPOIsLocked(upsertedPOIs, deletedPOIs, false)
	for _, f := range upsertedFacts {
		wm.dbUpsertFactLocked(f)
	}
	wm.pruneLocked()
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
	for k := range wm.byDim[d] {
		p := wm.pois[k]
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

// FindChestWithItem returns the nearest remembered chest that contains an item matching kw,
// consulting the inverted itemIndex instead of scanning all POIs.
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
	candidateCounts := make(map[string]int)
	for itemName, byChest := range wm.itemIndex {
		if matchesItemKeyword(itemName, kw) {
			for pk, n := range byChest {
				if n > 0 {
					candidateCounts[pk] += n
				}
			}
		}
	}
	for pk, cnt := range candidateCounts {
		p, ok := wm.pois[pk]
		if !ok || p.Dim != d || p.Kind != "chest" || cnt <= 0 {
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
		"箱":      {"chest", "barrel"},
		"箱子":     {"chest", "barrel"},
		"存":      {"chest", "barrel"},
		"炉":      {"furnace", "blast_furnace", "smoker"},
		"熔炉":     {"furnace", "blast_furnace", "smoker"},
		"烧":      {"furnace", "blast_furnace", "smoker"},
		"工作台":    {"crafting_table"},
		"合成":     {"crafting_table"},
		"床":      {"bed"},
		"睡":      {"bed"},
		"传送门":    {"portal", "nether_portal", "end_portal"},
		"地狱门":    {"nether_portal", "portal"},
		"下界":     {"nether_portal", "portal"},
		"农田":     {"farmland", "farm"},
		"种田":     {"farmland", "farm"},
		"麦":      {"farmland", "wheat"},
		"铁":      {"iron"},
		"钻":      {"diamond"},
		"钻石":     {"diamond"},
		"金":      {"gold"},
		"煤":      {"coal"},
		"木":      {"log", "planks"},
		"肉":      {"beef", "porkchop", "mutton", "chicken", "cooked"},
		"食":      {"cooked", "bread", "beef", "porkchop", "apple", "wheat"},
		"村":      {"bell", "village"},
		"附魔":     {"enchanting_table"},
		"铁砧":     {"anvil"},
		"矿":      {"ore", "ancient_debris"},
		"鞘翅":     {"brewing_stand", "chest", "ender_chest", "shulker_box"},
		"elytra": {"brewing_stand", "chest", "ender_chest", "shulker_box"},
		"末地船":    {"brewing_stand", "chest", "ender_chest"},
		"ship":   {"brewing_stand", "chest", "ender_chest"},
		"末地城":    {"brewing_stand", "chest", "ender_chest", "shulker_box"},
		"宝库":     {"brewing_stand", "chest", "ender_chest"},
		"药":      {"brewing_stand", "blaze_powder", "nether_wart", "glass_bottle"},
		"酿造":     {"brewing_stand", "blaze_powder", "nether_wart"},
		"镐":      {"pickaxe"},
		"剑":      {"sword"},
		"斧":      {"axe"},
		"锹":      {"shovel"},
		"铲":      {"shovel"},
		"护甲":     {"helmet", "chestplate", "leggings", "boots", "armor"},
		"甲":      {"helmet", "chestplate", "leggings", "boots"},
		"头盔":     {"helmet"},
		"胸甲":     {"chestplate"},
		"护腿":     {"leggings"},
		"靴":      {"boots"},
		"靴子":     {"boots"},
		"盾":      {"shield"},
		"盾牌":     {"shield"},
		"弓":      {"bow"},
		"箭":      {"arrow"},
		"羊毛":     {"wool"},
		"木板":     {"planks", "plank"},
		"原木":     {"log", "logs"},
		"木头":     {"log", "logs", "wood"},
		"门":      {"door"},
		"火把":     {"torch"},
		"种子":     {"seed", "seeds", "wheat_seeds"},
		"小麦":     {"wheat"},
		"面包":     {"bread"},
		"皮革":     {"leather"},
		"线":      {"string"},
		"羽毛":     {"feather"},
		"燧石":     {"flint"},
		"沙":      {"sand"},
		"玻璃":     {"glass"},
		"圆石":     {"cobblestone"},
		"石头":     {"stone", "cobblestone"},
		"泥土":     {"dirt"},
		"树":      {"log", "sapling", "leaves"},
		"羊":      {"sheep", "wool"},
		"牛":      {"cow", "beef"},
		"猪":      {"pig", "porkchop"},
		"鸡":      {"chicken"},
		"鱼":      {"fish", "fishing_rod"},
		"房":      {"house", "bed", "shelter"},
		"房屋":     {"house", "shelter"},
		"家":      {"house", "base", "bed"},
		"夜":      {"night"},
		"睡觉":     {"bed", "sleep"},
		"骷髅":     {"skeleton"},
		"僵尸":     {"zombie"},
		"苦力怕":    {"creeper"},
		"死亡":     {"death", "died"},
		"铁矿":     {"iron", "iron_ore"},
		"铜矿":     {"copper", "copper_ore"},
		"煤矿":     {"coal", "coal_ore"},
		"钻石矿":    {"diamond", "diamond_ore"},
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
	nowUnix := time.Now().Unix()
	var localHits []scored
	var otherHits []scored
	for _, p := range wm.pois {
		if deathPOIStale(p, nowUnix) {
			continue
		}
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
		var touched []POI
		for _, h := range hits {
			if cur, ok := wm.pois[h.poi.Key]; ok {
				cur.AccessCount++
				cur.LastUsedAt = now
				wm.pois[h.poi.Key] = cur
				touched = append(touched, cur)
				out = append(out, cur)
			} else {
				out = append(out, h.poi)
			}
		}
		wm.dbUpsertPOIsLocked(touched, nil, false)
		wm.mu.Unlock()
	}
	return out
}

func itemSalienceScore(name string, cnt int) float64 {
	if cnt <= 0 || name == "" {
		return 0
	}
	ln := strings.ToLower(name)
	switch ln {
	case "dirt", "netherrack", "cobblestone", "cobbled_deepslate", "stone", "deepslate",
		"andesite", "diorite", "granite", "tuff", "gravel", "sand", "end_stone", "basalt",
		"rotten_flesh", "spider_eye", "poisonous_potato", "leaf_litter":
		return 2.0 + math.Min(float64(cnt)*0.01, 2.0)
	}
	if strings.HasSuffix(ln, "_tulip") || strings.HasSuffix(ln, "_petals") || strings.HasSuffix(ln, "_sapling") ||
		strings.HasSuffix(ln, "_leaves") || strings.HasSuffix(ln, "_carpet") ||
		ln == "dandelion" || ln == "poppy" || ln == "cornflower" || ln == "azure_bluet" || ln == "oxeye_daisy" || ln == "sunflower" {
		return 3.0
	}
	score := 25.0 + math.Min(float64(cnt)*0.25, 15.0)
	if isEdibleGoodFoodName(ln) || ln == "wheat" || ln == "hay_block" || proto.CanSmeltIn("smoker", ln) {
		score += 180.0
	}
	if ln == "elytra" || ln == "shulker_shell" || strings.Contains(ln, "shulker_box") ||
		strings.HasPrefix(ln, "netherite_") || strings.HasPrefix(ln, "diamond_") ||
		ln == "blaze_rod" || ln == "ender_pearl" || ln == "ender_eye" || ln == "enchanted_book" ||
		ln == "totem_of_undying" || ln == "golden_apple" || ln == "enchanted_golden_apple" {
		score += 200.0
	} else if strings.HasPrefix(ln, "iron_") || strings.HasPrefix(ln, "copper_") ||
		ln == "fishing_rod" || ln == "water_bucket" || ln == "bucket" || ln == "lava_bucket" ||
		ln == "flint_and_steel" || ln == "shield" || ln == "bow" || ln == "crossbow" ||
		ln == "wheat_seeds" || ln == "bone_meal" || ln == "bone" || ln == "coal" || ln == "charcoal" ||
		strings.HasSuffix(ln, "_hoe") || strings.HasSuffix(ln, "_log") {
		score += 95.0
	}
	if ip, ok := proto.ItemProps(ln); ok {
		if ip.Armor > 0 || ip.AttackDamage >= 4 {
			score += 80.0
		}
		if ip.FuelBurnTicks >= 1600 {
			score += 40.0
		}
	}
	return score
}

func farmStatusFromVec(vec [4]int, updatedAt, nowUnix int64) string {
	farmland, growing, mature := vec[0], vec[1], vec[2]
	if mature > 0 {
		return "ready_harvest"
	}
	if growing > 0 {
		if updatedAt > 0 && nowUnix-updatedAt >= 20*60 {
			return "likely_ready"
		}
		return "growing"
	}
	if farmland > 0 {
		return "empty_farmland"
	}
	return "none"
}

func formatPOILine(p POI, px, py, pz float64) string {
	dist := dist3(px, py, pz, float64(p.Pos[0])+0.5, float64(p.Pos[1])+0.5, float64(p.Pos[2])+0.5)
	line := fmt.Sprintf("- %s@[%d,%d,%d](%.0fm)", p.Block, p.Pos[0], p.Pos[1], p.Pos[2], dist)
	if p.Kind == "death" {
		left := deathDespawnSec - (time.Now().Unix() - p.UpdatedAt)
		line += fmt.Sprintf(" ⚠死亡掉落点(约%ds后消失)", max(left, 0))
	}
	if p.Kind == "farm" && p.Vec[0] > 0 {
		st := farmStatusFromVec(p.Vec, p.UpdatedAt, time.Now().Unix())
		line += fmt.Sprintf(" 状态:%s[耕:%d, 种:%d, 熟:%d]", st, p.Vec[0], p.Vec[1], p.Vec[2])
	}
	if p.Kind == "chest" {
		if !p.Inspected && len(p.Items) == 0 {
			line += " [未开荒]"
			return line
		}
		if p.Inspected && len(p.Items) == 0 {
			line += " [已搜空]"
			return line
		}
	}
	if len(p.Items) > 0 {
		type kv struct {
			k   string
			v   int
			sal float64
		}
		var kvs []kv
		for k, v := range p.Items {
			if v > 0 {
				kvs = append(kvs, kv{k: k, v: v, sal: itemSalienceScore(k, v)})
			}
		}
		sort.Slice(kvs, func(i, j int) bool {
			if kvs[i].sal != kvs[j].sal {
				return kvs[i].sal > kvs[j].sal
			}
			if kvs[i].v != kvs[j].v {
				return kvs[i].v > kvs[j].v
			}
			return kvs[i].k < kvs[j].k
		})
		parts := make([]string, 0, 6)
		for i := 0; i < len(kvs) && i < 6; i++ {
			parts = append(parts, fmt.Sprintf("%s×%d", kvs[i].k, kvs[i].v))
		}
		if len(kvs) > 6 {
			parts = append(parts, fmt.Sprintf("等%d种", len(kvs)))
		}
		line += " 内含: " + strings.Join(parts, ", ")
	}
	return line
}

// RecallContextual surfaces Memory Palace room anchors (Loci), teammate status pegs, and
// working-memory POIs matching the agent's current goal keywords instead of a location-bound voxel dump.
func (wm *WorldMemoryStore) RecallContextual(dim string, px, py, pz float64, contextText string, invUsed int, isNight bool, maxLines int) string {
	if wm == nil {
		return ""
	}
	if maxLines <= 0 {
		maxLines = 8
	}
	var sb strings.Builder
	linesUsed := 0

	// 1. Active teammate pegs (e.g. moo holding bread / ready at portal).
	if peerLine := wm.FormatPeersForPrompt(); peerLine != "" {
		sb.WriteString("- 队友状态: " + peerLine + "\n")
		linesUsed++
	}

	// 2. Top 3D-clustered Palace Rooms (Loci) in current dimension so vertical layers (e.g. Y=135 End Ship vs Y=93 tower) stay distinct.
	loci := wm.SummarizeLoci(dim, px, py, pz, 3)
	for _, loc := range loci {
		if linesUsed >= maxLines-2 {
			break
		}
		sb.WriteString(formatPalaceLocusLine(loc) + "\n")
		linesUsed++
	}

	// 3. Keyword-triggered associative POIs for current task / strategy cues.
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

	cueJoined := strings.Join(cueParts, " ")
	cueLow := strings.ToLower(cueJoined)
	tokens := expandMemoryQuery(cueJoined)
	d := normalizeDimName(dim)
	wantExpeditionLoot := d == "the_end" || d == "the_nether" ||
		strings.Contains(cueLow, "鞘翅") || strings.Contains(cueLow, "elytra") ||
		strings.Contains(cueLow, "末地船") || strings.Contains(cueLow, "宝")

	type scored struct {
		poi   POI
		score float64
	}
	wm.mu.RLock()
	nowUnix := time.Now().Unix()
	var list []scored
	for k := range wm.byDim[d] {
		p := wm.pois[k]
		if deathPOIStale(p, nowUnix) {
			continue
		}
		if p.Kind == "chest" && p.Inspected && len(p.Items) == 0 {
			continue // skip already-emptied chests
		}
		dist := dist3(px, py, pz, float64(p.Pos[0])+0.5, float64(p.Pos[1])+0.5, float64(p.Pos[2])+0.5)
		sc := poiMatchScore(p, tokens, dist)
		if wantExpeditionLoot {
			if p.Kind == "chest" && !p.Inspected {
				sc += 52.0 - dist*0.08
			} else if p.Block == "brewing_stand" {
				sc += 58.0 - dist*0.08
			}
		}
		if dist <= 28 && (p.Kind == "chest" || p.Kind == "workstation" || p.Kind == "portal" || p.Kind == "bed" || p.Kind == "farm") {
			sc += 20 - dist*0.4
		}
		if sc > 0 {
			list = append(list, scored{poi: p, score: sc})
		}
	}
	wm.mu.RUnlock()

	if len(list) == 0 && sb.Len() == 0 {
		return wm.RenderForPrompt(dim, px, py, pz, maxLines)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].score > list[j].score })
	for i := 0; i < len(list) && linesUsed < maxLines; i++ {
		sb.WriteString(formatPOILine(list[i].poi, px, py, pz))
		sb.WriteByte('\n')
		linesUsed++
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
	nowUnix := time.Now().Unix()
	var list []scored
	for k := range wm.byDim[d] {
		p := wm.pois[k]
		if deathPOIStale(p, nowUnix) || (p.Kind == "chest" && p.Inspected && len(p.Items) == 0) {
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
		si := float64(list[i].prio) + math.Log1p(float64(list[i].poi.AccessCount))*8.0 - list[i].dist*0.25
		sj := float64(list[j].prio) + math.Log1p(float64(list[j].poi.AccessCount))*8.0 - list[j].dist*0.25
		if len(list[i].poi.Items) > 0 {
			si += 18
		} else if list[i].poi.Kind == "chest" && !list[i].poi.Inspected {
			si += 26
		}
		if len(list[j].poi.Items) > 0 {
			sj += 18
		} else if list[j].poi.Kind == "chest" && !list[j].poi.Inspected {
			sj += 26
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

func (wm *WorldMemoryStore) coalesceFarmPatchesLocked() {
	var farms []POI
	for _, p := range wm.pois {
		if p.Kind == "farm" {
			farms = append(farms, p)
		}
	}
	if len(farms) <= 1 {
		return
	}
	sort.Slice(farms, func(i, j int) bool {
		if farms[i].Vec[0] != farms[j].Vec[0] {
			return farms[i].Vec[0] > farms[j].Vec[0]
		}
		return farms[i].UpdatedAt > farms[j].UpdatedAt
	})
	var kept []POI
	var updated []POI
	var deleted []POI
	for _, f := range farms {
		merged := false
		for i := range kept {
			if kept[i].Dim != f.Dim {
				continue
			}
			dx := kept[i].Pos[0] - f.Pos[0]
			dz := kept[i].Pos[2] - f.Pos[2]
			if dx*dx+dz*dz <= 28*28 {
				if f.Vec[0] > kept[i].Vec[0] {
					kept[i].Vec = f.Vec
				}
				if f.UpdatedAt > kept[i].UpdatedAt {
					kept[i].UpdatedAt = f.UpdatedAt
				}
				wm.putMemLocked(kept[i])
				updated = append(updated, kept[i])
				if old, ok := wm.delMemLocked(f.Key); ok {
					deleted = append(deleted, old)
				}
				merged = true
				break
			}
		}
		if !merged {
			kept = append(kept, f)
		}
	}
	if len(updated) > 0 || len(deleted) > 0 {
		wm.dbUpsertPOIsLocked(updated, deleted, false)
	}
}

// UpdateLocalFarmVector updates the Memory Palace's farm patch vector on arrival.
// Walking away from a farm never erases its remembered vector; a farm is only cleared when
// standing directly within <=10 blocks of its anchor and observing zero farmland.
func (wm *WorldMemoryStore) UpdateLocalFarmVector(dim string, cx, cy, cz, farmland, growing, mature, hydrated int) {
	if wm == nil {
		return
	}
	d := normalizeDimName(dim)
	now := time.Now().Unix()

	wm.mu.Lock()
	defer wm.mu.Unlock()

	if farmland <= 0 {
		for k := range wm.byDim[d] {
			p := wm.pois[k]
			if p.Kind != "farm" {
				continue
			}
			dx, dy, dz := p.Pos[0]-cx, p.Pos[1]-cy, p.Pos[2]-cz
			if dx >= -10 && dx <= 10 && dz >= -10 && dz <= 10 && dy >= -4 && dy <= 4 {
				if old, ok := wm.delMemLocked(k); ok {
					wm.dbUpsertPOIsLocked(nil, []POI{old}, false)
				}
				return
			}
		}
		return
	}

	newVec := [4]int{farmland, growing, mature, hydrated}
	bestKey := ""
	bestDistSq := 28*28 + 1
	for k := range wm.byDim[d] {
		p := wm.pois[k]
		if p.Kind != "farm" {
			continue
		}
		dx, dz := p.Pos[0]-cx, p.Pos[2]-cz
		d2 := dx*dx + dz*dz
		if d2 <= 28*28 && d2 < bestDistSq {
			bestDistSq = d2
			bestKey = k
		}
	}
	if bestKey != "" {
		cur := wm.pois[bestKey]
		dx, dz := cur.Pos[0]-cx, cur.Pos[2]-cz
		if dx < 0 {
			dx = -dx
		}
		if dz < 0 {
			dz = -dz
		}
		// Avoid overwriting a full farm vector with a partial edge clip when standing >11m away.
		if (dx > 11 || dz > 11) && farmland < cur.Vec[0] {
			return
		}
		vecChanged := cur.Vec != newVec
		cur.Vec = newVec
		cur.UpdatedAt = now
		wm.putMemLocked(cur)
		if vecChanged || now-cur.LastUsedAt >= 60 {
			cur.LastUsedAt = now
			wm.putMemLocked(cur)
			wm.dbUpsertPOIsLocked([]POI{cur}, nil, false)
		}
		return
	}

	pos := [3]int{cx, cy, cz}
	k := poiKey(d, pos)
	np := POI{
		Key:        k,
		Dim:        d,
		Kind:       "farm",
		Block:      "farmland",
		Pos:        pos,
		Vec:        newVec,
		UpdatedAt:  now,
		LastUsedAt: now,
	}
	wm.putMemLocked(np)
	wm.dbUpsertPOIsLocked([]POI{np}, nil, false)
}

// BestFarmPatch returns the highest-salience remembered farm patch vector in dim,
// together with its time-evolved crop maturity state ("growing" -> "likely_ready" after 20m).
func (wm *WorldMemoryStore) BestFarmPatch(dim string, px, py, pz float64) (pos [3]int, vec [4]int, status string, ageSec int64, ok bool) {
	if wm == nil {
		return [3]int{}, [4]int{}, "none", 0, false
	}
	d := normalizeDimName(dim)
	now := time.Now().Unix()
	bestScore := -1e9
	var best POI

	wm.mu.RLock()
	for _, p := range wm.pois {
		if p.Dim != d || p.Kind != "farm" {
			continue
		}
		dist := dist3(px, py, pz, float64(p.Pos[0])+0.5, float64(p.Pos[1])+0.5, float64(p.Pos[2])+0.5)
		v := p.Vec
		if v[0] == 0 {
			v[0] = 1
		}
		sc := float64(v[0])*1.5 + float64(v[1])*2.5 + float64(v[2])*4.0 - dist*0.25
		if sc > bestScore {
			bestScore = sc
			best = p
			best.Vec = v
			ok = true
		}
	}
	wm.mu.RUnlock()
	if !ok {
		return [3]int{}, [4]int{}, "none", 0, false
	}
	if best.UpdatedAt > 0 && now >= best.UpdatedAt {
		ageSec = now - best.UpdatedAt
	}
	return best.Pos, best.Vec, farmStatusFromVec(best.Vec, best.UpdatedAt, now), ageSec, true
}

// NearbyBeds returns remembered bed POIs sorted by distance, collapsing the two halves of one bed
// into a single logical bed (halves sit within one block of each other).
func (wm *WorldMemoryStore) NearbyBeds(dim string, px, py, pz, maxDist float64, limit int) []POI {
	if wm == nil {
		return nil
	}
	d := normalizeDimName(dim)
	type cand struct {
		p POI
		d float64
	}
	var list []cand
	wm.mu.RLock()
	for k := range wm.byDim[d] {
		p := wm.pois[k]
		if p.Kind != "bed" {
			continue
		}
		dist := dist3(px, py, pz, float64(p.Pos[0])+0.5, float64(p.Pos[1])+0.5, float64(p.Pos[2])+0.5)
		if maxDist > 0 && dist > maxDist {
			continue
		}
		list = append(list, cand{p: p, d: dist})
	}
	wm.mu.RUnlock()
	sort.Slice(list, func(i, j int) bool { return list[i].d < list[j].d })
	out := make([]POI, 0, limit)
	for _, c := range list {
		dup := false
		for _, b := range out {
			dx := c.p.Pos[0] - b.Pos[0]
			dy := c.p.Pos[1] - b.Pos[1]
			dz := c.p.Pos[2] - b.Pos[2]
			if dx*dx+dy*dy+dz*dz <= 2 {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		out = append(out, c.p)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// DimensionFacilityOverview aggregates remembered base facilities within maxDist (or across the dimension
// when maxDist <= 0) so moving between base rooms never causes false "0 chests / no workstation" amnesia.
func (wm *WorldMemoryStore) DimensionFacilityOverview(dim string, px, py, pz, maxDist float64) (workstations []string, chests, beds int) {
	if wm == nil {
		return nil, 0, 0
	}
	d := normalizeDimName(dim)
	wsSet := make(map[string]bool)
	wm.mu.RLock()
	for _, p := range wm.pois {
		if p.Dim != d {
			continue
		}
		if maxDist > 0 {
			dist := dist3(px, py, pz, float64(p.Pos[0])+0.5, float64(p.Pos[1])+0.5, float64(p.Pos[2])+0.5)
			if dist > maxDist {
				continue
			}
		}
		switch p.Kind {
		case "workstation":
			wsSet[p.Block] = true
		case "chest":
			chests++
		case "bed":
			beds++
		}
	}
	wm.mu.RUnlock()
	for ws := range wsSet {
		workstations = append(workstations, ws)
	}
	sort.Strings(workstations)
	return workstations, chests, beds
}

// ObserveVisiblePeers updates teammate pegs from visible player entities without holding w.Mu across store locks.
func (wm *WorldMemoryStore) ObserveVisiblePeers(w *world.World, selfName string) {
	if wm == nil || w == nil {
		return
	}
	type obsPeer struct {
		name string
		pos  [3]int
		item string
	}
	var seen []obsPeer
	selfTrim := strings.TrimSpace(selfName)
	w.Mu.RLock()
	dim := normalizeDimName(w.Dimension)
	selfID := w.EntityID
	for _, e := range w.Entities {
		if e == nil || e.ID == selfID || strings.TrimSpace(e.PlayerName) == "" {
			continue
		}
		if selfTrim != "" && strings.EqualFold(strings.TrimSpace(e.PlayerName), selfTrim) {
			continue
		}
		seen = append(seen, obsPeer{
			name: strings.TrimSpace(e.PlayerName),
			pos:  [3]int{int(math.Floor(e.X)), int(math.Floor(e.Y)), int(math.Floor(e.Z))},
			item: strings.TrimSpace(e.ItemName),
		})
	}
	w.Mu.RUnlock()
	if len(seen) == 0 {
		return
	}

	now := time.Now().Unix()
	wm.mu.Lock()
	needPersist := false
	for _, sp := range seen {
		nk := strings.ToLower(sp.name)
		cur := wm.peers[nk]
		prevPos := cur.Pos
		prevDim := cur.Dim
		prevItem := cur.HeldItem
		prevUpd := cur.UpdatedAt
		cur.Name = sp.name
		cur.Dim = dim
		cur.Pos = sp.pos
		cur.HasPos = true
		if sp.item != "" {
			cur.HeldItem = sp.item
			if isEdibleGoodFoodName(sp.item) {
				if cur.Tags == nil {
					cur.Tags = make(map[string]string)
				}
				cur.Tags["food"] = "ready"
			}
		}
		cur.UpdatedAt = now
		wm.peers[nk] = cur
		dx, dz := prevPos[0]-sp.pos[0], prevPos[2]-sp.pos[2]
		if prevDim != dim || prevItem != cur.HeldItem || dx*dx+dz*dz >= 64 || now-prevUpd >= 60 {
			wm.dbUpsertPeerLocked(nk, cur)
		}
	}
	_ = needPersist
	wm.mu.Unlock()
}

// ObservePeerChat extracts lightweight status tags (food readiness, dimension, expedition intent)
// from a teammate's chat message and updates their Memory Palace peg.
func (wm *WorldMemoryStore) ObservePeerChat(sender, fallbackDim, text string) {
	if wm == nil {
		return
	}
	name := strings.TrimSpace(sender)
	msg := strings.TrimSpace(text)
	if name == "" || msg == "" {
		return
	}
	nk := strings.ToLower(name)
	low := strings.ToLower(msg)
	now := time.Now().Unix()

	wm.mu.Lock()
	cur := wm.peers[nk]
	cur.Name = name
	if cur.Dim == "" && fallbackDim != "" {
		cur.Dim = normalizeDimName(fallbackDim)
	}
	if cur.Tags == nil {
		cur.Tags = make(map[string]string)
	}
	// Dimension & location cues
	switch {
	case strings.Contains(low, "在末地") || strings.Contains(low, "末地出生点"):
		cur.Dim = "the_end"
	case strings.Contains(low, "在下界"):
		cur.Dim = "the_nether"
	case strings.Contains(low, "回主基") || strings.Contains(low, "回基地"):
		cur.Dim = "overworld"
	}
	// Food readiness tag
	hasFoodNeg := strings.Contains(low, "缺粮") || strings.Contains(low, "没粮") || strings.Contains(low, "没吃") || strings.Contains(low, "快饿")
	hasFoodPos := strings.Contains(low, "补粮好了") || strings.Contains(low, "满食") || strings.Contains(low, "满饱食") ||
		strings.Contains(low, "拿了2面包") || strings.Contains(low, "拿了面包") || strings.Contains(low, "面包我留着") ||
		strings.Contains(low, "熟鸡肉") || strings.Contains(low, "熟牛肉") || strings.Contains(low, "口粮备好")
	if hasFoodPos {
		cur.Tags["food"] = "ready"
	} else if hasFoodNeg {
		cur.Tags["food"] = "low"
	}
	// Departure & intent readiness
	if strings.Contains(low, "随时能走") || strings.Contains(low, "随时能出发") || strings.Contains(low, "随时跟你") ||
		strings.Contains(low, "随时可以一起走") || strings.Contains(low, "一起出发") || strings.Contains(low, "一起进") ||
		strings.Contains(low, "等你") {
		cur.Ready = true
	}
	switch {
	case strings.Contains(low, "末地城") || strings.Contains(low, "鞘翅") || strings.Contains(low, "elytra"):
		cur.Intent = "去末地城找鞘翅"
	case strings.Contains(low, "打龙") || strings.Contains(low, "末影龙"):
		cur.Intent = "挑战末影龙"
	case strings.Contains(low, "下界要塞") || strings.Contains(low, "远古残骸"):
		cur.Intent = "探索下界"
	}
	r := []rune(msg)
	if len(r) > 72 {
		r = r[:72]
	}
	cur.LastChat = string(r)
	cur.UpdatedAt = now
	wm.peers[nk] = cur
	wm.dbUpsertPeerLocked(nk, cur)
	wm.mu.Unlock()
}

// PeersSnapshot returns active teammates seen or heard within the last 30 minutes.
func (wm *WorldMemoryStore) PeersSnapshot() []PeerStatus {
	if wm == nil {
		return nil
	}
	cutoff := time.Now().Unix() - 30*60
	wm.mu.RLock()
	out := make([]PeerStatus, 0, len(wm.peers))
	for _, p := range wm.peers {
		if p.UpdatedAt >= cutoff {
			cp := p
			if len(p.Tags) > 0 {
				cp.Tags = make(map[string]string, len(p.Tags))
				for k, v := range p.Tags {
					cp.Tags[k] = v
				}
			}
			out = append(out, cp)
		}
	}
	wm.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out
}

// HasPeerFoodReady reports whether an active teammate recently confirmed food readiness.
func (wm *WorldMemoryStore) HasPeerFoodReady() (bool, string) {
	for _, p := range wm.PeersSnapshot() {
		if p.Tags["food"] == "ready" {
			return true, p.Name
		}
	}
	return false, ""
}

// FormatPeersForPrompt renders compact teammate status pegs for Slow/Fast Brain context.
func (wm *WorldMemoryStore) FormatPeersForPrompt() string {
	peers := wm.PeersSnapshot()
	if len(peers) == 0 {
		return ""
	}
	parts := make([]string, 0, len(peers))
	for _, p := range peers {
		var attrs []string
		if p.Dim != "" {
			if p.HasPos {
				attrs = append(attrs, fmt.Sprintf("%s@[%d,%d,%d]", p.Dim, p.Pos[0], p.Pos[1], p.Pos[2]))
			} else {
				attrs = append(attrs, p.Dim)
			}
		}
		if f := p.Tags["food"]; f != "" {
			attrs = append(attrs, "粮:"+f)
		}
		if p.Ready {
			attrs = append(attrs, "已就绪")
		}
		if p.Intent != "" {
			attrs = append(attrs, "意图:"+p.Intent)
		}
		parts = append(parts, fmt.Sprintf("%s(%s)", p.Name, strings.Join(attrs, ",")))
	}
	return strings.Join(parts, "; ")
}

// SummarizeLoci folds nearby facilities within ~36m XZ AND <=16m vertical Y into unified 3D Memory Palace rooms (Loci),
// keeping high-altitude End Ships (Y=135) separate from ground towers (Y=93) and surfacing uninspected treasure chests.
func (wm *WorldMemoryStore) SummarizeLoci(dim string, px, py, pz float64, maxRooms int) []PalaceLocus {
	if wm == nil {
		return nil
	}
	if maxRooms <= 0 {
		maxRooms = 3
	}
	d := normalizeDimName(dim)
	now := time.Now().Unix()

	wm.mu.RLock()
	keys := wm.byDim[d]
	pois := make([]POI, 0, len(keys))
	for k := range keys {
		p := wm.pois[k]
		if p.Kind != "ore" {
			pois = append(pois, p)
		}
	}
	wm.mu.RUnlock()
	if len(pois) == 0 {
		return nil
	}
	sort.Slice(pois, func(i, j int) bool {
		pi, pj := poiPriority(pois[i].Kind), poiPriority(pois[j].Kind)
		if pi != pj {
			return pi > pj
		}
		return pois[i].Key < pois[j].Key
	})

	type roomAcc struct {
		sumX, sumY, sumZ, cnt int
		chests                int
		chestPos              [3]int
		uninspected           int
		uninspectedPos        [3]int
		wsSet                 map[string]bool
		portalSet             map[string]bool
		beds                  int
		farmPos               *[3]int
		farmVec               [4]int
		farmUpdatedAt         int64
		stock                 map[string]int
	}
	var rooms []*roomAcc
	for _, p := range pois {
		var target *roomAcc
		bestD2 := 36*36 + 1
		for _, rm := range rooms {
			cx, cy, cz := rm.sumX/rm.cnt, rm.sumY/rm.cnt, rm.sumZ/rm.cnt
			dy := p.Pos[1] - cy
			if dy < -16 || dy > 16 {
				continue
			}
			dx, dz := p.Pos[0]-cx, p.Pos[2]-cz
			d2 := dx*dx + dz*dz
			if d2 <= 36*36 && d2 < bestD2 {
				bestD2 = d2
				target = rm
			}
		}
		if target == nil {
			target = &roomAcc{
				wsSet:     make(map[string]bool),
				portalSet: make(map[string]bool),
				stock:     make(map[string]int),
			}
			rooms = append(rooms, target)
		}
		target.sumX += p.Pos[0]
		target.sumY += p.Pos[1]
		target.sumZ += p.Pos[2]
		target.cnt++
		switch p.Kind {
		case "chest":
			if !p.Inspected && len(p.Items) == 0 {
				if target.uninspected == 0 {
					target.uninspectedPos = p.Pos
				}
				target.uninspected++
			}
			if target.chests == 0 || (len(p.Items) > 0 && len(target.stock) == 0) {
				target.chestPos = p.Pos
			}
			target.chests++
			for item, qty := range p.Items {
				if qty > 0 {
					target.stock[item] += qty
				}
			}
		case "workstation":
			target.wsSet[p.Block] = true
		case "bed":
			target.beds++
		case "portal":
			target.portalSet[p.Block] = true
		case "farm":
			if target.farmPos == nil || p.Vec[0] >= target.farmVec[0] {
				fp := p.Pos
				target.farmPos = &fp
				target.farmVec = p.Vec
				if target.farmVec[0] == 0 {
					target.farmVec[0] = 1
				}
				target.farmUpdatedAt = p.UpdatedAt
			}
		}
	}

	type scoredLocus struct {
		loc   PalaceLocus
		score float64
	}
	var out []scoredLocus
	for _, rm := range rooms {
		center := [3]int{rm.sumX / rm.cnt, rm.sumY / rm.cnt, rm.sumZ / rm.cnt}
		dist := dist3(px, py, pz, float64(center[0])+0.5, float64(center[1])+0.5, float64(center[2])+0.5)
		var wsList, portalList []string
		hasRareWS := false
		for k := range rm.wsSet {
			wsList = append(wsList, k)
			if k == "brewing_stand" || k == "enchanting_table" || k == "smithing_table" || k == "anvil" {
				hasRareWS = true
			}
		}
		sort.Strings(wsList)
		for k := range rm.portalSet {
			portalList = append(portalList, k)
		}
		sort.Strings(portalList)

		type kv struct {
			k   string
			v   int
			sal float64
		}
		var kvs []kv
		for k, v := range rm.stock {
			kvs = append(kvs, kv{k: k, v: v, sal: itemSalienceScore(k, v)})
		}
		sort.Slice(kvs, func(i, j int) bool {
			if kvs[i].sal != kvs[j].sal {
				return kvs[i].sal > kvs[j].sal
			}
			return kvs[i].k < kvs[j].k
		})
		var topStock []string
		for i := 0; i < len(kvs) && i < 6; i++ {
			topStock = append(topStock, fmt.Sprintf("%s×%d", kvs[i].k, kvs[i].v))
		}

		loc := PalaceLocus{
			Dim:               d,
			Center:            center,
			DistM:             int(math.Round(dist)),
			Chests:            rm.chests,
			ChestPos:          rm.chestPos,
			UninspectedChests: rm.uninspected,
			UninspectedPos:    rm.uninspectedPos,
			Workstations:      wsList,
			Beds:              rm.beds,
			Portals:           portalList,
			TopStock:          topStock,
		}
		if rm.farmPos != nil {
			loc.FarmPos = rm.farmPos
			loc.FarmVec = rm.farmVec
			loc.FarmUpdatedAt = rm.farmUpdatedAt
			loc.FarmStatus = farmStatusFromVec(rm.farmVec, rm.farmUpdatedAt, now)
		}
		inspectedChests := rm.chests - rm.uninspected
		richness := float64(inspectedChests*12 + rm.uninspected*30 + len(wsList)*14 + rm.beds*15 + len(portalList)*20)
		if hasRareWS {
			richness += 26
		}
		if rm.farmPos != nil {
			richness += 20 + float64(rm.farmVec[0])
		}
		out = append(out, scoredLocus{loc: loc, score: richness - dist*0.12})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].score > out[j].score })
	if len(out) > maxRooms {
		out = out[:maxRooms]
	}
	res := make([]PalaceLocus, 0, len(out))
	for _, s := range out {
		res = append(res, s.loc)
	}
	return res
}

func formatPalaceLocusLine(loc PalaceLocus) string {
	var segs []string
	if loc.UninspectedChests > 0 {
		segs = append(segs, fmt.Sprintf("未开箱×%d@[%d,%d,%d]",
			loc.UninspectedChests, loc.UninspectedPos[0], loc.UninspectedPos[1], loc.UninspectedPos[2]))
	}
	inspected := loc.Chests - loc.UninspectedChests
	if inspected > 0 {
		s := fmt.Sprintf("箱×%d@[%d,%d,%d]", inspected, loc.ChestPos[0], loc.ChestPos[1], loc.ChestPos[2])
		if len(loc.TopStock) > 0 {
			s += "(" + strings.Join(loc.TopStock, ",") + ")"
		}
		segs = append(segs, s)
	}
	if len(loc.Workstations) > 0 {
		segs = append(segs, "工位:"+strings.Join(loc.Workstations, ","))
	}
	if loc.Beds > 0 {
		segs = append(segs, fmt.Sprintf("床×%d", loc.Beds))
	}
	if len(loc.Portals) > 0 {
		segs = append(segs, "门:"+strings.Join(loc.Portals, ","))
	}
	if loc.FarmPos != nil {
		segs = append(segs, fmt.Sprintf("田@[%d,%d,%d]:%s[耕:%d,种:%d,熟:%d]",
			loc.FarmPos[0], loc.FarmPos[1], loc.FarmPos[2], loc.FarmStatus, loc.FarmVec[0], loc.FarmVec[1], loc.FarmVec[2]))
	}
	return fmt.Sprintf("- 据点门牌@[%d,%d,%d](%dm): %s", loc.Center[0], loc.Center[1], loc.Center[2], loc.DistM, strings.Join(segs, " | "))
}

func itemMatchesQuerySemantic(itemName string, qLower string, tokens []string) bool {
	li := strings.ToLower(itemName)
	wantFood := strings.Contains(qLower, "food") || strings.Contains(qLower, "食") || strings.Contains(qLower, "粮") || strings.Contains(qLower, "吃") || strings.Contains(qLower, "面包")
	if wantFood && (isEdibleGoodFoodName(li) || li == "wheat" || li == "hay_block" || proto.CanSmeltIn("smoker", li)) {
		return true
	}
	wantFuel := strings.Contains(qLower, "fuel") || strings.Contains(qLower, "燃料") || strings.Contains(qLower, "烧")
	if wantFuel {
		if ip, ok := proto.ItemProps(li); ok && ip.FuelBurnTicks > 0 {
			return true
		}
	}
	wantHoe := strings.Contains(qLower, "hoe") || strings.Contains(qLower, "锄")
	if wantHoe && strings.HasSuffix(li, "_hoe") {
		return true
	}
	wantArmor := strings.Contains(qLower, "armor") || strings.Contains(qLower, "护甲") || strings.Contains(qLower, "装备")
	if wantArmor {
		if ip, ok := proto.ItemProps(li); ok && (ip.Armor > 0 || li == "shield" || li == "elytra") {
			return true
		}
	}
	for _, tok := range tokens {
		if li == tok || strings.Contains(li, tok) {
			return true
		}
	}
	return false
}

// RecallFourTuple performs universal keyword retrieval across the 4 Memory Palace slots:
// Self (inventory) + Peers (teammate pegs) + Chests (inverted item->coordinate index) + Patches (farm/workstation/ore vectors).
func (wm *WorldMemoryStore) RecallFourTuple(dim string, px, py, pz float64, inv map[string]int, query string, limit int) ResourceFourTuple {
	qTrim := strings.TrimSpace(query)
	qLower := strings.ToLower(qTrim)
	tokens := expandMemoryQuery(qTrim)
	if limit <= 0 {
		limit = 8
	}
	res := ResourceFourTuple{Query: qTrim}
	if qLower == "" {
		return res
	}

	// 1. Self inventory match
	for name, cnt := range inv {
		if cnt > 0 && itemMatchesQuerySemantic(name, qLower, tokens) {
			if res.Self == nil {
				res.Self = make(map[string]int)
			}
			res.Self[name] = cnt
		}
	}

	// 2. Peer status match
	wantAllPeers := strings.Contains(qLower, "peer") || strings.Contains(qLower, "队友") || strings.Contains(qLower, "同伴") ||
		strings.Contains(qLower, "出发") || strings.Contains(qLower, "food") || strings.Contains(qLower, "食") || strings.Contains(qLower, "粮")
	for _, peer := range wm.PeersSnapshot() {
		matchedPeer := wantAllPeers || strings.Contains(strings.ToLower(peer.Name), qLower) ||
			strings.Contains(strings.ToLower(peer.Intent), qLower) || strings.Contains(strings.ToLower(peer.LastChat), qLower)
		if !matchedPeer && peer.HeldItem != "" && itemMatchesQuerySemantic(peer.HeldItem, qLower, tokens) {
			matchedPeer = true
		}
		if matchedPeer {
			res.Peers = append(res.Peers, peer)
		}
	}

	if wm == nil {
		return res
	}
	d := normalizeDimName(dim)
	now := time.Now().Unix()
	wantFarm := strings.Contains(qLower, "farm") || strings.Contains(qLower, "农田") || strings.Contains(qLower, "田") ||
		strings.Contains(qLower, "food") || strings.Contains(qLower, "食") || strings.Contains(qLower, "粮") || strings.Contains(qLower, "麦")
	wantUninspectedLoot := strings.Contains(qLower, "鞘翅") || strings.Contains(qLower, "elytra") ||
		strings.Contains(qLower, "末地船") || strings.Contains(qLower, "ship") ||
		strings.Contains(qLower, "宝") || strings.Contains(qLower, "箱") || strings.Contains(qLower, "chest")

	type cHit struct {
		hit   ChestStockHit
		score float64
	}
	type pHit struct {
		hit   PatchHit
		score float64
	}
	var chestHits []cHit
	var patchHits []pHit

	wm.mu.RLock()
	// 3. Inverted item -> chest lookup via wm.itemIndex (O(matching_items) instead of O(all_pois * items)).
	matchedByChest := make(map[string]map[string]int)
	qtyByChest := make(map[string]int)
	for itemName, byChest := range wm.itemIndex {
		if !itemMatchesQuerySemantic(itemName, qLower, tokens) {
			continue
		}
		for pk, cnt := range byChest {
			if cnt <= 0 {
				continue
			}
			m := matchedByChest[pk]
			if m == nil {
				m = make(map[string]int)
				matchedByChest[pk] = m
			}
			m[itemName] = cnt
			qtyByChest[pk] += cnt
		}
	}
	for pk, matched := range matchedByChest {
		p, ok := wm.pois[pk]
		if !ok {
			continue
		}
		dist := dist3(px, py, pz, float64(p.Pos[0])+0.5, float64(p.Pos[1])+0.5, float64(p.Pos[2])+0.5)
		dimPenalty := 0.0
		if p.Dim != d {
			dimPenalty = 25.0
		}
		chestHits = append(chestHits, cHit{
			hit: ChestStockHit{
				Dim:     p.Dim,
				Block:   p.Block,
				Pos:     p.Pos,
				DistM:   int(math.Round(dist)),
				Matched: matched,
			},
			score: 60.0 + math.Min(float64(qtyByChest[pk]), 40.0) - dist*0.15 - dimPenalty,
		})
	}

	// 4. Patches: workstations, portals, farms, ores, and uninspected treasure chests.
	for _, p := range wm.pois {
		if p.Kind == "chest" {
			if p.Inspected || len(p.Items) > 0 || !wantUninspectedLoot {
				continue
			}
		}
		dist := dist3(px, py, pz, float64(p.Pos[0])+0.5, float64(p.Pos[1])+0.5, float64(p.Pos[2])+0.5)
		dimPenalty := 0.0
		if p.Dim != d {
			dimPenalty = 25.0
		}
		sc := poiMatchScore(p, tokens, dist) - dimPenalty
		if p.Kind == "farm" && wantFarm && sc <= 0 {
			sc = 50.0 - dist*0.15 - dimPenalty
		} else if p.Kind == "chest" && !p.Inspected && wantUninspectedLoot {
			sc = 65.0 - dist*0.10 - dimPenalty
		}
		if sc > 0 {
			ph := PatchHit{
				Dim:   p.Dim,
				Kind:  p.Kind,
				Block: p.Block,
				Pos:   p.Pos,
				DistM: int(math.Round(dist)),
				Vec:   p.Vec,
			}
			if p.Kind == "farm" {
				v := p.Vec
				if v[0] == 0 {
					v[0] = 1
				}
				ph.Vec = v
				ph.Status = farmStatusFromVec(v, p.UpdatedAt, now)
			} else if p.Kind == "chest" && !p.Inspected {
				ph.Status = "uninspected"
			}
			patchHits = append(patchHits, pHit{hit: ph, score: sc})
		}
	}
	wm.mu.RUnlock()

	sort.Slice(chestHits, func(i, j int) bool { return chestHits[i].score > chestHits[j].score })
	if len(chestHits) > limit {
		chestHits = chestHits[:limit]
	}
	for _, ch := range chestHits {
		res.Chests = append(res.Chests, ch.hit)
	}

	sort.Slice(patchHits, func(i, j int) bool { return patchHits[i].score > patchHits[j].score })
	if len(patchHits) > limit {
		patchHits = patchHits[:limit]
	}
	for _, ph := range patchHits {
		res.Patches = append(res.Patches, ph.hit)
	}
	return res
}
