package tools

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"
)

func TestTaskRunnerLifecycleAndPreemption(t *testing.T) {
	tr := NewTaskRunner()
	var wakeCount atomic.Int32
	tr.SetCallbacks(func() { wakeCount.Add(1) }, nil, nil)

	if tr.HasActive() {
		t.Fatalf("expected no active task initially")
	}

	started := make(chan struct{})
	snap := tr.start(context.Background(), "explore", "测试漫游", 5*time.Second, 2, func(ctx context.Context, id string) (string, string, map[string]int) {
		close(started)
		tr.updateProgress(id, 1, 2, "步骤 1/2")
		<-ctx.Done()
		return "cancelled", "已按请求取消", nil
	})
	if snap.Status != "running" || snap.ID == "" {
		t.Fatalf("unexpected start snapshot: %+v", snap)
	}
	<-started
	if !tr.HasActive() {
		t.Fatalf("expected active task while running")
	}
	if sum := tr.ActiveSummary(); sum == nil || sum["kind"] != "explore" {
		t.Fatalf("unexpected active summary: %+v", sum)
	}

	// Cancel and wait cleanly.
	if !tr.CancelAndWait(2 * time.Second) {
		t.Fatalf("expected CancelAndWait to return true")
	}
	if tr.HasActive() {
		t.Fatalf("expected no active task after CancelAndWait")
	}
	last := tr.Status()
	if last == nil || last.Status != "cancelled" {
		t.Fatalf("expected cancelled last status, got %+v", last)
	}
	if wakeCount.Load() < 1 {
		t.Fatalf("expected wake callback to fire on task completion")
	}
	evs := tr.DrainEvents()
	if len(evs) != 1 {
		t.Fatalf("expected 1 drained task event, got %d", len(evs))
	}
	if len(tr.DrainEvents()) != 0 {
		t.Fatalf("expected events drained")
	}
}

func TestToolboxTaskToolStatusAndStepsValidation(t *testing.T) {
	tb := &Toolbox{}
	out := tb.Execute(context.Background(), "task", `{"description":"查状态","action":"status"}`)
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if ok, _ := m["ok"].(bool); !ok || m["status"] != "idle" {
		t.Fatalf("expected idle status, got %s", out)
	}

	// Missing target for gather must fail fast.
	out2 := tb.Execute(context.Background(), "task", `{"description":"采木","action":"start","kind":"gather"}`)
	var m2 map[string]any
	_ = json.Unmarshal([]byte(out2), &m2)
	if ok, _ := m2["ok"].(bool); ok {
		t.Fatalf("expected gather without target to fail, got %s", out2)
	}
}

func TestNonPhysicalToolDoesNotBlockOnActionMu(t *testing.T) {
	tb := &Toolbox{}
	// Hold ActionMu to simulate a long-running background physical task step.
	tb.ActionMu.Lock()
	defer tb.ActionMu.Unlock()

	done := make(chan string, 1)
	go func() {
		done <- tb.Execute(context.Background(), "task", `{"description":"查进度","action":"status"}`)
	}()

	select {
	case out := <-done:
		if out == "" {
			t.Fatalf("empty output")
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("non-physical tool 'task' blocked on ActionMu")
	}
}

func TestTaskRunnerLookaheadQueueAndPreWake(t *testing.T) {
	tr := NewTaskRunner()
	preWoke := make(chan struct{}, 2)
	tr.SetCallbacks(func() {
		select {
		case preWoke <- struct{}{}:
		default:
		}
	}, nil, nil)

	releaseFirst := make(chan struct{})
	secondStarted := make(chan struct{})

	tr.start(context.Background(), "gather", "第一批采木", 5*time.Second, 10, func(ctx context.Context, id string) (string, string, map[string]int) {
		tr.updateProgress(id, 7, 10, "已采 7/10")
		<-releaseFirst
		return "completed", "第一批完成", nil
	})

	// 70% progress should trigger lookahead pre-wake BEFORE task 1 completes.
	select {
	case <-preWoke:
	case <-time.After(1 * time.Second):
		t.Fatalf("expected 70%% lookahead pre-wake callback")
	}

	// Queue second task while first is still running.
	snap, queued := tr.queueNext(context.Background(), "explore", "第二批探索", 5*time.Second, 2, func(ctx context.Context, id string) (string, string, map[string]int) {
		close(secondStarted)
		return "completed", "第二批完成", nil
	})
	if !queued || snap.Status != "queued" {
		t.Fatalf("expected queued snapshot, got queued=%v snap=%+v", queued, snap)
	}

	// Finish first task -> second task must launch automatically with 0ms gap.
	close(releaseFirst)
	select {
	case <-secondStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected queued second task to auto-launch seamlessly")
	}
}

func TestGatherTargetMatchingAndCountDug(t *testing.T) {
	if !matchesGatherTarget("oak_log", "log") || !matchesGatherTarget("birch_log", "log") {
		t.Fatalf("expected log alias to match oak_log and birch_log")
	}
	if !matchesGatherTarget("deepslate_iron_ore", "iron_ore") {
		t.Fatalf("expected iron_ore alias to match deepslate_iron_ore")
	}
	if matchesGatherTarget("oak_planks", "log") {
		t.Fatalf("oak_planks should not match log")
	}
	n := countDugResult(map[string]any{
		"ok": true,
		"dug": []map[string]any{
			{"dug": "oak_log"},
			{"dug": "oak_log"},
		},
	})
	if n != 2 {
		t.Fatalf("expected countDugResult=2, got %d", n)
	}
}
