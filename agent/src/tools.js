const { Vec3 } = require("vec3");
const { goals } = require("mineflayer-pathfinder");
const { HOSTILE_NAMES } = require("./world");
const { MARK_LIMIT } = require("./prompt");
const { buildRichObservation, findWalkableWays, buildNearSummary } = require("./sense");
const { rconExec } = require("./rcon");

const FOOD_NAMES = new Set([
  "cooked_beef", "cooked_porkchop", "cooked_chicken", "cooked_mutton",
  "bread", "baked_potato", "golden_carrot", "apple", "melon_slice", "carrot",
]);
const FUEL_NAMES = ["coal", "charcoal", "blaze_rod", "lava_bucket", "oak_planks", "spruce_planks", "birch_planks", "stick", "oak_log", "spruce_log"];
const LIQUID_ITEMS = new Set(["bucket", "water_bucket", "lava_bucket", "glass_bottle", "fishing_rod"]);
const MOUNTABLES = new Set(["horse", "donkey", "mule", "boat", "chest_boat", "minecart", "camel", "llama", "strider", "happy_ghast"]);
const KEEP_ON_PUT = /sword|pickaxe|axe|hoe|shovel|shield|bucket/;

const DESC = { type: "string", description: "用第一人称说一句你正在做什么，20字以内，不写坐标和工具名。" };

const TOOL_SCHEMAS = [
  {
    type: "function",
    function: {
      name: "observe",
      description: "观察当前世界：4方向地形、周边生物、附近可交互方块、穿戴护甲、背包与书签。",
      parameters: { type: "object", properties: { description: DESC }, required: ["description"] },
    },
  },
  {
    type: "function",
    function: {
      name: "go",
      description: "移动、转向或传送。point=A*寻路到x,z；target=走向玩家/生物；wander=自由探索；turn=转身；tp=直接传送。",
      parameters: {
        type: "object",
        properties: {
          description: DESC,
          mode: { type: "string", enum: ["point", "target", "wander", "turn", "tp"] },
          x: { type: "number" }, y: { type: "number" }, z: { type: "number" },
          target: { type: "string" }, mark: { type: "string" },
          radius: { type: "number" }, degrees: { type: "number" },
        },
        required: ["description", "mode"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "dig",
      description: "破坏或采集方块（自动切最佳工具）。传具体坐标(x,y,z)或关键词 block + count 批量采集。",
      parameters: {
        type: "object",
        properties: {
          description: DESC,
          x: { type: "number" }, y: { type: "number" }, z: { type: "number" },
          block: { type: "string" }, count: { type: "number" },
        },
        required: ["description"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "place",
      description: "放置背包里的方块或物品（插火把、补种、铺路、建造）。不传坐标默认放在当前脚下或身旁。",
      parameters: {
        type: "object",
        properties: {
          description: DESC,
          item: { type: "string" },
          x: { type: "number" }, y: { type: "number" }, z: { type: "number" },
        },
        required: ["description", "item"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "use",
      description: "全能交互：eat、attack、sleep、chest(inspect/take/put)、craft、smelt(inspect/put/take)、trade(list/buy)、interact(打水/倒水/挤奶/剪羊毛/喂动物/骨粉/开关/上马/钓鱼)、equip、drop、dismount。",
      parameters: {
        type: "object",
        properties: {
          description: DESC,
          action: { type: "string", enum: ["eat", "attack", "sleep", "chest", "craft", "smelt", "trade", "interact", "equip", "drop", "dismount"] },
          op: { type: "string" },
          chest_op: { type: "string", enum: ["inspect", "take", "put"] },
          target: { type: "string" }, block: { type: "string" }, item: { type: "string" },
          slot: { type: "string", enum: ["hand", "off-hand", "head", "torso", "legs", "feet"] },
          trade_index: { type: "number" }, count: { type: "number" },
          x: { type: "number" }, y: { type: "number" }, z: { type: "number" },
        },
        required: ["description", "action"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "mark",
      description: `保存、查看或删除自己命名的地点书签（最多${MARK_LIMIT}个）。`,
      parameters: {
        type: "object",
        properties: {
          description: DESC,
          action: { type: "string", enum: ["save", "list", "delete"] },
          name: { type: "string" }, note: { type: "string" },
        },
        required: ["description", "action"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "chat",
      description: "在游戏公屏发言（仅在有玩家在场或回应玩家时使用）。",
      parameters: {
        type: "object",
        properties: { description: DESC, message: { type: "string" } },
        required: ["description", "message"],
      },
    },
  },
];

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const json = (obj) => JSON.stringify(obj);
const withTimeout = (p, ms = 4000, msg = "open_timeout") =>
  Promise.race([p, new Promise((_, rej) => setTimeout(() => rej(new Error(msg)), ms))]);

class Toolbox {
  constructor(bot, marks, setAction) {
    this.bot = bot;
    this.marks = marks;
    this.setAction = setAction;
    this.schemas = TOOL_SCHEMAS;
    this.mcData = require("minecraft-data")(bot.version);
  }

  get pos() {
    return this.bot.entity.position;
  }

  get isAdventure() {
    return this.bot.game?.gameMode === "adventure";
  }

  posArr(p = this.pos) {
    return [Math.round(p.x), Math.round(p.y), Math.round(p.z)];
  }

  findItem(kw) {
    const q = String(kw || "").toLowerCase();
    return q ? this.bot.inventory.items().find((i) => i.name === q || i.name.includes(q)) || null : null;
  }

  hasXYZ(a) {
    return Number.isFinite(Number(a.x)) && Number.isFinite(Number(a.y)) && Number.isFinite(Number(a.z));
  }

  async equipBestTool(blockName) {
    const items = this.bot.inventory.items();
    let tool = null;
    if (/log|plank|wood/.test(blockName)) tool = items.find((i) => i.name.includes("axe") && !i.name.includes("pickaxe"));
    else if (/ore|stone|cobble|deepslate|brick/.test(blockName)) tool = items.find((i) => i.name.includes("pickaxe"));
    else if (/dirt|sand|gravel|grass|clay|snow/.test(blockName)) tool = items.find((i) => i.name.includes("shovel"));
    else if (/leaves|hay|sculk/.test(blockName)) tool = items.find((i) => i.name.includes("hoe"));
    if (tool) await this.bot.equip(tool, "hand").catch(() => {});
  }

  goto(goal, timeoutMs = 14000) {
    const bot = this.bot;
    return new Promise((resolve) => {
      let done = false;
      const startPos = bot.entity?.position.clone() || null;
      let lastPos = startPos?.clone() || null;
      let stuckSec = 0;

      const finish = (ok, reason = "reached") => {
        if (done) return;
        done = true;
        clearTimeout(timer);
        clearInterval(stuckCheck);
        bot.removeListener("goal_reached", onReached);
        bot.removeListener("path_update", onPath);
        bot.pathfinder.setGoal(null);
        const moved = startPos && bot.entity ? Math.round(bot.entity.position.distanceTo(startPos)) : 0;
        resolve({ ok, reason, moved });
      };

      const onReached = () => finish(true, "reached");
      const onPath = (r) => { if (r.status === "noPath") finish(false, "no_path"); };
      const stuckCheck = setInterval(() => {
        if (!bot.entity || !lastPos) return;
        if (bot.entity.position.distanceTo(lastPos) < 0.25) {
          if (++stuckSec >= 3) finish(false, "stuck");
        } else {
          stuckSec = 0;
          lastPos = bot.entity.position.clone();
        }
      }, 1000);
      const timer = setTimeout(() => finish(false, "timeout"), timeoutMs);

      bot.once("goal_reached", onReached);
      bot.on("path_update", onPath);
      bot.pathfinder.setGoal(goal);
    });
  }

  moveResult(mode, res) {
    if (res.ok) return json({ ok: true, mode, pos: this.posArr(), near: buildNearSummary(this.bot) });
    if (res.reason === "timeout" && (res.moved || 0) >= 6) {
      return json({
        ok: true, mode, arrived: false, moved: res.moved,
        pos: this.posArr(), near: buildNearSummary(this.bot),
        hint: `已顺利前进 ${res.moved} 格但路途较远尚未抵达，可继续朝目标前进。`,
      });
    }
    const ways = findWalkableWays(this.bot);
    return json({
      ok: false, reason: res.reason,
      self: { pos: this.posArr(), ways },
      hint: ways.length
        ? "被挡住了。可用 self.ways 里的坐标绕开，或掉水/卡死时用 go(mode='tp') 脱困。"
        : "周围卡住了，可用 go(mode='tp') 传送到空地或书签。",
    });
  }

  async exec(name, rawArgs) {
    if (!this.bot?.entity) return json({ ok: false, reason: "offline" });
    let args = {};
    try { args = typeof rawArgs === "string" ? JSON.parse(rawArgs || "{}") : (rawArgs || {}); }
    catch { return json({ ok: false, reason: "bad_args", hint: "请提供合法 JSON 参数" }); }

    if (args.description) this.setAction(String(args.description).slice(0, 36));
    const handlers = {
      observe: () => json({ ok: true, ...buildRichObservation(this.bot, this.marks.list()) }),
      go: () => this.go(args),
      dig: () => this.dig(args),
      place: () => this.place(args),
      use: () => this.use(args),
      mark: () => this.mark(args),
      chat: () => this.chat(args),
    };
    return handlers[name] ? handlers[name]() : json({ ok: false, reason: `unknown_tool:${name}` });
  }

  async go(args) {
    const mode = args.mode || "point";
    if (mode === "tp") {
      this.bot.pathfinder.setGoal(null);
      let cmd = `tp ${this.bot.username} 304 66 -468`;
      if (args.mark) {
        const m = this.marks.list().find((x) => x.name === args.mark);
        if (!m) return json({ ok: false, reason: "mark_not_found", hint: "没有这个书签，先 mark(list) 查看。" });
        cmd = `tp ${this.bot.username} ${m.pos[0]} ${m.pos[1]} ${m.pos[2]}`;
      } else if (args.target) {
        cmd = `tp ${this.bot.username} ${String(args.target).replace(/[^a-zA-Z0-9_]/g, "")}`;
      } else if (Number.isFinite(Number(args.x)) && Number.isFinite(Number(args.z))) {
        const ty = Number.isFinite(Number(args.y)) ? Math.round(Number(args.y)) : 66;
        cmd = `tp ${this.bot.username} ${Math.round(Number(args.x))} ${ty} ${Math.round(Number(args.z))}`;
      }
      const res = await rconExec({ tp: cmd });
      await sleep(400);
      return json({ ok: true, mode: "tp", pos: this.posArr(), result: (res.tp || "").trim(), near: buildNearSummary(this.bot) });
    }

    if (mode === "turn") {
      if (Number.isFinite(Number(args.x)) && Number.isFinite(Number(args.z))) {
        const y = Number.isFinite(Number(args.y)) ? Number(args.y) : this.pos.y + 1.5;
        await this.bot.lookAt(new Vec3(Number(args.x), y, Number(args.z)), false).catch(() => {});
        return json({ ok: true, mode: "turn" });
      }
      const deg = Number(args.degrees || 90);
      await this.bot.look(this.bot.entity.yaw - (deg * Math.PI) / 180, 0, false).catch(() => {});
      return json({ ok: true, mode: "turn", degrees: deg });
    }

    if (mode === "target") {
      const wanted = String(args.target || "").toLowerCase();
      const ent = this.bot.nearestEntity((e) => {
        if (!e || e.id === this.bot.entity.id || e.position.distanceTo(this.pos) > 36) return false;
        return wanted ? ((e.username || e.name || "").toLowerCase().includes(wanted)) : e.type === "player";
      });
      if (!ent) return json({ ok: false, reason: "target_not_found", hint: "附近 36 格内没找到目标，先 observe 看看。" });
      const res = await this.goto(new goals.GoalNear(ent.position.x, ent.position.y, ent.position.z, 2), 14000);
      if (this.bot.entities[ent.id]) await this.bot.lookAt(ent.position.offset(0, ent.height * 0.8, 0), false).catch(() => {});
      return this.moveResult("target", res);
    }

    if (mode === "wander") {
      const ways = findWalkableWays(this.bot);
      const r = Math.max(6, Math.min(20, Number(args.radius || 12)));
      let tx, tz;
      if (ways.length > 0 && Math.random() < 0.75) {
        const pick = ways[Math.floor(Math.random() * ways.length)];
        const dx = pick.x - this.pos.x, dz = pick.z - this.pos.z, len = Math.max(1, Math.hypot(dx, dz));
        tx = Math.round(this.pos.x + (dx / len) * r);
        tz = Math.round(this.pos.z + (dz / len) * r);
      } else {
        tx = Math.round(this.pos.x + (Math.random() * 2 - 1) * r);
        tz = Math.round(this.pos.z + (Math.random() * 2 - 1) * r);
      }
      return this.moveResult("wander", await this.goto(new goals.GoalXZ(tx, tz), 14000));
    }

    const tx = Number(args.x), tz = Number(args.z);
    if (!Number.isFinite(tx) || !Number.isFinite(tz)) return json({ ok: false, reason: "invalid_coords", hint: "请提供有效 x、z 坐标" });
    const ty = Number(args.y);
    const goal = Number.isFinite(ty) && Math.abs(ty - this.pos.y) <= 3
      ? new goals.GoalNear(tx, ty, tz, 2)
      : new goals.GoalXZ(tx, tz);
    return this.moveResult("point", await this.goto(goal, 15000));
  }

  async dig(args) {
    if (this.isAdventure) return json({ ok: false, reason: "adventure_mode", hint: "当前处于冒险模式保护区，无法破坏方块；如需采集请离开保护区。" });
    if (this.hasXYZ(args)) {
      const bp = new Vec3(Math.round(args.x), Math.round(args.y), Math.round(args.z));
      await this.goto(new goals.GoalNear(bp.x, bp.y, bp.z, 3), 9000);
      if (this.isAdventure) return json({ ok: false, reason: "adventure_mode" });
      const blk = this.bot.blockAt(bp);
      if (!blk || blk.name === "air") return json({ ok: false, reason: "air" });
      await this.equipBestTool(blk.name);
      try { await this.bot.dig(blk); return json({ ok: true, dug: blk.name, pos: [bp.x, bp.y, bp.z] }); }
      catch (e) { return json({ ok: false, reason: e.message }); }
    }

    const kw = String(args.block || "").toLowerCase();
    if (!kw) return json({ ok: false, reason: "missing_target", hint: "请提供坐标或 block 关键词" });
    const maxCount = Math.max(1, Math.min(6, Number(args.count || 3)));
    const ids = Object.values(this.mcData.blocksByName).filter((b) => b.name.includes(kw)).map((b) => b.id);
    if (!ids.length) return json({ ok: false, reason: "unknown_block", hint: `未找到方块类型 ${kw}` });

    let dug = 0;
    const summary = {};
    for (const bp of this.bot.findBlocks({ matching: ids, maxDistance: 16, count: 24 })) {
      if (dug >= maxCount) break;
      const blk = this.bot.blockAt(bp);
      if (!blk) continue;
      if ((blk.name === "wheat" || blk.name === "carrots" || blk.name === "potatoes") && (blk.metadata ?? 0) < 7) continue;
      if (blk.name === "sugar_cane" && this.bot.blockAt(bp.offset(0, -1, 0))?.name !== "sugar_cane") continue;
      if (!(await this.goto(new goals.GoalNear(bp.x, bp.y, bp.z, 2.5), 7000)).ok) continue;
      if (this.isAdventure) break;
      const fresh = this.bot.blockAt(bp);
      if (!fresh || fresh.name === "air") continue;
      await this.equipBestTool(fresh.name);
      try { await this.bot.dig(fresh); dug += 1; summary[fresh.name] = (summary[fresh.name] || 0) + 1; } catch {}
    }
    return dug ? json({ ok: true, dug, items: summary }) : json({ ok: false, reason: "none_dug", hint: `附近没找到可采集的 ${kw}。` });
  }

  async place(args) {
    if (this.isAdventure) return json({ ok: false, reason: "adventure_mode", hint: "当前处于冒险模式保护区，无法放置方块；如需建造请离开保护区。" });
    const item = this.findItem(args.item);
    if (!item) return json({ ok: false, reason: "no_item", hint: `背包里没有 ${args.item}，先 observe 看背包或用 use(craft) 合成。` });

    const isSeed = item.name.includes("seed") || item.name === "carrot" || item.name === "potato";
    let targetPos;
    if (isSeed) {
      const req = this.hasXYZ(args) ? new Vec3(Math.round(args.x), Math.round(args.y), Math.round(args.z)) : null;
      if (req && this.bot.blockAt(req)?.name === "air" && this.bot.blockAt(req.offset(0, -1, 0))?.name === "farmland") {
        targetPos = req;
      } else {
        const soils = this.bot.findBlocks({ matching: this.mcData.blocksByName.farmland?.id, maxDistance: 6, count: 24 });
        const empty = soils.find((s) => this.bot.blockAt(s.offset(0, 1, 0))?.name === "air");
        if (!empty) return json({ ok: false, reason: "no_empty_farmland", hint: "附近 6 格内没有空耕地了。" });
        targetPos = empty.offset(0, 1, 0);
      }
      if (this.pos.distanceTo(targetPos) > 4) await this.goto(new goals.GoalNear(targetPos.x, targetPos.y, targetPos.z, 2.5), 7000);
    } else if (this.hasXYZ(args)) {
      targetPos = new Vec3(Math.round(args.x), Math.round(args.y), Math.round(args.z));
      if (this.pos.distanceTo(targetPos) > 4) await this.goto(new goals.GoalNear(targetPos.x, targetPos.y, targetPos.z, 2.5), 8000);
    } else {
      targetPos = item.name === "torch"
        ? new Vec3(Math.floor(this.pos.x), Math.floor(this.pos.y), Math.floor(this.pos.z))
        : new Vec3(Math.floor(this.pos.x - Math.sin(this.bot.entity.yaw) * 1.5), Math.floor(this.pos.y), Math.floor(this.pos.z - Math.cos(this.bot.entity.yaw) * 1.5));
    }

    const below = this.bot.blockAt(targetPos.offset(0, -1, 0));
    if (!below || below.boundingBox !== "block") return json({ ok: false, reason: "no_support", hint: "目标下方没有实体支撑方块，换个平地坐标再放。" });
    try {
      await this.bot.equip(item, "hand");
      await this.bot.placeBlock(below, new Vec3(0, 1, 0));
      return json({ ok: true, placed: item.name, pos: [targetPos.x, targetPos.y, targetPos.z] });
    } catch (e) {
      return json({ ok: false, reason: e.message, hint: "这个位置放不下，可以走开一格再放。" });
    }
  }

  async use(args) {
    const map = {
      eat: () => this.useEat(),
      attack: () => this.useAttack(args),
      sleep: () => this.useSleep(args),
      chest: () => this.useChest(args),
      craft: () => this.useCraft(args),
      smelt: () => this.useSmelt(args),
      trade: () => this.useTrade(args),
      interact: () => this.useInteract(args),
      equip: () => this.useEquip(args),
      drop: () => this.useDrop(args),
      dismount: () => this.useDismount(),
    };
    return map[args.action] ? map[args.action]() : json({ ok: false, reason: `unknown_use:${args.action}` });
  }

  async useEat() {
    if (this.bot.food >= 20) return json({ ok: true, alreadyFull: true, food: 20, hint: "饱食度已满，不用再吃了。" });
    const food = this.bot.inventory.items().find((i) => FOOD_NAMES.has(i.name));
    if (!food) return json({ ok: false, reason: "no_food" });
    this.bot.pathfinder.setGoal(null);
    try { await this.bot.equip(food, "hand"); await this.bot.consume(); return json({ ok: true, ate: food.name, food: Math.round(this.bot.food) }); }
    catch (e) { return json({ ok: false, reason: e.message, hint: "暂时无法进食，先去干别的事，不要连续重试吃东西。" }); }
  }

  async useAttack(args) {
    const wanted = String(args.target || "").toLowerCase();
    const target = this.bot.nearestEntity((e) => {
      if (!e || !HOSTILE_NAMES.has(e.name)) return false;
      if (e.position.distanceTo(this.pos) > 18 || Math.abs(e.position.y - this.pos.y) > 5) return false;
      return !wanted || e.name.toLowerCase().includes(wanted);
    });
    if (!target) return json({ ok: false, reason: "no_target", hint: "附近同高度没有敌怪。" });
    const sword = this.findItem("diamond_sword") || this.findItem("sword");
    if (sword) await this.bot.equip(sword, "hand").catch(() => {});
    this.bot.pvp.attack(target);
    const maxMs = Math.max(3, Math.min(10, Number(args.count || 7))) * 1000;
    const t0 = Date.now();
    while (Date.now() - t0 < maxMs && this.bot.entities[target.id]) {
      if (this.pos.distanceTo(target.position) > 20) break;
      await sleep(350);
    }
    this.bot.pvp.stop();
    return json({ ok: true, target: target.name, defeated: !this.bot.entities[target.id], hp: Math.round(this.bot.health) });
  }

  async useSleep(args) {
    let block = null;
    if (this.hasXYZ(args)) {
      const bp = new Vec3(Math.round(args.x), Math.round(args.y), Math.round(args.z));
      await this.goto(new goals.GoalNear(bp.x, bp.y, bp.z, 2), 9000);
      const b = this.bot.blockAt(bp);
      if (b?.name.includes("bed")) block = b;
    }
    if (!block) block = this.bot.findBlock({ matching: (b) => b.name.includes("bed"), maxDistance: 6 });
    if (!block) return json({ ok: false, reason: "not_a_bed", hint: "附近没有可睡的床。" });
    try { await this.bot.sleep(block); await sleep(3000); return json({ ok: true, sleeping: Boolean(this.bot.isSleeping) }); }
    catch (e) { return json({ ok: false, reason: e.message, hint: "这张床睡不了，换个事做吧。" }); }
  }

  async useChest(args) {
    const op = args.op || args.chest_op || "inspect";
    let block = null;
    if (this.hasXYZ(args)) {
      const bp = new Vec3(Math.round(args.x), Math.round(args.y), Math.round(args.z));
      await this.goto(new goals.GoalNear(bp.x, bp.y + 1, bp.z, 2.5), 9000);
      const b = this.bot.blockAt(bp);
      if (b && (b.name.includes("chest") || b.name.includes("barrel"))) block = b;
    }
    if (!block) {
      block = this.bot.findBlock({ matching: (b) => b.name.includes("chest") || b.name.includes("barrel"), maxDistance: 12 });
      if (block) await this.goto(new goals.GoalNear(block.position.x, block.position.y + 1, block.position.z, 2.5), 9000);
    }
    if (!block) return json({ ok: false, reason: "not_found", hint: "附近 12 格内没找到箱子或木桶。" });
    if (this.pos.distanceTo(block.position) > 4.5) return json({ ok: false, reason: "too_far", hint: "走不到箱子旁。" });

    try {
      const chest = await withTimeout(this.bot.openContainer(block));
      const summary = {};
      for (const it of chest.containerItems()) summary[it.name] = (summary[it.name] || 0) + it.count;
      const filter = args.item ? String(args.item).toLowerCase() : null;
      const limit = Number.isFinite(Number(args.count)) ? Math.max(1, Number(args.count)) : null;

      if (op === "inspect") {
        chest.close();
        return json({ ok: true, op, pos: [block.position.x, block.position.y, block.position.z], items: summary });
      }
      if (op === "take") {
        let taken = 0;
        for (const it of chest.containerItems()) {
          if (filter && it.name !== filter && !it.name.includes(filter)) continue;
          const amt = limit ? Math.min(it.count, limit - taken) : it.count;
          if (amt <= 0) break;
          await chest.withdraw(it.type, null, amt).catch(() => {});
          taken += amt;
        }
        chest.close();
        return json({ ok: true, op, taken, items: summary });
      }
      if (op === "put") {
        let put = 0;
        for (const it of this.bot.inventory.items()) {
          if (filter) { if (it.name !== filter && !it.name.includes(filter)) continue; }
          else if (KEEP_ON_PUT.test(it.name) || it.name === "shears" || it.name === "torch" || it.name === "oak_planks" || it.name === "cobblestone" || FOOD_NAMES.has(it.name)) continue;
          const amt = limit ? Math.min(it.count, limit - put) : it.count;
          if (amt <= 0) break;
          await chest.deposit(it.type, null, amt).catch(() => {});
          put += amt;
        }
        chest.close();
        return json({ ok: true, op, put });
      }
      chest.close();
      return json({ ok: false, reason: "unknown_op" });
    } catch (e) {
      return json({ ok: false, reason: e.message, hint: "箱子打不开，换个箱子。" });
    }
  }

  async useCraft(args) {
    const info = this.mcData.itemsByName[String(args.item || "").toLowerCase()];
    if (!info) return json({ ok: false, reason: "unknown_item" });
    const cnt = Math.max(1, Math.min(8, Number(args.count || 1)));
    const table = this.bot.findBlock({ matching: this.mcData.blocksByName.crafting_table?.id, maxDistance: 6 });
    const recipes = this.bot.recipesFor(info.id, null, 1, table || null);
    if (!recipes?.length) return json({ ok: false, reason: "no_recipe_or_materials", hint: "材料不足或附近 6 格内需要工作台。" });
    try { await this.bot.craft(recipes[0], cnt, table || null); return json({ ok: true, crafted: info.name, count: cnt }); }
    catch (e) { return json({ ok: false, reason: e.message }); }
  }

  async useSmelt(args) {
    const op = args.op || "put";
    let block = this.hasXYZ(args) ? this.bot.blockAt(new Vec3(Math.round(args.x), Math.round(args.y), Math.round(args.z))) : null;
    if (!block || (!block.name.includes("furnace") && block.name !== "smoker")) {
      block = this.bot.findBlock({ matching: (b) => b.name.includes("furnace") || b.name === "smoker", maxDistance: 12 });
    }
    if (!block) return json({ ok: false, reason: "no_furnace", hint: "附近 12 格内没找到熔炉。" });
    await this.goto(new goals.GoalNear(block.position.x, block.position.y, block.position.z, 2.5), 9000);
    try {
      const f = await withTimeout(this.bot.openFurnace(block));
      const state = () => ({
        input: f.inputItem() ? `${f.inputItem().name}x${f.inputItem().count}` : null,
        fuel: f.fuelItem() ? `${f.fuelItem().name}x${f.fuelItem().count}` : null,
        output: f.outputItem() ? `${f.outputItem().name}x${f.outputItem().count}` : null,
      });
      if (op === "inspect") { const s = state(); f.close(); return json({ ok: true, op, ...s }); }
      if (op === "take") {
        const out = f.outputItem();
        if (!out) { f.close(); return json({ ok: false, reason: "no_output", ...state() }); }
        await f.takeOutput();
        f.close();
        return json({ ok: true, op, took: `${out.name}x${out.count}` });
      }
      const item = this.findItem(args.item);
      if (!item) { f.close(); return json({ ok: false, reason: "no_item", hint: `背包里没有 ${args.item}` }); }
      const cnt = Math.min(item.count, Math.max(1, Number(args.count || 8)));
      if (FUEL_NAMES.includes(item.name)) {
        await f.putFuel(item.type, null, cnt);
        const s = state(); f.close();
        return json({ ok: true, op: "put_fuel", fuelAdded: `${item.name}x${cnt}`, ...s });
      }
      await f.putInput(item.type, null, cnt);
      let fuelAdded = null;
      if (!f.fuelItem()) {
        const fuel = FUEL_NAMES.map((fn) => this.findItem(fn)).find(Boolean);
        if (fuel) {
          const fc = Math.min(fuel.count, 4);
          await f.putFuel(fuel.type, null, fc).catch(() => {});
          fuelAdded = `${fuel.name}x${fc}`;
        }
      }
      const s = state(); f.close();
      return json({ ok: true, op: "put", added: `${item.name}x${cnt}`, fuelAdded, ...s });
    } catch (e) {
      return json({ ok: false, reason: e.message });
    }
  }

  async useTrade(args) {
    const op = args.op || "list";
    const v = Object.values(this.bot.entities)
      .filter((e) => e?.name === "villager" && e.position.distanceTo(this.pos) <= 14)
      .sort((a, b) => a.position.distanceTo(this.pos) - b.position.distanceTo(this.pos))[0];
    if (!v) return json({ ok: false, reason: "no_villager", hint: "附近 14 格内没有村民。" });
    await this.goto(new goals.GoalNear(v.position.x, v.position.y, v.position.z, 2.5), 9000);
    try {
      const win = await withTimeout(this.bot.openVillager(v));
      const trades = (win.trades || []).slice(0, 10).map((t, index) => ({
        index,
        give: [t.inputItem1 && `${t.inputItem1.name}x${t.inputItem1.count}`, t.inputItem2 && `${t.inputItem2.name}x${t.inputItem2.count}`].filter(Boolean),
        want: t.outputItem ? `${t.outputItem.name}x${t.outputItem.count}` : null,
        disabled: Boolean(t.tradeDisabled),
      }));
      if (op === "list") { win.close(); return json({ ok: true, op, trades }); }
      const idx = Number(args.trade_index ?? 0), cnt = Math.max(1, Math.min(8, Number(args.count || 1)));
      await win.trade(idx, cnt);
      win.close();
      return json({ ok: true, op: "buy", trade_index: idx, count: cnt, trade: trades[idx] || null });
    } catch (e) {
      return json({ ok: false, reason: e.message });
    }
  }

  async useInteract(args) {
    let equipped = null;
    if (args.item) {
      const it = this.findItem(args.item);
      if (!it) return json({ ok: false, reason: "no_item", hint: `背包里没有 ${args.item}` });
      await this.bot.equip(it, "hand");
      equipped = it.name;
    }

    if (args.target) {
      const kw = String(args.target).toLowerCase();
      const ent = Object.values(this.bot.entities)
        .filter((e) => e && e.id !== this.bot.entity.id && e.position.distanceTo(this.pos) <= 14)
        .filter((e) => (e.name || "").toLowerCase().includes(kw) || (e.username || "").toLowerCase().includes(kw))
        .sort((a, b) => a.position.distanceTo(this.pos) - b.position.distanceTo(this.pos))[0];
      if (!ent) return json({ ok: false, reason: "entity_not_found", hint: `附近 14 格内没找到 ${kw}` });
      await this.goto(new goals.GoalNear(ent.position.x, ent.position.y, ent.position.z, 2.5), 9000);
      if (!this.bot.entities[ent.id]) return json({ ok: false, reason: "entity_gone" });
      await this.bot.lookAt(ent.position.offset(0, ent.height * 0.6, 0), true).catch(() => {});
      try {
        if (!equipped && MOUNTABLES.has(ent.name)) {
          await this.bot.mount(ent);
          return json({ ok: true, action: "mount", target: ent.name });
        }
        await this.bot.useOn(ent);
        await sleep(300);
        return json({ ok: true, action: "use_on_entity", target: ent.name, item: equipped, heldNow: this.bot.heldItem?.name || null });
      } catch (e) { return json({ ok: false, reason: e.message }); }
    }

    let block = this.hasXYZ(args)
      ? this.bot.blockAt(new Vec3(Math.round(args.x), Math.round(args.y), Math.round(args.z)))
      : args.block
      ? this.bot.findBlock({ matching: (b) => b.name.includes(String(args.block).toLowerCase()), maxDistance: 12 })
      : null;

    if (block) {
      await this.goto(new goals.GoalNear(block.position.x, block.position.y, block.position.z, 3), 9000);
      const fresh = this.bot.blockAt(block.position);
      if (!fresh) return json({ ok: false, reason: "block_gone" });
      const held = equipped || this.bot.heldItem?.name || "";
      if (this.isAdventure && (held === "bucket" || held === "water_bucket" || held === "lava_bucket")) {
        return json({ ok: false, reason: "adventure_mode", hint: "冒险模式保护区内不能用桶打水或倒水。" });
      }
      try {
        await this.bot.lookAt(fresh.position.offset(0.5, 0.5, 0.5), true);
        if (fresh.name === "water" || fresh.name === "lava" || LIQUID_ITEMS.has(held)) {
          this.bot.activateItem();
          await sleep(400);
          return json({ ok: true, action: "activate_item_on_block", block: fresh.name, pos: [fresh.position.x, fresh.position.y, fresh.position.z], item: equipped, heldNow: this.bot.heldItem?.name || null });
        }
        await this.bot.activateBlock(fresh);
        await sleep(250);
        return json({ ok: true, action: "activate_block", block: fresh.name, pos: [fresh.position.x, fresh.position.y, fresh.position.z], item: equipped });
      } catch (e) { return json({ ok: false, reason: e.message }); }
    }

    if (equipped || this.bot.heldItem) {
      this.bot.activateItem();
      await sleep(350);
      return json({ ok: true, action: "activate_item", item: equipped || this.bot.heldItem?.name });
    }
    return json({ ok: false, reason: "missing_target", hint: "请提供 target、block/坐标 或 item。" });
  }

  async useEquip(args) {
    const it = this.findItem(args.item);
    if (!it) return json({ ok: false, reason: "no_item", hint: `背包里没有 ${args.item}` });
    const slot = args.slot || (
      /helmet|turtle_shell/.test(it.name) ? "head" :
      /chestplate|elytra/.test(it.name) ? "torso" :
      it.name.includes("leggings") ? "legs" :
      it.name.includes("boots") ? "feet" :
      /shield|totem/.test(it.name) ? "off-hand" : "hand"
    );
    try { await this.bot.equip(it, slot); return json({ ok: true, equipped: it.name, slot }); }
    catch (e) { return json({ ok: false, reason: e.message }); }
  }

  async useDrop(args) {
    const it = this.findItem(args.item);
    if (!it) return json({ ok: false, reason: "no_item", hint: `背包里没有 ${args.item}` });
    const cnt = Math.min(it.count, Math.max(1, Number(args.count || 1)));
    try { await this.bot.toss(it.type, null, cnt); return json({ ok: true, dropped: it.name, count: cnt }); }
    catch (e) { return json({ ok: false, reason: e.message }); }
  }

  async useDismount() {
    if (!this.bot.vehicle) return json({ ok: false, reason: "not_riding" });
    try { await this.bot.dismount(); return json({ ok: true, dismounted: true }); }
    catch (e) { return json({ ok: false, reason: e.message }); }
  }

  mark(args) {
    if (args.action === "list") return json({ ok: true, marks: this.marks.list() });
    const label = String(args.name || "").trim().slice(0, 16);
    if (!label) return json({ ok: false, reason: "missing_name" });
    if (args.action === "save") return json(this.marks.save(label, this.posArr(), String(args.note || "").slice(0, 40)));
    if (args.action === "delete") return json(this.marks.remove(label));
    return json({ ok: false, reason: "unknown_action" });
  }

  chat(args) {
    const text = String(args.message || "").trim().slice(0, 100);
    if (!text) return json({ ok: false, reason: "empty" });
    this.bot.chat(text);
    return json({ ok: true, said: text });
  }
}

module.exports = { Toolbox, TOOL_SCHEMAS };
