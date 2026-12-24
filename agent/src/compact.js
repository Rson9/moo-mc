const { chat } = require("./llm");

const SUMMARY_PREFIX = "[上下文摘要]";
const SUMMARY_PROMPT = [
  "请为接手后续行动的模型生成一份简洁、结构清晰的中文上下文摘要，不要继续执行任务。",
  "保留：玩家交代过的目标与偏好、你已经探索并发现的重要地点与箱子、已完成的行动、未完成事项。",
  "合并已有的上下文摘要，区分历史观察与当前状态，不要编造或把失败写成已完成。",
  "仅输出纯文本摘要（不超过 220 字），不调用工具。",
].join("\n");

function findSafeSplitIndex(history, keepRecent) {
  let idx = history.length - keepRecent;
  if (idx <= 1) return -1;
  while (idx < history.length && history[idx].role !== "user") {
    idx += 1;
  }
  return idx >= history.length ? -1 : idx;
}

function trimHistory(history, maxMessages = 14) {
  if (history.length <= maxMessages) return history;
  const idx = findSafeSplitIndex(history, maxMessages);
  return idx === -1 ? [] : history.slice(idx);
}

/**
 * Spider-style atomic context compaction:
 * Summarizes earlier turns into a single compact memory block while keeping recent turns intact.
 * Never discards messages if compaction fails.
 */
async function compactHistory({ config, history, maxMessages = 18, keepRecent = 8, onUsage }) {
  if (history.length < maxMessages) return history;
  const splitAt = findSafeSplitIndex(history, keepRecent);
  if (splitAt <= 1) return trimHistory(history, maxMessages);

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
    });
    onUsage?.(res.usage, res.latencyMs, "compact", "context_summary");
    const summary = (res.content || "").trim();
    if (!summary) return trimHistory(history, maxMessages);
    return [{ role: "assistant", content: `${SUMMARY_PREFIX}\n${summary}` }, ...recent];
  } catch {
    return trimHistory(history, maxMessages);
  }
}

module.exports = { compactHistory, trimHistory, SUMMARY_PREFIX };
