package tools

import "testing"

func TestGeneratedVanillaRecipes(t *testing.T) {
	if len(survivalRecipes) < 1000 {
		t.Fatalf("expected >= 1000 generated vanilla recipes, got %d", len(survivalRecipes))
	}

	cases := []struct {
		item   string
		inv    map[string]int
		times  int
		expect map[string]int
	}{
		{"blaze_powder", map[string]int{"blaze_rod": 6}, 6, map[string]int{"blaze_rod": 6}},
		{"ender_eye", map[string]int{"ender_pearl": 12, "blaze_powder": 12}, 12, map[string]int{"ender_pearl": 12, "blaze_powder": 12}},
		{"torch", map[string]int{"charcoal": 2, "stick": 2}, 2, map[string]int{"charcoal": 2, "stick": 2}},
		{"composter", map[string]int{"spruce_slab": 7}, 1, map[string]int{"spruce_slab": 7}},
		{"chest", map[string]int{"cherry_planks": 8}, 1, map[string]int{"cherry_planks": 8}},
	}
	for _, tc := range cases {
		cands := findMatchingRecipes(tc.item)
		if len(cands) == 0 {
			t.Fatalf("recipe %q not found in generated survivalRecipes", tc.item)
		}
		plan, errMsg := resolveCraftPlan(tc.inv, cands[0], tc.times)
		if errMsg != "" {
			t.Fatalf("resolveCraftPlan(%q) failed: %s", tc.item, errMsg)
		}
		for k, want := range tc.expect {
			if plan[k] != want {
				t.Fatalf("recipe %q: consume[%s]=%d, want %d", tc.item, k, plan[k], want)
			}
		}
	}
}
