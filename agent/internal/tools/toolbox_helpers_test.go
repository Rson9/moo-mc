package tools

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestNormalizeItemKeyword(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"diamond_sword", "diamond_sword"},
		{"  Minecraft:Diamond_Sword  ", "diamond_sword"},
		{"shield[mending:1,unbreaking:3]", "shield"},
		{"minecraft:iron_pickaxe (damaged)", "iron_pickaxe"},
		{"netherite_chestplate[enchantments={protection:4}] (100/592)", "netherite_chestplate"},
		{"[only_bracket]", ""},
		{"   ", ""},
	}
	for _, tc := range cases {
		if got := normalizeItemKeyword(tc.in); got != tc.want {
			t.Errorf("normalizeItemKeyword(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDiffInvSummary(t *testing.T) {
	before := map[string]int{
		"cobblestone": 10,
		"oak_log":     4,
		"dirt":        3,
		"zero_item":   0,
	}
	after := map[string]int{
		"cobblestone": 10, // unchanged
		"oak_log":     7,  // +3
		"iron_ore":    2,  // +2 new
		// dirt removed -> -3
	}
	got := diffInvSummary(before, after)
	if len(got) != 3 || got["oak_log"] != 3 || got["iron_ore"] != 2 || got["dirt"] != -3 {
		t.Fatalf("unexpected diffInvSummary: %+v", got)
	}
	if _, exists := got["cobblestone"]; exists {
		t.Fatalf("unchanged item should not appear in delta: %+v", got)
	}
	if _, exists := got["zero_item"]; exists {
		t.Fatalf("zero-count item should not appear in delta: %+v", got)
	}
}

func TestParseEntityRefID(t *testing.T) {
	valid := []struct {
		in   string
		want int32
	}{
		{"entity:1", 1},
		{"  ENTITY: 79288 ", 79288},
		{"entity:2147483647", 2147483647},
	}
	for _, tc := range valid {
		id, ok := parseEntityRefID(tc.in)
		if !ok || id != tc.want {
			t.Errorf("parseEntityRefID(%q) = (%d, %v), want (%d, true)", tc.in, id, ok, tc.want)
		}
	}

	invalid := []string{
		"",
		"zombie",
		"entity:",
		"entity:0",
		"entity:-5",
		"entity:abc",
		"entity:4294967296", // 2^32 overflows int32 to 0
		"entity:2147483648", // MaxInt32+1 overflows int32 to negative
	}
	for _, in := range invalid {
		if id, ok := parseEntityRefID(in); ok {
			t.Errorf("parseEntityRefID(%q) = (%d, true), want (_, false)", in, id)
		}
	}
}

func TestParseBatchPositionsAndItemsEdgeCases(t *testing.T) {
	// Non-numeric coordinates in slice elements should be skipped rather than turning NaN into MinInt64.
	pos := parseBatchPositions(map[string]any{
		"positions": []any{
			[]any{float64(1), float64(64)}, // too short
			[]any{"bad", float64(64), float64(2)},
			[]any{float64(3), float64(65), float64(4)},
		},
	})
	if len(pos) != 1 || pos[0] != [3]int{3, 65, 4} {
		t.Errorf("parseBatchPositions should skip non-numeric element, got %+v", pos)
	}

	// Batch items cap at 16 and ignore empty entries / non-positive counts
	rawItems := make([]any, 20)
	for i := range rawItems {
		rawItems[i] = map[string]any{"item": "minecraft:stone", "count": float64(-1)}
	}
	items := parseBatchItems(map[string]any{"items": rawItems})
	if len(items) != 16 {
		t.Fatalf("expected parseBatchItems capped at 16, got %d", len(items))
	}
	if items[0].Item != "stone" || items[0].HasCount {
		t.Fatalf("expected normalized stone with HasCount=false for count=-1, got %+v", items[0])
	}
}

func TestToolboxReflexDropsAndActiveTool(t *testing.T) {
	tb := &Toolbox{}
	if tb.ActiveToolName() != "" || tb.CancelActiveTool() {
		t.Fatal("expected idle toolbox initially")
	}

	tb.markDropped("")
	if tb.isRecentlyDropped("") {
		t.Fatal("empty item should never be recently dropped")
	}
	tb.markDropped("rotten_flesh")
	if !tb.isRecentlyDropped("rotten_flesh") {
		t.Fatal("expected rotten_flesh recently dropped")
	}
	// Expired entry cleanup
	tb.droppedMu.Lock()
	tb.recentDropped["old_item"] = time.Now().Add(-31 * time.Second)
	tb.droppedMu.Unlock()
	if tb.isRecentlyDropped("old_item") {
		t.Fatal("expired dropped item should return false")
	}

	tb.RecordReflexEvent("   ")
	for i := 0; i < 8; i++ {
		tb.RecordReflexEvent("ev" + string(rune('0'+i)))
	}
	evs := tb.drainReflexEvents()
	if len(evs) != 6 || evs[0] != "ev2" || evs[5] != "ev7" {
		t.Fatalf("expected last 6 reflex events, got %+v", evs)
	}
	if len(tb.drainReflexEvents()) != 0 {
		t.Fatal("expected drained reflex events to be empty")
	}

	if defs := Definitions(); len(defs) < 10 {
		t.Fatalf("expected >=10 tool definitions, got %d", len(defs))
	}
}

func TestToolboxMarkAndHeartbeatAndExecute(t *testing.T) {
	w := newTestChunkWorld([2]int{0, 0})
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	stoneID := blockStateID("stone")
	ch.SetBlockState(5, 63, 5, stoneID)
	ch.SetBlockState(5, 68, 5, stoneID) // roof above player -> underRoof=true

	w.EntityID = 1
	w.X, w.Y, w.Z = 5.4, 64.0, 5.6
	w.Health = 18
	w.Food = 14
	w.GameMode = "survival"
	w.Dimension = "minecraft:the_nether"
	w.HeldSlot = 0
	w.Inv[36] = world.Slot{Name: "diamond_pickaxe", Count: 1}
	w.Inv[45] = world.Slot{Name: "shield", Count: 1}
	w.Inv[5] = world.Slot{Name: "iron_helmet", Count: 1}
	w.ExpLevel = 7
	w.Air = 150
	w.OnFire = true
	w.Sleeping = true
	w.RainLevel = 0.8
	w.Effects[world.EffectHaste] = 2
	w.Entities[2] = &world.Entity{ID: 2, TypeName: "horse", X: 5.4, Y: 64.0, Z: 5.6}
	w.RidingID = 2
	w.Entities[3] = &world.Entity{ID: 3, TypeName: "player", PlayerName: "Alex", Sleeping: true, X: 8, Y: 64, Z: 5}
	w.Entities[4] = &world.Entity{ID: 4, TypeName: "zombie", X: 10, Y: 64, Z: 5}

	var actionLabel string
	tb := &Toolbox{
		World:    w,
		Marks:    NewMarkStore(filepath.Join(t.TempDir(), "marks.json")),
		Todos:    NewTodoStore(filepath.Join(t.TempDir(), "todos.json")),
		OnAction: func(label string) { actionLabel = label },
	}
	tb.RecordReflexEvent("shield_raised")

	hb := tb.Heartbeat()
	if hb["dimension"] != "the_nether" || hb["offhand"] != "shield" || hb["armorPieces"] != 1 || hb["expLvl"] != int32(7) {
		t.Fatalf("unexpected Heartbeat fields: %+v", hb)
	}
	if hb["onFire"] != true || hb["sleeping"] != true || hb["riding"] != "horse" || hb["underRoof"] != true {
		t.Fatalf("unexpected Heartbeat status flags: %+v", hb)
	}
	if hb["air"] != "5/10" {
		t.Fatalf("expected air=5/10, got %v", hb["air"])
	}

	// Mark save / list / delete / unknown
	if r := tb.Mark(map[string]any{"action": "save"}); r["ok"] != false || r["reason"] != "missing_name" {
		t.Fatalf("expected missing_name, got %+v", r)
	}
	if r := tb.Mark(map[string]any{"action": "save", "name": "base", "note": "home"}); r["ok"] != true {
		t.Fatalf("mark save failed: %+v", r)
	}
	if r := tb.Mark(map[string]any{"action": "list"}); r["ok"] != true {
		t.Fatalf("mark list failed: %+v", r)
	}
	if r := tb.Mark(map[string]any{"action": "delete", "name": "base"}); r["ok"] != true {
		t.Fatalf("mark delete failed: %+v", r)
	}
	if r := tb.Mark(map[string]any{"action": "bogus"}); r["ok"] != false {
		t.Fatalf("expected unknown_action, got %+v", r)
	}

	// Execute bad JSON, unknown tool, and overlay/combat alert + omitAround
	out := tb.Execute(context.Background(), "mark", `{bad json`)
	if !strings.Contains(out, "bad_args") {
		t.Fatalf("expected bad_args, got %s", out)
	}
	out = tb.Execute(context.Background(), "nope", `{"description":"doing something"}`)
	if actionLabel != "doing something" || !strings.Contains(out, "unknown_tool:nope") {
		t.Fatalf("unexpected unknown tool output: label=%q out=%s", actionLabel, out)
	}

	// Test Execute attaching overlay and posChanged -> env + around (and omitAround=true suppresses around when ok!=false)
	cs := NewContactStore(filepath.Join(t.TempDir(), "contacts.json"))
	cs.RecordInbound("u1", "c1", "group", "Alex")
	tb.Contacts = cs
	var imHook func()
	tb.IMBackend = &hookIMBackend{onSend: func() {
		if imHook != nil {
			imHook()
		}
	}}

	imHook = func() {
		w.Mu.Lock()
		w.X = 7.5
		w.Health = 12
		w.DamageSeq++
		w.LastOverlayAt = time.Now()
		w.LastOverlayMsg = "You took damage"
		w.Mu.Unlock()
	}
	raw := tb.ExecuteWithOptions(context.Background(), "im", `{"description":"ping","action":"send","message":"hi"}`, false)
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("unmarshal Execute output: %v", err)
	}
	if parsed["env"] == nil || parsed["around"] == nil || parsed["alert"] == nil {
		t.Fatalf("expected env, around, and alert on posChanged+damage: %+v", parsed)
	}
	envMap, _ := parsed["env"].(map[string]any)
	if envMap["overlay"] != "You took damage" {
		t.Fatalf("expected overlay in env, got %+v", envMap)
	}

	// omitAround=true suppresses around when ok==true
	imHook = func() {
		w.Mu.Lock()
		w.X = 8.5
		w.Mu.Unlock()
	}
	rawOmit := tb.ExecuteWithOptions(context.Background(), "im", `{"description":"ping2","action":"send","message":"hi2"}`, true)
	var parsedOmit map[string]any
	_ = json.Unmarshal([]byte(rawOmit), &parsedOmit)
	if parsedOmit["around"] != nil {
		t.Fatalf("expected around omitted when omitAround=true and ok=true, got %+v", parsedOmit["around"])
	}
}

type hookIMBackend struct {
	onSend func()
}

func (h *hookIMBackend) SendText(chatID, content string) error {
	if h.onSend != nil {
		h.onSend()
	}
	return nil
}

func (h *hookIMBackend) SendImage(chatID, filename string, pngBytes []byte) error {
	return nil
}

func TestBuildCombatAlertAllCauses(t *testing.T) {
	w := newTestChunkWorld([2]int{0, 0})
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	stoneID := blockStateID("stone")
	waterID := blockStateID("water")
	lavaID := blockStateID("lava")

	w.EntityID = 1
	w.X, w.Y, w.Z = 4.5, 64.0, 4.5
	w.Food = 20
	w.Air = 300
	w.OnGround = true
	// Nearby hostile to verify env causes suppress hostiles
	w.Entities[99] = &world.Entity{ID: 99, TypeName: "zombie", X: 6.5, Y: 64.0, Z: 4.5}

	tb := &Toolbox{World: w}

	// 1. Player attack
	w.LastDamageAt = time.Now()
	w.LastDamageAttackerID = 10
	w.Entities[10] = &world.Entity{ID: 10, TypeName: "player", PlayerName: "Bob", X: 5.5, Y: 64, Z: 4.5}
	a := tb.buildCombatAlert(20, 14, false)
	if a["cause"] != "player_attack" || a["hostiles"] == nil {
		t.Fatalf("expected player_attack with hostiles, got %+v", a)
	}

	// 2. Mob attack
	w.LastDamageAttackerID = 99
	a = tb.buildCombatAlert(20, 14, false)
	if a["cause"] != "mob_attack" {
		t.Fatalf("expected mob_attack, got %+v", a)
	}
	w.LastDamageAttackerID = 0

	// 3. Drowning (suppresses hostiles)
	ch.SetBlockState(4, 65, 4, waterID)
	w.Air = 0
	a = tb.buildCombatAlert(20, 18, false)
	if a["cause"] != "drowning" || a["hostiles"] != nil {
		t.Fatalf("expected drowning without hostiles, got %+v", a)
	}
	w.Air = 300
	ch.SetBlockState(4, 65, 4, 0)

	// 4. Lava
	ch.SetBlockState(4, 64, 4, lavaID)
	a = tb.buildCombatAlert(20, 16, false)
	if a["cause"] != "lava" || a["hostiles"] != nil {
		t.Fatalf("expected lava without hostiles, got %+v", a)
	}
	ch.SetBlockState(4, 64, 4, 0)

	// 5. On fire
	w.OnFire = true
	a = tb.buildCombatAlert(20, 19, false)
	if a["cause"] != "on_fire" {
		t.Fatalf("expected on_fire, got %+v", a)
	}
	w.OnFire = false

	// 6. Starvation
	w.Food = 0
	a = tb.buildCombatAlert(20, 19, false)
	if a["cause"] != "starvation" {
		t.Fatalf("expected starvation, got %+v", a)
	}
	w.Food = 20

	// 7. Suffocation
	ch.SetBlockState(4, 65, 4, stoneID)
	a = tb.buildCombatAlert(20, 19, false)
	if a["cause"] != "suffocation" {
		t.Fatalf("expected suffocation, got %+v", a)
	}
	ch.SetBlockState(4, 65, 4, 0)

	// 8. Fall + died + deathMsg
	w.OnGround = false
	w.LastDeathAt = time.Now()
	w.LastDeathMsg = "Moo_Agent fell from a high place"
	a = tb.buildCombatAlert(10, 0, true)
	if a["cause"] != "fall" || a["died"] != true || a["deathMsg"] != "Moo_Agent fell from a high place" {
		t.Fatalf("expected fall+died, got %+v", a)
	}
}

func TestPlayerSlotQualityAndMovePlayerSlotRCON(t *testing.T) {
	rc, cmds, mu := startMockRCON(t, "pass", func(cmd string) string {
		if strings.HasPrefix(cmd, "data get entity ") {
			return ""
		}
		return "ok"
	})
	w := world.New()
	// Hotbar slot 0 (36): plain iron_pickaxe; main inv slot 10: enchanted iron_pickaxe
	w.Inv[36] = world.Slot{Name: "iron_pickaxe", Count: 1, Damage: 50}
	w.Inv[10] = world.Slot{Name: "iron_pickaxe", Count: 1, Enchanted: true}
	w.Inv[11] = world.Slot{Name: "iron_pickaxe", Count: 1, Damage: 200}

	tb := &Toolbox{World: w, RCON: rc, Username: "Moo_Agent"}

	if best := tb.findAnyPlayerSlot(func(n string) bool { return n == "iron_pickaxe" }); best != 10 {
		t.Fatalf("expected enchanted slot 10 as best, got %d", best)
	}
	if worst := tb.findWorstPlayerSlotByKeyword("minecraft:iron_pickaxe[efficiency:3]"); worst != 11 {
		t.Fatalf("expected worn slot 11 as worst, got %d", worst)
	}

	// ensureInHotbar upgrades hotbar slot 0 from main inv slot 10 via RCON swap (borrowing empty slot)
	slot := tb.ensureInHotbar(func(n string) bool { return n == "iron_pickaxe" })
	if slot != 0 {
		t.Fatalf("expected upgraded hotbar slot 0, got %d", slot)
	}
	mu.Lock()
	sawSwap := len(*cmds) > 0
	mu.Unlock()
	if !sawSwap {
		t.Fatal("expected RCON commands for movePlayerSlot")
	}

	// Fill all 36 main+hotbar slots; offhand (45) is empty -> movePlayerSlot borrows offhand
	for i := 9; i <= 44; i++ {
		w.Inv[i] = world.Slot{Name: "stone", Count: 1}
	}
	if tb.findEmptyPlayerSlot() != -1 {
		t.Fatal("expected no empty player slot")
	}
	if !tb.movePlayerSlot(9, 36) {
		t.Fatal("expected movePlayerSlot to succeed by borrowing empty offhand slot 45")
	}

	// Fill offhand (45) too -> swap fails cleanly
	w.Inv[45] = world.Slot{Name: "shield", Count: 1}
	if tb.movePlayerSlot(9, 36) {
		t.Fatal("expected movePlayerSlot to fail when all 37 slots are full")
	}
	if !tb.movePlayerSlot(9, 9) {
		t.Fatal("same-slot move should return true")
	}
}

func TestEntityLookupsSurfaceClockAndTruncate(t *testing.T) {
	w := newTestChunkWorld([2]int{0, 0})
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	stoneID := blockStateID("stone")
	for x := 0; x <= 6; x++ {
		for z := 0; z <= 6; z++ {
			ch.SetBlockState(x, 63, z, stoneID)
		}
	}
	ch.SetBlockState(3, 66, 3, stoneID) // indoor ceiling at y=66
	w.EntityID = 1
	w.X, w.Y, w.Z = 3.5, 64.0, 3.5
	w.Entities[1] = &world.Entity{ID: 1, TypeName: "player", PlayerName: "Moo", X: 3.5, Y: 64, Z: 3.5}
	w.Entities[2] = &world.Entity{ID: 2, TypeName: "player", PlayerName: "Steve", X: 10, Y: 64, Z: 3}
	w.Entities[3] = &world.Entity{ID: 3, TypeName: "zombie", X: 8, Y: 64, Z: 3}
	w.Entities[4] = &world.Entity{ID: 4, TypeName: "zombie", X: 8, Y: 75, Z: 3} // >5 Y diff

	tb := &Toolbox{World: w}
	if p := tb.findNearestPlayer(20); p == nil || p.PlayerName != "Steve" {
		t.Fatalf("unexpected findNearestPlayer: %+v", p)
	}
	if e := tb.findEntityByName("steve", 20); e == nil || e.ID != 2 {
		t.Fatalf("unexpected findEntityByName: %+v", e)
	}
	if h := tb.findNearestHostile(20, ""); h == nil || h.ID != 3 {
		t.Fatalf("unexpected findNearestHostile: %+v", h)
	}
	if tb.surfaceY(3, 64, 3) != 64 {
		t.Fatalf("expected indoor surfaceY=64 (not roof), got %d", tb.surfaceY(3, 64, 3))
	}

	clk, phase := formatWorldClock(0)
	if clk != "06:00" || phase != "day" {
		t.Fatalf("tick 0 = (%s, %s), want (06:00, day)", clk, phase)
	}
	clkN, phaseN := formatWorldClock(18000)
	if clkN != "00:00" || phaseN != "night" {
		t.Fatalf("tick 18000 = (%s, %s), want (00:00, night)", clkN, phaseN)
	}
	if got := truncateRunes("你好世界abc", 4); got != "你好世界" {
		t.Fatalf("truncateRunes = %q, want 你好世界", got)
	}

	// Regression: chat replies >100 runes must NOT be truncated mid-sentence!
	longReply := "等等，问题不在那一块！我量了下：左右柱是 x=-740 和 x=-734（y70~73），顶边 y73 从 -739 到 -735，底边 y70 也是 -739~-735（-739缺）。这样里面只有 5×2，高度不够，至少得 2×3 才合法。"
	chunks := splitChatChunks(longReply, 240, 3)
	if len(chunks) != 1 || chunks[0] != longReply {
		t.Fatalf("expected 120-rune message intact in 1 packet, got %d chunks: %q", len(chunks), chunks)
	}
	// Very long message (>240) splits cleanly at sentence punctuation and strips illegal § / newlines.
	veryLong := "第一句解释门框结构问题。\n" + strings.Repeat("测试坐标说明，", 40) + "最后一句收尾！"
	multi := splitChatChunks(veryLong+"§c", 240, 3)
	if len(multi) < 2 {
		t.Fatalf("expected split into >=2 chunks, got %d", len(multi))
	}
	for i, c := range multi {
		if strings.ContainsAny(c, "\n\r§") {
			t.Fatalf("chunk %d contains illegal MC chat char: %q", i, c)
		}
	}

	// Regression (MC Rule #1): never dig the bridge/ledge directly supporting our feet over air or lava!
	wDig := newTestChunkWorld([2]int{0, 0})
	chDig := wDig.Chunks[world.ChunkKey{X: 0, Z: 0}]
	netherrackID := blockStateID("netherrack")
	lavaID := blockStateID("lava")
	chDig.SetBlockState(4, 100, 4, netherrackID) // 1-block-thick bridge at y=100 over air
	chDig.SetBlockState(6, 80, 6, netherrackID)  // thin ledge directly over lava
	chDig.SetBlockState(6, 79, 6, lavaID)
	chDig.SetBlockState(8, 64, 8, netherrackID)  // safe solid floor with solid block right below
	chDig.SetBlockState(8, 63, 8, netherrackID)
	tbDig := &Toolbox{World: wDig}
	if !tbDig.isUnsafeUnderfootDig(4.5, 101.0, 4.5, 4, 100, 4) {
		t.Fatal("expected digging 1-block bridge directly underfoot over air abyss to be blocked")
	}
	if !tbDig.isUnsafeUnderfootDig(6.5, 81.0, 6.5, 6, 80, 6) {
		t.Fatal("expected digging thin ledge directly over lava to be blocked")
	}
	if tbDig.isUnsafeUnderfootDig(8.5, 65.0, 8.5, 8, 64, 8) {
		t.Fatal("expected digging underfoot with immediate solid block below to be allowed")
	}
	if tbDig.isUnsafeUnderfootDig(4.5, 101.0, 4.5, 5, 100, 4) {
		t.Fatal("expected digging adjacent non-supporting block not to be flagged as underfoot")
	}
	_ = proto.BlockNameByState(stoneID)
}
