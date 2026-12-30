package brain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/telemetry"
)

// StrategicPlan is produced asynchronously by the slow-brain strategic planner
// to guide the fast-brain execution model without stalling real-time gameplay.
type StrategicPlan struct {
	Stage         string   `json:"stage"`
	Strategy      string   `json:"strategy"`
	NextSteps     []string `json:"next_steps"`
	ResetTodos    bool     `json:"reset_todos,omitempty"`
	WaterlineMs   int64    `json:"waterline_ms,omitempty"`
	LastResetAtMs int64    `json:"last_reset_at_ms,omitempty"`
	UpdatedAt     string   `json:"updated_at"`
	Model         string   `json:"model,omitempty"`
}

const strategicPlannerPrompt = `你是 Minecraft 原版生存全能老玩家的战略反思脑（第 3 脑 / 慢脑）。
你脱离快脑的短期上下文，直接审阅当前世界状态、持久化里程碑账本，以及近期同维度的 SQLite 遥测自检报告，负责激发自主创造力、全局阶段演进与战略校准。

诊断与规划原则：
1. 严格尊重【成长里程碑】里已经完成的持久化世界事实（例如末影龙已击杀则绝不重刷屠龙或烈焰棒），并像真正的全能老玩家一样自主规划高价值沙盒玩法：如特色建筑与屋顶/桥梁/仓库美化、漏斗自动熔炉/水流农田/侦测器活塞甘蔗场等红石自动化工程、30 级附魔室与铁砧合书、村民交易、下界高速交通与远古残骸下界合金、末地城鞘翅与潜影盒探险。
2. "reset_todos" 默认必须为 false！仅在出现严重死循环（如当前窗口连续死亡>=2次、寻路 stuck+no_path>=6次、纯 observe>=55%、单工具连续同错>=10次，或当前待办与已完成里程碑直接冲突）时才设为 true；零星 1 次死亡或 3~5 次普通工具报错属于正常游戏波动，绝不要重置正在推进的待办。
3. 优先解决卡脖子问题并保持独立主动性：背包>=30/36先存箱清理杂物；缺食物先外出扩展狩猎/种田烤肉（绝不把腐肉放熔炉）；缺高阶装备先集中烧矿、附魔或铁砧修甲；避免原地闲逛或长时间被动跟随其他玩家。
4. 充分利用已知箱子与设施坐标，指导快脑与小脑结合 build(facing/half)、place(hopper/piston/observer 六向朝向) 与后台 task(mine/farm/hunt/bridge/explore/auto) 高效推进。
5. 严格输出纯 JSON，不要 markdown 代码块或额外解释，格式：
{"stage":"4~12字阶段名","strategy":"1~2句具体战略或纠偏指导（<=90字）","reset_todos":false,"next_steps":["具体可执行步骤1","步骤2","步骤3","步骤4"]}`

func (b *Brain) loadStrategy() {
	if b.cfg.StrategyPath == "" {
		return
	}
	raw, err := os.ReadFile(b.cfg.StrategyPath)
	if err != nil {
		return
	}
	var p StrategicPlan
	if json.Unmarshal(raw, &p) == nil && (p.Stage != "" || p.Strategy != "") {
		b.strategy = p
	}
}

func (b *Brain) saveStrategyLocked() {
	if b.cfg.StrategyPath == "" {
		return
	}
	raw, err := json.MarshalIndent(b.strategy, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(b.cfg.StrategyPath), 0755)
	tmp := b.cfg.StrategyPath + ".tmp"
	if os.WriteFile(tmp, raw, 0644) == nil {
		_ = os.Rename(tmp, b.cfg.StrategyPath)
	}
}

// SetStrategyPlan stores and persists the latest strategic plan.
func (b *Brain) SetStrategyPlan(plan StrategicPlan) {
	b.mu.Lock()
	b.strategy = plan
	b.saveStrategyLocked()
	b.mu.Unlock()
}

// GetStrategyPlan returns a copy of the current strategic plan.
func (b *Brain) GetStrategyPlan() StrategicPlan {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.strategy
	if len(b.strategy.NextSteps) > 0 {
		out.NextSteps = append([]string(nil), b.strategy.NextSteps...)
	}
	return out
}

func (b *Brain) renderStrategyLocked() string {
	if strings.TrimSpace(b.strategy.Strategy) == "" && strings.TrimSpace(b.strategy.Stage) == "" {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n\n## 当前阶段战略规划（慢脑定期校准）\n")
	if b.strategy.Stage != "" {
		sb.WriteString("- 当前阶段：")
		sb.WriteString(b.strategy.Stage)
		sb.WriteByte('\n')
	}
	if b.strategy.Strategy != "" {
		sb.WriteString("- 战略重点：")
		sb.WriteString(b.strategy.Strategy)
		sb.WriteByte('\n')
	}
	if len(b.strategy.NextSteps) > 0 {
		sb.WriteString("- 推荐推进序列：")
		sb.WriteString(strings.Join(b.strategy.NextSteps, " -> "))
	}
	return sb.String()
}

func extractJSONObject(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	s = strings.TrimSpace(s)
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}

// EvaluateStrategicPlan computes a StrategicPlan asynchronously WITHOUT mutating b.strategy,
// so the caller can perform an optimistic CAS epoch check before committing and discard stale plans.
func (b *Brain) EvaluateStrategicPlan(ctx context.Context, snapshotText, plannerModel, plannerEffort string) (StrategicPlan, error) {
	b.mu.Lock()
	model := strings.TrimSpace(plannerModel)
	if model == "" {
		model = b.cfg.Model
	}
	effort := strings.TrimSpace(plannerEffort)
	if effort == "" {
		// Use "medium" with generous max_tokens (8192) so reasoning models (e.g., hy4-flash)
		// don't exhaust max_tokens inside reasoning_content and truncate JSON content to "".
		effort = "medium"
	}
	b.mu.Unlock()

	msgs := []Message{
		{Role: "system", Content: strategicPlannerPrompt},
		{Role: "user", Content: snapshotText},
	}

	res, err := b.chatWithModel(ctx, model, effort, msgs, nil, "", 16384, 90*time.Second)
	if err != nil {
		telemetry.Emit("planner_run", map[string]any{
			"model": model, "effort": effort, "ok": false, "err": telemetry.TruncateRunes(err.Error(), 240),
		})
		return StrategicPlan{}, err
	}
	b.recordUsage(res.Usage, res.LatencyMs, "planner", model)

	cleaned := extractJSONObject(res.Content)
	var parsed struct {
		Stage      string   `json:"stage"`
		Strategy   string   `json:"strategy"`
		NextSteps  []string `json:"next_steps"`
		ResetTodos bool     `json:"reset_todos"`
	}
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		errMsg := fmt.Sprintf("planner json parse: %v (finish=%s, comp_tok=%d, raw=%q)", err, res.FinishReason, res.Usage.CompletionTokens, truncateRunes(res.Content, 160))
		telemetry.Emit("planner_run", map[string]any{
			"model": model, "effort": effort, "ok": false,
			"finish_reason": res.FinishReason, "latency_ms": res.LatencyMs,
			"prompt_tok": res.Usage.PromptTokens, "comp_tok": res.Usage.CompletionTokens,
			"err": telemetry.TruncateRunes(errMsg, 240),
		})
		return StrategicPlan{}, fmt.Errorf("%s", errMsg)
	}
	parsed.Stage = strings.TrimSpace(parsed.Stage)
	parsed.Strategy = strings.TrimSpace(parsed.Strategy)
	var steps []string
	for _, st := range parsed.NextSteps {
		if t := strings.TrimSpace(st); t != "" {
			steps = append(steps, truncateRunes(t, 100))
			if len(steps) >= 5 {
				break
			}
		}
	}
	if parsed.Stage == "" && parsed.Strategy == "" {
		telemetry.Emit("planner_run", map[string]any{
			"model": model, "effort": effort, "ok": false,
			"finish_reason": res.FinishReason, "latency_ms": res.LatencyMs,
			"prompt_tok": res.Usage.PromptTokens, "comp_tok": res.Usage.CompletionTokens,
			"err": "empty_strategy",
		})
		return StrategicPlan{}, fmt.Errorf("planner returned empty strategy")
	}
	plan := StrategicPlan{
		Stage:      truncateRunes(parsed.Stage, 24),
		Strategy:   truncateRunes(parsed.Strategy, 120),
		NextSteps:  steps,
		ResetTodos: parsed.ResetTodos,
		UpdatedAt:  time.Now().UTC().Format(time.RFC3339),
		Model:      model,
	}
	telemetry.Emit("planner_run", map[string]any{
		"model": model, "effort": effort, "ok": true,
		"finish_reason": res.FinishReason, "latency_ms": res.LatencyMs,
		"prompt_tok": res.Usage.PromptTokens, "comp_tok": res.Usage.CompletionTokens,
		"stage": plan.Stage, "strategy": plan.Strategy, "reset_todos": plan.ResetTodos,
	})
	return plan, nil
}

// RunStrategicPlan evaluates and immediately commits a fresh StrategicPlan.
func (b *Brain) RunStrategicPlan(ctx context.Context, snapshotText, plannerModel, plannerEffort string) (StrategicPlan, error) {
	plan, err := b.EvaluateStrategicPlan(ctx, snapshotText, plannerModel, plannerEffort)
	if err != nil {
		return StrategicPlan{}, err
	}
	b.SetStrategyPlan(plan)
	return plan, nil
}
