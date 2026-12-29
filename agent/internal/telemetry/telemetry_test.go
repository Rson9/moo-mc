package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEmitWritesDailyJSONL(t *testing.T) {
	dir := t.TempDir()
	Init(dir)
	Emit("brain_turn", map[string]any{"wake_reason": "startup", "total_tok": 1234})
	Emit("tool_call", map[string]any{"tool": "go", "ok": true, "dur_ms": 42})
	Close()

	p := filepath.Join(dir, "telemetry_"+time.Now().Format("2006-01-02")+".jsonl")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("expected telemetry file %s: %v", p, err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 JSONL lines, got %d: %q", len(lines), string(raw))
	}
	var first map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("invalid json line 0: %v", err)
	}
	if first["event"] != "brain_turn" || first["wake_reason"] != "startup" {
		t.Fatalf("unexpected event 0: %+v", first)
	}
	var second map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("invalid json line 1: %v", err)
	}
	if second["event"] != "tool_call" || second["tool"] != "go" {
		t.Fatalf("unexpected event 1: %+v", second)
	}
}
