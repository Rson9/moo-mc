package agent

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/policy"
	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/tools"
	"github.com/minorcell/moo-mc/agent/internal/world"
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

func (a *MooAgent) buildStrategicSnapshot(tb *tools.Toolbox, diagSummary string) string {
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
	wmSummary := tb.ComputeSemanticWorldModel().RenderForPrompt()
	if wmSummary != "" {
		sb.WriteString("\n【基地与生存语义世界模型】\n" + wmSummary + "\n")
	}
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
	if lessons := telemetry.RecallLessons(dim+" "+wmSummary, 5); len(lessons) > 0 {
		if formatted := telemetry.FormatLessons(lessons); formatted != "" {
			sb.WriteString("\n【已沉淀经验库】\n" + formatted + "\n")
		}
	}
	if strings.TrimSpace(diagSummary) != "" {
		sb.WriteString("\n【近期同维度遥测自检（telemetry.db）】\n" + strings.TrimSpace(diagSummary) + "\n")
	}
	a.mu.RLock()
	if len(a.recentSummary) > 0 {
		sb.WriteString("\n【最近行动小结】\n" + strings.Join(a.recentSummary, "\n") + "\n")
	}
	a.mu.RUnlock()
	return telemetry.TruncateRunes(sb.String(), 6000)
}

// TriggerSlowBrain increments the macro phaseEpoch, immediately cancels any stale in-flight
// Slow Brain LLM call, and requests a fresh strategic pass on macro watermark events
// (dimension change, death/respawn, milestone discovery, macro stall).
func (a *MooAgent) TriggerSlowBrain(reason string) {
	a.phaseEpoch.Add(1)
	a.plannerMu.Lock()
	cancel := a.plannerCancel
	a.plannerMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if a.plannerWakeCh == nil {
		return
	}
	select {
	case a.plannerWakeCh <- reason:
	default:
	}
}

// shouldRunPeriodicPlanner gates periodic Slow-Brain evaluations under idleThrottle:
// macro events (dim_change, death, milestone) always run; periodic evaluations also run
// whenever Fast Brain has executed at least 1 new turn since our last strategic pass,
// preventing Slow-Brain starvation when companion players disconnect.
func (a *MooAgent) shouldRunPeriodicPlanner(wakeReason string, curTurnSeq, lastPlannedTurnSeq uint64, w *world.World) bool {
	if wakeReason != "periodic" {
		return true
	}
	if !a.idleThrottleEnabled() {
		return true
	}
	if curTurnSeq > lastPlannedTurnSeq {
		return true
	}
	return a.hasActivePresence(w)
}

// strategicPlannerLoop runs asynchronously in the background (Brain #3 / Slow Brain):
//   - Wakes on BOTH periodic interval (default 8m) AND macro watermark events (dimension switch,
//     death/respawn, milestone discovery), preempting any stale in-flight LLM call immediately.
//   - Uses Macro-Epoch CAS ONLY (phaseEpoch, dim, deathSeq, humanIMAt) — NEVER locks microscopic
//     pos/hp/inv/chat so Slow Brain never starves while the character is moving.
func (a *MooAgent) strategicPlannerLoop(ctx context.Context, tb *tools.Toolbox) {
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

	// Lightweight 2s dimension-change watcher so nether/end portal transitions preempt stale Slow Brain immediately!
	go func() {
		tk := time.NewTicker(2 * time.Second)
		defer tk.Stop()
		prevDim := ""
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				if tb == nil || tb.World == nil {
					continue
				}
				cur := tb.World.DimName()
				if cur == "" {
					continue
				}
				if prevDim != "" && cur != prevDim {
					a.TriggerSlowBrain("dim_change:" + prevDim + "->" + cur)
				}
				prevDim = cur
			}
		}
	}()

	firstDelay := 15 * time.Second
	prevStrat := a.brain.GetStrategyPlan()
	var (
		waterlineMs        int64  = prevStrat.WaterlineMs
		lastResetAtMs      int64  = prevStrat.LastResetAtMs
		lastPlannedTurnSeq uint64 = a.brainTurnSeq.Load()
		lastObservedDim    string
		lastRunAt          time.Time
	)
	for {
		pp := policy.Get().Planner
		a.mu.RLock()
		intervalMin := a.cfg.PlannerIntervalMin
		a.mu.RUnlock()
		if intervalMin <= 0 {
			intervalMin = pp.IntervalMin
		}
		wait := time.Duration(intervalMin) * time.Minute
		if firstDelay > 0 {
			wait = firstDelay
			firstDelay = 0
		}
		timer := time.NewTimer(wait)
		wakeReason := "periodic"
		coalesce := time.Duration(pp.EventCoalesceSec) * time.Second
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case r := <-a.plannerWakeCh:
			timer.Stop()
			if r != "" {
				wakeReason = r
			}
			// Coalesce rapid macro bursts between event-triggered Slow Brain runs
			if since := time.Since(lastRunAt); !lastRunAt.IsZero() && since < coalesce {
				select {
				case <-ctx.Done():
					return
				case <-time.After(coalesce - since):
				}
			}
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
		// Never drop critical macro-event wakeups (death / dim_change / milestone), and NEVER skip
		// periodic strategic supervision when Fast Brain has executed new turns since our last pass
		// (even if companion players logged off and hasActivePresence is false!).
		curTurnSeq := a.brainTurnSeq.Load()
		if !a.shouldRunPeriodicPlanner(wakeReason, curTurnSeq, lastPlannedTurnSeq, tb.World) {
			continue
		}

		if a.worldMem != nil {
			a.worldMem.ScanLoadedChunks(tb.World)
		}

		// Capture Macro-Epoch fingerprint ONLY (never lock pos/hp/inv/chat to avoid CAS starvation!)
		snapEpoch := a.phaseEpoch.Load()
		snapDim := tb.World.DimName()
		tb.World.Mu.RLock()
		snapDeathSeq := tb.World.DeathSeq
		tb.World.Mu.RUnlock()

		nowMs := time.Now().UnixMilli()
		if lastObservedDim != "" && lastObservedDim != snapDim {
			if nowMs-90_000 > waterlineMs {
				waterlineMs = nowMs - 90_000
			}
		}
		lastObservedDim = snapDim
		diagWindow := time.Duration(policy.Get().Planner.DiagWindowMin) * time.Minute
		diagSinceMs := nowMs - int64(diagWindow.Milliseconds())
		if waterlineMs > diagSinceMs {
			diagSinceMs = waterlineMs
		}

		diagStats := telemetry.QueryRecentStats(diagSinceMs, snapDim)
		snap := a.buildStrategicSnapshot(tb, diagStats.Summary)
		if snap == "" {
			continue
		}
		lastRunAt = time.Now()
		lastPlannedTurnSeq = curTurnSeq

		// Cancellable per-pass context so macro events preempt stale in-flight Slow Brain calls immediately.
		planCtx, cancelPlan := context.WithCancel(ctx)
		a.plannerMu.Lock()
		a.plannerCancel = cancelPlan
		a.plannerMu.Unlock()

		plan, err := a.brain.EvaluateStrategicPlan(planCtx, snap, plannerModel, "")
		wasPreempted := planCtx.Err() != nil && ctx.Err() == nil

		a.plannerMu.Lock()
		a.plannerCancel = nil
		a.plannerMu.Unlock()
		cancelPlan()

		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if wasPreempted {
				a.Log("SYS", fmt.Sprintf("[PLANNER] 慢脑旧请求(%s)因宏观状态变化已抢占取消，立即使用新快照重算", wakeReason))
				continue
			}
			a.Log("WARN", fmt.Sprintf("[PLANNER] 慢脑战略规划暂未更新: %v", err))
			continue
		}

		// Macro-Epoch CAS check ONLY: (phaseEpoch, dim, deathSeq, humanIMAt)
		curEpoch := a.phaseEpoch.Load()
		curDim := tb.World.DimName()
		tb.World.Mu.RLock()
		curDeathSeq := tb.World.DeathSeq
		tb.World.Mu.RUnlock()
		a.mu.RLock()
		curIMAt := a.lastIMAt
		a.mu.RUnlock()

		if curEpoch != snapEpoch || curDim != snapDim || curDeathSeq != snapDeathSeq || curIMAt.After(snapIMAt) {
			a.Log("SYS", fmt.Sprintf("[PLANNER] 慢脑思考期间宏观纪元变更(dim:%s->%s, death:%d->%d)，丢弃过时策略避免干扰当前任务",
				snapDim, curDim, snapDeathSeq, curDeathSeq))
			continue
		}

		// Deterministic Go circuit-breaker gate for reset_todos:
		// Allow reset when severe anomaly triggers (outside cooldown) OR when a macro milestone changed
		// (e.g. dragon_egg / ender_dragon completion) so stale old-phase todos can be cleared cleanly!
		resetCooldownMs := int64((time.Duration(policy.Get().Planner.ResetCooldownMin) * time.Minute) / time.Millisecond)
		commitNowMs := time.Now().UnixMilli()
		milestoneOverride := wakeReason == "milestone" ||
			strings.HasPrefix(wakeReason, "milestone_") ||
			strings.HasPrefix(wakeReason, "milestone:")
		if plan.ResetTodos {
			severe, reason := diagStats.SevereAnomaly()
			inCooldown := lastResetAtMs > 0 && (commitNowMs-lastResetAtMs) < resetCooldownMs
			if !milestoneOverride && (!severe || inCooldown) {
				a.Log("SYS", fmt.Sprintf("[PLANNER] 慢脑请求重置待办但未达硬熔断阈值(severe=%v, cooldown=%v)，仅更新战略不清空当前待办", severe, inCooldown))
				plan.ResetTodos = false
			} else {
				if milestoneOverride && !severe {
					reason = "macro_milestone_shift"
				}
				a.Log("SYS", fmt.Sprintf("[PLANNER] 放行重置待办(%s)并推进持久化水位线", reason))
			}
		}

		// ONLY advance waterlineMs when a reset actually commits (otherwise a 1st death advances
		// waterlineMs and erases itself before a 2nd death can ever trip SevereAnomaly!).
		if plan.ResetTodos {
			if commitNowMs > waterlineMs {
				waterlineMs = commitNowMs
			}
			lastResetAtMs = commitNowMs
		}
		plan.WaterlineMs = waterlineMs
		plan.LastResetAtMs = lastResetAtMs

		// Save persistent lesson ONLY after optimistic CAS check succeeds (never from discarded stale plans!).
		if plan.Lesson != "" {
			telemetry.SaveLesson(plan.Stage, plan.Lesson, plan.Stage, "planner")
		}
		a.brain.SetStrategyPlan(plan)
		a.Log("SYS", fmt.Sprintf("[PLANNER] 慢脑战略更新 (%s, trigger=%s) -> 阶段「%s」: %s", plan.Model, wakeReason, plan.Stage, plan.Strategy))

		// Never clobber Fast Brain's healthy active tactical todos; only seed if empty/done or gated ResetTodos.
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
	totalVisited := 0
	if w != nil {
		dim = w.DimName()
		w.Mu.RLock()
		pos = [3]int{int(math.Floor(w.X)), int(math.Floor(w.Y)), int(math.Floor(w.Z))}
		yaw = w.Yaw
		pcx := int32(pos[0] >> 4)
		pcz := int32(pos[2] >> 4)
		if vm := w.VisitedChunks[dim]; len(vm) > 0 {
			totalVisited = len(vm)
			// Minimap canvas displays ±111 blocks (±7 chunks); cull to ±14 chunks around player
			// to shrink payload by 98% (~98KB -> ~1KB) while appending exact total counts at tail.
			visited = make([][2]int32, 0, 256)
			for ck := range vm {
				dx := ck.X - pcx
				dz := ck.Z - pcz
				if dx >= -14 && dx <= 14 && dz >= -14 && dz <= 14 {
					visited = append(visited, [2]int32{ck.X, ck.Z})
				}
			}
		}
		w.Mu.RUnlock()
	}
	var allPOIs, pois []tools.POI
	if a.worldMem != nil {
		allPOIs = a.worldMem.List(dim)
		pois = make([]tools.POI, 0, 128)
		for _, p := range allPOIs {
			dx := p.Pos[0] - pos[0]
			dz := p.Pos[2] - pos[2]
			if dx >= -256 && dx <= 256 && dz >= -256 && dz <= 256 {
				pois = append(pois, p)
			}
		}
	}
	totalPOIs := len(allPOIs)
	marks := a.marks.List()
	st := a.brain.GetStrategyPlan()

	bw := newBinWriter(40 + len(visited)*8 + len(pois)*13 + len(marks)*12 + len(st.Stage) + len(st.Strategy))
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
	bw.u32(uint32(totalVisited))
	bw.u32(uint32(totalPOIs))

	writeCompressedBin(rw, bw.b)
}
