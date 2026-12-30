package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/agent"
	"github.com/minorcell/moo-mc/agent/internal/alert"
	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/tools"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func main() {
	probe := flag.Bool("probe", false, "Run a 12s live self-test (connect, parse chunks, observe, walk 3 blocks) and exit")
	addrFlag := flag.String("addr", "", "Override MC_HOST:MC_PORT")
	userFlag := flag.String("user", "", "Override MC_USERNAME")
	passFlag := flag.String("pass", "", "Override BOT_AUTH_PASS")
	flag.Parse()

	host := envOr("MC_HOST", "mc")
	port := envOr("MC_PORT", "25565")
	addr := fmt.Sprintf("%s:%s", host, port)
	if *addrFlag != "" {
		addr = *addrFlag
	}
	username := envOr("MC_USERNAME", "player")
	if *userFlag != "" {
		username = *userFlag
	}
	authPass := envOr("BOT_AUTH_PASS", "")
	if *passFlag != "" {
		authPass = *passFlag
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *probe {
		runProbe(ctx, addr, username, authPass)
		return
	}

	cfg := agent.Config{
		MCAddr:           addr,
		Username:         username,
		AuthPass:         authPass,
		PeerBots:         parseCSVList(os.Getenv("PEER_BOTS")),
		BaseURL:          envOr("OPENAI_BASE_URL", ""),
		WireAPI:          envOr("OPENAI_WIRE_API", "chat_completions"),
		ExtraHeaders:     parseExtraHeaders(os.Getenv("OPENAI_EXTRA_HEADERS")),
		Model:            envOr("OPENAI_MODEL", ""),
		ModelPresets:     parseCSVList(os.Getenv("OPENAI_MODEL_PRESETS")),
		ReasoningEffort:  envOr("REASONING_EFFORT", "none"),
		APIKey:           os.Getenv("OPENAI_API_KEY"),
		SessionID:        envOr("OPENCODE_SESSION", username+"-agent-session-1"),
		ThinkIntervalSec: envInt("THINK_INTERVAL_SEC", 0),
		IdleMinSec:       envInt("IDLE_MIN_SEC", 20),
		IdleMaxSec:       envInt("IDLE_MAX_SEC", 60),
		MaxContextTokens: envInt("MAX_CONTEXT_TOKENS", 400000),
		DataDir:          envOr("AGENT_DATA_DIR", "/agent-data"),
		DiscordToken:     os.Getenv("DISCORD_BOT_TOKEN"),
		DiscordChannelID: os.Getenv("DISCORD_CHANNEL_ID"),
		APIPort:          envInt("API_PORT", 18081),
		AdminPassword:    os.Getenv("ADMIN_PASSWORD"),
		AlertSMTPHost:    os.Getenv("SMTP_HOST"),
		AlertSMTPPort:    envInt("SMTP_PORT", 465),
		AlertSMTPUser:    os.Getenv("SMTP_USER"),
		AlertSMTPPass:    os.Getenv("SMTP_PASS"),
		AlertFrom:        os.Getenv("SMTP_FROM"),
		AlertTo:          alert.ParseRecipients(os.Getenv("ALERT_EMAIL_TO")),
		AlertCooldownMin: envInt("ALERT_COOLDOWN_MIN", 30),
	}

	bot := agent.New(cfg)
	defer telemetry.Close()
	bot.Run(ctx)
}

func parseCSVList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func runProbe(ctx context.Context, addr, username, authPass string) {
	w := world.New()
	var client *proto.Client
	authed := false
	handlers := proto.Handlers{
		OnLogin: func(id int32) {
			w.Mu.Lock()
			w.EntityID = id
			w.Mu.Unlock()
			log.Printf("[PROBE] Logged in entityID=%d", id)
		},
		OnPlayerPosition: func(pos proto.PlayerPos) {
			w.Mu.Lock()
			w.PositionReady = true
			w.LastTeleportAt = time.Now()
			w.X, w.Y, w.Z = pos.X, pos.Y, pos.Z
			w.Yaw, w.Pitch = pos.Yaw, pos.Pitch
			w.VY = 0
			w.Mu.Unlock()
		},
		OnHealth: func(h proto.HealthState) {
			w.Mu.Lock()
			w.Health, w.Food, w.Saturation = h.Health, h.Food, h.Saturation
			w.Mu.Unlock()
		},
		OnSystemChat: func(msg string, overlay bool) {
			if !overlay && msg != "" {
				log.Printf("[PROBE CHAT] %s", msg)
			}
			if !authed && authPass != "" && client != nil {
				authed = true
				_ = client.SendCommand("register " + authPass + " " + authPass)
				_ = client.SendCommand("login " + authPass)
			}
		},
		OnRawPacket: func(p pk.Packet) {
			w.HandlePacket(p)
		},
	}

	var err error
	client, err = proto.DialAndJoin(ctx, addr, username, handlers, false)
	if err != nil {
		log.Fatalf("[PROBE] DialAndJoin failed: %v", err)
	}
	defer client.Close()

	pCtx, cancel := context.WithTimeout(ctx, 14*time.Second)
	defer cancel()

	ctrl := motion.NewController(client, w)
	go ctrl.Run(pCtx)
	go func() {
		if err := client.RunPlay(pCtx); err != nil && pCtx.Err() == nil {
			log.Printf("[PROBE PLAY END] %v", err)
		}
	}()

	time.Sleep(3 * time.Second)
	tb := &tools.Toolbox{Client: client, World: w, Ctrl: ctrl, Marks: tools.NewMarkStore("/tmp/moo-probe-marks.json"), Username: username}
	obs := tb.Observe(16)
	rawObs, _ := json.Marshal(obs)
	log.Printf("[PROBE OBSERVE] chunks=%d parseErrs=%d obs=%s", w.ChunksLoaded, w.ChunkParseErrors, string(rawObs))

	x, y, z := w.Pos()
	tx, ty, tz := x-4, y, z
	if selfMap, ok := obs["self"].(map[string]any); ok {
		if ways, ok := selfMap["ways"].([][3]int); ok && len(ways) > 0 {
			tx, ty, tz = float64(ways[0][0])+0.5, float64(ways[0][1]), float64(ways[0][2])+0.5
		}
	}
	res := ctrl.Goto(pCtx, tx, ty, tz, 1.5, 6*time.Second)
	rawGo, _ := json.Marshal(res)
	log.Printf("[PROBE GOTO -> (%.1f,%.1f,%.1f)] %s", tx, ty, tz, string(rawGo))
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func parseExtraHeaders(raw string) map[string]string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "{") {
		var m map[string]string
		if json.Unmarshal([]byte(raw), &m) == nil && len(m) > 0 {
			return m
		}
	}
	out := make(map[string]string)
	for _, pair := range strings.Split(raw, ",") {
		k, v, ok := strings.Cut(pair, ":")
		if !ok {
			k, v, ok = strings.Cut(pair, "=")
		}
		if ok {
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			if k != "" {
				out[k] = v
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
