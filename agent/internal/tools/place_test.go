package tools

import (
	"strings"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func findStateID(name string) int32 {
	for id := int32(0); id <= proto.MaxBlockStateID; id++ {
		if proto.BlockNameByState(id) == name {
			return id
		}
	}
	return 0
}

func TestFacingYawRoundTrip(t *testing.T) {
	cases := []struct {
		dir string
		dx  int
		dz  int
	}{
		{"south", 0, 1},
		{"west", -1, 0},
		{"north", 0, -1},
		{"east", 1, 0},
	}
	for _, tc := range cases {
		yaw, ok := parseFacing(tc.dir)
		if !ok {
			t.Fatalf("parseFacing(%q) failed", tc.dir)
		}
		gotDir, gotDX, gotDZ := yawToCardinal(yaw)
		if gotDir != tc.dir || gotDX != tc.dx || gotDZ != tc.dz {
			t.Errorf("yawToCardinal(%v) = (%q, %d, %d), want (%q, %d, %d)", yaw, gotDir, gotDX, gotDZ, tc.dir, tc.dx, tc.dz)
		}
	}
	if _, ok := parseFacing("up"); ok {
		t.Errorf("parseFacing(up) should fail")
	}
}

func TestFindBlockingEntity(t *testing.T) {
	w := world.New()
	w.EntityID = 1
	w.Entities[1] = &world.Entity{ID: 1, TypeName: "player", X: 10.5, Y: 70, Z: 10.5}
	w.Entities[2] = &world.Entity{ID: 2, TypeName: "item", X: 12.5, Y: 70, Z: 10.5}
	w.Entities[3] = &world.Entity{ID: 3, TypeName: "villager", X: 14.5, Y: 70, Z: 10.5}

	tb := &Toolbox{World: w}

	if _, blocked := tb.findBlockingEntity(10, 70, 10); blocked {
		t.Errorf("self entity should not be reported by findBlockingEntity")
	}
	if _, blocked := tb.findBlockingEntity(12, 70, 10); blocked {
		t.Errorf("dropped item should not block placement")
	}
	ent, blocked := tb.findBlockingEntity(14, 70, 10)
	if !blocked || ent.TypeName != "villager" {
		t.Errorf("expected villager blocking (14,70,10), got blocked=%v ent=%+v", blocked, ent)
	}
}

func TestFindPlaceSupportHalfAndDiagnoseNotPlaced(t *testing.T) {
	w := world.New()
	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	ch := &world.Chunk{
		X:        0,
		Z:        0,
		MinY:     world.OverworldMinY,
		Sections: secs,
	}
	w.Chunks[world.ChunkKey{X: 0, Z: 0}] = ch
	planksID := findStateID("oak_planks")
	if planksID == 0 {
		t.Fatal("expected oak_planks in proto.BlockNameByState")
	}
	ch.SetBlockState(1, 69, 0, planksID)
	ch.SetBlockState(2, 69, 0, planksID)
	ch.SetBlockState(2, 70, 0, planksID) // east wall

	tb := &Toolbox{World: w}

	// half="top" should prefer the side face with cy=0.75 over the floor
	supTop, ok := tb.findPlaceSupport(1, 70, 0, 0.5, 71.62, 0.5, false, "top")
	if !ok {
		t.Fatalf("expected support for half=top")
	}
	if supTop.face != 4 || supTop.cy != 0.75 {
		t.Errorf("expected side face 4 with cy=0.75 for half=top, got face=%d cy=%v", supTop.face, supTop.cy)
	}

	// diagnoseNotPlaced should report the east wall oak_planks blocking facing="east"
	supFloor := placeSupport{refX: 1, refY: 69, refZ: 0, face: 1, cx: 0.5, cy: 1.0, cz: 0.5}
	res := tb.diagnoseNotPlaced(1, 70, 0, "east", 1, 0, supFloor, "oak_planks")
	if res["reason"] != "not_placed" || res["used_facing"] != "east" {
		t.Fatalf("unexpected diagnose response: %+v", res)
	}
	hint, _ := res["hint"].(string)
	if !strings.Contains(hint, "oak_planks") || !strings.Contains(hint, "facing") {
		t.Errorf("expected actionable hint mentioning blocking oak_planks and facing, got: %s", hint)
	}
}
