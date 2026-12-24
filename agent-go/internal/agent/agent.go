package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent-go/internal/brain"
	"github.com/minorcell/moo-mc/agent-go/internal/discord"
	"github.com/minorcell/moo-mc/agent-go/internal/maprender"
	"github.com/minorcell/moo-mc/agent-go/internal/motion"
	"github.com/minorcell/moo-mc/agent-go/internal/proto"
	"github.com/minorcell/moo-mc/agent-go/internal/rcon"
	"github.com/minorcell/moo-mc/agent-go/internal/tools"
	"github.com/minorcell/moo-mc/agent-go/internal/wecom"
	"github.com/minorcell/moo-mc/agent-go/internal/world"
)

type Config struct {
	MCAddr           string
	Username         string
	AuthPass         string
	BaseURL          string
	Model            string
	APIKey           string
	SessionID        string
	ThinkIntervalSec int
	MaxContextTokens int
	DataDir          string
	PublicMapURL     string
	WeComCorpID      string
	WeComAgentID     int
	WeComSecret      string
	WeComToken       string
	WeComAESKey      string
	WeComDefaultUser string
	WeComBotID       string
	WeComBotSecret   string
	DiscordToken     string
	DiscordChannelID string
	APIPort          int
}

type LogEntry struct {
	TS    string `json:"ts"`
	Level string `json:"level"`
	Msg   string `json:"msg"`
}

type MooAgent struct {
	cfg      Config
	rcon     *rcon.Client
	marks    *tools.MarkStore
	contacts *tools.ContactStore
	brain    *brain.Brain
	wecom    *wecom.Bridge
	wsbot    *wecom.WSBot
	discord  *discord.Bot

	mu            sync.RWMutex
	world         *world.World
	client        *proto.Client
	ctrl          *motion.Controller
	toolbox       *tools.Toolbox
	online        bool
	paused        bool
	awayTurns     int
	currentAction string
	logs          []LogEntry
	pendingInputs []string
	recentSummary []string
	telemetry        rcon.Telemetry
	triggerCh        chan struct{}
	turnCancel       context.CancelFunc
	turnIsAutonomous bool
}

func (a *MooAgent) enqueueInput(line string) {
	a.mu.Lock()
	a.pendingInputs = append(a.pendingInputs, line)
	paused := a.paused
	var preempt context.CancelFunc
	if !paused && a.turnIsAutonomous && a.turnCancel != nil {
		preempt = a.turnCancel
	}
	a.mu.Unlock()

	if preempt != nil {
		preempt()
	}
	a.brain.ClearRecentToolSigs()
	if !paused {
		select {
		case a.triggerCh <- struct{}{}:
		default:
		}
	}
}

func (a *MooAgent) enqueuePlayerChat(sender, body string) {
	a.Log("CHAT", fmt.Sprintf("[游戏公屏] <%s> %s", sender, body))
	a.enqueueInput(fmt.Sprintf("[游戏公屏] %s：%s", sender, body))
}

func (a *MooAgent) enqueueIMMessage(platform, userID, chatID, chatType, displayName, body string) {
	a.contacts.RecordInbound(userID, chatID, chatType)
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
	a := &MooAgent{
		cfg:           cfg,
		rcon:          rcon.NewFromEnv(),
		marks:         tools.NewMarkStore(filepath.Join(dataDir, "marks.json")),
		contacts:      tools.NewContactStore(filepath.Join(dataDir, "contacts.json")),
		currentAction: "初始化中",
		telemetry:     rcon.Telemetry{Production: []rcon.ProductionItem{}},
		triggerCh:     make(chan struct{}, 4),
	}
	a.brain = brain.New(brain.Config{
		BaseURL:          cfg.BaseURL,
		Model:            cfg.Model,
		APIKey:           cfg.APIKey,
		SessionID:        cfg.SessionID,
		MaxContextTokens: cfg.MaxContextTokens,
		MemoryPath:       filepath.Join(dataDir, "memory.json"),
		OnLog:            a.Log,
	})
	if wb, err := wecom.NewBridge(wecom.Config{
		CorpID:       cfg.WeComCorpID,
		AgentID:      cfg.WeComAgentID,
		Secret:       cfg.WeComSecret,
		Token:        cfg.WeComToken,
		AESKey:       cfg.WeComAESKey,
		DefaultUser:  cfg.WeComDefaultUser,
		InboxDir:     filepath.Join(dataDir, "inbox"),
		PublicMapURL: cfg.PublicMapURL,
		OnLog:        a.Log,
		OnMessage: func(userID, chatID, chatType, text string) {
			a.enqueueIMMessage("企微", userID, chatID, chatType, "", text)
		},
		GetStatus: a.wecomStatusSnapshot,
	}); err != nil {
		a.Log("WARN", "企微初始化失败: "+err.Error())
	} else if wb != nil {
		a.wecom = wb
		a.Log("SYS", "企业微信双向桥接已启用 (/wecom/callback)")
	}
	if cfg.WeComBotID != "" && cfg.WeComBotSecret != "" {
		a.wsbot = wecom.NewWSBot(wecom.WSBotConfig{
			BotID:        cfg.WeComBotID,
			Secret:       cfg.WeComBotSecret,
			InboxDir:     filepath.Join(dataDir, "inbox"),
			PublicMapURL: cfg.PublicMapURL,
			OnLog:        a.Log,
			OnMessage: func(userID, chatID, chatType, text string) {
				a.enqueueIMMessage("企微", userID, chatID, chatType, "", text)
			},
			GetStatus: a.wecomStatusSnapshot,
		})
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

func (a *MooAgent) wecomStatusSnapshot() (string, string, []byte) {
	a.mu.RLock()
	w := a.world
	action := a.currentAction
	online := a.online
	a.mu.RUnlock()
	if !online || w == nil {
		return "Moo_Agent 当前离线重连中。", "", nil
	}
	w.Mu.RLock()
	rx, ry, rz := int(math.Floor(w.X)), int(math.Floor(w.Y)), int(math.Floor(w.Z))
	hp, food := int(math.Round(float64(w.Health))), w.Food
	dim := strings.TrimPrefix(w.Dimension, "minecraft:")
	if dim == "" {
		dim = "overworld"
	}
	w.Mu.RUnlock()

	summary := fmt.Sprintf("Moo_Agent 状态\n当前动作：%s\n位置：%s (%d, %d, %d)\n生命：%d/20 | 饱食：%d/20", action, dim, rx, ry, rz, hp, food)
	pngBytes, _ := maprender.RenderMinimapPNG(w)
	return summary, "", pngBytes
}

func (a *MooAgent) Log(level, msg string) {
	entry := LogEntry{
		TS:    time.Now().UTC().Format(time.RFC3339),
		Level: level,
		Msg:   msg,
	}
	a.mu.Lock()
	a.logs = append(a.logs, entry)
	if len(a.logs) > 150 {
		a.logs = a.logs[len(a.logs)-150:]
	}
	a.mu.Unlock()
	log.Printf("[%s] %s", level, msg)
}

func (a *MooAgent) Run(ctx context.Context) {
	go a.startAPIServer(ctx)
	go a.pollTelemetryLoop(ctx)
	if a.wsbot != nil {
		go a.wsbot.Run(ctx)
	}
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

	var (
		client     *proto.Client
		authMu     sync.Mutex
		lastAuthAt time.Time
	)

	handlers := proto.Handlers{
		OnLogin: func(entityID int32) {
			w.Mu.Lock()
			w.EntityID = entityID
			w.Mu.Unlock()
			a.Log("SYS", fmt.Sprintf("%s 已直连进入 Moo Town! entityID=%d", a.cfg.Username, entityID))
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
			w.Mu.Unlock()
			if h.Health <= 0 && prevHP > 0 && client != nil {
				a.Log("WARN", "生命值归零，250ms 后自动重生...")
				a.mu.RLock()
				ctl := a.ctrl
				a.mu.RUnlock()
				if ctl != nil {
					ctl.Stop()
				}
				go func(c *proto.Client) {
					time.Sleep(250 * time.Millisecond)
					_ = c.SendRespawn()
				}(client)
			}
		},
		OnCombatKill: func() {
			if client != nil {
				a.Log("WARN", "收到死亡通知，自动重生...")
				go func(c *proto.Client) {
					time.Sleep(250 * time.Millisecond)
					_ = c.SendRespawn()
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
			// Forward player chat "<Player> message" to pendingInputs
			if strings.HasPrefix(msg, "<") {
				if idx := strings.Index(msg, "> "); idx > 1 {
					sender := strings.TrimSpace(msg[1:idx])
					body := strings.TrimSpace(msg[idx+2:])
					if sender != "" && sender != a.cfg.Username && body != "" {
						a.enqueuePlayerChat(sender, body)
					}
				}
			}
		},
		OnPlayerChat: func(sender, msg string) {
			if sender == "" || sender == a.cfg.Username || msg == "" {
				return
			}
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
	} else if a.wsbot != nil {
		imBackend = a.wsbot
	} else if a.wecom != nil {
		imBackend = a.wecom
	}
	ctrl := motion.NewController(client, w)
	tb := &tools.Toolbox{
		Client:    client,
		World:     w,
		Ctrl:      ctrl,
		RCON:      a.rcon,
		Marks:     a.marks,
		Contacts:  a.contacts,
		IMBackend: imBackend,
		Username:  a.cfg.Username,
		OnAction: func(label string) {
			a.mu.Lock()
			a.currentAction = label
			a.mu.Unlock()
		},
	}

	a.mu.Lock()
	a.world = w
	a.client = client
	a.ctrl = ctrl
	a.toolbox = tb
	a.online = true
	a.currentAction = "已进服就绪"
	a.mu.Unlock()

	sessionCtx, cancel := context.WithCancel(parentCtx)
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		ctrl.Run(sessionCtx)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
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
			select {
			case <-sessionCtx.Done():
				return
			case <-time.After(20 * time.Second):
			}
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		a.thinkLoop(sessionCtx, tb)
	}()

	if err := client.RunPlay(sessionCtx); err != nil && parentCtx.Err() == nil {
		a.Log("WARN", "Play 会话结束: "+err.Error())
	}

	cancel()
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

	playerRetries := 0
	for {
		if ctx.Err() != nil {
			return
		}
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
			case <-time.After(30 * time.Second):
			}
			continue
		}

		pulse := tb.Heartbeat()
		distHome, _ := pulse["distFromHome"].(int)
		timeStr, _ := pulse["time"].(string)
		dimStr, _ := pulse["dimension"].(string)
		tb.World.Mu.RLock()
		posReady := tb.World.PositionReady
		tb.World.Mu.RUnlock()

		if posReady && dimStr == "overworld" && distHome > 55 {
			a.awayTurns++
		} else {
			a.awayTurns = 0
		}
		homeNudge := ""
		if posReady && dimStr == "overworld" {
			if a.awayTurns >= 16 {
				homeNudge = "\n提示：你已经在野外离家 Moo 镇较久了，请尽快回 Moo 镇（304, 66, -468）存货、休息或巡视家园。"
			} else if distHome > 55 && timeStr == "night" {
				homeNudge = "\n提示：天黑了且你还在城外，记得回 Moo 镇（304, 66, -468）睡床过夜。"
			}
		}

		// Atomically pop pendingInputs AND install turnCancel under the same lock (zero preemption race window).
		turnCtx, turnCancel := context.WithCancel(ctx)
		a.mu.Lock()
		queued := a.pendingInputs
		if len(queued) > 5 {
			queued = queued[:5]
			a.pendingInputs = a.pendingInputs[5:]
		} else {
			a.pendingInputs = nil
		}
		isAutonomous := len(queued) == 0
		a.turnCancel = turnCancel
		a.turnIsAutonomous = isAutonomous
		a.mu.Unlock()

		pulseJSON, _ := json.Marshal(pulse)
		var userInput string
		if !isAutonomous {
			userInput = fmt.Sprintf("状态：%s\n收到消息：\n%s", string(pulseJSON), strings.Join(queued, "\n"))
		} else {
			userInput = fmt.Sprintf("状态：%s%s\n自由决定你现在想做什么。", string(pulseJSON), homeNudge)
		}

		reply, err := a.brain.RunTurn(turnCtx, userInput, tb, 12, isAutonomous)

		turnCancel()
		a.mu.Lock()
		a.turnCancel = nil
		a.turnIsAutonomous = false
		a.mu.Unlock()

		if err != nil {
			if ctx.Err() != nil {
				return
			}
			// Preempted by incoming player chat while in autonomous patrol: jump straight to player turn!
			if isAutonomous && errors.Is(err, context.Canceled) {
				continue
			}
			a.Log("ERR", "Loop 执行异常: "+err.Error())
			low := strings.ToLower(err.Error())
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
			if !isAutonomous && playerRetries < 2 {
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
		playerRetries = 0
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
		if interval > 0 && !hasPending {
			select {
			case <-ctx.Done():
				return
			case <-a.triggerCh:
			case <-time.After(time.Duration(interval) * time.Second):
			}
		}
	}
}

func (a *MooAgent) pollTelemetryLoop(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(3 * time.Second):
	}
	for {
		t := a.rcon.PollTelemetry()
		a.mu.Lock()
		a.telemetry = t
		a.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

func (a *MooAgent) snapshot() map[string]any {
	a.mu.RLock()
	w := a.world
	online := a.online
	paused := a.paused
	action := a.currentAction
	interval := a.cfg.ThinkIntervalSec
	recent := make([]string, len(a.recentSummary))
	copy(recent, a.recentSummary)
	logs := a.logs
	if len(logs) > 80 {
		logs = logs[len(logs)-80:]
	}
	logsCopy := make([]LogEntry, len(logs))
	copy(logsCopy, logs)
	telem := a.telemetry
	a.mu.RUnlock()
	if telem.Production == nil {
		telem.Production = []rcon.ProductionItem{}
	}

	var pos any
	var gameMode any
	var yaw, pitch any
	var dim any
	hp, food := 0, 0
	timeStr := "day"
	players := []map[string]any{}
	hostiles := []map[string]any{}
	inv := map[string]int{}

	if w != nil {
		w.Mu.RLock()
		px, py, pz := w.X, w.Y, w.Z
		posReady := w.PositionReady
		if posReady {
			pos = [3]int{int(math.Round(px)), int(math.Round(py)), int(math.Round(pz))}
			yaw = int(math.Round(float64(w.Yaw)))
			pitch = int(math.Round(float64(w.Pitch)))
		}
		if w.GameMode != "" {
			gameMode = w.GameMode
		}
		if w.Dimension != "" {
			dim = w.Dimension
		}
		hp = int(math.Round(float64(w.Health)))
		food = int(w.Food)
		if w.DayTime >= 12500 && w.DayTime <= 23500 {
			timeStr = "night"
		}
		if posReady {
			for _, e := range w.Entities {
				if e.ID == w.EntityID {
					continue
				}
				d := math.Sqrt((e.X-px)*(e.X-px) + (e.Y-py)*(e.Y-py) + (e.Z-pz)*(e.Z-pz))
				if e.TypeName == "player" {
					name := e.PlayerName
					if name == "" {
						name = "player"
					}
					players = append(players, map[string]any{
						"name": name, "type": "player",
						"pos":  [3]int{int(math.Round(e.X)), int(math.Round(e.Y)), int(math.Round(e.Z))},
						"dist": int(math.Round(d)),
					})
				} else if world.HostileNames[e.TypeName] && d <= 24 && len(hostiles) < 12 {
					hostiles = append(hostiles, map[string]any{
						"name": e.TypeName, "type": "hostile",
						"pos":  [3]int{int(math.Round(e.X)), int(math.Round(e.Y)), int(math.Round(e.Z))},
						"dist": int(math.Round(d)),
					})
				}
			}
		}
		w.Mu.RUnlock()
		if summary := w.InvSummary(); summary != nil {
			inv = summary
		}
	}

	return map[string]any{
		"agent": map[string]any{
			"online":           online,
			"paused":           paused,
			"username":         a.cfg.Username,
			"thinkIntervalSec": interval,
			"currentAction":    action,
			"pos":              pos,
			"gameMode":         gameMode,
			"yaw":              yaw,
			"pitch":            pitch,
			"dimension":        dim,
			"hp":               hp,
			"food":             food,
			"time":             timeStr,
			"players":          players,
			"hostiles":         hostiles,
			"inv":              inv,
			"recent":           recent,
		},
		"brain":  a.brain.GetMetrics(),
		"server": telem,
		"marks":  a.marks.List(),
		"logs":   logsCopy,
	}
}

func (a *MooAgent) startAPIServer(ctx context.Context) {
	mux := http.NewServeMux()
	mux.HandleFunc("/wecom/callback", func(w http.ResponseWriter, r *http.Request) {
		if a.wecom == nil {
			http.Error(w, "wecom not configured", http.StatusServiceUnavailable)
			return
		}
		a.wecom.HandleCallback(w, r)
	})
	mux.HandleFunc("/api/overview", func(w http.ResponseWriter, r *http.Request) {
		setCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(a.snapshot())
	})
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		setCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(a.snapshot())
	})
	mux.HandleFunc("/api/control", func(w http.ResponseWriter, r *http.Request) {
		setCORS(w)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Paused           *bool `json:"paused"`
			ThinkIntervalSec *int  `json:"thinkIntervalSec"`
			MaxContextTokens *int  `json:"maxContextTokens"`
			TriggerNow       bool  `json:"triggerNow"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
			return
		}
		var cancelTurn context.CancelFunc
		a.mu.Lock()
		if body.Paused != nil {
			a.paused = *body.Paused
			if a.paused && a.turnCancel != nil {
				cancelTurn = a.turnCancel
			}
		}
		if body.ThinkIntervalSec != nil && *body.ThinkIntervalSec >= 0 && *body.ThinkIntervalSec <= 600 {
			a.cfg.ThinkIntervalSec = *body.ThinkIntervalSec
		}
		a.mu.Unlock()
		if cancelTurn != nil {
			cancelTurn()
		}
		if body.MaxContextTokens != nil && *body.MaxContextTokens >= 16000 && *body.MaxContextTokens <= 500000 {
			a.brain.SetMaxContextTokens(*body.MaxContextTokens)
		}
		if body.TriggerNow {
			select {
			case a.triggerCh <- struct{}{}:
			default:
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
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
	a.Log("SYS", fmt.Sprintf("Moo_Agent (Go) 遥测与控制 API 已监听 %s", addr))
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
