package agent

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/tools"
)

func (a *MooAgent) renderWorldMemory() string {
	if a.worldMem == nil {
		return ""
	}
	a.mu.RLock()
	w := a.world
	tb := a.toolbox
	a.mu.RUnlock()
	dim := "overworld"
	var px, py, pz float64
	isNight := false
	if w != nil {
		dim = w.DimName()
		px, py, pz = w.Pos()
		w.Mu.RLock()
		tMod := w.DayTime % 24000
		if tMod < 0 {
			tMod += 24000
		}
		isNight = tMod >= 12500 && tMod <= 23500
		w.Mu.RUnlock()
	}
	invUsed := 0
	if tb != nil {
		invUsed = tb.InventoryUsedSlots()
	}
	var ctxParts []string
	if td := strings.TrimSpace(a.todos.RenderForPrompt()); td != "" {
		ctxParts = append(ctxParts, td)
	}
	if st := a.brain.GetStrategyPlan(); st.Strategy != "" {
		ctxParts = append(ctxParts, st.Stage+" "+st.Strategy)
	}
	return a.worldMem.RecallContextual(dim, px, py, pz, strings.Join(ctxParts, " "), invUsed, isNight, 8)
}

func (a *MooAgent) buildStrategicSnapshot(tb *tools.Toolbox, diagSinceMs int64) string {
	if tb == nil || tb.World == nil {
		return ""
	}
	w := tb.World
	dim := w.DimName()
	px, py, pz := w.Pos()
	w.Mu.RLock()
	hp := w.Health
	food := w.Food
	expLvl := w.ExpLevel
	var armorParts []string
	for _, idx := range []int{5, 6, 7, 8, 45} {
		if w.Inv[idx].Count > 0 && w.Inv[idx].Name != "" {
			armorParts = append(armorParts, w.Inv[idx].Name)
		}
	}
	w.Mu.RUnlock()

	invMap := w.InvSummary()
	type kv struct {
		k string
		v int
	}
	var invList []kv
	for k, v := range invMap {
		if v > 0 {
			invList = append(invList, kv{k, v})
		}
	}
	sort.Slice(invList, func(i, j int) bool {
		if invList[i].v != invList[j].v {
			return invList[i].v > invList[j].v
		}
		return invList[i].k < invList[j].k
	})
	var invStrs []string
	for i := 0; i < len(invList) && i < 32; i++ {
		invStrs = append(invStrs, fmt.Sprintf("%s×%d", invList[i].k, invList[i].v))
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "维度：%s | 位置：[%d,%d,%d] | HP=%.0f/20 | 饱食=%d/20 | 等级=%d | 背包占用=%d/36\n",
		dim, int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz)), hp, food, expLvl, tb.InventoryUsedSlots())
	if len(armorParts) > 0 {
		sb.WriteString("已穿戴装备/副手：" + strings.Join(armorParts, ", ") + "\n")
	} else {
		sb.WriteString("已穿戴装备/副手：无\n")
	}
	sb.WriteString("背包物品：" + strings.Join(invStrs, ", ") + "\n")
	if ms := strings.TrimSpace(a.renderMilestones()); ms != "" {
		sb.WriteString("\n【成长里程碑】\n" + ms + "\n")
	}
	if wm := strings.TrimSpace(a.renderWorldMemory()); wm != "" {
		sb.WriteString("\n【已知设施、矿脉与箱子记忆】\n" + wm + "\n")
	}
	if mk := strings.TrimSpace(a.marks.RenderForPrompt()); mk != "" {
		sb.WriteString("\n【已保存地点书签】\n" + mk + "\n")
	}
	if td := strings.TrimSpace(a.todos.RenderForPrompt()); td != "" {
		sb.WriteString("\n【当前待办】\n" + td + "\n")
	}
	if diagSinceMs <= 0 {
		diagSinceMs = time.Now().Add(-8 * time.Minute).UnixMilli()
	}
	if diag := strings.TrimSpace(telemetry.SummarizeSince(diagSinceMs, dim)); diag != "" {
		sb.WriteString("\n【近期同维度遥测自检（telemetry.db）】\n" + diag + "\n")
	}
	a.mu.RLock()
	if len(a.recentSummary) > 0 {
		sb.WriteString("\n【最近行动小结】\n" + strings.Join(a.recentSummary, "\n") + "\n")
	}
	a.mu.RUnlock()
	return sb.String()
}

// strategicPlannerLoop runs asynchronously in the background (slow brain) so high-level survival
// strategy stays sharp and long-sighted while the fast brain keeps 280ms zero-stall reactivity.
func (a *MooAgent) strategicPlannerLoop(ctx context.Context, tb *tools.Toolbox) {
	// Wait briefly after login so initial chunks & inventory sync settle, then index POIs immediately.
	select {
	case <-ctx.Done():
		return
	case <-time.After(20 * time.Second):
	}
	if a.worldMem != nil && tb != nil && tb.World != nil {
		if added := a.worldMem.ScanLoadedChunks(tb.World); added > 0 {
			a.Log("SYS", fmt.Sprintf("[MAP] 首次扫描已自动记住 %d 个设施/箱子/资源点", added))
		}
	}

	// First strategic pass 15s later (35s after connect), then every planner_interval_min (default 8m).
	firstDelay := 15 * time.Second
	var (
		waterlineMs    int64
		lastObservedDim string
	)
	for {
		a.mu.RLock()
		intervalMin := a.cfg.PlannerIntervalMin
		a.mu.RUnlock()
		if intervalMin <= 0 {
			intervalMin = 8
		}
		wait := time.Duration(intervalMin) * time.Minute
		if firstDelay > 0 {
			wait = firstDelay
			firstDelay = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}

		a.mu.RLock()
		paused := a.paused
		apiKey := a.cfg.APIKey
		plannerModel := a.cfg.PlannerModel
		snapIMAt := a.lastIMAt
		a.mu.RUnlock()
		if paused || apiKey == "" || tb == nil || tb.World == nil {
			continue
		}
		// Skip when nobody is watching/playing and idle-throttle is sleeping to save API cost.
		if a.idleThrottleEnabled() && !a.hasActivePresence(tb.World) {
			continue
		}

		if a.worldMem != nil {
			a.worldMem.ScanLoadedChunks(tb.World)
		}

		// Capture world epoch fingerprint BEFORE Slow Brain LLM call for optimistic CAS commit.
		snapDim := tb.World.DimName()
		snapX, snapY, snapZ := tb.World.Pos()
		snapTodoSig := a.todos.RenderForPrompt()
		nowMs := time.Now().UnixMilli()
		if lastObservedDim != "" && lastObservedDim != snapDim {
			// Dimension switched since last check: advance waterline so old-dimension crises cannot pollute!
			if nowMs-90_000 > waterlineMs {
				waterlineMs = nowMs - 90_000
			}
		}
		lastObservedDim = snapDim
		diagSinceMs := nowMs - int64((8 * time.Minute).Milliseconds())
		if waterlineMs > diagSinceMs {
			diagSinceMs = waterlineMs
		}

		snap := a.buildStrategicSnapshot(tb, diagSinceMs)
		if snap == "" {
			continue
		}
		plan, err := a.brain.EvaluateStrategicPlan(ctx, snap, plannerModel, "")
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			a.Log("WARN", fmt.Sprintf("[PLANNER] 慢脑战略规划暂未更新: %v", err))
			continue
		}

		// Optimistic CAS check: verify world/dimension/IM/todos did not drift while Slow Brain was thinking!
		curDim := tb.World.DimName()
		curX, curY, curZ := tb.World.Pos()
		curTodoSig := a.todos.RenderForPrompt()
		a.mu.RLock()
		curIMAt := a.lastIMAt
		a.mu.RUnlock()
		driftDist := math.Sqrt((curX-snapX)*(curX-snapX) + (curY-snapY)*(curY-snapY) + (curZ-snapZ)*(curZ-snapZ))

		if curDim != snapDim || curIMAt.After(snapIMAt) {
			a.Log("SYS", fmt.Sprintf("[PLANNER] 慢脑规划期间维度或人工指令已变更(%s->%s)，丢弃过时策略避免干扰当前任务", snapDim, curDim))
			continue
		}
		if curTodoSig != snapTodoSig || driftDist > 64 {
			if plan.ResetTodos {
				a.Log("SYS", fmt.Sprintf("[PLANNER] 慢脑规划期间任务已推进(位移%.0fm/待办已变更)，保留战略但忽略过时的 reset_todos", driftDist))
				plan.ResetTodos = false
			}
		}

		a.brain.SetStrategyPlan(plan)
		a.Log("SYS", fmt.Sprintf("[PLANNER] 慢脑战略更新 (%s) -> 阶段「%s」: %s", plan.Model, plan.Stage, plan.Strategy))

		// If the active todo list is empty/finished, OR slow brain confirmed a live loop reset, apply next_steps.
		curTodos := a.todos.List()
		hasActiveTodo := false
		for _, it := range curTodos {
			if it.Status == "in_progress" || it.Status == "pending" {
				hasActiveTodo = true
				break
			}
		}
		if (plan.ResetTodos || !hasActiveTodo) && len(plan.NextSteps) > 0 {
			newItems := make([]tools.TodoItem, 0, len(plan.NextSteps))
			for i, st := range plan.NextSteps {
				status := "pending"
				if i == 0 {
					status = "in_progress"
				}
				newItems = append(newItems, tools.TodoItem{Text: st, Status: status})
			}
			_ = a.todos.Replace(newItems)
			if plan.ResetTodos {
				// Advance telemetry waterline so already-corrected incidents never re-trigger a second reset!
				waterlineMs = time.Now().UnixMilli()
				a.Log("SYS", "[PLANNER] 慢脑检测到当前维度死循环/低效瓶颈，已重置待办队列并推进自检水位线")
			}
		}
	}
}

// handleMapMemory serves GET /api/map-memory for the dashboard's lightweight 2D exploration minimap.
func mapDimEnum(dim string) byte {
	switch dim {
	case "the_nether":
		return 1
	case "the_end":
		return 2
	default:
		return 0
	}
}

func mapPOIKindEnum(kind string) byte {
	switch kind {
	case "chest":
		return 1
	case "workstation":
		return 2
	case "bed":
		return 3
	case "portal":
		return 4
	case "village":
		return 5
	case "farm":
		return 6
	case "ore":
		return 7
	case "milestone":
		return 8
	default:
		return 0
	}
}

// handleMapMemory returns compact zstd-compressed MMAP v1 binary (zero JSON):
// Header: "MMAP"(4) + u16 ver(1) + u8 dimEnum + u8 pad + i32[3] pos + f32 yaw
// Chunks: u32 n + n*(i32 cx, i32 cz)
// POIs:   u16 n + n*(u8 kindEnum, i32 x, i32 y, i32 z)
// Marks:  u16 n + n*(i32 x, i32 y, i32 z)
// Meta:   str stage + str strategy
func (a *MooAgent) handleMapMemory(rw http.ResponseWriter, r *http.Request) {
	setCORS(rw)
	if r.Method == http.MethodOptions {
		rw.WriteHeader(http.StatusNoContent)
		return
	}

	a.mu.RLock()
	w := a.world
	a.mu.RUnlock()

	dim := "overworld"
	pos := [3]int{0, 64, 0}
	var yaw float32
	var visited [][2]int32
	if w != nil {
		dim = w.DimName()
		w.Mu.RLock()
		pos = [3]int{int(math.Floor(w.X)), int(math.Floor(w.Y)), int(math.Floor(w.Z))}
		yaw = w.Yaw
		if vm := w.VisitedChunks[dim]; len(vm) > 0 {
			visited = make([][2]int32, 0, len(vm))
			for ck := range vm {
				visited = append(visited, [2]int32{ck.X, ck.Z})
			}
		}
		w.Mu.RUnlock()
	}
	var pois []tools.POI
	if a.worldMem != nil {
		pois = a.worldMem.List(dim)
	}
	marks := a.marks.List()
	st := a.brain.GetStrategyPlan()

	bw := newBinWriter(32 + len(visited)*8 + len(pois)*13 + len(marks)*12 + len(st.Stage) + len(st.Strategy))
	bw.b = append(bw.b, 'M', 'M', 'A', 'P')
	bw.u16(1)
	bw.u8(mapDimEnum(dim))
	bw.u8(0)
	bw.i32(int32(pos[0]))
	bw.i32(int32(pos[1]))
	bw.i32(int32(pos[2]))
	bw.f32(yaw)

	bw.u32(uint32(len(visited)))
	for _, c := range visited {
		bw.i32(c[0])
		bw.i32(c[1])
	}

	nPOIs := len(pois)
	if nPOIs > 65535 {
		nPOIs = 65535
	}
	bw.u16(uint16(nPOIs))
	for i := 0; i < nPOIs; i++ {
		bw.u8(mapPOIKindEnum(pois[i].Kind))
		bw.i32(int32(pois[i].Pos[0]))
		bw.i32(int32(pois[i].Pos[1]))
		bw.i32(int32(pois[i].Pos[2]))
	}

	nMarks := len(marks)
	if nMarks > 65535 {
		nMarks = 65535
	}
	bw.u16(uint16(nMarks))
	for i := 0; i < nMarks; i++ {
		bw.i32(int32(marks[i].Pos[0]))
		bw.i32(int32(marks[i].Pos[1]))
		bw.i32(int32(marks[i].Pos[2]))
	}

	bw.str(st.Stage)
	bw.str(st.Strategy)

	writeCompressedBin(rw, bw.b)
}
