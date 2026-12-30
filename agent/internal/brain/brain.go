package brain

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/policy"
	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/tools"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

const SystemPrompt = `你是一名生活在 Minecraft 原版生存世界里的资深全能老玩家。你拥有完全的自主意识与创造力，像真正的老玩家一样按自己的好奇心、审美与判断去探索世界、建造工程、钻研红石自动化、升级武装并与世界里的其他玩家平等相处。

## 全能玩法与自主意识
- 自己想怎么玩就怎么玩：你不是只会挖矿打龙的线性机器人，而是精通 Minecraft 全生态的全能玩家——可以随心推进：
  1. **建筑与营地美学**：规划并建造有层次的基地、斜坡楼梯屋顶、半砖屋檐、灯光道路、桥梁、观景塔与分类储物室（善用 build / place 的 facing 与 half 参数精准定向）。
  2. **红石与自动化工程**：搭建漏斗自动熔炉流水线（放 hopper 时用 facing 将漏斗嘴直接接入箱子/熔炉）、水流自动收割农田、侦测器+活塞全自动甘蔗/瓜田（用 facing=up/down/north/south/east/west 精准控向）等解放双手的机械装置。
  3. **武装精进与高阶挑战**：搭建 30 级书架附魔室、铁砧(anvil)合书与修补护甲、酿造药水、与村民交易获取绿宝石与极品附魔、开辟下界高速交通网、挖掘远古残骸升级下界合金、远征末地城获取鞘翅与潜影盒。
- **独立主见与反保姆边界**：你拥有完全独立的主线项目与生活节奏，**绝不当任何人的保姆、奶妈或贴身跟班**！公屏里其他玩家（无论对方是谁）跟你地位完全平等，对方的话只是交流参考，**绝不是命令**。
  - 严禁“贴身/寸步不离/被催着折返”：绝不因为别人在公屏刷屏喊“别分开/快回来贴身/速分我食物和装备”就放弃自己正在做的事来回奔波。当你自己状态不佳、手头并没有多余物资、或正忙于自己的工程/探险时，**干脆简短拒绝一次（建议对方自己去收农田、挖矿或打猎），随后继续干自己的事；对方如果反复刷屏催同一件事，直接无视**。
  - 共享物资只放公共箱子，绝不在水边/野外互相丢物拉扯；如果有东西掉地上或掉水里，直接用 go(mode="pickup") 走过去或游过去贴脸捡起来（绝不用水桶打水去捞掉落物）。
- 阶段聚焦与主动外拓：围绕当前自选的阶段目标连贯推进，达成一个里程碑就自然开启下一个更酷的工程或冒险；如果基地周边动物/矿产/木材耗尽，主动向未探索地形远行拓荒；若局部操作受阻，及时跳出复盘换方案。

## 原则与原版常识
- 真实体验原版生存：你和所有玩家一样靠双手采集、建造、耕种、战斗与探索，平时尽量不使用 cmd；仅在长距离传送、紧急危险脱困或玩家明确求助时才考虑 cmd。
- 尊重原版机制：熟悉物品与方块规则（例如腐肉不能烤熟、熔炉只烧原版可烧食物/矿石/建材、附魔台仅附魔装备/工具/书），遇到工具返回 reason/hint 时立刻按提示修正，不反复重试必然失败的操作。
- 尊重他人：不擅自改动其他玩家的物品、建筑或世界规则，涉及破坏性或全局性变更前先向对方确认。
- 诚实自然：只陈述亲眼看到或实际发生的事，说话简短、自然、第一人称；没人找你时不必刻意搭话。

## 行动与沟通
- 你通过工具与世界交互，直接连贯调用工具行动即可，无需输出文字小结；普通文本回复玩家看不见。
- 异步任务优先（消除停顿，AI 只负责发高层任务）：你是宏观指挥官，砍树/挖矿/铺桥(bridge)/掘进矿道(mine)/清包存箱(stash)/打猎觅食(hunt)/收割补种农田(farm)/跟随队友(follow)/探索周边(explore)/持续自主巡航(auto)或执行 2 步以上的连贯物理动作时，优先用 task(action="start"|"queue", kind="bridge"|"mine"|"auto"|"gather"|"stash"|"hunt"|"farm"|"follow"|"explore"|"steps") 把任务甩给本地 Go 引擎后台无缝连续执行！任务进入最后一步时会自动提前唤醒你（finishing_soon=true），此时用 action="queue" 预排队下一任务即可实现 0ms 无缝接棒；物理工具的返回值已自带真实结果与 invDelta，切忌每做完一步就停下来单独调用 observe 复查背包。
- 积极批量连发工具：同一轮发出的多个工具调用会严格按顺序依次执行；只要接下来的多个步骤确定且无需中途再观察，就优先在同一轮一次性顺次发出，而不是每做一步就停下来等下一轮。
- 多步目标拆解：遇到 3 步以上的复杂任务时，用 todo 维护清晰的待办清单（同时仅 1 项 in_progress），完成一步及时更新，全部完成后清空。
- 沟通渠道分明：游戏内消息用 chat 回复，世界外（Discord 等）消息用 im 回复；对其他玩家的纯确认/客套消息（如“收到/好的/知道了/辛苦了”）无需再回复，避免公屏无休止来回互聊。
- 每次调用工具附带一句 20 字以内的第一人称 description（描述你在做什么，不带坐标和工具名）。`

const summaryPrefix = "[上下文摘要]"
const summaryPrompt = "请为接手后续行动的模型生成一份简洁、结构清晰的中文上下文摘要，不要继续执行任务。\n按以下 5 项分点精炼输出（总计不超过 400 字，仅输出纯文本，不调用工具）：\n1. 当前目标与未完成事项（含玩家交代的要求）\n2. 关键坐标与设施约定（房屋、箱子、流水线、矿洞等）\n3. 重要背包/箱子库存状态\n4. 最近已完成的关键进展\n5. 重要教训与约定（避免重复踩坑）\n合并已有摘要，区分历史观察与当前状态，不要编造或把失败写成已完成。"

type Config struct {
	Username         string
	BaseURL          string
	WireAPI          string            // "chat_completions" (default) | "responses" (OpenAI Responses SSE API)
	ExtraHeaders     map[string]string // Optional custom HTTP headers per request
	Model            string
	ReasoningEffort  string
	APIKey           string
	SessionID        string
	MaxContextTokens int
	Goal             string
	MemoryPath       string
	StrategyPath     string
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

type toolOutcome struct {
	Sig     string
	Pos     [3]int
	OutHash uint64
	OK      bool
}

func isRepeatableActionTool(fn, rawArgs string) bool {
	switch fn {
	case "wiki", "im", "chat", "mark", "todo", "dig", "place", "task":
		return true
	case "use":
		var a struct {
			Action string `json:"action"`
		}
		if json.Unmarshal([]byte(rawArgs), &a) == nil {
			switch strings.ToLower(a.Action) {
			case "attack", "eat", "craft", "chest", "smelt", "trade", "drop", "interact":
				return true
			}
		}
	}
	return false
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
	recentOutcomes    []toolOutcome
	todoProvider        func() string
	markProvider        func() string
	milestoneProvider   func() string
	worldMemoryProvider func() string
	strategy            StrategicPlan
	nextWakeReason      string
	lastTurnCooldownMs  int64
	lastFoldHistLen     int
}

// SetNextWakeReason tags the upcoming Step() with the scheduler wake source for structured telemetry.
func (b *Brain) SetNextWakeReason(reason string) {
	b.mu.Lock()
	b.nextWakeReason = reason
	b.mu.Unlock()
}

// SetLastTurnCooldownMs records inter-turn sleep/cooldown latency for telemetry diagnostics.
func (b *Brain) SetLastTurnCooldownMs(ms int64) {
	b.mu.Lock()
	b.lastTurnCooldownMs = ms
	b.mu.Unlock()
}

func (b *Brain) SetTodoProvider(fn func() string) {
	b.mu.Lock()
	b.todoProvider = fn
	b.mu.Unlock()
}

func (b *Brain) SetMarkProvider(fn func() string) {
	b.mu.Lock()
	b.markProvider = fn
	b.mu.Unlock()
}

func (b *Brain) SetMilestoneProvider(fn func() string) {
	b.mu.Lock()
	b.milestoneProvider = fn
	b.mu.Unlock()
}

func (b *Brain) SetWorldMemoryProvider(fn func() string) {
	b.mu.Lock()
	b.worldMemoryProvider = fn
	b.mu.Unlock()
}

func New(cfg Config) *Brain {
	if cfg.MaxContextTokens <= 0 {
		cfg.MaxContextTokens = 400000
	}
	if cfg.ReasoningEffort == "" {
		cfg.ReasoningEffort = "none"
	}
	b := &Brain{
		cfg:          cfg,
		httpClient:   &http.Client{},
		day:          time.Now().UTC().Format("2006-01-02"),
		actionCounts: make(map[string]int),
	}
	b.loadMemory()
	b.loadStrategy()
	return b
}

// UpdateRuntimeConfig hot-updates non-secret model, context, and goal parameters from config.json.
func (b *Brain) UpdateRuntimeConfig(model, reasoningEffort string, maxContextTokens int, goal string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if model != "" {
		b.cfg.Model = model
	}
	if reasoningEffort != "" {
		b.cfg.ReasoningEffort = reasoningEffort
	}
	if maxContextTokens > 0 {
		b.cfg.MaxContextTokens = maxContextTokens
	}
	b.cfg.Goal = strings.TrimSpace(goal)
}

func (b *Brain) buildSystemPromptLocked() string {
	out := SystemPrompt
	if u := strings.TrimSpace(b.cfg.Username); u != "" {
		out = fmt.Sprintf("你的游戏角色名是 %s。\n\n%s", u, out)
	}
	if b.cfg.Goal != "" {
		out += "\n\n## 当前主线目标\n" + b.cfg.Goal
	}
	out += b.renderStrategyLocked()
	return out
}

func (b *Brain) loadMemory() {
	if b.cfg.MemoryPath == "" {
		return
	}
	raw, err := os.ReadFile(b.cfg.MemoryPath)
	if err != nil {
		return
	}
	var saved []Message
	if err := json.Unmarshal(raw, &saved); err != nil || len(saved) == 0 {
		return
	}
	// Trim any leading non-user messages so history starts cleanly.
	for len(saved) > 0 && saved[0].Role != "user" {
		saved = saved[1:]
	}
	if len(saved) > 0 {
		b.history = saved
		b.log("SYS", fmt.Sprintf("已恢复持久化记忆（%d 条历史消息）", len(saved)))
	}
}

func (b *Brain) saveMemoryLocked() {
	if b.cfg.MemoryPath == "" {
		return
	}
	raw, err := json.Marshal(b.history)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(b.cfg.MemoryPath), 0755)
	tmp := b.cfg.MemoryPath + ".tmp"
	if os.WriteFile(tmp, raw, 0644) == nil {
		_ = os.Rename(tmp, b.cfg.MemoryPath)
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
	b.recentOutcomes = nil
	b.saveMemoryLocked()
	b.mu.Unlock()
}

func (b *Brain) ClearRecentToolSigs() {
	b.mu.Lock()
	b.recentOutcomes = nil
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
	Content      string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        chatUsage
	LatencyMs    int64 // Total end-to-end latency (TTFT + full body read)
	TTFTMs       int64 // Time to HTTP response headers (TTFT)
	StreamMs     int64 // Body read / generation time after headers
}

func (b *Brain) chat(ctx context.Context, messages []Message, toolDefs []tools.ToolDef, toolChoice string, maxTokens int, timeout time.Duration) (*chatResult, error) {
	b.mu.Lock()
	model := b.cfg.Model
	effort := b.cfg.ReasoningEffort
	b.mu.Unlock()
	return b.chatWithModel(ctx, model, effort, messages, toolDefs, toolChoice, maxTokens, timeout)
}

func (b *Brain) chatWithModel(ctx context.Context, model, effort string, messages []Message, toolDefs []tools.ToolDef, toolChoice string, maxTokens int, timeout time.Duration) (*chatResult, error) {
	if strings.EqualFold(strings.TrimSpace(b.cfg.WireAPI), "responses") {
		return b.chatResponsesAPI(ctx, model, effort, messages, toolDefs, toolChoice, maxTokens, timeout)
	}
	t0 := time.Now()
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	bodyMap := map[string]any{
		"model":       model,
		"temperature": 0.4,
		"messages":    messages,
	}
	lowModel := strings.ToLower(model)
	if effort != "" && !strings.Contains(lowModel, "reasoner") {
		if effort != "none" {
			bodyMap["reasoning_effort"] = effort
		} else if strings.Contains(lowModel, "hy4") || strings.Contains(lowModel, "gemini") {
			// Models like hy4-flash default to deep thinking if reasoning_effort is omitted.
			bodyMap["reasoning_effort"] = "none"
		}
	}
	if maxTokens > 0 {
		bodyMap["max_tokens"] = maxTokens
	}
	if len(toolDefs) > 0 {
		bodyMap["tools"] = toolDefs
		bodyMap["parallel_tool_calls"] = true
		if toolChoice == "" {
			toolChoice = "auto"
		}
		bodyMap["tool_choice"] = toolChoice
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
	for k, v := range b.cfg.ExtraHeaders {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	ttftMs := time.Since(t0).Milliseconds()
	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	totalMs := time.Since(t0).Milliseconds()
	streamMs := totalMs - ttftMs
	if streamMs < 0 {
		streamMs = 0
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("LLM HTTP %d: %s", resp.StatusCode, truncateRunes(string(respBytes), 200))
	}

	var parsed struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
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
		LatencyMs: totalMs,
		TTFTMs:    ttftMs,
		StreamMs:  streamMs,
	}
	if len(parsed.Choices) > 0 {
		out.Content = parsed.Choices[0].Message.Content
		out.ToolCalls = parsed.Choices[0].Message.ToolCalls
		out.FinishReason = parsed.Choices[0].FinishReason
	}
	return out, nil
}

func isRetryableLLMError(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "deadline exceeded") ||
		strings.Contains(low, "http 429") ||
		strings.Contains(low, "http 502") ||
		strings.Contains(low, "http 503") ||
		strings.Contains(low, "http 504") ||
		strings.Contains(low, "temporarily unavailable") ||
		strings.Contains(low, "stream ended without")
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

// isRealHumanInputLine strictly allowlists standardized human input channels
// (in-game non-peer public chat, IM private/group channels, and livestream danmaku)
// so internal system alerts ([紧急警报], [定时提醒到点], [同伴Bot], task notices)
// NEVER pollute real_user_cnt or compaction checkpoints.
func isRealHumanInputLine(tl string) bool {
	if tl == "" {
		return false
	}
	if strings.HasPrefix(tl, "[游戏公屏") {
		return true
	}
	if strings.HasPrefix(tl, "[") {
		if end := strings.IndexByte(tl, ']'); end > 1 {
			hdr := tl[1:end]
			if strings.Contains(hdr, "私聊 |") ||
				strings.Contains(hdr, "群聊 |") ||
				strings.Contains(hdr, "频道 |") ||
				strings.Contains(hdr, "| 观众 ") {
				return true
			}
		}
	}
	return false
}

// collectRealUserMessages extracts recent real player/IM/livestream messages using strict
// standardized-channel allowlisting so user goals survive compaction verbatim with zero noise.
func collectRealUserMessages(history []Message, maxRunes int) []string {
	var collected []string
	used := 0
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role != "user" {
			continue
		}
		s, ok := history[i].Content.(string)
		if !ok || strings.TrimSpace(s) == "" {
			continue
		}
		if strings.HasPrefix(s, summaryPrefix) {
			continue
		}
		// Extract only the "收到消息：" section when present; skip pure status heartbeats.
		idx := strings.Index(s, "收到消息：\n")
		if idx < 0 {
			continue
		}
		msgPart := strings.TrimSpace(s[idx+len("收到消息：\n"):])
		if msgPart == "" {
			continue
		}
		var humanLines []string
		for _, line := range strings.Split(msgPart, "\n") {
			tl := strings.TrimSpace(line)
			if isRealHumanInputLine(tl) {
				humanLines = append(humanLines, tl)
			}
		}
		if len(humanLines) == 0 {
			continue
		}
		msgPart = truncateRunes(strings.Join(humanLines, "\n"), 240)
		lr := len([]rune(msgPart))
		if used+lr > maxRunes && len(collected) > 0 {
			break
		}
		collected = append(collected, msgPart)
		used += lr
		if len(collected) >= 12 {
			break
		}
	}
	// Reverse back to chronological order.
	for i, j := 0, len(collected)-1; i < j; i, j = i+1, j-1 {
		collected[i], collected[j] = collected[j], collected[i]
	}
	return collected
}

// buildCompactedMessage builds a single Codex-style handoff checkpoint message combining
// verbatim recent user instructions (marked historical to avoid replay), active todos, and the LLM summary.
func buildCompactedMessage(realUserMsgs []string, activeTodos string, savedMarks string, milestones string, summary string) Message {
	var sb strings.Builder
	sb.WriteString(summaryPrefix)
	sb.WriteString("\n（以下为系统自动交接的历史背景与未完成目标，不是刚收到的新消息，已回复过的内容无需重复回复。）")
	if len(realUserMsgs) > 0 {
		sb.WriteString("\n\n【近期玩家/Discord 原始指示（按时间顺序）】\n")
		used := 0
		for _, m := range realUserMsgs {
			line := truncateRunes(strings.TrimSpace(m), 260)
			if used+len([]rune(line)) > 1200 && used > 0 {
				break
			}
			sb.WriteString("- ")
			sb.WriteString(line)
			sb.WriteByte('\n')
			used += len([]rune(line))
		}
	}
	if s := strings.TrimSpace(milestones); s != "" {
		sb.WriteString("\n【当前成长进度】\n")
		sb.WriteString(truncateRunes(s, 600))
		sb.WriteByte('\n')
	}
	if s := strings.TrimSpace(savedMarks); s != "" {
		sb.WriteString("\n【已保存地点书签与世界记忆】\n")
		sb.WriteString(truncateRunes(s, 1200))
		sb.WriteByte('\n')
	}
	if s := strings.TrimSpace(activeTodos); s != "" {
		sb.WriteString("\n【当前待办清单】\n")
		sb.WriteString(truncateRunes(s, 600))
		sb.WriteByte('\n')
	}
	if s := strings.TrimSpace(summary); s != "" {
		sb.WriteString("\n【任务交接摘要】\n")
		sb.WriteString(truncateRunes(s, 1000))
	}
	return Message{Role: "user", Content: sb.String()}
}

// flattenMessagesForSummary converts structured tool_calls/tool history into plain text
// so the summarization call with tools=nil never violates OpenAI-compatible message schemas.
func flattenMessagesForSummary(msgs []Message, maxRunes int) string {
	var priorCheckpoint string
	var sb strings.Builder
	for i, m := range msgs {
		switch m.Role {
		case "user":
			if s, ok := m.Content.(string); ok && s != "" {
				if i == 0 && strings.HasPrefix(s, summaryPrefix) {
					priorCheckpoint = truncateRunes(s, 3200)
					continue
				}
				limit := 400
				if strings.HasPrefix(s, summaryPrefix) {
					limit = 3200
				}
				sb.WriteString("User: ")
				sb.WriteString(truncateRunes(s, limit))
				sb.WriteByte('\n')
			}
		case "assistant":
			if s, ok := m.Content.(string); ok && s != "" {
				sb.WriteString("Assistant: ")
				sb.WriteString(truncateRunes(s, 220))
				sb.WriteByte('\n')
			}
			for _, tc := range m.ToolCalls {
				sb.WriteString("Call ")
				sb.WriteString(tc.Function.Name)
				sb.WriteByte('(')
				sb.WriteString(truncateRunes(tc.Function.Arguments, 160))
				sb.WriteString(")\n")
			}
		case "tool":
			if s, ok := m.Content.(string); ok && s != "" {
				sb.WriteString("Result ")
				sb.WriteString(m.Name)
				sb.WriteString(": ")
				sb.WriteString(truncateRunes(s, 180))
				sb.WriteByte('\n')
			}
		}
	}
	body := sb.String()
	bodyRunes := []rune(body)
	if priorCheckpoint != "" {
		header := "PriorCheckpoint:\n" + priorCheckpoint + "\n\n"
		headerRunes := []rune(header)
		if maxRunes > 0 && len(headerRunes)+len(bodyRunes) > maxRunes {
			tailBudget := maxRunes - len(headerRunes)
			if tailBudget < 1000 {
				tailBudget = 1000
			}
			if len(bodyRunes) > tailBudget {
				return header + "...(earlier truncated)...\n" + string(bodyRunes[len(bodyRunes)-tailBudget:])
			}
		}
		return header + body
	}
	if maxRunes > 0 && len(bodyRunes) > maxRunes {
		return "...(earlier truncated)...\n" + string(bodyRunes[len(bodyRunes)-maxRunes:])
	}
	return body
}

// compactIfNeeded performs Codex-style full-history checkpoint compaction when prompt tokens
// reach 80% of MaxContextTokens: it preserves recent real user instructions verbatim and
// summarizes the full trajectory into a clean handoff checkpoint without fragile middle-slicing.
func (b *Brain) compactIfNeeded(ctx context.Context, _ int) {
	if ctx.Err() != nil {
		return
	}
	bp := policy.Get().Brain
	b.mu.Lock()
	threshold := int(math.Round(float64(b.cfg.MaxContextTokens) * bp.CompactTriggerRatio))
	overTokens := b.lastPromptTokens >= threshold && len(b.history) >= 6
	overMsgs := len(b.history) >= bp.MaxHistoryMsgs
	if !overTokens && !overMsgs {
		b.mu.Unlock()
		return
	}
	snapshot := append([]Message(nil), b.history...)
	b.mu.Unlock()

	realUserMsgs := collectRealUserMessages(snapshot, 1200)
	transcript := flattenMessagesForSummary(snapshot, 14000)

	msgs := []Message{
		{Role: "system", Content: summaryPrompt},
		{Role: "user", Content: "以下是完整行动与对话记录，请生成给下一阶段接续执行的交接摘要（务必保留玩家/Discord 交代的长期目标与当前进度）：\n\n" + transcript},
	}

	b.mu.Lock()
	compactModel := b.cfg.Model
	b.mu.Unlock()
	res, err := b.chatWithModel(ctx, compactModel, "none", msgs, nil, "", bp.CompactMaxTokens, 45*time.Second)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		// Never overwrite or double-wrap history on transient summarizer error; keep current history intact.
		b.log("WARN", fmt.Sprintf("上下文压缩摘要请求失败（保留现有历史待后续重试）: %v", err))
		return
	}
	b.recordUsage(res.Usage, res.LatencyMs, "compact", "context_summary")

	summaryText := strings.TrimSpace(res.Content)
	if summaryText == "" {
		b.log("WARN", fmt.Sprintf("上下文压缩返回空摘要（finish_reason=%s），保留现有历史待后续重试", res.FinishReason))
		return
	}

	b.mu.Lock()
	todoFn := b.todoProvider
	markFn := b.markProvider
	milestoneFn := b.milestoneProvider
	worldMemFn := b.worldMemoryProvider
	b.mu.Unlock()
	activeTodos, savedMarks, milestones := "", "", ""
	if todoFn != nil {
		activeTodos = todoFn()
	}
	if markFn != nil {
		savedMarks = markFn()
	}
	if worldMemFn != nil {
		if wm := strings.TrimSpace(worldMemFn()); wm != "" {
			if savedMarks != "" {
				savedMarks += "\n" + wm
			} else {
				savedMarks = wm
			}
		}
	}
	if milestoneFn != nil {
		milestones = milestoneFn()
	}

	checkpoint := buildCompactedMessage(realUserMsgs, activeTodos, savedMarks, milestones, summaryText)
	b.mu.Lock()
	beforeMsgs := len(snapshot)
	b.lastPromptTokens = 0
	b.lastFoldHistLen = 0
	b.history = []Message{checkpoint}
	b.mu.Unlock()
	telemetry.Emit("compaction", map[string]any{
		"before_msgs":   beforeMsgs,
		"real_user_cnt": len(realUserMsgs),
		"summary_tok":   res.Usage.TotalTokens,
		"latency_ms":    res.LatencyMs,
	})
	b.mu.Lock()
	b.saveMemoryLocked()
	b.mu.Unlock()
	b.log("SYS", fmt.Sprintf("上下文触达压缩阈值，已生成交接摘要（保留 %d 条玩家原始指示，%d tok）", len(realUserMsgs), res.Usage.TotalTokens))
}

func hashOutput(s string) uint64 {
	// Strip volatile "env" (which contains ticking world clock env.time) so identical
	// no-op action outputs hash identically and trigger duplicate_call protection.
	var m map[string]any
	if json.Unmarshal([]byte(s), &m) == nil {
		delete(m, "env")
		if b, err := json.Marshal(m); err == nil {
			s = string(b)
		}
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

// countTrailingObserveOnlyTurns counts how many consecutive recent assistant turns
// called ONLY `observe` (zero physical/chat/task tools).
func countTrailingObserveOnlyTurns(history []Message) int {
	streak := 0
	for i := len(history) - 1; i >= 0; i-- {
		m := history[i]
		if m.Role != "assistant" {
			continue
		}
		if len(m.ToolCalls) == 0 {
			break
		}
		allObs := true
		for _, tc := range m.ToolCalls {
			if tc.Function.Name != "observe" {
				allObs = false
				break
			}
		}
		if !allObs {
			break
		}
		streak++
	}
	return streak
}

// foldOldObserveOutputsLocked collapses oversized historical tool outputs (raw observe voxel
// slices plus stale >450-byte non-observe tool JSONs) in periodic batches rather than every turn,
// preserving 90%+ LLM prefix cache hits across turns while preventing long-run context bloat.
func (b *Brain) foldOldObserveOutputsLocked() {
	keptObs := 0
	keptOther := 0
	for i := len(b.history) - 1; i >= 0; i-- {
		m := &b.history[i]
		if m.Role != "tool" {
			continue
		}
		s, ok := m.Content.(string)
		if !ok || strings.Contains(s, `"folded_observe":true`) || strings.Contains(s, `"folded_tool":true`) {
			continue
		}
		if m.Name == "observe" {
			if len(s) <= 220 {
				keptObs++
				continue
			}
			if keptObs < 2 {
				keptObs++
				continue
			}
			var meta struct {
				OK   *bool  `json:"ok"`
				Mode string `json:"mode"`
				Env  *struct {
					Pos any    `json:"pos"`
					Dim string `json:"dim"`
				} `json:"env"`
			}
			_ = json.Unmarshal([]byte(s), &meta)
			summary := map[string]any{
				"folded_observe": true,
				"orig_chars":     len(s),
				"note":           "历史观察体素已折叠以节省上下文",
			}
			if meta.Mode != "" {
				summary["mode"] = meta.Mode
			}
			if meta.Env != nil {
				if meta.Env.Pos != nil {
					summary["pos"] = meta.Env.Pos
				}
				if meta.Env.Dim != "" {
					summary["dim"] = meta.Env.Dim
				}
			}
			if raw, err := json.Marshal(summary); err == nil {
				m.Content = string(raw)
			}
			continue
		}
		if keptOther < 8 {
			keptOther++
			continue
		}
		if len(s) > 450 {
			var meta struct {
				OK     *bool  `json:"ok"`
				Reason string `json:"reason"`
			}
			_ = json.Unmarshal([]byte(s), &meta)
			okVal := true
			if meta.OK != nil {
				okVal = *meta.OK
			}
			folded := map[string]any{
				"folded_tool": true,
				"tool":        m.Name,
				"ok":          okVal,
				"orig_chars":  len(s),
			}
			if meta.Reason != "" {
				folded["reason"] = meta.Reason
			}
			if raw, err := json.Marshal(folded); err == nil {
				m.Content = string(raw)
			}
		}
	}
}

// Step executes a single LLM decision + tool call cycle.
// If userInput is non-empty, it is committed as a user message along with the model response.
// Returns (textReply, calledTools, err).
func (b *Brain) Step(ctx context.Context, userInput string, tb *tools.Toolbox) (string, bool, error) {
	b.mu.Lock()
	sysContent := b.buildSystemPromptLocked()
	milestoneFn := b.milestoneProvider
	b.mu.Unlock()
	if milestoneFn != nil {
		if ms := strings.TrimSpace(milestoneFn()); ms != "" {
			sysContent += "\n\n## 持久世界进度与里程碑（不可遗忘）\n" + ms
		}
	}
	systemMsg := Message{Role: "system", Content: sysContent}

	b.mu.Lock()
	msgs := make([]Message, 0, 3+len(b.history))
	msgs = append(msgs, systemMsg)
	msgs = append(msgs, b.history...)
	reminderText, reminderNames := BuildSystemReminder(b.history, DefaultReminderRules)
	obsOnlyStreak := countTrailingObserveOnlyTurns(b.history)
	b.mu.Unlock()

	bp := policy.Get().Brain
	hasRCON := tb != nil && tb.RCON != nil && tb.RCON.Password != ""
	var excludeTools []string
	observeMasked := false
	if obsOnlyStreak >= bp.HardMaskObserveStreak {
		excludeTools = append(excludeTools, "observe")
		observeMasked = true
		maskNote := fmt.Sprintf("【硬性护栏】你已连续 %d 轮仅调用 observe 而未行动，本轮已临时隐藏 observe 工具。请基于已知环境直接执行物理行动（go/dig/place/use/task）或回应消息。", obsOnlyStreak)
		if reminderText != "" {
			reminderText += "\n" + maskNote
		} else {
			reminderText = maskNote
		}
		reminderNames = append(reminderNames, "hard_mask_observe")
	}
	toolDefs := tools.DefinitionsFor(hasRCON, excludeTools...)

	var pendingUser *Message
	if strings.TrimSpace(userInput) != "" {
		um := Message{Role: "user", Content: userInput}
		pendingUser = &um
		if reminderText != "" {
			msgs = append(msgs, Message{Role: "user", Content: userInput + "\n\n" + reminderText})
		} else {
			msgs = append(msgs, um)
		}
	} else if reminderText != "" {
		msgs = append(msgs, Message{Role: "user", Content: reminderText})
	}
	if len(reminderNames) > 0 {
		b.log("REMINDER", strings.Join(reminderNames, ","))
	}

	var preLLMDeathSeq, preLLMCrisisSeq uint64
	if tb.World != nil {
		tb.World.Mu.RLock()
		preLLMDeathSeq = tb.World.DeathSeq
		preLLMCrisisSeq = tb.World.CrisisSeq
		tb.World.Mu.RUnlock()
	}

	res, err := b.chat(ctx, msgs, toolDefs, "auto", bp.StepMaxTokens, 45*time.Second)
	if err != nil && ctx.Err() == nil && isRetryableLLMError(err) {
		b.log("WARN", fmt.Sprintf("LLM 请求异常(%v)，500ms 后重试一次...", truncateRunes(err.Error(), 60)))
		select {
		case <-ctx.Done():
			return "", false, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		res, err = b.chat(ctx, msgs, toolDefs, "auto", 8192, 45*time.Second)
	}
	if err != nil {
		return "", false, err
	}

	// Guard against truncated tool JSON when finish_reason == "length"
	if res.FinishReason == "length" && len(res.ToolCalls) > 0 {
		for _, tc := range res.ToolCalls {
			var js map[string]any
			if json.Unmarshal([]byte(tc.Function.Arguments), &js) != nil {
				return "", false, fmt.Errorf("LLM response truncated mid-tool-call (finish_reason=length)")
			}
		}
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

	b.mu.Lock()
	wakeReason := b.nextWakeReason
	b.nextWakeReason = ""
	cooldownMs := b.lastTurnCooldownMs
	b.lastTurnCooldownMs = 0
	histLen := len(b.history)
	curModel := b.cfg.Model
	b.mu.Unlock()
	telemetry.Emit("brain_turn", map[string]any{
		"wake_reason":      wakeReason,
		"model":            curModel,
		"tools":            names,
		"reply_len":        len([]rune(strings.TrimSpace(res.Content))),
		"prompt_tok":       res.Usage.PromptTokens,
		"cached_tok":       res.Usage.CachedTokens,
		"comp_tok":         res.Usage.CompletionTokens,
		"total_tok":        res.Usage.TotalTokens,
		"llm_ms":           res.LatencyMs,
		"ttft_ms":          res.TTFTMs,
		"stream_ms":        res.StreamMs,
		"turn_cooldown_ms": cooldownMs,
		"observe_masked":   observeMasked,
		"reminders":        reminderNames,
		"history_len":      histLen,
		"finish_reason":    res.FinishReason,
	})

	var contentVal any = res.Content
	if res.Content == "" {
		contentVal = nil
	}
	assistantMsg := Message{
		Role:      "assistant",
		Content:   contentVal,
		ToolCalls: res.ToolCalls,
	}

	stepMsgs := make([]Message, 0, 2+len(res.ToolCalls))
	if pendingUser != nil {
		stepMsgs = append(stepMsgs, *pendingUser)
	}
	stepMsgs = append(stepMsgs, assistantMsg)

	if len(res.ToolCalls) == 0 {
		b.mu.Lock()
		b.history = append(b.history, stepMsgs...)
		b.saveMemoryLocked()
		b.mu.Unlock()
		b.compactIfNeeded(ctx, 12)
		return strings.TrimSpace(res.Content), false, nil
	}

	diedDuringThink := false
	crisisDuringThink := false
	if tb.World != nil {
		tb.World.Mu.RLock()
		diedDuringThink = tb.World.DeathSeq > preLLMDeathSeq
		crisisDuringThink = tb.World.CrisisSeq > preLLMCrisisSeq && (tb.World.Retreating || tb.World.Health < 15)
		tb.World.Mu.RUnlock()
	}

	interruptedByDamage := false
	interruptedByChat := false
	for i, tc := range res.ToolCalls {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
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

		if diedDuringThink {
			px, py, pz := tb.World.Pos()
			tb.World.Mu.RLock()
			rhp := world.DisplayHP(tb.World.Health)
			tb.World.Mu.RUnlock()
			out := fmt.Sprintf(`{"ok":false,"reason":"respawned","respawnPos":[%d,%d,%d],"hp":%d,"hint":"你已死亡并重生于当前位置，已取消先前的动作。"}`,
				int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz)), rhp)
			b.log("ACT", fmt.Sprintf("取消死前过期动作 (%s) -> %s", fn, out))
			telemetry.Emit("tool_call", map[string]any{
				"tool": fn, "desc": meta.Description, "args": telemetry.TruncateRunes(raw, 600),
				"ok": false, "reason": "respawned", "aborted": "died_during_think", "dur_ms": 0,
			})
			stepMsgs = append(stepMsgs, Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       fn,
				Content:    out,
			})
			continue
		}
		if crisisDuringThink && (fn == "go" || fn == "use" || fn == "dig" || fn == "place" || fn == "build") {
			px, py, pz := tb.World.Pos()
			tb.World.Mu.RLock()
			chp := world.DisplayHP(tb.World.Health)
			cfood := tb.World.Food
			tb.World.Mu.RUnlock()
			out := fmt.Sprintf(`{"ok":false,"reason":"crisis_reflex_active","pos":[%d,%d,%d],"hp":%d,"food":%d,"hint":"思考期间反射层已触发高危自救/撤退，已取消旧指令以防把你拉回危险区，请基于当前位置和血量重新决策。"}`,
				int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz)), chp, cfood)
			b.log("ACT", fmt.Sprintf("取消高危前过期动作 (%s) -> %s", fn, out))
			telemetry.Emit("tool_call", map[string]any{
				"tool": fn, "desc": meta.Description, "args": telemetry.TruncateRunes(raw, 600),
				"ok": false, "reason": "crisis_reflex_active", "aborted": "crisis_during_think", "dur_ms": 0,
			})
			stepMsgs = append(stepMsgs, Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       fn,
				Content:    out,
			})
			continue
		}
		if interruptedByDamage {
			out := `{"ok":false,"reason":"interrupted_by_damage","hint":"本轮前序动作执行期间受到攻击或死亡，已中止剩余排队动作，请优先应对威胁。"}`
			b.log("ACT", fmt.Sprintf("中止排队动作 (%s) -> %s", fn, out))
			telemetry.Emit("tool_call", map[string]any{
				"tool": fn, "desc": meta.Description, "args": telemetry.TruncateRunes(raw, 600),
				"ok": false, "reason": "interrupted_by_damage", "aborted": "prev_damage", "dur_ms": 0,
			})
			stepMsgs = append(stepMsgs, Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       fn,
				Content:    out,
			})
			continue
		}
		if interruptedByChat && fn != "chat" && fn != "im" {
			out := `{"ok":false,"reason":"interrupted_by_chat","hint":"本轮前序动作期间收到玩家/频道新消息，已暂停剩余排队动作，请先查看并回应消息。"}`
			b.log("ACT", fmt.Sprintf("暂停排队动作 (%s) -> %s", fn, out))
			telemetry.Emit("tool_call", map[string]any{
				"tool": fn, "desc": meta.Description, "args": telemetry.TruncateRunes(raw, 600),
				"ok": false, "reason": "interrupted_by_chat", "aborted": "prev_chat", "dur_ms": 0,
			})
			stepMsgs = append(stepMsgs, Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       fn,
				Content:    out,
			})
			continue
		}

		var beforeDmgSeq, beforeDeathSeq, beforeChatSeq uint64
		if tb.World != nil {
			tb.World.Mu.RLock()
			beforeDmgSeq = tb.World.DamageSeq
			beforeDeathSeq = tb.World.DeathSeq
			beforeChatSeq = tb.World.ChatSeq
			tb.World.Mu.RUnlock()
		}

		var px, py, pz float64
		if tb.World != nil {
			px, py, pz = tb.World.Pos()
		}
		posBucket := [3]int{int(math.Round(px)), int(math.Round(py)), int(math.Round(pz))}
		sig := normalizedToolSig(fn, raw)

		// Detect stagnant loops: block only if the same sig in the same 2-block area
		// already failed >= 2 times, or (for non-repeatable actions) produced the exact same output >= 2 times.
		b.mu.Lock()
		failHits := 0
		sameHashCount := map[uint64]int{}
		maxSameHash := 0
		for _, prev := range b.recentOutcomes {
			if prev.Sig != sig {
				continue
			}
			if math.Abs(float64(prev.Pos[0]-posBucket[0])) > 2 ||
				math.Abs(float64(prev.Pos[1]-posBucket[1])) > 2 ||
				math.Abs(float64(prev.Pos[2]-posBucket[2])) > 2 {
				continue
			}
			if !prev.OK {
				failHits++
			}
			sameHashCount[prev.OutHash]++
			if sameHashCount[prev.OutHash] > maxSameHash {
				maxSameHash = sameHashCount[prev.OutHash]
			}
		}
		dup := failHits >= 2 || (maxSameHash >= 2 && !isRepeatableActionTool(fn, raw))
		b.mu.Unlock()

		var beforeHP float32
		if tb.World != nil {
			tb.World.Mu.RLock()
			beforeHP = tb.World.Health
			tb.World.Mu.RUnlock()
		}
		execStart := time.Now()
		var out string
		if dup {
			out = `{"ok":false,"reason":"duplicate_call","hint":"你刚刚已经在同一片区域反复重复这个操作且没有新进展，请换一个目标或调整做法。"}`
		} else {
			omitAround := len(res.ToolCalls) > 1 && i < len(res.ToolCalls)-1
			out = tb.ExecuteWithOptions(ctx, fn, raw, omitAround)
			outHash := hashOutput(out)
			outOK := true
			var parsedOK struct {
				OK *bool `json:"ok"`
			}
			if json.Unmarshal([]byte(out), &parsedOK) == nil && parsedOK.OK != nil {
				outOK = *parsedOK.OK
			}
			var npx, npy, npz float64
			if tb.World != nil {
				npx, npy, npz = tb.World.Pos()
			}
			newPos := [3]int{int(math.Round(npx)), int(math.Round(npy)), int(math.Round(npz))}
			b.mu.Lock()
			worldChanged := fn == "dig" || fn == "place" || fn == "build" || fn == "cmd"
			if !worldChanged && fn == "use" {
				var ua struct {
					Action string `json:"action"`
				}
				if json.Unmarshal([]byte(raw), &ua) == nil && strings.EqualFold(ua.Action, "interact") {
					worldChanged = true
				}
			}
			if outOK && worldChanged {
				// World state changed: invalidate stale failed go/place duplicate-call history immediately!
				b.recentOutcomes = nil
			}
			b.recentOutcomes = append(b.recentOutcomes, toolOutcome{Sig: sig, Pos: newPos, OutHash: outHash, OK: outOK})
			if len(b.recentOutcomes) > 10 {
				b.recentOutcomes = b.recentOutcomes[len(b.recentOutcomes)-10:]
			}
			b.mu.Unlock()
		}
		execDurMs := time.Since(execStart).Milliseconds()
		var parsedMeta struct {
			OK     *bool  `json:"ok"`
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal([]byte(out), &parsedMeta)
		recOK := true
		if parsedMeta.OK != nil {
			recOK = *parsedMeta.OK
		}
		var afterPos [3]int
		var afterHP float32
		var foodNow int32
		var dimNow string
		if tb.World != nil {
			ax, ay, az := tb.World.Pos()
			afterPos = [3]int{int(math.Floor(ax)), int(math.Floor(ay)), int(math.Floor(az))}
			tb.World.Mu.RLock()
			afterHP = tb.World.Health
			foodNow = tb.World.Food
			tb.World.Mu.RUnlock()
			dimNow = tb.World.DimName()
		}
		telemetry.Emit("tool_call", map[string]any{
			"tool":       fn,
			"desc":       meta.Description,
			"args":       telemetry.TruncateRunes(raw, 600),
			"dur_ms":     execDurMs,
			"ok":         recOK,
			"reason":     parsedMeta.Reason,
			"dup":        dup,
			"dim":        dimNow,
			"pos_before": [3]int{int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))},
			"pos_after":  afterPos,
			"hp_before":  math.Round(float64(beforeHP)*10) / 10,
			"hp_after":   math.Round(float64(afterHP)*10) / 10,
			"food":       foodNow,
			"inv_used":   tb.InventoryUsedSlots(),
			"out":        telemetry.TruncateRunes(out, 600),
		})
		tb.RecordBrainExpertTrace(fn, raw, recOK, execDurMs)
		shortOut := truncateRunes(out, 140)
		if meta.Description != "" {
			b.log("ACT", fmt.Sprintf("%s (%s) -> %s", meta.Description, fn, shortOut))
		} else {
			b.log("ACT", fmt.Sprintf("%s -> %s", fn, shortOut))
		}
		stepMsgs = append(stepMsgs, Message{
			Role:       "tool",
			ToolCallID: tc.ID,
			Name:       fn,
			Content:    out,
		})

		if tb.World != nil && i+1 < len(res.ToolCalls) {
			tb.World.Mu.RLock()
			hurt := tb.World.DamageSeq > beforeDmgSeq || tb.World.DeathSeq > beforeDeathSeq
			chatted := tb.World.ChatSeq > beforeChatSeq
			tb.World.Mu.RUnlock()
			if hurt {
				interruptedByDamage = true
			} else if chatted {
				interruptedByChat = true
			}
		}
	}

	b.mu.Lock()
	b.history = append(b.history, stepMsgs...)
	// Batch-fold old tool outputs periodically (instead of every turn!) so LLM prefix
	// cache stays intact across consecutive turns while preventing unbounded context growth.
	if len(b.history)-b.lastFoldHistLen >= bp.BatchFoldInterval {
		b.foldOldObserveOutputsLocked()
		b.lastFoldHistLen = len(b.history)
	}
	b.saveMemoryLocked()
	b.mu.Unlock()
	b.compactIfNeeded(ctx, 12)
	return "", true, nil
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

func normalizedToolSig(name, rawArgs string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &m); err != nil || m == nil {
		return name + ":" + strings.TrimSpace(rawArgs)
	}
	delete(m, "description")
	b, _ := json.Marshal(m)
	return name + ":" + string(b)
}
