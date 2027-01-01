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
	{"expedition", []string{"末地", "末地城", "外岛", "鞘翅", "潜影", "末影龙", "下界", "堡垒", "烈焰", "要塞", "折跃门", "远征", "遗迹", "试炼密室", "end_city", "elytra", "shulker", "fortress", "stronghold", "expedition", "bastion"}},
	{"bridge", []string{"搭桥", "铺桥", "架桥", "跨海", "虚空桥", "过峡谷", "铺路", "bridge"}},
	{"climb", []string{"搭梯", "阶梯", "修梯", "爬塔", "登顶", "上塔", "上楼", "stair", "climb", "tower"}},
	{"farm", []string{"农田", "耕地", "耕", "种植", "播种", "小麦", "骨粉", "收割", "作物", "面包", "farm", "wheat", "crop", "seed", "harvest"}},
	{"mine", []string{"挖矿", "矿", "铁", "煤", "钻石", "掘进", "矿道", "下矿", "mine", "ore", "iron", "coal", "diamond"}},
	{"wood", []string{"砍树", "木头", "原木", "伐木", "木材", "log", "wood", "tree"}},
	{"hunt", []string{"狩猎", "猎", "肉", "动物", "hunt", "meat"}},
	{"build", []string{"建造", "盖房", "房子", "房屋", "搭建", "屋顶", "地基", "维修", "修补", "build", "house", "shelter", "repair"}},
	{"base", []string{"存", "箱", "整理", "背包", "压缩", "stash", "chest", "inventory", "storage"}},
}

// classifyPlanFocus maps free-form plan text to a focus ("" when nothing recognisable). Highest keyword count
// wins; ties resolve by declaration order.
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
	case "expedition", "bridge", "climb", "farm", "mine", "wood", "hunt", "build", "base":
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
		hint := strings.ToLower(strings.TrimSpace(tb.PlanHint()))
		// Slow brain may provide an explicit focus token directly (LLM decision, no keyword mapping).
		if hint == "survival" || isPlanFocus(hint) {
			return hint
		}
		if f := classifyPlanFocus(hint); f != "" {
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
	case "repair_structure":
		return focus == "build" || focus == "base" || focus == "farm"
	case "bridge_gap":
		return focus == "bridge" || focus == "expedition"
	case "build_stairs":
		return focus == "climb" || focus == "expedition" || focus == "build" || focus == "mine"
	case "expedition_advance":
		return focus == "expedition" || focus == "bridge" || focus == "climb"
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
