package tools

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

const (
	nnGoalObsDim     = 36
	nnGoalNumActions = 16
	nnInvFeatDim     = 20
	nnMagic          = "MOOW"
	nnFormatVersion  = uint32(2)
)

// Canonical action table (1:1 synchronized with ml/zig_sim/mc_sim.zig, MOOW v2).
var nnGoalActionKinds = [nnGoalNumActions]string{
	"eat",
	"escape_surface",
	"craft_tool",
	"smelt_iron",
	"stash",
	"drop_clutter",
	"pickup_drop",
	"hunt",
	"farm",
	"gather_wood",
	"gather_ore",
	"explore",
	"repair_structure",
	"bridge_gap",
	"build_stairs",
	"expedition_advance",
}

type mlpLayer struct {
	InDim  int
	OutDim int
	W      []float32 // row-major [OutDim * InDim]
	B      []float32 // [OutDim]
}

type mlpNet struct {
	Layers []mlpLayer
}

func (net *mlpNet) Forward(in []float32) []float32 {
	cur := in
	for li, lay := range net.Layers {
		if len(cur) != lay.InDim {
			return nil
		}
		out := make([]float32, lay.OutDim)
		isLast := li == len(net.Layers)-1
		for o := 0; o < lay.OutDim; o++ {
			acc := lay.B[o]
			row := lay.W[o*lay.InDim : (o+1)*lay.InDim]
			for k := 0; k < lay.InDim; k++ {
				acc += row[k] * cur[k]
			}
			if !isLast && acc < 0 {
				acc = 0 // ReLU
			}
			out[o] = acc
		}
		cur = out
	}
	return cur
}

// NeuralPolicyBundle holds both trained lightweight neural networks loaded from policy_weights.bin:
//  1. GoalNet (32 -> ... -> 12): scores high-level survival cruise goals
//  2. InvNet  (20 -> ... -> 1):  scores contextual marginal inventory slot utility [0..1]
type NeuralPolicyBundle struct {
	GoalNet     *mlpNet
	InvNet      *mlpNet
	Loaded      bool
	Path        string
	ModTime     time.Time
	Meta        *PolicyMeta
	MetaModTime time.Time
}

// PolicyMeta is the training/validation metadata written beside policy_weights.bin.
// An untrained or unvalidated legacy weights file has no meta and is treated as shadow-only:
// its scores are still logged for telemetry, but it cannot override the rule planner until a
// validated model explicitly sets Enabled=true.
type PolicyMeta struct {
	Enabled         bool           `json:"enabled"`
	ObsSchemaVer    int            `json:"obs_schema_ver"`
	ActionCount     int            `json:"action_count"`
	PolicyVer       string         `json:"policy_ver"`
	TrainedAt       string         `json:"trained_at"`
	RealTransitions int            `json:"real_transitions"`
	ValTransitions  int            `json:"val_transitions"`
	ValPosTop1      float64        `json:"val_pos_top1"`
	ValMeanPosProb  float64        `json:"val_mean_pos_prob"`
	SimReward       float64        `json:"sim_reward"`
	SimDeaths       int            `json:"sim_deaths"`
	ActionCoverage  map[string]int `json:"action_coverage,omitempty"`
	GateReason      string         `json:"gate_reason,omitempty"`
}

func policyMetaPath(weightsPath string) string {
	return filepath.Join(filepath.Dir(weightsPath), "policy_meta.json")
}

func loadPolicyMeta(weightsPath string) (*PolicyMeta, time.Time) {
	mp := policyMetaPath(weightsPath)
	st, err := os.Stat(mp)
	if err != nil {
		return &PolicyMeta{Enabled: false, GateReason: "policy_meta_missing"}, time.Time{}
	}
	raw, err := os.ReadFile(mp)
	if err != nil {
		return &PolicyMeta{Enabled: false, GateReason: "policy_meta_unreadable"}, st.ModTime()
	}
	var m PolicyMeta
	if err := json.Unmarshal(raw, &m); err != nil {
		return &PolicyMeta{Enabled: false, GateReason: "policy_meta_invalid"}, st.ModTime()
	}
	return &m, st.ModTime()
}

func neuralPolicyBundleTrusted(b *NeuralPolicyBundle) bool {
	if b == nil || !b.Loaded || b.GoalNet == nil {
		return false
	}
	if b.Meta == nil || !b.Meta.Enabled {
		return false
	}
	if b.Meta.ObsSchemaVer != 0 && b.Meta.ObsSchemaVer != 2 {
		return false
	}
	if b.Meta.ActionCount != 0 && b.Meta.ActionCount != nnGoalNumActions {
		return false
	}
	return true
}

// NeuralPolicyTrusted reports whether the loaded policy has validated metadata permitting runtime use.
func NeuralPolicyTrusted() bool {
	return GetNeuralPolicy() != nil
}

var (
	nnPolicyMu     sync.RWMutex
	nnPolicyGlobal *NeuralPolicyBundle
	nnLastCheckAt  time.Time
)

func readNetBin(data []byte, off *int) (*mlpNet, error) {
	if *off+4 > len(data) {
		return nil, errors.New("truncated layer count")
	}
	nLayers := int(binary.LittleEndian.Uint32(data[*off : *off+4]))
	*off += 4
	if nLayers <= 0 || nLayers > 8 {
		return nil, errors.New("invalid layer count")
	}
	layers := make([]mlpLayer, nLayers)
	for i := 0; i < nLayers; i++ {
		if *off+8 > len(data) {
			return nil, errors.New("truncated layer dims")
		}
		inD := int(binary.LittleEndian.Uint32(data[*off : *off+4]))
		outD := int(binary.LittleEndian.Uint32(data[*off+4 : *off+8]))
		*off += 8
		if inD <= 0 || outD <= 0 || inD > 1024 || outD > 1024 {
			return nil, errors.New("invalid layer dimensions")
		}
		wCount := inD * outD
		needBytes := (wCount + outD) * 4
		if *off+needBytes > len(data) {
			return nil, errors.New("truncated layer weights")
		}
		w := make([]float32, wCount)
		for k := 0; k < wCount; k++ {
			w[k] = math.Float32frombits(binary.LittleEndian.Uint32(data[*off : *off+4]))
			*off += 4
		}
		b := make([]float32, outD)
		for k := 0; k < outD; k++ {
			b[k] = math.Float32frombits(binary.LittleEndian.Uint32(data[*off : *off+4]))
			*off += 4
		}
		layers[i] = mlpLayer{InDim: inD, OutDim: outD, W: w, B: b}
	}
	return &mlpNet{Layers: layers}, nil
}

// ParseNeuralPolicyBytes parses a compact binary MOOW v1 weights buffer produced by ml/train_colab.py.
func ParseNeuralPolicyBytes(data []byte, path string, mt time.Time) (*NeuralPolicyBundle, error) {
	if len(data) < 12 || string(data[0:4]) != nnMagic {
		return nil, errors.New("invalid MOOW magic header")
	}
	ver := binary.LittleEndian.Uint32(data[4:8])
	if ver != nnFormatVersion {
		return nil, errors.New("unsupported MOOW version")
	}
	off := 8
	goalNet, err := readNetBin(data, &off)
	if err != nil {
		return nil, err
	}
	invNet, err := readNetBin(data, &off)
	if err != nil {
		return nil, err
	}
	if goalNet.Layers[0].InDim != nnGoalObsDim || goalNet.Layers[len(goalNet.Layers)-1].OutDim != nnGoalNumActions {
		return nil, errors.New("goalNet shape mismatch")
	}
	if invNet.Layers[0].InDim != nnInvFeatDim || invNet.Layers[len(invNet.Layers)-1].OutDim != 1 {
		return nil, errors.New("invNet shape mismatch")
	}
	return &NeuralPolicyBundle{
		GoalNet: goalNet,
		InvNet:  invNet,
		Loaded:  true,
		Path:    path,
		ModTime: mt,
	}, nil
}

// LoadNeuralPolicyFile parses a compact binary MOOW v1 weights file produced by ml/train_colab.py.
func LoadNeuralPolicyFile(path string) (*NeuralPolicyBundle, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var mt time.Time
	if st, err := os.Stat(path); err == nil {
		mt = st.ModTime()
	}
	return ParseNeuralPolicyBytes(data, path, mt)
}

func defaultWeightsPath() string {
	if p := os.Getenv("MOO_NN_WEIGHTS_PATH"); p != "" {
		return p
	}
	dir := os.Getenv("AGENT_DATA_DIR")
	if dir == "" {
		dir = "/agent-data"
	}
	return filepath.Join(dir, "policy_weights.bin")
}

// GetNeuralPolicy returns the hot-reloaded neural policy bundle ONLY when both weights and
// validated policy_meta.json are present and enabled. Legacy/unvalidated weights are ignored
// completely (no shadow inference, no inventory influence) until retrained and gated.
func GetNeuralPolicy() *NeuralPolicyBundle {
	nnPolicyMu.RLock()
	cur := nnPolicyGlobal
	fresh := time.Since(nnLastCheckAt) < 15*time.Second
	nnPolicyMu.RUnlock()
	if fresh {
		if neuralPolicyBundleTrusted(cur) {
			return cur
		}
		return nil
	}

	nnPolicyMu.Lock()
	defer nnPolicyMu.Unlock()
	nnLastCheckAt = time.Now()
	p := defaultWeightsPath()
	st, err := os.Stat(p)
	if err != nil {
		nnPolicyGlobal = nil
		return nil
	}
	meta, metaMod := loadPolicyMeta(p)
	if nnPolicyGlobal != nil && nnPolicyGlobal.Path == p && nnPolicyGlobal.ModTime.Equal(st.ModTime()) && nnPolicyGlobal.MetaModTime.Equal(metaMod) {
		if neuralPolicyBundleTrusted(nnPolicyGlobal) {
			return nnPolicyGlobal
		}
		return nil
	}
	if bundle, err := LoadNeuralPolicyFile(p); err == nil {
		bundle.Meta = meta
		bundle.MetaModTime = metaMod
		nnPolicyGlobal = bundle
	}
	if neuralPolicyBundleTrusted(nnPolicyGlobal) {
		return nnPolicyGlobal
	}
	return nil
}

func clampF32(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func logNormF32(cnt int, scale float32) float32 {
	if cnt <= 0 {
		return 0
	}
	return clampF32(float32(math.Log(float64(cnt)+1.0))/scale, 0, 1)
}

func sigmoidF32(x float32) float32 {
	if x > 18 {
		return 1
	}
	if x < -18 {
		return 0
	}
	return float32(1.0 / (1.0 + math.Exp(-float64(x))))
}

// GoalExtraFeatures supplies the 4 spatial/plan awareness dimensions (obs[32..35]) added in MOOW v2.
type GoalExtraFeatures struct {
	StructMissingFrac  float32 // [0..1] damaged block fraction on nearby registered houses/farms (obs[32])
	HasChasmOrVoidGap  bool    // lethal chasm / void / lava gap ahead along current heading (obs[33])
	ElevationDeltaNorm float32 // [-1..1] vertical target delta / 24 (mapped to [0..1], 0.5 = flat) (obs[34])
	ExpeditionActive   bool    // committed plan focus is expedition / bridge / climb (obs[35])
}

// ExtractGoalFeatures builds the exact 36-dim observation vector consumed by GoalNet (MOOW v2)
// (1:1 synchronized with ml/zig_sim/mc_sim.zig writeObs).
func ExtractGoalFeatures(
	dim string,
	hp, food, saturation float32,
	pos motion.BlockPos,
	underground bool,
	isNight bool,
	invSlots [46]world.Slot,
	invMap map[string]int,
	usedSlots int,
	lowestSlotWeight float64,
	hasNearbyTable, hasNearbyFurnace, hasNearbyChest, hasNearbyDrop, hasFoodAnimal, hasMatureCrop, hasNearOre, hasNearWood bool,
	nearestHostileDist float64,
	extra ...GoalExtraFeatures,
) [nnGoalObsDim]float32 {
	var f [nnGoalObsDim]float32
	f[0] = clampF32(hp/20.0, 0, 1)
	f[1] = clampF32(food/20.0, 0, 1)
	f[2] = clampF32(saturation/20.0, 0, 1)
	if dim == "" || dim == "overworld" {
		f[3] = 1
	} else if dim == "the_nether" {
		f[4] = 1
	} else {
		f[5] = 1
	}
	f[6] = clampF32(float32(pos.Y+64)/384.0, 0, 1)
	if underground {
		f[7] = 1
	}
	if isNight {
		f[8] = 1
	}
	if IsWearingGoldArmor(invSlots) {
		f[9] = 1
	}
	_, pickTier := bestCarriedToolForSpec(invMap, world.ToolPickaxe)
	_, axeTier := bestCarriedToolForSpec(invMap, world.ToolAxe)
	f[10] = float32(pickTier) / 4.0
	if pickTier > 0 {
		if HasLowDurabilityTool(invSlots, world.ToolPickaxe) {
			f[11] = 0.08
		} else {
			f[11] = 0.85
		}
	}
	f[12] = float32(axeTier) / 4.0
	f[13] = clampF32(float32(usedSlots)/36.0, 0, 1)
	f[14] = clampF32(float32(lowestSlotWeight)/100.0, 0, 1)

	edible := 0
	for k, v := range invMap {
		if v > 0 && foodPriority(k) >= 10 {
			edible += v
		}
	}
	wood := 0
	cobble := 0
	for k, v := range invMap {
		if v <= 0 {
			continue
		}
		if isWoodMaterial(k) {
			wood += v
		} else if isBulkTerrainBlock(k) {
			cobble += v
		}
	}
	f[15] = logNormF32(edible, 4.2)
	f[16] = logNormF32(wood, 4.2)
	f[17] = clampF32(float32(cobble)/(64.0*6.0), 0, 1)
	f[18] = logNormF32(invMap["raw_iron"], 3.5)
	f[19] = logNormF32(invMap["iron_ingot"], 3.5)
	f[20] = logNormF32(invMap["coal"]+invMap["charcoal"], 4.2)
	f[21] = logNormF32(invMap["diamond"], 3.0)
	if hasNearbyTable || invMap["crafting_table"] > 0 {
		f[22] = 1
	}
	if hasNearbyFurnace || invMap["furnace"] > 0 {
		f[23] = 1
	}
	if hasNearbyChest {
		f[24] = 1
	}
	if hasNearbyDrop {
		f[25] = 1
	}
	if hasFoodAnimal {
		f[26] = 1
	}
	if hasMatureCrop {
		f[27] = 1
	}
	if hasNearOre {
		f[28] = 1
	}
	if hasNearWood {
		f[29] = 1
	}
	f[30] = clampF32(float32(nearestHostileDist)/40.0, 0, 1)
	probeBlk := "stone"
	if dim == "the_nether" {
		probeBlk = "basalt"
	}
	if dec := EvaluateToolForGoal(invMap, probeBlk, 8, hasNearbyTable); dec.ShouldCraft {
		f[31] = 1
	}
	var ex GoalExtraFeatures
	if len(extra) > 0 {
		ex = extra[0]
	}
	f[32] = clampF32(ex.StructMissingFrac, 0, 1)
	if ex.HasChasmOrVoidGap {
		f[33] = 1
	}
	f[34] = clampF32(0.5+0.5*clampF32(ex.ElevationDeltaNorm, -1, 1), 0, 1)
	if ex.ExpeditionActive {
		f[35] = 1
	}
	return f
}

// PredictNeuralInvWeight evaluates InvNet on a single slot's 20-dim contextual feature vector
// and returns weight in [0..100], or (-1, false) if no trained model is loaded.
func PredictNeuralInvWeight(feats [nnInvFeatDim]float32) (float64, bool) {
	b := GetNeuralPolicy()
	if b == nil || !b.Loaded || b.InvNet == nil {
		return -1, false
	}
	out := b.InvNet.Forward(feats[:])
	if len(out) != 1 {
		return -1, false
	}
	return float64(sigmoidF32(out[0])) * 100.0, true
}

// PredictNeuralGoalScoresMasked evaluates GoalNet with an Action Mask: actions with
// validMask[kind] == false are masked out before softmax so GoalNet NEVER overrides
// with an action whose preconditions are unmet (e.g., craft_tool without materials or
// gather_ore with no nearby ore). If validMask is nil, all actions are eligible.
func PredictNeuralGoalScoresMasked(obs [nnGoalObsDim]float32, validMask map[string]bool) map[string]float64 {
	b := GetNeuralPolicy()
	if b == nil || !b.Loaded || b.GoalNet == nil {
		return nil
	}
	logits := b.GoalNet.Forward(obs[:])
	if len(logits) != nnGoalNumActions {
		return nil
	}
	maxL := float32(-math.MaxFloat32)
	validCount := 0
	for i, k := range nnGoalActionKinds {
		if validMask != nil && !validMask[k] {
			continue
		}
		validCount++
		if logits[i] > maxL {
			maxL = logits[i]
		}
	}
	if validCount == 0 {
		return nil
	}
	var sum float64
	probs := make([]float64, nnGoalNumActions)
	for i, k := range nnGoalActionKinds {
		if validMask != nil && !validMask[k] {
			continue
		}
		p := math.Exp(float64(logits[i] - maxL))
		probs[i] = p
		sum += p
	}
	res := make(map[string]float64, validCount)
	for i, k := range nnGoalActionKinds {
		if validMask != nil && !validMask[k] {
			continue
		}
		res[k] = probs[i] / sum
	}
	return res
}

// ExtractInvSlotFeatures builds the exact 20-dim feature vector for InvNet.
func ExtractInvSlotFeatures(
	sl world.Slot,
	isBestTool bool,
	stackRank int,
	dim string,
	activeGoal string,
	usedSlots int,
	wearingGold bool,
) [nnInvFeatDim]float32 {
	var f [nnInvFeatDim]float32
	n := sl.Name
	switch {
	case isIrreplaceableRareItem(n):
		f[0] = 1
	case isBestTool:
		f[1] = 1
	case proto.ItemHasTag(n, proto.ItemTagPickaxe|proto.ItemTagAxe|proto.ItemTagShovel|proto.ItemTagHoe|proto.ItemTagSword|proto.ItemTagSpear):
		f[2] = 1
	case isGoldArmorItem(n):
		f[3] = 1
	case proto.ItemHasTag(n, proto.ItemTagHeadArmor|proto.ItemTagChestArmor|proto.ItemTagLegArmor|proto.ItemTagFootArmor):
		f[4] = 1
	case foodPriority(n) >= 10:
		f[5] = 1
	case isWoodMaterial(n):
		f[6] = 1
	case isValuableOreOrIngot(n):
		f[7] = 1
	case n == "cobblestone":
		f[8] = 1
	case isBulkTerrainBlock(n):
		f[9] = 1
	case n == "torch" || n == "soul_torch" || isEssentialUtilityItem(n):
		f[10] = 1
	case isLowValueClutter(n):
		f[11] = 1
	}
	f[12] = clampF32(float32(stackRank)/4.0, 0, 1)
	if sl.Enchanted {
		f[13] = 1
	}
	durRatio := float32(1.0)
	if p, ok := proto.ItemProps(n); ok && p.MaxDamage > 0 {
		durRatio = clampF32(float32(p.MaxDamage-sl.Damage)/float32(p.MaxDamage), 0, 1)
	}
	f[14] = durRatio
	f[15] = clampF32(float32(sl.Count)/64.0, 0, 1)
	if dim == "the_nether" {
		f[16] = 1
	}
	if activeGoal == "bridge" {
		f[17] = 1
	}
	f[18] = clampF32(float32(usedSlots)/36.0, 0, 1)
	if wearingGold {
		f[19] = 1
	}
	return f
}

// RLTraceEntry is one compact real-world survival decision transition logged into telemetry.db.
type RLTraceEntry struct {
	TS     int64
	Dim    string
	Obs    [nnGoalObsDim]float32
	Action string
	Reward float32
}

// SnapshotBrainExpertObs captures the PRE-action observation vector s_t before tool execution
// so expert imitation traces pair (s_t, a_t) causally instead of leaking post-action state s_{t+1}.
func (tb *Toolbox) SnapshotBrainExpertObs(toolName, rawArgs string) ([nnGoalObsDim]float32, string, string, bool) {
	var zero [nnGoalObsDim]float32
	if tb == nil || tb.World == nil {
		return zero, "", "", false
	}
	var args map[string]any
	_ = json.Unmarshal([]byte(rawArgs), &args)
	strArg := func(k string) string {
		if v, exists := args[k]; exists {
			if s, ok := v.(string); ok {
				return strings.ToLower(strings.TrimSpace(s))
			}
		}
		return ""
	}

	dim := tb.World.DimName()
	mapped := ""
	switch toolName {
	case "use":
		act := strArg("action")
		item := strArg("item")
		switch act {
		case "eat":
			mapped = "eat"
		case "craft":
			if strings.Contains(item, "pickaxe") || strings.Contains(item, "axe") ||
				strings.Contains(item, "sword") || strings.Contains(item, "shovel") ||
				strings.Contains(item, "hoe") ||
				item == "crafting_table" || item == "furnace" {
				mapped = "craft_tool"
			} else if item == "bread" {
				mapped = "farm"
			}
		case "smelt":
			if strings.Contains(item, "iron") || strings.Contains(item, "gold") || strings.Contains(item, "copper") {
				mapped = "smelt_iron"
			}
		case "chest":
			op := strArg("chest_op")
			if op == "" {
				op = strArg("op")
			}
			if op == "put" || op == "store" || op == "deposit" {
				mapped = "stash"
			}
		case "interact":
			if item == "bone_meal" || strings.HasSuffix(item, "_hoe") || strings.HasSuffix(item, "_seeds") {
				mapped = "farm"
			}
		case "drop":
			mapped = "drop_clutter"
		case "attack":
			mapped = "hunt"
		}
	case "place":
		item := strArg("item")
		if strings.HasSuffix(item, "_seeds") || item == "carrot" || item == "potato" {
			mapped = "farm"
		}
	case "dig":
		if strings.Contains(rawArgs, "ore") || strings.Contains(rawArgs, "debris") || strings.Contains(rawArgs, "quartz") {
			mapped = "gather_ore"
		} else if strings.Contains(rawArgs, "log") || strings.Contains(rawArgs, "stem") {
			mapped = "gather_wood"
		} else if strings.Contains(rawArgs, "wheat") || strings.Contains(rawArgs, "carrots") || strings.Contains(rawArgs, "potatoes") || strings.Contains(rawArgs, "beetroots") {
			mapped = "farm"
		}
	case "build":
		switch strArg("shape") {
		case "repair", "maintain":
			mapped = "repair_structure"
		case "stairs", "stair":
			mapped = "build_stairs"
		case "farm":
			mapped = "farm"
		}
	case "go":
		switch strArg("mode") {
		case "pickup":
			mapped = "pickup_drop"
		case "explore", "wander", "search":
			mapped = "explore"
		default:
			if dim == "the_end" || dim == "the_nether" {
				mapped = "expedition_advance"
			}
		}
	case "task":
		switch strArg("kind") {
		case "gather":
			tgt := strArg("target")
			if strings.Contains(tgt, "log") || strings.Contains(tgt, "stem") || strings.Contains(tgt, "wood") {
				mapped = "gather_wood"
			} else {
				mapped = "gather_ore"
			}
		case "mine":
			mapped = "gather_ore"
		case "farm":
			mapped = "farm"
		case "stash":
			mapped = "stash"
		case "hunt":
			mapped = "hunt"
		case "bridge":
			mapped = "bridge_gap"
		case "stair", "stairs":
			mapped = "build_stairs"
		case "explore":
			mapped = "explore"
		}
	}
	if mapped == "" {
		return zero, "", "", false
	}

	px, py, pz := tb.World.Pos()
	bp := motion.BlockPos{X: int(math.Floor(px)), Y: int(math.Floor(py)), Z: int(math.Floor(pz))}
	tb.World.Mu.RLock()
	hp := tb.World.Health
	food := float32(tb.World.Food)
	sat := tb.World.Saturation
	dayTime := tb.World.DayTime
	invSlots := tb.World.Inv
	tb.World.Mu.RUnlock()

	isOverworld := dim == "" || dim == "overworld"
	invMap := tb.World.InvSummary()
	usedSlots := tb.InventoryUsedSlots()
	underground, _ := motion.IsUnderground(tb.World, bp)
	isNight := isOverworld && ((dayTime%24000+24000)%24000) >= 12500 && ((dayTime%24000+24000)%24000) <= 23000
	lowestWeight := 100.0
	for _, sc := range ScoreInventorySlots(invSlots) {
		if sc.CarryUtility < lowestWeight {
			lowestWeight = sc.CarryUtility
		}
	}
	supply := tb.ProbeWorldSupply()
	hasChest := false
	if tb.WorldMem != nil {
		if poi, found := tb.WorldMem.FindNearest(dim, px, py, pz, "chest", "", 36); found && !tb.IsChestFullRecently(poi.Pos) {
			dyChest := poi.Pos[1] - bp.Y
			if dyChest < 0 {
				dyChest = -dyChest
			}
			if dyChest <= 6 && (dim != "the_nether" || poi.AccessCount > 0) {
				hasChest = true
			}
		}
	}
	_, hasDrop := tb.findNearbySafeDrop(7.0)
	hasAnimal := false
	if isOverworld {
		_, _, hasAnimal = tb.findNearestFoodAnimal(32)
	}
	hasCrop := isOverworld && !underground && tb.hasNearbyMatureCrop(bp, 12)
	hostileDist := 40.0
	if nh := tb.findNearestHostile(40, ""); nh != nil {
		hostileDist = dist3(px, py, pz, nh.X, nh.Y, nh.Z)
	}

	obs := ExtractGoalFeatures(
		dim, hp, food, sat, bp, underground, isNight,
		invSlots, invMap, usedSlots, lowestWeight,
		supply.HasNearbyTable, supply.HasNearbyFurnace, hasChest, hasDrop, hasAnimal,
		hasCrop, supply.NearIronDist > 0 || supply.NearCoalDist > 0, supply.NearWoodDist > 0,
		hostileDist,
		tb.probeGoalExtraFeatures(bp, tb.resolveAutoFocus("")),
	)
	return obs, mapped, dim, true
}

var planCoordRe = regexp.MustCompile(`\[\s*(-?\d+)\s*,\s*(-?\d+)\s*,\s*(-?\d+)\s*\]`)

// parsePlanTargetCoords extracts an explicit [x, y, z] coordinate from the active todo or strategy hint.
func (tb *Toolbox) parsePlanTargetCoords() ([3]int, bool) {
	if tb == nil {
		return [3]int{}, false
	}
	texts := []string{tb.activeTodoText()}
	if tb.PlanHint != nil {
		texts = append(texts, tb.PlanHint())
	}
	for _, txt := range texts {
		m := planCoordRe.FindStringSubmatch(txt)
		if len(m) == 4 {
			x, e1 := strconv.Atoi(m[1])
			y, e2 := strconv.Atoi(m[2])
			z, e3 := strconv.Atoi(m[3])
			if e1 == nil && e2 == nil && e3 == nil {
				return [3]int{x, y, z}, true
			}
		}
	}
	return [3]int{}, false
}

// hasChasmAhead probes 1..4 blocks ahead along the bot's heading (or toward the plan target) for a
// >=4-block drop, End void chasm, or lava gap requiring bridging.
func (tb *Toolbox) hasChasmAhead(bp motion.BlockPos) bool {
	if tb == nil || tb.World == nil {
		return false
	}
	tb.World.Mu.RLock()
	yaw := tb.World.Yaw
	tb.World.Mu.RUnlock()
	dx, dz, _ := parseCardinalDir("", yaw)
	if tgt, ok := tb.parsePlanTargetCoords(); ok {
		ddx, ddz := tgt[0]-bp.X, tgt[2]-bp.Z
		if math.Hypot(float64(ddx), float64(ddz)) >= 3 {
			if absIntLocal(ddx) >= absIntLocal(ddz) {
				if ddx > 0 {
					dx, dz = 1, 0
				} else {
					dx, dz = -1, 0
				}
			} else {
				if ddz > 0 {
					dx, dz = 0, 1
				} else {
					dx, dz = 0, -1
				}
			}
		}
	}
	for s := 1; s <= 4; s++ {
		nx, nz := bp.X+dx*s, bp.Z+dz*s
		if !tb.World.HasChunkAt(nx, nz) {
			break
		}
		lethal := true
		for d := 0; d <= 4; d++ {
			blk := tb.World.GetBlockName(nx, bp.Y-d, nz)
			if blk == "lava" {
				return true
			}
			if blk == "water" || world.IsClimbable(blk) || (blk != "" && !world.IsPassable(blk)) {
				lethal = false
				break
			}
		}
		if lethal {
			return true
		}
	}
	return false
}

func absIntLocal(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// probeGoalExtraFeatures computes the 4 spatial/plan awareness dimensions (obs[32..35]) for MOOW v2.
func (tb *Toolbox) probeGoalExtraFeatures(bp motion.BlockPos, focus string) GoalExtraFeatures {
	var ex GoalExtraFeatures
	if tb == nil || tb.World == nil {
		return ex
	}
	dim := tb.World.DimName()
	if dim == "" {
		dim = "overworld"
	}
	if st, ok := tb.distToNearestDamaged(dim); ok && st.Total > 0 {
		ex.StructMissingFrac = clampF32(float32(st.Missing)/float32(max(8, st.Total)), 0, 1)
	}
	ex.HasChasmOrVoidGap = tb.hasChasmAhead(bp)
	if tgt, ok := tb.parsePlanTargetCoords(); ok {
		dy := tgt[1] - bp.Y
		ex.ElevationDeltaNorm = clampF32(float32(dy)/24.0, -1, 1)
	}
	ex.ExpeditionActive = focus == "expedition" || focus == "bridge" || focus == "climb" || dim == "the_end" || dim == "the_nether"
	return ex
}

// EmitBrainExpertTrace writes a previously snapshotted pre-action expert transition into telemetry.db.
func (tb *Toolbox) EmitBrainExpertTrace(dim string, preObs [nnGoalObsDim]float32, mappedAction string, ok bool, durMs int64) {
	if mappedAction == "" {
		return
	}
	var reward float32 = 1.5
	if !ok {
		reward = -0.8
	}
	telemetry.EmitRLTrace("brain_expert", dim, preObs, mappedAction, reward, ok, durMs)
}
