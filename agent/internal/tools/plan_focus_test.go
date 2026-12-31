package tools

import "testing"

func TestClassifyPlanFocusAndAlignmentV2(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{"前往末地城 [-256, 93, -1174] 击杀潜影贝拿鞘翅", "expedition"},
		{"跨虚空搭桥过海峡", "bridge"},
		{"在塔内向上搭阶梯登顶", "climb"},
		{"收割小麦并补种农田", "farm"},
		{"修补受损的房屋屋顶", "build"},
		{"把杂物整理存箱", "base"},
	}
	for _, tc := range cases {
		if got := classifyPlanFocus(tc.text); got != tc.want {
			t.Errorf("classifyPlanFocus(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}

	if !planAlignedGoal("expedition", CruiseGoalCandidate{Kind: "expedition_advance"}) {
		t.Fatal("expedition_advance must align with expedition focus")
	}
	if !planAlignedGoal("expedition", CruiseGoalCandidate{Kind: "bridge_gap"}) {
		t.Fatal("bridge_gap must align with expedition focus")
	}
	if !planAlignedGoal("expedition", CruiseGoalCandidate{Kind: "build_stairs"}) {
		t.Fatal("build_stairs must align with expedition focus")
	}
	if planAlignedGoal("expedition", CruiseGoalCandidate{Kind: "explore"}) {
		t.Fatal("random explore must NOT run during committed expedition focus")
	}
	if !planAlignedGoal("build", CruiseGoalCandidate{Kind: "repair_structure"}) {
		t.Fatal("repair_structure must align with build focus")
	}
}
