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
	Stage         string                   `json:"stage"`
	Strategy      string                   `json:"strategy"`
	DoneCriteria  string                   `json:"done_criteria,omitempty"`
	NextSteps     []string                 `json:"next_steps"`
	Lesson        string                   `json:"lesson,omitempty"`
	ResetTodos    bool                     `json:"reset_todos,omitempty"`
	LessonUpdates []telemetry.LessonUpdate `json:"lesson_updates,omitempty"`
	WaterlineMs   int64                    `json:"waterline_ms,omitempty"`
	LastResetAtMs int64                    `json:"last_reset_at_ms,omitempty"`
	UpdatedAt     string                   `json:"updated_at"`
	Model         string                   `json:"model,omitempty"`
}

const strategicPlannerPrompt = `你是 Minecraft 原版生存自主玩家的战略规划脑（第 3 脑 / 慢脑）。
你脱离快脑的短期上下文，直接审阅【基地与生存语义世界模型】、【成长里程碑】、【已沉淀经验库】与【近期同维度遥测自检】，负责制定当前阶段的承诺项目（Committed Project）与全局纠偏。

第一性原理规划原则：
1. 由记忆宫殿（四元状态：自身 + 队友 + 箱存坐标 + 产区向量）驱动自主经营：
   - 先区分【需立刻动手的真实缺口】与【后台自然演化的被动过程】！
   - 农田一旦播种完成（农田=growing / 食物经济=growing），原版小麦自然成熟需要 20~35 分钟，属于后台被动生长——**严禁把“原地苦等麦子长熟凑够箱存≥N”设成阻塞外出的同步门禁**！只要田已种下且当前饱食健康（或随身有数份应急鱼/肉/面包、或队友已备好口粮就绪），必须立即推进高阶主线（如与就绪队友汇合探索末地城拿鞘翅与潜影壳、设计建造房屋 build(shape=house)、红石自动化、30级附魔与村民交易），等外出归来顺手收割已熟庄稼即可。
2. 严守 MC 26.4.1 资源分布与空气暴露缩减先验：
   - 缺铁优先巡检 Y=10~40 溶洞（无空气惩罚，比盲挖快 5 倍）或高山 Y=232；缺煤去地表/高山 Y=45~136（Y<0 深板岩层 0 煤矿）；前期缺铁可挖 Y=48 铜矿造铜甲过渡；
   - 钻石（Y=-59，避开 -54 岩浆顶）有 50%~100% 空气暴露惩罚，**必须鱼骨掘进或水淹洞穴（水不算空气）**，严禁靠逛干溶洞碰运气；
   - 远古残骸（下界 Y=15）有 **100% 空气暴露惩罚**，必须人工掘进或爆破开采；绿宝石优先靠村民交易（制箭师木棍/农作物）而非挖山地矿；下界铺桥必须用抗爆>=4.2方块（圆石/黑石/玄武岩），最后 1 张下界合金模板必先留钻复制。
3. 严守持久里程碑事实：已完成的世界里程碑绝不重复返工。
4. 为当前项目设定清晰的、可客观验证的验收条件（done_criteria），让快脑围绕验收条件连贯推进，不被公屏闲聊或其他玩家带偏。
5. "reset_todos" 默认必须为 false！死亡是复盘输入，不是重置开关：不要因为死亡/回城补装就清空正在推进的长期项目待办（建房、床/重生点、装备线、农田等），除非待办与当前装备/背包事实直接矛盾。只有里程碑切换，或非死亡类的真实停滞（观察循环、空间空转、同格自放自挖、同工具连续失败）才设为 true。
6. 你还会看到【世界累计复盘】与【最近死亡复盘】：结合死亡频率/死因/死前背包价值、工具护甲与工位重造次数、挖掘成功率与失败主因、LLM/工具耗时占比、背包价值曲线来判断真正瓶颈，而不只看当下状态。把跨事件规律写进 strategy 或 lesson（写明触发情境 → 判断/做法），并据此调整 next_steps。
7. 经验库可维护：已沉淀经验库每条带 #id 与引用次数。若旧经验与复盘事实矛盾、过时或需要合并改写，用 "lesson_updates" 修改或删除（action 用 "replace" 或 "delete"，附 evidence 说明依据）；不要重复追加同一句；只有新增经验才用 "lesson" 字段（1 句话，无则空串）。
8. 严格输出纯 JSON，不要 markdown 代码块或额外解释，格式：
{"stage":"4~12字阶段名","strategy":"1~2句具体战略指导（<=90字）","done_criteria":"可观测的项目完成验收条件（<=60字）","reset_todos":false,"next_steps":["可执行步骤1","步骤2","步骤3","步骤4"],"lesson":"可选：新增1句可复用经验，无则空串","lesson_updates":[{"id":12,"action":"replace","topic":"可选主题","lesson":"修订后的经验","tags":"可选标签","evidence":"来自复盘的事实依据"}]}`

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
		Stage         string                   `json:"stage"`
		Strategy      string                   `json:"strategy"`
		DoneCriteria  string                   `json:"done_criteria"`
		NextSteps     []string                 `json:"next_steps"`
		Lesson        string                   `json:"lesson"`
		LessonUpdates []telemetry.LessonUpdate `json:"lesson_updates"`
		ResetTodos    bool                     `json:"reset_todos"`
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
		Stage:         truncateRunes(parsed.Stage, 24),
		Strategy:      truncateRunes(parsed.Strategy, 120),
		DoneCriteria:  truncateRunes(strings.TrimSpace(parsed.DoneCriteria), 90),
		NextSteps:     steps,
		Lesson:        truncateRunes(strings.TrimSpace(parsed.Lesson), 160),
		LessonUpdates: lessonUpdates,
		ResetTodos:    parsed.ResetTodos,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
		Model:         model,
	}
	telemetry.Emit("planner_run", map[string]any{
		"model": model, "effort": effort, "ok": true,
		"finish_reason": res.FinishReason, "latency_ms": res.LatencyMs,
		"prompt_tok": res.Usage.PromptTokens, "comp_tok": res.Usage.CompletionTokens,
		"stage": plan.Stage, "strategy": plan.Strategy, "reset_todos": plan.ResetTodos,
	})
	return plan, nil
}
