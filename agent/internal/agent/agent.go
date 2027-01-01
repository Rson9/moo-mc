package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/alert"
	"github.com/minorcell/moo-mc/agent/internal/brain"
	"github.com/minorcell/moo-mc/agent/internal/discord"
	"github.com/minorcell/moo-mc/agent/internal/mapvec"
	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/policy"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/rcon"
	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/tools"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

type Config struct {
	MCAddr             string
	Username           string
	AuthPass           string
	PeerBots           []string
	BaseURL            string
	WireAPI            string
	ExtraHeaders       map[string]string
	Model              string
	ModelPresets       []string
	ReasoningEffort    string
	PlannerModel       string
	PlannerIntervalMin int
	APIKey             string
	SessionID          string
	ThinkIntervalSec   int
	IdleThrottle       bool
	IdleMinSec         int
	IdleMaxSec         int
	MaxContextTokens   int
	InvincibleBuffs    bool
	RespawnInPlace     bool
	Goal               string
	DataDir            string
	DiscordToken       string
	DiscordChannelID   string
	APIPort            int
	AdminPassword      string
	AlertSMTPHost      string
	AlertSMTPPort      int
	AlertSMTPUser      string
	AlertSMTPPass      string
	AlertFrom          string
	AlertTo            []string
	AlertCooldownMin   int
}

type LogEntry struct {
	ID    uint64 `json:"-"`
	TSMs  int64  `json:"-"`
	TS    string `json:"ts"`
	Level string `json:"level"`
	Msg   string `json:"msg"`
}

type GameChatMsg struct {
	ID     uint64 `json:"id"`
	TS     int64  `json:"ts"`
	Sender string `json:"sender,omitempty"`
	Text   string `json:"text"`
	Kind   string `json:"kind,omitempty"` // "chat" | "self" | "sys"
}

type MooAgent struct {
	cfg        Config
	rcon       *rcon.Client
	marks      *tools.MarkStore
	worldMem   *tools.WorldMemoryStore
	mapVec     *mapvec.Store
	todos      *tools.TodoStore
	contacts   *tools.ContactStore
	brain      *brain.Brain
	discord    *discord.Bot
	alerter    *alert.Notifier
	adminGuard *adminGuard

	mu                    sync.RWMutex
	world                 *world.World
	client                *proto.Client
	ctrl                  *motion.Controller
	toolbox               *tools.Toolbox
	online                bool
	onlineSince           time.Time
	offlineSince          time.Time
	lastBrainOKAt         time.Time
	idleSleepingUntil     time.Time
	consecutiveLLMErrs    int
	paused                bool
	currentAction         string
	logs                  []LogEntry
	logSeq                uint64
	gameChats             []GameChatMsg
	gameChatSeq           uint64
	pendingInputs         []string
	recentSummary         []string
	telemetry             rcon.Telemetry
	triggerCh             chan struct{}
	plannerWakeCh         chan string
	phaseEpoch            atomic.Uint64
	brainTurnSeq          atomic.Uint64
	mutexStallHits        atomic.Int32
	onFatalStall          func(reason string)
	plannerMu             sync.Mutex
	plannerCancel         context.CancelFunc
	lastIMAt              time.Time
	lastWebViewAt         time.Time
	lastHurtEventAt       time.Time
	lastGameChatInterrupt map[string]time.Time
	lastPeerWakeAt        map[string]time.Time
	webViewers            atomic.Int32
	configModTime         time.Time
}

func (a *MooAgent) nearbyHostilesBrief(w *world.World, radius float64) string {
	if w == nil {
		return "无"
	}
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	px, py, pz := w.X, w.Y, w.Z
	type hItem struct {
		desc string
		d    float64
	}
	var list []hItem
	for _, e := range w.Entities {
		if e == nil || e.ID == w.EntityID {
			continue
		}
		if !world.HostileNames[e.TypeName] && e.TypeName != "ender_dragon" {
			continue
		}
		dx, dy, dz := e.X-px, e.Y-py, e.Z-pz
		d := math.Sqrt(dx*dx + dy*dy + dz*dz)
		if d <= radius {
			list = append(list, hItem{
				desc: fmt.Sprintf("%s@[%d,%d,%d](%.1fm)", e.TypeName, int(math.Floor(e.X)), int(math.Floor(e.Y)), int(math.Floor(e.Z)), d),
				d:    d,
			})
		}
	}
	if len(list) == 0 {
		return "附近12格未见近身敌对生物（可能是远程箭矢/坠落/窒息/火焰伤害）"
	}
	sort.Slice(list, func(i, j int) bool { return list[i].d < list[j].d })
	if len(list) > 5 {
		list = list[:5]
	}
	parts := make([]string, len(list))
	for i, it := range list {
		parts[i] = it.desc
	}
	return strings.Join(parts, ", ")
}

func (a *MooAgent) enqueueInput(line string) {
	a.mu.Lock()
	a.pendingInputs = append(a.pendingInputs, line)
	paused := a.paused
	a.mu.Unlock()

	a.brain.ClearRecentToolSigs()
	if !paused {
		select {
		case a.triggerCh <- struct{}{}:
		default:
		}
	}
}

func (a *MooAgent) isPeerBot(sender string) bool {
	s := strings.ToLower(strings.TrimSpace(sender))
	if s == "" {
		return false
	}
	a.mu.RLock()
	peers := a.cfg.PeerBots
	a.mu.RUnlock()
	for _, p := range peers {
		if strings.ToLower(strings.TrimSpace(p)) == s {
			return true
		}
	}
	return false
}

func isUrgentPeerMessage(body string) bool {
	for _, kw := range policy.Get().Chat.UrgentKeywords {
		if kw != "" && strings.Contains(body, kw) {
			return true
		}
	}
	return false
}

// classifyPendingInput partitions queued event strings into three semantically distinct channels:
//   - operator: external human operator directives (Discord / Feishu / IM / Livestream / Admin)
//   - ambient:  passive overheard in-game speech from equal players in the Minecraft world
//   - system:   internal agent events (background task finish, timers, crisis alerts)
func classifyPendingInput(line string) (channel string, cleaned string) {
	tl := strings.TrimSpace(line)
	if tl == "" {
		return "", ""
	}
	if strings.HasPrefix(tl, "[游戏公屏]") {
		return "ambient", strings.TrimSpace(strings.TrimPrefix(tl, "[游戏公屏]"))
	}
	if strings.HasPrefix(tl, "[同伴Bot][紧急]") {
		return "ambient", "[紧急] " + strings.TrimSpace(strings.TrimPrefix(tl, "[同伴Bot][紧急]"))
	}
	if strings.HasPrefix(tl, "[同伴Bot]") {
		return "ambient", strings.TrimSpace(strings.TrimPrefix(tl, "[同伴Bot]"))
	}
	if strings.HasPrefix(tl, "[") {
		if end := strings.IndexByte(tl, ']'); end > 1 {
			hdr := tl[1:end]
			if strings.Contains(hdr, "私聊 |") ||
				strings.Contains(hdr, "群聊 |") ||
				strings.Contains(hdr, "频道 |") ||
				strings.Contains(hdr, "主人指令") {
				return "operator", tl
			}
			if strings.Contains(hdr, "| 观众 ") {
				return "ambient", tl
			}
		}
	}
	return "system", tl
}

func (a *MooAgent) buildPerceptionFrame(tb *tools.Toolbox, queued []string, includeWorldModel bool) (frameText string, hasOperatorOrSystem bool) {
	var operatorDirs []string
	var ambientSpeech []string
	var sysEvents []string
	for _, q := range queued {
		ch, cleaned := classifyPendingInput(q)
		switch ch {
		case "operator":
			operatorDirs = append(operatorDirs, cleaned)
			hasOperatorOrSystem = true
		case "ambient":
			ambientSpeech = append(ambientSpeech, cleaned)
		case "system":
			sysEvents = append(sysEvents, cleaned)
			hasOperatorOrSystem = true
		}
	}

	frame := map[string]any{
		"self": tb.Heartbeat(),
	}
	if includeWorldModel {
		frame["world_model"] = tb.ComputeSemanticWorldModel()
	}
	if a.brain != nil {
		st := a.brain.GetStrategyPlan()
		if st.Stage != "" || st.Strategy != "" {
			proj := map[string]any{
				"stage":    st.Stage,
				"strategy": st.Strategy,
			}
			if st.DoneCriteria != "" {
				proj["done_when"] = st.DoneCriteria
			}
			if len(st.NextSteps) > 0 {
				proj["next_steps"] = st.NextSteps
			}
			if st.CerebellumFocus != "" {
				proj["cerebellum_focus"] = st.CerebellumFocus
			}
			frame["active_project"] = proj
		}
	}
	if ms := strings.TrimSpace(a.renderMilestones()); ms != "" {
		frame["milestones"] = ms
	}
	if len(sysEvents) > 0 {
		frame["system_events"] = sysEvents
	}
	if len(ambientSpeech) > 0 {
		frame["ambient_speech_heard"] = ambientSpeech
	}
	if len(operatorDirs) > 0 {
		frame["operator_directives"] = operatorDirs
	}
	raw, _ := json.Marshal(frame)
	return "[感知帧] " + string(raw), hasOperatorOrSystem
}

func (a *MooAgent) enqueueOrReplacePending(dedupPrefix, text string, wake bool) {
	a.mu.Lock()
	replaced := false
	if dedupPrefix != "" {
		for i := len(a.pendingInputs) - 1; i >= 0; i-- {
			if strings.HasPrefix(a.pendingInputs[i], dedupPrefix) {
				a.pendingInputs[i] = text
				replaced = true
				break
			}
		}
	}
	if !replaced {
		a.pendingInputs = append(a.pendingInputs, text)
		if len(a.pendingInputs) > 20 {
			a.pendingInputs = a.pendingInputs[len(a.pendingInputs)-20:]
		}
	}
	paused := a.paused
	a.mu.Unlock()
	if wake && !paused {
		select {
		case a.triggerCh <- struct{}{}:
		default:
		}
	}
}

func (a *MooAgent) isBoundOperator(sender string) bool {
	if a.contacts == nil || strings.TrimSpace(sender) == "" {
		return false
	}
	for _, c := range a.contacts.List() {
		if c.Name != "" && strings.EqualFold(strings.TrimSpace(c.Name), strings.TrimSpace(sender)) {
			return true
		}
	}
	return false
}

func (a *MooAgent) enqueuePlayerChat(sender, body string) {
	s := strings.TrimSpace(sender)
	if s == "" ||
		strings.EqualFold(s, a.cfg.Username) ||
		strings.EqualFold(s, "Rcon") ||
		strings.EqualFold(s, "Server") ||
		strings.HasPrefix(s, "[") {
		return
	}
	a.Log("CHAT", fmt.Sprintf("[游戏公屏] <%s> %s", s, body))
	isPeer := a.isPeerBot(s)
	urgent := isUrgentPeerMessage(body)
	selfName := strings.ToLower(strings.TrimSpace(a.cfg.Username))
	mentionsSelf := selfName != "" && strings.Contains(strings.ToLower(body), selfName)
	if a.worldMem != nil && (isPeer || !a.isBoundOperator(s)) {
		curDim := "overworld"
		if a.world != nil {
			curDim = a.world.DimName()
		}
		a.worldMem.ObservePeerChat(s, curDim, body)
	}
	telemetry.Emit("chat", map[string]any{
		"dir":     "in",
		"channel": "mc",
		"sender":  s,
		"is_peer": isPeer,
		"urgent":  urgent,
		"text":    telemetry.TruncateRunes(body, 400),
	})

	key := strings.ToLower(s)
	now := time.Now()
	a.mu.RLock()
	curTB := a.toolbox
	a.mu.RUnlock()
	if curTB != nil {
		curTB.NoteInboundChat()
	}
	if isPeer {
		// Peer bot chatter NEVER interrupts active go/dig/place/build unless explicit urgent/SOS mentioning us.
		if urgent && mentionsSelf && a.shouldInterruptForGameChat(s, body) {
			a.bumpChatSeq()
			a.enqueueOrReplacePending("[同伴Bot]", fmt.Sprintf("[同伴Bot][紧急] %s：%s", s, body), true)
			return
		}
		shouldWake := false
		a.mu.Lock()
		if a.lastPeerWakeAt == nil {
			a.lastPeerWakeAt = make(map[string]time.Time)
		}
		peerCooldown := time.Duration(policy.Get().Chat.PeerWakeCooldownSec) * time.Second
		if prev, ok := a.lastPeerWakeAt[key]; !ok || now.Sub(prev) >= peerCooldown {
			a.lastPeerWakeAt[key] = now
			shouldWake = true
		}
		tb := a.toolbox
		a.mu.Unlock()
		wake := shouldWake && (tb == nil || !tb.HasActiveTask())
		a.enqueueOrReplacePending(fmt.Sprintf("[同伴Bot] %s：", s), fmt.Sprintf("[同伴Bot] %s：%s", s, body), wake)
		return
	}

	// Bound external IM/admin operators (explicitly registered via contacts, zero hardcoded names!)
	// keep operator-channel priority and real_user_cnt compaction protection even when speaking in-game.
	if a.isBoundOperator(s) {
		a.mu.Lock()
		a.lastIMAt = now
		a.mu.Unlock()
		a.bumpChatSeq()
		a.enqueueOrReplacePending(fmt.Sprintf("[主人指令] %s：", s), fmt.Sprintf("[主人指令] %s：%s", s, body), true)
		return
	}

	// Universal anti-hijack & anti-spam rule for ALL in-game public chat players (zero hardcoded names!):
	// 1) Ordinary public chat NEVER interrupts in-progress go/dig/place/build; only explicit urgent+self-mention interrupts.
	// 2) Rapid repeated messages from the same sender within cooldown fold in-place (keeping only the latest)
	//    and queue silently so another chatty player/bot cannot spam-hijack our brain loop.
	if urgent && mentionsSelf && a.shouldInterruptForGameChat(s, body) {
		a.bumpChatSeq()
		a.enqueueOrReplacePending(fmt.Sprintf("[游戏公屏] %s：", s), fmt.Sprintf("[游戏公屏] %s：%s", s, body), true)
		return
	}
	shouldWake := false
	a.mu.Lock()
	if a.lastPeerWakeAt == nil {
		a.lastPeerWakeAt = make(map[string]time.Time)
	}
	cooldown := time.Duration(policy.Get().Chat.PlayerWakeCooldownSec) * time.Second
	if prev, ok := a.lastPeerWakeAt[key]; !ok || now.Sub(prev) >= cooldown {
		a.lastPeerWakeAt[key] = now
		shouldWake = true
	}
	tb := a.toolbox
	a.mu.Unlock()
	wake := shouldWake && (tb == nil || !tb.HasActiveTask())
	prefix := fmt.Sprintf("[游戏公屏] %s：", s)
	a.enqueueOrReplacePending(prefix, prefix+body, wake)
}

// shouldInterruptForGameChat rate-limits mid-action tool interruptions per sender so two
// chatty agents/players in public chat cannot ping-pong interrupt each other's dig/go/build.
func (a *MooAgent) shouldInterruptForGameChat(sender, body string) bool {
	key := strings.ToLower(strings.TrimSpace(sender))
	now := time.Now()
	cooldown := 45 * time.Second
	if strings.ContainsAny(body, "?？") {
		cooldown = 15 * time.Second
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lastGameChatInterrupt == nil {
		a.lastGameChatInterrupt = make(map[string]time.Time)
	}
	if prev, ok := a.lastGameChatInterrupt[key]; ok && now.Sub(prev) < cooldown {
		return false
	}
	a.lastGameChatInterrupt[key] = now
	return true
}

func (a *MooAgent) recordGameChat(sender, text, kind string) {
	text = strings.TrimSpace(text)
	sender = strings.TrimSpace(sender)
	if text == "" {
		return
	}
	nowMs := time.Now().UnixMilli()
	a.mu.Lock()
	defer a.mu.Unlock()
	// Deduplicate when server echoes both SystemChat and PlayerChat within 800ms.
	if n := len(a.gameChats); n > 0 {
		last := a.gameChats[n-1]
		if last.Sender == sender && last.Text == text && nowMs-last.TS < 800 {
			return
		}
	}
	a.gameChatSeq++
	a.gameChats = append(a.gameChats, GameChatMsg{
		ID:     a.gameChatSeq,
		TS:     nowMs,
		Sender: sender,
		Text:   text,
		Kind:   kind,
	})
	if len(a.gameChats) > 24 {
		a.gameChats = a.gameChats[len(a.gameChats)-24:]
	}
}

func (a *MooAgent) gameChatsSince(sinceID uint64) ([]GameChatMsg, uint64) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.gameChatSeq <= sinceID || len(a.gameChats) == 0 {
		return nil, a.gameChatSeq
	}
	out := make([]GameChatMsg, 0, len(a.gameChats))
	for _, m := range a.gameChats {
		if m.ID > sinceID {
			out = append(out, m)
		}
	}
	return out, a.gameChatSeq
}

func (a *MooAgent) bumpChatSeq() {
	a.mu.RLock()
	w := a.world
	a.mu.RUnlock()
	if w != nil {
		w.Mu.Lock()
		w.ChatSeq++
		w.Mu.Unlock()
	}
}

func (a *MooAgent) enqueueIMMessage(platform, userID, chatID, chatType, displayName, body string) {
	a.mu.Lock()
	a.lastIMAt = time.Now()
	curTB := a.toolbox
	a.mu.Unlock()
	if curTB != nil {
		curTB.NoteInboundChat()
	}
	a.contacts.RecordInbound(userID, chatID, chatType, displayName)
	scope := platform + "私聊"
	if chatType == "group" {
		scope = platform + "群聊"
		if platform == "Discord" {
			scope = "Discord频道"
		}
	}
	name := a.contacts.ResolveName(userID)
	if name == "" && displayName != "" {
		name = displayName
	}
	var header string
	if name != "" {
		header = fmt.Sprintf("[%s | %s (user_id=%s, chat_id=%s)]", scope, name, userID, chatID)
	} else {
		header = fmt.Sprintf("[%s | 未绑定用户 (user_id=%s, chat_id=%s)]", scope, userID, chatID)
	}
	a.Log("CHAT", fmt.Sprintf("%s %s", header, body))
	a.bumpChatSeq()
	a.enqueueInput(fmt.Sprintf("%s：%s", header, body))
}

func New(cfg Config) *MooAgent {
	dataDir := cfg.DataDir
	if dataDir == "" {
		dataDir = "/tmp/moo-agent-data"
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		dataDir = "/tmp"
	}
	cfg.DataDir = dataDir
	cfg.IdleThrottle = true
	telemetry.Init(dataDir)
	worldID := telemetry.SetWorld(cfg.MCAddr, cfg.Username)
	telemetry.Emit("lifecycle", map[string]any{"kind": "boot", "username": cfg.Username, "model": cfg.Model, "detail": "build=" + telemetry.BuildVersion() + " world=" + worldID})
	statePath := filepath.Join(dataDir, "state.db")
	a := &MooAgent{
		cfg:           cfg,
		rcon:          rcon.NewFromEnv(),
		marks:         tools.NewMarkStore(statePath),
		worldMem:      tools.NewWorldMemoryStore(statePath),
		mapVec:        mapvec.NewStore(filepath.Join(dataDir, "map_vectors.bin")),
		todos:         tools.NewTodoStore(statePath),
		contacts:      tools.NewContactStore(filepath.Join(dataDir, "contacts.json")),
		currentAction: "初始化中",
		telemetry:     rcon.Telemetry{Production: []rcon.ProductionItem{}},
		triggerCh:     make(chan struct{}, 4),
		plannerWakeCh: make(chan string, 4),
		adminGuard:    newAdminGuard(),
	}
	a.brain = brain.New(brain.Config{
		Username:         cfg.Username,
		BaseURL:          cfg.BaseURL,
		WireAPI:          cfg.WireAPI,
		ExtraHeaders:     cfg.ExtraHeaders,
		Model:            cfg.Model,
		ReasoningEffort:  cfg.ReasoningEffort,
		APIKey:           cfg.APIKey,
		SessionID:        cfg.SessionID,
		MaxContextTokens: cfg.MaxContextTokens,
		MemoryPath:       filepath.Join(dataDir, "memory.json"),
		StrategyPath:     filepath.Join(dataDir, "strategy.json"),
		OnLog:            a.Log,
		OnMacroStall: func() {
			a.TriggerSlowBrain("anomaly_stall")
		},
	})
	a.brain.SetTodoProvider(a.todos.RenderForPrompt)
	a.brain.SetMarkProvider(a.marks.RenderForPrompt)
	a.brain.SetMilestoneProvider(a.renderMilestones)
	a.worldMem.OnMilestone = func(key string) {
		a.TriggerSlowBrain("milestone_" + key)
	}
	a.brain.SetWorldMemoryProvider(a.renderWorldMemory)
	a.ensureAndLoadRuntimeConfig()
	cooldown := time.Duration(cfg.AlertCooldownMin) * time.Minute
	if cooldown <= 0 {
		cooldown = 30 * time.Minute
	}
	a.alerter = alert.New(alert.Config{
		SMTPHost: cfg.AlertSMTPHost,
		SMTPPort: cfg.AlertSMTPPort,
		SMTPUser: cfg.AlertSMTPUser,
		SMTPPass: cfg.AlertSMTPPass,
		From:     cfg.AlertFrom,
		To:       cfg.AlertTo,
		Cooldown: cooldown,
		OnLog:    a.Log,
	})
	if a.alerter.Enabled() {
		a.Log("SYS", fmt.Sprintf("邮件告警已启用 -> %s (SMTP %s:%d, 冷却 %v)", strings.Join(cfg.AlertTo, ","), cfg.AlertSMTPHost, cfg.AlertSMTPPort, cooldown))
	}
	if cfg.DiscordToken != "" {
		a.discord = discord.New(discord.Config{
			Token:            cfg.DiscordToken,
			AllowedChannelID: cfg.DiscordChannelID,
			InboxDir:         filepath.Join(dataDir, "inbox"),
			OnLog:            a.Log,
			OnMessage: func(userID, chatID, chatType, displayName, text string) {
				a.enqueueIMMessage("Discord", userID, chatID, chatType, displayName, text)
			},
		})
	}
	return a
}

func (a *MooAgent) renderMilestones() string {
	a.mu.RLock()
	w := a.world
	a.mu.RUnlock()
	if w == nil {
		return ""
	}
	w.Mu.RLock()
	dim := strings.TrimPrefix(w.Dimension, "minecraft:")
	if dim == "" {
		dim = "overworld"
	}
	exp := w.ExpLevel
	var armor []string
	for _, slot := range []int{5, 6, 7, 8} {
		if w.Inv[slot].Count > 0 && w.Inv[slot].Name != "" {
			armor = append(armor, w.Inv[slot].Name)
		}
	}
	w.Mu.RUnlock()
	var parts []string
	parts = append(parts, fmt.Sprintf("维度=%s, 等级=%d, 已探区块=%d", dim, exp, w.VisitedChunkCount()))
	if len(armor) > 0 {
		parts = append(parts, "护甲=["+strings.Join(armor, ",")+"]")
	}
	if a.worldMem != nil {
		if facts := a.worldMem.FormatFacts(); facts != "" {
			parts = append(parts, "持久世界事实=["+facts+"]")
		}
	}
	return strings.Join(parts, "；")
}

func (a *MooAgent) Log(level, msg string) {
	if pubLvl, pubMsg, ok := formatPublicLog(level, msg); ok {
		now := time.Now().UTC()
		a.mu.Lock()
		a.logSeq++
		entry := LogEntry{
			ID:    a.logSeq,
			TSMs:  now.UnixMilli(),
			TS:    now.Format(time.RFC3339),
			Level: pubLvl,
			Msg:   pubMsg,
		}
		a.logs = append(a.logs, entry)
		if len(a.logs) > 150 {
			a.logs = a.logs[len(a.logs)-150:]
		}
		a.mu.Unlock()
	}
	if strings.Contains(msg, "[REFLEX]") {
		telemetry.Emit("reflex", map[string]any{"level": level, "msg": telemetry.TruncateRunes(msg, 300)})
	}
	log.Printf("[%s] %s", level, msg)
}

func (a *MooAgent) publicLogsSnapshot(limit int) ([]LogEntry, uint64) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	logs := a.logs
	if limit > 0 && len(logs) > limit {
		logs = logs[len(logs)-limit:]
	}
	cp := make([]LogEntry, len(logs))
	copy(cp, logs)
	return cp, a.logSeq
}

func (a *MooAgent) publicLogsSince(sinceID uint64) ([]LogEntry, uint64) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.logSeq <= sinceID || len(a.logs) == 0 {
		return nil, a.logSeq
	}
	var out []LogEntry
	for _, l := range a.logs {
		if l.ID > sinceID {
			out = append(out, l)
		}
	}
	return out, a.logSeq
}

func (a *MooAgent) Run(ctx context.Context) {
	go a.startAPIServer(ctx)
	go a.pollTelemetryLoop(ctx)
	go a.watchdogLoop(ctx)
	if a.discord != nil {
		go a.discord.Run(ctx)
	}

	for {
		if ctx.Err() != nil {
			return
		}
		a.connectAndServe(ctx)
		if ctx.Err() != nil {
			return
		}
		a.mu.Lock()
		a.online = false
		if a.offlineSince.IsZero() {
			a.offlineSince = time.Now()
		}
		a.currentAction = "断线重连中..."
		a.mu.Unlock()
		a.Log("SYS", "连接断开，12秒后重连...")
		select {
		case <-ctx.Done():
			return
		case <-time.After(12 * time.Second):
		}
	}
}

func (a *MooAgent) connectAndServe(parentCtx context.Context) {
	a.Log("SYS", fmt.Sprintf("直连 %s -> %s (MC %s / Protocol %d)...", a.cfg.Username, a.cfg.MCAddr, proto.MCVersion, proto.ProtocolVersion))
	w := world.New()
	vecRec := mapvec.NewRecorder(a.mapVec)
	w.ChunkEvents = vecRec.Notify

	var (
		client        *proto.Client
		authMu        sync.Mutex
		lastAuthAt    time.Time
		lastRespawnAt time.Time
		recentDeaths  []time.Time
	)
	triggerRespawn := func(reason string) {
		now := time.Now()
		authMu.Lock()
		if !lastRespawnAt.IsZero() && now.Sub(lastRespawnAt) < 3*time.Second {
			authMu.Unlock()
			return
		}
		lastRespawnAt = now
		// Death "loop" at a survival timescale: dying again within 5 minutes after a recent
		// respawn (gathering/recovering gear often takes 2-5 min, well beyond the old 90s window).
		const deathLoopWindow = 5 * time.Minute
		kept := recentDeaths[:0]
		for _, ts := range recentDeaths {
			if now.Sub(ts) <= deathLoopWindow {
				kept = append(kept, ts)
			}
		}
		recentDeaths = append(kept, now)
		deathLoop := len(recentDeaths) >= 2
		authMu.Unlock()
		a.Log("WARN", reason)
		a.TriggerSlowBrain("death")
		w.Mu.Lock()
		w.DeathSeq++
		deathX, deathY, deathZ := w.X, w.Y, w.Z
		deathDim := w.Dimension
		deathBlk := w.GetBlockNameLocked(int(math.Floor(deathX)), int(math.Floor(deathY)), int(math.Floor(deathZ)))
		deathBelow := w.GetBlockNameLocked(int(math.Floor(deathX)), int(math.Floor(deathY))-1, int(math.Floor(deathZ)))
		hostileNearby := false
		for _, e := range w.Entities {
			if e == nil || e.ID == w.EntityID {
				continue
			}
			if !world.HostileNames[e.TypeName] && e.TypeName != "ender_dragon" {
				continue
			}
			dx, dy, dz := e.X-deathX, e.Y-deathY, e.Z-deathZ
			if dx*dx+dy*dy+dz*dz <= 14*14 {
				hostileNearby = true
				break
			}
		}
		invAtDeath := w.Inv
		dayTimeAtDeath := w.DayTime
		foodAtDeath := w.Food
		w.Mu.Unlock()
		cleanDeathDim := strings.TrimPrefix(deathDim, "minecraft:")
		if cleanDeathDim == "" {
			cleanDeathDim = "overworld"
		}
		telemetry.Emit("vital", map[string]any{
			"kind":           "death",
			"reason":         reason,
			"dim":            cleanDeathDim,
			"pos":            [3]int{int(math.Floor(deathX)), int(math.Floor(deathY)), int(math.Floor(deathZ))},
			"feet_blk":       deathBlk,
			"below_blk":      deathBelow,
			"hostile_nearby": hostileNearby,
			"death_loop":     deathLoop,
		})
		lossItems, lossMin := tools.SnapshotDeathLoss(invAtDeath)
		site := tools.DeathSite{
			Dim:      cleanDeathDim,
			Pos:      [3]int{int(math.Floor(deathX)), int(math.Floor(deathY)), int(math.Floor(deathZ))},
			AtMs:     time.Now().UnixMilli(),
			Items:    lossItems,
			ValueMin: lossMin,
			Ruined:   deathY < -60 || deathBlk == "lava" || deathBelow == "lava" || deathBlk == "fire" || deathBlk == "soul_fire",
			Hostile:  hostileNearby,
			Loop:     deathLoop,
		}
		if lossMin > 0 && a.worldMem != nil {
			a.worldMem.RecordDeath(site)
		}
		// Emit a rich post-mortem record so the slow brain can review deaths across time:
		// what was worn, what was lost, and the conditions at the moment of death.
		armorNames := make([]string, 0, 5)
		for _, idx := range []int{5, 6, 7, 8, 45} {
			if sl := invAtDeath[idx]; sl.Count > 0 && sl.Name != "" {
				armorNames = append(armorNames, sl.Name)
			}
		}
		tMod := dayTimeAtDeath % 24000
		if tMod < 0 {
			tMod += 24000
		}
		nightAtDeath := tMod >= 13000 && tMod <= 23000
		telemetry.Emit("death_postmortem", map[string]any{
			"cause":          reason,
			"dim":            cleanDeathDim,
			"pos":            [3]int{int(math.Floor(deathX)), int(math.Floor(deathY)), int(math.Floor(deathZ))},
			"night":          nightAtDeath,
			"food":           foodAtDeath,
			"hostile_nearby": hostileNearby,
			"death_loop":     deathLoop,
			"armor":          armorNames,
			"loss_items":     lossItems,
			"loss_min":       lossMin,
		})
		if deathDim == "" {
			deathDim = "minecraft:overworld"
		} else if !strings.Contains(deathDim, ":") {
			deathDim = "minecraft:" + deathDim
		}
		a.mu.RLock()
		ctl := a.ctrl
		inPlace := a.cfg.RespawnInPlace
		a.mu.RUnlock()
		if ctl != nil {
			ctl.Stop()
		}
		go func(c *proto.Client) {
			time.Sleep(250 * time.Millisecond)
			if c != nil {
				_ = c.SendRespawn()
			}
			time.Sleep(600 * time.Millisecond)
			if inPlace && a.rcon != nil && a.rcon.Password != "" {
				unsafeTerrain := deathY < -60 || deathBlk == "lava" || deathBelow == "lava" || deathBlk == "fire" || deathBlk == "soul_fire"
				switch {
				case unsafeTerrain:
					a.Log("WARN", "死亡位置为岩浆/火焰/虚空，跳过原地重生以防死循环，已回出生点/床边。")
				case hostileNearby || deathLoop:
					a.Log("WARN", fmt.Sprintf("死亡点附近有敌对生物或短时间连续死亡（hostile=%v, loop=%v），跳过原地重生，已回出生点/床边。", hostileNearby, deathLoop))
				default:
					cmd := fmt.Sprintf("execute in %s run tp %s %.2f %.2f %.2f", deathDim, a.cfg.Username, deathX, deathY, deathZ)
					if _, err := a.rcon.ExecOne(cmd); err == nil {
						a.Log("SYS", fmt.Sprintf("已自动原地重生于 %s (%.1f, %.1f, %.1f)", deathDim, deathX, deathY, deathZ))
					}
				}
			}
			time.Sleep(300 * time.Millisecond)
			a.applyInvincibleBuffs()
			w.Mu.RLock()
			rx, ry, rz := int(math.Floor(w.X)), int(math.Floor(w.Y)), int(math.Floor(w.Z))
			rdim := strings.TrimPrefix(w.Dimension, "minecraft:")
			rhp := world.DisplayHP(w.Health)
			w.Mu.RUnlock()
			alert := fmt.Sprintf("[紧急警报] 你刚才已死亡并重生于 %s (%d,%d,%d)，当前 HP=%d，附近敌对生物：%s。请先确认周围安全或反击/撤退。", rdim, rx, ry, rz, rhp, a.nearbyHostilesBrief(w, 12))
			if site.ValueMin > 0 {
				rec := tools.AssessDeathRecovery(w, site, time.Now())
				alert += " " + rec.Brief(site)
				telemetry.Emit("death_recovery", map[string]any{
					"dim": site.Dim, "pos": site.Pos, "value_min": rec.ValueMin, "net": rec.Net, "p_success": rec.PSuccess,
					"risk_pct": rec.RiskPct, "dist_m": rec.DistM, "eta_sec": rec.EtaSec, "remain_sec": rec.RemainSec, "reason": rec.Reason,
				})
			}
			a.enqueueInput(alert)
		}(client)
	}

	handlers := proto.Handlers{
		OnLogin: func(entityID int32) {
			w.Mu.Lock()
			w.EntityID = entityID
			w.Mu.Unlock()
			a.Log("SYS", fmt.Sprintf("%s 已直连进入世界! entityID=%d", a.cfg.Username, entityID))
			go func() {
				time.Sleep(1500 * time.Millisecond)
				a.applyInvincibleBuffs()
			}()
		},
		OnPlayerPosition: func(pos proto.PlayerPos) {
			a.mu.RLock()
			ctl := a.ctrl
			a.mu.RUnlock()
			if ctl != nil {
				ctl.OnServerPosition(pos.X, pos.Y, pos.Z, pos.Yaw, pos.Pitch)
			} else {
				w.Mu.Lock()
				w.PositionReady = true
				w.LastTeleportAt = time.Now()
				w.X, w.Y, w.Z = pos.X, pos.Y, pos.Z
				w.VX, w.VY, w.VZ = 0, 0, 0
				w.Yaw, w.Pitch = pos.Yaw, pos.Pitch
				w.OnGround = false
				w.Mu.Unlock()
			}
		},
		GetLivePos: func() (float64, float64, float64, float32, float32) {
			w.Mu.RLock()
			defer w.Mu.RUnlock()
			return w.X, w.Y, w.Z, w.Yaw, w.Pitch
		},
		OnHealth: func(h proto.HealthState) {
			w.Mu.Lock()
			prevHP := w.Health
			w.Health = h.Health
			w.Food = h.Food
			w.Saturation = h.Saturation
			damaged := h.Health < prevHP && h.Health > 0
			if damaged {
				w.DamageSeq++
				w.RecordDamageSampleLocked(prevHP - h.Health)
			}
			px, py, pz := int(math.Floor(w.X)), int(math.Floor(w.Y)), int(math.Floor(w.Z))
			vyNow := w.VY
			onGroundNow := w.OnGround
			dimSnap := strings.TrimPrefix(w.Dimension, "minecraft:")
			airNow := w.Air
			onFireNow := w.OnFire
			attackerID := w.LastDamageAttackerID
			dmgRecent := time.Since(w.LastDamageAt) <= 2*time.Second
			attackerName := ""
			if dmgRecent && attackerID != 0 {
				if e, ok := w.Entities[attackerID]; ok && e != nil {
					if e.PlayerName != "" {
						attackerName = e.PlayerName
					} else {
						attackerName = e.TypeName
					}
				}
			}
			w.Mu.Unlock()
			if damaged {
				feetBlkSnap := w.GetBlockName(px, py, pz)
				belowBlkSnap := w.GetBlockName(px, py-1, pz)
				eyeBlkSnap := w.GetBlockName(px, int(math.Floor(float64(py)+1.62)), pz)
				activeToolSnap := ""
				activeTaskSnap := ""
				a.mu.RLock()
				curTB := a.toolbox
				a.mu.RUnlock()
				if curTB != nil {
					activeToolSnap = curTB.ActiveToolName()
					if curTB.Tasks != nil {
						if ts := curTB.Tasks.Status(); ts != nil && ts.Status == "running" {
							activeTaskSnap = ts.Kind
						}
					}
				}
				damageReason := "unknown"
				switch {
				case attackerName != "":
					damageReason = "attack:" + attackerName
				case airNow <= 0 && (world.IsLiquid(eyeBlkSnap) || world.IsLiquid(feetBlkSnap)):
					damageReason = "drowning"
				case feetBlkSnap == "lava" || eyeBlkSnap == "lava":
					damageReason = "lava"
				case onFireNow:
					damageReason = "on_fire"
				case h.Food <= 0:
					damageReason = "starvation"
				case world.IsSolid(eyeBlkSnap):
					damageReason = "suffocation"
				case !onGroundNow || vyNow < -0.5:
					damageReason = "fall"
				}
				hpDelta := math.Round(float64(h.Health-prevHP)*10) / 10
				if hpDelta <= -0.1 {
					cleanDim := strings.TrimPrefix(dimSnap, "minecraft:")
					if cleanDim == "" {
						cleanDim = "overworld"
					}
					telemetry.Emit("vital", map[string]any{
						"kind":        "damage",
						"reason":      damageReason,
						"dim":         cleanDim,
						"pos":         [3]int{px, py, pz},
						"vy":          math.Round(vyNow*1000) / 1000,
						"on_ground":   onGroundNow,
						"below_blk":   belowBlkSnap,
						"feet_blk":    feetBlkSnap,
						"eye_blk":     eyeBlkSnap,
						"hp_before":   math.Round(float64(prevHP)*10) / 10,
						"hp_after":    math.Round(float64(h.Health)*10) / 10,
						"hp_delta":    hpDelta,
						"food":        h.Food,
						"air":         airNow,
						"on_fire":     onFireNow,
						"attacker":    attackerName,
						"active_tool": activeToolSnap,
						"active_task": activeTaskSnap,
					})
				}
				a.mu.Lock()
				shouldNotify := time.Since(a.lastHurtEventAt) >= 3*time.Second || h.Health <= 6
				if shouldNotify {
					a.lastHurtEventAt = time.Now()
				}
				a.mu.Unlock()
				if shouldNotify {
					feetBlk := w.GetBlockName(px, py, pz)
					eyeBlk := w.GetBlockName(px, int(math.Floor(float64(py)+1.62)), pz)
					var causeDesc string
					switch {
					case attackerName != "":
						causeDesc = fmt.Sprintf("被 %s 攻击", attackerName)
					case airNow <= 0 && (world.IsLiquid(eyeBlk) || world.IsLiquid(feetBlk)):
						causeDesc = "水中溺水（氧气耗尽，请立刻上浮呼吸）"
					case feetBlk == "lava" || eyeBlk == "lava":
						causeDesc = "掉入熔岩灼伤（请立刻离开熔岩或倒水）"
					case onFireNow:
						causeDesc = "身体着火灼伤"
					default:
						causeDesc = fmt.Sprintf("受到伤害（附近敌对生物：%s）", a.nearbyHostilesBrief(w, 12))
					}
					a.enqueueInput(fmt.Sprintf("[紧急警报] %s，HP %.0f -> %.0f（-%.0f），位置 (%d,%d,%d)。请立即应对。", causeDesc, prevHP, h.Health, prevHP-h.Health, px, py, pz))
				} else {
					select {
					case a.triggerCh <- struct{}{}:
					default:
					}
				}
			}
			if h.Health <= 0 && prevHP > 0 && client != nil {
				triggerRespawn("生命值归零，250ms 后自动重生...")
			}
		},
		OnCombatKill: func(deathMsg string) {
			w.Mu.Lock()
			w.LastDeathMsg = deathMsg
			w.LastDeathAt = time.Now()
			w.Mu.Unlock()
			if client != nil {
				if deathMsg != "" {
					triggerRespawn("收到死亡通知（" + deathMsg + "），自动重生...")
				} else {
					triggerRespawn("收到死亡通知，自动重生...")
				}
			}
		},
		OnWinGame: func() {
			if a.worldMem != nil {
				a.worldMem.SetFact("ender_dragon_slain", "true", "已触发终末之诗/返回传送门，末影龙已击杀，无需重复刷珍珠找要塞")
			}
			a.TriggerSlowBrain("milestone_ender_dragon_slain")
			if client != nil {
				a.Log("SYS", "触发终末之诗（末地返回传送门），自动跳过字幕返回主世界...")
				go func(c *proto.Client) {
					time.Sleep(250 * time.Millisecond)
					_ = c.SendRespawn()
					time.Sleep(1200 * time.Millisecond)
					a.applyInvincibleBuffs()
				}(client)
			}
		},
		OnSystemChat: func(msg string, overlay bool) {
			if msg == "" {
				return
			}
			if overlay {
				w.Mu.Lock()
				w.LastOverlayMsg = msg
				w.LastOverlayAt = time.Now()
				w.Mu.Unlock()
				return
			}
			lower := strings.ToLower(msg)
			if a.cfg.AuthPass != "" && client != nil {
				var authCmd string
				var authLog string
				authMu.Lock()
				if time.Since(lastAuthAt) >= 4*time.Second {
					if strings.Contains(lower, "/register") || strings.Contains(lower, "registerrequired") {
						lastAuthAt = time.Now()
						authLog = "EasyAuth 请求注册 -> /register"
						authCmd = "register " + a.cfg.AuthPass + " " + a.cfg.AuthPass
					} else if strings.Contains(lower, "/login") || strings.Contains(lower, "enterpassword") || strings.Contains(lower, "loginrequired") {
						lastAuthAt = time.Now()
						authLog = "EasyAuth 请求登录 -> /login"
						authCmd = "login " + a.cfg.AuthPass
					}
				}
				authMu.Unlock()
				if authCmd != "" {
					a.Log("AUTH", authLog)
					_ = client.SendCommand(authCmd)
				}
			}
			// Forward player chat "<Player> message" to pendingInputs and record for dashboard HUD chat overlay
			isAuthNoise := strings.Contains(lower, "/login") || strings.Contains(lower, "/register") ||
				strings.Contains(lower, "easyauth") || strings.Contains(lower, "password") ||
				strings.Contains(lower, "registerrequired") || strings.Contains(lower, "loginrequired")
			if strings.HasPrefix(msg, "<") {
				if idx := strings.Index(msg, "> "); idx > 1 {
					sender := strings.TrimSpace(msg[1:idx])
					body := strings.TrimSpace(msg[idx+2:])
					if sender != "" && body != "" {
						if strings.EqualFold(sender, a.cfg.Username) {
							a.recordGameChat(sender, body, "self")
						} else {
							a.recordGameChat(sender, body, "chat")
							a.enqueuePlayerChat(sender, body)
						}
					}
				}
			} else if !isAuthNoise && !strings.HasPrefix(msg, "[Rcon") && !strings.HasPrefix(lower, "chat.type.admin") && !strings.Contains(lower, "[rcon") {
				a.recordGameChat("", msg, "sys")
			}
		},
		OnPlayerChat: func(sender, msg string) {
			if sender == "" || msg == "" {
				return
			}
			if strings.EqualFold(sender, a.cfg.Username) {
				a.recordGameChat(sender, msg, "self")
				return
			}
			a.recordGameChat(sender, msg, "chat")
			a.enqueuePlayerChat(sender, msg)
		},
		OnRawPacket: func(p pk.Packet) {
			w.HandlePacket(p)
		},
	}

	var err error
	client, err = proto.DialAndJoin(parentCtx, a.cfg.MCAddr, a.cfg.Username, handlers, false)
	if err != nil {
		a.Log("ERR", "连接失败: "+err.Error())
		return
	}
	defer client.Close()

	var imBackend tools.IMBackend
	if a.discord != nil {
		imBackend = a.discord
	}
	ctrl := motion.NewController(client, w)
	navWorld := telemetry.WorldID()
	if navWorld == "" {
		navWorld = "default"
	}
	ctrl.SetNavMemoryPath(filepath.Join(a.cfg.DataDir, "nav_memory_"+navWorld+".json"))
	w.LoadVisitedChunks(filepath.Join(a.cfg.DataDir, "visited_chunks.bin"))
	defer w.SaveVisitedChunks()
	timers := tools.NewTimerStore(func(label string) {
		a.Log("SYS", "[TIMER] 定时提醒触发: "+label)
		a.enqueueInput(fmt.Sprintf("[定时提醒到点] %s", label))
	})
	defer timers.StopAll()
	tb := &tools.Toolbox{
		Client:    client,
		World:     w,
		Ctrl:      ctrl,
		RCON:      a.rcon,
		Marks:     a.marks,
		WorldMem:  a.worldMem,
		MapVec:    a.mapVec,
		Todos:     a.todos,
		Timers:    timers,
		Contacts:  a.contacts,
		IMBackend: imBackend,
		Username:  a.cfg.Username,
		Tasks:     tools.NewTaskRunner(),
		OnAction: func(label string) {
			a.mu.Lock()
			a.currentAction = label
			a.mu.Unlock()
		},
	}
	tb.Tasks.SetCallbacks(
		func() {
			select {
			case a.triggerCh <- struct{}{}:
			default:
			}
		},
		tb.OnAction,
		a.Log,
	)
	tb.PlanHint = func() string {
		if a.brain == nil {
			return ""
		}
		st := a.brain.GetStrategyPlan()
		// Slow brain explicitly chooses the cerebellum focus as a fact; text is fallback only.
		if f := strings.ToLower(strings.TrimSpace(st.CerebellumFocus)); f != "" {
			return f
		}
		hint := st.Stage + " " + st.Strategy
		if len(st.NextSteps) > 0 {
			hint += " " + st.NextSteps[0]
		}
		return hint
	}
	ctrl.SetBlockOps(tb.BlockOps())
	ctrl.SetTickReflex(a.newTickReflex(tb))

	a.mu.Lock()
	a.world = w
	a.client = client
	a.ctrl = ctrl
	a.toolbox = tb
	a.online = true
	a.onlineSince = time.Now()
	a.offlineSince = time.Time{}
	a.lastBrainOKAt = time.Now()
	a.mutexStallHits.Store(0)
	a.currentAction = "已进服就绪"
	a.mu.Unlock()
	if a.alerter != nil {
		a.alerter.Resolve("mc_offline", "MC 服务器连接已恢复", fmt.Sprintf("已重新直连 %s", a.cfg.MCAddr))
	}

	sessionCtx, cancel := context.WithCancel(parentCtx)
	tb.SetSessionContext(sessionCtx)
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		vecRec.Run(sessionCtx, w)
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		tb.RunTelemetrySampler(sessionCtx)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		ctrl.Run(sessionCtx)
	}()

	// Synchronously populate real Inventory + equipment BEFORE thinkLoop starts
	// so the very first observe never sees a false empty inventory after reconnect!
	syncInvOnce := func() {
		if a.rcon == nil || a.rcon.Password == "" {
			return
		}
		if res, err := a.rcon.Exec(map[string]string{
			"inv": "data get entity " + a.cfg.Username + " Inventory",
			"eq":  "data get entity " + a.cfg.Username + " equipment",
		}); err == nil {
			if raw := res["inv"]; raw != "" {
				w.SyncInventoryFromSNBT(raw)
			}
			if raw := res["eq"]; raw != "" {
				w.SyncEquipmentFromSNBT(raw)
			}
		}
	}
	syncInvOnce()
	// EasyAuth may hide inventory briefly until /login completes; retry briefly before thinkLoop starts.
	for i := 0; i < 5 && len(w.InvSummary()) == 0; i++ {
		select {
		case <-sessionCtx.Done():
			break
		case <-time.After(500 * time.Millisecond):
		}
		syncInvOnce()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-sessionCtx.Done():
				return
			case <-time.After(20 * time.Second):
			}
			syncInvOnce()
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		a.reflexLoop(sessionCtx, tb)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		a.thinkLoop(sessionCtx, tb)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		a.idleLookLoop(sessionCtx, tb)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		a.strategicPlannerLoop(sessionCtx, tb)
	}()

	if err := client.RunPlay(sessionCtx); err != nil && parentCtx.Err() == nil {
		a.Log("WARN", "Play 会话结束: "+err.Error())
	}

	cancel()
	if tb.Tasks != nil {
		tb.Tasks.CancelAndWait(2 * time.Second)
	}
	_ = client.Close()
	a.mu.Lock()
	a.online = false
	a.client = nil
	a.ctrl = nil
	a.toolbox = nil
	a.mu.Unlock()
	wg.Wait()
}

func (a *MooAgent) thinkLoop(ctx context.Context, tb *tools.Toolbox) {
	// Wait up to 8s after join for EasyAuth + PositionReady + initial chunks
	readyDeadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(readyDeadline) {
		tb.World.Mu.RLock()
		ready := tb.World.PositionReady && tb.World.ChunksLoaded > 0
		tb.World.Mu.RUnlock()
		if ready {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(300 * time.Millisecond):
		}
	}

	// If the process restarted during a death-recovery window (deploy/crash), the live death alert
	// was lost even though the death POI and its despawn deadline persisted in world memory.
	// Re-enqueue the remaining factual recovery context once so the brain can decide to recover.
	if tb != nil && tb.World != nil && tb.WorldMem != nil {
		if poi, ok := tb.WorldMem.LatestDeathPOI(tb.World.DimName()); ok {
			remain := 300 - (time.Now().Unix() - poi.UpdatedAt)
			if remain > 0 {
				type ikv struct {
					k string
					v int
				}
				items := make([]ikv, 0, len(poi.Items))
				for k, v := range poi.Items {
					if v > 0 {
						items = append(items, ikv{k, v})
					}
				}
				sort.Slice(items, func(i, j int) bool {
					if items[i].v != items[j].v {
						return items[i].v > items[j].v
					}
					return items[i].k < items[j].k
				})
				parts := make([]string, 0, 4)
				for i := 0; i < len(items) && i < 4; i++ {
					parts = append(parts, fmt.Sprintf("%s×%d", items[i].k, items[i].v))
				}
				a.enqueueInput(fmt.Sprintf("[死亡掉落提醒] 检测到尚未过期的死亡掉落点 %s(%d,%d,%d)，约 %d 秒后消失，记录物品：%s。是否回收由你判断；要回收就一次 task(action=\"start\", kind=\"recover\", to=[%d,%d,%d], radius=16)，本地引擎会前往并批量扫回全部掉落并穿回可用装备。",
					poi.Dim, poi.Pos[0], poi.Pos[1], poi.Pos[2], remain, strings.Join(parts, "、"),
					poi.Pos[0], poi.Pos[1], poi.Pos[2]))
			}
		}
	}

	playerRetries := 0
	continuingTools := false
	burstSteps := 0
	wakeReason := "startup"
	var lastWorldModelAt time.Time
	const maxCommittedBurst = 16
	for {
		if ctx.Err() != nil {
			return
		}
		a.reloadRuntimeConfigIfChanged()
		a.mu.RLock()
		paused := a.paused
		interval := a.cfg.ThinkIntervalSec
		apiKey := a.cfg.APIKey
		a.mu.RUnlock()

		if paused {
			a.mu.Lock()
			a.currentAction = "已暂停"
			a.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-a.triggerCh:
			case <-time.After(2 * time.Second):
			}
			continue
		}
		if apiKey == "" {
			a.mu.Lock()
			a.currentAction = "未配置 API Key"
			a.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-a.triggerCh:
			case <-time.After(30 * time.Second):
			}
			continue
		}

		// Single-Owner Handoff: if an autonomous background `auto` task is running while we are
		// about to wake the LLM, stop `auto` FIRST so the LLM always observes a stable, stationary body
		// and NEVER has to fight `auto` with manual task(cancel) calls!
		if tb.Tasks != nil {
			if snap := tb.Tasks.Status(); snap != nil && snap.Status == "running" && snap.Kind == "auto" {
				tb.Tasks.CancelAndWait(1500 * time.Millisecond)
			}
		}

		// Single flat step loop: drain any new messages every step.
		a.mu.Lock()
		queued := a.pendingInputs
		if len(queued) > 5 {
			queued = queued[:5]
			a.pendingInputs = a.pendingInputs[5:]
		} else {
			a.pendingInputs = nil
		}
		a.mu.Unlock()

		// Build Agent-Centric Perception Frame instead of chatbot "收到消息" prompt:
		// ambient in-game speech sits as a passive sensory field and NEVER resets burst budget.
		var userInput string
		needWorldModel := lastWorldModelAt.IsZero() || time.Since(lastWorldModelAt) >= 20*time.Second
		if len(queued) > 0 {
			var hasPriority bool
			userInput, hasPriority = a.buildPerceptionFrame(tb, queued, needWorldModel)
			if needWorldModel {
				lastWorldModelAt = time.Now()
			}
			if hasPriority {
				burstSteps = 0
				wakeReason = "pending_input"
			} else {
				wakeReason = "ambient_speech_buffered"
			}
		} else if !continuingTools {
			userInput, _ = a.buildPerceptionFrame(tb, nil, needWorldModel)
			if needWorldModel {
				lastWorldModelAt = time.Now()
			}
		}
		a.brain.SetNextWakeReason(wakeReason)

		reply, calledTools, err := a.brain.Step(ctx, userInput, tb)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continuingTools = false
			a.Log("ERR", "Loop 执行异常: "+err.Error())
			low := strings.ToLower(err.Error())
			a.mu.Lock()
			a.consecutiveLLMErrs++
			errCount := a.consecutiveLLMErrs
			curModel := a.cfg.Model
			a.mu.Unlock()
			if a.alerter != nil {
				isQuotaOrAuth := strings.Contains(low, "http 429") ||
					strings.Contains(low, "http 402") ||
					strings.Contains(low, "http 401") ||
					strings.Contains(low, "http 403") ||
					strings.Contains(low, "quota") ||
					strings.Contains(low, "insufficient") ||
					strings.Contains(low, "balance") ||
					strings.Contains(low, "rate limit") ||
					strings.Contains(low, "limit exceeded")
				if isQuotaOrAuth {
					a.alerter.Trigger("llm_quota", "LLM 额度耗尽或限流报错",
						fmt.Sprintf("模型: %s\n连续失败次数: %d\n错误信息: %s\n\n建议：检查 OpenCode Go 额度或在 agent-data/config.json 切换其他模型（热加载无需重启）。", curModel, errCount, err.Error()))
				} else if errCount >= 5 {
					a.alerter.Trigger("llm_error", fmt.Sprintf("LLM 连续报错 %d 次", errCount),
						fmt.Sprintf("模型: %s\n连续失败次数: %d\n最近错误: %s", curModel, errCount, err.Error()))
				}
			}
			if !errors.Is(err, context.DeadlineExceeded) &&
				(strings.Contains(low, "http 400") ||
					strings.Contains(low, "context_length") ||
					strings.Contains(low, "maximum context") ||
					strings.Contains(low, "too many tokens") ||
					(strings.Contains(low, "llm http") && (strings.Contains(low, "context") || strings.Contains(low, "length") || strings.Contains(low, "token")))) {
				a.brain.ClearHistory()
				a.Log("WARN", "检测到上下文格式或长度错误，已清空历史重试")
			}
			// Re-enqueue player messages on transient error so user chat is never silently dropped.
			if len(queued) > 0 && playerRetries < 2 {
				playerRetries++
				a.mu.Lock()
				a.pendingInputs = append(queued, a.pendingInputs...)
				a.mu.Unlock()
			} else {
				playerRetries = 0
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			continue
		}
		a.mu.Lock()
		a.lastBrainOKAt = time.Now()
		a.consecutiveLLMErrs = 0
		curModel := a.cfg.Model
		a.mu.Unlock()
		a.brainTurnSeq.Add(1)
		if a.alerter != nil {
			a.alerter.Resolve("llm_quota", "LLM 调用已恢复正常", fmt.Sprintf("当前模型: %s", curModel))
			a.alerter.Resolve("llm_error", "LLM 调用已恢复正常", fmt.Sprintf("当前模型: %s", curModel))
			a.alerter.Resolve("agent_stall", "Agent 思考循环已恢复正常", fmt.Sprintf("当前模型: %s", curModel))
		}
		playerRetries = 0
		continuingTools = calledTools
		if reply != "" {
			a.mu.Lock()
			a.recentSummary = append(a.recentSummary, reply)
			if len(a.recentSummary) > 6 {
				a.recentSummary = a.recentSummary[len(a.recentSummary)-6:]
			}
			a.mu.Unlock()
			a.Log("SYS", reply)
		}

		a.mu.RLock()
		hasPending := len(a.pendingInputs) > 0
		a.mu.RUnlock()
		if hasPending {
			burstSteps = 0
			wakeReason = "pending_input"
			continue
		}

		// === SINGLE-OWNER DUAL-MODE SCHEDULER ===
		// Case A: LLM explicitly delegated to an async worker task (bridge / mine / gather / steps / follow / auto).
		// Yield full body ownership to the background task until completion, pre-wake, chat, or crisis!
		if tb.HasActiveTask() {
			burstSteps = 0
			continuingTools = false
			// Wait for the local task to actually finish/abort; periodic 5s rechecks only observe
			// task state and NEVER wake the LLM by themselves (long gather/mine tasks up to 600s
			// must not trigger mid-task observe/task(status) polling turns).
			for tb.HasActiveTask() {
				select {
				case <-ctx.Done():
					return
				case <-a.triggerCh:
					a.mu.RLock()
					hasPending := len(a.pendingInputs) > 0
					recentWebTouch := time.Since(a.lastWebViewAt) < 1500*time.Millisecond && !hasPending
					a.mu.RUnlock()
					if hasPending || recentWebTouch {
						break
					}
					if !tb.HasActiveTask() {
						break
					}
					// Spurious/prewake event while still running: keep waiting without waking LLM.
					continue
				case <-time.After(5 * time.Second):
					// Re-check loop condition; stay silent while task remains active.
					continue
				}
				break
			}
			if tb.HasActiveTask() {
				a.mu.RLock()
				recentWebTouch := time.Since(a.lastWebViewAt) < 1500*time.Millisecond && len(a.pendingInputs) == 0
				a.mu.RUnlock()
				if recentWebTouch {
					wakeReason = "task_wait_web_poll"
				} else {
					wakeReason = "task_wait_trigger"
				}
			} else {
				wakeReason = "task_wait_trigger"
			}
			continue
		}

		// Case B: COMMITTED INTENT BURST MODE (LLM owns the body).
		// While the LLM is actively executing a multi-step intent (calledTools == true) within its
		// burst budget, NEVER let `auto` hijack the body! Pace tightly (1.5s) so multi-step workflows
		// like observe -> go -> pour obsidian -> chat complete seamlessly in seconds instead of minutes.
		if calledTools && burstSteps < maxCommittedBurst {
			burstSteps++
			wakeReason = "burst_continue"
			tSleep := time.Now()
			a.sleepOrWake(ctx, tb.World, 250*time.Millisecond)
			a.brain.SetLastTurnCooldownMs(time.Since(tSleep).Milliseconds())
			continue
		}

		// Case C: AUTONOMOUS LOCAL BRAIN MODE (Local Go GOAP + Colab Neural Policy owns the body, 0 Token!).
		// Entered cleanly ONLY when the LLM finished its intent (!calledTools) or completed its burst budget.
		burstSteps = 0
		continuingTools = false
		wakeReason = "autonomous_window_exit"
		a.mu.RLock()
		minS, maxS := a.cfg.IdleMinSec, a.cfg.IdleMaxSec
		a.mu.RUnlock()
		if a.hasActivePresence(tb.World) {
			// When a viewer is actively watching, check in with the LLM every ~max(interval, 60s)
			// while local neural brain smoothly handles continuous survival in between.
			winSec := interval
			if winSec < 60 {
				winSec = 60
			}
			if winSec > 150 {
				winSec = 150
			}
			a.runAutonomousWindow(ctx, tb, time.Duration(winSec)*time.Second)
		} else {
			if minS < 60 {
				minS = 60
			}
			if maxS < minS {
				maxS = minS + 30
			}
			if maxS > 180 {
				maxS = 180
			}
			waitSec := minS + rand.Intn(maxS-minS+1)
			a.runAutonomousWindow(ctx, tb, time.Duration(waitSec)*time.Second)
		}
	}
}

func (a *MooAgent) applyInvincibleBuffs() {
	a.mu.RLock()
	enabled := a.cfg.InvincibleBuffs
	a.mu.RUnlock()
	if !enabled || a.rcon == nil || a.rcon.Password == "" {
		return
	}
	user := a.cfg.Username
	_, _ = a.rcon.ExecBatch([]string{
		fmt.Sprintf("effect give %s minecraft:resistance infinite 4 true", user),
		fmt.Sprintf("effect give %s minecraft:fire_resistance infinite 0 true", user),
		fmt.Sprintf("effect give %s minecraft:regeneration infinite 1 true", user),
	})
}

func (a *MooAgent) touchWebViewer() {
	// Update presence timestamp ONLY; NEVER inject false wakeups into triggerCh
	// (dashboard HTTP polling must never interrupt running async tasks or sleep windows!).
	a.mu.Lock()
	a.lastWebViewAt = time.Now()
	a.mu.Unlock()
}

func (a *MooAgent) hasActivePresence(w *world.World) bool {
	if a.webViewers.Load() > 0 {
		return true
	}
	a.mu.RLock()
	recentWeb := !a.lastWebViewAt.IsZero() && time.Since(a.lastWebViewAt) <= 45*time.Second
	recentIM := !a.lastIMAt.IsZero() && time.Since(a.lastIMAt) <= 10*time.Minute
	a.mu.RUnlock()
	if recentWeb || recentIM {
		return true
	}
	if w == nil {
		return false
	}
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	// Stay active if another player is online (excluding configured bot names; "*" ignores all in-game players).
	ignoreRaw := strings.TrimSpace(os.Getenv("IDLE_IGNORE_PLAYERS"))
	if ignoreRaw == "*" {
		return false
	}
	for _, name := range w.Players {
		if name == "" || strings.EqualFold(name, a.cfg.Username) {
			continue
		}
		ignored := false
		for _, ig := range strings.Split(ignoreRaw, ",") {
			if ig = strings.TrimSpace(ig); ig != "" && strings.EqualFold(name, ig) {
				ignored = true
				break
			}
		}
		if !ignored {
			return true
		}
	}
	// Stay active during real combat or crisis (never blanket-disable throttle in Nether/End safe houses
	// or minor scratches when 20Hz/4Hz reflex layer already handles survival).
	if w.Retreating || (w.Health > 0 && w.Health <= 8) {
		return true
	}
	if !w.LastDamageAt.IsZero() && time.Since(w.LastDamageAt) <= 20*time.Second {
		return true
	}
	// Stay active when any hostile mob is within 12 blocks.
	px, py, pz := w.X, w.Y, w.Z
	for _, e := range w.Entities {
		if e.ID == w.EntityID {
			continue
		}
		if world.HostileNames[e.TypeName] || e.TypeName == "ender_dragon" {
			dx, dy, dz := e.X-px, e.Y-py, e.Z-pz
			if dx*dx+dy*dy+dz*dz <= 12*12 {
				return true
			}
		}
	}
	return false
}

// idleThrottleEnabled returns whether idle slow-down is currently active (hot-reloadable without restart).
func (a *MooAgent) idleThrottleEnabled() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg.IdleThrottle
}

// hasAutoCommitmentLock reports whether the agent is currently in a stationary commitment
// state (active fishing bobber in water, or waiting on a short explicit timer <= 45s) where
// launching background `auto` would walk away and break the active intent!
func hasAutoCommitmentLock(tb *tools.Toolbox) bool {
	if tb == nil || tb.World == nil {
		return false
	}
	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	for _, e := range tb.World.Entities {
		if e != nil && e.TypeName == "fishing_bobber" {
			dx, dy, dz := e.X-px, e.Y-py, e.Z-pz
			if dx*dx+dy*dy+dz*dz <= 32*32 {
				tb.World.Mu.RUnlock()
				return true
			}
		}
	}
	tb.World.Mu.RUnlock()
	if tb.HasShortPendingTimer(45 * time.Second) {
		return true
	}
	return false
}

// runAutonomousWindow hands exclusive body ownership to the local zero-token Go GOAP + Neural
// survival engine for `dur`, waking early ONLY on real inbound player/IM/timer messages or
// emergency survival crisis. Guarantees clean single-owner handoff back to the LLM on exit.
func (a *MooAgent) runAutonomousWindow(ctx context.Context, tb *tools.Toolbox, dur time.Duration) {
	if dur <= 0 {
		return
	}
	if tb != nil && !tb.HasActiveTask() && !hasAutoCommitmentLock(tb) && dur >= 20*time.Second && strings.EqualFold(os.Getenv("AUTO_SURVIVE_IDLE"), "true") {
		autoSec := int(dur.Seconds()) - 2
		if autoSec > 160 {
			autoSec = 160
		}
		if autoSec >= 15 {
			_ = tb.Task(map[string]any{
				"action":      "start",
				"kind":        "auto",
				"target":      "survival",
				"max_sec":     autoSec,
				"description": "自主模式：本地神经+GOAP小脑持续生存",
			})
		}
	}

	deadline := time.Now().Add(dur)
	a.mu.Lock()
	a.idleSleepingUntil = deadline
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.idleSleepingUntil = time.Time{}
		a.mu.Unlock()
		// Clean single-owner handoff: ensure local `auto` stops before LLM regains body control!
		if tb != nil && tb.Tasks != nil {
			if snap := tb.Tasks.Status(); snap != nil && snap.Status == "running" && snap.Kind == "auto" {
				tb.Tasks.CancelAndWait(1500 * time.Millisecond)
				// Drain any stale completion wake emitted by cancelling `auto` when no real input is waiting.
				a.mu.RLock()
				hasPending := len(a.pendingInputs) > 0
				a.mu.RUnlock()
				if !hasPending {
					for {
						select {
						case <-a.triggerCh:
						default:
							return
						}
					}
				}
			}
		}
	}()

	hasUrgentPending := func() bool {
		a.mu.RLock()
		defer a.mu.RUnlock()
		for _, line := range a.pendingInputs {
			ch, cleaned := classifyPendingInput(line)
			if ch == "operator" || ch == "system" || strings.HasPrefix(cleaned, "[紧急]") {
				return true
			}
		}
		return false
	}

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-a.triggerCh:
			// Wake LLM immediately ONLY on urgent/operator/system inbound events or emergency crisis
			// (non-urgent peer/public chat stays queued without interrupting the active auto task!).
			if hasUrgentPending() {
				return
			}
			if tb != nil && tb.World != nil {
				tb.World.Mu.RLock()
				crisis := tb.World.Retreating || (tb.World.Health > 0 && tb.World.Health <= 8)
				tb.World.Mu.RUnlock()
				if crisis {
					return
				}
			}
		case <-ticker.C:
			a.mu.RLock()
			paused := a.paused
			a.mu.RUnlock()
			if paused || hasUrgentPending() {
				return
			}
		}
	}
}

// sleepOrWake waits up to dur, waking immediately on triggerCh (chat/IM/config toggle) or within 5s if a player joins MC.
func (a *MooAgent) sleepOrWake(ctx context.Context, w *world.World, dur time.Duration) {
	deadline := time.Now().Add(dur)
	a.mu.Lock()
	a.idleSleepingUntil = deadline
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.idleSleepingUntil = time.Time{}
		a.mu.Unlock()
	}()
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			return
		}
		step := rem
		if step > 5*time.Second {
			step = 5 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-a.triggerCh:
			return
		case <-time.After(step):
			a.reloadRuntimeConfigIfChanged()
			if !a.idleThrottleEnabled() || a.hasActivePresence(w) {
				return
			}
		}
	}
}

// idleLookLoop adds subtle, natural head-tracking micro-movements while stationary
// (e.g. waiting on an LLM response) so the character never appears frozen on livestreams.
func (a *MooAgent) idleLookLoop(ctx context.Context, tb *tools.Toolbox) {
	ticker := time.NewTicker(1800 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if tb == nil || tb.World == nil || tb.Ctrl == nil {
			continue
		}
		if tb.ActiveToolName() != "" || tb.HasActiveTask() {
			continue
		}
		w := tb.World
		w.Mu.RLock()
		ready := w.PositionReady && w.Health > 0 && !w.Retreating && !w.Sleeping
		px, py, pz := w.X, w.Y, w.Z
		curYaw := w.Yaw
		var foundEntity bool
		var tx, ty, tz float64
		bestDistSq := 12.0 * 12.0
		for _, e := range w.Entities {
			if e == nil || e.ID == w.EntityID || e.TypeName == "item" {
				continue
			}
			dx, dy, dz := e.X-px, e.Y-py, e.Z-pz
			d2 := dx*dx + dy*dy + dz*dz
			if e.TypeName == "player" {
				d2 *= 0.25 // prioritize looking at nearby players
			}
			if d2 < bestDistSq {
				bestDistSq = d2
				foundEntity = true
				tx, ty, tz = e.X, e.Y+1.35, e.Z
			}
		}
		w.Mu.RUnlock()
		if !ready {
			continue
		}
		if foundEntity {
			tb.Ctrl.LookAt(tx, ty, tz)
		} else {
			deltaYaw := float32((rand.Float64()*36.0 - 18.0))
			pitch := float32((rand.Float64()*12.0 - 6.0))
			tb.Ctrl.LookAngles(curYaw+deltaYaw, pitch)
		}
	}
}

func (a *MooAgent) watchdogLoop(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		a.checkWatchdogOnce(time.Now())
	}
}

func dumpAllGoroutineStacks() string {
	buf := make([]byte, 256*1024)
	n := runtime.Stack(buf, true)
	return string(buf[:n])
}

func tryAcquireWorldRLock(w *world.World) bool {
	if w == nil {
		return false
	}
	for i := 0; i < 4; i++ {
		if w.Mu.TryRLock() {
			return true
		}
		time.Sleep(15 * time.Millisecond)
	}
	return false
}

func (a *MooAgent) triggerFatalStall(reason, detail string) {
	stacks := dumpAllGoroutineStacks()
	log.Printf("[WATCHDOG] FATAL STALL (%s): %s\n%s", reason, detail, stacks)
	a.Log("ERR", fmt.Sprintf("[WATCHDOG] 检测到进程级卡死(%s): %s，主动退出交由守护进程恢复", reason, detail))
	if a.alerter != nil && a.alerter.Enabled() {
		a.alerter.Trigger("agent_fatal_stall", "Agent 死锁或严重卡死已触发自愈重启", detail)
	}
	if a.onFatalStall != nil {
		a.onFatalStall(reason)
		return
	}
	os.Exit(2)
}

func (a *MooAgent) checkWatchdogOnce(now time.Time) {
	a.mu.RLock()
	online := a.online
	paused := a.paused
	apiKey := a.cfg.APIKey
	model := a.cfg.Model
	act := a.currentAction
	lastOK := a.lastBrainOKAt
	idleUntil := a.idleSleepingUntil
	offlineSince := a.offlineSince
	mcAddr := a.cfg.MCAddr
	w := a.world
	a.mu.RUnlock()

	alerterOn := a.alerter != nil && a.alerter.Enabled()
	if !online && !offlineSince.IsZero() && now.Sub(offlineSince) >= 3*time.Minute {
		if alerterOn {
			a.alerter.Trigger("mc_offline", "MC 服务器连接持续断开",
				fmt.Sprintf("目标服务器: %s\n已持续离线: %v\n当前状态: %s", mcAddr, now.Sub(offlineSince).Round(time.Second), act))
		}
	}

	// Non-blocking World.Mu liveness probe: never call blocking w.Mu.RLock() inside watchdogLoop,
	// otherwise a w.Mu deadlock freezes the watchdog itself!
	stateDesc := "未知"
	if online && w != nil {
		if tryAcquireWorldRLock(w) {
			a.mutexStallHits.Store(0)
			stateDesc = fmt.Sprintf("HP=%.0f Food=%d Pos=[%.0f,%.0f,%.0f] Dim=%s", w.Health, w.Food, w.X, w.Y, w.Z, w.Dimension)
			w.Mu.RUnlock()
		} else {
			stateDesc = "World.Mu 锁死无响应"
			if hits := a.mutexStallHits.Add(1); hits >= 2 {
				a.triggerFatalStall("world_mutex_deadlock",
					fmt.Sprintf("World.Mu 连续 %d 次心跳无法获取读锁，当前动作: %s", hits, act))
				return
			}
		}
	} else {
		a.mutexStallHits.Store(0)
	}

	isIdleSleeping := !idleUntil.IsZero() && now.Before(idleUntil.Add(30*time.Second))
	if online && !paused && !isIdleSleeping && apiKey != "" && !lastOK.IsZero() {
		stallDur := now.Sub(lastOK)
		if stallDur >= 10*time.Minute {
			a.triggerFatalStall("agent_stall_timeout",
				fmt.Sprintf("思考循环已停滞 %v (模型=%s, 动作=%s, 状态=%s)", stallDur.Round(time.Second), model, act, stateDesc))
			return
		}
		if stallDur >= 5*time.Minute {
			a.Log("WARN", fmt.Sprintf("[WATCHDOG] Agent 思考停滞已达 %v (动作=%s, 状态=%s)", stallDur.Round(time.Second), act, stateDesc))
			if alerterOn {
				a.alerter.Trigger("agent_stall", "Agent 思考停滞超过 5 分钟",
					fmt.Sprintf("已停滞时长: %v\n当前模型: %s\n卡住动作: %s\n世界状态: %s\n\n可能原因：某工具执行卡住、网络挂起或模型接口无响应。",
						stallDur.Round(time.Second), model, act, stateDesc))
			}
		}
	}
}

func (a *MooAgent) pollTelemetryLoop(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(1 * time.Second):
	}
	for {
		t := a.rcon.PollTelemetry()
		a.mu.Lock()
		a.telemetry = t
		w := a.world
		a.mu.Unlock()
		if w != nil && t.DayTick != nil && *t.DayTick >= 0 {
			w.SyncDayTime(int64(*t.DayTick))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

func (a *MooAgent) startAPIServer(ctx context.Context) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/config/idle-throttle", a.handleIdleThrottle)
	mux.HandleFunc("/api/admin/login", a.handleAdminLogin)
	mux.HandleFunc("/api/admin/config", a.handleAdminConfig)
	mux.HandleFunc("/api/admin/alert-test", a.handleAdminAlertTest)
	mux.HandleFunc("/api/admin/danmaku", a.handleAdminDanmaku)
	mux.HandleFunc("/api/world/ws", func(w http.ResponseWriter, r *http.Request) {
		a.touchWebViewer()
		a.handleWorldWS(ctx, w, r)
	})
	mux.HandleFunc("/api/world/chunks", func(w http.ResponseWriter, r *http.Request) {
		a.touchWebViewer()
		a.handleWorldChunks(w, r)
	})
	mux.HandleFunc("/api/skin", func(w http.ResponseWriter, r *http.Request) {
		a.handlePlayerSkin(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		setCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "not_found"})
	})

	addr := fmt.Sprintf("0.0.0.0:%d", a.cfg.APIPort)
	srv := &http.Server{Addr: addr, Handler: mux}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	a.Log("SYS", fmt.Sprintf("moo (Go) 遥测与控制 API 已监听 %s", addr))
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		a.Log("ERR", "API 服务异常: "+err.Error())
	}
}

func setCORS(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET,POST,OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
}
