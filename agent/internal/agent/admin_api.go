package agent

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/policy"
)

type adminFailWindow struct {
	fails   int
	resetAt time.Time
}

type adminGuard struct {
	mu    sync.Mutex
	fails map[string]*adminFailWindow
}

func newAdminGuard() *adminGuard {
	return &adminGuard{fails: make(map[string]*adminFailWindow)}
}

func clientIPFromRequest(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("X-Real-IP")); ip != "" {
		return ip
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if first, _, ok := strings.Cut(xff, ","); ok {
			return strings.TrimSpace(first)
		}
		return xff
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func (g *adminGuard) isBlocked(ip string) (bool, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	w := g.fails[ip]
	if w == nil {
		return false, 0
	}
	now := time.Now()
	if now.After(w.resetAt) {
		delete(g.fails, ip)
		return false, 0
	}
	if w.fails >= 5 {
		return true, time.Until(w.resetAt)
	}
	return false, 0
}

func (g *adminGuard) recordFailure(ip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	w := g.fails[ip]
	if w == nil || now.After(w.resetAt) {
		g.fails[ip] = &adminFailWindow{fails: 1, resetAt: now.Add(5 * time.Minute)}
		return
	}
	w.fails++
}

func (g *adminGuard) recordSuccess(ip string) {
	g.mu.Lock()
	delete(g.fails, ip)
	g.mu.Unlock()
}

func (a *MooAgent) checkAdminAuth(rw http.ResponseWriter, r *http.Request, bodyPassword string) bool {
	if a.cfg.AdminPassword == "" {
		rw.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(rw).Encode(map[string]any{"ok": false, "error": "admin_not_configured"})
		return false
	}
	ip := clientIPFromRequest(r)
	if blocked, retryIn := a.adminGuard.isBlocked(ip); blocked {
		rw.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(rw).Encode(map[string]any{
			"ok":           false,
			"error":        "too_many_attempts",
			"retryAfterMs": retryIn.Milliseconds(),
		})
		return false
	}
	provided := strings.TrimSpace(r.Header.Get("X-Admin-Password"))
	if provided == "" {
		provided = strings.TrimSpace(bodyPassword)
	}
	if provided == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(a.cfg.AdminPassword)) != 1 {
		a.adminGuard.recordFailure(ip)
		rw.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(rw).Encode(map[string]any{"ok": false, "error": "invalid_password"})
		return false
	}
	a.adminGuard.recordSuccess(ip)
	return true
}

func setAdminCORS(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET,POST,OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type,X-Admin-Password")
}

func (a *MooAgent) handleAdminLogin(rw http.ResponseWriter, r *http.Request) {
	setAdminCORS(rw)
	if r.Method == http.MethodOptions {
		rw.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		rw.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if !a.checkAdminAuth(rw, r, req.Password) {
		return
	}
	_ = json.NewEncoder(rw).Encode(map[string]any{"ok": true})
}

func (a *MooAgent) handleAdminConfig(rw http.ResponseWriter, r *http.Request) {
	setAdminCORS(rw)
	if r.Method == http.MethodOptions {
		rw.WriteHeader(http.StatusNoContent)
		return
	}
	if !a.checkAdminAuth(rw, r, "") {
		return
	}
	if r.Method == http.MethodGet {
		a.mu.RLock()
		cfg := map[string]any{
			"model":              a.cfg.Model,
			"reasoning_effort":   a.cfg.ReasoningEffort,
			"max_context_tokens": a.cfg.MaxContextTokens,
			"think_interval_sec": a.cfg.ThinkIntervalSec,
			"idle_throttle":      a.cfg.IdleThrottle,
			"idle_min_sec":       a.cfg.IdleMinSec,
			"idle_max_sec":       a.cfg.IdleMaxSec,
			"invincible_buffs":   a.cfg.InvincibleBuffs,
			"respawn_in_place":   a.cfg.RespawnInPlace,
			"goal":               a.cfg.Goal,
			"paused":             a.paused,
		}
		online := a.online
		var presets []string
		seenPreset := make(map[string]bool)
		addPreset := func(m string) {
			m = strings.TrimSpace(m)
			if m != "" && !seenPreset[m] {
				seenPreset[m] = true
				presets = append(presets, m)
			}
		}
		for _, m := range a.cfg.ModelPresets {
			addPreset(m)
		}
		addPreset(a.cfg.Model)
		addPreset(a.cfg.PlannerModel)
		a.mu.RUnlock()
		alertEnabled := a.alerter != nil && a.alerter.Enabled()
		_ = json.NewEncoder(rw).Encode(map[string]any{
			"ok":           true,
			"config":       cfg,
			"policy":       policy.Get(),
			"online":       online,
			"alertEnabled": alertEnabled,
			"modelPresets": presets,
		})
		return
	}
	if r.Method != http.MethodPost {
		rw.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Model            *string         `json:"model"`
		ReasoningEffort  *string         `json:"reasoning_effort"`
		MaxContextTokens *int            `json:"max_context_tokens"`
		ThinkIntervalSec *int            `json:"think_interval_sec"`
		IdleThrottle     *bool           `json:"idle_throttle"`
		IdleMinSec       *int            `json:"idle_min_sec"`
		IdleMaxSec       *int            `json:"idle_max_sec"`
		InvincibleBuffs  *bool           `json:"invincible_buffs"`
		RespawnInPlace   *bool           `json:"respawn_in_place"`
		Goal             *string         `json:"goal"`
		PeerBots         *[]string       `json:"peer_bots"`
		Policy           json.RawMessage `json:"policy"`
		Paused           *bool           `json:"paused"`
		WakeNow          bool            `json:"wake_now"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		rw.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(rw).Encode(map[string]any{"ok": false, "error": "invalid_json"})
		return
	}

	p := a.configFilePath()
	var rc RuntimeConfig
	if raw, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(raw, &rc)
	}

	a.mu.Lock()
	if rc.Model == "" {
		rc.Model = a.cfg.Model
	}
	if rc.ReasoningEffort == "" {
		rc.ReasoningEffort = a.cfg.ReasoningEffort
	}
	if rc.MaxContextTokens <= 0 {
		rc.MaxContextTokens = a.cfg.MaxContextTokens
	}
	if rc.IdleThrottle == nil {
		v := a.cfg.IdleThrottle
		rc.IdleThrottle = &v
	}

	if req.Model != nil && strings.TrimSpace(*req.Model) != "" {
		rc.Model = strings.TrimSpace(*req.Model)
		a.cfg.Model = rc.Model
	}
	if req.ReasoningEffort != nil && strings.TrimSpace(*req.ReasoningEffort) != "" {
		eff := strings.ToLower(strings.TrimSpace(*req.ReasoningEffort))
		switch eff {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max":
			rc.ReasoningEffort = eff
			a.cfg.ReasoningEffort = eff
		}
	}
	if req.MaxContextTokens != nil && *req.MaxContextTokens >= 16000 && *req.MaxContextTokens <= 1000000 {
		rc.MaxContextTokens = *req.MaxContextTokens
		a.cfg.MaxContextTokens = rc.MaxContextTokens
	}
	if req.ThinkIntervalSec != nil && *req.ThinkIntervalSec >= 0 && *req.ThinkIntervalSec <= 600 {
		rc.ThinkIntervalSec = *req.ThinkIntervalSec
		a.cfg.ThinkIntervalSec = rc.ThinkIntervalSec
	}
	if req.IdleThrottle != nil {
		v := *req.IdleThrottle
		rc.IdleThrottle = &v
		a.cfg.IdleThrottle = v
	}
	if req.IdleMinSec != nil && *req.IdleMinSec >= 0 && *req.IdleMinSec <= 300 {
		rc.IdleMinSec = *req.IdleMinSec
		a.cfg.IdleMinSec = rc.IdleMinSec
	}
	if req.IdleMaxSec != nil && *req.IdleMaxSec >= 0 && *req.IdleMaxSec <= 300 {
		rc.IdleMaxSec = *req.IdleMaxSec
		a.cfg.IdleMaxSec = rc.IdleMaxSec
	}
	if rc.IdleMaxSec < rc.IdleMinSec {
		rc.IdleMaxSec = rc.IdleMinSec
		a.cfg.IdleMaxSec = rc.IdleMaxSec
	}
	if req.InvincibleBuffs != nil {
		rc.InvincibleBuffs = *req.InvincibleBuffs
		a.cfg.InvincibleBuffs = rc.InvincibleBuffs
	}
	if req.RespawnInPlace != nil {
		rc.RespawnInPlace = *req.RespawnInPlace
		a.cfg.RespawnInPlace = rc.RespawnInPlace
	}
	if req.Goal != nil {
		rc.Goal = strings.TrimSpace(*req.Goal)
		a.cfg.Goal = rc.Goal
	}
	if req.PeerBots != nil {
		rc.PeerBots = *req.PeerBots
		a.cfg.PeerBots = rc.PeerBots
	}
	if len(req.Policy) > 0 && strings.TrimSpace(string(req.Policy)) != "null" {
		if pcfg, err := policy.MergeJSON(req.Policy); err == nil {
			applied := policy.Set(pcfg)
			if rawPol, err := json.Marshal(applied); err == nil {
				rc.Policy = rawPol
			}
		}
	}
	if req.Paused != nil {
		a.paused = *req.Paused
	}

	model, effort, maxCtx, goal := a.cfg.Model, a.cfg.ReasoningEffort, a.cfg.MaxContextTokens, a.cfg.Goal
	idleThrottle, idleMin, idleMax := a.cfg.IdleThrottle, a.cfg.IdleMinSec, a.cfg.IdleMaxSec
	thinkSec, paused := a.cfg.ThinkIntervalSec, a.paused
	invincible, respawnInPlace := a.cfg.InvincibleBuffs, a.cfg.RespawnInPlace
	a.mu.Unlock()

	if raw, err := json.MarshalIndent(rc, "", "  "); err == nil {
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, append(raw, '\n'), 0644); err == nil {
			if err := os.Rename(tmp, p); err == nil {
				if st, err := os.Stat(p); err == nil {
					a.mu.Lock()
					a.configModTime = st.ModTime()
					a.mu.Unlock()
				}
			}
		}
	}

	if a.brain != nil {
		a.brain.UpdateRuntimeConfig(model, effort, maxCtx, goal)
	}
	if req.WakeNow || !paused {
		select {
		case a.triggerCh <- struct{}{}:
		default:
		}
	}
	a.Log("SYS", fmt.Sprintf("[ADMIN] 已更新并热生效配置: model=%s reasoning=%s maxCtx=%d idleThrottle=%v idle=%d..%ds paused=%v",
		model, effort, maxCtx, idleThrottle, idleMin, idleMax, paused))

	_ = json.NewEncoder(rw).Encode(map[string]any{
		"ok": true,
		"config": map[string]any{
			"model":              model,
			"reasoning_effort":   effort,
			"max_context_tokens": maxCtx,
			"think_interval_sec": thinkSec,
			"idle_throttle":      idleThrottle,
			"idle_min_sec":       idleMin,
			"idle_max_sec":       idleMax,
			"invincible_buffs":   invincible,
			"respawn_in_place":   respawnInPlace,
			"goal":               goal,
			"paused":             paused,
		},
	})
}

func (a *MooAgent) handleAdminAlertTest(rw http.ResponseWriter, r *http.Request) {
	setAdminCORS(rw)
	if r.Method == http.MethodOptions {
		rw.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		rw.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !a.checkAdminAuth(rw, r, "") {
		return
	}
	if a.alerter == nil || !a.alerter.Enabled() {
		rw.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(rw).Encode(map[string]any{"ok": false, "error": "email_alert_not_configured"})
		return
	}
	a.mu.RLock()
	model, act, online := a.cfg.Model, a.currentAction, a.online
	a.mu.RUnlock()
	body := fmt.Sprintf("由观测站 Admin 面板手动触发的测试告警邮件。\n\n在线状态: %v\n当前模型: %s\n当前动作: %s\n", online, model, act)
	if err := a.alerter.SendNow("[测试] Admin 面板告警验证", body); err != nil {
		rw.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(rw).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	_ = json.NewEncoder(rw).Encode(map[string]any{"ok": true})
}

func (a *MooAgent) handleAdminDanmaku(rw http.ResponseWriter, r *http.Request) {
	setAdminCORS(rw)
	if r.Method == http.MethodOptions {
		rw.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		rw.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Password string `json:"password"`
		User     string `json:"user"`
		Text     string `json:"text"`
		Platform string `json:"platform"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		rw.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(rw).Encode(map[string]any{"ok": false, "error": "invalid_json"})
		return
	}
	if !a.checkAdminAuth(rw, r, body.Password) {
		return
	}
	user := strings.TrimSpace(body.User)
	text := strings.TrimSpace(body.Text)
	if text == "" {
		rw.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(rw).Encode(map[string]any{"ok": false, "error": "empty_text"})
		return
	}
	if user == "" {
		user = "直播间观众"
	}
	platform := strings.TrimSpace(body.Platform)
	if platform == "" {
		platform = "抖音直播弹幕"
	}
	msg := fmt.Sprintf("[%s | 观众 %s] %s（请自然简短地回应观众，必要时在游戏里用 task 或工具照做）", platform, user, text)
	a.Log("CHAT", fmt.Sprintf("[%s] %s: %s", platform, user, text))
	a.bumpChatSeq()
	a.enqueueInput(msg)
	_ = json.NewEncoder(rw).Encode(map[string]any{"ok": true, "queued": true, "user": user, "text": text})
}
