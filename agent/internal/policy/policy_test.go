package policy

import "testing"

func TestMergeJSONPreservesDefaultsAndAppliesOverrides(t *testing.T) {
	raw := []byte(`{
		"planner": {"anomaly_deaths": 4, "interval_min": 5},
		"goal": {"explore_epsilon": 0.0, "hunt_explore_hops": 4},
		"inventory": {"item_value_overrides": {"minecraft:Cobblestone": 42.5}},
		"chat": {"urgent_keywords": ["SOS", "help"]}
	}`)
	cfg, err := MergeJSON(raw)
	if err != nil {
		t.Fatalf("MergeJSON failed: %v", err)
	}
	if cfg.Planner.AnomalyDeaths != 4 || cfg.Planner.IntervalMin != 5 {
		t.Fatalf("planner override not applied: %+v", cfg.Planner)
	}
	if cfg.Planner.ResetCooldownMin != Default().Planner.ResetCooldownMin {
		t.Fatalf("omitted planner field should keep default, got %d", cfg.Planner.ResetCooldownMin)
	}
	if cfg.Goal.ExploreEpsilon != 0.0 {
		t.Fatalf("explicit 0.0 explore_epsilon should be respected, got %v", cfg.Goal.ExploreEpsilon)
	}
	if cfg.Goal.HuntExploreHops != 4 {
		t.Fatalf("hunt_explore_hops override not applied: %d", cfg.Goal.HuntExploreHops)
	}
	if cfg.Inventory.ItemValueOverrides["cobblestone"] != 42.5 {
		t.Fatalf("normalized item_value_overrides failed: %+v", cfg.Inventory.ItemValueOverrides)
	}
	if len(cfg.Chat.UrgentKeywords) != 2 || cfg.Chat.UrgentKeywords[1] != "help" {
		t.Fatalf("urgent_keywords override failed: %+v", cfg.Chat.UrgentKeywords)
	}

	prev := *Get()
	defer Set(prev)
	Set(cfg)
	if Get().Planner.AnomalyDeaths != 4 {
		t.Fatalf("atomic Set/Get failed")
	}
}
