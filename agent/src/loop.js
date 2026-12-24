const { chat } = require("./llm");
const { buildSystemPrompt } = require("./prompt");
const { TOOL_SCHEMAS, executeTool } = require("./tools");

async function runAgentTurn({
  config,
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
    content: buildSystemPrompt(),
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
      let desc = "";
      try { desc = JSON.parse(fnArgs)?.description || ""; } catch {}
      const output = await executeTool(fnName, fnArgs, ctx);
      onToolResult?.(fnName, desc, output);
      newMessages.push({
        role: "tool",
        tool_call_id: call.id,
        name: fnName,
        content: output,
      });
    }
  }

  return {
    reply: "",
    newMessages,
    steps: maxSteps,
  };
}

module.exports = { runAgentTurn };
