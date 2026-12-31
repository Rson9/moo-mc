package agent

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/policy"
)

// RuntimeConfig lives in /agent-data/config.json and hot-reloads automatically on file edit
// without restarting the moo-agent container or dropping the Minecraft connection.
type RuntimeConfig struct {
	Model              string          `json:"model"`
	ReasoningEffort    string          `json:"reasoning_effort"`
	PlannerModel       string          `json:"planner_model,omitempty"`
	PlannerIntervalMin int             `json:"planner_interval_min,omitempty"`
	MaxContextTokens   int             `json:"max_context_tokens"`
	ThinkIntervalSec   int             `json:"think_interval_sec"`
	IdleThrottle       *bool           `json:"idle_throttle"`
	IdleMinSec         int             `json:"idle_min_sec"`
	IdleMaxSec         int             `json:"idle_max_sec"`
	InvincibleBuffs    bool            `json:"invincible_buffs"`
	RespawnInPlace     bool            `json:"respawn_in_place"`
	Goal               string          `json:"goal,omitempty"`
	PeerBots           []string        `json:"peer_bots,omitempty"`
	Policy             json.RawMessage `json:"policy,omitempty"`
}

func (a *MooAgent) configFilePath() string {
	dir := a.cfg.DataDir
	if dir == "" {
		dir = "/agent-data"
	}
	return filepath.Join(dir, "config.json")
}

func (a *MooAgent) ensureAndLoadRuntimeConfig() {
	p := a.configFilePath()
	if _, err := os.Stat(p); os.IsNotExist(err) {
		idleThrottle := a.cfg.IdleThrottle
		initial := RuntimeConfig{
			Model:            a.cfg.Model,
			ReasoningEffort:  a.cfg.ReasoningEffort,
			MaxContextTokens: a.cfg.MaxContextTokens,
			ThinkIntervalSec: a.cfg.ThinkIntervalSec,
			IdleThrottle:     &idleThrottle,
			IdleMinSec:       a.cfg.IdleMinSec,
			IdleMaxSec:       a.cfg.IdleMaxSec,
			InvincibleBuffs:  a.cfg.InvincibleBuffs,
			RespawnInPlace:   a.cfg.RespawnInPlace,
			Goal:             a.cfg.Goal,
			PeerBots:         a.cfg.PeerBots,
		}
		if raw, err := json.MarshalIndent(initial, "", "  "); err == nil {
			_ = os.WriteFile(p, append(raw, '\n'), 0644)
		}
	}
	a.reloadRuntimeConfigIfChanged()
}

func (a *MooAgent) reloadRuntimeConfigIfChanged() {
	p := a.configFilePath()
	st, err := os.Stat(p)
	if err != nil {
		return
	}
	mtime := st.ModTime()

	a.mu.RLock()
	unchanged := !a.configModTime.IsZero() && mtime.Equal(a.configModTime)
	a.mu.RUnlock()
	if unchanged {
		return
	}

	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var rc RuntimeConfig
	if err := json.Unmarshal(raw, &rc); err != nil {
		a.Log("WARN", fmt.Sprintf("config.json 解析失败（保持原配置）: %v", err))
		a.mu.Lock()
		a.configModTime = mtime
		a.mu.Unlock()
		return
	}

	a.mu.Lock()
	wasFirst := a.configModTime.IsZero()
	prevIdleThrottle := a.cfg.IdleThrottle
	a.configModTime = mtime
	if rc.Model != "" {
		a.cfg.Model = rc.Model
	}
	if rc.ReasoningEffort != "" {
		a.cfg.ReasoningEffort = rc.ReasoningEffort
	}
	a.cfg.PlannerModel = strings.TrimSpace(rc.PlannerModel)
	if rc.PlannerIntervalMin > 0 {
		a.cfg.PlannerIntervalMin = rc.PlannerIntervalMin
	}
	if rc.MaxContextTokens > 0 {
		a.cfg.MaxContextTokens = rc.MaxContextTokens
	}
	if rc.ThinkIntervalSec >= 0 {
		a.cfg.ThinkIntervalSec = rc.ThinkIntervalSec
	}
	if rc.IdleThrottle != nil {
		a.cfg.IdleThrottle = *rc.IdleThrottle
	}
	if rc.IdleMinSec >= 0 {
		a.cfg.IdleMinSec = rc.IdleMinSec
	}
	if rc.IdleMaxSec >= 0 {
		a.cfg.IdleMaxSec = rc.IdleMaxSec
	}
	a.cfg.InvincibleBuffs = rc.InvincibleBuffs
	a.cfg.RespawnInPlace = rc.RespawnInPlace
	a.cfg.Goal = strings.TrimSpace(rc.Goal)
	if rc.PeerBots != nil {
		a.cfg.PeerBots = rc.PeerBots
	}
	if len(rc.Policy) > 0 {
		if pcfg, err := policy.MergeJSON(rc.Policy); err == nil {
			policy.Set(pcfg)
		} else {
			a.Log("WARN", fmt.Sprintf("config.json policy 段解析失败（保持原策略参数）: %v", err))
		}
	} else {
		policy.Set(policy.Default())
	}
	model, effort, maxCtx, goal := a.cfg.Model, a.cfg.ReasoningEffort, a.cfg.MaxContextTokens, a.cfg.Goal
	idleThrottle, idleMin, idleMax := a.cfg.IdleThrottle, a.cfg.IdleMinSec, a.cfg.IdleMaxSec
	a.mu.Unlock()

	if a.brain != nil {
		a.brain.UpdateRuntimeConfig(model, effort, maxCtx, goal)
	}
	if prevIdleThrottle && !idleThrottle {
		select {
		case a.triggerCh <- struct{}{}:
		default:
		}
	}
	if !wasFirst {
		a.Log("SYS", fmt.Sprintf("已热加载 config.json: model=%s reasoning=%s maxCtx=%d idleThrottle=%v idle=%d..%ds goal=%q",
			model, effort, maxCtx, idleThrottle, idleMin, idleMax, goal))
	}
}

// handleIdleThrottle exposes a hot runtime toggle (no restart) for idle slow-down on internal API port 18081:
// GET  /api/config/idle-throttle -> {"idle_throttle": bool}
// POST /api/config/idle-throttle {"enabled": false} (or {"idle_throttle": false}) -> persists to config.json & wakes immediately.
func (a *MooAgent) handleIdleThrottle(rw http.ResponseWriter, r *http.Request) {
	setCORS(rw)
	if r.Method == http.MethodOptions {
		rw.WriteHeader(http.StatusNoContent)
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet {
		_ = json.NewEncoder(rw).Encode(map[string]any{
			"ok":            true,
			"idle_throttle": a.idleThrottleEnabled(),
		})
		return
	}
	if r.Method != http.MethodPost {
		rw.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Enabled      *bool `json:"enabled"`
		IdleThrottle *bool `json:"idle_throttle"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		rw.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(rw).Encode(map[string]any{"ok": false, "error": "invalid json"})
		return
	}
	val := req.Enabled
	if val == nil {
		val = req.IdleThrottle
	}
	if val == nil {
		rw.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(rw).Encode(map[string]any{"ok": false, "error": "missing enabled/idle_throttle boolean"})
		return
	}
	enabled := *val

	// Persist to config.json so it survives restarts and stays in sync with hot-reload.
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
	rc.ThinkIntervalSec = a.cfg.ThinkIntervalSec
	rc.IdleThrottle = &enabled
	rc.IdleMinSec = a.cfg.IdleMinSec
	rc.IdleMaxSec = a.cfg.IdleMaxSec
	rc.InvincibleBuffs = a.cfg.InvincibleBuffs
	rc.RespawnInPlace = a.cfg.RespawnInPlace
	rc.Goal = a.cfg.Goal
	a.cfg.IdleThrottle = enabled
	a.mu.Unlock()

	if out, err := json.MarshalIndent(rc, "", "  "); err == nil {
		if err := os.WriteFile(p, append(out, '\n'), 0644); err == nil {
			if st, err := os.Stat(p); err == nil {
				a.mu.Lock()
				a.configModTime = st.ModTime()
				a.mu.Unlock()
			}
		}
	}
	if !enabled {
		select {
		case a.triggerCh <- struct{}{}:
		default:
		}
	}
	a.Log("SYS", fmt.Sprintf("闲时降速开关已切换: idle_throttle=%v（%s）", enabled, map[bool]string{true: "省 token 闲时降速", false: "全速运行"}[enabled]))
	_ = json.NewEncoder(rw).Encode(map[string]any{
		"ok":            true,
		"idle_throttle": enabled,
	})
}

var (
	skinCacheMu   sync.RWMutex
	skinCacheData = map[string][]byte{}
	skinHTTP      = &http.Client{Timeout: 6 * time.Second}
)

// handlePlayerSkin proxies and caches official Mojang 64x64 player skin PNGs same-origin.
// If the player has no online Mojang skin (e.g., offline bot "moo"), redirects to an official MC 26.4.1 default skin.
func (a *MooAgent) handlePlayerSkin(rw http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		rw.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		http.Redirect(rw, r, "/mc/entity/player/wide/steve.png", http.StatusFound)
		return
	}
	key := strings.ToLower(name)

	skinCacheMu.RLock()
	if pngBytes, ok := skinCacheData[key]; ok && len(pngBytes) > 0 {
		skinCacheMu.RUnlock()
		rw.Header().Set("Content-Type", "image/png")
		rw.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = rw.Write(pngBytes)
		return
	}
	skinCacheMu.RUnlock()

	a.mu.RLock()
	w := a.world
	a.mu.RUnlock()

	var skinURL string
	if w != nil {
		skinURL = w.SkinURLByPlayerName(name)
	}

	// Fallback: try Mojang username -> UUID -> profile lookup for online players (e.g., minorcell)
	if skinURL == "" && !strings.EqualFold(name, a.cfg.Username) {
		skinURL = lookupMojangSkinByUsername(name)
	}

	if skinURL != "" {
		if resp, err := skinHTTP.Get(skinURL); err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				if data, err := io.ReadAll(io.LimitReader(resp.Body, 128*1024)); err == nil && len(data) > 64 {
					skinCacheMu.Lock()
					if len(skinCacheData) >= 256 {
						clear(skinCacheData)
					}
					skinCacheData[key] = data
					skinCacheMu.Unlock()
					rw.Header().Set("Content-Type", "image/png")
					rw.Header().Set("Cache-Control", "public, max-age=3600")
					_, _ = rw.Write(data)
					return
				}
			}
		}
	}

	// Default official MC 26.4.1 wide skins: give Moo "sunny" or "steve" deterministically
	defaults := []string{"steve", "alex", "ari", "efe", "kai", "makena", "noor", "sunny", "zuri"}
	if strings.EqualFold(name, a.cfg.Username) {
		http.Redirect(rw, r, "/mc/entity/player/wide/steve.png", http.StatusFound)
		return
	}
	h := 0
	for i := 0; i < len(key); i++ {
		h = (h*31 + int(key[i])) & 0x7fffffff
	}
	pick := defaults[h%len(defaults)]
	http.Redirect(rw, r, "/mc/entity/player/wide/"+pick+".png", http.StatusFound)
}

func isValidMCUsername(s string) bool {
	if len(s) == 0 || len(s) > 16 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func lookupMojangSkinByUsername(username string) string {
	if !isValidMCUsername(username) {
		return ""
	}
	resp, err := skinHTTP.Get("https://api.mojang.com/users/profiles/minecraft/" + username)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var prof struct {
		ID string `json:"id"`
	}
	if json.NewDecoder(resp.Body).Decode(&prof) != nil || prof.ID == "" {
		return ""
	}
	resp2, err := skinHTTP.Get("https://sessionserver.mojang.com/session/minecraft/profile/" + prof.ID)
	if err != nil {
		return ""
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		return ""
	}
	var sprof struct {
		Properties []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"properties"`
	}
	if json.NewDecoder(resp2.Body).Decode(&sprof) != nil {
		return ""
	}
	for _, p := range sprof.Properties {
		if p.Name == "textures" {
			return extractSkinURLFromBase64(p.Value)
		}
	}
	return ""
}

func extractSkinURLFromBase64(b64 string) string {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return ""
	}
	var td struct {
		Textures struct {
			Skin struct {
				URL string `json:"url"`
			} `json:"SKIN"`
		} `json:"textures"`
	}
	if json.Unmarshal(raw, &td) != nil || !strings.HasPrefix(td.Textures.Skin.URL, "http") {
		return ""
	}
	return strings.Replace(td.Textures.Skin.URL, "http://", "https://", 1)
}
