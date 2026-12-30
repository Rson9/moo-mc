package agent

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/policy"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestAdminAPIAuthRateLimitAndHotReload(t *testing.T) {
	tmpDir := t.TempDir()
	bot := New(Config{
		DataDir:       tmpDir,
		Model:         "hy4-flash",
		AdminPassword: "SuperStrong#Password!2026",
	})

	// 1. Wrong password -> 401
	req := httptest.NewRequest(http.MethodPost, "/api/admin/login", bytes.NewBufferString(`{"password":"wrong"}`))
	req.RemoteAddr = "1.2.3.4:12345"
	rr := httptest.NewRecorder()
	bot.handleAdminLogin(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong password, got %d", rr.Code)
	}

	// 2. 4 more wrong attempts -> 5th triggers rate limit on next attempt (429)
	for i := 0; i < 4; i++ {
		r := httptest.NewRequest(http.MethodPost, "/api/admin/login", bytes.NewBufferString(`{"password":"wrong"}`))
		r.RemoteAddr = "1.2.3.4:12345"
		w := httptest.NewRecorder()
		bot.handleAdminLogin(w, r)
	}
	rBlocked := httptest.NewRequest(http.MethodPost, "/api/admin/login", bytes.NewBufferString(`{"password":"SuperStrong#Password!2026"}`))
	rBlocked.RemoteAddr = "1.2.3.4:12345"
	wBlocked := httptest.NewRecorder()
	bot.handleAdminLogin(wBlocked, rBlocked)
	if wBlocked.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after 5 failed attempts, got %d", wBlocked.Code)
	}

	// 3. Valid POST /api/admin/config from clean IP hot-reloads and persists config.json
	body := `{"model":"deepseek-v4.1-flash","reasoning_effort":"low","idle_throttle":true,"idle_min_sec":15,"idle_max_sec":35,"goal":"建造末地农场"}`
	rPost := httptest.NewRequest(http.MethodPost, "/api/admin/config", bytes.NewBufferString(body))
	rPost.RemoteAddr = "5.6.7.8:9999"
	rPost.Header.Set("X-Admin-Password", "SuperStrong#Password!2026")
	wPost := httptest.NewRecorder()
	bot.handleAdminConfig(wPost, rPost)
	if wPost.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid admin config save, got %d: %s", wPost.Code, wPost.Body.String())
	}

	raw, err := os.ReadFile(filepath.Join(tmpDir, "config.json"))
	if err != nil {
		t.Fatalf("read config.json: %v", err)
	}
	var saved RuntimeConfig
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("unmarshal config.json: %v", err)
	}
	if saved.Model != "deepseek-v4.1-flash" || saved.ReasoningEffort != "low" || saved.IdleMinSec != 15 || saved.Goal != "建造末地农场" {
		t.Fatalf("unexpected persisted config: %+v", saved)
	}
}

func TestAdminAPIEdgeCases(t *testing.T) {
	// 1. Unconfigured AdminPassword -> 503 on login, config GET/POST, alert-test.
	unconfigured := New(Config{DataDir: t.TempDir(), Model: "hy4-flash"})
	for _, tc := range []struct {
		name    string
		handler func(http.ResponseWriter, *http.Request)
		method  string
		path    string
		body    string
	}{
		{"login", unconfigured.handleAdminLogin, http.MethodPost, "/api/admin/login", `{"password":"x"}`},
		{"config_get", unconfigured.handleAdminConfig, http.MethodGet, "/api/admin/config", ""},
		{"alert_test", unconfigured.handleAdminAlertTest, http.MethodPost, "/api/admin/alert-test", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		rr := httptest.NewRecorder()
		tc.handler(rr, req)
		if rr.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: expected 503 when admin unconfigured, got %d (%s)", tc.name, rr.Code, rr.Body.String())
		}
	}

	// 2. Configured admin without email alerter.
	bot := New(Config{
		DataDir:          t.TempDir(),
		Model:            "hy4-flash",
		ReasoningEffort:  "medium",
		MaxContextTokens: 64000,
		IdleMinSec:       20,
		IdleMaxSec:       40,
		AdminPassword:    "Secret#123",
	})

	// GET /api/admin/config -> 200
	reqGet := httptest.NewRequest(http.MethodGet, "/api/admin/config", nil)
	reqGet.RemoteAddr = "10.0.0.1:1111"
	reqGet.Header.Set("X-Admin-Password", "Secret#123")
	rrGet := httptest.NewRecorder()
	bot.handleAdminConfig(rrGet, reqGet)
	if rrGet.Code != http.StatusOK {
		t.Fatalf("expected 200 on GET /api/admin/config, got %d: %s", rrGet.Code, rrGet.Body.String())
	}
	var getPayload struct {
		OK           bool           `json:"ok"`
		AlertEnabled bool           `json:"alertEnabled"`
		ModelPresets []string       `json:"modelPresets"`
		Config       map[string]any `json:"config"`
	}
	if err := json.Unmarshal(rrGet.Body.Bytes(), &getPayload); err != nil {
		t.Fatalf("unmarshal GET config: %v", err)
	}
	if !getPayload.OK || getPayload.AlertEnabled || len(getPayload.ModelPresets) == 0 || getPayload.Config["model"] != "hy4-flash" {
		t.Fatalf("unexpected GET /api/admin/config payload: %+v", getPayload)
	}

	// POST /api/admin/config with invalid JSON -> 400
	reqBad := httptest.NewRequest(http.MethodPost, "/api/admin/config", bytes.NewBufferString(`{not-json`))
	reqBad.RemoteAddr = "10.0.0.1:1111"
	reqBad.Header.Set("X-Admin-Password", "Secret#123")
	rrBad := httptest.NewRecorder()
	bot.handleAdminConfig(rrBad, reqBad)
	if rrBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid JSON, got %d: %s", rrBad.Code, rrBad.Body.String())
	}

	// POST /api/admin/config clamps idle_max_sec < idle_min_sec and updates paused.
	reqClamp := httptest.NewRequest(http.MethodPost, "/api/admin/config", bytes.NewBufferString(`{"idle_min_sec":50,"idle_max_sec":10,"paused":true}`))
	reqClamp.RemoteAddr = "10.0.0.1:1111"
	reqClamp.Header.Set("X-Admin-Password", "Secret#123")
	rrClamp := httptest.NewRecorder()
	bot.handleAdminConfig(rrClamp, reqClamp)
	if rrClamp.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid clamp POST, got %d", rrClamp.Code)
	}
	bot.mu.RLock()
	if bot.cfg.IdleMinSec != 50 || bot.cfg.IdleMaxSec != 50 || !bot.paused {
		t.Fatalf("expected clamped idle_max_sec=50 and paused=true, got min=%d max=%d paused=%v", bot.cfg.IdleMinSec, bot.cfg.IdleMaxSec, bot.paused)
	}
	bot.mu.RUnlock()

	// POST /api/admin/alert-test with unconfigured alerter -> 400
	reqAlert := httptest.NewRequest(http.MethodPost, "/api/admin/alert-test", nil)
	reqAlert.RemoteAddr = "10.0.0.1:1111"
	reqAlert.Header.Set("X-Admin-Password", "Secret#123")
	rrAlert := httptest.NewRecorder()
	bot.handleAdminAlertTest(rrAlert, reqAlert)
	if rrAlert.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on unconfigured alert-test, got %d: %s", rrAlert.Code, rrAlert.Body.String())
	}

	// Method / OPTIONS / IP header extraction edge cases.
	rrOpt := httptest.NewRecorder()
	bot.handleAdminConfig(rrOpt, httptest.NewRequest(http.MethodOptions, "/api/admin/config", nil))
	if rrOpt.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for OPTIONS, got %d", rrOpt.Code)
	}
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/admin/config", nil)
	reqDel.RemoteAddr = "10.0.0.1:1111"
	reqDel.Header.Set("X-Admin-Password", "Secret#123")
	rrDel := httptest.NewRecorder()
	bot.handleAdminConfig(rrDel, reqDel)
	if rrDel.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for DELETE, got %d", rrDel.Code)
	}

	rXRI := httptest.NewRequest(http.MethodGet, "/", nil)
	rXRI.Header.Set("X-Real-IP", "203.0.113.9")
	if got := clientIPFromRequest(rXRI); got != "203.0.113.9" {
		t.Fatalf("expected X-Real-IP 203.0.113.9, got %q", got)
	}
	rXFF := httptest.NewRequest(http.MethodGet, "/", nil)
	rXFF.Header.Set("X-Forwarded-For", "198.51.100.7, 10.0.0.1")
	if got := clientIPFromRequest(rXFF); got != "198.51.100.7" {
		t.Fatalf("expected first XFF IP 198.51.100.7, got %q", got)
	}

	// Zero hardcoded peer bot names: empty PeerBots must NEVER treat "moo" as a peer bot.
	bot.mu.Lock()
	bot.cfg.Username = "yoo"
	bot.cfg.PeerBots = nil
	bot.mu.Unlock()
	if bot.isPeerBot("moo") {
		t.Fatalf("isPeerBot(moo) must be false when PeerBots is empty")
	}

	// POST /api/admin/config hot-reloads policy overrides into atomic policy store.
	prevPolicy := *policy.Get()
	defer policy.Set(prevPolicy)
	reqPol := httptest.NewRequest(http.MethodPost, "/api/admin/config", bytes.NewBufferString(`{"policy":{"planner":{"anomaly_deaths":5},"goal":{"hunt_explore_hops":4}}}`))
	reqPol.RemoteAddr = "10.0.0.1:1111"
	reqPol.Header.Set("X-Admin-Password", "Secret#123")
	rrPol := httptest.NewRecorder()
	bot.handleAdminConfig(rrPol, reqPol)
	if rrPol.Code != http.StatusOK {
		t.Fatalf("expected 200 on policy POST, got %d: %s", rrPol.Code, rrPol.Body.String())
	}
	if policy.Get().Planner.AnomalyDeaths != 5 || policy.Get().Goal.HuntExploreHops != 4 {
		t.Fatalf("expected hot-updated policy, got %+v", policy.Get())
	}

	// Anti-spam public chat folding: rapid repeated messages from same sender fold in-place without stacking or bumping world.ChatSeq.
	w := world.New()
	bot.mu.Lock()
	bot.world = w
	bot.pendingInputs = nil
	bot.lastPeerWakeAt = nil
	bot.mu.Unlock()
	beforeSeq := w.ChatSeq
	bot.enqueuePlayerChat("Alice", "HP3 快给我熟肉！")
	bot.enqueuePlayerChat("Alice", "HP3 贴身别分开！")
	bot.enqueuePlayerChat("Alice", "HP3 速回屋！")
	if w.ChatSeq != beforeSeq {
		t.Fatalf("ordinary public chat must not interrupt active movement via world.ChatSeq")
	}
	bot.mu.Lock()
	gotPending := append([]string(nil), bot.pendingInputs...)
	bot.mu.Unlock()
	if len(gotPending) != 1 || gotPending[0] != "[游戏公屏] Alice：HP3 速回屋！" {
		t.Fatalf("expected 3 rapid messages from Alice to fold into 1 latest entry, got %+v", gotPending)
	}

	// Perception frame separation: in-game speech -> ambient_speech_heard (not priority), Discord -> operator_directives (priority).
	ch1, _ := classifyPendingInput("[游戏公屏] Alice：快回来")
	ch2, _ := classifyPendingInput("[Discord频道 | Justin] 修建自动化农庄")
	ch3, _ := classifyPendingInput("[定时提醒到点] 收铁锭")
	if ch1 != "ambient" || ch2 != "operator" || ch3 != "system" {
		t.Fatalf("unexpected channel classification: %q %q %q", ch1, ch2, ch3)
	}

	// Physics-based combat viability:
	// HP=5 with iron_sword (DPS=9) + shield + iron armor (45% red) vs 1 melee zombie -> FIGHT (do not blindly flee!).
	rp := policy.Default().Reflex
	if evaluateShouldRetreat(true, 4.0, 1, 5.0, false, true, true, false, false, false, false, 9.0, 0.45, rp) {
		t.Fatalf("expected 1v1 armed+shielded fight at HP=5 to counterattack instead of blindly retreating")
	}
	// Same HP=5 against 3 mobs -> RETREAT!
	if !evaluateShouldRetreat(true, 4.0, 3, 5.0, false, true, true, false, false, false, false, 9.0, 0.45, rp) {
		t.Fatalf("expected 1v3 surround at HP=5 to retreat")
	}
	// Critical HP=3 -> RETREAT even 1v1!
	if !evaluateShouldRetreat(true, 4.0, 1, 3.0, false, true, true, false, false, false, false, 9.0, 0.45, rp) {
		t.Fatalf("expected critical HP=3 to retreat")
	}
	// Ranged threat at HP=5 -> RETREAT!
	if !evaluateShouldRetreat(true, 10.0, 1, 5.0, false, true, true, false, true, false, false, 9.0, 0.45, rp) {
		t.Fatalf("expected ranged threat at HP=5 to retreat")
	}
}
