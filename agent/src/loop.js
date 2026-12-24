const { chat } = require("./llm");
const { buildSystemPrompt } = require("./prompt");
const { TOOL_SCHEMAS, executeTool } = require("./tools");

/**
 * Trim rolling conversation history while keeping assistant(tool_calls) + tool pairs intact.
 */
function trimHistory(history, maxMessages = 14) {
  if (history.length <= maxMessages) return history;
  let start = history.length - maxMessages;
  while (start < history.length && history[start].role !== "user") {
    start += 1;
  }
  return history.slice(start);
}

/**
 * Explicit mini-claude-code style Tool-Calling Agent Loop:
 *   1. Send [system, ...history, user] + TOOL_SCHEMAS to the LLM.
 *   2. If the LLM returns tool_calls, execute each tool and append role:"tool" results.
 *   3. Repeat until the LLM responds with plain text (no tool_calls) or maxSteps is reached.
 */
async function runAgentTurn({
  config,
  username,
  history,
  userInput,
  ctx,
  maxSteps = 5,
  onStep,
  onToolResult,
  onUsage,
}) {
  const systemMessage = {
    role: "system",
    content: buildSystemPrompt(username),
  };

  const newMessages = [{ role: "user", content: userInput }];

  for (let step = 1; step <= maxSteps; step++) {
    const response = await chat({
      config,
      messages: [systemMessage, ...history, ...newMessages],
      tools: TOOL_SCHEMAS,
    });

    const toolNames = response.toolCalls.map((c) => c.function?.name || "tool");
    onUsage?.(response.usage, response.latencyMs, toolNames[0] || "reply", toolNames.join(","));

    const assistantMsg = {
      role: "assistant",
      content: response.content,
      ...(response.toolCalls.length > 0 ? { tool_calls: response.toolCalls } : {}),
    };
    newMessages.push(assistantMsg);

    if (response.toolCalls.length === 0) {
      return {
        reply: (response.content || "").trim(),
        newMessages,
        steps: step,
      };
    }

    onStep?.({ step, text: response.content, toolCalls: response.toolCalls });

    for (const call of response.toolCalls) {
      const fnName = call.function?.name || "";
      const fnArgs = call.function?.arguments || "{}";
      const output = await executeTool(fnName, fnArgs, ctx);
      onToolResult?.(fnName, output);
      newMessages.push({
        role: "tool",
        tool_call_id: call.id,
        name: fnName,
        content: output,
      });
    }
  }

  return {
    reply: "本轮连续行动已达上限，稍后继续。",
    newMessages,
    steps: maxSteps,
  };
}

module.exports = { runAgentTurn, trimHistory };
