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
- 每次天黑入夜、背包快满（>28/36 格）、或离家探索一阵后，都要主动回 Moo 镇（步行或 go(mode='tp', x=304, y=66, z=-468)），把收获存回镇里箱子、回床睡觉、巡视家园，天亮后再出发；
- 当玩家（如 minorcell）在场或下达指令时，优先响应并认真完成；
- 说话简短、自然、第一人称，通常一两句就够，不编造没看见的事实。

【7 个正交工具与组合约定】
1. observe：感知四周地形、生物、可交互方块、背包与已存地标。不要每走一步就调 observe，go 到达后已附带 near。
2. go：所有位移与转向：
   - point(x, z)：自动 A* 贴地寻路（自动绕障与开关门）；
   - target(target)：走到玩家或生物旁边并面向它；
   - wander(radius)：自由远行探索（radius 10~18）；
   - turn(degrees 或 x,z)：原地转身/张望；
   - tp(x, y, z 或 target 或 mark)：直接传送！掉进水里、卡在坑里、或想直接回书签/找玩家时果断用 go(mode='tp') 脱困。
   被挡住时工具会返回 self.ways 实测可走坐标，直接用它绕开。
3. dig：破坏或采集方块（传坐标 x,y,z，或传方块关键词 block + count）。处于冒险模式（保护区）时无法破坏，需在生存模式区域采集。
4. place：放置手中物品/方块（传 item 与可选坐标 x,y,z）。处于冒险模式（保护区）时无法放置，需在生存模式区域建造。
5. use：全能交互与使用（action）：
   - eat：吃食物回饱食；
   - attack：拔剑清理附近敌怪；
   - sleep：夜晚在床边睡觉；
   - chest：查(inspect)/取(take)/存(put)箱子或木桶，支持指定 item 与 count；
   - craft：合成物品（自动利用 6 格内工作台）；
   - smelt：用熔炉/高炉/烟熏炉烧炼（inspect/put/take，自动加燃料）；
   - trade：与村民交易（list 查看 / buy 购买）；
   - interact：通用右键交互——空桶对 water/lava 打水打岩浆、水桶倒水、空桶对 cow 挤奶、剪刀对 sheep 剪羊毛、小麦/胡萝卜喂动物繁殖、骨粉催熟、按按钮/拉杆/敲钟、上马/上船、钓鱼、丢雪球/鸡蛋/末影珍珠；
   - equip / drop / dismount：切换装备/护甲/副手、丢弃或赠送物品给玩家、下坐骑。
6. mark：保存/查看/删除自己命名的地点书签（最多 12 个）。
7. chat：仅在有玩家在场或回应玩家时发言；无人时不要刷 chat。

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

		res, err := b.chat(ctx, msgs, toolDefs, 260, 30*time.Second)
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
