package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/policy"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// TaskSnapshot is a JSON-friendly read-only view of an async background task.
type TaskSnapshot struct {
	ID             string         `json:"task_id"`
	Kind           string         `json:"kind"`
	Label          string         `json:"label"`
	Status         string         `json:"status"` // running | completed | failed | cancelled
	Progress       string         `json:"progress"`
	CompletedSteps int            `json:"completed_steps"`
	TotalSteps     int            `json:"total_steps,omitempty"`
	ElapsedSec     float64        `json:"elapsed_sec"`
	Summary        string         `json:"summary,omitempty"`
	InvDelta       map[string]int `json:"inv_delta,omitempty"`
}

type queuedTaskSpec struct {
	kind       string
	label      string
	maxDur     time.Duration
	totalSteps int
	fn         func(ctx context.Context, id string) (status string, summary string, invDelta map[string]int)
}

// TaskRunner coordinates a single non-blocking background task goroutine for the agent,
// plus a 1-slot lookahead queue so the next task starts with 0ms gap as soon as the current task finishes.
// Physical world actions inside the task acquire Toolbox.ActionMu per step so foreground
// actions or 20Hz survival reflexes can preempt the background task cleanly without deadlocks.
type TaskRunner struct {
	mu       sync.Mutex
	seq      atomic.Uint64
	active   *runningTask
	queued   *queuedTaskSpec
	last     *TaskSnapshot
	events   []string
	onWake   func()
	onAction func(label string)
	onLog    func(level, msg string)
}

type runningTask struct {
	id         string
	kind       string
	label      string
	startedAt  time.Time
	cancel     context.CancelFunc
	done       chan struct{}
	progress   string
	doneSteps  int
	totalSteps int
	preWoke    bool
}

func NewTaskRunner() *TaskRunner {
	return &TaskRunner{}
}

func (tr *TaskRunner) SetCallbacks(onWake func(), onAction func(string), onLog func(level, msg string)) {
	tr.mu.Lock()
	tr.onWake = onWake
	tr.onAction = onAction
	tr.onLog = onLog
	tr.mu.Unlock()
}

// HasActive reports whether a background task is currently executing.
func (tr *TaskRunner) HasActive() bool {
	if tr == nil {
		return false
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.active != nil
}

// Cancel interrupts any active background task and clears any queued lookahead task.
func (tr *TaskRunner) Cancel() bool {
	if tr == nil {
		return false
	}
	tr.mu.Lock()
	rt := tr.active
	tr.queued = nil
	tr.mu.Unlock()
	if rt == nil {
		return false
	}
	rt.cancel()
	return true
}

// CancelAndWait cancels any running background task (and clears queued next task) and waits up to timeout for exit.
func (tr *TaskRunner) CancelAndWait(timeout time.Duration) bool {
	if tr == nil {
		return false
	}
	tr.mu.Lock()
	rt := tr.active
	tr.queued = nil
	tr.mu.Unlock()
	if rt == nil {
		return false
	}
	rt.cancel()
	if timeout <= 0 {
		return true
	}
	select {
	case <-rt.done:
	case <-time.After(timeout):
	}
	return true
}

// ActiveSummary returns a concise snapshot for Heartbeat when a task is running, or nil if idle.
func (tr *TaskRunner) ActiveSummary() map[string]any {
	if tr == nil {
		return nil
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.active == nil {
		return nil
	}
	out := map[string]any{
		"task_id":         tr.active.id,
		"kind":            tr.active.kind,
		"label":           tr.active.label,
		"status":          "running",
		"progress":        tr.active.progress,
		"completed_steps": tr.active.doneSteps,
		"elapsed_sec":     math.Round(time.Since(tr.active.startedAt).Seconds()*10) / 10,
	}
	if tr.active.totalSteps > 0 {
		out["total_steps"] = tr.active.totalSteps
	}
	if tr.queued != nil {
		out["queued_next"] = fmt.Sprintf("%s: %s", tr.queued.kind, tr.queued.label)
	} else if tr.active.preWoke {
		out["finishing_soon"] = true
		out["hint"] = "当前任务即将完成，可立刻调用 task(action=\"queue\", ...) 预排队下一项任务实现 0ms 无缝接棒。"
	}
	return out
}

// Status returns the active task snapshot if running, otherwise the most recent completed task.
func (tr *TaskRunner) Status() *TaskSnapshot {
	if tr == nil {
		return nil
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.active != nil {
		return &TaskSnapshot{
			ID:             tr.active.id,
			Kind:           tr.active.kind,
			Label:          tr.active.label,
			Status:         "running",
			Progress:       tr.active.progress,
			CompletedSteps: tr.active.doneSteps,
			TotalSteps:     tr.active.totalSteps,
			ElapsedSec:     math.Round(time.Since(tr.active.startedAt).Seconds()*10) / 10,
		}
	}
	if tr.last != nil {
		cp := *tr.last
		return &cp
	}
	return nil
}

// DrainEvents returns and clears completed/failed/cancelled task notifications.
func (tr *TaskRunner) DrainEvents() []string {
	if tr == nil {
		return nil
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if len(tr.events) == 0 {
		return nil
	}
	out := tr.events
	tr.events = nil
	return out
}

func (tr *TaskRunner) updateProgress(id string, doneSteps, totalSteps int, progress string) {
	tr.mu.Lock()
	if tr.active != nil && tr.active.id == id {
		tr.active.doneSteps = doneSteps
		if totalSteps > 0 {
			tr.active.totalSteps = totalSteps
		}
		if progress != "" {
			tr.active.progress = progress
		}
	}
	onAct := tr.onAction
	tr.mu.Unlock()
	if onAct != nil && progress != "" {
		onAct(truncateRunes(progress, 36))
	}
}

// queueNext stores a lookahead task to run immediately with 0ms gap once the active task finishes.
// If no task is currently running, it starts immediately.
func (tr *TaskRunner) queueNext(parentCtx context.Context, kind, label string, maxDur time.Duration, totalSteps int, fn func(ctx context.Context, id string) (status string, summary string, invDelta map[string]int)) (TaskSnapshot, bool) {
	tr.mu.Lock()
	if tr.active != nil {
		tr.queued = &queuedTaskSpec{
			kind:       kind,
			label:      label,
			maxDur:     maxDur,
			totalSteps: totalSteps,
			fn:         fn,
		}
		onLog := tr.onLog
		tr.mu.Unlock()
		if onLog != nil {
			onLog("SYS", fmt.Sprintf("[TASK] 已预排队下一任务 (%s): %s", kind, label))
		}
		return TaskSnapshot{
			ID:         "queued",
			Kind:       kind,
			Label:      label,
			Status:     "queued",
			Progress:   "等待当前任务结束后无缝衔接",
			TotalSteps: totalSteps,
		}, true
	}
	tr.mu.Unlock()
	return tr.start(parentCtx, kind, label, maxDur, totalSteps, fn), false
}

func (tr *TaskRunner) start(parentCtx context.Context, kind, label string, maxDur time.Duration, totalSteps int, fn func(ctx context.Context, id string) (status string, summary string, invDelta map[string]int)) TaskSnapshot {
	// Preempt any prior background task cleanly before starting the new one.
	tr.CancelAndWait(2 * time.Second)

	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if maxDur <= 0 {
		maxDur = 90 * time.Second
	}
	if maxDur > 600*time.Second {
		maxDur = 600 * time.Second
	}
	taskCtx, cancel := context.WithTimeout(parentCtx, maxDur)
	id := fmt.Sprintf("task-%d", tr.seq.Add(1))
	now := time.Now()
	rt := &runningTask{
		id:         id,
		kind:       kind,
		label:      label,
		startedAt:  now,
		cancel:     cancel,
		done:       make(chan struct{}),
		progress:   label,
		totalSteps: totalSteps,
	}

	tr.mu.Lock()
	tr.active = rt
	onAct := tr.onAction
	onLog := tr.onLog
	tr.mu.Unlock()

	if onAct != nil && label != "" {
		onAct(truncateRunes(label, 36))
	}
	if onLog != nil {
		onLog("SYS", fmt.Sprintf("[TASK %s] 启动异步任务 (%s): %s", id, kind, label))
	}
	telemetry.Emit("task", map[string]any{
		"phase": "start", "task_id": id, "kind": kind, "label": label, "total_steps": totalSteps,
	})

	go func() {
		defer func() {
			cancel()
			close(rt.done)
		}()
		status, summary, invDelta := fn(taskCtx, id)
		if status == "" {
			if taskCtx.Err() != nil {
				status = "cancelled"
			} else {
				status = "completed"
			}
		}
		elapsed := math.Round(time.Since(now).Seconds()*10) / 10
		tr.mu.Lock()
		doneSteps := rt.doneSteps
		totSteps := rt.totalSteps
		snap := &TaskSnapshot{
			ID:             id,
			Kind:           kind,
			Label:          label,
			Status:         status,
			Progress:       rt.progress,
			CompletedSteps: doneSteps,
			TotalSteps:     totSteps,
			ElapsedSec:     elapsed,
			Summary:        summary,
			InvDelta:       invDelta,
		}
		var nextSpec *queuedTaskSpec
		if tr.active == rt {
			tr.active = nil
			if status == "completed" && tr.queued != nil && parentCtx.Err() == nil {
				nextSpec = tr.queued
				tr.queued = nil
			}
		}
		tr.last = snap
		ev := fmt.Sprintf("后台任务 %s(%s) %s，耗时 %.1fs：%s", id, kind, status, elapsed, summary)
		tr.events = append(tr.events, ev)
		if len(tr.events) > 6 {
			tr.events = tr.events[len(tr.events)-6:]
		}
		onWake := tr.onWake
		onLog := tr.onLog
		tr.mu.Unlock()

		if onLog != nil {
			onLog("SYS", fmt.Sprintf("[TASK %s] %s (%.1fs): %s", id, status, elapsed, summary))
		}
		telemetry.Emit("task", map[string]any{
			"phase":       "end",
			"task_id":     id,
			"kind":        kind,
			"label":       label,
			"status":      status,
			"elapsed_sec": elapsed,
			"done_steps":  doneSteps,
			"total_steps": totSteps,
			"summary":     summary,
			"inv_delta":   invDelta,
		})
		if nextSpec != nil {
			// Seamlessly launch the pre-queued lookahead task with 0ms pause!
			go tr.start(parentCtx, nextSpec.kind, nextSpec.label, nextSpec.maxDur, nextSpec.totalSteps, nextSpec.fn)
		} else if onWake != nil {
			onWake()
		}
	}()

	return TaskSnapshot{
		ID:         id,
		Kind:       kind,
		Label:      label,
		Status:     "running",
		Progress:   label,
		TotalSteps: totalSteps,
		ElapsedSec: 0,
	}
}

func (tb *Toolbox) ensureTasks() *TaskRunner {
	tb.activeCancelMu.Lock()
	defer tb.activeCancelMu.Unlock()
	if tb.Tasks == nil {
		tb.Tasks = NewTaskRunner()
	}
	return tb.Tasks
}

// SetSessionContext binds the session-scoped context used as parent for async background tasks.
func (tb *Toolbox) SetSessionContext(ctx context.Context) {
	tb.activeCancelMu.Lock()
	tb.sessionCtx = ctx
	tb.activeCancelMu.Unlock()
}

func (tb *Toolbox) getSessionContext() context.Context {
	tb.activeCancelMu.Lock()
	ctx := tb.sessionCtx
	tb.activeCancelMu.Unlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

// HasActiveTask reports whether an async background task is running on this toolbox.
func (tb *Toolbox) HasActiveTask() bool {
	if tb == nil || tb.Tasks == nil {
		return false
	}
	return tb.Tasks.HasActive()
}

// runPhysicalStep executes one atomic physical tool step under tb.ActionMu with cancellation wiring.
func (tb *Toolbox) runPhysicalStep(ctx context.Context, name string, args map[string]any) map[string]any {
	if ctx.Err() != nil {
		return map[string]any{"ok": false, "reason": "cancelled"}
	}
	tb.ActionMu.Lock()
	defer tb.ActionMu.Unlock()
	if ctx.Err() != nil {
		return map[string]any{"ok": false, "reason": "cancelled"}
	}

	stepCtx, cancelStep := context.WithCancel(ctx)
	tb.activeCancelMu.Lock()
	tb.activeCancel = cancelStep
	tb.activeToolName = "task:" + name
	tb.activeCancelMu.Unlock()
	defer func() {
		tb.activeCancelMu.Lock()
		tb.activeCancel = nil
		tb.activeToolName = ""
		tb.activeCancelMu.Unlock()
		cancelStep()
	}()

	_, _ = tb.ensureDryFooting(stepCtx, name, args)

	switch name {
	case "go":
		return tb.Go(stepCtx, args)
	case "dig":
		return tb.Dig(stepCtx, args)
	case "place":
		return tb.Place(stepCtx, args)
	case "use":
		return tb.Use(stepCtx, args)
	case "build":
		return tb.Build(stepCtx, args)
	case "chat":
		return tb.sendChat(strArg(args, "message"))
	default:
		return map[string]any{"ok": false, "reason": "unsupported_step_tool:" + name}
	}
}

func (tb *Toolbox) taskDeathOrCrisis(startDeathSeq uint64) (bool, string) {
	if tb.World == nil {
		return false, ""
	}
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	if tb.World.DeathSeq > startDeathSeq {
		return true, "角色已死亡重生，自动中止后台任务"
	}
	if tb.World.Retreating || (tb.World.Health > 0 && tb.World.Health <= 7) {
		return true, fmt.Sprintf("低血量/遇险自救中 (HP=%d)，自动中止后台任务", world.DisplayHP(tb.World.Health))
	}
	return false, ""
}

// Task dispatches or manages non-blocking background survival tasks so the AI brain stays free
// to observe, chat, and react while the local Go engine executes multi-step work seamlessly.
func (tb *Toolbox) Task(args map[string]any) map[string]any {
	tr := tb.ensureTasks()
	action := strings.ToLower(strings.TrimSpace(strArg(args, "action")))
	if action == "" {
		action = "status"
	}
	switch action {
	case "status":
		snap := tr.Status()
		if snap == nil {
			return map[string]any{"ok": true, "active": false, "status": "idle"}
		}
		return map[string]any{"ok": true, "active": snap.Status == "running", "task": snap}

	case "cancel":
		if !tr.HasActive() {
			return map[string]any{"ok": true, "cancelled": false, "hint": "当前没有运行中的后台任务"}
		}
		tr.CancelAndWait(2 * time.Second)
		return map[string]any{"ok": true, "cancelled": true, "last": tr.Status()}

	case "start", "queue":
		isQueue := action == "queue"
		if q, _ := args["queue"].(bool); q {
			isQueue = true
		}
		kind := strings.ToLower(strings.TrimSpace(strArg(args, "kind")))
		label := strings.TrimSpace(strArg(args, "description"))
		maxSec := intArg(args, "max_sec", 120)
		if maxSec < 10 {
			maxSec = 10
		}
		if maxSec > 600 {
			maxSec = 600
		}
		maxDur := time.Duration(maxSec) * time.Second
		parentCtx := tb.getSessionContext()

		dispatch := func(k, lbl string, tot int, fn func(ctx context.Context, id string) (string, string, map[string]int), hint string) map[string]any {
			if isQueue {
				snap, queued := tr.queueNext(parentCtx, k, lbl, maxDur, tot, fn)
				if queued {
					return map[string]any{"ok": true, "queued": true, "task": snap, "hint": "已加入无缝预排队队列，当前任务结束后 0ms 立即接棒执行。"}
				}
				return map[string]any{"ok": true, "task": snap, "hint": hint}
			}
			snap := tr.start(parentCtx, k, lbl, maxDur, tot, fn)
			return map[string]any{"ok": true, "task": snap, "hint": hint}
		}

		switch kind {
		case "auto":
			focus := strings.ToLower(strings.TrimSpace(strArg(args, "target")))
			if focus == "" {
				focus = "survival"
			}
			radius := intArg(args, "radius", 24)
			if radius < 8 {
				radius = 8
			}
			if radius > 40 {
				radius = 40
			}
			if label == "" {
				label = fmt.Sprintf("自主持续生存巡航 (%s)", focus)
			}
			return dispatch("auto", label, 0, func(ctx context.Context, id string) (string, string, map[string]int) {
				return tb.runAutoSurvivalTask(ctx, tr, id, focus, radius)
			}, "自主持续生存巡航已启动，本地引擎将连续收割、采集与探索，无需你逐格思考。")

		case "gather":
			target := strings.TrimSpace(strArg(args, "target"))
			if target == "" {
				return map[string]any{"ok": false, "reason": "missing_target", "hint": "gather 任务需要指定 target（如 oak_log / log / coal_ore / iron_ore / stone）"}
			}
			count := intArg(args, "count", 8)
			if count < 1 {
				count = 1
			}
			if count > 32 {
				count = 32
			}
			radius := intArg(args, "radius", 28)
			if radius < 6 {
				radius = 6
			}
			if radius > 48 {
				radius = 48
			}
			if label == "" {
				label = fmt.Sprintf("后台采集 %s x%d", target, count)
			}
			return dispatch("gather", label, count, func(ctx context.Context, id string) (string, string, map[string]int) {
				return tb.runGatherTask(ctx, tr, id, target, count, radius)
			}, "后台采集已启动，无需等待完成；你可以自由聊天/观察或用 action=queue 预排队下一个任务。")

		case "farm":
			crop := strings.TrimSpace(strArg(args, "target"))
			if crop == "" {
				crop = "wheat"
			}
			radius := intArg(args, "radius", 16)
			if radius < 6 {
				radius = 6
			}
			if radius > 28 {
				radius = 28
			}
			if label == "" {
				label = fmt.Sprintf("后台收割并补种 %s", crop)
			}
			return dispatch("farm", label, 0, func(ctx context.Context, id string) (string, string, map[string]int) {
				return tb.runFarmTask(ctx, tr, id, crop, radius)
			}, "后台农田收种任务已启动，成熟作物将自动收割并补种。")

		case "follow":
			target := strings.TrimSpace(strArg(args, "target"))
			if target == "" {
				return map[string]any{"ok": false, "reason": "missing_target", "hint": "follow 任务需要指定目标玩家名（如 moo）"}
			}
			dist := intArg(args, "distance", 4)
			if dist < 2 {
				dist = 2
			}
			if dist > 12 {
				dist = 12
			}
			if label == "" {
				label = fmt.Sprintf("后台跟随 %s", target)
			}
			return dispatch("follow", label, 0, func(ctx context.Context, id string) (string, string, map[string]int) {
				return tb.runFollowTask(ctx, tr, id, target, float64(dist))
			}, "后台跟随已启动，期间可随时聊天或 cancel。")

		case "explore":
			dir := strings.TrimSpace(strArg(args, "direction"))
			hops := intArg(args, "count", 4)
			if hops < 1 {
				hops = 1
			}
			if hops > 8 {
				hops = 8
			}
			if label == "" {
				label = "后台漫游探索周边"
			}
			return dispatch("explore", label, hops, func(ctx context.Context, id string) (string, string, map[string]int) {
				return tb.runExploreTask(ctx, tr, id, dir, hops)
			}, "后台探索已启动，角色会持续漫游并在结束后汇报发现。")

		case "stash":
			var explicitReqs []chestTransferReq
			if batch := parseBatchItems(args); len(batch) > 0 {
				invNow := tb.World.InvSummary()
				for _, spec := range batch {
					cnt := spec.Count
					if cnt <= 0 {
						cnt = invNow[spec.Item]
					}
					if cnt > 0 {
						explicitReqs = append(explicitReqs, chestTransferReq{Item: spec.Item, Count: cnt})
					}
				}
			}
			if label == "" {
				if len(explicitReqs) > 0 {
					label = "后台按指定清单存箱"
				} else {
					label = "后台自动整理并存入多余杂物与旧工具"
				}
			}
			hint := "后台自动整理背包任务已启动；也可在 items 里明确指定要存的物品与数量（由你决定存什么）。"
			return dispatch("stash", label, 1, func(ctx context.Context, id string) (string, string, map[string]int) {
				return tb.runStashTask(ctx, tr, id, explicitReqs)
			}, hint)

		case "hunt":
			count := intArg(args, "count", 3)
			if count < 1 {
				count = 1
			}
			if count > 8 {
				count = 8
			}
			radius := intArg(args, "radius", 36)
			if radius < 12 {
				radius = 12
			}
			if radius > 56 {
				radius = 56
			}
			if label == "" {
				label = fmt.Sprintf("后台狩猎动物获取肉类 x%d", count)
			}
			return dispatch("hunt", label, count, func(ctx context.Context, id string) (string, string, map[string]int) {
				return tb.runHuntTask(ctx, tr, id, count, radius)
			}, "后台狩猎任务已启动，将自动寻找并击杀附近食用动物收集肉类。")

		case "bridge":
			dir := strings.TrimSpace(strArg(args, "direction"))
			length := intArg(args, "count", 24)
			if length < 4 {
				length = 4
			}
			if length > 96 {
				length = 96
			}
			if label == "" {
				label = fmt.Sprintf("后台连续铺桥 %d 格", length)
			}
			return dispatch("bridge", label, length, func(ctx context.Context, id string) (string, string, map[string]int) {
				return tb.runBridgeTask(ctx, tr, id, dir, length)
			}, "后台连续铺桥任务已启动，本地引擎将自动清障、铺设桥面并前进，全程无需逐格干预。")

		case "stair", "stairs":
			dir := strings.TrimSpace(strArg(args, "direction"))
			vertical := strings.ToLower(strings.TrimSpace(strArg(args, "vertical")))
			if vertical == "" {
				vertical = "up"
			}
			steps := intArg(args, "count", 8)
			if steps < 1 {
				steps = 1
			}
			if steps > 32 {
				steps = 32
			}
			prefItem := strings.TrimSpace(strArg(args, "target"))
			if label == "" {
				if vertical == "down" {
					label = fmt.Sprintf("后台向下修筑安全阶梯 %d 级", steps)
				} else {
					label = fmt.Sprintf("后台向上搭设安全阶梯 %d 级", steps)
				}
			}
			return dispatch("stair", label, steps, func(ctx context.Context, id string) (string, string, map[string]int) {
				return tb.runStairTask(ctx, tr, id, dir, vertical, steps, prefItem)
			}, "后台连续阶梯任务已启动，本地引擎将自动清理3格头顶净空、潜行垫底并逐级搭梯。")

		case "mine":
			dir := strings.TrimSpace(strArg(args, "direction"))
			length := intArg(args, "count", 16)
			if length < 4 {
				length = 4
			}
			if length > 32 {
				length = 32
			}
			var targetPos *[3]int
			if raw, ok := args["to"]; ok {
				if p, okp := parsePos3(raw); okp {
					targetPos = &p
				}
			}
			if targetPos == nil {
				if raw := strings.TrimSpace(strArg(args, "target")); strings.Count(raw, ",") == 2 {
					var tx, ty, tz int
					if n, err := fmt.Sscanf(raw, "%d,%d,%d", &tx, &ty, &tz); err == nil && n == 3 {
						p := [3]int{tx, ty, tz}
						targetPos = &p
					}
				}
			}
			hasTargetY := false
			targetY := 0
			if _, ok := args["target_y"]; ok {
				targetY = intArg(args, "target_y", 0)
				hasTargetY = true
			} else if targetPos != nil {
				targetY = targetPos[1]
				hasTargetY = true
			} else if ore := strings.ToLower(strings.TrimSpace(strArg(args, "target"))); ore != "" {
				switch {
				case strings.Contains(ore, "diamond"):
					targetY, hasTargetY = -58, true
				case strings.Contains(ore, "debris") || strings.Contains(ore, "netherite"):
					targetY, hasTargetY = 15, true
				case strings.Contains(ore, "iron"):
					targetY, hasTargetY = 16, true
				case strings.Contains(ore, "gold"):
					targetY, hasTargetY = -16, true
				case strings.Contains(ore, "coal"):
					targetY, hasTargetY = 48, true
				}
			}
			if label == "" {
				if targetPos != nil {
					label = fmt.Sprintf("朝目标 [%d,%d,%d] 掘进接近", targetPos[0], targetPos[1], targetPos[2])
				} else if hasTargetY {
					label = fmt.Sprintf("后台阶梯下潜至 Y=%d 并掘进矿道 %d 格", targetY, length)
				} else {
					label = fmt.Sprintf("后台自动掘进矿道 %d 格", length)
				}
			}
			hint := "后台自动掘进矿道已启动，本地引擎将自动下潜至目标矿层、防岩浆、开采沿途矿脉并插火把；也可传 to:[x,y,z] 朝已知坐标（如 out_of_reach 的矿石）掘进接近。"
			return dispatch("mine", label, length, func(ctx context.Context, id string) (string, string, map[string]int) {
				if targetPos != nil {
					return tb.runMineTask(ctx, tr, id, dir, length, targetY, hasTargetY, *targetPos)
				}
				return tb.runMineTask(ctx, tr, id, dir, length, targetY, hasTargetY)
			}, hint)

		case "smelt":
			item := strings.TrimSpace(strArg(args, "item"))
			if item == "" {
				item = strings.TrimSpace(strArg(args, "target"))
			}
			if item == "" {
				return map[string]any{"ok": false, "reason": "missing_item", "hint": "smelt 任务需要指定要烧炼的物品 item（如 raw_iron / raw_copper / raw_beef / porkchop）。"}
			}
			fuel := strings.TrimSpace(strArg(args, "fuel"))
			count := intArg(args, "count", 0)
			fuelCount := intArg(args, "fuel_count", 1)
			if fuelCount < 1 {
				fuelCount = 1
			}
			if fuelCount > 64 {
				fuelCount = 64
			}
			var targetPos *[3]int
			if raw, ok := args["to"]; ok {
				if p, okp := parsePos3(raw); okp {
					targetPos = &p
				}
			}
			if targetPos == nil {
				if _, ok := args["x"]; ok {
					p := [3]int{intArg(args, "x", 0), intArg(args, "y", 0), intArg(args, "z", 0)}
					targetPos = &p
				}
			}
			if label == "" {
				label = fmt.Sprintf("批量熔炼 %s", item)
			}
			return dispatch("smelt", label, 3, func(ctx context.Context, id string) (string, string, map[string]int) {
				return tb.runSmeltTask(ctx, tr, id, item, fuel, count, fuelCount, targetPos)
			}, "熔炼任务已启动：本地引擎会自己前往熔炉、装料/加燃料、等待烧完并取出全部产物，无需逐次 inspect/take/timer 轮询。")

		case "recover", "recover_death", "death_recovery":
			var targetPos *[3]int
			if raw, ok := args["to"]; ok {
				if p, okp := parsePos3(raw); okp {
					targetPos = &p
				}
			}
			if targetPos == nil {
				if _, ok := args["x"]; ok {
					p := [3]int{intArg(args, "x", 0), intArg(args, "y", 0), intArg(args, "z", 0)}
					targetPos = &p
				}
			}
			if targetPos == nil && tb.WorldMem != nil && tb.World != nil {
				if poi, ok := tb.WorldMem.LatestDeathPOI(tb.World.DimName()); ok {
					p := poi.Pos
					targetPos = &p
				}
			}
			if targetPos == nil {
				return map[string]any{"ok": false, "reason": "missing_target", "hint": "recover 任务需要死亡点坐标 to:[x,y,z]，或当前维度存在未过期的死亡点记录。当前没有找到死亡掉落记录。"}
			}
			radius := intArg(args, "radius", 16)
			if radius < 8 {
				radius = 8
			}
			if radius > 32 {
				radius = 32
			}
			equip := true
			if v, ok := args["equip"].(bool); ok {
				equip = v
			}
			if label == "" {
				label = fmt.Sprintf("回收死亡掉落点 [%d,%d,%d]", targetPos[0], targetPos[1], targetPos[2])
			}
			p := *targetPos
			return dispatch("recover", label, 3, func(ctx context.Context, id string) (string, string, map[string]int) {
				return tb.runRecoverTask(ctx, tr, id, p, radius, equip)
			}, "死亡掉落回收任务已启动：本地引擎会自行前往死亡点、批量扫回全部掉落物并穿回最好的护甲/盾牌，无需逐步 go/pickup/equip。")

		case "steps":
			rawSteps, ok := args["steps"].([]any)
			if !ok {
				if s, isStr := args["steps"].(string); isStr && strings.TrimSpace(s) != "" {
					_ = json.Unmarshal([]byte(s), &rawSteps)
					ok = len(rawSteps) > 0
				}
			}
			if !ok || len(rawSteps) == 0 {
				return map[string]any{"ok": false, "reason": "missing_steps", "hint": "steps 任务需要提供非空步骤数组 steps: [{\"tool\":\"go\",\"args\":{...}}, ...]"}
			}
			if len(rawSteps) > 16 {
				rawSteps = rawSteps[:16]
			}
			type stepSpec struct {
				Tool string
				Args map[string]any
			}
			parsed := make([]stepSpec, 0, len(rawSteps))
			for _, rs := range rawSteps {
				m, ok := rs.(map[string]any)
				if !ok {
					continue
				}
				tn := strings.ToLower(strings.TrimSpace(strArg(m, "tool")))
				if tn == "" {
					tn = strings.ToLower(strings.TrimSpace(strArg(m, "name")))
				}
				if tn == "" {
					continue
				}
				a, _ := m["args"].(map[string]any)
				if a == nil {
					a = map[string]any{}
				}
				parsed = append(parsed, stepSpec{Tool: tn, Args: a})
			}
			if len(parsed) == 0 {
				return map[string]any{"ok": false, "reason": "no_valid_steps"}
			}
			if label == "" {
				label = fmt.Sprintf("后台顺序执行 %d 步动作", len(parsed))
			}
			return dispatch("steps", label, len(parsed), func(ctx context.Context, id string) (string, string, map[string]int) {
				var startDeath uint64
				var beforeInv map[string]int
				if tb.World != nil {
					tb.World.Mu.RLock()
					startDeath = tb.World.DeathSeq
					tb.World.Mu.RUnlock()
					beforeInv = tb.World.InvSummary()
				}
				doneCount := 0
				consecFail := 0
				lastHint := ""
				for i, st := range parsed {
					if ctx.Err() != nil {
						return "cancelled", fmt.Sprintf("执行 %d/%d 步后被取消", doneCount, len(parsed)), tb.diffInvSafe(beforeInv)
					}
					if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
						return "cancelled", why, tb.diffInvSafe(beforeInv)
					}
					stepDesc := strArg(st.Args, "description")
					if stepDesc == "" {
						stepDesc = fmt.Sprintf("执行步骤 %d/%d (%s)", i+1, len(parsed), st.Tool)
					}
					tr.updateProgress(id, doneCount, len(parsed), stepDesc)
					res := tb.runPhysicalStep(ctx, st.Tool, st.Args)
					okVal, hasOK := res["ok"].(bool)
					reason, _ := res["reason"].(string)
					// Idempotent step tolerance: digging an already-empty/air block in a queued
					// steps plan means the obstacle is already cleared, not a queue failure.
					if hasOK && !okVal && st.Tool == "dig" && (reason == "air" || reason == "already_air" || reason == "nothing_to_dig") {
						okVal = true
					}
					if hasOK && !okVal {
						consecFail++
						lastHint = reason
						// Never continue higher pillar steps in the same (X, Z) column once a lower place step failed.
						if st.Tool == "place" && (reason == "low_headroom" || reason == "self_overlap" || reason == "jump_blocked" || reason == "overhead_self_seal" || reason == "no_item") {
							return "failed", fmt.Sprintf("第 %d/%d 步(place)受阻(%s)，已中止同列后续垫高防封顶", i+1, len(parsed), reason), tb.diffInvSafe(beforeInv)
						}
						if consecFail >= 2 {
							return "failed", fmt.Sprintf("第 %d/%d 步(%s)连续失败(%s)", i+1, len(parsed), st.Tool, lastHint), tb.diffInvSafe(beforeInv)
						}
					} else {
						consecFail = 0
						doneCount++
					}
					tr.updateProgress(id, doneCount, len(parsed), stepDesc)
				}
				return "completed", fmt.Sprintf("已完成 %d/%d 步动作", doneCount, len(parsed)), tb.diffInvSafe(beforeInv)
			}, "后台多步队列已启动，将无缝连续执行。")

		default:
			return map[string]any{
				"ok":     false,
				"reason": "unknown_kind:" + kind,
				"hint":   "支持的 kind：auto / gather / farm / follow / explore / stash / hunt / bridge / stair / mine / smelt / recover / steps",
			}
		}

	default:
		return map[string]any{"ok": false, "reason": "unknown_action:" + action}
	}
}

func (tb *Toolbox) diffInvSafe(before map[string]int) map[string]int {
	if tb.World == nil || before == nil {
		return nil
	}
	delta := diffInvSummary(before, tb.World.InvSummary())
	if len(delta) == 0 {
		return nil
	}
	return delta
}

func matchesGatherTarget(blockName, target string) bool {
	if blockName == "" || target == "" {
		return false
	}
	b := strings.ToLower(strings.TrimPrefix(blockName, "minecraft:"))
	t := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(target), "minecraft:"))
	if b == t {
		return true
	}
	switch t {
	case "log", "logs", "wood":
		return strings.HasSuffix(b, "_log") || strings.HasSuffix(b, "_stem")
	case "ore", "ores":
		return strings.HasSuffix(b, "_ore")
	case "iron", "iron_ore":
		return b == "iron_ore" || b == "deepslate_iron_ore"
	case "coal", "coal_ore":
		return b == "coal_ore" || b == "deepslate_coal_ore"
	case "copper", "copper_ore":
		return b == "copper_ore" || b == "deepslate_copper_ore"
	case "gold", "gold_ore":
		return b == "gold_ore" || b == "deepslate_gold_ore"
	case "diamond", "diamond_ore":
		return b == "diamond_ore" || b == "deepslate_diamond_ore"
	case "stone", "cobblestone":
		return b == "stone" || b == "cobblestone" || b == "deepslate" || b == "cobbled_deepslate"
	}
	return world.BlockKeywordMatches(b, t)
}

func (tb *Toolbox) findGatherPositions(target string, radius, limit int) [][3]int {
	if tb.World == nil || limit <= 0 || radius <= 0 {
		return nil
	}
	tb.World.Mu.RLock()
	px, py, pz := int(math.Floor(tb.World.X)), int(math.Floor(tb.World.Y)), int(math.Floor(tb.World.Z))
	yRange := 12
	if radius < yRange {
		yRange = radius
	}
	minX, maxX := px-radius, px+radius
	minY, maxY := py-yRange, py+yRange
	minZ, maxZ := pz-radius, pz+radius
	r2 := radius * radius

	type cand struct {
		pos [3]int
		d2  int
	}
	var cands []cand
	stateMatch := make(map[int32]bool, 32)
	checkState := func(st int32) bool {
		if st == 0 {
			return false
		}
		if res, ok := stateMatch[st]; ok {
			return res
		}
		res := matchesGatherTarget(proto.BlockNameByState(st), target)
		stateMatch[st] = res
		return res
	}

	minCX, maxCX := int32(minX>>4), int32(maxX>>4)
	minCZ, maxCZ := int32(minZ>>4), int32(maxZ>>4)
	for cz := minCZ; cz <= maxCZ; cz++ {
		cBaseZ := int(cz) << 4
		lz0 := max(0, minZ-cBaseZ)
		lz1 := min(15, maxZ-cBaseZ)
		for cx := minCX; cx <= maxCX; cx++ {
			ch := tb.World.Chunks[world.ChunkKey{X: cx, Z: cz}]
			if ch == nil {
				continue
			}
			cBaseX := int(cx) << 4
			lx0 := max(0, minX-cBaseX)
			lx1 := min(15, maxX-cBaseX)
			s0 := max(0, (minY-ch.MinY)>>4)
			s1 := min(len(ch.Sections)-1, (maxY-ch.MinY)>>4)
			for si := s0; si <= s1; si++ {
				sec := ch.Sections[si]
				if sec == nil {
					continue
				}
				if sec.Blocks == nil && !checkState(int32(sec.SingleState)) {
					continue
				}
				sBaseY := ch.MinY + (si << 4)
				ly0 := max(0, minY-sBaseY)
				ly1 := min(15, maxY-sBaseY)
				for ly := ly0; ly <= ly1; ly++ {
					by := sBaseY + ly
					dy := by - py
					for lz := lz0; lz <= lz1; lz++ {
						bz := cBaseZ + lz
						dz := bz - pz
						for lx := lx0; lx <= lx1; lx++ {
							bx := cBaseX + lx
							dx := bx - px
							if dx*dx+dz*dz > r2 {
								continue
							}
							if !checkState(sec.Get(lx, ly, lz)) {
								continue
							}
							// Skip submerged blocks (mining underwater is 25x slower and risks drowning).
							if proto.BlockNameByState(ch.GetBlockState(lx, by+1, lz)) == "water" {
								continue
							}
							d2 := dx*dx + dy*dy*2 + dz*dz
							cands = append(cands, cand{pos: [3]int{bx, by, bz}, d2: d2})
						}
					}
				}
			}
		}
	}
	tb.World.Mu.RUnlock()

	sort.Slice(cands, func(i, j int) bool { return cands[i].d2 < cands[j].d2 })
	out := make([][3]int, 0, limit)
	for _, c := range cands {
		if tb.IsBlockFailed(c.pos[0], c.pos[1], c.pos[2]) {
			continue
		}
		out = append(out, c.pos)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func countDugResult(res map[string]any) int {
	if res == nil {
		return 0
	}
	if arr, ok := res["dug"].([]map[string]any); ok {
		return len(arr)
	}
	if arr, ok := res["dug"].([]any); ok {
		return len(arr)
	}
	if s, ok := res["dug"].(string); ok && s != "" {
		return 1
	}
	if v, ok := res["dug_count"].(int); ok {
		return v
	}
	return 0
}

func positionsToAny(positions [][3]int) []any {
	out := make([]any, 0, len(positions))
	for _, p := range positions {
		out = append(out, []any{float64(p[0]), float64(p[1]), float64(p[2])})
	}
	return out
}

// gatherFailureSummary condenses dig batch failure reasons (e.g. blocked_by_los / out_of_reach)
// into a short human-readable note for accurate task summaries instead of claiming "exhausted".
func gatherFailureSummary(res map[string]any) string {
	counts := map[string]int{}
	add := func(r string) {
		r = strings.TrimSpace(r)
		if r == "" {
			return
		}
		if i := strings.Index(r, ":"); i > 0 {
			r = r[:i]
		}
		counts[r]++
	}
	switch fl := res["failed"].(type) {
	case []any:
		for _, e := range fl {
			if m, ok := e.(map[string]any); ok {
				if r, ok := m["reason"].(string); ok {
					add(r)
				}
			}
		}
	case []map[string]any:
		for _, m := range fl {
			if r, ok := m["reason"].(string); ok {
				add(r)
			}
		}
	}
	if r, ok := res["reason"].(string); ok {
		add(r)
	}
	if len(counts) == 0 {
		return ""
	}
	type kc struct {
		k string
		n int
	}
	var arr []kc
	for k, n := range counts {
		arr = append(arr, kc{k, n})
	}
	sort.Slice(arr, func(i, j int) bool {
		if arr[i].n != arr[j].n {
			return arr[i].n > arr[j].n
		}
		return arr[i].k < arr[j].k
	})
	var parts []string
	for i, e := range arr {
		if i >= 2 {
			break
		}
		parts = append(parts, fmt.Sprintf("%s×%d", e.k, e.n))
	}
	return strings.Join(parts, "/")
}

func (tb *Toolbox) runGatherTask(ctx context.Context, tr *TaskRunner, id, target string, want, radius int) (string, string, map[string]int) {
	var startDeath uint64
	var beforeInv map[string]int
	if tb.World != nil {
		tb.World.Mu.RLock()
		startDeath = tb.World.DeathSeq
		tb.World.Mu.RUnlock()
		beforeInv = tb.World.InvSummary()
	}

	dugTotal := 0
	emptyTries := 0
	exploreHops := 0
	lastFailNote := ""
	maxGatherExploreHops := policy.Get().Goal.GatherExploreHops
	for dugTotal < want {
		if ctx.Err() != nil {
			return "cancelled", fmt.Sprintf("已采集 %s %d/%d 后中止", target, dugTotal, want), tb.diffInvSafe(beforeInv)
		}
		if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
			return "cancelled", fmt.Sprintf("%s（已采 %d/%d）", why, dugTotal, want), tb.diffInvSafe(beforeInv)
		}
		batch := want - dugTotal
		if batch > 4 {
			batch = 4
		}
		positions := tb.findGatherPositions(target, radius, batch)
		if len(positions) == 0 {
			if dugTotal > 0 {
				if lastFailNote != "" {
					return "completed", fmt.Sprintf("附近暂无更多可达 %s（上轮失败原因：%s），共采集 %d 个", target, lastFailNote, dugTotal), tb.diffInvSafe(beforeInv)
				}
				return "completed", fmt.Sprintf("附近可采 %s 已耗尽，共采集 %d 个", target, dugTotal), tb.diffInvSafe(beforeInv)
			}
			if exploreHops < maxGatherExploreHops {
				exploreHops++
				emptyTries = 0
				tr.updateProgress(id, dugTotal, want, fmt.Sprintf("附近暂无 %s，向外扩展搜索新区域 (%d/%d)", target, exploreHops, maxGatherExploreHops))
				_ = tb.runPhysicalStep(ctx, "go", map[string]any{"mode": "explore"})
				continue
			}
			return "failed", fmt.Sprintf("向外扩展搜索 %d 次后仍未在 %d 格内找到可采集的 %s", exploreHops, radius, target), tb.diffInvSafe(beforeInv)
		}
		// GOAP check: before digging a batch of blocks, craft an optimal tool on the spot if required or strictly faster!
		if firstBlk := tb.World.GetBlockName(positions[0][0], positions[0][1], positions[0][2]); firstBlk != "" {
			tb.ActionMu.Lock()
			crafted, ok := tb.EnsureOptimalToolForTarget(ctx, firstBlk, want-dugTotal)
			tb.ActionMu.Unlock()
			if ok && crafted != "" {
				tr.updateProgress(id, dugTotal, want, fmt.Sprintf("已现场制作 %s，继续采集 %s", crafted, target))
			}
		}
		tr.updateProgress(id, dugTotal, want, fmt.Sprintf("采集 %s (%d/%d)", target, dugTotal, want))
		res := tb.runPhysicalStep(ctx, "dig", map[string]any{
			"positions": positionsToAny(positions),
		})
		dugCount := countDugResult(res)
		if dugCount > 0 {
			dugTotal += dugCount
			emptyTries = 0
			tr.updateProgress(id, dugTotal, want, fmt.Sprintf("已采集 %s (%d/%d)", target, dugTotal, want))
			continue
		}
		// Mark unreachable batch targets failed so next iteration picks other reachable blocks
		for _, p := range positions {
			tb.MarkBlockFailed(p[0], p[1], p[2])
		}
		if note := gatherFailureSummary(res); note != "" {
			lastFailNote = note
		}
		reason, _ := res["reason"].(string)
		if reason == "inv_full" || reason == "no_tool" || reason == "wrong_tool" || reason == "respawned" || reason == "adventure_mode" {
			return "failed", fmt.Sprintf("采集中止(%s)，已采 %d/%d", reason, dugTotal, want), tb.diffInvSafe(beforeInv)
		}
		emptyTries++
		if emptyTries >= 3 {
			if dugTotal > 0 {
				if lastFailNote != "" {
					return "completed", fmt.Sprintf("附近可达 %s 暂时采不到（%s），共采集 %d 个", target, lastFailNote, dugTotal), tb.diffInvSafe(beforeInv)
				}
				return "completed", fmt.Sprintf("附近可达 %s 已采完，共采集 %d 个", target, dugTotal), tb.diffInvSafe(beforeInv)
			}
			if exploreHops < maxGatherExploreHops {
				exploreHops++
				emptyTries = 0
				tr.updateProgress(id, dugTotal, want, fmt.Sprintf("附近 %s 不可达，向外扩展探索新区域 (%d/%d)", target, exploreHops, maxGatherExploreHops))
				_ = tb.runPhysicalStep(ctx, "go", map[string]any{"mode": "explore"})
				continue
			}
			return "failed", fmt.Sprintf("向外扩展搜索 %d 次后附近 %d 格的 %s 均不可达或无法挖掘", exploreHops, radius, target), tb.diffInvSafe(beforeInv)
		}
	}
	return "completed", fmt.Sprintf("采集完成：%s x%d", target, dugTotal), tb.diffInvSafe(beforeInv)
}

func cropSeedItem(crop string) (cropBlock string, maxAge string, seedItem string) {
	switch strings.ToLower(strings.TrimSpace(crop)) {
	case "carrots", "carrot":
		return "carrots", "7", "carrot"
	case "potatoes", "potato":
		return "potatoes", "7", "potato"
	case "beetroots", "beetroot":
		return "beetroots", "3", "beetroot_seeds"
	default:
		return "wheat", "7", "wheat_seeds"
	}
}

func (tb *Toolbox) hasHydratedWaterNearbyLocked(bx, by, bz int) bool {
	for dx := -4; dx <= 4; dx++ {
		for dz := -4; dz <= 4; dz++ {
			for dy := 0; dy <= 1; dy++ {
				if tb.World.GetBlockNameLocked(bx+dx, by+dy, bz+dz) == "water" {
					return true
				}
			}
		}
	}
	return false
}

func (tb *Toolbox) findCarriedHoe() string {
	if tb.World == nil {
		return ""
	}
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	for _, s := range tb.World.Inv {
		if s.Count > 0 && strings.HasSuffix(s.Name, "_hoe") {
			return s.Name
		}
	}
	return ""
}

func (tb *Toolbox) ensureHoeForFarming(ctx context.Context) string {
	if h := tb.findCarriedHoe(); h != "" {
		return h
	}
	for _, hoeItem := range []string{"stone_hoe", "wooden_hoe", "iron_hoe"} {
		res := tb.runPhysicalStep(ctx, "use", map[string]any{"action": "craft", "item": hoeItem, "count": float64(1)})
		if okv, _ := res["ok"].(bool); okv {
			return hoeItem
		}
	}
	return tb.findCarriedHoe()
}

func (tb *Toolbox) runFarmTask(ctx context.Context, tr *TaskRunner, id, crop string, radius int) (string, string, map[string]int) {
	if tb.World == nil {
		return "failed", "world_not_ready", nil
	}
	cropBlock, _, seedItem := cropSeedItem(crop)
	beforeInv := tb.World.InvSummary()
	tb.World.Mu.RLock()
	startDeath := tb.World.DeathSeq
	px, py, pz := int(math.Floor(tb.World.X)), int(math.Floor(tb.World.Y)), int(math.Floor(tb.World.Z))
	tb.World.Mu.RUnlock()

	// Phase 0: Unplug any scaffold block (e.g. cobblestone) blocking a 1-block gap in an active farm's irrigation channel
	// so the two opposing water sources re-form an infinite water source before we scan hydrated soil!
	unplugged := tb.unplugFarmIrrigation(ctx, tr, id, px, py, pz, radius)

	// If we have no wheat seeds at all (and thus cannot plant/replant), gathering short grass is a factual
	// prerequisite; do it before scanning so any seeds found can be used in this same pass.
	if seedItem == "wheat_seeds" && tb.World.InvSummary()[seedItem] == 0 {
		if grassPos := tb.findGatherPositions("short_grass", 20, 8); len(grassPos) > 0 {
			tr.updateProgress(id, 0, len(grassPos), "没有小麦种子，先割草收集种子")
			_ = tb.runPhysicalStep(ctx, "dig", map[string]any{"positions": positionsToAny(grassPos)})
		}
	}

	tb.World.Mu.RLock()
	px, py, pz = int(math.Floor(tb.World.X)), int(math.Floor(tb.World.Y)), int(math.Floor(tb.World.Z))
	var mature [][3]int
	var emptyFarmland [][3]int
	for dx := -radius; dx <= radius; dx++ {
		for dz := -radius; dz <= radius; dz++ {
			for dy := -6; dy <= 6; dy++ {
				bx, by, bz := px+dx, py+dy, pz+dz
				blk := tb.World.GetBlockNameLocked(bx, by, bz)
				if blk == cropBlock {
					st := tb.World.GetBlockStateLocked(bx, by, bz)
					if _, isMature, ok := proto.LookupCropAge(st); ok && isMature {
						mature = append(mature, [3]int{bx, by, bz})
					}
				} else if blk == "farmland" && world.IsAir(tb.World.GetBlockNameLocked(bx, by+1, bz)) {
					emptyFarmland = append(emptyFarmland, [3]int{bx, by + 1, bz})
				}
			}
		}
	}
	tb.World.Mu.RUnlock()
	tillableHydrated := tb.collectFarmBedTillable(px, py, pz, radius)

	if len(mature) > 24 {
		sort.Slice(mature, func(i, j int) bool {
			di := (mature[i][0]-px)*(mature[i][0]-px) + (mature[i][2]-pz)*(mature[i][2]-pz)
			dj := (mature[j][0]-px)*(mature[j][0]-px) + (mature[j][2]-pz)*(mature[j][2]-pz)
			return di < dj
		})
	}
	sortFarmSnakeOrder(mature)
	sortFarmSnakeOrder(emptyFarmland)

	harvested := 0
	replanted := 0
	tilled := 0

	// Phase 1: Harvest mature crops and immediately replant.
	for i, pos := range mature {
		if ctx.Err() != nil {
			return "cancelled", fmt.Sprintf("农田任务中止：已收割 %d、补种 %d", harvested, replanted), tb.diffInvSafe(beforeInv)
		}
		if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
			return "cancelled", fmt.Sprintf("%s（已收割 %d、补种 %d）", why, harvested, replanted), tb.diffInvSafe(beforeInv)
		}
		tr.updateProgress(id, i, len(mature), fmt.Sprintf("收割补种 %s (%d/%d)", cropBlock, i+1, len(mature)))
		digRes := tb.runPhysicalStep(ctx, "dig", map[string]any{
			"x": float64(pos[0]), "y": float64(pos[1]), "z": float64(pos[2]),
		})
		if okv, _ := digRes["ok"].(bool); okv {
			harvested++
			placeRes := tb.runPhysicalStep(ctx, "place", map[string]any{
				"item": seedItem,
				"x":    float64(pos[0]), "y": float64(pos[1]), "z": float64(pos[2]),
			})
			if pok, _ := placeRes["ok"].(bool); pok {
				replanted++
			}
		}
	}

	// Phase 2: Plant seeds onto any empty existing farmland tiles!
	if len(emptyFarmland) > 0 && tb.World.InvSummary()[seedItem] > 0 {
		for i, pos := range emptyFarmland {
			if ctx.Err() != nil || tb.World.InvSummary()[seedItem] <= 0 {
				break
			}
			if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
				return "cancelled", fmt.Sprintf("%s（已补种 %d）", why, replanted), tb.diffInvSafe(beforeInv)
			}
			tr.updateProgress(id, i, len(emptyFarmland), fmt.Sprintf("补种空耕地 (%d/%d)", i+1, len(emptyFarmland)))
			placeRes := tb.runPhysicalStep(ctx, "place", map[string]any{
				"item": seedItem,
				"x":    float64(pos[0]), "y": float64(pos[1]), "z": float64(pos[2]),
			})
			if pok, _ := placeRes["ok"].(bool); pok {
				replanted++
			}
		}
	}

	// Phase 3: Restore trampled farm plot tiles (strictly scoped to the farm bed / border frame).
	if len(tillableHydrated) > 0 {
		if tb.World.InvSummary()[seedItem] == 0 && tb.WorldMem != nil {
			fpx, fpy, fpz := tb.World.Pos()
			if chestPOI, cnt, ok := tb.WorldMem.FindChestWithItem(tb.World.DimName(), fpx, fpy, fpz, seedItem); ok && cnt > 0 {
				if dist3(fpx, fpy, fpz, float64(chestPOI.Pos[0])+0.5, float64(chestPOI.Pos[1])+0.5, float64(chestPOI.Pos[2])+0.5) <= 38.0 {
					takeCnt := min(cnt, 32)
					tr.updateProgress(id, 0, 1, fmt.Sprintf("从附近箱子取 %s×%d", seedItem, takeCnt))
					_ = tb.runPhysicalStep(ctx, "use", map[string]any{
						"action":   "chest",
						"chest_op": "take",
						"x":        float64(chestPOI.Pos[0]), "y": float64(chestPOI.Pos[1]), "z": float64(chestPOI.Pos[2]),
						"items": []any{map[string]any{"item": seedItem, "count": float64(takeCnt)}},
					})
				}
			}
		}
		if seedItem == "wheat_seeds" && tb.World.InvSummary()[seedItem] == 0 {
			if grassPos := tb.findGatherPositions("short_grass", 16, 6); len(grassPos) > 0 {
				tr.updateProgress(id, 0, len(grassPos), "割草收集小麦种子以重建农田")
				_ = tb.runPhysicalStep(ctx, "dig", map[string]any{"positions": positionsToAny(grassPos)})
			}
		}
		hoe := tb.ensureHoeForFarming(ctx)
		if hoe != "" {
			consecFail := 0
			for i, soil := range tillableHydrated {
				if ctx.Err() != nil {
					break
				}
				if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
					return "cancelled", fmt.Sprintf("%s（已开垦 %d、种植 %d）", why, tilled, replanted), tb.diffInvSafe(beforeInv)
				}
				tr.updateProgress(id, i, len(tillableHydrated), fmt.Sprintf("修复重耕农田地块 (%d/%d)", i+1, len(tillableHydrated)))
				tillRes := tb.runPhysicalStep(ctx, "use", map[string]any{
					"action": "interact",
					"item":   hoe,
					"x":      float64(soil[0]), "y": float64(soil[1]), "z": float64(soil[2]),
				})
				if tok, _ := tillRes["ok"].(bool); tok && tb.World.GetBlockName(soil[0], soil[1], soil[2]) == "farmland" {
					consecFail = 0
					tilled++
					if tb.World.InvSummary()[seedItem] > 0 {
						placeRes := tb.runPhysicalStep(ctx, "place", map[string]any{
							"item": seedItem,
							"x":    float64(soil[0]), "y": float64(soil[1] + 1), "z": float64(soil[2]),
						})
						if pok, _ := placeRes["ok"].(bool); pok {
							replanted++
						}
					}
				} else {
					consecFail++
					if tr != nil && tr.onLog != nil && consecFail <= 2 {
						sx, sy, sz := tb.World.Pos()
						tr.onLog("WARN", fmt.Sprintf("[FARM] till failed at %v (self=[%.1f,%.1f,%.1f] blk=%s above=%s held=%s slot=%d res=%v)",
							soil, sx, sy, sz,
							tb.World.GetBlockName(soil[0], soil[1], soil[2]),
							tb.World.GetBlockName(soil[0], soil[1]+1, soil[2]),
							tb.World.HeldItem().Name, tb.World.HeldSlot, tillRes["reason"]))
					}
					if consecFail >= 3 && tilled == 0 {
						break
					}
				}
			}
		}
	}

	// Phase 4: Compost surplus seeds (>24, keeping >=20 reserve) into nearby composter when bone_meal == 0,
	// then speed up immature crops with bone meal and harvest + replant what matured.
	composted := tb.compostSurplusSeeds(ctx, tr, id, seedItem, radius, startDeath)
	if n := tb.World.InvSummary()["bone_meal"]; n > 0 {
		boneUsed, boneHarvested, boneReplanted := tb.boneMealAndHarvest(ctx, tr, id, cropBlock, seedItem, radius, startDeath)
		_ = boneUsed
		harvested += boneHarvested
		replanted += boneReplanted
	}

	if unplugged == 0 && harvested == 0 && replanted == 0 && tilled == 0 && composted == 0 {
		return "failed", fmt.Sprintf("附近 %d 格内暂无成熟 %s，且缺少种子/锄头或可修复农田地块", radius, cropBlock), tb.diffInvSafe(beforeInv)
	}
	msg := fmt.Sprintf("农田经营完成：收割 %s %d 格，修复耕地 %d 格，种植 %d 格", cropBlock, harvested, tilled, replanted)
	if unplugged > 0 {
		msg += fmt.Sprintf("，疏通水渠 %d 格", unplugged)
	}
	if composted > 0 {
		msg += fmt.Sprintf("，堆肥制骨粉 %d 个", composted)
	}
	tr.updateProgress(id, harvested+tilled+replanted, harvested+tilled+replanted, msg)
	return "completed", msg, tb.diffInvSafe(beforeInv)
}

func (tb *Toolbox) runFollowTask(ctx context.Context, tr *TaskRunner, id, targetPlayer string, keepDist float64) (string, string, map[string]int) {
	if tb.World == nil {
		return "failed", "world_not_ready", nil
	}
	tb.World.Mu.RLock()
	startDeath := tb.World.DeathSeq
	tb.World.Mu.RUnlock()

	// A follow task is a bounded rendezvous, not an endless leash: like a human teammate we walk over,
	// stay in range for a short settle window, then hand control back so the brain can cooperate or move on.
	const (
		maxTotal      = 60 * time.Second // hard cap for one follow task
		maxMissing    = 12 * time.Second // target not visible this long -> give up
		settleInRange = 6 * time.Second  // continuously in range this long -> rendezvous done
	)
	startAt := time.Now()
	var missingSince, inRangeSince time.Time
	moves := 0
	for {
		if ctx.Err() != nil {
			return "completed", fmt.Sprintf("结束跟随 %s（共跟进 %d 次）", targetPlayer, moves), nil
		}
		if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
			return "cancelled", why, nil
		}
		if time.Since(startAt) > maxTotal {
			return "completed", fmt.Sprintf("跟随 %s 达到时长上限(%ds)，交回自主决策（共跟进 %d 次）", targetPlayer, int(maxTotal.Seconds()), moves), nil
		}

		var found bool
		var tx, ty, tz float64
		px, py, pz := tb.World.Pos()
		tb.World.Mu.RLock()
		for _, e := range tb.World.Entities {
			if e != nil && e.TypeName == "player" && strings.EqualFold(e.PlayerName, targetPlayer) {
				found = true
				tx, ty, tz = e.X, e.Y, e.Z
				break
			}
		}
		tb.World.Mu.RUnlock()

		if !found {
			inRangeSince = time.Time{}
			if missingSince.IsZero() {
				missingSince = time.Now()
			}
			if time.Since(missingSince) > maxMissing {
				return "completed", fmt.Sprintf("%s 不在视野内(已等待 %ds)，放弃跟随（共跟进 %d 次）", targetPlayer, int(maxMissing.Seconds()), moves), nil
			}
			tr.updateProgress(id, moves, 0, fmt.Sprintf("等待 %s 进入视野", targetPlayer))
			select {
			case <-ctx.Done():
				return "completed", fmt.Sprintf("结束跟随 %s", targetPlayer), nil
			case <-time.After(2 * time.Second):
			}
			continue
		}
		missingSince = time.Time{}

		d := dist3(px, py, pz, tx, ty, tz)
		if d > keepDist+1.5 {
			inRangeSince = time.Time{}
			tr.updateProgress(id, moves, 0, fmt.Sprintf("跟随 %s (相距 %.0fm)", targetPlayer, d))
			tb.runPhysicalStep(ctx, "go", map[string]any{
				"x": math.Floor(tx), "y": math.Floor(ty), "z": math.Floor(tz),
				"radius": keepDist,
			})
			moves++
			continue
		}
		if inRangeSince.IsZero() {
			inRangeSince = time.Now()
		}
		if time.Since(inRangeSince) >= settleInRange {
			return "completed", fmt.Sprintf("已与 %s 会合(%.1fm)，交回自主决策（共跟进 %d 次）", targetPlayer, d, moves), nil
		}
		tr.updateProgress(id, moves, 0, fmt.Sprintf("在 %s 身边会合 (%.1fm)", targetPlayer, d))
		select {
		case <-ctx.Done():
			return "completed", fmt.Sprintf("跟随 %s 完成（共跟进 %d 次）", targetPlayer, moves), nil
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

func (tb *Toolbox) hasInventoryMatch(substr string) bool {
	if tb.World == nil {
		return false
	}
	for k, n := range tb.World.InvSummary() {
		if n > 0 && strings.Contains(k, substr) {
			return true
		}
	}
	return false
}

// findNearbySafeDrop finds the closest pickable dropped item entity within maxDist blocks
// that is not in lava/fire and was NOT intentionally dropped by us recently.
func (tb *Toolbox) findNearbySafeDrop(maxDist float64) ([3]float64, bool) {
	if tb.World == nil {
		return [3]float64{}, false
	}
	// Snapshot recently-dropped items BEFORE acquiring World.Mu (strict lock hierarchy).
	now := time.Now()
	var droppedSet map[string]bool
	justDroppedAny := false
	tb.droppedMu.Lock()
	for name, ts := range tb.recentDropped {
		age := now.Sub(ts)
		if age <= 30*time.Second {
			if droppedSet == nil {
				droppedSet = make(map[string]bool, len(tb.recentDropped))
			}
			droppedSet[name] = true
			if age <= 5*time.Second {
				justDroppedAny = true
			}
		} else {
			delete(tb.recentDropped, name)
		}
	}
	tb.droppedMu.Unlock()

	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	bestD := maxDist
	var best [3]float64
	found := false
	for _, e := range tb.World.Entities {
		if e == nil || e.TypeName != "item" {
			continue
		}
		if e.ItemName != "" && droppedSet[e.ItemName] {
			continue
		}
		if e.ItemName == "" && justDroppedAny {
			continue
		}
		if !tb.canPickupItemLocked(e.ItemName) {
			continue
		}
		if math.Abs(e.Y-py) > 3.0 {
			continue
		}
		d := dist3(px, py, pz, e.X, e.Y, e.Z)
		if d < bestD {
			bx, by, bz := int(math.Floor(e.X)), int(math.Floor(e.Y)), int(math.Floor(e.Z))
			b0 := tb.World.GetBlockNameLocked(bx, by, bz)
			b1 := tb.World.GetBlockNameLocked(bx, by-1, bz)
			if b0 == "lava" || b1 == "lava" || b0 == "fire" {
				continue
			}
			bestD = d
			best = [3]float64{e.X, e.Y, e.Z}
			found = true
		}
	}
	tb.World.Mu.RUnlock()
	return best, found
}

// runAutoSurvivalTask runs a continuous local Go survival autopilot (auto-equip, eat, stash full
// inventory, scoop nearby drops, escape caves when lost underground, dimension-aware gathering,
// hunt food when low, harvest mature crops, or scout terrain) with zero LLM pauses.
func (tb *Toolbox) runAutoSurvivalTask(ctx context.Context, tr *TaskRunner, id, focus string, radius int) (string, string, map[string]int) {
	if tb.World == nil {
		return "failed", "world_not_ready", nil
	}
	tb.World.Mu.RLock()
	startDeath := tb.World.DeathSeq
	tb.World.Mu.RUnlock()
	beforeInv := tb.World.InvSummary()

	actions := 0
	prevGoalKind := ""
	lastTraceAct := ""
	repeatNoProgress := 0
	failedGoals := map[string]int{}
	sessionDropped := make(map[string]time.Time)
	var lastEscapeRewardAt time.Time
	baseFocus := focus
	for cycle := 0; cycle < 16; cycle++ {
		// Plan coherence: re-derive focus from the committed plan every cycle.
		focus = tb.resolveAutoFocus(baseFocus)
		if ctx.Err() != nil {
			return "completed", fmt.Sprintf("自主巡航结束（连续完成 %d 项生存动作）", actions), tb.diffInvSafe(beforeInv)
		}
		if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
			return "cancelled", why, tb.diffInvSafe(beforeInv)
		}

		// 0. Auto-equip best armor / shield & index newly loaded chunks into world memory
		tb.ActionMu.Lock()
		_ = tb.AutoEquipBestGear()
		tb.ActionMu.Unlock()
		if tb.WorldMem != nil {
			tb.WorldMem.ScanLoadedChunks(tb.World)
		}

		dim := tb.World.DimName()
		isOverworld := dim == "" || dim == "overworld"
		tb.World.Mu.RLock()
		hp := tb.World.Health
		food := tb.World.Food
		sat := tb.World.Saturation
		dayTime := tb.World.DayTime
		px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
		invCopy := tb.World.Inv
		tb.World.Mu.RUnlock()

		bp := motion.BlockPos{X: int(math.Floor(px)), Y: int(math.Floor(py)), Z: int(math.Floor(pz))}
		underground, _ := motion.IsUnderground(tb.World, bp)
		usedSlots := tb.InventoryUsedSlots()
		scoredInv := ScoreInventorySlotsWithContext(invCopy, dim, focus)
		lowestWeight := 100.0
		if len(scoredInv) > 0 {
			lowestWeight = scoredInv[0].Weight
		}
		// Precondition guard 0: if a hostile mob is right in our face (<= 6.5m) while armed & healthy,
		// counter-attack immediately instead of locking ActionMu inside long pathfinding while shield-stalling!
		if hp >= 8 {
			if nearHostile := tb.findNearestHostile(6.5, ""); nearHostile != nil {
				tr.updateProgress(id, actions, 0, fmt.Sprintf("迎战近身 %s", nearHostile.TypeName))
				res := tb.runPhysicalStep(ctx, "use", map[string]any{
					"action": "attack",
					"target": fmt.Sprintf("entity:%d", nearHostile.ID),
				})
				if okv, _ := res["ok"].(bool); okv {
					actions++
					continue
				}
			}
		}

		// Precondition guard 1: if currently swimming in water, climb onto nearest dry shore FIRST
		// instead of attempting underwater digging/exploring (prevents repeated drowning reflexes!).
		feetBlk := tb.World.GetBlockName(bp.X, bp.Y, bp.Z)
		headBlk := tb.World.GetBlockName(bp.X, bp.Y+1, bp.Z)
		if feetBlk == "water" || headBlk == "water" {
			foundShore := false
			for r := 2; r <= 12 && !foundShore; r += 2 {
				for dx := -r; dx <= r && !foundShore; dx += 2 {
					for dz := -r; dz <= r && !foundShore; dz += 2 {
						sx, sz := bp.X+dx, bp.Z+dz
						for sy := bp.Y; sy <= bp.Y+3; sy++ {
							if tb.isSafeStand(sx, sy, sz) {
								tr.updateProgress(id, actions, 0, "检测到在水中，先游回岸边")
								_ = tb.runPhysicalStep(ctx, "go", map[string]any{
									"x": float64(sx), "y": float64(sy), "z": float64(sz), "radius": 1.2,
								})
								foundShore = true
								break
							}
						}
					}
				}
			}
			if foundShore {
				actions++
				continue
			}
		}

		hasNearbyChest := false
		if tb.WorldMem != nil && len(ComputeStashPlan(invCopy)) > 0 {
			if poi, ok := tb.WorldMem.FindNearestFiltered(dim, px, py, pz, "chest", "", 36, func(p POI) bool {
				return !tb.IsChestFullRecently(p.Pos)
			}); ok {
				dyChest := poi.Pos[1] - bp.Y
				if dyChest < 0 {
					dyChest = -dyChest
				}
				// Require reachable elevation (<=6 blocks vertical) and avoid stashing into unvisited Nether loot chests!
				if dyChest <= 6 && (dim != "the_nether" || poi.AccessCount > 0) {
					hasNearbyChest = true
				}
			}
		}
		dropPos, hasNearbyDrop := tb.findNearbySafeDrop(7.0)
		hasFoodAnimal := false
		if isOverworld && tb.EdibleFoodCount() < 6 {
			_, _, hasFoodAnimal = tb.findNearestFoodAnimal(32)
		}
		hasNearbyTable := len(tb.findBlocksByKeyword("crafting_table", 12, 1)) > 0
		hasNearbyFurnace := len(tb.findBlocksByKeyword("furnace", 12, 1)) > 0
		invMap := tb.World.InvSummary()
		isNight := isOverworld && ((dayTime%24000+24000)%24000) >= 12500 && ((dayTime%24000+24000)%24000) <= 23000

		// Compute real dynamic observation features (no dead hardcoded constants!).
		hasMatureCrop := isOverworld && !underground && tb.hasNearbyMatureCrop(bp, 12)
		oreProbe := "iron_ore"
		woodProbe := "log"
		if dim == "the_nether" {
			oreProbe = "nether_quartz_ore"
			woodProbe = "crimson_stem"
		}
		hasNearOre := len(tb.findGatherPositions(oreProbe, 12, 1)) > 0
		if !hasNearOre && isOverworld {
			hasNearOre = len(tb.findGatherPositions("coal_ore", 12, 1)) > 0
		}
		hasNearWood := len(tb.findGatherPositions(woodProbe, 12, 1)) > 0
		nearestHostileDist := 40.0
		if nh := tb.findNearestHostile(40, ""); nh != nil {
			nearestHostileDist = dist3(px, py, pz, nh.X, nh.Y, nh.Z)
		}

		// Extract 36-dim MOOW v2 state vector for GoalNet inference & live trajectory logging.
		extraObs := tb.probeGoalExtraFeatures(bp, focus)
		obsVec := ExtractGoalFeatures(
			dim, hp, float32(food), sat, bp, underground, isNight,
			invCopy, invMap, usedSlots, lowestWeight,
			hasNearbyTable, hasNearbyFurnace, hasNearbyChest, hasNearbyDrop,
			hasFoodAnimal, hasMatureCrop, hasNearOre, hasNearWood, nearestHostileDist,
			extraObs,
		)

		// Evaluate all candidate local goals with IAUS Goal-Weight engine + Action-Masked Colab GoalNet!
		stepStart := time.Now()
		_, _, compCrafts := FindBestCompressibleItem(invMap)
		if !hasNearbyTable && invMap["crafting_table"] == 0 {
			compCrafts = 0
		}
		valuableStoreSlots := 0
		trashSlots := 0
		for _, su := range scoredInv {
			if su.Action == SlotActionStore {
				valuableStoreSlots++
			} else if su.Action == SlotActionDiscard {
				trashSlots++
			}
		}
		canExpand := (CountPlankEquivalents(invMap) >= 8 || invMap["chest"] > 0) && tb.hasAdjacentPlaceSpot(bp)
		goal := SelectBestCruiseGoalIAUS(IAUSGoalContext{
			Dim:                 dim,
			Focus:               focus,
			HP:                  hp,
			Food:                food,
			Pos:                 bp,
			Underground:         underground,
			UsedSlots:           usedSlots,
			LowestSlotWeight:    lowestWeight,
			HasNearbyChest:      hasNearbyChest,
			HasNearbyDrop:       hasNearbyDrop,
			HasNearbyFoodAnimal: hasFoodAnimal,
			HasMatureCrop:       hasMatureCrop,
			EdibleFood:          tb.EdibleFoodCount(),
			Inv:                 invMap,
			HasNearbyTable:      hasNearbyTable,
			HasCompressible:     compCrafts > 0,
			CanExpandStorage:    canExpand,
			ValuableStoreSlots:  valuableStoreSlots,
			TrashSlots:          trashSlots,
			PrevGoal:            prevGoalKind,
			FailedCounts:        failedGoals,
		})
		ruleGoalKind, ruleGoalWeight := goal.Kind, goal.Weight
		chosenBy := "goap"
		nnTopKind, nnTopProb := "", 0.0
		// Build strict GOAP physical-precondition Action Mask so GoalNet can NEVER pick illegal actions.
		_, _, canSmelt := CanSmeltIronForTool(invMap, hasNearbyFurnace)
		damagedSt, hasDamagedStruct := tb.distToNearestDamaged(dim)
		planTgt, hasPlanTgt := tb.parsePlanTargetCoords()
		canBridgeNow := extraObs.HasChasmOrVoidGap && tb.pickBridgeBlock() != ""
		canStairNow := hasPlanTgt && absIntLocal(planTgt[1]-bp.Y) >= 3 && tb.pickStairStepItem("") != ""
		gp := policy.Get().Goal
		// Capability-only mask: every action is allowed whenever it is physically possible with current
		// facts (item/station/target/monster present). No health/food/slot/focus policy thresholds here:
		// the brain (slow-brain strategy + learned GoalNet/IAUS weights) decides what is worth doing.
		validNNMask := map[string]bool{
			"eat":                tb.EdibleFoodCount() > 0,
			"escape_surface":     isOverworld && underground,
			"craft_tool":         obsVec[31] > 0.5,
			"smelt_iron":         canSmelt,
			"stash":              hasNearbyChest && len(ComputeStashPlan(invCopy)) > 0,
			"drop_clutter":       usedSlots >= gp.InvDiscardMinSlots && (trashSlots > 0 || lowestWeight <= gp.TrashWeightCutoff),
			"pickup_drop":        hasNearbyDrop && usedSlots < 36,
			"hunt":               isOverworld && hasFoodAnimal,
			"farm":               isOverworld && hasMatureCrop,
			"gather_wood":        hasNearWood,
			"gather_ore":         hasNearOre,
			"explore":            true,
			"repair_structure":   hasDamagedStruct,
			"bridge_gap":         canBridgeNow,
			"build_stairs":       canStairNow,
			"expedition_advance": hasPlanTgt,
		}
		var validMaskBits uint32
		validList := make([]string, 0, len(nnGoalActionKinds))
		for i, k := range nnGoalActionKinds {
			if validNNMask[k] {
				validMaskBits |= 1 << uint(i)
				if failedGoals[k] == 0 {
					validList = append(validList, k)
				}
			}
		}

		// All decisions flow through the action-masked learned GoalNet (with epsilon exploration over
		// physically possible actions); GOAP/IAUS remains only as a fallback when no neural net is loaded.
		applyActionChoice := func(kind, by string) {
			chosenBy = by
			switch kind {
			case "craft_tool":
				tgt := "stone"
				if dim == "the_nether" {
					tgt = "basalt"
				}
				goal = CruiseGoalCandidate{Kind: "craft_tool", Target: tgt, Weight: 86}
			case "gather_wood":
				tgt := "log"
				if dim == "the_nether" {
					tgt = "crimson_stem"
				}
				goal = CruiseGoalCandidate{Kind: "gather", Target: tgt, Weight: 74}
			case "gather_ore":
				tgt := "iron_ore"
				if dim == "the_nether" {
					tgt = "nether_quartz_ore"
				}
				goal = CruiseGoalCandidate{Kind: "gather", Target: tgt, Weight: 75}
			default:
				goal = CruiseGoalCandidate{Kind: kind, Weight: 80}
			}
		}
		// PredictNeuralGoalScoresMasked only returns scores for a validated model + enabled meta.
		// Without one, the IAUS/GOAP rule goal stays in control and no shadow inference runs.
		if nnProbs := PredictNeuralGoalScoresMasked(obsVec, validNNMask); nnProbs != nil {
			for k, p := range nnProbs {
				if p > nnTopProb {
					nnTopProb = p
					nnTopKind = k
				}
			}
			if len(validList) > 1 && rand.Float64() < gp.ExploreEpsilon {
				pick := validList[rand.Intn(len(validList))]
				applyActionChoice(pick, "explore")
			} else if nnTopKind != "" && failedGoals[nnTopKind] == 0 {
				applyActionChoice(nnTopKind, "nn")
			}
		}

		beforeInvVal := 0.0
		for _, su := range scoredInv {
			beforeInvVal += su.AssetValue
		}
		beforeStepY := bp.Y
		beforeStepHP := hp
		beforeStepFood := food
		beforeStepSat := sat
		beforeStepUsed := usedSlots
		epID := fmt.Sprintf("%s-%s", id, dim)

		// Record complete versioned MDP transition (obs, next_obs, raw deltas) into telemetry.db.
		// Strictly at most ONE transition trace per cycle (same obsVec must never emit duplicate traces),
		// and resample all dynamic spatial features around nbp for a true next_obs!
		tracedThisCycle := false
		logTrace := func(act string, reward float32) {
			if tracedThisCycle {
				return
			}
			tracedThisCycle = true
			var nextObs [nnGoalObsDim]float32
			hasNext := false
			var deltaInvVal float32
			deltaY := 0
			var deltaHP, deltaFood, deltaSat float32
			deltaSlots := 0
			var nextBP motion.BlockPos
			if tb.World != nil {
				nx, ny, nz := tb.World.Pos()
				nbp := motion.BlockPos{X: int(math.Floor(nx)), Y: int(math.Floor(ny)), Z: int(math.Floor(nz))}
				ndim := tb.World.DimName()
				nIsOverworld := ndim == "overworld"
				tb.World.Mu.RLock()
				nhp := tb.World.Health
				nfood := tb.World.Food
				nsat := tb.World.Saturation
				ninv := tb.World.Inv
				nday := tb.World.DayTime
				tb.World.Mu.RUnlock()
				nscored := ScoreInventorySlots(ninv)
				afterInvVal := 0.0
				nlow := 100.0
				for _, su := range nscored {
					afterInvVal += su.AssetValue
					if su.CarryUtility < nlow {
						nlow = su.CarryUtility
					}
				}
				nextBP = nbp
				deltaInvVal = float32(math.Round((afterInvVal-beforeInvVal)*10) / 10)
				deltaY = nbp.Y - beforeStepY
				deltaHP = float32(math.Round(float64(nhp-beforeStepHP)*10) / 10)
				deltaFood = float32(nfood - beforeStepFood)
				deltaSat = float32(math.Round(float64(nsat-beforeStepSat)*10) / 10)
				deltaSlots = tb.InventoryUsedSlots() - beforeStepUsed
				nunder, _ := motion.IsUnderground(tb.World, nbp)
				nNight := nIsOverworld && ((nday%24000+24000)%24000) >= 12500 && ((nday%24000+24000)%24000) <= 23000
				nHasTable := len(tb.findBlocksByKeyword("crafting_table", 12, 1)) > 0
				nHasFurnace := len(tb.findBlocksByKeyword("furnace", 12, 1)) > 0
				nHasChest := false
				if tb.WorldMem != nil {
					if poi, ok := tb.WorldMem.FindNearestFiltered(ndim, nx, ny, nz, "chest", "", 48, func(p POI) bool {
						return !tb.IsChestFullRecently(p.Pos)
					}); ok {
						nHasChest = !tb.IsChestFullRecently(poi.Pos)
					}
				}
				_, nHasDrop := tb.findNearbySafeDrop(7.0)
				_, _, nHasAnimal := tb.findNearestFoodAnimal(32.0)
				nHasCrop := nIsOverworld && !nunder && tb.hasNearbyMatureCrop(nbp, 12)
				nOreProbe, nWoodProbe := "iron_ore", "log"
				if ndim == "the_nether" {
					nOreProbe, nWoodProbe = "nether_quartz_ore", "crimson_stem"
				}
				nHasOre := len(tb.findGatherPositions(nOreProbe, 12, 1)) > 0
				if !nHasOre && nIsOverworld {
					nHasOre = len(tb.findGatherPositions("coal_ore", 12, 1)) > 0
				}
				nHasWood := len(tb.findGatherPositions(nWoodProbe, 12, 1)) > 0
				nHostileDist := 40.0
				if nh := tb.findNearestHostile(40, ""); nh != nil {
					nHostileDist = dist3(nx, ny, nz, nh.X, nh.Y, nh.Z)
				}
				nextObs = ExtractGoalFeatures(
					ndim, nhp, float32(nfood), nsat, nbp, nunder, nNight,
					ninv, tb.World.InvSummary(), tb.InventoryUsedSlots(), nlow,
					nHasTable, nHasFurnace, nHasChest, nHasDrop,
					nHasAnimal, nHasCrop, nHasOre, nHasWood, nHostileDist,
					tb.probeGoalExtraFeatures(nbp, focus),
				)
				hasNext = true
			}
			durMs := time.Since(stepStart).Milliseconds()
			// Outcome-aligned reward adjustment for data collection:
			// raw_reward captures action-level success; outcome terms reward inventory/HP/food gains
			// and penalize repeated no-progress behavior (e.g. same gather/pickup/explore loop in place).
			rawReward := reward
			adjReward := rawReward
			if deltaInvVal > 0 {
				adjReward += float32(math.Min(1.5, float64(deltaInvVal)*0.04))
			} else if deltaInvVal < -1 {
				adjReward += float32(math.Max(-1.0, float64(deltaInvVal)*0.03))
			}
			adjReward += float32(math.Max(-1.5, math.Min(1.0, float64(deltaHP)*0.20)))
			adjReward += float32(math.Max(-0.8, math.Min(0.8, float64(deltaFood)*0.08)))
			movedHoriz := 0.0
			if hasNext {
				movedHoriz = math.Hypot(float64(nextBP.X-bp.X), float64(nextBP.Z-bp.Z))
			}
			if act == lastTraceAct && math.Abs(float64(deltaInvVal)) < 0.05 && math.Abs(float64(deltaY)) < 1 && movedHoriz < 1.0 {
				repeatNoProgress++
				adjReward -= float32(math.Min(1.5, 0.35*float64(repeatNoProgress)))
			} else {
				repeatNoProgress = 0
			}
			if rawReward < 0 {
				adjReward = rawReward
			}
			if adjReward < -3 {
				adjReward = -3
			}
			if adjReward > 4 {
				adjReward = 4
			}
			metaMap := map[string]any{
				"rule_goal": ruleGoalKind, "chosen_by": chosenBy, "nn_top": nnTopKind,
				"nn_prob": math.Round(nnTopProb*1000) / 1000, "focus": focus,
				"raw_reward": rawReward, "reward": adjReward, "repeat_no_progress": repeatNoProgress,
				"delta_food": deltaFood, "delta_sat": deltaSat, "delta_slots": deltaSlots,
				"pos": [3]int{nextBP.X, nextBP.Y, nextBP.Z}, "cycle": cycle,
			}
			metaBytes, _ := json.Marshal(metaMap)
			telemetry.EmitRLTraceFull(telemetry.RLTraceRecord{
				Source:      "auto",
				Dim:         dim,
				EpisodeID:   epID,
				ChosenBy:    chosenBy,
				PolicyVer:   "moow-v2",
				ValidMask:   validMaskBits,
				Obs:         obsVec,
				HasNextObs:  hasNext,
				NextObs:     nextObs,
				Action:      act,
				Reward:      adjReward,
				DeltaInvVal: deltaInvVal,
				DeltaY:      deltaY,
				DeltaHP:     deltaHP,
				DeltaFood:   deltaFood,
				DeltaSat:    deltaSat,
				DeltaSlots:  deltaSlots,
				MetaJSON:    string(metaBytes),
				Done:        ctx.Err() != nil,
				OK:          rawReward >= 0,
				DurMs:       durMs,
			})
			lastTraceAct = act
			telemetry.Emit("auto_step", map[string]any{
				"cycle":       cycle,
				"dim":         dim,
				"pos":         [3]int{bp.X, bp.Y, bp.Z},
				"hp":          math.Round(float64(hp)*10) / 10,
				"food":        food,
				"inv_used":    usedSlots,
				"underground": underground,
				"has_chest":   hasNearbyChest,
				"rule_goal":   ruleGoalKind,
				"rule_weight": math.Round(ruleGoalWeight*10) / 10,
				"nn_top_goal": nnTopKind,
				"nn_top_prob": math.Round(nnTopProb*1000) / 1000,
				"chosen_goal": goal.Kind,
				"action":      act,
				"reward":      adjReward,
				"dur_ms":      durMs,
				"focus":       focus,
			})
		}

		switch goal.Kind {
		case "eat":
			tr.updateProgress(id, actions, 0, "自动补充食物")
			tb.runPhysicalStep(ctx, "use", map[string]any{"action": "eat"})
			logTrace("eat", 2.0)
			actions++
			continue

		case "escape_surface":
			tr.updateProgress(id, actions, 0, "检测到处于地底，优先寻路返回地面")
			beforeY := bp.Y
			tb.ActionMu.Lock()
			escRes := tb.Ctrl.GotoGoal(ctx, motion.NewGoalSurface(tb.World, bp.Y), nil, 0, 14*time.Second)
			tb.ActionMu.Unlock()
			_, curY, _ := tb.World.Pos()
			afterY := int(math.Floor(curY))
			afterUnder, _ := motion.IsUnderground(tb.World, motion.BlockPos{X: bp.X, Y: afterY, Z: bp.Z})
			dyGain := afterY - beforeY
			if !afterUnder || dyGain >= 2 {
				var rew float32
				if !afterUnder {
					rew = 2.5
					lastEscapeRewardAt = time.Now()
				} else if time.Since(lastEscapeRewardAt) >= 15*time.Second {
					rew = float32(dyGain) * 0.25
					if rew > 2.0 {
						rew = 2.0
					}
					lastEscapeRewardAt = time.Now()
				}
				logTrace("escape_surface", rew)
				actions++
				continue
			}
			// Fallback: try climbing straight upward (+8Y via dig/pillar) and NEVER fall through
			// into deep-cave ore gathering or blind cave exploration!
			logTrace("escape_surface", -1.0)
			if escRes.Reason != "interrupted_by_damage" {
				cx, cy, cz := tb.World.Pos()
				climbRes := tb.runPhysicalStep(ctx, "go", map[string]any{
					"x": math.Floor(cx), "y": math.Floor(cy) + 8, "z": math.Floor(cz), "radius": 2.0,
				})
				if okv, _ := climbRes["ok"].(bool); okv {
					actions++
					continue
				}
			}
			return "completed", fmt.Sprintf("地底返地表受阻(Y=%d)，交回大脑决策", afterY), tb.diffInvSafe(beforeInv)

		case "craft_tool":
			tr.updateProgress(id, actions, 0, "缺少趁手工具，按最优路径自动制作")
			tb.ActionMu.Lock()
			crafted, ok := tb.EnsureOptimalToolForTarget(ctx, goal.Target, 8)
			tb.ActionMu.Unlock()
			if ok && crafted != "" {
				tr.updateProgress(id, actions, 0, fmt.Sprintf("已现场制作 %s", crafted))
				logTrace("craft_tool", 3.0)
				prevGoalKind = "craft_tool"
				failedGoals["craft_tool"] = 0
				actions++
				continue
			}
			failedGoals["craft_tool"]++
			logTrace("craft_tool", -1.0)
			continue

		case "compress_inv":
			tr.updateProgress(id, actions, 0, "将批量矿石/煤炭 9 合 1 压缩省格")
			tb.ActionMu.Lock()
			blk, cnt, ok := tb.AutoCompressInventory(ctx)
			tb.ActionMu.Unlock()
			if ok && cnt > 0 {
				tr.updateProgress(id, actions, 0, fmt.Sprintf("已压缩为 %s×%d 腾出背包空间", blk, cnt))
				logTrace("compress_inv", 2.4)
				prevGoalKind = "compress_inv"
				failedGoals["compress_inv"] = 0
				actions++
				continue
			}
			failedGoals["compress_inv"]++
			logTrace("compress_inv", -1.0)
			continue

		case "expand_storage":
			tr.updateProgress(id, actions, 0, "附近箱满且有木材，就地造新箱扩容存物")
			tb.ActionMu.Lock()
			chestPos, ok := tb.ExpandStorageAndPlace(ctx)
			tb.ActionMu.Unlock()
			if ok {
				tr.updateProgress(id, actions, 0, fmt.Sprintf("已在 [%d,%d,%d] 扩容新箱并存物", chestPos[0], chestPos[1], chestPos[2]))
				beforeUsed := tb.InventoryUsedSlots()
				st, _, _ := tb.runStashTask(ctx, tr, id)
				afterUsed := tb.InventoryUsedSlots()
				if st == "completed" && afterUsed < beforeUsed {
					logTrace("expand_storage", 2.8)
					prevGoalKind = "expand_storage"
					failedGoals["expand_storage"] = 0
					actions++
					continue
				}
			}
			failedGoals["expand_storage"]++
			logTrace("expand_storage", -1.0)
			continue

		case "smelt_iron":
			if fuel, craftFurnace, ok := CanSmeltIronForTool(invMap, hasNearbyFurnace); ok {
				tr.updateProgress(id, actions, 0, "现场熔炼原铁升级工具")
				if craftFurnace {
					_ = tb.runPhysicalStep(ctx, "use", map[string]any{"action": "craft", "item": "furnace", "count": float64(1)})
				}
				// If no furnace is placed nearby yet, place our carried furnace on an adjacent solid block first!
				if !hasNearbyFurnace && tb.World.InvSummary()["furnace"] > 0 {
					for _, off := range [][3]int{{1, 0, 0}, {-1, 0, 0}, {0, 0, 1}, {0, 0, -1}} {
						tx, ty, tz := bp.X+off[0], bp.Y+off[1], bp.Z+off[2]
						if world.IsPassable(tb.World.GetBlockName(tx, ty, tz)) && world.IsSolid(tb.World.GetBlockName(tx, ty-1, tz)) {
							pr := tb.runPhysicalStep(ctx, "place", map[string]any{
								"item": "furnace", "x": float64(tx), "y": float64(ty), "z": float64(tz),
							})
							if okp, _ := pr["ok"].(bool); okp {
								break
							}
						}
					}
				}
				beforeIron := tb.World.InvSummary()["iron_ingot"]
				res := tb.runPhysicalStep(ctx, "use", map[string]any{"action": "smelt", "op": "put", "input": "raw_iron", "fuel": fuel, "count": float64(3)})
				if okv, _ := res["ok"].(bool); okv {
					// Wait interruptibly for smelting (~10s/ingot -> ~32s for 3) and take output before awarding reward!
					furnacePos, hasFPos := res["pos"].([3]int)
					waitEnd := time.Now().Add(32 * time.Second)
					for time.Now().Before(waitEnd) && ctx.Err() == nil {
						if abort, _ := tb.taskDeathOrCrisis(startDeath); abort {
							break
						}
						time.Sleep(1 * time.Second)
					}
					takeArgs := map[string]any{"action": "smelt", "op": "take"}
					if hasFPos {
						takeArgs["x"], takeArgs["y"], takeArgs["z"] = float64(furnacePos[0]), float64(furnacePos[1]), float64(furnacePos[2])
					}
					_ = tb.runPhysicalStep(ctx, "use", takeArgs)
					if tb.World.InvSummary()["iron_ingot"] > beforeIron {
						logTrace("smelt_iron", 2.5)
						failedGoals["smelt_iron"] = 0
						actions++
						continue
					}
				}
			}
			failedGoals["smelt_iron"]++
			logTrace("smelt_iron", -1.0)
			continue

		case "stash":
			tr.updateProgress(id, actions, 0, "按背包物品权重归类存箱")
			beforeUsed := tb.InventoryUsedSlots()
			st, _, _ := tb.runStashTask(ctx, tr, id)
			afterUsed := tb.InventoryUsedSlots()
			if st == "completed" && afterUsed < beforeUsed {
				freed := beforeUsed - afterUsed
				rew := float32(0.5 + 0.35*float64(freed))
				if rew > 2.5 {
					rew = 2.5
				}
				logTrace("stash", rew)
				prevGoalKind = "stash"
				failedGoals["stash"] = 0
				actions++
				continue
			}
			failedGoals["stash"]++
			logTrace("stash", -1.0)
			continue

		case "drop_clutter":
			tb.ActionMu.Lock()
			dropped, _, ok := tb.AutoDropLowestClutter(gp.TrashWeightCutoff)
			tb.ActionMu.Unlock()
			if ok {
				sessionDropped[dropped] = time.Now()
				tr.updateProgress(id, actions, 0, fmt.Sprintf("背包已满，丢弃低权重冗余物品 %s", dropped))
				logTrace("drop_clutter", 1.5)
				actions++
				continue
			}
			logTrace("drop_clutter", -1.0)
			continue

		case "pickup_drop":
			tr.updateProgress(id, actions, 0, "顺手拾取附近掉落物")
			prePickInv := tb.World.InvSummary()
			res := tb.runPhysicalStep(ctx, "go", map[string]any{
				"x": math.Floor(dropPos[0]), "y": math.Floor(dropPos[1]), "z": math.Floor(dropPos[2]),
				"radius": 0.65,
			})
			netFresh := 0
			if okv, _ := res["ok"].(bool); okv {
				postPickInv := tb.World.InvSummary()
				for item, cnt := range postPickInv {
					diff := cnt - prePickInv[item]
					if diff <= 0 {
						continue
					}
					if dt, wasDropped := sessionDropped[item]; wasDropped && time.Since(dt) <= 90*time.Second {
						continue
					}
					netFresh += diff
				}
			}
			if netFresh > 0 {
				logTrace("pickup_drop", 1.6)
				prevGoalKind = "pickup_drop"
				failedGoals["pickup_drop"] = 0
				actions++
				continue
			}
			// Reached the spot but the drop was not collected (unreachable/stale/own drop): count a
			// failure so IAUS exponential backoff stops re-picking the same inaccessible stack forever.
			failedGoals["pickup_drop"]++
			logTrace("pickup_drop", -0.5)
			continue

		case "hunt":
			st, _, _ := tb.runHuntTask(ctx, tr, id, 2, 32)
			if st == "completed" {
				logTrace("hunt", 2.0)
				failedGoals["hunt"] = 0
				actions++
				continue
			}
			failedGoals["hunt"]++
			logTrace("hunt", -0.8)
			continue

		case "repair_structure":
			if hasDamagedStruct {
				tr.updateProgress(id, actions, 0, fmt.Sprintf("自动修补附近受损建筑 %s", damagedSt.ID))
				res := tb.runPhysicalStep(ctx, "build", map[string]any{"shape": "repair", "id": damagedSt.ID, "radius": float64(64)})
				if rep, _ := res["repaired"].(int); rep > 0 {
					logTrace("repair_structure", float32(math.Min(2.8, 1.2+0.2*float64(rep))))
					failedGoals["repair_structure"] = 0
					actions++
					continue
				}
			}
			failedGoals["repair_structure"]++
			logTrace("repair_structure", -0.8)
			continue

		case "bridge_gap":
			bridgeDir := ""
			if hasPlanTgt {
				ddx, ddz := planTgt[0]-bp.X, planTgt[2]-bp.Z
				if absIntLocal(ddx) >= absIntLocal(ddz) {
					if ddx >= 0 {
						bridgeDir = "east"
					} else {
						bridgeDir = "west"
					}
				} else if ddz >= 0 {
					bridgeDir = "south"
				} else {
					bridgeDir = "north"
				}
			}
			st, _, _ := tb.runBridgeTask(ctx, tr, id, bridgeDir, 8)
			if st == "completed" {
				logTrace("bridge_gap", 2.4)
				failedGoals["bridge_gap"] = 0
				actions++
				continue
			}
			failedGoals["bridge_gap"]++
			logTrace("bridge_gap", -1.0)
			continue

		case "build_stairs":
			stairVert := "up"
			stairDir := ""
			if hasPlanTgt {
				if planTgt[1] < bp.Y {
					stairVert = "down"
				}
				ddx, ddz := planTgt[0]-bp.X, planTgt[2]-bp.Z
				if absIntLocal(ddx) >= absIntLocal(ddz) {
					if ddx >= 0 {
						stairDir = "east"
					} else {
						stairDir = "west"
					}
				} else if ddz >= 0 {
					stairDir = "south"
				} else {
					stairDir = "north"
				}
			}
			st, _, _ := tb.runStairTask(ctx, tr, id, stairDir, stairVert, 4, "")
			if st == "completed" {
				logTrace("build_stairs", 2.5)
				failedGoals["build_stairs"] = 0
				actions++
				continue
			}
			failedGoals["build_stairs"]++
			logTrace("build_stairs", -1.0)
			continue

		case "expedition_advance":
			if hasPlanTgt {
				tr.updateProgress(id, actions, 0, fmt.Sprintf("沿主线计划向目标 [%d,%d,%d] 推进", planTgt[0], planTgt[1], planTgt[2]))
				res := tb.runPhysicalStep(ctx, "go", map[string]any{
					"x": float64(planTgt[0]), "y": float64(planTgt[1]), "z": float64(planTgt[2]),
				})
				movedDist, _ := res["moved"].(float64)
				if okv, _ := res["ok"].(bool); okv || movedDist >= 3.0 {
					logTrace("expedition_advance", 2.3)
					failedGoals["expedition_advance"] = 0
					actions++
					continue
				}
			}
			failedGoals["expedition_advance"]++
			logTrace("expedition_advance", -0.8)
			continue
		}

		// Overworld mature crop check when on surface
		if isOverworld && !underground && hasMatureCrop && (focus == "farm" || focus == "survival") {
			st, summary, _ := tb.runFarmTask(ctx, tr, id, "wheat", 14)
			if st == "completed" && strings.Contains(summary, "收割") {
				logTrace("farm", 2.0)
				actions++
				continue
			}
			logTrace("farm", -0.5)
		}

		// Weighted gather attempt (near cluster <= 12 first, then full radius, auto-crafting tools as needed)
		var gatherList []string
		if goal.Kind == "gather" && goal.Target != "" {
			gatherList = append(gatherList, goal.Target)
		}
		if dim == "the_nether" {
			gatherList = append(gatherList, "nether_quartz_ore", "nether_gold_ore", "crimson_stem", "warped_stem")
		} else {
			gatherList = append(gatherList, "iron_ore", "coal_ore", "log")
		}

		gatherList = filterGatherForFocus(focus, gatherList)
		gathered := false
		gatheredKind := "gather_ore"
		seenTgt := make(map[string]bool)
		for _, searchRad := range []int{12, radius} {
			if searchRad > radius {
				searchRad = radius
			}
			for _, tgt := range gatherList {
				if ctx.Err() != nil || seenTgt[tgt] {
					continue
				}
				positions := tb.findGatherPositions(tgt, searchRad, 4)
				if len(positions) == 0 {
					continue
				}
				seenTgt[tgt] = true
				if firstBlk := tb.World.GetBlockName(positions[0][0], positions[0][1], positions[0][2]); firstBlk != "" {
					tb.ActionMu.Lock()
					_, _ = tb.EnsureOptimalToolForTarget(ctx, firstBlk, len(positions))
					tb.ActionMu.Unlock()
				}
				tr.updateProgress(id, actions, 0, fmt.Sprintf("巡航采集 %s", tgt))
				res := tb.runPhysicalStep(ctx, "dig", map[string]any{
					"positions": positionsToAny(positions),
				})
				dugCount := countDugResult(res)
				if strings.Contains(tgt, "log") || strings.Contains(tgt, "stem") {
					gatheredKind = "gather_wood"
				} else {
					gatheredKind = "gather_ore"
				}
				if dugCount > 0 {
					logTrace(gatheredKind, float32(math.Min(2.4, 0.6+0.45*float64(dugCount))))
					actions += dugCount
					gathered = true
					break
				}
				logTrace(gatheredKind, -0.5)
				for _, p := range positions {
					tb.MarkBlockFailed(p[0], p[1], p[2])
				}
			}
			if gathered || searchRad == radius {
				break
			}
		}
		if gathered {
			continue
		}

		// Maintenance: nothing else to do -> keep registered houses/farms healthy (holes, missing windows, trampled soil).
		if (focus == "base" || focus == "build" || focus == "farm" || focus == "survival") && hasDamagedStruct {
			res := tb.runPhysicalStep(ctx, "build", map[string]any{"shape": "repair", "id": damagedSt.ID, "radius": float64(64)})
			if rep, _ := res["repaired"].(int); rep > 0 {
				logTrace("repair_structure", 2.0)
				actions++
				continue
			}
		}

		tr.updateProgress(id, actions, 0, "巡航探索周边地形")
		res := tb.runPhysicalStep(ctx, "go", map[string]any{"mode": "explore"})
		if okv, _ := res["ok"].(bool); okv {
			logTrace("explore", 1.0)
			actions++
		} else {
			logTrace("explore", -0.5)
		}
	}
	if actions == 0 {
		return "failed", "自主巡航未完成任何有效动作", tb.diffInvSafe(beforeInv)
	}
	return "completed", fmt.Sprintf("自主巡航一轮完成（共执行 %d 项动作）", actions), tb.diffInvSafe(beforeInv)
}

func (tb *Toolbox) hasNearbyMatureCrop(bp motion.BlockPos, radius int) bool {
	if tb.World == nil {
		return false
	}
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	for dx := -radius; dx <= radius; dx++ {
		for dz := -radius; dz <= radius; dz++ {
			for dy := -4; dy <= 4; dy++ {
				bx, by, bz := bp.X+dx, bp.Y+dy, bp.Z+dz
				b := tb.World.GetBlockNameLocked(bx, by, bz)
				if b != "wheat" && b != "carrots" && b != "potatoes" && b != "beetroots" {
					continue
				}
				if _, isMature, ok := proto.LookupCropAge(tb.World.GetBlockStateLocked(bx, by, bz)); ok && isMature {
					return true
				}
			}
		}
	}
	return false
}

func (tb *Toolbox) hasAdjacentPlaceSpot(bp motion.BlockPos) bool {
	if tb.World == nil {
		return false
	}
	for _, d := range [][3]int{{1, 0, 0}, {-1, 0, 0}, {0, 0, 1}, {0, 0, -1}, {1, 0, 1}, {-1, 0, -1}, {1, 0, -1}, {-1, 0, 1}} {
		tx, ty, tz := bp.X+d[0], bp.Y+d[1], bp.Z+d[2]
		if world.IsAir(tb.World.GetBlockName(tx, ty, tz)) && world.IsSolid(tb.World.GetBlockName(tx, ty-1, tz)) {
			return true
		}
	}
	return false
}

func (tb *Toolbox) runStashTask(ctx context.Context, tr *TaskRunner, id string, explicit ...[]chestTransferReq) (string, string, map[string]int) {
	if tb.World == nil {
		return "failed", "world_not_ready", nil
	}
	tb.World.Mu.RLock()
	startDeath := tb.World.DeathSeq
	invCopy := tb.World.Inv
	tb.World.Mu.RUnlock()
	beforeInv := tb.World.InvSummary()

	reqs := ComputeStashPlan(invCopy)
	if len(explicit) > 0 && len(explicit[0]) > 0 {
		reqs = explicit[0]
	}
	if len(reqs) == 0 {
		return "completed", "背包已很整洁，暂无多余杂物或旧工具可存", nil
	}
	if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
		return "cancelled", why, nil
	}

	// Find nearest NON-FULL chest (skipping chests confirmed full within last 5 minutes).
	chestArgs := map[string]any{"action": "chest", "op": "put"}
	itemsAny := make([]any, 0, len(reqs))
	for _, r := range reqs {
		itemsAny = append(itemsAny, map[string]any{"item": r.Item, "count": float64(r.Count)})
	}
	chestArgs["items"] = itemsAny

	if tb.WorldMem != nil {
		px, py, pz := tb.World.Pos()
		poi, ok := tb.WorldMem.FindNearestFiltered(tb.World.DimName(), px, py, pz, "chest", "", 48, func(p POI) bool {
			return !tb.IsChestFullRecently(p.Pos)
		})
		if !ok {
			return "failed", "附近已记忆箱子均近期已满，跳过空刷存箱", nil
		}
		chestArgs["x"] = float64(poi.Pos[0])
		chestArgs["y"] = float64(poi.Pos[1])
		chestArgs["z"] = float64(poi.Pos[2])
	}

	tr.updateProgress(id, 0, 1, fmt.Sprintf("前往箱子存入 %d 类多余物品", len(reqs)))
	res := tb.runPhysicalStep(ctx, "use", chestArgs)
	if okv, _ := res["ok"].(bool); okv {
		tr.updateProgress(id, 1, 1, "背包整理存箱完成")
		return "completed", fmt.Sprintf("已将多余杂物/旧工具存入箱子（当前背包 %d/36 格）", tb.InventoryUsedSlots()), tb.diffInvSafe(beforeInv)
	}
	reason, _ := res["reason"].(string)
	return "failed", fmt.Sprintf("自动存箱失败: %s", reason), tb.diffInvSafe(beforeInv)
}

func isFoodAnimal(typeName string) bool {
	switch typeName {
	case "cow", "pig", "sheep", "chicken", "rabbit", "mooshroom":
		return true
	}
	return false
}

func (tb *Toolbox) findNearestFoodAnimal(radius float64) (string, [3]float64, bool) {
	if tb.World == nil {
		return "", [3]float64{}, false
	}
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	bestD := radius
	bestName := ""
	var bestPos [3]float64
	found := false
	for _, e := range tb.World.Entities {
		if e == nil || e.ID == tb.World.EntityID || !isFoodAnimal(e.TypeName) {
			continue
		}
		d := dist3(px, py, pz, e.X, e.Y, e.Z)
		if d < bestD {
			bestD = d
			bestName = e.TypeName
			bestPos = [3]float64{e.X, e.Y, e.Z}
			found = true
		}
	}
	return bestName, bestPos, found
}

// foodAnimalNearbySummary returns factual counts of loaded food animals within radius for the brain to judge.
func (tb *Toolbox) foodAnimalNearbySummary(radius float64) string {
	if tb.World == nil {
		return ""
	}
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	counts := map[string]int{}
	total := 0
	for _, e := range tb.World.Entities {
		if e == nil || e.ID == tb.World.EntityID || !isFoodAnimal(e.TypeName) {
			continue
		}
		if dist3(px, py, pz, e.X, e.Y, e.Z) <= radius {
			counts[e.TypeName]++
			total++
		}
	}
	if total == 0 {
		return fmt.Sprintf("半径 %.0f 格内当前没有加载到的食用动物", radius)
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s×%d", k, counts[k]))
	}
	return fmt.Sprintf("半径 %.0f 格内食用动物：%s（共 %d 只，猎杀哪些由你判断）", radius, strings.Join(parts, "/"), total)
}

func slotDescCount(desc string) int {
	desc = strings.TrimSpace(desc)
	if desc == "" {
		return 0
	}
	if i := strings.LastIndex(desc, "×"); i >= 0 && i+1 < len(desc) {
		if n, err := strconv.Atoi(strings.TrimSpace(desc[i+len("×"):])); err == nil {
			return n
		}
	}
	return 0
}

func runSmeltResCount(res map[string]any, key string) int {
	switch v := res[key].(type) {
	case int:
		return v
	case int32:
		return int(v)
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

func (tb *Toolbox) runSmeltTask(ctx context.Context, tr *TaskRunner, id, itemKw, fuelKw string, count, fuelCount int, targetPos *[3]int) (string, string, map[string]int) {
	if tb.World == nil || tb.Ctrl == nil {
		return "failed", "world_not_ready", nil
	}
	tb.World.Mu.RLock()
	startDeath := tb.World.DeathSeq
	dim := tb.World.DimName()
	tb.World.Mu.RUnlock()
	beforeInv := tb.World.InvSummary()

	bx, by, bz := 0, 0, 0
	found := false
	if targetPos != nil {
		bx, by, bz = targetPos[0], targetPos[1], targetPos[2]
		if !world.IsFurnace(tb.World.GetBlockName(bx, by, bz)) {
			return "failed", fmt.Sprintf("目标坐标 [%d,%d,%d] 不是熔炉/高炉/烟熏炉", bx, by, bz), nil
		}
		found = true
	}
	if !found {
		if cands := tb.findBlocksMatching(world.IsFurnace, 20, 1); len(cands) > 0 {
			bx, by, bz = cands[0][0], cands[0][1], cands[0][2]
			found = true
		}
	}
	if !found {
		return "failed", fmt.Sprintf("当前维度(%s) 20 格内没有找到熔炉，请先走到熔炉旁或传 to:[x,y,z]", dim), nil
	}
	// Resolve the actual smeltable item name in inventory via keyword matching (exact name preferred).
	normKw := normalizeItemKeyword(itemKw)
	matchedItem := ""
	avail := 0
	keys := make([]string, 0, len(beforeInv))
	for k := range beforeInv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k == normKw {
			matchedItem = k
			avail = beforeInv[k]
			break
		}
	}
	if matchedItem == "" {
		for _, k := range keys {
			if matchesItemKeyword(k, normKw) && beforeInv[k] > 0 {
				matchedItem = k
				avail = beforeInv[k]
				break
			}
		}
	}
	if matchedItem == "" || avail <= 0 {
		return "failed", fmt.Sprintf("背包里没有可烧炼的 %s", itemKw), nil
	}
	want := count
	if want <= 0 || want > avail {
		want = avail
	}
	if want > 64 {
		want = 64
	}

	furnaceArgs := func(op string, extra map[string]any) map[string]any {
		m := map[string]any{
			"action": "smelt", "op": op,
			"x": float64(bx), "y": float64(by), "z": float64(bz),
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	checkAbort := func() (bool, string) {
		if ctx.Err() != nil {
			return true, "熔炼任务被取消"
		}
		if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
			return true, why
		}
		return false, ""
	}

	// Walk to furnace if needed (useSmelt itself requires within ~12 blocks to find it when coords given).
	px, py, pz := tb.World.Pos()
	if dist3(px, py, pz, float64(bx)+0.5, float64(by), float64(bz)+0.5) > 40 {
		tr.updateProgress(id, 0, 3, fmt.Sprintf("前往熔炉 [%d,%d,%d]", bx, by, bz))
		goRes := tb.runPhysicalStep(ctx, "go", map[string]any{"x": float64(bx), "y": float64(by), "z": float64(bz)})
		if abort, why := checkAbort(); abort {
			return "cancelled", why, tb.diffInvSafe(beforeInv)
		}
		px, py, pz = tb.World.Pos()
		if dist3(px, py, pz, float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5) > 5.5 {
			if okv, _ := goRes["ok"].(bool); !okv {
				reason, _ := goRes["reason"].(string)
				return "failed", fmt.Sprintf("无法到达熔炉 [%d,%d,%d] (%s)", bx, by, bz, reason), tb.diffInvSafe(beforeInv)
			}
		}
	}

	tr.updateProgress(id, 0, 3, fmt.Sprintf("装入 %s×%d", matchedItem, want))
	putIn := tb.runPhysicalStep(ctx, "use", furnaceArgs("put", map[string]any{
		"item": matchedItem, "slot": "input", "count": float64(want),
	}))
	if okv, _ := putIn["ok"].(bool); !okv {
		reason, _ := putIn["reason"].(string)
		hint, _ := putIn["hint"].(string)
		return "failed", fmt.Sprintf("装入熔炉输入槽失败(%s): %s", reason, hint), tb.diffInvSafe(beforeInv)
	}
	if fuelKw != "" {
		tr.updateProgress(id, 0, 3, fmt.Sprintf("添加燃料 %s×%d", fuelKw, fuelCount))
		putFuel := tb.runPhysicalStep(ctx, "use", furnaceArgs("put", map[string]any{
			"item": fuelKw, "slot": "fuel", "count": float64(fuelCount),
		}))
		if okv, _ := putFuel["ok"].(bool); !okv {
			// Existing fuel in slot that is full/different is not fatal; inspect will tell us if burning can proceed.
			if r, _ := putFuel["reason"].(string); r != "slot_full" && r != "slot_occupied" {
				hint, _ := putFuel["hint"].(string)
				return "failed", fmt.Sprintf("添加燃料失败(%s): %s", r, hint), tb.diffInvSafe(beforeInv)
			}
		}
	}

	tr.updateProgress(id, 1, 3, fmt.Sprintf("等待熔炼 %s 完成...", matchedItem))
	smelted := 0
	noProgress := 0
	lastInputCount := -1
	lastOutputDesc := ""
	for {
		if abort, why := checkAbort(); abort {
			return "cancelled", why, tb.diffInvSafe(beforeInv)
		}
		insp := tb.runPhysicalStep(ctx, "use", furnaceArgs("inspect", nil))
		if okv, _ := insp["ok"].(bool); !okv {
			reason, _ := insp["reason"].(string)
			return "failed", fmt.Sprintf("检查熔炉失败(%s)", reason), tb.diffInvSafe(beforeInv)
		}
		inputDesc, _ := insp["input"].(string)
		outputDesc, _ := insp["output"].(string)
		fuelDesc, _ := insp["fuel"].(string)
		outCnt := slotDescCount(outputDesc)
		inCnt := slotDescCount(inputDesc)
		if outCnt > 0 {
			take := tb.runPhysicalStep(ctx, "use", furnaceArgs("take", nil))
			if okv, _ := take["ok"].(bool); !okv {
				reason, _ := take["reason"].(string)
				hint, _ := take["hint"].(string)
				return "failed", fmt.Sprintf("取出熔炉产物失败(%s): %s（已取出 %d）", reason, hint, smelted), tb.diffInvSafe(beforeInv)
			}
			cnt := runSmeltResCount(take, "count")
			if cnt <= 0 {
				cnt = outCnt
			}
			smelted += cnt
			tr.updateProgress(id, 2, 3, fmt.Sprintf("已取出 %s×%d（累计 %d）", matchedItem, cnt, smelted))
			noProgress = 0
			lastInputCount = -1
			lastOutputDesc = ""
			continue
		}
		if inCnt == 0 {
			break // no input left and no output waiting
		}
		// Track whether furnace is actually making progress; if fuel slot empty and progress frozen,
		// stop quickly with need_fuel instead of burning the whole task timeout.
		if inCnt == lastInputCount && outputDesc == lastOutputDesc {
			noProgress++
		} else {
			noProgress = 0
		}
		lastInputCount = inCnt
		lastOutputDesc = outputDesc
		if fuelDesc == "" && noProgress >= 2 && smelted == 0 {
			// Try adding one more fuel unit if available and requested/known.
			if fuelKw != "" {
				putFuel := tb.runPhysicalStep(ctx, "use", furnaceArgs("put", map[string]any{
					"item": fuelKw, "slot": "fuel", "count": float64(fuelCount),
				}))
				if okv, _ := putFuel["ok"].(bool); okv {
					noProgress = 0
					continue
				}
			}
			return "failed", fmt.Sprintf("熔炉没有燃料/火已熄灭，剩余 %s×%d 未烧完", matchedItem, inCnt), tb.diffInvSafe(beforeInv)
		}
		wait := 800 * time.Millisecond
		if eta, ok := insp["eta_seconds"].(int); ok && eta > 0 && eta < 2 {
			wait = 400 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return "cancelled", "熔炼任务被取消", tb.diffInvSafe(beforeInv)
		case <-time.After(wait):
		}
	}

	delta := tb.diffInvSafe(beforeInv)
	if smelted > 0 {
		return "completed", fmt.Sprintf("熔炼完成：%s 共烧好并取出 %d 个", matchedItem, smelted), delta
	}
	return "completed", fmt.Sprintf("熔炼任务结束：%s 未产出新物品（熔炉输入可能已被清空或无燃料）", matchedItem), delta
}

func (tb *Toolbox) runRecoverTask(ctx context.Context, tr *TaskRunner, id string, pos [3]int, radius int, equip bool) (string, string, map[string]int) {
	if tb.World == nil {
		return "failed", "world_not_ready", nil
	}
	tb.World.Mu.RLock()
	startDeath := tb.World.DeathSeq
	tb.World.Mu.RUnlock()
	beforeInv := tb.World.InvSummary()
	px, py, pz := tb.World.Pos()
	tx, ty, tz := float64(pos[0])+0.5, float64(pos[1]), float64(pos[2])+0.5
	dist := dist3(px, py, pz, tx, ty, tz)

	if dist > 2.5 {
		tr.updateProgress(id, 0, 3, fmt.Sprintf("前往死亡点 [%d,%d,%d] (%.0f 格)", pos[0], pos[1], pos[2], dist))
		goRes := tb.runPhysicalStep(ctx, "go", map[string]any{
			"x": float64(pos[0]), "y": float64(pos[1]), "z": float64(pos[2]),
		})
		if ctx.Err() != nil {
			return "cancelled", "前往死亡点途中被取消", tb.diffInvSafe(beforeInv)
		}
		if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
			return "cancelled", why, tb.diffInvSafe(beforeInv)
		}
		// If travel failed and we are still far outside the pickup radius, report factual failure
		// instead of scanning current surroundings for unrelated drops.
		px, py, pz = tb.World.Pos()
		if dist3(px, py, pz, tx, ty, tz) > float64(radius) {
			if okv, _ := goRes["ok"].(bool); !okv {
				reason, _ := goRes["reason"].(string)
				if reason == "" {
					reason = "unknown"
				}
				return "failed", fmt.Sprintf("无法到达死亡点 [%d,%d,%d]（%s），距离仍 %.0f 格，未开始拾取", pos[0], pos[1], pos[2], reason, dist3(px, py, pz, tx, ty, tz)), tb.diffInvSafe(beforeInv)
			}
		}
	}

	tr.updateProgress(id, 1, 3, fmt.Sprintf("批量清扫死亡点 %.0f 格内全部掉落物", float64(radius)))
	pickRes := tb.runPhysicalStep(ctx, "go", map[string]any{"mode": "pickup", "radius": float64(radius)})
	if ctx.Err() != nil {
		return "cancelled", "清扫掉落物途中被取消", tb.diffInvSafe(beforeInv)
	}
	if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
		return "cancelled", why, tb.diffInvSafe(beforeInv)
	}

	tr.updateProgress(id, 2, 3, "自动穿回最好的护甲与盾牌")
	var upgraded []string
	if equip {
		tb.ActionMu.Lock()
		upgraded = tb.AutoEquipBestGear()
		tb.ActionMu.Unlock()
	}

	delta := tb.diffInvSafe(beforeInv)
	pickedCount := 0
	if v, ok := pickRes["picked_count"].(int); ok {
		pickedCount = v
	}
	parts := []string{}
	if pickedCount > 0 {
		parts = append(parts, fmt.Sprintf("扫回 %d 处掉落物", pickedCount))
	} else {
		reason, _ := pickRes["reason"].(string)
		if reason == "no_dropped_item" {
			parts = append(parts, "到达后未发现仍在场的掉落物（可能已过 5 分钟消失或掉进岩浆/虚空）")
		} else if reason != "" {
			parts = append(parts, "批量拾取结束("+reason+")")
		} else {
			parts = append(parts, "批量拾取完成")
		}
	}
	if len(upgraded) > 0 {
		parts = append(parts, "自动穿回："+strings.Join(upgraded, "、"))
	}
	if equip && len(upgraded) == 0 {
		parts = append(parts, "装备槽已是最优/无可穿回装备")
	}
	if delta != nil {
		parts = append(parts, fmt.Sprintf("背包变化：%d 类物品", len(delta)))
	}
	return "completed", fmt.Sprintf("死亡点 [%d,%d,%d] 回收完成：%s", pos[0], pos[1], pos[2], strings.Join(parts, "；")), delta
}

func (tb *Toolbox) runHuntTask(ctx context.Context, tr *TaskRunner, id string, count, radius int) (string, string, map[string]int) {
	if tb.World == nil {
		return "failed", "world_not_ready", nil
	}
	tb.World.Mu.RLock()
	startDeath := tb.World.DeathSeq
	tb.World.Mu.RUnlock()
	beforeInv := tb.World.InvSummary()

	hunted := 0
	exploreHops := 0
	maxHuntExploreHops := policy.Get().Goal.HuntExploreHops
	for attempts := 0; attempts < count*2 && hunted < count; {
		if ctx.Err() != nil {
			return "cancelled", fmt.Sprintf("狩猎中止（已猎获 %d/%d 只）", hunted, count), tb.diffInvSafe(beforeInv)
		}
		if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
			return "cancelled", why, tb.diffInvSafe(beforeInv)
		}
		name, pos, ok := tb.findNearestFoodAnimal(float64(radius))
		if !ok {
			if hunted > 0 {
				return "completed", fmt.Sprintf("狩猎完成（猎获 %d 只，附近已无更多食用动物）", hunted), tb.diffInvSafe(beforeInv)
			}
			if exploreHops < maxHuntExploreHops {
				exploreHops++
				tr.updateProgress(id, hunted, count, fmt.Sprintf("附近 %d 格暂无动物，向外扩展搜索 (%d/%d)", radius, exploreHops, maxHuntExploreHops))
				_ = tb.runPhysicalStep(ctx, "go", map[string]any{"mode": "explore"})
				continue
			}
			return "failed", fmt.Sprintf("向外扩展搜索 %d 次后%s", exploreHops, tb.foodAnimalNearbySummary(float64(radius))), tb.diffInvSafe(beforeInv)
		}
		attempts++
		tr.updateProgress(id, hunted, count, fmt.Sprintf("追击并狩猎 %s (%d/%d)", name, hunted+1, count))
		px, py, pz := tb.World.Pos()
		if dist3(px, py, pz, pos[0], pos[1], pos[2]) > 4.0 {
			_ = tb.runPhysicalStep(ctx, "go", map[string]any{
				"x": math.Floor(pos[0]), "y": math.Floor(pos[1]), "z": math.Floor(pos[2]),
				"radius": 2.5,
			})
		}
		res := tb.runPhysicalStep(ctx, "use", map[string]any{"action": "attack", "target": name})
		if defeated, _ := res["defeated"].(bool); defeated {
			hunted++
			// Walk over the drop spot briefly to collect meat.
			_ = tb.runPhysicalStep(ctx, "go", map[string]any{
				"x": math.Floor(pos[0]), "y": math.Floor(pos[1]), "z": math.Floor(pos[2]),
				"radius": 1.2,
			})
		}
	}
	if hunted == 0 {
		return "failed", fmt.Sprintf("狩猎未能成功击杀任何食用动物（尝试 0/%d 只）", count), tb.diffInvSafe(beforeInv)
	}
	return "completed", fmt.Sprintf("狩猎完成（共猎获 %d/%d 只）", hunted, count), tb.diffInvSafe(beforeInv)
}

func (tb *Toolbox) runExploreTask(ctx context.Context, tr *TaskRunner, id, dir string, hops int) (string, string, map[string]int) {
	var startDeath uint64
	if tb.World != nil {
		tb.World.Mu.RLock()
		startDeath = tb.World.DeathSeq
		tb.World.Mu.RUnlock()
	}
	done := 0
	for i := 0; i < hops; i++ {
		if ctx.Err() != nil {
			return "cancelled", fmt.Sprintf("探索中止（已推进 %d/%d 段）", done, hops), nil
		}
		if abort, why := tb.taskDeathOrCrisis(startDeath); abort {
			return "cancelled", why, nil
		}
		tr.updateProgress(id, done, hops, fmt.Sprintf("探索周边 (%d/%d)", i+1, hops))
		goArgs := map[string]any{"mode": "explore"}
		if dir != "" {
			goArgs["direction"] = dir
		}
		res := tb.runPhysicalStep(ctx, "go", goArgs)
		if okv, _ := res["ok"].(bool); okv {
			done++
		}
	}
	if done == 0 {
		return "failed", fmt.Sprintf("周边探索未能推进任何路段（0/%d 段）", hops), nil
	}
	return "completed", fmt.Sprintf("周边探索完成（推进 %d/%d 段）", done, hops), nil
}

// isNonPhysicalTool returns true for read-only / communication / task-management tools
// that can safely run concurrently while an async background physical task is executing.
func isNonPhysicalTool(name string) bool {
	switch name {
	case "observe", "chat", "im", "mark", "todo", "timer", "wiki", "task":
		return true
	}
	return false
}

// MarshalTaskToolDef returns the OpenAI tool schema for the async task dispatcher.
func taskToolDef(desc map[string]any) ToolDef {
	return ToolDef{
		Type: "function",
		Function: ToolFunction{
			Name:        "task",
			Description: "异步后台任务调度器（立即返回0ms）。把多步采集/种田/存箱/熔炼/回收/任意步骤交给本地引擎连续执行，完成/失败自动唤醒；不要再逐轮轮询 status。不要把 task(start) 和前台物理工具放同一轮（会抢占取消）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"description": desc,
					"action":      map[string]any{"type": "string", "enum": []string{"start", "queue", "status", "cancel"}, "description": "start=启动(替换旧任务), queue=预排队, status=查状态, cancel=中止"},
					"kind":        map[string]any{"type": "string", "enum": []string{"auto", "gather", "farm", "follow", "explore", "stash", "hunt", "bridge", "stair", "mine", "smelt", "recover", "steps"}, "description": "auto=自主巡航；gather=采集方块(可外拓)；farm=收割补种/扩田；stash=整理存箱；hunt=狩猎食用动物；bridge/stair/mine=铺桥/阶梯/矿道(可to坐标)；smelt=装料+加燃料+等待+取出全部产物；recover=回收死亡掉落点+自动穿甲盾；explore=探索；follow=跟随；steps=执行steps队列"},
					"target":      map[string]any{"type": "string", "description": "gather目标方块/stair材料/farm作物/follow玩家名"},
					"items":       map[string]any{"type": "array", "description": "stash要存入的物品 [{item,count}]"},
					"to":          map[string]any{"type": "array", "items": map[string]any{"type": "number"}, "description": "目标坐标 [x,y,z]：mine掘进目标/recover死亡点/smelt熔炉"},
					"item":        map[string]any{"type": "string", "description": "smelt要烧炼的物品名"},
					"fuel":        map[string]any{"type": "string", "description": "smelt可选燃料名"},
					"fuel_count":  map[string]any{"type": "integer", "description": "smelt燃料数量(默认1,max64)"},
					"count":       map[string]any{"type": "integer", "description": "gather数量(1~32默认8)/smelt总数量(默认全部)/bridge长度/stair级数/explore段数"},
					"radius":      map[string]any{"type": "integer", "description": "搜索半径(gather默认28,farm/recover默认16)"},
					"equip":       map[string]any{"type": "boolean", "description": "recover是否自动穿回最好护甲/盾牌(默认true)"},
					"distance":    map[string]any{"type": "integer", "description": "follow距离(默认4)"},
					"direction":   map[string]any{"type": "string", "description": "方向 n/s/e/w"},
					"vertical":    map[string]any{"type": "string", "enum": []string{"up", "down"}},
					"max_sec":     map[string]any{"type": "integer", "description": "最长秒数(10~600,默认120)"},
					"steps": map[string]any{
						"type":        "array",
						"description": "kind=steps 的步骤数组(最多16) [{tool,args}]",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"tool": map[string]any{"type": "string"},
								"args": map[string]any{"type": "object"},
							},
							"required": []string{"tool", "args"},
						},
					},
				},
				"required": []string{"description", "action"},
			},
		},
	}
}

func intArg(args map[string]any, key string, def int) int {
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
	}
	return def
}
