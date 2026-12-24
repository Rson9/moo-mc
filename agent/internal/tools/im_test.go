package tools

import (
	"path/filepath"
	"testing"
)

type fakeIMBackend struct {
	sentTexts  []string
	sentChats  []string
	sentImages int
}

func (f *fakeIMBackend) SendText(chatID, content string) error {
	f.sentChats = append(f.sentChats, chatID)
	f.sentTexts = append(f.sentTexts, content)
	return nil
}

func (f *fakeIMBackend) SendImage(chatID, filename string, pngBytes []byte) error {
	f.sentImages++
	return nil
}

func TestContactStoreAndIMTool(t *testing.T) {
	path := filepath.Join(t.TempDir(), "contacts.json")
	cs := NewContactStore(path)

	cs.RecordInbound("wonElID123", "wonElID123", "single")
	if got := cs.ResolveName("wonElID123"); got != "" {
		t.Fatalf("expected unbound empty name, got %q", got)
	}

	res := cs.Bind("wonElID123", "minorcell", "镇上主人")
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("bind failed: %v", res)
	}

	// Reload from disk to verify atomic persistence
	cs2 := NewContactStore(path)
	if got := cs2.ResolveName("wonElID123"); got != "minorcell" {
		t.Fatalf("expected minorcell after reload, got %q", got)
	}
	cid, lbl := cs2.ResolveTarget("minorcell")
	if cid != "wonElID123" || lbl != "minorcell" {
		t.Fatalf("ResolveTarget(minorcell) = (%q, %q)", cid, lbl)
	}

	fb := &fakeIMBackend{}
	tb := &Toolbox{
		IMBackend: fb,
		Contacts:  cs2,
	}
	out := tb.IM(map[string]any{"action": "send", "to": "minorcell", "message": "镇子一切正常"})
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("im send failed: %v", out)
	}
	if len(fb.sentTexts) != 1 || fb.sentChats[0] != "wonElID123" || fb.sentTexts[0] != "镇子一切正常" {
		t.Fatalf("unexpected backend calls: chats=%v texts=%v", fb.sentChats, fb.sentTexts)
	}
}
