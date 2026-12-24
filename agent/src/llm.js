async function chat({ config, messages, tools, maxTokens = 260, timeoutMs = 30000 }) {
  const t0 = Date.now();
  const res = await fetch(`${config.baseUrl}/chat/completions`, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Authorization: `Bearer ${config.apiKey}`,
      "x-opencode-session": config.sessionId,
    },
    signal: AbortSignal.timeout(timeoutMs),
    body: JSON.stringify({
      model: config.model,
      temperature: 0.4,
      max_tokens: maxTokens,
      reasoning_effort: "none",
      messages,
      ...(tools && tools.length > 0 ? { tools, tool_choice: "auto" } : {}),
    }),
  });
  const latencyMs = Date.now() - t0;

  if (!res.ok) {
    throw new Error(`LLM HTTP ${res.status}: ${(await res.text()).slice(0, 200)}`);
  }

  const data = await res.json();
  const msg = data?.choices?.[0]?.message || {};
  const usage = data?.usage || {};

  return {
    content: msg.content || null,
    toolCalls: Array.isArray(msg.tool_calls) ? msg.tool_calls : [],
    usage: {
      promptTokens: usage.prompt_tokens || 0,
      completionTokens: usage.completion_tokens || 0,
      totalTokens: usage.total_tokens || 0,
      cachedTokens: usage.prompt_tokens_details?.cached_tokens || 0,
    },
    latencyMs,
  };
}

module.exports = { chat };
