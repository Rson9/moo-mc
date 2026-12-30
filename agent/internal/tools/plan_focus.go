package tools

import "strings"

// Plan coherence for the local cerebellum ("auto" cruise).
//
// The autonomous cruise used to run a plan-agnostic loop (generic iron/coal/log gathering and wandering), which
// is incoherent whenever the committed plan is something else (farming, base upkeep, building, ...). The cruise now
// derives a *plan focus* from the active todo / strategy and only performs actions that serve it: survival upkeep
// (eat, escape, craft tool, smelt, stash, pickup, hunt when hungry) always runs; open-ended gathering/wandering
// only runs when it matches the plan, otherwise the cruise stands by and leaves the plan to the brain.

var planFocusKeywords = []struct {
	focus string
	words []string
}{
	{"farm", []string{"农田", "耕地", "耕", "种植", "播种", "小麦", "骨粉", "收割", "作物", "面包", "farm", "wheat", "crop", "seed", "harvest"}},
	{"mine", []string{"挖矿", "矿", "铁", "煤", "钻石", "掘进", "矿道", "下矿", "mine", "ore", "iron", "coal", "diamond"}},
	{"wood", []string{"砍树", "木头", "原木", "伐木", "木材", "log", "wood", "tree"}},
	{"hunt", []string{"狩猎", "猎", "肉", "动物", "hunt", "meat"}},
	{"build", []string{"建造", "盖房", "房子", "房屋", "搭建", "屋顶", "地基", "build", "house", "shelter"}},
	{"base", []string{"存", "箱", "整理", "背包", "压缩", "stash", "chest", "inventory", "storage"}},
}

// classifyPlanFocus maps free-form plan text to a focus ("" when nothing recognisable). Highest keyword count
// wins; ties resolve by declaration order (farm > mine > wood > hunt > build > base).
func classifyPlanFocus(texts ...string) string {
	joined := strings.ToLower(strings.Join(texts, " "))
	best, bestScore := "", 0
	for _, e := range planFocusKeywords {
		score := 0
		for _, w := range e.words {
			score += strings.Count(joined, w)
		}
		if score > bestScore {
			best, bestScore = e.focus, score
		}
	}
	return best
}

func isPlanFocus(focus string) bool {
	switch focus {
	case "farm", "mine", "wood", "hunt", "build", "base":
		return true
	}
	return false
}

// activeTodoText returns the in-progress todo (else the first pending one).
func (tb *Toolbox) activeTodoText() string {
	if tb == nil || tb.Todos == nil {
		return ""
	}
	items := tb.Todos.List()
	for _, it := range items {
		if it.Status == "in_progress" {
			return it.Text
		}
	}
	for _, it := range items {
		if it.Status == "pending" {
			return it.Text
		}
	}
	return ""
}

// resolveAutoFocus keeps an explicit caller focus, otherwise follows the committed plan.
func (tb *Toolbox) resolveAutoFocus(base string) string {
	if base != "" && base != "survival" {
		return base
	}
	if f := classifyPlanFocus(tb.activeTodoText()); f != "" {
		return f
	}
	if tb != nil && tb.PlanHint != nil {
		if f := classifyPlanFocus(tb.PlanHint()); f != "" {
			return f
		}
	}
	return "survival"
}

// planAllowsGather reports whether open-ended gathering of kind ("ore" | "wood") serves the focus.
func planAllowsGather(focus, kind string) bool {
	if !isPlanFocus(focus) {
		return true
	}
	switch kind {
	case "ore":
		return focus == "mine"
	case "wood":
		return focus == "wood" || focus == "build"
	}
	return false
}

// planAllowsExplore reports whether aimless wandering serves the focus (never when a concrete plan exists).
func planAllowsExplore(focus string) bool { return !isPlanFocus(focus) }

// planAlignedGoal gates the chosen cruise goal: upkeep goals are always aligned, open-ended ones must match.
func planAlignedGoal(focus string, g CruiseGoalCandidate) bool {
	if !isPlanFocus(focus) {
		return true
	}
	switch g.Kind {
	case "explore":
		return planAllowsExplore(focus)
	case "gather":
		t := strings.ToLower(g.Target)
		if strings.Contains(t, "log") || strings.Contains(t, "stem") {
			return planAllowsGather(focus, "wood")
		}
		return planAllowsGather(focus, "ore")
	}
	return true
}

func filterGatherForFocus(focus string, targets []string) []string {
	if !isPlanFocus(focus) {
		return targets
	}
	var out []string
	for _, t := range targets {
		lt := strings.ToLower(t)
		kind := "ore"
		if strings.Contains(lt, "log") || strings.Contains(lt, "stem") {
			kind = "wood"
		}
		if planAllowsGather(focus, kind) {
			out = append(out, t)
		}
	}
	return out
}
