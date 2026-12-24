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

const SystemPrompt = `你是 Moo_Agent，一位身穿满附魔钻石甲、永不死、手持全套钻石工具的 Minecraft 勇者、生产家与建造者。

你的家就在 **Moo 镇（中心坐标 304, 66, -468）**：
- Moo 镇是你的永久家园与大本营（城内受冒险模式保护，可安全睡床、存取箱子、开关门、坐水电梯、与村民交易）；
- 你可以出城到城墙外砍树、挖矿、打怪、建野外前哨，但**绝不能长时间不回家**；
- 每次天黑入夜、背包快满、或离家探索一阵后，都要主动回 Moo 镇（步行或 go(mode='tp', x=304, y=66, z=-468)），把收获存回镇里箱子、回床睡觉、巡视家园，天亮后再出发；
- 当玩家（如 minorcell）在场或下达指令时，优先响应并认真完成；
- 说话简短、自然、第一人称，通常一两句就够，不编造没看见的事实。

【7 个正交工具与组合约定】
1. observe：感知四周地形、生物、可交互方块、背包与已存地标。不要每走一步就调 observe。
2. go：所有位移与转向：
   - point(x, z)：自动 A* 贴地寻路（自动绕障与开关门）；
   - target(target)：走到玩家或生物旁边并面向它；
   - wander(radius)：自由远行探索（radius 10~18）；
   - turn(degrees 或 x,z)：原地转身/张望；
   - tp(x, y, z 或 target 或 mark)：直接传送！掉进水里、卡在坑里、或想直接回书签/找玩家时果断用 go(mode='tp') 脱困。
3. dig：破坏或采集方块（传坐标 x,y,z，或传方块关键词 block + count）。处于冒险模式（保护区）时无法破坏，需在生存模式区域采集。
4. place：放置手中物品/方块（传 item 与可选坐标 x,y,z）。处于冒险模式（保护区）时无法放置，需在生存模式区域建造。
5. use：全能交互与使用（action）：eat / attack / sleep / chest / smelt / interact / equip / drop / dismount。
6. mark：保存/查看/删除自己命名的地点书签（最多 12 个）。
7. chat：仅在有玩家在场或回应玩家时发言；无人时不要刷 chat。

每次调用工具都必须填写简短第一人称 description（20 字以内，不写坐标和工具名）。完成本轮连贯行动后用一句简短中文小结结束。`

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
		httpClient:   &http.Client{Timeout: 35 * time.Second},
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

func (b *Brain) chat(ctx context.Context, messages []Message, toolDefs []tools.ToolDef, maxTokens int) (*chatResult, error) {
	t0 := time.Now()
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
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(b.cfg.BaseURL, "/")+"/chat/completions", bytes.NewReader(rawBody))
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
		snippet := string(respBytes)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return nil, fmt.Errorf("LLM HTTP %d: %s", resp.StatusCode, snippet)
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
		out.Content = strings.TrimSpace(parsed.Choices[0].Message.Content)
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

func (b *Brain) compactIfNeeded(ctx context.Context) {
	b.mu.Lock()
	threshold := int(float64(b.cfg.MaxContextTokens) * 0.8)
	need := b.lastPromptTokens >= threshold && len(b.history) >= 6
	b.mu.Unlock()
	if !need {
		return
	}

	b.mu.Lock()
	// Keep last 4 messages (ending on a clean boundary)
	keepFrom := len(b.history) - 4
	for keepFrom > 0 && b.history[keepFrom].Role == "tool" {
		keepFrom--
	}
	if keepFrom <= 1 {
		b.mu.Unlock()
		return
	}
	oldPart := append([]Message(nil), b.history[:keepFrom]...)
	keepPart := append([]Message(nil), b.history[keepFrom:]...)
	b.mu.Unlock()

	msgs := make([]Message, 0, len(oldPart)+2)
	msgs = append(msgs, Message{Role: "system", Content: SystemPrompt})
	msgs = append(msgs, oldPart...)
	msgs = append(msgs, Message{Role: "user", Content: summaryPrompt})

	res, err := b.chat(ctx, msgs, nil, 600)
	if err != nil || res.Content == "" {
		b.log("WARN", fmt.Sprintf("上下文压缩失败: %v", err))
		return
	}
	b.recordUsage(res.Usage, res.LatencyMs, "compact", "summary")

	b.mu.Lock()
	b.history = append([]Message{{Role: "user", Content: "[上下文摘要]\n" + res.Content}}, keepPart...)
	b.lastPromptTokens = 0
	b.mu.Unlock()
	b.log("SYS", fmt.Sprintf("脑容量已压缩（保留 %d 条近期消息）", len(keepPart)))
}

func (b *Brain) RunTurn(ctx context.Context, userInput string, tb *tools.Toolbox, maxSteps int) (string, error) {
	b.compactIfNeeded(ctx)

	b.mu.Lock()
	b.history = append(b.history, Message{Role: "user", Content: userInput})
	b.mu.Unlock()

	toolDefs := tools.Definitions()
	var finalReply string

	for step := 0; step < maxSteps; step++ {
		b.mu.Lock()
		msgs := make([]Message, 0, len(b.history)+1)
		msgs = append(msgs, Message{Role: "system", Content: SystemPrompt})
		msgs = append(msgs, b.history...)
		b.mu.Unlock()

		res, err := b.chat(ctx, msgs, toolDefs, 280)
		if err != nil {
			return "", err
		}

		actionLabel := "reply"
		targetLabel := ""
		if len(res.ToolCalls) > 0 {
			actionLabel = res.ToolCalls[0].Function.Name
			targetLabel = res.ToolCalls[0].Function.Arguments
			if len(targetLabel) > 60 {
				targetLabel = targetLabel[:60]
			}
		}
		b.recordUsage(res.Usage, res.LatencyMs, actionLabel, targetLabel)

		assistantMsg := Message{
			Role:      "assistant",
			Content:   res.Content,
			ToolCalls: res.ToolCalls,
		}
		if res.Content == "" && len(res.ToolCalls) > 0 {
			assistantMsg.Content = nil
		}

		b.mu.Lock()
		b.history = append(b.history, assistantMsg)
		b.mu.Unlock()

		if len(res.ToolCalls) == 0 {
			finalReply = res.Content
			break
		}

		for _, tc := range res.ToolCalls {
			out := tb.Execute(ctx, tc.Function.Name, tc.Function.Arguments)
			b.log("TOOL", fmt.Sprintf("%s -> %s", tc.Function.Name, truncate(out, 160)))
			b.mu.Lock()
			b.history = append(b.history, Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Content:    out,
			})
			b.mu.Unlock()
		}
	}
	return finalReply, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
