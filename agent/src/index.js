const http = require("http");
const mineflayer = require("mineflayer");
const { pathfinder, Movements, goals } = require("mineflayer-pathfinder");
const pvp = require("mineflayer-pvp").plugin;
const { startFirstPersonViewer } = require("./viewer");
const { LANDMARKS, FARM_CHESTS, STORAGE_CHEST, HOSTILE_NAMES } = require("./world");
const { Brain } = require("./brain");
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
  thinkIntervalSec: Number(process.env.THINK_INTERVAL_SEC || 90),
  dailyTokenLimit: Number(process.env.DAILY_TOKEN_LIMIT || 150000),
  apiPort: Number(process.env.API_PORT || 18081),
  viewerPort: Number(process.env.VIEWER_PORT || 3007),
};

const brain = new Brain(CFG);
let paused = false;
let online = false;
let viewerReady = false;
let viewerHandle = null;
let currentAction = "初始化中";
let botRef = null;
let logs = [];
let pendingChats = [];
let recentSummary = [];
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
  try {
    serverTelemetry = await pollServerTelemetry();
  } catch {}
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
    brain: brain.getMetrics(),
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
  let initialized = false;

  function record(line) {
    recentSummary.push(line);
    if (recentSummary.length > 6) recentSummary.shift();
  }

  function scheduleThink(delayMs) {
    if (thinkTimer) clearTimeout(thinkTimer);
    thinkTimer = setTimeout(() => runCycle().catch((e) => pushLog("ERR", e.message)), delayMs);
  }

  async function gotoPos(x, y, z, range = 2, timeoutMs = 25000) {
    const goal = new goals.GoalNear(x, y, z, range);
    return new Promise((resolve) => {
      let done = false;
      const finish = (ok) => {
        if (done) return;
        done = true;
        clearTimeout(t);
        bot.removeListener("goal_reached", onReached);
        bot.pathfinder.setGoal(null);
        resolve(ok);
      };
      const onReached = () => finish(true);
      const t = setTimeout(() => finish(false), timeoutMs);
      bot.once("goal_reached", onReached);
      bot.pathfinder.setGoal(goal);
    });
  }

  async function equipBestWeapon() {
    const sword = bot.inventory.items().find((i) => i.name.includes("sword"));
    if (sword) await bot.equip(sword, "hand").catch(() => {});
  }

  async function collectFarms() {
    let taken = 0;
    for (const fc of FARM_CHESTS.filter((c) => !c.rconOnly)) {
      currentAction = `前往 ${fc.name} 收货`;
      await gotoPos(fc.pos.x, fc.pos.y + 1, fc.pos.z, 3, 20000);
      const block = bot.blockAt(fc.pos);
      if (!block || !block.name.includes("chest")) continue;
      try {
        const chest = await bot.openContainer(block);
        for (const item of chest.containerItems()) {
          await chest.withdraw(item.type, null, item.count).catch(() => {});
          taken += item.count;
        }
        chest.close();
      } catch {}
    }
    record(`收菜(${taken}件)`);
    pushLog("ACT", `农场巡收完成，收取 ${taken} 件物资`);
  }

  async function depositStorage() {
    currentAction = "前往西南大仓库存货";
    await gotoPos(STORAGE_CHEST.x + 1, STORAGE_CHEST.y, STORAGE_CHEST.z, 2, 20000);
    const block = bot.blockAt(STORAGE_CHEST);
    if (!block || !block.name.includes("chest")) {
      record("未找到仓库箱");
      return;
    }
    let put = 0;
    try {
      const chest = await bot.openContainer(block);
      for (const item of bot.inventory.items()) {
        if (item.name.includes("sword") || item.name.includes("pickaxe") || item.name.includes("beef") || item.name.includes("bread")) continue;
        await chest.deposit(item.type, null, item.count).catch(() => {});
        put += item.count;
      }
      chest.close();
    } catch {}
    record(`入库(${put}件)`);
    pushLog("ACT", `物资入库完成，存入 ${put} 件`);
  }

  async function fightNearest() {
    const pos = bot.entity.position;
    const target = bot.nearestEntity((e) => e && HOSTILE_NAMES.has(e.name) && e.position.distanceTo(pos) <= 18);
    if (!target) {
      record("附近无怪");
      return;
    }
    currentAction = `迎战 ${target.name}`;
    await equipBestWeapon();
    bot.pvp.attack(target);
    await new Promise((r) => setTimeout(r, 8000));
    bot.pvp.stop();
    record(`迎战${target.name}`);
  }

  async function executeDecision(decision, hasPlayers) {
    if (decision.say && hasPlayers) {
      bot.chat(String(decision.say).slice(0, 100));
    }
    const act = decision.action || "rest";
    const tgt = String(decision.target || "");
    if (act === "patrol") {
      const lm = LANDMARKS[tgt] || LANDMARKS.plaza;
      currentAction = `巡逻 ${lm.label}`;
      const ok = await gotoPos(lm.x, lm.y, lm.z, 2, 25000);
      record(`巡逻${lm.label}`);
      pushLog("ACT", `巡逻 ${lm.label} (${ok ? "到达" : "到达附近"})`);
    } else if (act === "collect_farms") {
      await collectFarms();
    } else if (act === "deposit_storage") {
      await depositStorage();
    } else if (act === "fight") {
      await fightNearest();
    } else if (act === "follow") {
      const p = bot.players[tgt]?.entity;
      if (p) {
        currentAction = `跟随 ${tgt}`;
        await gotoPos(p.position.x, p.position.y, p.position.z, 3, 15000);
        record(`跟随${tgt}`);
      }
    } else if (act === "chat") {
      record("聊天回应");
    } else {
      currentAction = "原地歇息";
      record("原地歇息");
    }
  }

  async function runCycle(manualDecision = null) {
    if (busy || !bot.entity) return;
    if (paused && !manualDecision) {
      currentAction = "已暂停";
      scheduleThink(5000);
      return;
    }
    busy = true;
    try {
      const snap = getSnapshot().agent;
      const stateForLlm = {
        pos: snap.pos, hp: snap.hp, food: snap.food, time: snap.time,
        players: snap.players.map((p) => ({ name: p.name, dist: p.dist })),
        hostiles: snap.hostiles.slice(0, 5).map((h) => ({ name: h.name, dist: h.dist })),
        inv: snap.inv, recent: snap.recent, chat: pendingChats.splice(0, 5),
      };
      const decision = manualDecision || await brain.decide(stateForLlm);
      if (decision.meta && !decision.meta.skipped) {
        pushLog("BRAIN", `${decision.action}(${decision.target || ""}) | ${decision.meta.tokens} tok (${decision.meta.latencyMs}ms)`);
      }
      await executeDecision(decision, snap.players.length > 0);
    } catch (e) {
      pushLog("ERR", "执行异常: " + e.message);
      record("执行异常");
    } finally {
      busy = false;
      if (!paused) currentAction = `待机冷却 (${CFG.thinkIntervalSec}s)`;
      scheduleThink(CFG.thinkIntervalSec * 1000);
    }
  }

  triggerNowFn = (manualDecision = null) => {
    if (manualDecision) return runCycle(manualDecision);
    scheduleThink(200);
  };

  function ensureInit() {
    if (initialized || !bot.entity) return;
    initialized = true;
    online = true;
    currentAction = "已进服就绪";
    pushLog("SYS", `Moo_Agent 已进入 Moo Town! 坐标=${bot.entity.position.toString()}`);
    const mcData = require("minecraft-data")(bot.version);
    const movements = new Movements(bot, mcData);
    movements.canDig = false;
    movements.allow1by1towers = false;
    movements.allowSprinting = false;
    bot.pathfinder.setMovements(movements);
    try {
      viewerHandle = startFirstPersonViewer(bot, {
        port: CFG.viewerPort,
        viewDistance: Number(process.env.VIEWER_DISTANCE || 3),
        prefix: "/viewer",
      });
      viewerReady = true;
      pushLog("SYS", `第一人称 3D 渲染服务已启动 :${CFG.viewerPort}/viewer/`);
    } catch (e) {
      viewerReady = false;
      pushLog("WARN", `3D 渲染服务启动失败: ${e.message}`);
    }
    scheduleThink(6000);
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
    pendingChats.push(`${username}: ${message}`);
    if (!busy && !paused) scheduleThink(1500);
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

const server = http.createServer((req, res) => {
  res.setHeader("Content-Type", "application/json; charset=utf-8");
  res.setHeader("Access-Control-Allow-Origin", "*");
  res.setHeader("Access-Control-Allow-Methods", "GET,POST,OPTIONS");
  res.setHeader("Access-Control-Allow-Headers", "Content-Type");
  if (req.method === "OPTIONS") { res.writeHead(204); return res.end(); }

  if (req.method === "GET" && (req.url === "/api/overview" || req.url === "/api/state")) {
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
          if (Number(data.thinkIntervalSec) >= 15 && Number(data.thinkIntervalSec) <= 600) {
            CFG.thinkIntervalSec = Number(data.thinkIntervalSec);
            pushLog("CTRL", `决策间隔调整为 ${CFG.thinkIntervalSec}s`);
          }
          if (Number(data.dailyTokenLimit) >= 10000 && Number(data.dailyTokenLimit) <= 2000000) {
            CFG.dailyTokenLimit = Number(data.dailyTokenLimit);
            pushLog("CTRL", `每日 Token 上限调整为 ${CFG.dailyTokenLimit}`);
          }
          if (data.triggerNow && triggerNowFn) {
            pushLog("CTRL", "手动触发一次自主决策");
            triggerNowFn(null);
          }
          return res.end(JSON.stringify({ ok: true }));
        }
        if (req.url === "/api/action") {
          pushLog("CTRL", `面板直接派发: ${data.action}(${data.target || ""})`);
          if (triggerNowFn) triggerNowFn({ action: data.action, target: data.target || "", say: data.say || "" });
          return res.end(JSON.stringify({ ok: true }));
        }
        if (req.url === "/api/command") {
          const text = String(data.text || "").trim();
          if (text) {
            pushLog("CMD", `面板指令: ${text}`);
            pendingChats.push(`minorcell(面板): ${text}`);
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
