const { MooAgent } = require("./agent");

const agent = new MooAgent({
  host: process.env.MC_HOST || "viaproxy",
  port: Number(process.env.MC_PORT || 25568),
  version: process.env.MC_VERSION || "1.20.1",
  username: process.env.MC_USERNAME || "Moo_Agent",
  authPass: process.env.BOT_AUTH_PASS || "MooAgent2026",
  baseUrl: (process.env.OPENAI_BASE_URL || "https://opencode.ai/zen/go/v1").replace(/\/$/, ""),
  model: process.env.OPENAI_MODEL || "deepseek-v4.1-flash",
  apiKey: process.env.OPENAI_API_KEY || "",
  sessionId: process.env.OPENCODE_SESSION || "moo-agent-session-1",
  thinkIntervalSec: Number(process.env.THINK_INTERVAL_SEC ?? 0),
  maxContextTokens: Number(process.env.MAX_CONTEXT_TOKENS || 250000),
  apiPort: Number(process.env.API_PORT || 18081),
  viewerPort: Number(process.env.VIEWER_PORT || 3007),
  viewerDistance: Number(process.env.VIEWER_DISTANCE || 4),
});

agent.start();
