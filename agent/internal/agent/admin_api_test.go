package agent

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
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
