const { buildSystemPrompt } = require("./prompt");

const SUMMARY_PREFIX = "[上下文摘要]";
const SUMMARY_PROMPT = [
  "请为接手后续行动的模型生成一份简洁、结构清晰的中文上下文摘要，不要继续执行任务。",
  "保留：玩家交代过的目标与偏好、你已经探索并发现的重要地点与箱子、已完成的行动、未完成事项。",
  "合并已有的上下文摘要，区分历史观察与当前状态，不要编造或把失败写成已完成。",
  "仅输出纯文本摘要（不超过 350 字），不调用工具。",
].join("\n");

class Brain {
  constructor(config, { maxContextTokens = 250000, onLog } = {}) {
    this.config = config;
    this.maxContextTokens = maxContextTokens;
    this.onLog = onLog || (() => {});
    this.history = [];
    this.metrics = {
      day: new Date().toISOString().slice(0, 10),
      dailyTokens: 0,
      dailyPromptTokens: 0,
      dailyCachedTokens: 0,
      lastPromptTokens: 0,
      callCountToday: 0,
      actionCounts: {},
      history: [],
    };
  }

  resetIfNewDay() {
    const today = new Date().toISOString().slice(0, 10);
    if (today === this.metrics.day) return;
    Object.assign(this.metrics, {
      day: today,
      dailyTokens: 0,
      dailyPromptTokens: 0,
      dailyCachedTokens: 0,
      callCountToday: 0,
      actionCounts: {},
    });
  }

  recordUsage(usage, latencyMs, action, target) {
    this.resetIfNewDay();
    this.metrics.dailyTokens += usage.totalTokens;
    this.metrics.dailyPromptTokens += usage.promptTokens;
    this.metrics.dailyCachedTokens += usage.cachedTokens;
    if (action !== "compact") this.metrics.lastPromptTokens = usage.promptTokens;
    this.metrics.callCountToday += 1;
    this.metrics.actionCounts[action] = (this.metrics.actionCounts[action] || 0) + 1;
    this.metrics.history.push({
      ts: new Date().toISOString(),
      action,
      target,
      tokens: usage.totalTokens,
      cached: usage.cachedTokens,
      latencyMs,
    });
    if (this.metrics.history.length > 40) this.metrics.history.shift();
  }

  getMetrics() {
    this.resetIfNewDay();
    const { callCountToday, dailyTokens, dailyPromptTokens, dailyCachedTokens } = this.metrics;
    return {
      model: this.config.model,
      dailyTokens,
      dailyTokenLimit: this.maxContextTokens,
      lastPromptTokens: this.metrics.lastPromptTokens,
      maxContextTokens: this.maxContextTokens,
      callCountToday,
      avgTokens: callCountToday > 0 ? Math.round(dailyTokens / callCountToday) : 0,
      cacheRate: dailyPromptTokens > 0 ? Math.round((dailyCachedTokens / dailyPromptTokens) * 100) : 0,
      actionCounts: this.metrics.actionCounts,
      history: this.metrics.history,
    };
  }

  clearHistory() {
    this.history = [];
    this.metrics.lastPromptTokens = 0;
  }

  async chat(messages, { tools = [], maxTokens = 260, timeoutMs = 30000 } = {}) {
    const t0 = Date.now();
    const res = await fetch(`${this.config.baseUrl}/chat/completions`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Authorization: `Bearer ${this.config.apiKey}`,
        "x-opencode-session": this.config.sessionId,
      },
      signal: AbortSignal.timeout(timeoutMs),
      body: JSON.stringify({
        model: this.config.model,
        temperature: 0.4,
        max_tokens: maxTokens,
        reasoning_effort: "none",
        messages,
        ...(tools.length > 0 ? { tools, tool_choice: "auto" } : {}),
      }),
    });
    const latencyMs = Date.now() - t0;
    if (!res.ok) throw new Error(`LLM HTTP ${res.status}: ${(await res.text()).slice(0, 200)}`);

    const data = await res.json();
    const msg = data?.choices?.[0]?.message || {};
    const u = data?.usage || {};
    return {
      content: msg.content || null,
      toolCalls: Array.isArray(msg.tool_calls) ? msg.tool_calls : [],
      usage: {
        promptTokens: u.prompt_tokens || 0,
        completionTokens: u.completion_tokens || 0,
        totalTokens: u.total_tokens || 0,
        cachedTokens: u.prompt_tokens_details?.cached_tokens || 0,
      },
      latencyMs,
    };
  }

  async runTurn(userInput, toolbox, maxSteps = 5) {
    const systemMsg = { role: "system", content: buildSystemPrompt() };
    const turnMsgs = [{ role: "user", content: userInput }];
    let reply = "";

    for (let step = 1; step <= maxSteps; step++) {
      const res = await this.chat([systemMsg, ...this.history, ...turnMsgs], {
        tools: toolbox.schemas,
      });
      const names = res.toolCalls.map((c) => c.function?.name || "tool");
      this.recordUsage(res.usage, res.latencyMs, names[0] || "reply", names.join(","));
      this.onLog("BRAIN", `${names.join(",") || "reply"} | ${res.usage.totalTokens} tok (cache ${res.usage.cachedTokens}, ${res.latencyMs}ms)`);

      turnMsgs.push({
        role: "assistant",
        content: res.content,
        ...(res.toolCalls.length > 0 ? { tool_calls: res.toolCalls } : {}),
      });

      if (res.toolCalls.length === 0) {
        reply = (res.content || "").trim();
        break;
      }

      for (const call of res.toolCalls) {
        const fn = call.function?.name || "";
        const raw = call.function?.arguments || "{}";
        let desc = "";
        try { desc = JSON.parse(raw)?.description || ""; } catch {}
        const output = await toolbox.exec(fn, raw);
        const shortOut = output.length > 140 ? output.slice(0, 140) + "..." : output;
        this.onLog("ACT", `${desc ? `${desc} (${fn})` : fn} -> ${shortOut}`);
        turnMsgs.push({ role: "tool", tool_call_id: call.id, name: fn, content: output });
      }
    }

    this.history = [...this.history, ...turnMsgs];
    await this.compactIfNeeded();
    return reply;
  }

  findSafeSplit(keepRecent = 12) {
    let idx = this.history.length - keepRecent;
    if (idx <= 1) return -1;
    while (idx < this.history.length && this.history[idx].role !== "user") idx += 1;
    return idx >= this.history.length ? -1 : idx;
  }

  async compactIfNeeded(keepRecent = 12) {
    if (this.metrics.lastPromptTokens < Math.round(this.maxContextTokens * 0.8)) return;
    const splitAt = this.findSafeSplit(keepRecent);
    if (splitAt <= 1) {
      this.history = this.history.length > keepRecent ? this.history.slice(-keepRecent) : this.history;
      return;
    }

    const earlier = this.history.slice(0, splitAt);
    const recent = this.history.slice(splitAt);
    try {
      const res = await this.chat(
        [
          { role: "system", content: SUMMARY_PROMPT },
          ...earlier,
          { role: "user", content: "请总结以上较早的经历与发现。" },
        ],
        { maxTokens: 600, timeoutMs: 45000 }
      );
      this.recordUsage(res.usage, res.latencyMs, "compact", "context_summary");
      this.metrics.lastPromptTokens = 0;
      const summary = (res.content || "").trim();
      this.history = summary
        ? [{ role: "user", content: `${SUMMARY_PREFIX}\n${summary}` }, ...recent]
        : recent;
      this.onLog("SYS", `上下文触达压缩阈值，已自动摘要压缩 (${res.usage.totalTokens} tok)`);
    } catch {
      this.history = recent;
    }
  }
}

module.exports = { Brain };
