package brain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/policy"
	"github.com/minorcell/moo-mc/agent/internal/telemetry"
)

// StrategicPlan is produced asynchronously by the slow-brain strategic planner
// to guide the fast-brain execution model without stalling real-time gameplay.
type StrategicPlan struct {
	Stage           string                   `json:"stage"`
	Strategy        string                   `json:"strategy"`
	DoneCriteria    string                   `json:"done_criteria,omitempty"`
	NextSteps       []string                 `json:"next_steps"`
	Lesson          string                   `json:"lesson,omitempty"`
	CerebellumFocus string                   `json:"cerebellum_focus,omitempty"`
	ResetTodos      bool                     `json:"reset_todos,omitempty"`
	LessonUpdates   []telemetry.LessonUpdate `json:"lesson_updates,omitempty"`
	WaterlineMs     int64                    `json:"waterline_ms,omitempty"`
	LastResetAtMs   int64                    `json:"last_reset_at_ms,omitempty"`
	UpdatedAt       string                   `json:"updated_at"`
	Model           string                   `json:"model,omitempty"`
}

const strategicPlannerPrompt = `你是 Minecraft 原版生存自主玩家的战略规划脑（第 3 脑 / 慢脑）。
你脱离快脑的短期上下文，审阅【世界累计复盘】、【最近死亡复盘】、【基地与生存语义世界模型】、【成长里程碑】、【已沉淀经验库】与【当前待办】，负责长期战略与经验维护。

原则：
1. 依据你看到的事实与复盘做判断，而不是套用固定套路；制定当前阶段承诺项目（stage / strategy / done_criteria / next_steps）。
2. 给出 cerebellum_focus：你希望本地小脑（空闲自主巡航）当前优先投入的方向，可选值如 survival / farm / mine / wood / hunt / build / base / expedition / bridge / climb（或简短方向词）。它只作为事实提示传给小脑，具体动作由小脑/快脑决定。
3. 经验库可维护（全量带 #id 展示）：规则只写跨场景可复用的行为/策略，不写单次死亡次数、单次坐标、临时库存等会马上过期的快照；机械机制/配方以工具返回和 wiki 为准。若旧经验过时/矛盾或与另一条重复，必须用 lesson_updates（action=replace 或 delete 或 merge，附 evidence）修订/合并/删除；只有确实全新的教训才写入 lesson（1 句话，无则空串），相似内容优先合并到已有 #id，禁止追加近似重复。
4. reset_todos 默认 false；死亡触发的复盘请保留在建长期待办；其他场景如果你根据事实判断旧待办确实过时/矛盾，可设为 true。
5. 严格输出纯 JSON，不要 markdown 代码块或额外解释，格式：
{"stage":"4~12字阶段名","strategy":"1~2句具体战略指导（<=90字）","done_criteria":"可观测的项目完成验收条件（<=60字）","cerebellum_focus":"survival|mine|wood|farm|hunt|build|base|expedition|bridge|climb","reset_todos":false,"next_steps":["可执行步骤1","步骤2","步骤3","步骤4"],"lesson":"可选：新增1句可复用经验，无则空串","lesson_updates":[{"id":12,"action":"replace","topic":"可选主题","lesson":"修订后的经验","tags":"可选标签","evidence":"来自复盘的事实依据"}]}`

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
	if b.strategy.DoneCriteria != "" {
		sb.WriteString("- 完成验收标准：")
		sb.WriteString(b.strategy.DoneCriteria)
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
	pp := policy.Get().Planner
	b.mu.Lock()
	model := strings.TrimSpace(plannerModel)
	if model == "" {
		model = b.cfg.Model
	}
	effort := strings.TrimSpace(plannerEffort)
	if effort == "" {
		effort = pp.DefaultEffort
	}
	b.mu.Unlock()

	msgs := []Message{
		{Role: "system", Content: strategicPlannerPrompt},
		{Role: "user", Content: snapshotText},
	}

	res, err := b.chatWithModel(ctx, model, effort, msgs, nil, "", pp.MaxTokens, 90*time.Second)
	if err != nil {
		telemetry.Emit("planner_run", map[string]any{
			"model": model, "effort": effort, "ok": false, "err": telemetry.TruncateRunes(err.Error(), 240),
		})
		return StrategicPlan{}, err
	}
	b.recordUsage(res.Usage, res.LatencyMs, "planner", model)

	cleaned := extractJSONObject(res.Content)
	var parsed struct {
		Stage           string                   `json:"stage"`
		Strategy        string                   `json:"strategy"`
		DoneCriteria    string                   `json:"done_criteria"`
		NextSteps       []string                 `json:"next_steps"`
		Lesson          string                   `json:"lesson"`
		CerebellumFocus string                   `json:"cerebellum_focus"`
		LessonUpdates   []telemetry.LessonUpdate `json:"lesson_updates"`
		ResetTodos      bool                     `json:"reset_todos"`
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
	var lessonUpdates []telemetry.LessonUpdate
	for _, u := range parsed.LessonUpdates {
		if u.ID <= 0 {
			continue
		}
		act := strings.ToLower(strings.TrimSpace(u.Action))
		switch act {
		case "delete", "remove", "drop", "archive":
			act = "delete"
		case "", "replace", "update", "merge", "rewrite":
			act = "replace"
		default:
			continue
		}
		u.Action = act
		u.Topic = truncateRunes(strings.TrimSpace(u.Topic), 40)
		u.Lesson = truncateRunes(strings.TrimSpace(u.Lesson), 240)
		u.Tags = truncateRunes(strings.TrimSpace(u.Tags), 80)
		u.Evidence = truncateRunes(strings.TrimSpace(u.Evidence), 200)
		if act == "replace" && u.Lesson == "" {
			continue
		}
		lessonUpdates = append(lessonUpdates, u)
		if len(lessonUpdates) >= 5 {
			break
		}
	}
	plan := StrategicPlan{
		Stage:           truncateRunes(parsed.Stage, 24),
		Strategy:        truncateRunes(parsed.Strategy, 120),
		DoneCriteria:    truncateRunes(strings.TrimSpace(parsed.DoneCriteria), 90),
		NextSteps:       steps,
		Lesson:          truncateRunes(strings.TrimSpace(parsed.Lesson), 160),
		CerebellumFocus: truncateRunes(strings.ToLower(strings.TrimSpace(parsed.CerebellumFocus)), 24),
		LessonUpdates:   lessonUpdates,
		ResetTodos:      parsed.ResetTodos,
		UpdatedAt:       time.Now().UTC().Format(time.RFC3339),
		Model:           model,
	}
	telemetry.Emit("planner_run", map[string]any{
		"model": model, "effort": effort, "ok": true,
		"finish_reason": res.FinishReason, "latency_ms": res.LatencyMs,
		"prompt_tok": res.Usage.PromptTokens, "comp_tok": res.Usage.CompletionTokens,
		"stage": plan.Stage, "strategy": plan.Strategy, "reset_todos": plan.ResetTodos,
	})
	return plan, nil
}
