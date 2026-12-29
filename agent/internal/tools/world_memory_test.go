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

	added := wm.ScanLoadedChunks(w)
	if added < 4 {
		t.Fatalf("expected at least 4 discovered POIs, got %d", added)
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
}
