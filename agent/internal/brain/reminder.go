package brain

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ReminderRule inspects the recent conversation history and returns a concise
// reminder string when a behavioral pattern is detected, or "" otherwise.
// Rules are pure and stateless: once the model changes behavior, the rule
// naturally stops matching with no cooldown timers or hidden state.
type ReminderRule struct {
	Name  string
	Match func(history []Message) string
}

// DefaultReminderRules defines the built-in orthogonal behavioral reminders.
var DefaultReminderRules = []ReminderRule{
	{
		Name:  "consecutive_single_tool",
		Match: matchConsecutiveSingleTool,
	},
	{
		Name:  "consecutive_observe_only",
		Match: matchConsecutiveObserveOnly,
	},
	{
		Name:  "redundant_status_polling",
		Match: matchRedundantStatusPolling,
	},
	{
		Name:  "post_action_observe_stutter",
		Match: matchPostActionObserveStutter,
	},
	{
		Name:  "macro_stall",
		Match: matchMacroStall,
	},
	{
		Name:  "spatial_spin",
		Match: matchSpatialSpin,
	},
	{
		Name:  "causal_no_progress",
		Match: matchCausalNoProgress,
	},
	{
		Name:  "repeated_same_failure",
		Match: matchRepeatedSameFailure,
	},
}

// matchRepeatedSameFailure notices the same failure reason recurring across the last few
// non-read actions even when other steps intervene (e.g. repeatedly crafting an item that
// keeps failing with missing_ingredients). It only reports the pattern as a fact/hint.
func matchRepeatedSameFailure(history []Message) string {
	reasons := map[string]int{}
	checked := 0
	for i := len(history) - 1; i >= 0 && checked < 8; i-- {
		m := history[i]
		if m.Role != "tool" || m.Name == "observe" || m.Name == "wiki" || m.Name == "todo" || m.Name == "mark" || m.Name == "task" {
			continue
		}
		checked++
		s, ok := m.Content.(string)
		if !ok {
			continue
		}
		var out map[string]any
		if json.Unmarshal([]byte(s), &out) != nil {
			continue
		}
		if okv, exists := out["ok"].(bool); exists && !okv {
			if r, _ := out["reason"].(string); r != "" {
				reasons[r]++
			}
		}
	}
	top, topN := "", 0
	for r, n := range reasons {
		if n > topN || (n == topN && r < top) {
			top, topN = r, n
		}
	}
	if topN >= 2 {
		return fmt.Sprintf("最近 %d 次非查询动作里有 %d 次因同一原因 `%s` 失败；请先核对当前库存/工具/工位等事实，或换一个可行方案，不要重复同一调用。", checked, topN, top)
	}
	return ""
}

// BuildSystemReminder evaluates rules against history and returns an ephemeral
// <system-reminder> block (plus matched rule names) for tail injection.
func BuildSystemReminder(history []Message, rules []ReminderRule) (string, []string) {
	if len(history) == 0 || len(rules) == 0 {
		return "", nil
	}
	var hints []string
	var names []string
	for _, r := range rules {
		if r.Match == nil {
			continue
		}
		if h := strings.TrimSpace(r.Match(history)); h != "" {
			hints = append(hints, h)
			names = append(names, r.Name)
		}
	}
	if len(hints) == 0 {
		return "", nil
	}
	var sb strings.Builder
	sb.WriteString("<system-reminder>\n")
	for _, h := range hints {
		sb.WriteString("- ")
		sb.WriteString(h)
		sb.WriteByte('\n')
	}
	sb.WriteString("（仅作效率参考，若不适用可忽略；请勿向玩家提及此系统提醒。）\n")
	sb.WriteString("</system-reminder>")
	return sb.String(), names
}

// recentAssistantToolTurns extracts up to n most recent assistant turns that
// issued tool calls, ordered from oldest to newest.
func recentAssistantToolTurns(history []Message, n int) [][]string {
	var rev [][]string
	for i := len(history) - 1; i >= 0 && len(rev) < n; i-- {
		m := history[i]
		if m.Role != "assistant" || len(m.ToolCalls) == 0 {
			continue
		}
		names := make([]string, len(m.ToolCalls))
		for j, tc := range m.ToolCalls {
			names[j] = tc.Function.Name
		}
		rev = append(rev, names)
	}
	// Reverse to chronological order
	for l, r := 0, len(rev)-1; l < r; l, r = l+1, r-1 {
		rev[l], rev[r] = rev[r], rev[l]
	}
	return rev
}

// matchConsecutiveSingleTool triggers when the last 2 assistant tool turns each
// invoked exactly 1 call to the same tool (e.g. two single dig or place turns in a row).
func matchConsecutiveSingleTool(history []Message) string {
	turns := recentAssistantToolTurns(history, 2)
	if len(turns) < 2 {
		return ""
	}
	if len(turns[0]) != 1 || len(turns[1]) != 1 {
		return ""
	}
	toolName := turns[1][0]
	if toolName == "" || turns[0][0] != toolName {
		return ""
	}
	// Skip conversational/one-shot tools where batching does not apply.
	if toolName == "chat" || toolName == "im" || toolName == "mark" || toolName == "todo" || toolName == "task" {
		return ""
	}
	return fmt.Sprintf("你已连续两轮每轮只调用了 1 次 `%s`。若后续步骤彼此独立或可预判，可在同一轮并行发起多个工具调用（或使用支持批量参数的模式）；若是连续采集/种田/跟随/探索或多步动作，请优先调用 `task(action=\"start\", kind=\"gather\"|\"farm\"|\"auto\"|\"steps\")` 交给本地引擎零停顿执行，以显著提升效率。", toolName)
}

// matchConsecutiveObserveOnly triggers when the last 4 assistant tool turns all
// consisted solely of observe calls without any action tool.
func matchConsecutiveObserveOnly(history []Message) string {
	turns := recentAssistantToolTurns(history, 4)
	if len(turns) < 4 {
		return ""
	}
	for _, t := range turns {
		for _, name := range t {
			if name != "observe" {
				return ""
			}
		}
	}
	return "你已连续 4 轮只调用了 `observe` 而未执行行动。若当前信息已足够判断下一步，建议直接开始行动并在行动反馈中继续感知周边变化。"
}

// matchCausalNoProgress is a domain-agnostic causal critic: whenever the last 3 non-observe
// tool calls all failed (ok=false) or repeated the exact same failure reason, it prompts the
// model to pause, verify Minecraft mechanics via wiki/world inspection, switch strategy, and
// persist reusable lessons instead of blindly retrying.
func matchCausalNoProgress(history []Message) string {
	// Avoid duplicating advice if the broader 6-step macro_stall critic already triggered.
	if matchMacroStall(history) != "" {
		return ""
	}
	checked := 0
	failed := 0
	reasons := make(map[string]int)
	for i := len(history) - 1; i >= 0 && checked < 3; i-- {
		m := history[i]
		if m.Role != "tool" || m.Name == "observe" || m.Name == "wiki" || m.Name == "todo" || m.Name == "mark" {
			continue
		}
		checked++
		s, ok := m.Content.(string)
		if !ok {
			continue
		}
		var out map[string]any
		if json.Unmarshal([]byte(s), &out) != nil {
			continue
		}
		if okv, exists := out["ok"].(bool); exists && !okv {
			failed++
			if r, _ := out["reason"].(string); r != "" {
				reasons[r]++
			}
		}
	}
	if checked < 3 || failed < 3 {
		return ""
	}
	topReason := ""
	for r, c := range reasons {
		if c >= 2 {
			topReason = r
			break
		}
	}
	if topReason != "" {
		return fmt.Sprintf("【因果自检】最近连续 3 次行动均未生效（反复出现 `%s`）。请停止机械重试：先核对前置条件或用 `wiki` 查证原版机制，换一种完全不同的物理方案；确认新规律后可用 `mark(action=\"lesson\")` 沉淀为长期经验。", topReason)
	}
	return "【因果自检】最近连续 3 次行动均失败，当前假设可能与世界现实不符。请先检查实际物理条件、调用 `wiki` 验证机制，或切换更高可行性的替代方案。"
}

// matchSpatialSpin detects coordinate-level traps where >=6 recent tool results all carry
// runtime env.pos coordinates confined inside a <=4-block 3D pocket while either repeatedly
// calling go without escaping OR placing and digging blocks in the same pocket (self-undoing churn).
func matchSpatialSpin(history []Message) string {
	const window = 6
	checked := 0
	withPos := 0
	goCalls := 0
	placeOK := 0
	digOK := 0
	minX, minY, minZ := 1<<30, 1<<30, 1<<30
	maxX, maxY, maxZ := -1<<30, -1<<30, -1<<30

	for i := len(history) - 1; i >= 0 && checked < window; i-- {
		m := history[i]
		if m.Role != "tool" {
			continue
		}
		if m.Name == "chat" || m.Name == "im" || m.Name == "todo" || m.Name == "mark" || m.Name == "timer" || m.Name == "wiki" {
			continue
		}
		checked++
		raw, ok := m.Content.(string)
		if !ok {
			continue
		}
		var parsed struct {
			OK               *bool  `json:"ok"`
			Crafted          string `json:"crafted"`
			DimensionChanged bool   `json:"dimensionChanged"`
			Action           string `json:"action"`
			Shape            string `json:"shape"`
			Env              *struct {
				Pos []int `json:"pos"`
			} `json:"env"`
		}
		if json.Unmarshal([]byte(raw), &parsed) != nil {
			continue
		}
		// Productive stationary actions (crafting, container/workstation ops, building houses/farms/stairs, dimension warp) are never spin.
		if parsed.Crafted != "" || parsed.DimensionChanged {
			return ""
		}
		if m.Name == "build" && (parsed.Shape == "house" || parsed.Shape == "farm" || parsed.Shape == "repair" || parsed.Shape == "stairs") {
			return ""
		}
		if m.Name == "use" {
			switch parsed.Action {
			case "chest", "craft", "smelt", "trade", "enchant", "anvil", "smith", "brew", "grind", "stonecut", "breed", "barter":
				return ""
			}
		}
		if m.Name == "task" {
			return ""
		}
		if parsed.Env == nil || len(parsed.Env.Pos) != 3 {
			continue
		}
		withPos++
		px, py, pz := parsed.Env.Pos[0], parsed.Env.Pos[1], parsed.Env.Pos[2]
		if px < minX {
			minX = px
		}
		if px > maxX {
			maxX = px
		}
		if py < minY {
			minY = py
		}
		if py > maxY {
			maxY = py
		}
		if pz < minZ {
			minZ = pz
		}
		if pz > maxZ {
			maxZ = pz
		}
		isOK := parsed.OK == nil || *parsed.OK
		switch m.Name {
		case "go":
			goCalls++
		case "place":
			if isOK {
				placeOK++
			}
		case "dig":
			if isOK {
				digOK++
			}
		}
	}
	if checked < window || withPos < window {
		return ""
	}
	if maxX-minX > 4 || maxY-minY > 4 || maxZ-minZ > 4 {
		return ""
	}
	cx, cy, cz := (minX+maxX)/2, (minY+maxY)/2, (minZ+maxZ)/2
	if placeOK >= 1 && digOK >= 1 {
		return fmt.Sprintf("【空间坐标自检】最近 %d 步始终困在 [%d,%d,%d] 周围 4 格内，且出现「刚放块又挖掉」的自相矛盾循环。严禁往自己头顶通道放块封路；若竖井/梯子受阻，请退到外侧开阔处改用 build(shape=\"stairs\") 斜向搭梯绕上。", window, cx, cy, cz)
	}
	if goCalls >= 3 {
		return fmt.Sprintf("【空间坐标自检】最近 %d 步在 [%d,%d,%d] 周围 4 格内反复寻路折返仍未脱困。请停止原地来回调用 go，改走外围开阔绕行路线、用 build(shape=\"stairs\") 搭斜梯，或切换其他子目标。", window, cx, cy, cz)
	}
	return ""
}

// matchMacroStall detects macro-level oscillation where the last 6 tool results produced
// zero inventory changes, zero successful dig/place/build/craft mutations, and repeated failures.
func matchMacroStall(history []Message) string {
	const window = 6
	checked := 0
	failures := 0
	for i := len(history) - 1; i >= 0 && checked < window; i-- {
		m := history[i]
		if m.Role != "tool" {
			continue
		}
		if m.Name == "chat" || m.Name == "im" || m.Name == "todo" || m.Name == "mark" || m.Name == "timer" {
			continue
		}
		checked++
		c, _ := m.Content.(string)
		var parsed struct {
			OK               *bool          `json:"ok"`
			InvDelta         map[string]any `json:"invDelta"`
			Gained           map[string]any `json:"gained"`
			Crafted          string         `json:"crafted"`
			Placed           any            `json:"placed"`
			Cleared          int            `json:"cleared"`
			Arrived          bool           `json:"arrived"`
			DimensionChanged bool           `json:"dimensionChanged"`
		}
		if json.Unmarshal([]byte(c), &parsed) == nil {
			hasPlaced := false
			switch v := parsed.Placed.(type) {
			case float64:
				hasPlaced = v > 0
			case string:
				hasPlaced = v != ""
			case []any:
				hasPlaced = len(v) > 0
			}
			if len(parsed.InvDelta) > 0 || len(parsed.Gained) > 0 ||
				parsed.Crafted != "" || hasPlaced || parsed.Cleared > 0 ||
				parsed.Arrived || parsed.DimensionChanged {
				return ""
			}
			if parsed.OK != nil && !*parsed.OK {
				failures++
			}
		}
	}
	if checked >= window && failures >= 4 {
		return "最近 6 次工具调用中多次失败且没有产生实质推进（无背包变化、未抵达目标、未改动方块）。建议暂停当前做法，复盘根因后换一条路线、工具或拆解更小目标。"
	}
	return ""
}

func isReadOnlyPollingCall(tc ToolCall) bool {
	switch tc.Function.Name {
	case "observe":
		return true
	case "timer":
		var a struct {
			Action string `json:"action"`
		}
		if json.Unmarshal([]byte(tc.Function.Arguments), &a) == nil {
			return a.Action == "" || strings.EqualFold(a.Action, "list")
		}
	case "task":
		var a struct {
			Action string `json:"action"`
		}
		if json.Unmarshal([]byte(tc.Function.Arguments), &a) == nil {
			return a.Action == "" || strings.EqualFold(a.Action, "status")
		}
	case "use":
		var a struct {
			Op      string `json:"op"`
			ChestOp string `json:"chest_op"`
		}
		if json.Unmarshal([]byte(tc.Function.Arguments), &a) == nil {
			return strings.EqualFold(a.Op, "inspect") || strings.EqualFold(a.ChestOp, "inspect")
		}
	}
	return false
}

// matchRedundantStatusPolling catches wasted loops where the model alternates between
// observe / timer(list) / task(status) / use(inspect) for 3+ consecutive turns without acting.
func matchRedundantStatusPolling(history []Message) string {
	const window = 3
	matched := 0
	sawNonObserve := false
	for i := len(history) - 1; i >= 0 && matched < window; i-- {
		m := history[i]
		if m.Role != "assistant" || len(m.ToolCalls) == 0 {
			continue
		}
		for _, tc := range m.ToolCalls {
			if !isReadOnlyPollingCall(tc) {
				return ""
			}
			if tc.Function.Name != "observe" {
				sawNonObserve = true
			}
		}
		matched++
	}
	if matched >= window && sawNonObserve {
		return "你已连续 3 轮只在轮询查看状态（observe/timer/inspect/task status）而未采取行动。定时器到点会自动唤醒你，无需反复查表；等待期间请直接调用 task(action=\"start\", kind=\"stash\"|\"hunt\"|\"gather\"|\"farm\"|\"auto\") 去清理背包、打猎、采集或推进主线。"
	}
	return ""
}

// matchPostActionObserveStutter catches stop-and-go stutter where the model repeatedly alternates
// [single physical action] -> [observe] -> [single physical action] -> [observe].
func matchPostActionObserveStutter(history []Message) string {
	turns := recentAssistantToolTurns(history, 4)
	if len(turns) < 4 {
		return ""
	}
	isSingleObserve := func(t []string) bool { return len(t) == 1 && t[0] == "observe" }
	isSinglePhysical := func(t []string) bool {
		if len(t) != 1 {
			return false
		}
		switch t[0] {
		case "go", "use", "dig", "place", "build":
			return true
		}
		return false
	}
	if isSinglePhysical(turns[0]) && isSingleObserve(turns[1]) && isSinglePhysical(turns[2]) && isSingleObserve(turns[3]) {
		return "检测到「做一步→停下来 observe→再做一步→再 observe」的卡顿节奏。每次物理工具返回值已包含真实结果与背包变化，无需反复 observe 复查；请把连续 2~6 步直接打包进 task(action=\"start\"|\"queue\", kind=\"steps\"|\"stash\"|\"hunt\"|\"gather\"|\"explore\") 或同轮批量连发，保持动作连贯不停顿。"
	}
	return ""
}
