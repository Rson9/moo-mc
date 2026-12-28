package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMarkStorePersistenceLimitAndConcurrency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "marks.json")
	ms := NewMarkStore(path)
	if len(ms.List()) != 0 || ms.RenderForPrompt() != "" {
		t.Fatalf("expected empty initial MarkStore")
	}

	// Fill up to MarkLimit (12)
	for i := 0; i < MarkLimit; i++ {
		name := fmt.Sprintf("m%02d", i)
		res := ms.Save(name, [3]int{i, 64, -i}, "note")
		if res["ok"] != true {
			t.Fatalf("Save(%s) failed: %+v", name, res)
		}
	}
	// 13th distinct mark hits limit_reached
	if res := ms.Save("m_extra", [3]int{1, 2, 3}, ""); res["ok"] != false || res["reason"] != "limit_reached" {
		t.Fatalf("expected limit_reached, got %+v", res)
	}
	// Updating an existing mark at limit succeeds
	if res := ms.Save("m00", [3]int{99, 70, -99}, "updated"); res["ok"] != true || res["count"] != MarkLimit {
		t.Fatalf("expected overwrite at limit to succeed, got %+v", res)
	}

	// Reload from disk and verify truncation guard if file has > MarkLimit items
	reloaded := NewMarkStore(path)
	if got := reloaded.List(); len(got) != MarkLimit {
		t.Fatalf("expected %d marks after reload, got %d", MarkLimit, len(got))
	}
	m, ok := reloaded.Find("m00")
	if !ok || m.Pos != [3]int{99, 70, -99} || m.Note != "updated" {
		t.Fatalf("unexpected reloaded m00: ok=%v mark=%+v", ok, m)
	}
	if _, ok := reloaded.Find("missing"); ok {
		t.Fatal("expected Find(missing) to return false")
	}
	prompt := reloaded.RenderForPrompt()
	if !strings.Contains(prompt, "- m00: [99, 70, -99] (updated)") {
		t.Fatalf("unexpected RenderForPrompt:\n%s", prompt)
	}

	// List returns a defensive copy
	listCopy := reloaded.List()
	listCopy[0].Name = "mutated"
	if m2, _ := reloaded.Find("m00"); m2.Name != "m00" {
		t.Fatal("List() did not return a defensive copy")
	}

	// Remove existing & missing
	if res := reloaded.Remove("m00"); res["ok"] != true || res["count"] != MarkLimit-1 {
		t.Fatalf("unexpected Remove result: %+v", res)
	}
	if res := reloaded.Remove("m00"); res["ok"] != false || res["reason"] != "not_found" {
		t.Fatalf("expected not_found on second Remove, got %+v", res)
	}

	// Corrupt JSON / >MarkLimit truncation on load
	corruptPath := filepath.Join(t.TempDir(), "corrupt.json")
	_ = os.WriteFile(corruptPath, []byte("{not json"), 0644)
	if len(NewMarkStore(corruptPath).List()) != 0 {
		t.Fatal("expected empty store on corrupt json")
	}

	// Concurrency safety under -race
	concStore := NewMarkStore(filepath.Join(t.TempDir(), "conc_marks.json"))
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				key := fmt.Sprintf("g%d_%d", id%3, j%4)
				concStore.Save(key, [3]int{id, 64, j}, "c")
				_ = concStore.List()
				_, _ = concStore.Find(key)
				_ = concStore.RenderForPrompt()
				if j%5 == 0 {
					concStore.Remove(key)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestTodoStoreEdgeCasesAndConcurrency(t *testing.T) {
	var nilStore *TodoStore
	if got := nilStore.RenderForPrompt(); got != "" {
		t.Fatalf("nil TodoStore.RenderForPrompt() = %q, want empty", got)
	}

	// Corrupt JSON & >TodoLimit load truncation
	badPath := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(badPath, []byte("invalid"), 0644)
	if len(NewTodoStore(badPath).List()) != 0 {
		t.Fatal("expected empty TodoStore on corrupt json")
	}

	overPath := filepath.Join(t.TempDir(), "over.json")
	var rawItems []string
	for i := 0; i < TodoLimit+4; i++ {
		rawItems = append(rawItems, fmt.Sprintf(`{"text":"item %d","status":"pending"}`, i))
	}
	_ = os.WriteFile(overPath, []byte("["+strings.Join(rawItems, ",")+"]"), 0644)
	if got := len(NewTodoStore(overPath).List()); got != TodoLimit {
		t.Fatalf("expected NewTodoStore to clamp to %d, got %d", TodoLimit, got)
	}

	// Case-insensitive status + >120 rune truncation + blocked status
	ts := NewTodoStore(filepath.Join(t.TempDir(), "todos.json"))
	longText := strings.Repeat("甲", 140)
	res := ts.Replace([]TodoItem{
		{Text: longText, Status: "  IN_PROGRESS  "},
		{Text: "wait", Status: "Blocked"},
	})
	if res["ok"] != true {
		t.Fatalf("expected ok=true, got %+v", res)
	}
	items := ts.List()
	if items[0].Status != "in_progress" || len([]rune(items[0].Text)) != 120 || items[1].Status != "blocked" {
		t.Fatalf("unexpected normalized items: %+v", items)
	}

	// Toolbox.Todo error branches
	tbNoTodos := &Toolbox{}
	if r := tbNoTodos.Todo(map[string]any{}); r["ok"] != false || r["reason"] != "todo_unavailable" {
		t.Fatalf("expected todo_unavailable, got %+v", r)
	}
	tb := &Toolbox{Todos: ts}
	if r := tb.Todo(map[string]any{"items": "not_array"}); r["ok"] != false || r["reason"] != "bad_items" {
		t.Fatalf("expected bad_items, got %+v", r)
	}
	if r := tb.Todo(map[string]any{"items": []any{"bad_elem"}}); r["ok"] != false || r["reason"] != "bad_item" {
		t.Fatalf("expected bad_item, got %+v", r)
	}

	// Concurrent access under -race
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				ts.Replace([]TodoItem{
					{Text: fmt.Sprintf("step-%d-%d", id, j), Status: "in_progress"},
					{Text: "next", Status: "pending"},
				})
				_ = ts.List()
				_ = ts.RenderForPrompt()
			}
		}(g)
	}
	wg.Wait()
}

func TestTimerStoreBoundsReplaceStopAllAndToolbox(t *testing.T) {
	ts := NewTimerStore(nil)
	ts.SetOnFire(func(string) {})
	defer ts.StopAll()

	if _, err := ts.Set("   ", 10*time.Second); err == nil {
		t.Fatal("expected error for empty label")
	}

	// Min delay clamps to 5s; max delay clamps to 10m
	fMin, err := ts.Set("b_min", 1*time.Second)
	if err != nil {
		t.Fatalf("Set b_min failed: %v", err)
	}
	if rem := time.Until(fMin); rem < 4*time.Second || rem > 6*time.Second {
		t.Fatalf("expected ~5s clamped delay, got %v", rem)
	}

	fMax, err := ts.Set("a_max", 30*time.Minute)
	if err != nil {
		t.Fatalf("Set a_max failed: %v", err)
	}
	if rem := time.Until(fMax); rem < 9*time.Minute || rem > 10*time.Minute+time.Second {
		t.Fatalf("expected ~10m clamped delay, got %v", rem)
	}

	if _, err := ts.Set("c_mid", 60*time.Second); err != nil {
		t.Fatalf("Set c_mid failed: %v", err)
	}
	// 4th distinct timer hits maxActiveTimers (3)
	if _, err := ts.Set("d_over", 60*time.Second); err == nil {
		t.Fatal("expected error exceeding maxActiveTimers")
	}
	// Replacing an existing label while at maxActiveTimers succeeds
	if _, err := ts.Set("b_min", 30*time.Second); err != nil {
		t.Fatalf("expected replacing existing timer at cap to succeed, got %v", err)
	}

	// List returns sorted labels
	list := ts.List()
	if len(list) != 3 || list[0]["label"] != "a_max" || list[1]["label"] != "b_min" || list[2]["label"] != "c_mid" {
		t.Fatalf("unexpected sorted List: %+v", list)
	}

	if ts.Cancel("nonexistent") {
		t.Fatal("Cancel(nonexistent) should be false")
	}
	if !ts.Cancel("c_mid") {
		t.Fatal("Cancel(c_mid) should be true")
	}

	// Toolbox.Timer dispatch
	tbNoTimers := &Toolbox{}
	if r := tbNoTimers.Timer(map[string]any{}); r["ok"] != false || r["reason"] != "timers_unavailable" {
		t.Fatalf("expected timers_unavailable, got %+v", r)
	}
	tb := &Toolbox{Timers: ts}
	if r := tb.Timer(map[string]any{"label": "implicit_set", "seconds": float64(20)}); r["ok"] != true || r["action"] != "set" {
		t.Fatalf("expected implicit set, got %+v", r)
	}
	if r := tb.Timer(map[string]any{}); r["ok"] != true || r["action"] != "list" {
		t.Fatalf("expected implicit list, got %+v", r)
	}
	if r := tb.Timer(map[string]any{"action": "cancel", "label": "implicit_set"}); r["ok"] != true {
		t.Fatalf("expected cancel ok, got %+v", r)
	}
	if r := tb.Timer(map[string]any{"action": "bogus"}); r["ok"] != false || r["reason"] != "invalid_action" {
		t.Fatalf("expected invalid_action, got %+v", r)
	}

	ts.StopAll()
	if len(ts.List()) != 0 {
		t.Fatalf("expected empty list after StopAll, got %+v", ts.List())
	}

	// Concurrency safety under -race
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				lbl := fmt.Sprintf("t%d", (id+j)%4)
				_, _ = ts.Set(lbl, 15*time.Second)
				_ = ts.List()
				if j%3 == 0 {
					ts.Cancel(lbl)
				}
			}
		}(g)
	}
	wg.Wait()
	ts.StopAll()
}

type mockIMBackend struct {
	mu      sync.Mutex
	texts   [][2]string
	images  [][2]string
	textErr error
	imgErr  error
}

func (m *mockIMBackend) SendText(chatID, content string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.textErr != nil {
		return m.textErr
	}
	m.texts = append(m.texts, [2]string{chatID, content})
	return nil
}

func (m *mockIMBackend) SendImage(chatID, filename string, pngBytes []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.imgErr != nil {
		return m.imgErr
	}
	if len(pngBytes) == 0 {
		return errors.New("empty png")
	}
	m.images = append(m.images, [2]string{chatID, filename})
	return nil
}

func TestContactStorePersistenceBindAndToolboxIM(t *testing.T) {
	var nilCS *ContactStore
	if nilCS.ResolveName("u1") != "" || nilCS.LastChatID() != "" || nilCS.List() != nil {
		t.Fatal("nil ContactStore accessors should return empty/nil")
	}
	if r := nilCS.Bind("u1", "Alex", ""); r["ok"] != false || r["reason"] != "store_unavailable" {
		t.Fatalf("expected store_unavailable, got %+v", r)
	}

	path := filepath.Join(t.TempDir(), "contacts.json")
	cs := NewContactStore(path)

	// Bind without inbound fails missing_user_id
	if r := cs.Bind("", "Alex", ""); r["ok"] != false || r["reason"] != "missing_user_id" {
		t.Fatalf("expected missing_user_id, got %+v", r)
	}
	if r := cs.Bind("u1", "  ", ""); r["ok"] != false || r["reason"] != "missing_name" {
		t.Fatalf("expected missing_name, got %+v", r)
	}

	// Empty ResolveTarget on fresh store
	if cid, lbl := cs.ResolveTarget(""); cid != "" || lbl != "" {
		t.Fatalf("expected empty ResolveTarget, got %q %q", cid, lbl)
	}

	// Record inbound and bind via inferred lastUserID
	cs.RecordInbound("u_100", "chat_200", "group", "AliceDisplay")
	if r := cs.Bind("", "AliceMC", "builder"); r["ok"] != true {
		t.Fatalf("expected Bind to infer lastUserID, got %+v", r)
	}
	if got := cs.ResolveName("u_100"); got != "AliceMC" {
		t.Fatalf("ResolveName(u_100) = %q, want AliceMC", got)
	}

	// Reload from disk and verify persistence
	reloaded := NewContactStore(path)
	if reloaded.LastChatID() != "chat_200" || reloaded.ResolveName("u_100") != "AliceMC" {
		t.Fatalf("persistence mismatch: last=%q name=%q", reloaded.LastChatID(), reloaded.ResolveName("u_100"))
	}
	if cid, lbl := reloaded.ResolveTarget(""); cid != "chat_200" || lbl != "AliceMC" {
		t.Fatalf("ResolveTarget(\"\") = (%q, %q), want (chat_200, AliceMC)", cid, lbl)
	}
	if cid, lbl := reloaded.ResolveTarget("alicemc"); cid != "chat_200" || lbl != "AliceMC" {
		t.Fatalf("case-insensitive ResolveTarget failed: (%q, %q)", cid, lbl)
	}

	// Toolbox.IM tests
	w := newTestChunkWorld([2]int{0, 0})
	w.X, w.Y, w.Z = 8.5, 64.0, 8.5
	backend := &mockIMBackend{}
	tb := &Toolbox{World: w, Contacts: reloaded, IMBackend: backend}

	if r := tb.IM(map[string]any{"action": "contacts"}); r["ok"] != true || r["last_chat_id"] != "chat_200" {
		t.Fatalf("contacts action failed: %+v", r)
	}
	if r := tb.IM(map[string]any{"action": "bind", "user_id": "u_200", "name": "BobMC", "note": "miner"}); r["ok"] != true {
		t.Fatalf("bind action failed: %+v", r)
	}
	if r := tb.IM(map[string]any{"action": "send"}); r["ok"] != false || r["reason"] != "empty" {
		t.Fatalf("expected empty send error, got %+v", r)
	}
	if r := tb.IM(map[string]any{"action": "unknown"}); r["ok"] != false {
		t.Fatalf("expected unknown action error, got %+v", r)
	}

	// Send text + aerial/iso/map image
	sendRes := tb.IM(map[string]any{"message": "hello!", "image_mode": "map"})
	if sendRes["ok"] != true || sendRes["map_sent"] != true || sendRes["image_mode"] != "map" {
		t.Fatalf("send with map failed: %+v", sendRes)
	}
	if len(backend.texts) != 1 || len(backend.images) != 1 || backend.images[0][1] != "moo_map.png" {
		t.Fatalf("unexpected backend calls: texts=%+v images=%+v", backend.texts, backend.images)
	}

	// iso alias maps to aerial
	isoRes := tb.IM(map[string]any{"image_mode": "iso"})
	if isoRes["ok"] != true || isoRes["map_sent"] != true || isoRes["image_mode"] != "aerial" {
		t.Fatalf("send with iso failed: %+v", isoRes)
	}

	// SendText error & no IMBackend & no recipient
	backend.textErr = errors.New("network down")
	if r := tb.IM(map[string]any{"message": "fail"}); r["ok"] != false || r["reason"] != "send_failed" {
		t.Fatalf("expected send_failed, got %+v", r)
	}
	tbNoIM := &Toolbox{Contacts: reloaded}
	if r := tbNoIM.IM(map[string]any{"message": "hi"}); r["ok"] != false || r["reason"] != "im_not_configured" {
		t.Fatalf("expected im_not_configured, got %+v", r)
	}
	tbNoRecip := &Toolbox{Contacts: NewContactStore(filepath.Join(t.TempDir(), "empty.json")), IMBackend: &mockIMBackend{}}
	if r := tbNoRecip.IM(map[string]any{"message": "hi"}); r["ok"] != false || r["reason"] != "no_recipient" {
		t.Fatalf("expected no_recipient, got %+v", r)
	}

	// Concurrent ContactStore operations under -race
	concCS := NewContactStore(filepath.Join(t.TempDir(), "conc_contacts.json"))
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			uid := fmt.Sprintf("u_%d", id%3)
			for j := 0; j < 20; j++ {
				concCS.RecordInbound(uid, fmt.Sprintf("c_%d", id%3), "group", fmt.Sprintf("User%d", id))
				concCS.Bind(uid, fmt.Sprintf("Player%d", id), "note")
				_, _ = concCS.ResolveTarget("")
				_ = concCS.ResolveName(uid)
				_ = concCS.List()
			}
		}(g)
	}
	wg.Wait()
}
