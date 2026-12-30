package mapvec

import (
	"path/filepath"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func stateIDFor(name string) int32 {
	for id := int32(1); id <= proto.MaxBlockStateID; id++ {
		if proto.BlockNameByState(id) == name {
			return id
		}
	}
	return 0
}

func makeChunk(cx, cz int32) *world.Chunk {
	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	return &world.Chunk{X: cx, Z: cz, MinY: world.OverworldMinY, Sections: secs}
}

func TestQuadtreeCompressionAndVectorQueries(t *testing.T) {
	grassID := stateIDFor("grass_block")
	waterID := stateIDFor("water")
	plankID := stateIDFor("oak_planks")
	shortGrassID := stateIDFor("short_grass")

	// Chunk (0,0): completely flat grass meadow at Y=64 with decorative short_grass on top -> 1 quadtree leaf!
	flat := makeChunk(0, 0)
	for z := 0; z < 16; z++ {
		for x := 0; x < 16; x++ {
			flat.SetBlockState(x, 64, z, grassID)
			if (x+z)%3 == 0 {
				flat.SetBlockState(x, 65, z, shortGrassID)
			}
		}
	}
	sumFlat := BuildSummary(flat, "overworld", DefaultTol, 1700000000)
	if len(sumFlat.Leaves) != 1 {
		t.Fatalf("flat meadow should merge into 1 quadtree leaf, got %d", len(sumFlat.Leaves))
	}
	if sumFlat.Feat[FeatSoil] != 255 || sumFlat.Feat[FeatRoughness] != 0 {
		t.Fatalf("unexpected flat feature vector: %v", sumFlat.Feat)
	}
	enc := Encode(sumFlat)
	if len(enc) > 40 {
		t.Fatalf("expected ultra-compact flat chunk encoding <= 40 bytes, got %d", len(enc))
	}
	dec, err := Decode(enc)
	if err != nil || dec.Digest != sumFlat.Digest || dec.Feat != sumFlat.Feat || len(dec.Leaves) != 1 {
		t.Fatalf("roundtrip mismatch: err=%v dec=%+v", err, dec)
	}

	// Chunk (3,0): half soil, half lake at Y=62.
	lake := makeChunk(3, 0)
	for z := 0; z < 16; z++ {
		for x := 0; x < 16; x++ {
			if x >= 8 {
				lake.SetBlockState(x, 62, z, waterID)
			} else {
				lake.SetBlockState(x, 63, z, grassID)
			}
		}
	}
	sumLake := BuildSummary(lake, "overworld", DefaultTol, 1700000010)

	// Chunk (0,1): occupied by a wooden house structure -> must NOT be chosen as a blank flat build site!
	built := makeChunk(0, 1)
	for z := 0; z < 16; z++ {
		for x := 0; x < 16; x++ {
			built.SetBlockState(x, 64, z, plankID)
		}
	}
	sumBuilt := BuildSummary(built, "overworld", DefaultTol, 1700000020)

	path := filepath.Join(t.TempDir(), "map_vectors.bin")
	st := NewStore(path)
	if changed, _, _ := st.Put("overworld", sumFlat); !changed {
		t.Fatalf("first insert must report changed=true")
	}
	if changed, _, _ := st.Put("overworld", sumFlat); changed {
		t.Fatalf("identical digest re-observation must report changed=false")
	}
	st.Put("overworld", sumLake)
	st.Put("overworld", sumBuilt)
	if err := st.Save(); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	// Reload from disk (simulating unloaded chunks + process restart) and run O(1) vector queries.
	st2 := NewStore(path)
	if h, cls, _, ok := st2.SurfaceAt("overworld", 3*16+10, 5); !ok || h != 62 || cls != ClassWater {
		t.Fatalf("SurfaceAt lake failed: ok=%v h=%d cls=%s", ok, h, cls)
	}
	if wx, wz, wh, ok := st2.NearestClass("overworld", 4, 5, ClassWater, 128); !ok || wx != 3*16+8 || wz != 5 || wh != 62 {
		t.Fatalf("NearestClass water unexpected: ok=%v (%d,%d,%d)", ok, wx, wh, wz)
	}
	// From (3*16+8, 8) looking for a flat build site >=16m away: must pick chunk (0,0), skipping occupied (0,1)!
	if sx, sy, sz, ok := st2.NearestFlatSite("overworld", 3*16+8, 8, 16, 128); !ok || sx != 8 || sz != 8 || sy < 63 || sy > 65 {
		t.Fatalf("NearestFlatSite unexpected: ok=%v (%d,%d,%d)", ok, sx, sy, sz)
	}
}
