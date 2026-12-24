class Brain {
  constructor(cfg) {
    this.cfg = cfg;
    this.tokenDay = new Date().toISOString().slice(0, 10);
    this.dailyTokens = 0;
    this.dailyCachedTokens = 0;
    this.dailyPromptTokens = 0;
    this.callCountToday = 0;
    this.history = []; // last 40 calls
    this.actionCounts = {};
  }

  resetIfNewDay() {
    const today = new Date().toISOString().slice(0, 10);
    if (today !== this.tokenDay) {
      this.tokenDay = today;
      this.dailyTokens = 0;
      this.dailyCachedTokens = 0;
      this.dailyPromptTokens = 0;
      this.callCountToday = 0;
      this.actionCounts = {};
    }
  }

  getMetrics() {
    this.resetIfNewDay();
    const avgTokens = this.callCountToday > 0 ? Math.round(this.dailyTokens / this.callCountToday) : 0;
    const cacheRate = this.dailyPromptTokens > 0 ? Math.round((this.dailyCachedTokens / this.dailyPromptTokens) * 100) : 0;
    return {
      model: this.cfg.model,
      dailyTokens: this.dailyTokens,
      dailyTokenLimit: this.cfg.dailyTokenLimit,
      callCountToday: this.callCountToday,
      avgTokens,
      cacheRate,
      actionCounts: this.actionCounts,
      history: this.history,
    };
  }

  async decide(stateObj) {
    this.resetIfNewDay();
    if (!this.cfg.apiKey || this.dailyTokens >= this.cfg.dailyTokenLimit) {
      return { action: "patrol", target: "plaza", say: "", meta: { skipped: true, tokens: 0, latencyMs: 0 } };
    }

    const sys = [
      "你是Moo Town自主管家Moo_Agent。关闭思考，直接返回精简JSON行动：",
      '{"action":"patrol|collect_farms|deposit_storage|fight|follow|rest|chat","target":"参数","say":"可选简短中文发言,无玩家时留空"}',
      "patrol的target: plaza/north_gate/south_gate/west_gate/east_gate/farm/pasture/storage/home；follow用玩家名。",
      "规则：14格内有敌对怪优先fight；有玩家聊天优先回应或执行；背包农牧品超20个去deposit_storage；平时交替patrol、collect_farms、rest。",
    ].join("\n");

    const t0 = Date.now();
    const res = await fetch(`${this.cfg.baseUrl}/chat/completions`, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Authorization: `Bearer ${this.cfg.apiKey}`,
        "x-opencode-session": this.cfg.sessionId,
      },
      body: JSON.stringify({
        model: this.cfg.model,
        temperature: 0.4,
        max_tokens: 90,
        reasoning_effort: "none",
        response_format: { type: "json_object" },
        messages: [
          { role: "system", content: sys },
          { role: "user", content: JSON.stringify(stateObj) },
        ],
      }),
    });
    const latencyMs = Date.now() - t0;

    if (!res.ok) {
      throw new Error(`LLM HTTP ${res.status}: ${(await res.text()).slice(0, 200)}`);
    }
    const data = await res.json();
    const usage = data?.usage || {};
    const total = usage.total_tokens || 0;
    const prompt = usage.prompt_tokens || 0;
    const cached = usage.prompt_tokens_details?.cached_tokens || 0;

    this.dailyTokens += total;
    this.dailyPromptTokens += prompt;
    this.dailyCachedTokens += cached;
    this.callCountToday += 1;

    const raw = data?.choices?.[0]?.message?.content || "{}";
    let parsed;
    try {
      parsed = JSON.parse(raw);
    } catch {
      const m = raw.match(/\{[\s\S]*\}/);
      parsed = m ? JSON.parse(m[0]) : { action: "rest", target: "", say: "" };
    }
    const act = parsed.action || "rest";
    this.actionCounts[act] = (this.actionCounts[act] || 0) + 1;

    const rec = {
      ts: new Date().toISOString(),
      action: act,
      target: String(parsed.target || ""),
      tokens: total,
      cached,
      latencyMs,
    };
    this.history.push(rec);
    if (this.history.length > 40) this.history.shift();

    return { ...parsed, meta: rec };
  }
}

module.exports = { Brain };
