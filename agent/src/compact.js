const { chat } = require("./llm");

const SUMMARY_PREFIX = "[上下文摘要]";
const SUMMARY_PROMPT = [
  "请为接手后续行动的模型生成一份简洁、结构清晰的中文上下文摘要，不要继续执行任务。",
  "保留：玩家交代过的目标与偏好、你已经探索并发现的重要地点与箱子、已完成的行动、未完成事项。",
  "合并已有的上下文摘要，区分历史观察与当前状态，不要编造或把失败写成已完成。",
  "仅输出纯文本摘要（不超过 350 字），不调用工具。",
].join("\n");

function findSafeSplitIndex(history, keepRecent) {
  let idx = history.length - keepRecent;
  if (idx <= 1) return -1;
  while (idx < history.length && history[idx].role !== "user") {
    idx += 1;
  }
  return idx >= history.length ? -1 : idx;
}

function trimHistory(history, keepRecent = 12) {
  if (history.length <= keepRecent) return history;
  const idx = findSafeSplitIndex(history, keepRecent);
  return idx === -1 ? [] : history.slice(idx);
}

/**
 * Token-driven atomic context compaction:
 * Only compacts when the live prompt token count reaches the compaction threshold
 * (default: 80% of 250,000 max context tokens = 200,000 tokens).
 * Keeps full prefix cache intact until compaction is actually needed.
 */
async function compactHistory({
  config,
  history,
  lastPromptTokens = 0,
  maxContextTokens = 250000,
  keepRecent = 12,
  onUsage,
}) {
  const triggerAt = Math.round(maxContextTokens * 0.8);
  if (lastPromptTokens < triggerAt) return history;

  const splitAt = findSafeSplitIndex(history, keepRecent);
  if (splitAt <= 1) return trimHistory(history, keepRecent);

  const earlier = history.slice(0, splitAt);
  const recent = history.slice(splitAt);

  try {
    const res = await chat({
      config,
      messages: [
        { role: "system", content: SUMMARY_PROMPT },
        ...earlier,
        { role: "user", content: "请总结以上较早的经历与发现。" },
      ],
      tools: [],
      maxTokens: 600,
      timeoutMs: 45000,
    });
    onUsage?.(res.usage, res.latencyMs, "compact", "context_summary");
    const summary = (res.content || "").trim();
    if (!summary) return trimHistory(history, keepRecent);
    return [{ role: "user", content: `${SUMMARY_PREFIX}\n${summary}` }, ...recent];
  } catch {
    return trimHistory(history, keepRecent);
  }
}

module.exports = { compactHistory, trimHistory, SUMMARY_PREFIX };
