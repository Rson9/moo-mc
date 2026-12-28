package alert

import (
	"sync"
	"testing"
	"time"
)

func TestNotifierCooldownAndResolve(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	done := make(chan struct{}, 10)

	n := New(Config{
		SMTPHost: "smtp.example.com",
		SMTPPort: 465,
		From:     "bot@example.com",
		To:       []string{"owner@example.com"},
		Cooldown: 100 * time.Millisecond,
	})
	n.sendFn = func(subject, body string) error {
		mu.Lock()
		sent = append(sent, subject)
		mu.Unlock()
		done <- struct{}{}
		return nil
	}

	// First trigger sends immediately; second within cooldown is deduplicated.
	n.Trigger("llm_quota", "额度耗尽", "429")
	<-done
	n.Trigger("llm_quota", "额度耗尽", "429 again")
	time.Sleep(25 * time.Millisecond)

	mu.Lock()
	if len(sent) != 1 {
		t.Fatalf("expected 1 alert within cooldown, got %d: %v", len(sent), sent)
	}
	mu.Unlock()

	// Resolve sends recovery notice once; duplicate resolve is ignored.
	n.Resolve("llm_quota", "额度恢复", "HTTP 200")
	<-done
	n.Resolve("llm_quota", "额度恢复", "duplicate")
	time.Sleep(25 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 {
		t.Fatalf("expected 2 emails (alert + recovery), got %d: %v", len(sent), sent)
	}
}
