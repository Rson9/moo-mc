package tools

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func setTestWorldBlock(w *world.World, x, y, z int, name string) {
	ch := w.Chunks[world.ChunkKey{X: int32(x >> 4), Z: int32(z >> 4)}]
	ch.SetBlockState(x&15, y, z&15, blockStateID(name))
}

func TestWorldMemoryScanPersistAndChestContents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "world_memory.json")
	wm := NewWorldMemoryStore(path)

	w := newTestChunkWorld([2]int{0, 0})
	w.PositionReady = true
	w.X, w.Y, w.Z = 0, 64, 0
	setTestWorldBlock(w, 2, 64, 2, "crafting_table")
	setTestWorldBlock(w, 3, 64, 2, "furnace")
	setTestWorldBlock(w, 4, 64, 2, "chest")
	setTestWorldBlock(w, 6, 55, 6, "iron_ore")
	setTestWorldBlock(w, 7, 55, 6, "iron_ore") // same chunk ore deduplicated
	// 3x3 nether portal blocks should collapse into 1 clustered POI
	setTestWorldBlock(w, 10, 64, 10, "nether_portal")
	setTestWorldBlock(w, 10, 65, 10, "nether_portal")
	setTestWorldBlock(w, 11, 64, 10, "nether_portal")
	// Completely buried iron_ore surrounded by solid stone should NOT be remembered (no x-ray spam)
	for dx := -1; dx <= 1; dx++ {
		for dy := -1; dy <= 1; dy++ {
			for dz := -1; dz <= 1; dz++ {
				setTestWorldBlock(w, 12+dx, 20+dy, 12+dz, "stone")
			}
		}
	}
	setTestWorldBlock(w, 12, 20, 12, "diamond_ore")

	added := wm.ScanLoadedChunks(w)
	if added != 5 {
		t.Fatalf("expected 5 clean clustered POIs (crafting_table, furnace, chest, exposed iron_ore, 1 portal), got %d: %+v", added, wm.List("overworld"))
	}

	// Record chest contents and reload from disk
	wm.RecordChestContents("overworld", [3]int{4, 64, 2}, "chest", map[string]int{
		"iron_ingot":  12,
		"cobblestone": 128,
	})

	wm2 := NewWorldMemoryStore(path)
	p, ok := wm2.FindNearest("overworld", 0, 64, 0, "workstation", "furnace", 32)
	if !ok || p.Pos != [3]int{3, 64, 2} {
		t.Fatalf("FindNearest furnace = (%+v, %v), want [3,64,2]", p, ok)
	}
	cp, cnt, ok := wm2.FindChestWithItem("overworld", 0, 64, 0, "iron_ingot")
	if !ok || cnt != 12 || cp.Pos != [3]int{4, 64, 2} {
		t.Fatalf("FindChestWithItem = (%+v, %d, %v), want [4,64,2] x12", cp, cnt, ok)
	}

	prompt := wm2.RenderForPrompt("overworld", 0, 64, 0, 10)
	if !strings.Contains(prompt, "furnace@[3,64,2]") || !strings.Contains(prompt, "iron_ingot×12") {
		t.Fatalf("unexpected RenderForPrompt output:\n%s", prompt)
	}

	// Removing a mined ore block in a loaded chunk should prune it on next scan
	setTestWorldBlock(w, 6, 55, 6, "stone")
	setTestWorldBlock(w, 7, 55, 6, "stone")
	wm2.ScanLoadedChunks(w)
	if _, stillThere := wm2.FindNearest("overworld", 0, 64, 0, "ore", "iron_ore", 32); stillThere {
		t.Fatalf("mined iron_ore should have been pruned from WorldMemoryStore")
	}

	// Verify human-like on-demand associative recall (Chinese + English) and reinforcement
	hits := wm2.Recall("overworld", 0, 64, 0, "铁锭", 5)
	if len(hits) == 0 || hits[0].Pos != [3]int{4, 64, 2} || hits[0].AccessCount < 2 {
		t.Fatalf("expected chest [4,64,2] recalled for '铁锭' with reinforced AccessCount, got %+v", hits)
	}
	portalHits := wm2.Recall("overworld", 0, 64, 0, "地狱门", 5)
	if len(portalHits) != 1 || portalHits[0].Block != "nether_portal" {
		t.Fatalf("expected single clustered nether_portal for '地狱门', got %+v", portalHits)
	}
	// Verify contextual priming only surfaces relevant working memory
	ctxMem := wm2.RecallContextual("overworld", 0, 64, 0, "去熔炉烧铁", 10, false, 3)
	if !strings.Contains(ctxMem, "furnace@[3,64,2]") {
		t.Fatalf("contextual priming missing furnace:\n%s", ctxMem)
	}
}

func TestMemoryPalaceLociPeersFarmVectorAndFourTupleRecall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "palace.json")
	wm := NewWorldMemoryStore(path)

	// 1. Base scattered across 27m: chests at [-724,70,455] (heavy dirt + 1 rare fishing_rod + diamond_chestplate)
	// and farm at [-698,69,462] with 32 tilled / 31 growing / 1 mature.
	wm.RecordChestContents("overworld", [3]int{-724, 70, 455}, "chest", map[string]int{
		"dirt":               192,
		"netherrack":         300,
		"white_tulip":        12,
		"fishing_rod":        1,
		"diamond_chestplate": 1,
		"blaze_rod":          33,
	})
	wm.pois["overworld:-722,70,456"] = POI{
		Key: "overworld:-722,70,456", Dim: "overworld", Kind: "workstation", Block: "smoker", Pos: [3]int{-722, 70, 456}, UpdatedAt: 1000,
	}
	wm.UpdateLocalFarmVector("overworld", -698, 69, 462, 32, 31, 0, 15)

	// Walking 28m away to the chest room (-726, 70, 456) where local scan sees 0 farmland MUST NOT erase the farm vector!
	wm.UpdateLocalFarmVector("overworld", -726, 70, 456, 0, 0, 0, 0)
	fPos, fVec, fStatus, _, ok := wm.BestFarmPatch("overworld", -726, 70, 456)
	if !ok || fPos != [3]int{-698, 69, 462} || fVec[0] != 32 || fVec[1] != 31 || fStatus != "growing" {
		t.Fatalf("farm vector lost after walking 28m to chest room: ok=%v pos=%v vec=%v status=%s", ok, fPos, fVec, fStatus)
	}

	// 2. Teammate moo reports taking 2 bread and waiting at End spawn for End City expedition.
	wm.ObservePeerChat("moo", "overworld", "收到，2面包我留着，补粮好了，在末地出生点等你一起去末地城找鞘翅～")
	peerReady, peerName := wm.HasPeerFoodReady()
	if !peerReady || peerName != "moo" {
		t.Fatalf("expected peer food=ready for moo, got (%v, %q)", peerReady, peerName)
	}

	// 3. SummarizeLoci folds the 27m base into 1 unified Palace Room and prioritizes rare items over dirt×192.
	loci := wm.SummarizeLoci("overworld", -726, 70, 456, 3)
	if len(loci) != 1 || loci[0].FarmPos == nil || loci[0].Chests != 1 {
		t.Fatalf("expected 1 unified Palace Locus folding chests+smoker+farm across 27m, got %+v", loci)
	}
	stockJoined := strings.Join(loci[0].TopStock, ",")
	if !strings.Contains(stockJoined, "blaze_rod×33") || !strings.Contains(stockJoined, "diamond_chestplate×1") || !strings.Contains(stockJoined, "fishing_rod×1") {
		t.Fatalf("expected salience-sorted TopStock to surface rare items ahead of bulk dirt, got %v", loci[0].TopStock)
	}

	// 4. Universal Four-Tuple Keyword Recall for "food" and "fishing_rod".
	foodTuple := wm.RecallFourTuple("overworld", -726, 70, 456, map[string]int{"wheat": 6, "cobblestone": 64}, "食物", 5)
	if foodTuple.Self["wheat"] != 6 || len(foodTuple.Peers) != 1 || len(foodTuple.Patches) == 0 || foodTuple.Patches[0].Vec[0] != 32 {
		t.Fatalf("unexpected 4-tuple recall for '食物': %+v", foodTuple)
	}
	rodTuple := wm.RecallFourTuple("overworld", -698, 70, 462, nil, "fishing_rod", 5)
	if len(rodTuple.Chests) != 1 || rodTuple.Chests[0].Pos != [3]int{-724, 70, 455} || rodTuple.Chests[0].Matched["fishing_rod"] != 1 {
		t.Fatalf("expected exact chest coordinate for fishing_rod, got %+v", rodTuple.Chests)
	}
}
