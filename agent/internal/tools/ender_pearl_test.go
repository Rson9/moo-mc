package tools

import (
	"context"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func newPearlTestWorld(t *testing.T) *world.World {
	t.Helper()
	w := world.New()
	w.Dimension = "minecraft:the_end"
	for cx := -2; cx <= 4; cx++ {
		for cz := -2; cz <= 4; cz++ {
			secs := make([]*world.Section, world.OverworldSections)
			for i := range secs {
				secs[i] = &world.Section{}
			}
			w.Chunks[world.ChunkKey{X: int32(cx), Z: int32(cz)}] = &world.Chunk{
				X: int32(cx), Z: int32(cz), MinY: world.OverworldMinY, Sections: secs,
			}
		}
	}
	return w
}

func setPearlBlock(w *world.World, x, y, z int, id int32) {
	cx, cz := int32(x>>4), int32(z>>4)
	ch := w.Chunks[world.ChunkKey{X: cx, Z: cz}]
	if ch == nil {
		return
	}
	lx, lz := x&15, z&15
	ch.SetBlockState(lx, y, lz, id)
}

func TestEnderPearl3DBallisticsHighArcLobAndSafetyGuards(t *testing.T) {
	purpurID := findStateID("purpur_block")
	endStoneID := findStateID("end_stone")
	if purpurID == 0 || endStoneID == 0 {
		t.Fatal("missing block state IDs")
	}

	// 1. High-arc lob up onto an elevated End City platform (player at (0.5, 60, 0.5) -> platform at x=8..14, z=-3..3, floor y=72, standing y=73):
	// Notice a low flat arc from y=61.62 toward (10.5, 73, 0.5) hits the front lip/underside of x=8..9 at y<=72,
	// whereas solveSafeEnderPearlThrow's high-arc lob arcs over the rim and lands safely on top at y=73!
	w := newPearlTestWorld(t)
	for x := -2; x <= 2; x++ {
		for z := -2; z <= 2; z++ {
			setPearlBlock(w, x, 59, z, endStoneID)
		}
	}
	for x := 8; x <= 14; x++ {
		for z := -3; z <= 3; z++ {
			setPearlBlock(w, x, 72, z, purpurID)
		}
	}
	w.PositionReady = true
	w.OnGround = true
	w.X, w.Y, w.Z = 0.5, 60.0, 0.5
	w.HeldSlot = 0
	w.Inv[36] = world.Slot{Name: "ender_pearl", Count: 16}

	tb := &Toolbox{World: w, Ctrl: motion.NewController(nil, w)}

	plan, ok, reason, detail := solveSafeEnderPearlThrow(w, 0.5, 60.0, 0.5, 1.62, 11, 73, 0)
	if !ok || !plan.Safe || !plan.HitTopFace {
		t.Fatalf("expected high-arc lob to land on top of y=73 platform, got ok=%v reason=%s detail=%+v plan=%+v", ok, reason, detail, plan)
	}
	if plan.StandY < 72.9 || plan.StandY > 73.1 {
		t.Fatalf("expected predicted standing Y=73.0, got %.2f", plan.StandY)
	}

	// Verify throwEnderPearlAimed succeeds on valid platform target (with nil Client returning predictedLanding).
	okRes := tb.throwEnderPearlAimed(context.Background(), map[string]any{"x": float64(11), "y": float64(73), "z": float64(0)})
	if okRes["ok"] != true {
		t.Fatalf("expected throwEnderPearlAimed to accept safe platform lob, got %+v", okRes)
	}

	// 2. Out-of-range +65m End Ship throw (reproducing live #10766: y=60 -> y=125) MUST be rejected before throwing!
	farRes := tb.throwEnderPearlAimed(context.Background(), map[string]any{"x": float64(25), "y": float64(125), "z": float64(25)})
	if farRes["ok"] == true || farRes["reason"] != "pearl_out_of_range" {
		t.Fatalf("expected +65m vertical throw to reject with pearl_out_of_range, got %+v", farRes)
	}

	// 3. Ceiling overhang directly above thrower (y=63 solid ceiling over -3..5, -3..5) blocking all upward throws
	// (reproducing live #11119/#10976 ceiling suffocation + fall!) MUST be rejected with pearl_blocked!
	for x := -3; x <= 5; x++ {
		for z := -3; z <= 5; z++ {
			setPearlBlock(w, x, 63, z, purpurID)
		}
	}
	blockedRes := tb.throwEnderPearlAimed(context.Background(), map[string]any{"x": float64(11), "y": float64(73), "z": float64(0)})
	if blockedRes["ok"] == true || blockedRes["reason"] != "pearl_blocked" {
		t.Fatalf("expected ceiling-capped throw to reject with pearl_blocked, got %+v", blockedRes)
	}

	// 4. Sheer floating vertical wall at x=12, y=68..76 with NO floor underneath (void below) MUST be rejected!
	w2 := newPearlTestWorld(t)
	for x := -2; x <= 2; x++ {
		for z := -2; z <= 2; z++ {
			setPearlBlock(w2, x, 59, z, endStoneID)
		}
	}
	for y := 66; y <= 76; y++ {
		for z := -3; z <= 3; z++ {
			setPearlBlock(w2, 12, y, z, purpurID)
		}
	}
	w2.PositionReady = true
	w2.OnGround = true
	w2.X, w2.Y, w2.Z = 0.5, 60.0, 0.5
	w2.Inv[36] = world.Slot{Name: "ender_pearl", Count: 16}
	tb2 := &Toolbox{World: w2, Ctrl: motion.NewController(nil, w2)}
	wallRes := tb2.throwEnderPearlAimed(context.Background(), map[string]any{"x": float64(11), "y": float64(70), "z": float64(0)})
	if wallRes["ok"] == true || wallRes["reason"] != "pearl_blocked" {
		t.Fatalf("expected sheer wall with void below to reject with pearl_blocked, got %+v", wallRes)
	}
}
