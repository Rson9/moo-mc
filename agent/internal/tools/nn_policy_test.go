package tools

import (
	"math"
	"path/filepath"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestMOOWv2FeaturesExpertMappingAndActionMask(t *testing.T) {
	b, err := LoadNeuralPolicyFile("../../../ml/policy_weights.bin")
	if err != nil {
		t.Fatalf("LoadNeuralPolicyFile(MOOW v2): %v", err)
	}
	if b.GoalNet.Layers[0].InDim != 36 || b.GoalNet.Layers[len(b.GoalNet.Layers)-1].OutDim != 16 {
		t.Fatalf("unexpected MOOW v2 GoalNet dims: in=%d out=%d",
			b.GoalNet.Layers[0].InDim, b.GoalNet.Layers[len(b.GoalNet.Layers)-1].OutDim)
	}
	SetNeuralPolicyForTest(b)
	defer SetNeuralPolicyForTest(nil)

	var slots [46]world.Slot
	inv := map[string]int{"cobblestone": 64, "cooked_beef": 8}
	obs := ExtractGoalFeatures(
		"the_end", 18, 18, 6, motion.BlockPos{X: -256, Y: 70, Z: -1174}, false, false,
		slots, inv, 12, 55, false, false, false, false, false, false, false, false, 24.0,
		GoalExtraFeatures{
			StructMissingFrac:  0.25,
			HasChasmOrVoidGap:  true,
			ElevationDeltaNorm: 0.5,
			ExpeditionActive:   true,
		},
	)
	if math.Abs(float64(obs[32]-0.25)) > 1e-5 || obs[33] != 1.0 || math.Abs(float64(obs[34]-0.75)) > 1e-5 || obs[35] != 1.0 {
		t.Fatalf("unexpected MOOW v2 extra features obs[32..35]: %v", obs[32:36])
	}

	mask := map[string]bool{
		"bridge_gap":         true,
		"build_stairs":       true,
		"expedition_advance": true,
	}
	probs := PredictNeuralGoalScoresMasked(obs, mask)
	if len(probs) != 3 {
		t.Fatalf("expected 3 unmasked probabilities, got %v", probs)
	}
	sum := 0.0
	for k, p := range probs {
		if !mask[k] {
			t.Fatalf("masked action %q leaked into probabilities", k)
		}
		sum += p
	}
	if math.Abs(sum-1.0) > 1e-4 {
		t.Fatalf("expected masked softmax sum 1.0, got %v", sum)
	}

	// Verify parsePlanTargetCoords & SnapshotBrainExpertObs map new stair/bridge/repair/expedition actions.
	w := world.New()
	w.Dimension = "minecraft:the_end"
	w.X, w.Y, w.Z = -250.5, 70.0, -1170.5
	todos := NewTodoStore(filepath.Join(t.TempDir(), "todos.json"))
	_ = todos.Replace([]TodoItem{{Text: "登上末地城 [-256, 93, -1174] 顶层", Status: "in_progress"}})
	tb := &Toolbox{World: w, Todos: todos}
	tgt, ok := tb.parsePlanTargetCoords()
	if !ok || tgt != [3]int{-256, 93, -1174} {
		t.Fatalf("parsePlanTargetCoords = (%v, %v), want ([-256,93,-1174], true)", tgt, ok)
	}
	if _, act, _, valid := tb.SnapshotBrainExpertObs("task", `{"kind":"stair","vertical":"up"}`); !valid || act != "build_stairs" {
		t.Fatalf("expected task(kind=stair) -> build_stairs, got valid=%v act=%q", valid, act)
	}
	if _, act, _, valid := tb.SnapshotBrainExpertObs("task", `{"kind":"bridge"}`); !valid || act != "bridge_gap" {
		t.Fatalf("expected task(kind=bridge) -> bridge_gap, got valid=%v act=%q", valid, act)
	}
	if _, act, _, valid := tb.SnapshotBrainExpertObs("build", `{"shape":"repair"}`); !valid || act != "repair_structure" {
		t.Fatalf("expected build(shape=repair) -> repair_structure, got valid=%v act=%q", valid, act)
	}
	if _, act, _, valid := tb.SnapshotBrainExpertObs("use", `{"action":"chest","chest_op":"put"}`); !valid || act != "stash" {
		t.Fatalf("expected use(action=chest,chest_op=put) -> stash, got valid=%v act=%q", valid, act)
	}
	if _, act, _, valid := tb.SnapshotBrainExpertObs("task", `{"kind":"gather","target":"oak_log"}`); !valid || act != "gather_wood" {
		t.Fatalf("expected task(kind=gather,target=oak_log) -> gather_wood, got valid=%v act=%q", valid, act)
	}
	if _, act, _, valid := tb.SnapshotBrainExpertObs("go", `{"mode":"pickup"}`); !valid || act != "pickup_drop" {
		t.Fatalf("expected go(mode=pickup) -> pickup_drop, got valid=%v act=%q", valid, act)
	}
}
