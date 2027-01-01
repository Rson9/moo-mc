package tools

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxActiveTimers = 3

type activeTimer struct {
	Label  string
	FireAt time.Time
	timer  *time.Timer
}

// TimerStore manages up to 3 lightweight non-blocking reminders (e.g. "收熔炉铁锭", "检查农田").
type TimerStore struct {
	mu     sync.Mutex
	timers map[string]*activeTimer
	onFire func(label string)
}

func NewTimerStore(onFire func(label string)) *TimerStore {
	return &TimerStore{
		timers: make(map[string]*activeTimer),
		onFire: onFire,
	}
}

func (ts *TimerStore) Set(label string, delay time.Duration) (time.Time, error) {
	label = strings.TrimSpace(label)
	if label == "" {
		return time.Time{}, fmt.Errorf("label 不能为空")
	}
	if delay < 5*time.Second {
		delay = 5 * time.Second
	}
	if delay > 20*time.Minute {
		delay = 20 * time.Minute
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if old, ok := ts.timers[label]; ok {
		old.timer.Stop()
		delete(ts.timers, label)
	}
	if len(ts.timers) >= maxActiveTimers {
		return time.Time{}, fmt.Errorf("最多同时设置 %d 个定时器，请先取消旧定时器", maxActiveTimers)
	}
	fireAt := time.Now().Add(delay)
	entry := &activeTimer{Label: label, FireAt: fireAt}
	entry.timer = time.AfterFunc(delay, func() {
		ts.mu.Lock()
		cur, exists := ts.timers[label]
		if exists && cur == entry {
			delete(ts.timers, label)
		}
		fn := ts.onFire
		ts.mu.Unlock()
		if exists && cur == entry && fn != nil {
			fn(label)
		}
	})
	ts.timers[label] = entry
	return fireAt, nil
}

func (ts *TimerStore) Cancel(label string) bool {
	label = strings.TrimSpace(label)
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if old, ok := ts.timers[label]; ok {
		old.timer.Stop()
		delete(ts.timers, label)
		return true
	}
	return false
}

// HasShortPending reports whether any explicit timer is scheduled to fire within `within`.
func (ts *TimerStore) HasShortPending(within time.Duration) bool {
	if ts == nil {
		return false
	}
	now := time.Now()
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for _, t := range ts.timers {
		rem := t.FireAt.Sub(now)
		if rem > 0 && rem <= within {
			return true
		}
	}
	return false
}

// StopAll cancels every active timer (called on session disconnect to prevent leaks across reconnects).
func (ts *TimerStore) StopAll() {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for k, t := range ts.timers {
		t.timer.Stop()
		delete(ts.timers, k)
	}
}

func (ts *TimerStore) List() []map[string]any {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	now := time.Now()
	keys := make([]string, 0, len(ts.timers))
	for k := range ts.timers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		t := ts.timers[k]
		rem := int(math.Ceil(t.FireAt.Sub(now).Seconds()))
		if rem < 0 {
			rem = 0
		}
		out = append(out, map[string]any{
			"label":            t.Label,
			"remainingSeconds": rem,
		})
	}
	return out
}

func (tb *Toolbox) Timer(args map[string]any) map[string]any {
	if tb.Timers == nil {
		return map[string]any{"ok": false, "reason": "timers_unavailable", "hint": "定时器服务未启用。"}
	}
	action := strings.ToLower(strArg(args, "action"))
	if action == "" {
		if strArg(args, "label") != "" && numArg(args, "seconds", 0) > 0 {
			action = "set"
		} else {
			action = "list"
		}
	}
	switch action {
	case "set":
		label := strArg(args, "label")
		sec := int(numArg(args, "seconds", 60))
		clampedSec := sec
		if clampedSec < 5 {
			clampedSec = 5
		}
		if clampedSec > 1200 {
			clampedSec = 1200
		}
		fireAt, err := tb.Timers.Set(label, time.Duration(clampedSec)*time.Second)
		if err != nil {
			return map[string]any{"ok": false, "reason": "timer_error", "hint": err.Error()}
		}
		clamped := clampedSec != sec
		remain := int(math.Ceil(time.Until(fireAt).Seconds()))
		if remain < 5 {
			remain = 5
		}
		if remain > clampedSec {
			remain = clampedSec
		}
		hint := fmt.Sprintf("已设定 %d 秒后的提醒（%s），期间可自由执行其他任务。", remain, label)
		if clamped {
			hint = fmt.Sprintf("请求 %d 秒超出定时器范围（5~1200 秒），已按 %d 秒设定提醒（%s）。", sec, remain, label)
		}
		return map[string]any{
			"ok":      true,
			"action":  "set",
			"label":   label,
			"seconds": remain,
			"clamped": clamped,
			"timers":  tb.Timers.List(),
			"hint":    hint,
		}
	case "cancel":
		label := strArg(args, "label")
		ok := tb.Timers.Cancel(label)
		return map[string]any{"ok": ok, "action": "cancel", "label": label, "timers": tb.Timers.List()}
	case "list":
		return map[string]any{"ok": true, "action": "list", "timers": tb.Timers.List()}
	default:
		return map[string]any{"ok": false, "reason": "invalid_action", "hint": "action 支持 set / list / cancel"}
	}
}
