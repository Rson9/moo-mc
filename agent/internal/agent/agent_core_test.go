package agent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/minorcell/moo-mc/agent/internal/tools"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestRuntimeConfigEnsureLoadAndHotReload(t *testing.T) {
	dir := t.TempDir()
	bot := New(Config{
		DataDir:          dir,
		Username:         "Moo",
		Model:            "hy4-flash",
		ReasoningEffort:  "medium",
		MaxContextTokens: 64000,
		ThinkIntervalSec: 5,
		IdleMinSec:       20,
		IdleMaxSec:       60,
		Goal:             "初始目标",
	})

	cfgPath := filepath.Join(dir, "config.json")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("expected config.json to be created, err=%v", err)
	}
	var disk RuntimeConfig
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("invalid generated config.json: %v", err)
	}
	if disk.Model != "hy4-flash" || disk.Goal != "初始目标" || disk.IdleThrottle == nil || !*disk.IdleThrottle {
		t.Fatalf("unexpected initial config.json: %+v", disk)
	}

	// Editing config.json with valid JSON updates runtime config and wakes triggerCh when IdleThrottle flips true->false.
	edited := `{
		"model": "deepseek-v4.1-flash",
		"reasoning_effort": "high",
		"max_context_tokens": 128000,
		"think_interval_sec": 3,
		"idle_throttle": false,
		"idle_min_sec": 12,
		"idle_max_sec": 45,
		"invincible_buffs": true,
		"respawn_in_place": true,
		"goal": "  击败末影龙  "
	}`
	if err := os.WriteFile(cfgPath, []byte(edited), 0644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(cfgPath, future, future); err != nil {
		t.Fatal(err)
	}

	bot.reloadRuntimeConfigIfChanged()

	bot.mu.RLock()
	cfg := bot.cfg
	bot.mu.RUnlock()
	if cfg.Model != "deepseek-v4.1-flash" || cfg.ReasoningEffort != "high" || cfg.MaxContextTokens != 128000 ||
		cfg.ThinkIntervalSec != 3 || cfg.IdleThrottle || cfg.IdleMinSec != 12 || cfg.IdleMaxSec != 45 ||
		!cfg.InvincibleBuffs || !cfg.RespawnInPlace || cfg.Goal != "击败末影龙" {
		t.Fatalf("unexpected reloaded config: %+v", cfg)
	}
	select {
	case <-bot.triggerCh:
	default:
		t.Fatal("expected triggerCh signal when idle_throttle changed from true to false")
	}

	// Calling reload again without mtime change is a no-op.
	bot.reloadRuntimeConfigIfChanged()

	// Invalid JSON preserves old config.
	if err := os.WriteFile(cfgPath, []byte(`{invalid json`), 0644); err != nil {
		t.Fatal(err)
	}
	future2 := future.Add(2 * time.Second)
	if err := os.Chtimes(cfgPath, future2, future2); err != nil {
		t.Fatal(err)
	}
	bot.reloadRuntimeConfigIfChanged()

	bot.mu.RLock()
	afterBad := bot.cfg
	bot.mu.RUnlock()
	if afterBad.Model != "deepseek-v4.1-flash" || afterBad.Goal != "击败末影龙" || afterBad.IdleThrottle {
		t.Fatalf("invalid JSON must preserve old config, got %+v", afterBad)
	}

	// Re-instantiating New() on existing config.json loads persisted config rather than overwriting it.
	bot2 := New(Config{
		DataDir:  dir,
		Username: "Moo",
		Model:    "fallback-model",
	})
	// Restore valid JSON first so bot2 loads it cleanly.
	if err := os.WriteFile(cfgPath, []byte(edited), 0644); err != nil {
		t.Fatal(err)
	}
	bot2 = New(Config{
		DataDir:  dir,
		Username: "Moo",
		Model:    "fallback-model",
	})
	if bot2.cfg.Model != "deepseek-v4.1-flash" || bot2.cfg.IdleThrottle {
		t.Fatalf("expected existing config.json to be loaded on startup, got %+v", bot2.cfg)
	}
}

func TestHandleIdleThrottleHTTP(t *testing.T) {
	dir := t.TempDir()
	bot := New(Config{
		DataDir:          dir,
		Username:         "Moo",
		Model:            "hy4-flash",
		ReasoningEffort:  "low",
		MaxContextTokens: 64000,
	})

	// OPTIONS -> 204
	rrOpt := httptest.NewRecorder()
	bot.handleIdleThrottle(rrOpt, httptest.NewRequest(http.MethodOptions, "/api/config/idle-throttle", nil))
	if rrOpt.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for OPTIONS, got %d", rrOpt.Code)
	}

	// PUT -> 405
	rrPut := httptest.NewRecorder()
	bot.handleIdleThrottle(rrPut, httptest.NewRequest(http.MethodPut, "/api/config/idle-throttle", nil))
	if rrPut.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for PUT, got %d", rrPut.Code)
	}

	// GET -> 200 (default true)
	rrGet := httptest.NewRecorder()
	bot.handleIdleThrottle(rrGet, httptest.NewRequest(http.MethodGet, "/api/config/idle-throttle", nil))
	if rrGet.Code != http.StatusOK {
		t.Fatalf("expected 200 for GET, got %d", rrGet.Code)
	}
	var getResp struct {
		OK           bool `json:"ok"`
		IdleThrottle bool `json:"idle_throttle"`
	}
	if err := json.Unmarshal(rrGet.Body.Bytes(), &getResp); err != nil || !getResp.OK || !getResp.IdleThrottle {
		t.Fatalf("unexpected GET response: %s", rrGet.Body.String())
	}

	// POST invalid JSON -> 400
	rrBad := httptest.NewRecorder()
	bot.handleIdleThrottle(rrBad, httptest.NewRequest(http.MethodPost, "/api/config/idle-throttle", bytes.NewBufferString(`{bad`)))
	if rrBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid JSON, got %d", rrBad.Code)
	}

	// POST missing boolean -> 400
	rrMissing := httptest.NewRecorder()
	bot.handleIdleThrottle(rrMissing, httptest.NewRequest(http.MethodPost, "/api/config/idle-throttle", bytes.NewBufferString(`{}`)))
	if rrMissing.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing boolean, got %d", rrMissing.Code)
	}

	// POST {"enabled": false} -> 200, persists & wakes triggerCh
	rrOff := httptest.NewRecorder()
	bot.handleIdleThrottle(rrOff, httptest.NewRequest(http.MethodPost, "/api/config/idle-throttle", bytes.NewBufferString(`{"enabled":false}`)))
	if rrOff.Code != http.StatusOK || bot.idleThrottleEnabled() {
		t.Fatalf("expected idle_throttle=false, code=%d enabled=%v", rrOff.Code, bot.idleThrottleEnabled())
	}
	select {
	case <-bot.triggerCh:
	default:
		t.Fatal("expected triggerCh wake when disabling idle_throttle")
	}

	// POST {"idle_throttle": true} -> 200, persists to config.json
	rrOn := httptest.NewRecorder()
	bot.handleIdleThrottle(rrOn, httptest.NewRequest(http.MethodPost, "/api/config/idle-throttle", bytes.NewBufferString(`{"idle_throttle":true}`)))
	if rrOn.Code != http.StatusOK || !bot.idleThrottleEnabled() {
		t.Fatalf("expected idle_throttle=true, code=%d enabled=%v", rrOn.Code, bot.idleThrottleEnabled())
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rc RuntimeConfig
	if err := json.Unmarshal(raw, &rc); err != nil || rc.IdleThrottle == nil || !*rc.IdleThrottle {
		t.Fatalf("expected persisted idle_throttle=true, got %s", string(raw))
	}
}

func TestHasActivePresence(t *testing.T) {
	newBot := func() *MooAgent {
		return New(Config{DataDir: t.TempDir(), Username: "Moo"})
	}

	// 1. webViewers > 0
	b := newBot()
	b.webViewers.Store(1)
	if !b.hasActivePresence(nil) {
		t.Fatal("expected webViewers > 0 to count as active presence")
	}

	// 2. touchWebViewer 45s window
	b = newBot()
	b.touchWebViewer()
	if !b.hasActivePresence(nil) {
		t.Fatal("expected recent touchWebViewer to count as active presence")
	}
	b.mu.Lock()
	b.lastWebViewAt = time.Now().Add(-46 * time.Second)
	b.mu.Unlock()
	if b.hasActivePresence(nil) {
		t.Fatal("expected web view older than 45s to expire")
	}

	// 3. recentIM 10m window
	b = newBot()
	b.mu.Lock()
	b.lastIMAt = time.Now().Add(-5 * time.Minute)
	b.mu.Unlock()
	if !b.hasActivePresence(nil) {
		t.Fatal("expected IM within 10m to count as active presence")
	}
	b.mu.Lock()
	b.lastIMAt = time.Now().Add(-11 * time.Minute)
	b.mu.Unlock()
	if b.hasActivePresence(nil) {
		t.Fatal("expected IM older than 10m to expire")
	}

	// 4. Other players online (case-insensitive self ignored)
	b = newBot()
	w := world.New()
	w.EntityID = 1
	w.X, w.Y, w.Z = 0, 64, 0
	w.Health = 20
	w.Players[[16]byte{1}] = "moo"
	if b.hasActivePresence(w) {
		t.Fatal("self username in Players should not count as another player")
	}
	w.Players[[16]byte{2}] = "Alice"
	if !b.hasActivePresence(w) {
		t.Fatal("other player online should count as active presence")
	}
	delete(w.Players, [16]byte{2})

	// 5. Real combat vs safe house
	w.Retreating = true
	if !b.hasActivePresence(w) {
		t.Fatal("Retreating should count as active presence")
	}
	w.Retreating = false

	w.Health = 8
	if !b.hasActivePresence(w) {
		t.Fatal("Health <= 8 (>0) should count as active presence")
	}
	w.Health = 20

	w.LastDamageAt = time.Now().Add(-10 * time.Second)
	if !b.hasActivePresence(w) {
		t.Fatal("recent damage within 20s should count as active presence")
	}
	w.LastDamageAt = time.Now().Add(-21 * time.Second)

	// Safe house: passive cow nearby and hostile outside 12m -> false
	w.Entities[1] = &world.Entity{ID: 1, TypeName: "zombie", X: 0, Y: 64, Z: 0} // self
	w.Entities[2] = &world.Entity{ID: 2, TypeName: "cow", X: 2, Y: 64, Z: 0}
	w.Entities[3] = &world.Entity{ID: 3, TypeName: "zombie", X: 13, Y: 64, Z: 0}
	if b.hasActivePresence(w) {
		t.Fatal("safe house with distant hostile (>12m) and passive cow should not be active presence")
	}

	// Hostile within 12m -> true
	w.Entities[3].X = 12
	if !b.hasActivePresence(w) {
		t.Fatal("hostile at 12m should count as active presence")
	}
}

func TestRecordGameChatDedupCapAndSince(t *testing.T) {
	b := New(Config{DataDir: t.TempDir(), Username: "Moo"})

	// Blank text ignored.
	b.recordGameChat("Steve", "   ", "chat")
	if chats, seq := b.gameChatsSince(0); chats != nil || seq != 0 {
		t.Fatalf("expected no chats recorded for blank text, got %v seq=%d", chats, seq)
	}

	// Dedup same sender + text within 800ms.
	b.recordGameChat(" Steve ", " hello ", "chat")
	b.recordGameChat("Steve", "hello", "chat")
	chats, seq := b.gameChatsSince(0)
	if len(chats) != 1 || seq != 1 || chats[0].Sender != "Steve" || chats[0].Text != "hello" {
		t.Fatalf("expected 1 deduplicated chat, got %+v seq=%d", chats, seq)
	}

	// Different text or sender is recorded; test cap at 24.
	for i := 2; i <= 30; i++ {
		b.recordGameChat("Steve", fmt.Sprintf("msg-%d", i), "chat")
	}
	all, latest := b.gameChatsSince(0)
	if latest != 30 || len(all) != 24 {
		t.Fatalf("expected 24 capped chats and seq=30, got len=%d latest=%d", len(all), latest)
	}
	if all[0].ID != 7 || all[23].ID != 30 {
		t.Fatalf("expected IDs 7..30, got %d..%d", all[0].ID, all[23].ID)
	}

	partial, latest2 := b.gameChatsSince(28)
	if latest2 != 30 || len(partial) != 2 || partial[0].ID != 29 || partial[1].ID != 30 {
		t.Fatalf("unexpected gameChatsSince(28): %+v seq=%d", partial, latest2)
	}
	if none, _ := b.gameChatsSince(30); none != nil {
		t.Fatalf("expected nil when caught up, got %+v", none)
	}
}

func TestEnqueuePlayerChatFiltering(t *testing.T) {
	b := New(Config{DataDir: t.TempDir(), Username: "Moo"})
	w := world.New()
	b.mu.Lock()
	b.world = w
	b.mu.Unlock()

	for _, ignored := range []string{"", "   ", "Moo", "moo", "Rcon", "rcon", "Server", "server", "[System]", " [Admin]"} {
		b.enqueuePlayerChat(ignored, "hi")
	}
	b.mu.RLock()
	if len(b.pendingInputs) != 0 {
		t.Fatalf("expected filtered senders not to enqueue, got %v", b.pendingInputs)
	}
	b.mu.RUnlock()
	if w.ChatSeq != 0 {
		t.Fatalf("expected ChatSeq=0 for filtered senders, got %d", w.ChatSeq)
	}

	b.enqueuePlayerChat(" Steve ", "need iron")
	b.mu.RLock()
	gotInputs := append([]string(nil), b.pendingInputs...)
	b.mu.RUnlock()
	if len(gotInputs) != 1 || gotInputs[0] != "[游戏公屏] Steve：need iron" {
		t.Fatalf("unexpected pendingInputs: %v", gotInputs)
	}
	if w.ChatSeq != 1 {
		t.Fatalf("expected ChatSeq=1, got %d", w.ChatSeq)
	}
	// Second rapid routine message from the same sender must be enqueued WITHOUT re-bumping ChatSeq (anti ping-pong).
	b.enqueuePlayerChat("Steve", "收到，好的")
	if w.ChatSeq != 1 {
		t.Fatalf("expected ChatSeq to stay 1 during cooldown, got %d", w.ChatSeq)
	}
	// Message from a different sender still interrupts immediately.
	b.enqueuePlayerChat("Alex", "hi")
	if w.ChatSeq != 2 {
		t.Fatalf("expected ChatSeq=2 for different sender, got %d", w.ChatSeq)
	}
	select {
	case <-b.triggerCh:
	default:
		t.Fatal("expected triggerCh wake on real player chat")
	}
	for {
		select {
		case <-b.triggerCh:
		default:
			goto drained
		}
	}
drained:

	// Paused agent still queues input without signaling triggerCh.
	b.mu.Lock()
	b.paused = true
	b.mu.Unlock()
	b.enqueuePlayerChat("Alex", "paused msg")
	select {
	case <-b.triggerCh:
		t.Fatal("paused agent should not signal triggerCh")
	default:
	}
}

func TestSnapshotAndRenderMilestonesAndNearbyHostilesBrief(t *testing.T) {
	b := New(Config{
		DataDir:          t.TempDir(),
		Username:         "Moo",
		ThinkIntervalSec: 7,
	})

	// Nil world cases.
	if ms := b.renderMilestones(); ms != "" {
		t.Fatalf("expected empty milestones for nil world, got %q", ms)
	}
	if brief := b.nearbyHostilesBrief(nil, 12); brief != "无" {
		t.Fatalf("expected 无 for nil world, got %q", brief)
	}
	snapNil := b.snapshot()
	agentNil := snapNil["agent"].(map[string]any)
	if agentNil["pos"] != nil || agentNil["hp"] != 0 || agentNil["time"] != "day" {
		t.Fatalf("unexpected nil-world snapshot: %+v", agentNil)
	}

	// Populated world.
	w := world.New()
	w.EntityID = 1
	w.PositionReady = true
	w.X, w.Y, w.Z = 10.4, 64.0, -5.6
	w.Yaw, w.Pitch = 90.2, -12.7
	w.GameMode = "survival"
	w.Dimension = "minecraft:the_nether"
	w.Health = 17.6
	w.Food = 15
	w.ExpLevel = 23
	w.DayTime = 14000 // night
	w.Inv[5] = world.Slot{Name: "diamond_helmet", Count: 1}
	w.Inv[8] = world.Slot{Name: "iron_boots", Count: 1}
	w.Inv[36] = world.Slot{Name: "cooked_beef", Count: 5}
	w.Chunks[world.ChunkKey{X: 0, Z: 0}] = &world.Chunk{}

	w.Entities[1] = &world.Entity{ID: 1, TypeName: "player", PlayerName: "Moo", X: 10.4, Y: 64, Z: -5.6}
	w.Entities[2] = &world.Entity{ID: 2, TypeName: "player", PlayerName: "Alice", X: 13.4, Y: 64, Z: -5.6}
	w.Entities[3] = &world.Entity{ID: 3, TypeName: "cow", X: 11.4, Y: 64, Z: -5.6}
	for i := 0; i < 15; i++ {
		id := int32(10 + i)
		w.Entities[id] = &world.Entity{ID: id, TypeName: "zombie", X: 12.4 + float64(i)*0.5, Y: 64, Z: -5.6}
	}
	w.Entities[99] = &world.Entity{ID: 99, TypeName: "creeper", X: 50, Y: 64, Z: 0} // > 24m

	b.mu.Lock()
	b.world = w
	b.online = true
	b.currentAction = "巡逻中"
	for i := 0; i < 95; i++ {
		b.logs = append(b.logs, LogEntry{Level: "SYS", Msg: fmt.Sprintf("log-%d", i)})
	}
	b.mu.Unlock()
	b.marks.Save("home", [3]int{10, 64, -5}, "base")

	ms := b.renderMilestones()
	if !strings.Contains(ms, "维度=the_nether") || !strings.Contains(ms, "等级=23") || !strings.Contains(ms, "护甲=[diamond_helmet,iron_boots]") {
		t.Fatalf("unexpected renderMilestones: %q", ms)
	}

	// Default empty dimension falls back to overworld.
	w.Mu.Lock()
	w.Dimension = ""
	w.Mu.Unlock()
	if ms2 := b.renderMilestones(); !strings.Contains(ms2, "维度=overworld") {
		t.Fatalf("expected overworld fallback in milestones, got %q", ms2)
	}

	snap := b.snapshot()
	logs := snap["logs"].([]LogEntry)
	if len(logs) != 80 || logs[0].Msg != "log-15" || logs[79].Msg != "log-94" {
		t.Fatalf("expected logs capped at last 80 (log-15..log-94), got len=%d first=%v", len(logs), logs[0])
	}
	agentMap := snap["agent"].(map[string]any)
	if agentMap["time"] != "night" || agentMap["hp"] != 18 || agentMap["food"] != 15 {
		t.Fatalf("unexpected agent snapshot stats: %+v", agentMap)
	}
	players := agentMap["players"].([]map[string]any)
	if len(players) != 1 || players[0]["name"] != "Alice" {
		t.Fatalf("unexpected players in snapshot: %+v", players)
	}
	hostiles := agentMap["hostiles"].([]map[string]any)
	if len(hostiles) != 12 {
		t.Fatalf("expected hostiles capped at 12, got %d", len(hostiles))
	}
	inv := agentMap["inv"].(map[string]int)
	if inv["cooked_beef"] != 5 {
		t.Fatalf("expected cooked_beef=5 in snapshot inv, got %+v", inv)
	}

	// nearbyHostilesBrief: sorted and capped at 5.
	brief := b.nearbyHostilesBrief(w, 12)
	if len(strings.Split(brief, ", ")) != 5 {
		t.Fatalf("expected 5 hostiles in brief, got %q", brief)
	}
	if !strings.Contains(brief, "(2.0m)") {
		t.Fatalf("expected closest hostile at 2.0m first, got %q", brief)
	}

	// No hostiles within radius -> fallback text.
	if farBrief := b.nearbyHostilesBrief(w, 0.5); !strings.Contains(farBrief, "附近12格未见近身敌对生物") {
		t.Fatalf("unexpected empty brief: %q", farBrief)
	}

	// PositionReady=false omits pos and entities in snapshot.
	w.Mu.Lock()
	w.PositionReady = false
	w.Mu.Unlock()
	snapNoPos := b.snapshot()["agent"].(map[string]any)
	if snapNoPos["pos"] != nil || len(snapNoPos["players"].([]map[string]any)) != 0 {
		t.Fatalf("expected nil pos and empty players when PositionReady=false, got %+v", snapNoPos)
	}
	_ = tools.Mark{}
}

func TestEnqueueIMMessageAndSkinHelpers(t *testing.T) {
	b := New(Config{DataDir: t.TempDir(), Username: "Moo"})
	b.enqueueIMMessage("Discord", "u1", "c1", "group", "Alex", "hello moo")
	b.enqueueIMMessage("Feishu", "u2", "c2", "private", "", "dm")

	b.mu.RLock()
	inputs := append([]string(nil), b.pendingInputs...)
	lastIM := b.lastIMAt
	b.mu.RUnlock()
	if lastIM.IsZero() || len(inputs) != 2 {
		t.Fatalf("expected 2 IM inputs and non-zero lastIMAt, got len=%d", len(inputs))
	}
	if !strings.Contains(inputs[0], "Discord频道 | Alex") || !strings.Contains(inputs[1], "Feishu私聊 | 未绑定用户") {
		t.Fatalf("unexpected IM input formatting: %v", inputs)
	}

	// isValidMCUsername
	for _, good := range []string{"Steve", "moo_01", "A123456789012345"} {
		if !isValidMCUsername(good) {
			t.Errorf("expected valid username %q", good)
		}
	}
	for _, bad := range []string{"", "too_long_username_17", "bad-name", "bad space"} {
		if isValidMCUsername(bad) {
			t.Errorf("expected invalid username %q", bad)
		}
	}

	// extractSkinURLFromBase64
	payload := `{"textures":{"SKIN":{"url":"http://textures.minecraft.net/texture/abc"}}}`
	b64 := base64.StdEncoding.EncodeToString([]byte(payload))
	if got := extractSkinURLFromBase64(b64); got != "https://textures.minecraft.net/texture/abc" {
		t.Fatalf("unexpected extracted skin URL: %q", got)
	}
	if got := extractSkinURLFromBase64("%%%not-base64%%%"); got != "" {
		t.Fatalf("expected empty for invalid base64, got %q", got)
	}

	// handlePlayerSkin: empty name and self username redirect
	rrEmpty := httptest.NewRecorder()
	b.handlePlayerSkin(rrEmpty, httptest.NewRequest(http.MethodGet, "/api/skin", nil))
	if rrEmpty.Code != http.StatusFound || rrEmpty.Header().Get("Location") != "/mc/entity/player/wide/steve.png" {
		t.Fatalf("unexpected empty skin redirect: code=%d loc=%q", rrEmpty.Code, rrEmpty.Header().Get("Location"))
	}

	rrSelf := httptest.NewRecorder()
	b.handlePlayerSkin(rrSelf, httptest.NewRequest(http.MethodGet, "/api/skin?name=Moo", nil))
	if rrSelf.Code != http.StatusFound || rrSelf.Header().Get("Location") != "/mc/entity/player/wide/steve.png" {
		t.Fatalf("unexpected self skin redirect: code=%d loc=%q", rrSelf.Code, rrSelf.Header().Get("Location"))
	}

	// Cached skin hit
	skinCacheMu.Lock()
	skinCacheData["cacheduser"] = []byte("fake-png-bytes-payload")
	skinCacheMu.Unlock()
	t.Cleanup(func() {
		skinCacheMu.Lock()
		delete(skinCacheData, "cacheduser")
		skinCacheMu.Unlock()
	})
	rrCached := httptest.NewRecorder()
	b.handlePlayerSkin(rrCached, httptest.NewRequest(http.MethodGet, "/api/skin?name=CachedUser", nil))
	if rrCached.Code != http.StatusOK || rrCached.Header().Get("Content-Type") != "image/png" || rrCached.Body.String() != "fake-png-bytes-payload" {
		t.Fatalf("unexpected cached skin response: code=%d body=%q", rrCached.Code, rrCached.Body.String())
	}
}

func TestWorldStreamDTOAndChunkHandlers(t *testing.T) {
	b := New(Config{DataDir: t.TempDir(), Username: "Moo"})

	// Nil world DTO.
	dtoNil, _, _, _ := b.buildWorldStateDTO(true, true, 0)
	if dtoNil.Online || dtoNil.Dim != "overworld" {
		t.Fatalf("unexpected nil-world DTO: %+v", dtoNil)
	}

	// Missing c/s -> 400.
	rrMissing := httptest.NewRecorder()
	b.handleWorldChunks(rrMissing, httptest.NewRequest(http.MethodGet, "/api/world/chunks", nil))
	if rrMissing.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when c and s missing, got %d", rrMissing.Code)
	}

	// Nil world chunks -> empty MCHK v1 frame (0 chunks).
	rrNilW := httptest.NewRecorder()
	b.handleWorldChunks(rrNilW, httptest.NewRequest(http.MethodGet, "/api/world/chunks?c=0,0", nil))
	if rrNilW.Code != http.StatusOK || rrNilW.Header().Get("Content-Encoding") != "zstd" {
		t.Fatalf("unexpected nil-world chunks response: code=%d enc=%q", rrNilW.Code, rrNilW.Header().Get("Content-Encoding"))
	}

	stone := testBlockID(t, "stone")
	water := testBlockID(t, "water")
	w := newFlatTestWorld(stone)
	w.EntityID = 1
	w.X, w.Y, w.Z = 8.5, 64.0, 8.5
	w.HeldSlot = 0
	w.Inv[36] = world.Slot{Name: "diamond_sword", Count: 1, Damage: 5, Enchanted: true}
	w.Inv[5] = world.Slot{Name: "diamond_helmet", Count: 1}
	w.Inv[6] = world.Slot{Name: "diamond_chestplate", Count: 1}
	w.Effects[world.EffectFireResistance] = 1
	w.DigActive = true
	w.DigX, w.DigY, w.DigZ = 8, 63, 8
	w.DigStartMs = time.Now().Add(-200 * time.Millisecond).UnixMilli()
	w.DigDurMs = 1000
	setWorldBlock(w, 8, 65, 8, water)

	// Mark chunk (0,0) rev and add dirty section + entities (item inside/outside 28m, zombie inside 64m).
	w.Chunks[world.ChunkKey{X: 0, Z: 0}].Rev = 3
	w.DirtySeq = 5
	w.DirtySections = []world.DirtySectionEntry{{CX: 0, SY: 4, CZ: 0, Seq: 5}}
	w.Entities[2] = &world.Entity{ID: 2, TypeName: "item", ItemName: "apple", X: 10, Y: 64, Z: 8}
	w.Entities[3] = &world.Entity{ID: 3, TypeName: "item", ItemName: "apple", X: 50, Y: 64, Z: 8} // >28m ignored
	w.Entities[4] = &world.Entity{ID: 4, TypeName: "zombie", X: 40, Y: 64, Z: 8}

	b.mu.Lock()
	b.world = w
	b.online = true
	b.currentAction = "挖掘"
	b.mu.Unlock()

	dto, chunkHash, invHash, latestSeq := b.buildWorldStateDTO(true, true, 3)
	if !dto.Online || !dto.InWater || dto.HeldItem != "diamond_sword" || dto.Dig == nil || len(dto.Effects) != 1 ||
		dto.Inv == nil || dto.Inv.ArmorPoints != armorDefensePoints("diamond_helmet")+armorDefensePoints("diamond_chestplate") ||
		len(dto.Entities) != 2 || len(dto.Chunks) == 0 || len(dto.Dirty) != 1 || dto.Dirty[0] != "0,4,0" ||
		chunkHash == 0 || invHash == 0 || latestSeq != 5 {
		t.Fatalf("unexpected worldStateDTO: %+v (chunkHash=%d invHash=%d seq=%d)", dto, chunkHash, invHash, latestSeq)
	}

	// Single-section ?s=0,4,0 with pure binary MCHK v1 + zstd compression.
	reqSec := httptest.NewRequest(http.MethodGet, "/api/world/chunks?s=0,4,0", nil)
	rrSec := httptest.NewRecorder()
	b.handleWorldChunks(rrSec, reqSec)
	if rrSec.Code != http.StatusOK || rrSec.Header().Get("Content-Encoding") != "zstd" {
		t.Fatalf("expected 200 zstd section response, code=%d enc=%q", rrSec.Code, rrSec.Header().Get("Content-Encoding"))
	}
	zdec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer zdec.Close()
	rawSec, err := zdec.DecodeAll(rrSec.Body.Bytes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rawSec) < 26 || string(rawSec[0:4]) != "MCHK" {
		t.Fatalf("expected MCHK v1 binary header, got len=%d magic=%q", len(rawSec), string(rawSec[:min(4, len(rawSec))]))
	}
	if nChunks := int(rawSec[6]) | int(rawSec[7])<<8; nChunks != 1 {
		t.Fatalf("expected 1 chunk in section frame, got %d", nChunks)
	}
	if nSecs := int(rawSec[24]) | int(rawSec[25])<<8; nSecs != 1 {
		t.Fatalf("expected 1 section in ?s=0,4,0 frame, got %d", nSecs)
	}

	// Full chunk ?c=0,0 plus single-state section RLE encoding (MCHK v1 binary + zstd + cached).
	w.Chunks[world.ChunkKey{X: 0, Z: 0}].Sections[10] = &world.Section{SingleState: uint16(stone)}
	rrChunk := httptest.NewRecorder()
	b.handleWorldChunks(rrChunk, httptest.NewRequest(http.MethodGet, "/api/world/chunks?c=0,0", nil))
	if rrChunk.Code != http.StatusOK || rrChunk.Header().Get("Content-Encoding") != "zstd" {
		t.Fatalf("expected 200 zstd for ?c=0,0, got code=%d enc=%q", rrChunk.Code, rrChunk.Header().Get("Content-Encoding"))
	}
	rawChunk, err := zdec.DecodeAll(rrChunk.Body.Bytes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rawChunk) < 26 || string(rawChunk[0:4]) != "MCHK" {
		t.Fatalf("expected MCHK v1 binary header on full chunk, got len=%d", len(rawChunk))
	}
	if nChunks := int(rawChunk[6]) | int(rawChunk[7])<<8; nChunks != 1 {
		t.Fatalf("expected 1 chunk in full chunk frame, got %d", nChunks)
	}
	if nSecs := int(rawChunk[24]) | int(rawChunk[25])<<8; nSecs < 2 {
		t.Fatalf("expected at least 2 non-empty sections in full chunk binary frame, got %d", nSecs)
	}
}
