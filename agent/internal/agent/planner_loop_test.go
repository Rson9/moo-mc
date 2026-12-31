package agent

import (
	"testing"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestShouldRunPeriodicPlannerNeverStarvesWhenFastBrainActive(t *testing.T) {
	w := world.New()
	a := &MooAgent{
		cfg: Config{
			Username:     "yoo",
			IdleThrottle: true,
		},
	}

	// 1. Genuinely idle (0 new Fast-Brain turns, no companion/viewer presence) -> throttled.
	if a.shouldRunPeriodicPlanner("periodic", 42, 42, w) {
		t.Fatal("expected periodic planner to throttle when Fast Brain had 0 new turns and no active presence")
	}

	// 2. Fast Brain executed new turns while companion offline -> MUST run Slow Brain!
	if !a.shouldRunPeriodicPlanner("periodic", 43, 42, w) {
		t.Fatal("expected periodic planner to run whenever Fast Brain executed new turns since last strategic pass")
	}

	// 3. Macro watermark triggers always run regardless of turn seq or idle throttle.
	if !a.shouldRunPeriodicPlanner("dim_change:the_nether->overworld", 42, 42, w) {
		t.Fatal("expected macro event trigger to bypass idle throttle")
	}
}

func TestWatchdogDetectsWorldMutexDeadlockAndStallWithoutAlerter(t *testing.T) {
	w := world.New()
	var fatalReasons []string
	now := time.Now()
	a := &MooAgent{
		cfg: Config{
			Username: "yoo",
			APIKey:   "test-key",
			Model:    "hy4-flash",
		},
		world:         w,
		online:        true,
		lastBrainOKAt: now,
		currentAction: "耕地交互",
		onFatalStall: func(reason string) {
			fatalReasons = append(fatalReasons, reason)
		},
	}

	// 1. Healthy unlocked World.Mu with alerter == nil -> 0 fatal stalls.
	a.checkWatchdogOnce(now.Add(1 * time.Minute))
	if len(fatalReasons) != 0 || a.mutexStallHits.Load() != 0 {
		t.Fatalf("unexpected stall on healthy world: reasons=%v hits=%d", fatalReasons, a.mutexStallHits.Load())
	}

	// 2. Simulate permanent w.Mu write-lock deadlock (alerter == nil): watchdog must NEVER block on w.Mu.RLock,
	// and must trigger world_mutex_deadlock on the 2nd consecutive stalled heartbeat.
	w.Mu.Lock()
	done := make(chan struct{})
	go func() {
		a.checkWatchdogOnce(now.Add(2 * time.Minute))
		a.checkWatchdogOnce(now.Add(2*time.Minute + 30*time.Second))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		w.Mu.Unlock()
		t.Fatal("checkWatchdogOnce blocked on deadlocked World.Mu!")
	}
	w.Mu.Unlock()

	if len(fatalReasons) != 1 || fatalReasons[0] != "world_mutex_deadlock" {
		t.Fatalf("expected [world_mutex_deadlock], got %v", fatalReasons)
	}

	// 3. Recovery clears mutexStallHits; 10-minute thinkLoop hang triggers agent_stall_timeout even without alerter.
	fatalReasons = nil
	a.checkWatchdogOnce(now.Add(6 * time.Minute)) // 6m -> WARN log only, not yet fatal
	if len(fatalReasons) != 0 {
		t.Fatalf("expected 6m stall to warn without fatal exit, got %v", fatalReasons)
	}
	a.checkWatchdogOnce(now.Add(11 * time.Minute)) // >=10m -> fatal self-heal
	if len(fatalReasons) != 1 || fatalReasons[0] != "agent_stall_timeout" {
		t.Fatalf("expected [agent_stall_timeout] at 11m stall, got %v", fatalReasons)
	}
}
