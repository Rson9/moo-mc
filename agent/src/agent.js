const http = require("http");
const mineflayer = require("mineflayer");
const { pathfinder, Movements } = require("mineflayer-pathfinder");
const pvp = require("mineflayer-pvp").plugin;
const { startFirstPersonViewer } = require("./viewer");
const { HOSTILE_NAMES } = require("./world");
const { Brain } = require("./brain");
const { Toolbox } = require("./tools");
const { MarkStore } = require("./marks");
const { buildHeartbeat } = require("./sense");
const { pollServerTelemetry } = require("./rcon");

class MooAgent {
  constructor(cfg) {
    this.cfg = cfg;
    this.bot = null;
    this.toolbox = null;
    this.viewer = null;
    this.marks = new MarkStore();
    this.brain = new Brain(
      { baseUrl: cfg.baseUrl, model: cfg.model, apiKey: cfg.apiKey, sessionId: cfg.sessionId },
      { maxContextTokens: cfg.maxContextTokens, onLog: (lvl, msg) => this.log(lvl, msg) }
    );

    this.paused = false;
    this.online = false;
    this.viewerReady = false;
    this.busy = false;
    this.awayTurns = 0;
    this.thinkTimer = null;
    this.currentAction = "初始化中";
    this.logs = [];
    this.pendingInputs = [];
    this.recentSummary = [];
    this.telemetry = { updatedAt: null, tps: null, mspt: null, p95Mspt: null, dayTick: null, villagers: 0, ironGolems: 0, production: [] };
  }

  log(level, msg) {
    const entry = { ts: new Date().toISOString(), level, msg };
    this.logs.push(entry);
    if (this.logs.length > 150) this.logs.shift();
    console.log(`[${entry.ts}] [${level}] ${msg}`);
  }

  start() {
    this.startApiServer();
    setInterval(() => pollServerTelemetry().then((t) => { this.telemetry = t; }).catch(() => {}), 15000);
    setTimeout(() => pollServerTelemetry().then((t) => { this.telemetry = t; }).catch(() => {}), 3000);
    this.connect();
  }

  connect() {
    this.log("SYS", `正在连接 ${this.cfg.username} -> ${this.cfg.host}:${this.cfg.port} (${this.cfg.version})...`);
    const bot = mineflayer.createBot({
      host: this.cfg.host,
      port: this.cfg.port,
      username: this.cfg.username,
      version: this.cfg.version,
      auth: "offline",
    });
    this.bot = bot;

    const origWrite = bot._client.write.bind(bot._client);
    bot._client.write = (name, params) => (String(name).includes("resource_pack") ? undefined : origWrite(name, params));

    bot.loadPlugin(pathfinder);
    bot.loadPlugin(pvp);

    let initialized = false;
    const ensureInit = () => {
      if (initialized || !bot.entity) return;
      initialized = true;
      bot.removeListener("health", ensureInit);
      bot.removeListener("move", ensureInit);
      this.online = true;
      this.currentAction = "已进服就绪";
      this.log("SYS", `Moo_Agent 已进入 Moo Town! 坐标=${bot.entity.position.toString()}`);

      const mcData = require("minecraft-data")(bot.version);
      const movements = new Movements(bot, mcData);
      Object.assign(movements, { canDig: false, allow1by1towers: false, allowSprinting: false, allowParkour: false, canOpenDoors: true, maxDropDown: 2 });
      bot.pathfinder.setMovements(movements);

      this.toolbox = new Toolbox(bot, this.marks, (label) => { this.currentAction = label; });
      try {
        this.viewer = startFirstPersonViewer(bot, { port: this.cfg.viewerPort, viewDistance: this.cfg.viewerDistance, prefix: "/viewer" });
        this.viewerReady = true;
        this.log("SYS", `第一人称 3D 渲染服务已启动 :${this.cfg.viewerPort}/viewer/`);
      } catch (e) {
        this.viewerReady = false;
        this.log("WARN", `3D 渲染服务启动失败: ${e.message}`);
      }
      this.scheduleNext(2000);
    };
    bot.once("spawn", ensureInit);
    bot.on("health", ensureInit);
    bot.on("move", ensureInit);

    let lastAuthAt = 0;
    bot.on("messagestr", (msg) => {
      const lower = msg.toLowerCase();
      if (Date.now() - lastAuthAt < 4000) return;
      if (lower.includes("/register")) {
        lastAuthAt = Date.now();
        this.log("AUTH", "EasyAuth 请求注册 -> /register");
        bot.chat(`/register ${this.cfg.authPass} ${this.cfg.authPass}`);
      } else if (lower.includes("/login")) {
        lastAuthAt = Date.now();
        this.log("AUTH", "EasyAuth 请求登录 -> /login");
        bot.chat(`/login ${this.cfg.authPass}`);
      }
    });

    bot.on("chat", (username, message) => {
      if (username === bot.username) return;
      this.log("CHAT", `<${username}> ${message}`);
      this.pendingInputs.push(`${username} 说：${message}`);
      if (!this.busy && !this.paused) this.scheduleNext(400);
    });

    bot.on("kicked", (r) => this.log("WARN", "被踢出: " + JSON.stringify(r).slice(0, 200)));
    bot.on("error", (e) => this.log("ERR", "连接错误: " + e.message));
    bot.on("end", (reason) => {
      this.online = false;
      this.viewerReady = false;
      try { this.viewer?.close?.(); } catch {}
      this.viewer = null;
      this.currentAction = "断线重连中...";
      this.log("SYS", `连接断开 (${reason})，12秒后重连...`);
      if (this.thinkTimer) clearTimeout(this.thinkTimer);
      setTimeout(() => this.connect(), 12000);
    });
  }

  scheduleNext(delayMs) {
    if (this.thinkTimer) clearTimeout(this.thinkTimer);
    this.thinkTimer = setTimeout(() => {
      this.runTurn().catch((e) => this.log("ERR", e.message));
    }, delayMs);
  }

  nextDelayMs() {
    if (this.cfg.thinkIntervalSec <= 0) return 250;
    return this.cfg.thinkIntervalSec * 1000;
  }

  async runTurn(forcedPrompt = null) {
    if (this.busy || !this.bot?.entity || !this.toolbox) return;
    if (this.paused && !forcedPrompt) {
      this.currentAction = "已暂停";
      return this.scheduleNext(3000);
    }
    if (!this.cfg.apiKey) {
      this.currentAction = "未配置 API Key";
      return this.scheduleNext(30000);
    }

    this.busy = true;
    try {
      const pulse = buildHeartbeat(this.bot);
      this.awayTurns = pulse.distFromHome > 55 ? this.awayTurns + 1 : 0;
      const homeNudge =
        this.awayTurns >= 16
          ? "\n提示：你已经在野外离家 Moo 镇较久了，请尽快回 Moo 镇（304, 66, -468）存货、休息或巡视家园。"
          : pulse.distFromHome > 55 && pulse.time === "night"
          ? "\n提示：天黑了且你还在城外，记得回 Moo 镇（304, 66, -468）睡床过夜。"
          : "";

      const queued = this.pendingInputs.splice(0, 5);
      const userInput = forcedPrompt
        ? `状态：${JSON.stringify(pulse)}\n玩家指令：${forcedPrompt}`
        : queued.length > 0
        ? `状态：${JSON.stringify(pulse)}\n收到消息：\n${queued.join("\n")}`
        : `状态：${JSON.stringify(pulse)}${homeNudge}\n自由决定你现在想做什么。`;

      const reply = await this.brain.runTurn(userInput, this.toolbox, 5);
      if (reply) {
        this.recentSummary.push(reply);
        if (this.recentSummary.length > 6) this.recentSummary.shift();
        this.log("SYS", reply);
      }
    } catch (e) {
      this.log("ERR", "Loop 执行异常: " + e.message);
      if (/HTTP 400|context|length|token/i.test(e.message)) {
        this.brain.clearHistory();
        this.log("WARN", "检测到上下文格式或长度错误，已清空历史重试");
      }
      this.busy = false;
      return this.scheduleNext(4000);
    } finally {
      if (this.busy) {
        this.busy = false;
        this.scheduleNext(this.nextDelayMs());
      }
    }
  }

  snapshot() {
    const bot = this.bot;
    const pos = bot?.entity?.position;
    const isNight = bot?.time ? (bot.time.timeOfDay >= 12500 && bot.time.timeOfDay <= 23500) : false;
    const inv = {};
    if (bot?.inventory) for (const it of bot.inventory.items()) inv[it.name] = (inv[it.name] || 0) + it.count;

    const players = (bot && pos) ? Object.values(bot.players)
      .filter((p) => p.username !== bot.username && p.entity)
      .map((p) => ({ name: p.username, type: "player", pos: [Math.round(p.entity.position.x), Math.round(p.entity.position.y), Math.round(p.entity.position.z)], dist: Math.round(p.entity.position.distanceTo(pos)) })) : [];

    const hostiles = (bot && pos) ? Object.values(bot.entities)
      .filter((e) => e && HOSTILE_NAMES.has(e.name) && e.position.distanceTo(pos) <= 24)
      .map((e) => ({ name: e.name, type: "hostile", pos: [Math.round(e.position.x), Math.round(e.position.y), Math.round(e.position.z)], dist: Math.round(e.position.distanceTo(pos)) }))
      .slice(0, 12) : [];

    return {
      agent: {
        online: this.online,
        paused: this.paused,
        viewerReady: this.viewerReady,
        username: this.cfg.username,
        thinkIntervalSec: this.cfg.thinkIntervalSec,
        currentAction: this.currentAction,
        pos: pos ? [Math.round(pos.x), Math.round(pos.y), Math.round(pos.z)] : null,
        gameMode: bot?.game?.gameMode || null,
        yaw: bot?.entity ? Math.round((bot.entity.yaw * 180) / Math.PI) : null,
        pitch: bot?.entity ? Math.round((bot.entity.pitch * 180) / Math.PI) : null,
        dimension: bot?.game?.dimension || null,
        hp: Math.round(bot?.health || 0),
        food: Math.round(bot?.food || 0),
        time: isNight ? "night" : "day",
        players,
        hostiles,
        inv,
        recent: this.recentSummary,
      },
      brain: this.brain.getMetrics(),
      server: this.telemetry,
      marks: this.marks.list(),
      logs: this.logs.slice(-80),
    };
  }

  startApiServer() {
    const server = http.createServer((req, res) => {
      res.setHeader("Content-Type", "application/json; charset=utf-8");
      res.setHeader("Access-Control-Allow-Origin", "*");
      res.setHeader("Access-Control-Allow-Methods", "GET,POST,OPTIONS");
      res.setHeader("Access-Control-Allow-Headers", "Content-Type");
      if (req.method === "OPTIONS") { res.writeHead(204); return res.end(); }

      if (req.method === "GET" && (req.url === "/api/overview" || req.url === "/api/state")) {
        return res.end(JSON.stringify(this.snapshot()));
      }
      if (req.method === "POST" && req.url === "/api/control") {
        let body = "";
        req.on("data", (c) => (body += c));
        req.on("end", () => {
          try {
            const d = JSON.parse(body || "{}");
            if (typeof d.paused === "boolean") this.paused = d.paused;
            if (Number(d.thinkIntervalSec) >= 0 && Number(d.thinkIntervalSec) <= 600) this.cfg.thinkIntervalSec = Number(d.thinkIntervalSec);
            if (Number(d.maxContextTokens) >= 16000 && Number(d.maxContextTokens) <= 500000) this.brain.maxContextTokens = Number(d.maxContextTokens);
            if (d.triggerNow) this.scheduleNext(100);
            res.end(JSON.stringify({ ok: true }));
          } catch (e) {
            res.writeHead(400);
            res.end(JSON.stringify({ ok: false, error: e.message }));
          }
        });
        return;
      }
      res.writeHead(404);
      res.end(JSON.stringify({ error: "not_found" }));
    });
    server.listen(this.cfg.apiPort, "0.0.0.0", () => {
      this.log("SYS", `Moo_Agent 遥测与控制 API 已监听 :${this.cfg.apiPort}`);
    });
  }
}

module.exports = { MooAgent };
