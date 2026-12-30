package policy

import (
	"encoding/json"
	"strings"
	"sync/atomic"
)

// Config centralizes all tunable AI strategy thresholds, weights, and guardrails across the
// three-brain architecture (Cerebellum / Fast Brain / Slow Brain). It is hot-reloaded from
// config.json ("policy" section) or Admin API without restarting or dropping the MC connection.
type Config struct {
	Planner   PlannerPolicy   `json:"planner"`
	Brain     BrainPolicy     `json:"brain"`
	Reflex    ReflexPolicy    `json:"reflex"`
	Goal      GoalPolicy      `json:"goal"`
	Inventory InventoryPolicy `json:"inventory"`
	Chat      ChatPolicy      `json:"chat"`
}

type PlannerPolicy struct {
	IntervalMin          int     `json:"interval_min"`
	EventCoalesceSec     int     `json:"event_coalesce_sec"`
	ResetCooldownMin     int     `json:"reset_cooldown_min"`
	DiagWindowMin        int     `json:"diag_window_min"`
	MaxTokens            int     `json:"max_tokens"`
	DefaultEffort        string  `json:"default_effort"`
	AnomalyDeaths        int     `json:"anomaly_deaths"`
	AnomalyPathFails     int     `json:"anomaly_path_fails"`
	AnomalyObsMinTurns   int     `json:"anomaly_obs_min_turns"`
	AnomalyObsRatio      float64 `json:"anomaly_obs_ratio"`
	AnomalySameToolFails int     `json:"anomaly_same_tool_fails"`
}

type BrainPolicy struct {
	CompactTriggerRatio   float64 `json:"compact_trigger_ratio"`
	CompactMaxTokens      int     `json:"compact_max_tokens"`
	MaxHistoryMsgs        int     `json:"max_history_msgs"`
	BatchFoldInterval     int     `json:"batch_fold_interval"`
	HardMaskObserveStreak int     `json:"hard_mask_observe_streak"`
	StepMaxTokens         int     `json:"step_max_tokens"`
}

type ReflexPolicy struct {
	EatFoodThreshold   int32   `json:"eat_food_threshold"`
	EatHealHPThreshold float32 `json:"eat_heal_hp_threshold"`
	EatCooldownSec     int     `json:"eat_cooldown_sec"`
	MaintenanceSec     int     `json:"maintenance_sec"`
	RetreatCriticalHP  float32 `json:"retreat_critical_hp"`
	CounterMinHP       float32 `json:"counter_min_hp"`
	RetreatMultiMobHP  float32 `json:"retreat_multi_mob_hp"`
}

type GoalPolicy struct {
	MomentumMultiplier    float64 `json:"momentum_multiplier"`
	FailureDecayBase      float64 `json:"failure_decay_base"`
	EatFoodTrigger        int32   `json:"eat_food_trigger"`
	InvPressureStartSlots int     `json:"inv_pressure_start_slots"`
	InvPressureMidSlots   float64 `json:"inv_pressure_mid_slots"`
	InvExpandMinSlots     int     `json:"inv_expand_min_slots"`
	InvDiscardMinSlots    int     `json:"inv_discard_min_slots"`
	TrashWeightCutoff     float64 `json:"trash_weight_cutoff"`
	UndergroundEscapeMaxY int     `json:"underground_escape_max_y"`
	FoodDeficitTarget     int     `json:"food_deficit_target"`
	WoodTargetLogs        int     `json:"wood_target_logs"`
	IronTargetCount       int     `json:"iron_target_count"`
	CoalTargetCount       int     `json:"coal_target_count"`
	ExploreEpsilon        float64 `json:"explore_epsilon"`
	NNMinProb             float64 `json:"nn_min_prob"`
	GatherExploreHops     int     `json:"gather_explore_hops"`
	HuntExploreHops       int     `json:"hunt_explore_hops"`
}

type InventoryPolicy struct {
	CompressMinCount     int                `json:"compress_min_count"`
	CompressReserveCount int                `json:"compress_reserve_count"`
	KeepCarryThreshold   float64            `json:"keep_carry_threshold"`
	HighAssetThreshold   float64            `json:"high_asset_threshold"`
	LowAssetThreshold    float64            `json:"low_asset_threshold"`
	NeuralBlendWeight    float64            `json:"neural_blend_weight"`
	ItemValueOverrides   map[string]float64 `json:"item_value_overrides,omitempty"`
}

type ChatPolicy struct {
	PeerWakeCooldownSec     int      `json:"peer_wake_cooldown_sec"`
	PlayerWakeCooldownSec   int      `json:"player_wake_cooldown_sec"`
	OutboundChatCooldownSec int      `json:"outbound_chat_cooldown_sec"`
	UrgentKeywords          []string `json:"urgent_keywords"`
}

var current atomic.Pointer[Config]

func init() {
	d := Default()
	current.Store(&d)
}

// Default returns the validated baseline policy configuration.
func Default() Config {
	return Config{
		Planner: PlannerPolicy{
			IntervalMin:          8,
			EventCoalesceSec:     20,
			ResetCooldownMin:     15,
			DiagWindowMin:        8,
			MaxTokens:            16384,
			DefaultEffort:        "medium",
			AnomalyDeaths:        2,
			AnomalyPathFails:     6,
			AnomalyObsMinTurns:   12,
			AnomalyObsRatio:      0.55,
			AnomalySameToolFails: 10,
		},
		Brain: BrainPolicy{
			CompactTriggerRatio:   0.80,
			CompactMaxTokens:      1200,
			MaxHistoryMsgs:        140,
			BatchFoldInterval:     16,
			HardMaskObserveStreak: 2,
			StepMaxTokens:         8192,
		},
		Reflex: ReflexPolicy{
			EatFoodThreshold:   14,
			EatHealHPThreshold: 15,
			EatCooldownSec:     8,
			MaintenanceSec:     25,
			RetreatCriticalHP:  3.5,
			CounterMinHP:       4.0,
			RetreatMultiMobHP:  10.0,
		},
		Goal: GoalPolicy{
			MomentumMultiplier:    1.18,
			FailureDecayBase:      0.45,
			EatFoodTrigger:        14,
			InvPressureStartSlots: 28,
			InvPressureMidSlots:   31.0,
			InvExpandMinSlots:     30,
			InvDiscardMinSlots:    34,
			TrashWeightCutoff:     12.0,
			UndergroundEscapeMaxY: 58,
			FoodDeficitTarget:     6,
			WoodTargetLogs:        16,
			IronTargetCount:       16,
			CoalTargetCount:       20,
			ExploreEpsilon:        0.08,
			NNMinProb:             0.28,
			GatherExploreHops:     2,
			HuntExploreHops:       3,
		},
		Inventory: InventoryPolicy{
			CompressMinCount:     18,
			CompressReserveCount: 9,
			KeepCarryThreshold:   45.0,
			HighAssetThreshold:   35.0,
			LowAssetThreshold:    15.0,
			NeuralBlendWeight:    0.70,
		},
		Chat: ChatPolicy{
			PeerWakeCooldownSec:     60,
			PlayerWakeCooldownSec:   45,
			OutboundChatCooldownSec: 60,
			UrgentKeywords:          []string{"⚠️", "SOS", "sos", "救命", "快撤", "别下去", "封口", "封死", "紧急", "围死", "着火", "快跑", "小心背后"},
		},
	}
}

// Get returns the active lock-free policy snapshot.
func Get() *Config {
	p := current.Load()
	if p == nil {
		d := Default()
		return &d
	}
	return p
}

// Set clamps and atomically installs a new active policy configuration.
func Set(c Config) Config {
	c = Clamp(c)
	cp := c
	current.Store(&cp)
	return cp
}

// MergeJSON overlays a partial JSON object onto Default(), allowing config.json
// to override only the fields the user cares about without zeroing other fields.
func MergeJSON(raw []byte) (Config, error) {
	cfg := Default()
	if len(strings.TrimSpace(string(raw))) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return cfg, nil
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Default(), err
	}
	return Clamp(cfg), nil
}

// Clamp enforces safe operational bounds so malformed config edits never brick the agent.
func Clamp(c Config) Config {
	d := Default()
	if c.Planner.IntervalMin < 1 {
		c.Planner.IntervalMin = d.Planner.IntervalMin
	}
	if c.Planner.EventCoalesceSec < 5 {
		c.Planner.EventCoalesceSec = d.Planner.EventCoalesceSec
	}
	if c.Planner.ResetCooldownMin < 1 {
		c.Planner.ResetCooldownMin = d.Planner.ResetCooldownMin
	}
	if c.Planner.DiagWindowMin < 1 {
		c.Planner.DiagWindowMin = d.Planner.DiagWindowMin
	}
	if c.Planner.MaxTokens < 1024 {
		c.Planner.MaxTokens = d.Planner.MaxTokens
	}
	if strings.TrimSpace(c.Planner.DefaultEffort) == "" {
		c.Planner.DefaultEffort = d.Planner.DefaultEffort
	}
	if c.Planner.AnomalyDeaths < 1 {
		c.Planner.AnomalyDeaths = d.Planner.AnomalyDeaths
	}
	if c.Planner.AnomalyPathFails < 2 {
		c.Planner.AnomalyPathFails = d.Planner.AnomalyPathFails
	}
	if c.Planner.AnomalyObsMinTurns < 4 {
		c.Planner.AnomalyObsMinTurns = d.Planner.AnomalyObsMinTurns
	}
	if c.Planner.AnomalyObsRatio <= 0 || c.Planner.AnomalyObsRatio > 1 {
		c.Planner.AnomalyObsRatio = d.Planner.AnomalyObsRatio
	}
	if c.Planner.AnomalySameToolFails < 3 {
		c.Planner.AnomalySameToolFails = d.Planner.AnomalySameToolFails
	}

	if c.Brain.CompactTriggerRatio < 0.4 || c.Brain.CompactTriggerRatio > 0.95 {
		c.Brain.CompactTriggerRatio = d.Brain.CompactTriggerRatio
	}
	if c.Brain.CompactMaxTokens < 300 {
		c.Brain.CompactMaxTokens = d.Brain.CompactMaxTokens
	}
	if c.Brain.MaxHistoryMsgs < 20 {
		c.Brain.MaxHistoryMsgs = d.Brain.MaxHistoryMsgs
	}
	if c.Brain.BatchFoldInterval < 4 {
		c.Brain.BatchFoldInterval = d.Brain.BatchFoldInterval
	}
	if c.Brain.HardMaskObserveStreak < 1 {
		c.Brain.HardMaskObserveStreak = d.Brain.HardMaskObserveStreak
	}
	if c.Brain.StepMaxTokens < 1024 {
		c.Brain.StepMaxTokens = d.Brain.StepMaxTokens
	}

	if c.Reflex.EatFoodThreshold < 1 || c.Reflex.EatFoodThreshold > 19 {
		c.Reflex.EatFoodThreshold = d.Reflex.EatFoodThreshold
	}
	if c.Reflex.EatHealHPThreshold < 1 || c.Reflex.EatHealHPThreshold > 20 {
		c.Reflex.EatHealHPThreshold = d.Reflex.EatHealHPThreshold
	}
	if c.Reflex.EatCooldownSec < 1 {
		c.Reflex.EatCooldownSec = d.Reflex.EatCooldownSec
	}
	if c.Reflex.MaintenanceSec < 5 {
		c.Reflex.MaintenanceSec = d.Reflex.MaintenanceSec
	}
	if c.Reflex.RetreatCriticalHP < 1 || c.Reflex.RetreatCriticalHP > 16 {
		c.Reflex.RetreatCriticalHP = d.Reflex.RetreatCriticalHP
	}
	if c.Reflex.CounterMinHP < 1 || c.Reflex.CounterMinHP > 18 {
		c.Reflex.CounterMinHP = d.Reflex.CounterMinHP
	}
	if c.Reflex.RetreatMultiMobHP < 2 || c.Reflex.RetreatMultiMobHP > 18 {
		c.Reflex.RetreatMultiMobHP = d.Reflex.RetreatMultiMobHP
	}

	if c.Goal.MomentumMultiplier < 1.0 || c.Goal.MomentumMultiplier > 2.0 {
		c.Goal.MomentumMultiplier = d.Goal.MomentumMultiplier
	}
	if c.Goal.FailureDecayBase <= 0 || c.Goal.FailureDecayBase >= 1.0 {
		c.Goal.FailureDecayBase = d.Goal.FailureDecayBase
	}
	if c.Goal.EatFoodTrigger < 1 || c.Goal.EatFoodTrigger > 19 {
		c.Goal.EatFoodTrigger = d.Goal.EatFoodTrigger
	}
	if c.Goal.InvPressureStartSlots < 10 || c.Goal.InvPressureStartSlots > 35 {
		c.Goal.InvPressureStartSlots = d.Goal.InvPressureStartSlots
	}
	if c.Goal.InvPressureMidSlots < 10 || c.Goal.InvPressureMidSlots > 36 {
		c.Goal.InvPressureMidSlots = d.Goal.InvPressureMidSlots
	}
	if c.Goal.InvExpandMinSlots < 10 || c.Goal.InvExpandMinSlots > 36 {
		c.Goal.InvExpandMinSlots = d.Goal.InvExpandMinSlots
	}
	if c.Goal.InvDiscardMinSlots < 10 || c.Goal.InvDiscardMinSlots > 36 {
		c.Goal.InvDiscardMinSlots = d.Goal.InvDiscardMinSlots
	}
	if c.Goal.TrashWeightCutoff < 0 || c.Goal.TrashWeightCutoff > 50 {
		c.Goal.TrashWeightCutoff = d.Goal.TrashWeightCutoff
	}
	if c.Goal.FoodDeficitTarget < 1 {
		c.Goal.FoodDeficitTarget = d.Goal.FoodDeficitTarget
	}
	if c.Goal.WoodTargetLogs < 1 {
		c.Goal.WoodTargetLogs = d.Goal.WoodTargetLogs
	}
	if c.Goal.IronTargetCount < 1 {
		c.Goal.IronTargetCount = d.Goal.IronTargetCount
	}
	if c.Goal.CoalTargetCount < 1 {
		c.Goal.CoalTargetCount = d.Goal.CoalTargetCount
	}
	if c.Goal.ExploreEpsilon < 0 || c.Goal.ExploreEpsilon > 0.5 {
		c.Goal.ExploreEpsilon = d.Goal.ExploreEpsilon
	}
	if c.Goal.NNMinProb < 0 || c.Goal.NNMinProb > 1.0 {
		c.Goal.NNMinProb = d.Goal.NNMinProb
	}
	if c.Goal.GatherExploreHops < 0 || c.Goal.GatherExploreHops > 8 {
		c.Goal.GatherExploreHops = d.Goal.GatherExploreHops
	}
	if c.Goal.HuntExploreHops < 0 || c.Goal.HuntExploreHops > 8 {
		c.Goal.HuntExploreHops = d.Goal.HuntExploreHops
	}

	if c.Inventory.CompressMinCount < 9 {
		c.Inventory.CompressMinCount = d.Inventory.CompressMinCount
	}
	if c.Inventory.CompressReserveCount < 0 {
		c.Inventory.CompressReserveCount = d.Inventory.CompressReserveCount
	}
	if c.Inventory.KeepCarryThreshold <= 0 || c.Inventory.KeepCarryThreshold > 100 {
		c.Inventory.KeepCarryThreshold = d.Inventory.KeepCarryThreshold
	}
	if c.Inventory.HighAssetThreshold <= 0 || c.Inventory.HighAssetThreshold > 100 {
		c.Inventory.HighAssetThreshold = d.Inventory.HighAssetThreshold
	}
	if c.Inventory.LowAssetThreshold <= 0 || c.Inventory.LowAssetThreshold > 100 {
		c.Inventory.LowAssetThreshold = d.Inventory.LowAssetThreshold
	}
	if c.Inventory.NeuralBlendWeight < 0 || c.Inventory.NeuralBlendWeight > 1.0 {
		c.Inventory.NeuralBlendWeight = d.Inventory.NeuralBlendWeight
	}
	if len(c.Inventory.ItemValueOverrides) > 0 {
		norm := make(map[string]float64, len(c.Inventory.ItemValueOverrides))
		for k, v := range c.Inventory.ItemValueOverrides {
			nk := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(k)), "minecraft:")
			if nk == "" {
				continue
			}
			if v < 0 {
				v = 0
			} else if v > 100 {
				v = 100
			}
			norm[nk] = v
		}
		c.Inventory.ItemValueOverrides = norm
	}

	if c.Chat.PeerWakeCooldownSec < 0 {
		c.Chat.PeerWakeCooldownSec = d.Chat.PeerWakeCooldownSec
	}
	if c.Chat.PlayerWakeCooldownSec < 0 {
		c.Chat.PlayerWakeCooldownSec = d.Chat.PlayerWakeCooldownSec
	}
	if c.Chat.OutboundChatCooldownSec < 0 {
		c.Chat.OutboundChatCooldownSec = d.Chat.OutboundChatCooldownSec
	}
	if len(c.Chat.UrgentKeywords) == 0 {
		c.Chat.UrgentKeywords = append([]string(nil), d.Chat.UrgentKeywords...)
	}
	return c
}
