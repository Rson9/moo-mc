package tools

import (
	"bytes"
	"context"
	"math"
	"testing"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestP2ElytraAerodynamicGlidePhysics(t *testing.T) {
	// Starting from a downward dive at pitch=0° looking +Z (yaw=0), Elytra lift should convert
	// downward velocity into forward horizontal speed (+Z) and cushion vertical fall!
	v0 := motion.Vec3{X: 0, Y: -0.6, Z: 0.2}
	v1 := motion.StepElytraVelocity(v0, 0, 0, false)
	if v1.Z <= v0.Z {
		t.Fatalf("expected Elytra horizontal glide forward velocity to increase: v0.Z=%v -> v1.Z=%v", v0.Z, v1.Z)
	}
	if v1.Y <= v0.Y {
		t.Fatalf("expected Elytra aerodynamic lift to reduce downward speed: v0.Y=%v -> v1.Y=%v", v0.Y, v1.Y)
	}
	// Slow Falling should drastically reduce gravity during glide.
	vNorm := motion.StepElytraVelocity(motion.Vec3{Y: -0.1, Z: 0.5}, 0, 10, false)
	vSlow := motion.StepElytraVelocity(motion.Vec3{Y: -0.1, Z: 0.5}, 0, 10, true)
	if vSlow.Y <= vNorm.Y {
		t.Fatalf("expected slow falling to keep higher Y velocity: slow=%v norm=%v", vSlow.Y, vNorm.Y)
	}
}

func TestP2FireworkStarBinaryParseAndFlyGuard(t *testing.T) {
	// Build a real MC 26.4.1 S2CPlayContainerSetSlot packet with minecraft:fireworks (compID=72)
	// containing 1 explosion (Firework Star) and verify World marks HasFireworkStar=true!
	rocketID := int32(0)
	for id := int32(1); id < 2000; id++ {
		if proto.ItemNameByID(id) == "firework_rocket" {
			rocketID = id
			break
		}
	}
	if rocketID == 0 {
		t.Fatal("firework_rocket item ID not found in registries_gen.go")
	}

	var buf bytes.Buffer
	_, _ = pk.VarInt(0).WriteTo(&buf)        // winID = 0
	_, _ = pk.VarInt(1).WriteTo(&buf)        // stateID = 1
	_, _ = pk.Short(36).WriteTo(&buf)        // hotbar slot 0 (36)
	_, _ = pk.VarInt(16).WriteTo(&buf)       // count = 16
	_, _ = pk.VarInt(rocketID).WriteTo(&buf) // firework_rocket
	_, _ = pk.VarInt(1).WriteTo(&buf)        // addCount = 1
	_, _ = pk.VarInt(0).WriteTo(&buf)        // remCount = 0
	_, _ = pk.VarInt(72).WriteTo(&buf)       // compID = 72 (minecraft:fireworks)
	_, _ = pk.VarInt(1).WriteTo(&buf)        // flightDuration = 1
	_, _ = pk.VarInt(1).WriteTo(&buf)        // explosionsCount = 1 (HAS FIREWORK STAR!)
	_, _ = pk.VarInt(0).WriteTo(&buf)        // shape = small_ball
	_, _ = pk.VarInt(1).WriteTo(&buf)        // colors count = 1
	_, _ = pk.Int(0xFF0000).WriteTo(&buf)    // red
	_, _ = pk.VarInt(0).WriteTo(&buf)        // fadeColors count = 0
	_, _ = pk.Boolean(false).WriteTo(&buf)   // hasTrail
	_, _ = pk.Boolean(true).WriteTo(&buf)    // hasTwinkle

	w := world.New()
	w.HandlePacket(pk.Packet{ID: proto.S2CPlayContainerSetSlot, Data: buf.Bytes()})
	if !w.Inv[36].HasFireworkStar {
		t.Fatalf("expected binary minecraft:fireworks explosion to set HasFireworkStar=true, got %+v", w.Inv[36])
	}

	// Verify useFly blocks takeoff when ONLY explosive star rockets are carried!
	w.Inv[6] = world.Slot{Name: "elytra", Count: 1, Damage: 10}
	tb := &Toolbox{World: w, Client: &proto.Client{}, Ctrl: motion.NewController(nil, w)}
	res := tb.useFly(context.Background(), map[string]any{"x": float64(100), "y": float64(80), "z": float64(100)})
	if res["ok"] != false || res["reason"] != "firework_star_hazard" {
		t.Fatalf("expected firework_star_hazard block, got %+v", res)
	}

	// Adding a plain star-free rocket in slot 37 must be selected instead of slot 36!
	w.Inv[37] = world.Slot{Name: "firework_rocket", Count: 16, HasFireworkStar: false}
	if slot, hasStar := tb.findSafeElytraRocketSlot(); slot != 37 || !hasStar {
		t.Fatalf("expected safe plain rocket at slot 37 (with hasStar=true), got slot=%d hasStar=%v", slot, hasStar)
	}
}

func TestP2CanopyPositions(t *testing.T) {
	roof := canopyPositions(10, 64, -5, true)
	if len(roof) != 9 {
		t.Fatalf("expected 3x3 canopy = 9 blocks, got %d", len(roof))
	}
	for _, p := range roof {
		if p[1] != 66 {
			t.Fatalf("expected 2-block-clearance canopy at y=66 (cy+2), got %+v", p)
		}
		if math.Abs(float64(p[0]-10)) > 1 || math.Abs(float64(p[2]+5)) > 1 {
			t.Fatalf("canopy block out of 3x3 footprint: %+v", p)
		}
	}
	beam := canopyPositions(10, 64, -5, false)
	if len(beam) != 3 {
		t.Fatalf("expected corridor beam = 3 blocks, got %d", len(beam))
	}
}
