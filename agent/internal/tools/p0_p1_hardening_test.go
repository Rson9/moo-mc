package tools

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestDefinitionsForFiltersCmdAndExcludedTools(t *testing.T) {
	defsNoRcon := DefinitionsFor(false)
	for _, d := range defsNoRcon {
		if d.Function.Name == "cmd" {
			t.Fatal("expected cmd to be omitted when hasRCON=false")
		}
	}
	defsMasked := DefinitionsFor(true, "observe")
	sawCmd := false
	for _, d := range defsMasked {
		if d.Function.Name == "observe" {
			t.Fatal("expected observe to be omitted when explicitly excluded")
		}
		if d.Function.Name == "cmd" {
			sawCmd = true
		}
	}
	if !sawCmd {
		t.Fatal("expected cmd to be present when hasRCON=true")
	}
}

func TestPoisonFoodsRejectedFromAutoEat(t *testing.T) {
	for _, bad := range []string{"spider_eye", "rotten_flesh", "pufferfish", "poisonous_potato", "chicken", "chorus_fruit"} {
		if p := foodPriority(bad); p != 0 {
			t.Fatalf("expected poison/debuff food %q to have priority 0, got %d", bad, p)
		}
	}
	if p := foodPriority("cooked_beef"); p <= 0 {
		t.Fatalf("expected cooked_beef positive priority, got %d", p)
	}
	// Verify useEat refuses to auto-eat rotten_flesh / spider_eye even when it's the only food in inventory.
	w := world.New()
	w.Health = 10
	w.Food = 10
	w.Inv[36] = world.Slot{Name: "rotten_flesh", Count: 5}
	w.Inv[37] = world.Slot{Name: "spider_eye", Count: 2}
	tb := &Toolbox{World: w}
	res := tb.useEat(context.Background(), map[string]any{})
	if ok, _ := res["ok"].(bool); ok || res["reason"] != "no_food" {
		t.Fatalf("expected useEat to reject poison-only inventory with no_food, got %+v", res)
	}
}

func TestUseAttackShortCircuitsAfterReflexKill(t *testing.T) {
	w := world.New()
	w.Health = 20
	tb := &Toolbox{World: w}
	tb.RecordReflexKill(42, "zombie")

	res := tb.useAttack(context.Background(), map[string]any{"target": "entity:42"})
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("expected short-circuit ok=true for reflex-killed entity, got %+v", res)
	}
	if byReflex, _ := res["already_defeated_by_reflex"].(bool); !byReflex {
		t.Fatalf("expected already_defeated_by_reflex=true, got %+v", res)
	}
}

func TestWorldMemoryBlackboardFactsPersist(t *testing.T) {
	p := filepath.Join(t.TempDir(), "world_memory.json")
	wm := NewWorldMemoryStore(p)
	wm.SetFact("ender_dragon_slain", "true", "龙蛋在祭台")

	wm2 := NewWorldMemoryStore(p)
	f, ok := wm2.GetFact("ender_dragon_slain")
	if !ok || f.Value != "true" {
		t.Fatalf("expected persisted fact ender_dragon_slain=true, got %+v ok=%v", f, ok)
	}
	if s := wm2.FormatFacts(); !strings.Contains(s, "ender_dragon_slain=true") {
		t.Fatalf("unexpected FormatFacts: %q", s)
	}
}

func TestPredictNeuralGoalScoresMaskedBlocksIllegalActions(t *testing.T) {
	// Construct a tiny deterministic 1-layer GoalNet whose weights heavily favor gather_ore (index 10)
	// and explore (index 11) as fallback.
	w := make([]float32, nnGoalNumActions*nnGoalObsDim)
	b := make([]float32, nnGoalNumActions)
	b[10] = 10.0 // gather_ore
	b[11] = 1.0  // explore
	bundle := &NeuralPolicyBundle{
		GoalNet: &mlpNet{Layers: []mlpLayer{{InDim: nnGoalObsDim, OutDim: nnGoalNumActions, W: w, B: b}}},
		Loaded:  true,
	}
	SetNeuralPolicyForTest(bundle)
	defer SetNeuralPolicyForTest(nil)

	var obs [nnGoalObsDim]float32
	masked := PredictNeuralGoalScoresMasked(obs, map[string]bool{
		"gather_ore": false,
		"explore":    true,
	})
	if _, hasOre := masked["gather_ore"]; hasOre {
		t.Fatalf("expected masked gather_ore to be omitted, got %+v", masked)
	}
	if p := masked["explore"]; p < 0.99 {
		t.Fatalf("expected explore probability ~1.0 when only valid action, got %v", p)
	}
}
