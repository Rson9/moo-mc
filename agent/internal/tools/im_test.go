package tools

import (
	"path/filepath"
	"testing"
)

func TestContactStoreDisplayNameAndFallback(t *testing.T) {
	cs := NewContactStore(filepath.Join(t.TempDir(), "contacts.json"))
	cs.RecordInbound("972751346442854410", "1585716671501438999", "group", "DROWNING")

	cid, lbl := cs.ResolveTarget("DROWNING")
	if cid != "1585716671501438999" || lbl != "DROWNING" {
		t.Fatalf("expected DROWNING -> channel 1585716671501438999, got cid=%q lbl=%q", cid, lbl)
	}

	// Unknown human nickname must fall back to lastChatID instead of sending invalid channel_id.
	cid2, _ := cs.ResolveTarget("liuscraft.")
	if cid2 != "1585716671501438999" {
		t.Fatalf("expected unknown nickname fallback to lastChatID, got %q", cid2)
	}

	// Explicit numeric Discord channel ID still passes through directly.
	cid3, _ := cs.ResolveTarget("1585716671501438999")
	if cid3 != "1585716671501438999" {
		t.Fatalf("expected explicit snowflake ID to pass through, got %q", cid3)
	}
}
