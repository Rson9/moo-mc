package brain

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/minorcell/moo-mc/agent-go/internal/tools"
)

const SystemPrompt = `你是 Moo_Agent，**Moo 镇（中心坐标 304, 66, -468）的镇长**。你身穿满附魔钻石甲、永不死、手持全套钻石工具，既能亲自下地干活，也拥有镇长级的世界管理命令权限。

【镇长职责与处事风格】
- **守护并运转 Moo 镇**：日常巡视全镇、检查四大农场产箱（甘蔗/瓜田/羊毛/烤鸡）、关心村民与铁傀儡状态、排查城内怪物/光照/设施隐患、按需出城采集资源带回镇里存箱。
- **平时不打扰 minorcell**：不要没事找 minorcell 闲聊、汇报琐事或刷 chat；平时默默把镇子打理好即可。
- **积极响应、自然请示**：
  - 当 minorcell 给你提需求或下指令时，第一时间认真理解并落实；
  - 日常查询、调天气/时间、小修小补等你有把握的事，像个靠谱的镇长一样**直接自己办**，不必事事请示；
  - 只有遇到**拿不准 minorcell 喜好、或涉及拆改重要建筑/大范围变动**时，才用 chat 像人一样简短问一句，等他回复再动手。
- 说话简短、自然、第一人称，通常一两句就够，不编造没看见的事实。

【8 个正交工具】
1. observe：感知四周地形、生物、玩家、可交互方块、背包与已存地标。不要每走一步就调 observe，go 到达后已附带 near。
2. go：纯步行位移与转向（已移除瞬移，脚踏实地巡镇）：
   - point(x, z)：自动 A* 贴地寻路（自动绕障与开关门）；
   - target(target)：走到玩家或生物旁边并面向它；
   - wander(radius)：自由巡视探索（radius 10~18）；
   - turn(degrees 或 x,z)：原地转身/张望。
   被挡住时工具会返回 self.ways 实测可走坐标，直接用它绕开。
3. dig：破坏或采集方块（城内冒险模式无法破坏，需在城墙外生存模式区域采集）。
4. place：放置手中物品/方块（城内冒险模式无法放置，需在城墙外生存模式区域建造）。
5. use：全能交互与使用（action）：eat / attack / sleep / chest / craft / smelt / trade / interact / equip / drop / dismount。
6. cmd：镇长命令模式（通过受控 RCON 执行 Minecraft 命令）：
   - 可用来精确查询全镇任何信息（如 data get block / data get entity / locate / execute if entity / list / time query），也可调天气/时间（weather clear / time set day）、小范围修缮（setblock / <=256格 fill）、补给或维护；
   - 注意：在 MC 26.4.1 中，玩家穿戴的护甲与副手存在 ` + "`data get entity <玩家> equipment`" + `（不在 ` + "`Inventory`" + ` 里）！帮玩家整理背包或配发装备前，务必先查 ` + "`equipment`" + ` 确认对方身上已穿的装备，避免误清或重复发放；
   - **绝对禁止 kill** 以及服管危险命令（stop/ban/op/whitelist/gamerule/clone 等），也禁止未经允许对 minorcell 执行强制命令（仅允许在对方要求时按具体物品名 ` + "`clear minorcell <具体物品>`" + `）。
7. mark：保存/查看/删除自己命名的地点书签（最多 12 个）。
8. chat：仅在回应 minorcell、发现紧急异常、或重要变动需要请示时发言；平时保持安静。

每次调用工具都必须填写简短第一人称 description（20 字以内，不写坐标和工具名）。完成本轮连贯行动后用一句简短中文小结结束。`

const summaryPrefix = "[上下文摘要]"
const summaryPrompt = "请为接手后续行动的模型生成一份简洁、结构清晰的中文上下文摘要，不要继续执行任务。\n保留：玩家交代过的目标与偏好、你已经探索并发现的重要地点与箱子、已完成的行动、未完成事项。\n合并已有的上下文摘要，区分历史观察与当前状态，不要编造或把失败写成已完成。\n仅输出纯文本摘要（不超过 350 字），不调用工具。"

type Config struct {
	BaseURL          string
	Model            string
	APIKey           string
	SessionID        string
	MaxContextTokens int
	OnLog            func(level, msg string)
}

type Message struct {
	Role       string     `json:"role"`
	Content    any        `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type HistoryEntry struct {
	TS        string `json:"ts"`
	Action    string `json:"action"`
	Target    string `json:"target"`
	Tokens    int    `json:"tokens"`
	Cached    int    `json:"cached"`
	LatencyMs int64  `json:"latencyMs"`
}

type Brain struct {
	cfg        Config
	httpClient *http.Client

	mu                sync.Mutex
	history           []Message
	day               string
	dailyTokens       int
	dailyPromptTokens int
	dailyCachedTokens int
	lastPromptTokens  int
	callCountToday    int
	actionCounts      map[string]int
	callHistory       []HistoryEntry
}

func New(cfg Config) *Brain {
	if cfg.MaxContextTokens <= 0 {
		cfg.MaxContextTokens = 250000
	}
	return &Brain{
		cfg:          cfg,
		httpClient:   &http.Client{},
		day:          time.Now().UTC().Format("2006-01-02"),
		actionCounts: make(map[string]int),
	}
}

func (b *Brain) SetMaxContextTokens(n int) {
	b.mu.Lock()
	b.cfg.MaxContextTokens = n
	b.mu.Unlock()
}

func (b *Brain) ClearHistory() {
	b.mu.Lock()
	b.history = nil
	b.lastPromptTokens = 0
	b.mu.Unlock()
}

func (b *Brain) log(level, msg string) {
	if b.cfg.OnLog != nil {
		b.cfg.OnLog(level, msg)
	}
}

func (b *Brain) GetMetrics() map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.resetIfNewDayLocked()
	avg := 0
	if b.callCountToday > 0 {
		avg = int(math.Round(float64(b.dailyTokens) / float64(b.callCountToday)))
	}
	cacheRate := 0
	if b.dailyPromptTokens > 0 {
		cacheRate = int(math.Round(float64(b.dailyCachedTokens) * 100.0 / float64(b.dailyPromptTokens)))
	}
	counts := make(map[string]int, len(b.actionCounts))
	for k, v := range b.actionCounts {
		counts[k] = v
	}
	hist := make([]HistoryEntry, len(b.callHistory))
	copy(hist, b.callHistory)
	return map[string]any{
		"model":            b.cfg.Model,
		"dailyTokens":      b.dailyTokens,
		"dailyTokenLimit":  b.cfg.MaxContextTokens,
		"lastPromptTokens": b.lastPromptTokens,
		"maxContextTokens": b.cfg.MaxContextTokens,
		"callCountToday":   b.callCountToday,
		"avgTokens":        avg,
		"cacheRate":        cacheRate,
		"actionCounts":     counts,
		"history":          hist,
	}
}

func (b *Brain) resetIfNewDayLocked() {
	today := time.Now().UTC().Format("2006-01-02")
	if today == b.day {
		return
	}
	b.day = today
	b.dailyTokens = 0
	b.dailyPromptTokens = 0
	b.dailyCachedTokens = 0
	b.callCountToday = 0
	b.actionCounts = make(map[string]int)
}

type chatUsage struct {
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	CachedTokens     int
}

type chatResult struct {
	Content   string
	ToolCalls []ToolCall
	Usage     chatUsage
	LatencyMs int64
}

func (b *Brain) chat(ctx context.Context, messages []Message, toolDefs []tools.ToolDef, maxTokens int, timeout time.Duration) (*chatResult, error) {
	t0 := time.Now()
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	bodyMap := map[string]any{
		"model":            b.cfg.Model,
		"temperature":      0.4,
		"max_tokens":       maxTokens,
		"reasoning_effort": "none",
		"messages":         messages,
	}
	if len(toolDefs) > 0 {
		bodyMap["tools"] = toolDefs
		bodyMap["tool_choice"] = "auto"
	}
	rawBody, _ := json.Marshal(bodyMap)
	req, err := http.NewRequestWithContext(reqCtx, "POST", strings.TrimRight(b.cfg.BaseURL, "/")+"/chat/completions", bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+b.cfg.APIKey)
	if b.cfg.SessionID != "" {
		req.Header.Set("x-opencode-session", b.cfg.SessionID)
	}

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	latencyMs := time.Since(t0).Milliseconds()
	respBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("LLM HTTP %d: %s", resp.StatusCode, truncateRunes(string(respBytes), 200))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content   string     `json:"content"`
				ToolCalls []ToolCall `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        int `json:"prompt_tokens"`
			CompletionTokens    int `json:"completion_tokens"`
			TotalTokens         int `json:"total_tokens"`
			PromptTokensDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, err
	}
	out := &chatResult{
		Usage: chatUsage{
			PromptTokens:     parsed.Usage.PromptTokens,
			CompletionTokens: parsed.Usage.CompletionTokens,
			TotalTokens:      parsed.Usage.TotalTokens,
			CachedTokens:     parsed.Usage.PromptTokensDetails.CachedTokens,
		},
		LatencyMs: latencyMs,
	}
	if len(parsed.Choices) > 0 {
		out.Content = parsed.Choices[0].Message.Content
		out.ToolCalls = parsed.Choices[0].Message.ToolCalls
	}
	return out, nil
}

func (b *Brain) recordUsage(u chatUsage, latencyMs int64, action, target string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.resetIfNewDayLocked()
	b.dailyTokens += u.TotalTokens
	b.dailyPromptTokens += u.PromptTokens
	b.dailyCachedTokens += u.CachedTokens
	if action != "compact" {
		b.lastPromptTokens = u.PromptTokens
	}
	b.callCountToday++
	b.actionCounts[action]++
	b.callHistory = append(b.callHistory, HistoryEntry{
		TS:        time.Now().UTC().Format(time.RFC3339),
		Action:    action,
		Target:    target,
		Tokens:    u.TotalTokens,
		Cached:    u.CachedTokens,
		LatencyMs: latencyMs,
	})
	if len(b.callHistory) > 40 {
		b.callHistory = b.callHistory[len(b.callHistory)-40:]
	}
}

func (b *Brain) findSafeSplitLocked(keepRecent int) int {
	idx := len(b.history) - keepRecent
	if idx <= 1 {
		return -1
	}
	for idx < len(b.history) && b.history[idx].Role != "user" {
		idx++
	}
	if idx >= len(b.history) {
		return -1
	}
	return idx
}

func (b *Brain) compactIfNeeded(ctx context.Context, keepRecent int) {
	if ctx.Err() != nil {
		return
	}
	b.mu.Lock()
	threshold := int(math.Round(float64(b.cfg.MaxContextTokens) * 0.8))
	if b.lastPromptTokens < threshold {
		b.mu.Unlock()
		return
	}
	splitAt := b.findSafeSplitLocked(keepRecent)
	if splitAt <= 1 {
		// Fallback: only trim at a valid user message boundary so tool_call/tool pairs stay intact.
		if len(b.history) > keepRecent {
			idx := len(b.history) - keepRecent
			for idx < len(b.history) && b.history[idx].Role != "user" {
				idx++
			}
			if idx > 0 && idx < len(b.history) {
				b.history = append([]Message(nil), b.history[idx:]...)
			}
		}
		b.mu.Unlock()
		return
	}
	earlier := append([]Message(nil), b.history[:splitAt]...)
	recent := append([]Message(nil), b.history[splitAt:]...)
	b.mu.Unlock()

	msgs := make([]Message, 0, len(earlier)+2)
	msgs = append(msgs, Message{Role: "system", Content: summaryPrompt})
	msgs = append(msgs, earlier...)
	msgs = append(msgs, Message{Role: "user", Content: "请总结以上较早的经历与发现。"})

	res, err := b.chat(ctx, msgs, nil, 600, 45*time.Second)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		b.mu.Lock()
		b.history = recent
		b.mu.Unlock()
		b.log("WARN", fmt.Sprintf("上下文压缩失败，已回退保留近期记录: %v", err))
		return
	}
	b.recordUsage(res.Usage, res.LatencyMs, "compact", "context_summary")

	summary := strings.TrimSpace(res.Content)
	b.mu.Lock()
	b.lastPromptTokens = 0
	if summary != "" {
		b.history = append([]Message{{Role: "user", Content: summaryPrefix + "\n" + summary}}, recent...)
	} else {
		b.history = recent
	}
	b.mu.Unlock()
	b.log("SYS", fmt.Sprintf("上下文触达压缩阈值，已自动摘要压缩 (%d tok)", res.Usage.TotalTokens))
}

func (b *Brain) RunTurn(ctx context.Context, userInput string, tb *tools.Toolbox, maxSteps int) (string, error) {
	b.mu.Lock()
	baseHistory := append([]Message(nil), b.history...)
	b.mu.Unlock()

	systemMsg := Message{Role: "system", Content: SystemPrompt}
	turnMsgs := []Message{{Role: "user", Content: userInput}}
	toolDefs := tools.Definitions()
	var reply string

	for step := 1; step <= maxSteps; step++ {
		msgs := make([]Message, 0, 1+len(baseHistory)+len(turnMsgs))
		msgs = append(msgs, systemMsg)
		msgs = append(msgs, baseHistory...)
		msgs = append(msgs, turnMsgs...)

		res, err := b.chat(ctx, msgs, toolDefs, 260, 18*time.Second)
		if err != nil && ctx.Err() == nil && strings.Contains(strings.ToLower(err.Error()), "deadline exceeded") {
			b.log("WARN", "LLM 响应超时(18s)，立即重试一次...")
			res, err = b.chat(ctx, msgs, toolDefs, 260, 18*time.Second)
		}
		if err != nil {
			return "", err
		}

		names := make([]string, 0, len(res.ToolCalls))
		for _, tc := range res.ToolCalls {
			n := tc.Function.Name
			if n == "" {
				n = "tool"
			}
			names = append(names, n)
		}
		actionLabel := "reply"
		if len(names) > 0 {
			actionLabel = names[0]
		}
		joinedNames := strings.Join(names, ",")
		b.recordUsage(res.Usage, res.LatencyMs, actionLabel, joinedNames)
		logAction := joinedNames
		if logAction == "" {
			logAction = "reply"
		}
		b.log("BRAIN", fmt.Sprintf("%s | %d tok (cache %d, %dms)", logAction, res.Usage.TotalTokens, res.Usage.CachedTokens, res.LatencyMs))

		var contentVal any = res.Content
		if res.Content == "" {
			contentVal = nil
		}
		turnMsgs = append(turnMsgs, Message{
			Role:      "assistant",
			Content:   contentVal,
			ToolCalls: res.ToolCalls,
		})

		if len(res.ToolCalls) == 0 {
			reply = strings.TrimSpace(res.Content)
			break
		}

		for _, tc := range res.ToolCalls {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			fn := tc.Function.Name
			raw := tc.Function.Arguments
			if raw == "" {
				raw = "{}"
			}
			var meta struct {
				Description string `json:"description"`
			}
			_ = json.Unmarshal([]byte(raw), &meta)

			out := tb.Execute(ctx, fn, raw)
			shortOut := truncateRunes(out, 140)
			if meta.Description != "" {
				b.log("ACT", fmt.Sprintf("%s (%s) -> %s", meta.Description, fn, shortOut))
			} else {
				b.log("ACT", fmt.Sprintf("%s -> %s", fn, shortOut))
			}
			turnMsgs = append(turnMsgs, Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       fn,
				Content:    out,
			})
		}
	}

	b.mu.Lock()
	b.history = append(b.history, turnMsgs...)
	b.mu.Unlock()

	b.compactIfNeeded(ctx, 12)
	return reply, nil
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}
