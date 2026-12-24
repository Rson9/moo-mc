const http = require("http");
const mineflayer = require("mineflayer");
const { pathfinder, Movements } = require("mineflayer-pathfinder");
const pvp = require("mineflayer-pvp").plugin;
const { startFirstPersonViewer } = require("./viewer");
const { HOSTILE_NAMES } = require("./world");
const { runAgentTurn } = require("./loop");
const { compactHistory } = require("./compact");
const { MarkStore } = require("./marks");
const { buildHeartbeat } = require("./sense");
const { pollServerTelemetry } = require("./rcon");

const CFG = {
  host: process.env.MC_HOST || "viaproxy",
  port: Number(process.env.MC_PORT || 25568),
  version: process.env.MC_VERSION || "1.20.1",
  username: process.env.MC_USERNAME || "Moo_Agent",
  authPass: process.env.BOT_AUTH_PASS || "MooAgent2026",
  baseUrl: (process.env.OPENAI_BASE_URL || "https://opencode.ai/zen/go/v1").replace(/\/$/, ""),
  model: process.env.OPENAI_MODEL || "deepseek-v4.1-flash",
  apiKey: process.env.OPENAI_API_KEY || "",
  sessionId: process.env.OPENCODE_SESSION || "moo-agent-session-1",
  // 0 = full speed (no idle throttling); -1 = adaptive
  thinkIntervalSec: Number(process.env.THINK_INTERVAL_SEC ?? 0),
  maxContextTokens: Number(process.env.MAX_CONTEXT_TOKENS || 250000),
  apiPort: Number(process.env.API_PORT || 18081),
  viewerPort: Number(process.env.VIEWER_PORT || 3007),
};

// Usage / metrics tracker
const metrics = {
  day: new Date().toISOString().slice(0, 10),
  dailyTokens: 0,
  dailyPromptTokens: 0,
  dailyCachedTokens: 0,
  lastPromptTokens: 0,
  callCountToday: 0,
  actionCounts: {},
  history: [],
};

function resetMetricsIfNewDay() {
  const today = new Date().toISOString().slice(0, 10);
  if (today !== metrics.day) {
    metrics.day = today;
    metrics.dailyTokens = 0;
    metrics.dailyPromptTokens = 0;
    metrics.dailyCachedTokens = 0;
    metrics.callCountToday = 0;
    metrics.actionCounts = {};
  }
}

function recordUsage(usage, latencyMs, action, target) {
  resetMetricsIfNewDay();
  metrics.dailyTokens += usage.totalTokens;
  metrics.dailyPromptTokens += usage.promptTokens;
  metrics.dailyCachedTokens += usage.cachedTokens;
  if (action !== "compact") {
    metrics.lastPromptTokens = usage.promptTokens;
  }
  metrics.callCountToday += 1;
  metrics.actionCounts[action] = (metrics.actionCounts[action] || 0) + 1;
  metrics.history.push({
    ts: new Date().toISOString(),
    action,
    target,
    tokens: usage.totalTokens,
    cached: usage.cachedTokens,
    latencyMs,
  });
  if (metrics.history.length > 40) metrics.history.shift();
}

function getBrainMetrics() {
  resetMetricsIfNewDay();
  const avgTokens = metrics.callCountToday > 0 ? Math.round(metrics.dailyTokens / metrics.callCountToday) : 0;
  const cacheRate = metrics.dailyPromptTokens > 0 ? Math.round((metrics.dailyCachedTokens / metrics.dailyPromptTokens) * 100) : 0;
  return {
    model: CFG.model,
    dailyTokens: metrics.dailyTokens,
    dailyTokenLimit: CFG.maxContextTokens,
    lastPromptTokens: metrics.lastPromptTokens,
    maxContextTokens: CFG.maxContextTokens,
    callCountToday: metrics.callCountToday,
    avgTokens,
    cacheRate,
    actionCounts: metrics.actionCounts,
    history: metrics.history,
  };
}

let paused = false;
let online = false;
let viewerReady = false;
let viewerHandle = null;
let currentAction = "初始化中";
let botRef = null;
let logs = [];
let pendingInputs = [];
let recentSummary = [];
let loopHistory = [];
const markStore = new MarkStore();
let lastDashboardSeenAt = 0;
let currentModeLabel = "后台巡航";
let wakeIfIdleFn = null;
let triggerNowFn = null;
let serverTelemetry = {
  updatedAt: null, tps: null, mspt: null, p95Mspt: null,
  dayTick: null, villagers: 0, ironGolems: 0, production: [],
};

function pushLog(level, msg) {
  const entry = { ts: new Date().toISOString(), level, msg };
  logs.push(entry);
  if (logs.length > 150) logs.shift();
  console.log(`[${entry.ts}] [${level}] ${msg}`);
}

setInterval(async () => {
  try { serverTelemetry = await pollServerTelemetry(); } catch {}
}, 15000);
setTimeout(() => pollServerTelemetry().then((t) => { serverTelemetry = t; }).catch(() => {}), 3000);

function getSnapshot() {
  const bot = botRef;
  const pos = bot?.entity?.position;
  const isNight = bot?.time ? (bot.time.timeOfDay >= 12500 && bot.time.timeOfDay <= 23500) : false;
  const players = (bot && pos) ? Object.values(bot.players)
    .filter((p) => p.username !== bot.username && p.entity)
    .map((p) => ({
      name: p.username,
      type: "player",
      pos: [Math.round(p.entity.position.x), Math.round(p.entity.position.y), Math.round(p.entity.position.z)],
      dist: Math.round(p.entity.position.distanceTo(pos)),
    })) : [];
  const hostiles = (bot && pos) ? Object.values(bot.entities)
    .filter((e) => e && HOSTILE_NAMES.has(e.name) && e.position.distanceTo(pos) <= 24)
    .map((e) => ({
      name: e.name,
      type: "hostile",
      pos: [Math.round(e.position.x), Math.round(e.position.y), Math.round(e.position.z)],
      dist: Math.round(e.position.distanceTo(pos)),
    }))
    .slice(0, 12) : [];
  const nearbyEntities = (bot && pos) ? Object.values(bot.entities)
    .filter((e) => e && e.id !== bot.entity.id && (e.type === "mob" || e.type === "player" || e.type === "animal" || e.type === "hostile") && e.position.distanceTo(pos) <= 24)
    .map((e) => {
      const label = e.type === "player" ? (e.username || "player") : (e.name || "mob");
      const kind = e.type === "player" ? "player" : (HOSTILE_NAMES.has(e.name) ? "hostile" : "mob");
      return {
        name: label,
        type: kind,
        pos: [Math.round(e.position.x), Math.round(e.position.y), Math.round(e.position.z)],
        dist: Math.round(e.position.distanceTo(pos)),
      };
    })
    .sort((a, b) => a.dist - b.dist)
    .slice(0, 18) : [];
  const inv = {};
  if (bot?.inventory) {
    for (const item of bot.inventory.items()) {
      inv[item.name] = (inv[item.name] || 0) + item.count;
    }
  }
  const yawDeg = bot?.entity ? Math.round((bot.entity.yaw * 180) / Math.PI) : null;
  const pitchDeg = bot?.entity ? Math.round((bot.entity.pitch * 180) / Math.PI) : null;
  return {
    agent: {
      online,
      paused,
      viewerReady,
      username: CFG.username,
      thinkIntervalSec: CFG.thinkIntervalSec,
      currentAction,
      pos: pos ? [Math.round(pos.x), Math.round(pos.y), Math.round(pos.z)] : null,
      gameMode: bot?.game?.gameMode || null,
      yaw: yawDeg,
      pitch: pitchDeg,
      dimension: bot?.game?.dimension || null,
      hp: Math.round(bot?.health || 0),
      food: Math.round(bot?.food || 0),
      time: isNight ? "night" : "day",
      players,
      hostiles,
      nearbyEntities,
      inv,
      recent: recentSummary,
    },
    brain: getBrainMetrics(),
    server: serverTelemetry,
    logs: logs.slice(-80),
  };
}

function startBot() {
  pushLog("SYS", `正在连接 ${CFG.username} -> ${CFG.host}:${CFG.port} (${CFG.version})...`);
  const bot = mineflayer.createBot({
    host: CFG.host,
    port: CFG.port,
    username: CFG.username,
    version: CFG.version,
    auth: "offline",
  });
  botRef = bot;

  const origWrite = bot._client.write.bind(bot._client);
  bot._client.write = (name, params) => {
    if (String(name).includes("resource_pack")) return;
    return origWrite(name, params);
  };

  bot.loadPlugin(pathfinder);
  bot.loadPlugin(pvp);

  let busy = false;
  let thinkTimer = null;
  let waitingLongIdle = false;
  let initialized = false;
  let awayTurns = 0;

  function isActiveAudience() {
    const hasPlayers = bot?.players
      ? Object.values(bot.players).some((p) => p.username !== bot.username && p.entity)
      : false;
    const hasViewer = Date.now() - lastDashboardSeenAt < 30000;
    return hasPlayers || hasViewer;
  }

  function nextDelayMs() {
    if (CFG.thinkIntervalSec >= 0) {
      currentModeLabel = CFG.thinkIntervalSec === 0 ? "固定全速" : `固定 ${CFG.thinkIntervalSec}s`;
      waitingLongIdle = false;
      return Math.max(250, CFG.thinkIntervalSec * 1000);
    }
    if (isActiveAudience()) {
      currentModeLabel = "活跃跟拍 (0.5-2.5s)";
      waitingLongIdle = false;
      return Math.round(500 + Math.random() * 2000);
    }
    currentModeLabel = "后台巡航 (10-20s)";
    waitingLongIdle = true;
    return Math.round(10000 + Math.random() * 10000);
  }

  function scheduleNext(delayMs) {
    if (thinkTimer) clearTimeout(thinkTimer);
    thinkTimer = setTimeout(() => {
      waitingLongIdle = false;
      runLoopTurn().catch((e) => pushLog("ERR", e.message));
    }, delayMs);
  }

  wakeIfIdleFn = () => {
    if (waitingLongIdle && !busy && !paused && CFG.thinkIntervalSec < 0) {
      waitingLongIdle = false;
      currentModeLabel = "活跃跟拍 (0.5-2.5s)";
      scheduleNext(300);
    }
  };

  async function runLoopTurn(forcedPrompt = null) {
    if (busy || !bot.entity) return;
    if (paused && !forcedPrompt) {
      currentAction = "已暂停";
      scheduleNext(3000);
      return;
    }
    resetMetricsIfNewDay();
    if (!CFG.apiKey) {
      currentAction = "未配置 API Key";
      scheduleNext(30000);
      return;
    }

    busy = true;
    try {
      const pulse = buildHeartbeat(bot);
      if (pulse.distFromHome > 55) awayTurns += 1;
      else awayTurns = 0;
      const homeNudge =
        awayTurns >= 16
          ? "\n提示：你已经在野外离家 Moo 镇较久了，请尽快回 Moo 镇（304, 66, -468）存货、休息或巡视家园。"
          : pulse.distFromHome > 55 && pulse.time === "night"
          ? "\n提示：天黑了且你还在城外，记得回 Moo 镇（304, 66, -468）睡床过夜。"
          : "";
      const queued = pendingInputs.splice(0, 5);
      const userInput = forcedPrompt
        ? `状态：${JSON.stringify(pulse)}\n玩家指令：${forcedPrompt}`
        : queued.length > 0
        ? `状态：${JSON.stringify(pulse)}\n收到消息：\n${queued.join("\n")}`
        : `状态：${JSON.stringify(pulse)}${homeNudge}\n自由决定你现在想做什么。`;

      const llmCfg = {
        baseUrl: CFG.baseUrl,
        model: CFG.model,
        apiKey: CFG.apiKey,
        sessionId: CFG.sessionId,
      };

      const result = await runAgentTurn({
        config: llmCfg,
        history: loopHistory,
        userInput,
        ctx: {
          bot,
          marks: markStore,
          setAction: (label) => { currentAction = label; },
        },
        maxSteps: 5,
        onUsage: (usage, latencyMs, act, tgt) => {
          recordUsage(usage, latencyMs, act, tgt);
          pushLog("BRAIN", `${tgt || act} | ${usage.totalTokens} tok (cache ${usage.cachedTokens}, ${latencyMs}ms)`);
        },
        onToolResult: (toolName, desc, output) => {
          const shortOut = String(output).length > 140 ? String(output).slice(0, 140) + "..." : String(output);
          pushLog("ACT", `${desc ? `${desc} (${toolName})` : toolName} -> ${shortOut}`);
        },
      });

      loopHistory = await compactHistory({
        config: llmCfg,
        history: [...loopHistory, ...result.newMessages],
        lastPromptTokens: metrics.lastPromptTokens,
        maxContextTokens: CFG.maxContextTokens,
        keepRecent: 12,
        onUsage: (usage, latencyMs, act, tgt) => {
          recordUsage(usage, latencyMs, act, tgt);
          metrics.lastPromptTokens = 0;
          pushLog("SYS", `上下文触达压缩阈值，已自动摘要压缩 (${usage.totalTokens} tok)`);
        },
      });

      if (result.reply) {
        recentSummary.push(result.reply);
        if (recentSummary.length > 6) recentSummary.shift();
        pushLog("SYS", result.reply);
      }
    } catch (e) {
      pushLog("ERR", "Loop 执行异常: " + e.message);
      if (/HTTP 400|context|length|token/i.test(e.message)) {
        loopHistory = [];
        metrics.lastPromptTokens = 0;
        pushLog("WARN", "检测到上下文格式或长度错误，已清空历史重试");
      }
      busy = false;
      scheduleNext(4000);
      return;
    } finally {
      if (busy) {
        busy = false;
        const delay = nextDelayMs();
        if (!paused && CFG.thinkIntervalSec > 0) {
          currentAction = `待机冷却 (${CFG.thinkIntervalSec}s)`;
        }
        scheduleNext(delay);
      }
    }
  }

  triggerNowFn = (promptText = null) => {
    if (promptText) return runLoopTurn(promptText);
    scheduleNext(100);
  };

  function ensureInit() {
    if (initialized || !bot.entity) return;
    initialized = true;
    bot.removeListener("health", ensureInit);
    bot.removeListener("move", ensureInit);
    online = true;
    currentAction = "已进服就绪";
    pushLog("SYS", `Moo_Agent 已进入 Moo Town! 坐标=${bot.entity.position.toString()}`);
    const mcData = require("minecraft-data")(bot.version);
    const movements = new Movements(bot, mcData);
    movements.canDig = false;
    movements.allow1by1towers = false;
    movements.allowSprinting = false;
    movements.allowParkour = false;
    movements.canOpenDoors = true;
    movements.maxDropDown = 2;
    bot.pathfinder.setMovements(movements);
    try {
      viewerHandle = startFirstPersonViewer(bot, {
        port: CFG.viewerPort,
        viewDistance: Number(process.env.VIEWER_DISTANCE || 4),
        prefix: "/viewer",
      });
      viewerReady = true;
      pushLog("SYS", `第一人称 3D 渲染服务已启动 :${CFG.viewerPort}/viewer/`);
    } catch (e) {
      viewerReady = false;
      pushLog("WARN", `3D 渲染服务启动失败: ${e.message}`);
    }
    scheduleNext(3000);
  }
  bot.once("spawn", ensureInit);
  bot.on("health", ensureInit);
  bot.on("move", ensureInit);

  let lastAuthAt = 0;
  bot.on("messagestr", (msg) => {
    const lower = msg.toLowerCase();
    const now = Date.now();
    if (now - lastAuthAt < 4000) return;
    if (lower.includes("/register")) {
      lastAuthAt = now;
      pushLog("AUTH", "EasyAuth 请求注册 -> 自动执行 /register");
      bot.chat(`/register ${CFG.authPass} ${CFG.authPass}`);
    } else if (lower.includes("/login")) {
      lastAuthAt = now;
      pushLog("AUTH", "EasyAuth 请求登录 -> 自动执行 /login");
      bot.chat(`/login ${CFG.authPass}`);
    }
  });

  bot.on("chat", (username, message) => {
    if (username === bot.username) return;
    pushLog("CHAT", `<${username}> ${message}`);
    pendingInputs.push(`${username} 说：${message}`);
    if (!busy && !paused) scheduleNext(500);
  });

  bot.on("kicked", (reason) => pushLog("WARN", "被踢出: " + JSON.stringify(reason).slice(0, 200)));
  bot.on("error", (err) => pushLog("ERR", "连接错误: " + err.message));
  bot.on("end", (reason) => {
    online = false;
    viewerReady = false;
    try { viewerHandle?.close?.(); } catch {}
    viewerHandle = null;
    currentAction = "断线重连中...";
    pushLog("SYS", `连接断开 (${reason})，12秒后重连...`);
    if (thinkTimer) clearTimeout(thinkTimer);
    setTimeout(startBot, 12000);
  });
}

const QUICK_PROMPTS = {
  patrol: () => "四处观察一下周围环境，挑个有意思的方向去逛逛",
  collect_farms: () => "找找附近有没有箱子或农田，过去看看里面有什么物资",
  deposit_storage: () => "找个附近的箱子，把背包里多余的杂物存进去",
  fight: () => "看看附近有没有威胁到你的敌对怪物，有的话清理一下",
  rest: () => "在附近轻松漫步张望一下，如果天黑且附近有床也可以去睡一觉",
};

const server = http.createServer((req, res) => {
  res.setHeader("Content-Type", "application/json; charset=utf-8");
  res.setHeader("Access-Control-Allow-Origin", "*");
  res.setHeader("Access-Control-Allow-Methods", "GET,POST,OPTIONS");
  res.setHeader("Access-Control-Allow-Headers", "Content-Type");
  if (req.method === "OPTIONS") { res.writeHead(204); return res.end(); }

  if (req.method === "GET" && (req.url === "/api/overview" || req.url === "/api/state")) {
    lastDashboardSeenAt = Date.now();
    if (wakeIfIdleFn) wakeIfIdleFn();
    return res.end(JSON.stringify(getSnapshot()));
  }
  if (req.method === "POST") {
    let body = "";
    req.on("data", (c) => body += c);
    req.on("end", () => {
      try {
        const data = JSON.parse(body || "{}");
        if (req.url === "/api/control") {
          if (typeof data.paused === "boolean") {
            paused = data.paused;
            pushLog("CTRL", paused ? "面板暂停自主行动" : "面板恢复自主行动");
          }
          if (Number(data.thinkIntervalSec) >= -1 && Number(data.thinkIntervalSec) <= 600) {
            CFG.thinkIntervalSec = Number(data.thinkIntervalSec);
            pushLog(
              "CTRL",
              CFG.thinkIntervalSec < 0
                ? "切换为自适应变频（有人看 0.5-2.5s / 后台 10-20s）"
                : CFG.thinkIntervalSec === 0
                ? "已关闭待机冷却（固定全速）"
                : `决策间隔调整为 ${CFG.thinkIntervalSec}s`
            );
          }
          if (Number(data.maxContextTokens) >= 16000 && Number(data.maxContextTokens) <= 500000) {
            CFG.maxContextTokens = Number(data.maxContextTokens);
            pushLog("CTRL", `上下文压缩上限调整为 ${CFG.maxContextTokens} tok`);
          }
          if (data.triggerNow && triggerNowFn) {
            pushLog("CTRL", "手动触发新一轮 Agent Loop");
            triggerNowFn(null);
          }
          return res.end(JSON.stringify({ ok: true }));
        }
        if (req.url === "/api/action") {
          const fn = QUICK_PROMPTS[data.action];
          const promptText = fn ? fn(data.target) : `执行：${data.action} ${data.target || ""}`;
          pushLog("CTRL", `快捷指令 -> ${promptText}`);
          pendingInputs.push(`minorcell(快捷指令): ${promptText}`);
          if (botRef?.pathfinder) botRef.pathfinder.setGoal(null);
          if (triggerNowFn) triggerNowFn(null);
          return res.end(JSON.stringify({ ok: true }));
        }
        if (req.url === "/api/command") {
          const text = String(data.text || "").trim();
          if (text) {
            pushLog("CMD", `面板指令: ${text}`);
            pendingInputs.push(`minorcell(面板指令): ${text}`);
            if (botRef?.pathfinder) botRef.pathfinder.setGoal(null);
            if (triggerNowFn) triggerNowFn(null);
          }
          return res.end(JSON.stringify({ ok: true }));
        }
      } catch (e) {
        res.writeHead(400);
        return res.end(JSON.stringify({ ok: false, error: e.message }));
      }
      res.writeHead(404);
      res.end(JSON.stringify({ ok: false }));
    });
    return;
  }
  res.writeHead(404);
  res.end(JSON.stringify({ error: "not_found" }));
});

server.listen(CFG.apiPort, "0.0.0.0", () => {
  pushLog("SYS", `Moo_Agent 遥测与控制 API 已监听 :${CFG.apiPort}`);
});

startBot();
