package tools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestObserveReadSliceShowsFenceGapAndElevation(t *testing.T) {
	w := world.New()
	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	ch := &world.Chunk{X: 0, Z: 0, MinY: world.OverworldMinY, Sections: secs}
	w.Chunks[world.ChunkKey{X: 0, Z: 0}] = ch

	findState := func(name string) int32 {
		for id := int32(1); id <= proto.MaxBlockStateID; id++ {
			if proto.BlockNameByState(id) == name {
				return id
			}
		}
		t.Fatalf("block state not found: %s", name)
		return 0
	}
	grassID := findState("grass_block")
	fenceID := findState("oak_fence")
	for x := 1; x <= 5; x++ {
		for z := 1; z <= 5; z++ {
			ch.SetBlockState(x, 64, z, grassID)
		}
	}
	// Build a 5x5 fence ring at y=65 with a deliberate 1-block gap at (5, 65, 1).
	for x := 1; x <= 4; x++ {
		ch.SetBlockState(x, 65, 1, fenceID)
	}
	for x := 1; x <= 5; x++ {
		ch.SetBlockState(x, 65, 5, fenceID)
	}
	for z := 2; z <= 4; z++ {
		ch.SetBlockState(1, 65, z, fenceID)
		ch.SetBlockState(5, 65, z, fenceID)
	}
	w.X, w.Y, w.Z = 3.5, 65.0, 3.5
	w.PositionReady = true

	tb := &Toolbox{World: w}
	res := tb.ObserveDispatch(map[string]any{
		"mode": "read",
		"repr": "slice",
		"box":  []any{float64(1), float64(64), float64(1), float64(5), float64(65), float64(5)},
	})
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("expected ok=true, got %+v", res)
	}
	legend, _ := res["legend"].(map[string]string)
	var fenceSym string
	for k, v := range legend {
		if v == "oak_fence" {
			fenceSym = k
		}
	}
	if fenceSym == "" {
		t.Fatalf("expected oak_fence in legend, got %+v", legend)
	}
	rawLayers, _ := json.Marshal(res["layers"])
	wantRow := "z=1: " + strings.Repeat(fenceSym, 4) + "."
	if !strings.Contains(string(rawLayers), wantRow) {
		t.Fatalf("expected %q in slice layers, got %s", wantRow, string(rawLayers))
	}

	// Oversized slice is auto-clipped to a legal window instead of hard-failing
	big := tb.ObserveDispatch(map[string]any{
		"mode": "read",
		"repr": "slice",
		"box":  []any{float64(0), float64(60), float64(0), float64(40), float64(75), float64(40)},
	})
	if ok, _ := big["ok"].(bool); !ok {
		t.Fatalf("expected auto-clipped slice ok=true, got %+v", big)
	}
	if clipped, _ := big["clipped"].(bool); !clipped {
		t.Fatalf("expected clipped=true on oversized slice, got %+v", big)
	}
}
