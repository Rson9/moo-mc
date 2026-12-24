const { Vec3 } = require("vec3");
const { goals } = require("mineflayer-pathfinder");
const { HOSTILE_NAMES } = require("./world");
const { MARK_LIMIT } = require("./prompt");
const { buildRichObservation, findWalkableWays, buildNearSummary } = require("./sense");

const FOOD_NAMES = new Set([
  "cooked_beef", "cooked_porkchop", "cooked_chicken", "cooked_mutton",
  "bread", "baked_potato", "golden_carrot", "apple", "melon_slice", "carrot",
]);

const DESC_PROP = {
  type: "string",
  description: "用第一人称说一句你正在做什么，20字以内，不写坐标和工具名。",
};

const TOOL_SCHEMAS = [
  {
    type: "function",
    function: {
      name: "observe",
      description: "观察当前世界：4方向地形、周边生物、附近可交互方块（箱子/床/工作台/作物等）、自身状态与已记录地点。",
      parameters: {
        type: "object",
        properties: { description: DESC_PROP },
        required: ["description"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "go",
      description: "自动 A* 寻路移动或转身。mode=point 走到 x,z（自动贴地绕障、开关门）；mode=target 走向附近玩家/生物并面向它；mode=wander 自由探索；mode=turn 原地转身。",
      parameters: {
        type: "object",
        properties: {
          description: DESC_PROP,
          mode: { type: "string", enum: ["point", "target", "wander", "turn"] },
          x: { type: "number", description: "mode=point 或 turn 时的目标 x" },
          z: { type: "number", description: "mode=point 或 turn 时的目标 z" },
          y: { type: "number", description: "可选高度 y；一般平地走省略即可" },
          target: { type: "string", description: "mode=target 时的玩家名或生物名（如 minorcell/villager/iron_golem）" },
          radius: { type: "number", description: "mode=wander 时的探索半径(6-20)，默认12" },
          degrees: { type: "number", description: "mode=turn 时的相对转身角度（正顺时针，负逆时针）" },
        },
        required: ["description", "mode"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "attack",
      description: "装备武器迎战附近同高度的敌对生物。",
      parameters: {
        type: "object",
        properties: {
          description: DESC_PROP,
          target: { type: "string", description: "可选怪物名，如 zombie/skeleton/creeper" },
          max_sec: { type: "number", description: "最长交战秒数(3-10)，默认7" },
        },
        required: ["description"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "eat",
      description: "食用背包中的食物恢复生命或饱食度。",
      parameters: {
        type: "object",
        properties: { description: DESC_PROP },
        required: ["description"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "harvest_crop",
      description: "自动寻找并收割附近成熟的农作物（小麦/胡萝卜/土豆/甘蔗/西瓜），并自动补种。",
      parameters: {
        type: "object",
        properties: {
          description: DESC_PROP,
          max_count: { type: "number", description: "最多收割几株(1-8)，默认5" },
        },
        required: ["description"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "gather_resource",
      description: "用钻石斧/镐采集附近指定的自然资源（如 oak_log/birch_log/coal_ore/iron_ore/stone）。",
      parameters: {
        type: "object",
        properties: {
          description: DESC_PROP,
          block: { type: "string", description: "方块关键词，如 log、ore、coal_ore、iron_ore、stone" },
          max_count: { type: "number", description: "最多采集几块(1-5)，默认3" },
        },
        required: ["description", "block"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "place_torch",
      description: "在当前位置插一根火把照明。",
      parameters: {
        type: "object",
        properties: { description: DESC_PROP },
        required: ["description"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "interact_chest",
      description: "走到指定箱子/木桶旁查看(inspect)、取物(take)或存入杂物(put)。",
      parameters: {
        type: "object",
        properties: {
          description: DESC_PROP,
          action: { type: "string", enum: ["inspect", "take", "put"] },
          x: { type: "number" },
          y: { type: "number" },
          z: { type: "number" },
        },
        required: ["description", "action", "x", "y", "z"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "sleep",
      description: "夜晚时走到指定床铺旁尝试睡觉。",
      parameters: {
        type: "object",
        properties: {
          description: DESC_PROP,
          x: { type: "number" },
          y: { type: "number" },
          z: { type: "number" },
        },
        required: ["description", "x", "y", "z"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "mark",
      description: `记住、查看或删除你自己命名的地点书签（最多${MARK_LIMIT}个）。`,
      parameters: {
        type: "object",
        properties: {
          description: DESC_PROP,
          action: { type: "string", enum: ["save", "list", "delete"] },
          name: { type: "string", description: "地点名称（save/delete 时填写）" },
          note: { type: "string", description: "可选简短备注" },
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
        properties: {
          description: DESC_PROP,
          message: { type: "string", description: "简短自然的第一人称中文发言" },
        },
        required: ["description", "message"],
      },
    },
  },
];

async function gotoGoal(bot, goal, timeoutMs = 14000) {
  return new Promise((resolve) => {
    let done = false;
    let lastPos = bot.entity ? bot.entity.position.clone() : null;
    let stuckSec = 0;

    const finish = (ok, reason = "reached") => {
      if (done) return;
      done = true;
      clearTimeout(t);
      clearInterval(stuckCheck);
      bot.removeListener("goal_reached", onReached);
      bot.removeListener("path_update", onPath);
      bot.pathfinder.setGoal(null);
      resolve({ ok, reason });
    };

    const onReached = () => finish(true, "reached");
    const onPath = (r) => {
      if (r.status === "noPath") finish(false, "no_path");
    };

    const stuckCheck = setInterval(() => {
      if (!bot.entity || !lastPos) return;
      const moved = bot.entity.position.distanceTo(lastPos);
      if (moved < 0.25) {
        stuckSec += 1;
        if (stuckSec >= 3) finish(false, "stuck");
      } else {
        stuckSec = 0;
        lastPos = bot.entity.position.clone();
      }
    }, 1000);

    const t = setTimeout(() => finish(false, "timeout"), timeoutMs);
    bot.once("goal_reached", onReached);
    bot.on("path_update", onPath);
    bot.pathfinder.setGoal(goal);
  });
}

function goBlockedResponse(bot, reason) {
  const p = bot.entity.position;
  const ways = findWalkableWays(bot);
  return JSON.stringify({
    ok: false,
    reason,
    self: {
      pos: [Math.round(p.x), Math.round(p.y), Math.round(p.z)],
      ways,
    },
    hint: ways.length
      ? "这条路被挡住了。self.ways 是实测可走的坐标，直接用 go(mode='point', x, z) 绕开，不要顶同一个方向。"
      : "四周较挤，换个方向或先 observe 看看。",
  });
}

async function executeTool(name, rawArgs, ctx) {
  const { bot, setAction, marks } = ctx;
  if (!bot || !bot.entity) return JSON.stringify({ ok: false, reason: "offline" });

  let args = {};
  try {
    args = typeof rawArgs === "string" ? JSON.parse(rawArgs || "{}") : (rawArgs || {});
  } catch {
    return JSON.stringify({ ok: false, reason: "bad_args", hint: "请提供合法 JSON 参数" });
  }

  if (args.description) {
    setAction(String(args.description).slice(0, 36));
  }

  if (name === "observe") {
    return JSON.stringify({ ok: true, ...buildRichObservation(bot, marks.list()) });
  }

  if (name === "go") {
    const mode = args.mode || "point";

    if (mode === "turn") {
      if (Number.isFinite(Number(args.x)) && Number.isFinite(Number(args.z))) {
        const y = Number.isFinite(Number(args.y)) ? Number(args.y) : bot.entity.position.y + 1.5;
        await bot.lookAt(new Vec3(Number(args.x), y, Number(args.z)), false).catch(() => {});
        return JSON.stringify({ ok: true, mode: "turn", lookedAt: [Math.round(args.x), Math.round(y), Math.round(args.z)] });
      }
      const deg = Number(args.degrees || 90);
      const newYaw = bot.entity.yaw - (deg * Math.PI) / 180;
      await bot.look(newYaw, 0, false).catch(() => {});
      return JSON.stringify({ ok: true, mode: "turn", degrees: deg });
    }

    if (mode === "target") {
      const wanted = String(args.target || "").toLowerCase();
      const pos = bot.entity.position;
      const ent = bot.nearestEntity((e) => {
        if (!e || e === bot.entity) return false;
        const label = e.type === "player" ? (e.username || "") : (e.name || "");
        return label.toLowerCase().includes(wanted) && e.position.distanceTo(pos) <= 32;
      });
      if (!ent) {
        return JSON.stringify({ ok: false, reason: "not_found", hint: "附近没找到这个目标，先 observe 确认位置。" });
      }
      const res = await gotoGoal(bot, new goals.GoalNear(ent.position.x, ent.position.y, ent.position.z, 2), 12000);
      if (bot.entities[ent.id]) {
        await bot.lookAt(ent.position.offset(0, ent.height * 0.8, 0), false).catch(() => {});
      }
      if (!res.ok) return goBlockedResponse(bot, res.reason);
      const p = bot.entity.position;
      return JSON.stringify({
        ok: true,
        mode: "target",
        pos: [Math.round(p.x), Math.round(p.y), Math.round(p.z)],
        near: buildNearSummary(bot),
      });
    }

    if (mode === "wander") {
      const ways = findWalkableWays(bot);
      const r = Math.max(6, Math.min(20, Number(args.radius || 12)));
      let tx, tz;
      if (ways.length > 0 && Math.random() < 0.75) {
        const pick = ways[Math.floor(Math.random() * ways.length)];
        const dx = pick.x - bot.entity.position.x;
        const dz = pick.z - bot.entity.position.z;
        const len = Math.max(1, Math.hypot(dx, dz));
        tx = Math.round(bot.entity.position.x + (dx / len) * r);
        tz = Math.round(bot.entity.position.z + (dz / len) * r);
      } else {
        tx = Math.round(bot.entity.position.x + (Math.random() * 2 - 1) * r);
        tz = Math.round(bot.entity.position.z + (Math.random() * 2 - 1) * r);
      }
      const res = await gotoGoal(bot, new goals.GoalXZ(tx, tz), 14000);
      if (!res.ok) return goBlockedResponse(bot, res.reason);
      const p = bot.entity.position;
      return JSON.stringify({
        ok: true,
        mode: "wander",
        pos: [Math.round(p.x), Math.round(p.y), Math.round(p.z)],
        near: buildNearSummary(bot),
      });
    }

    // mode === "point"
    const tx = Number(args.x), tz = Number(args.z);
    if (!Number.isFinite(tx) || !Number.isFinite(tz)) {
      return JSON.stringify({ ok: false, reason: "invalid_coords", hint: "请提供有效 x、z 坐标" });
    }
    const ty = Number(args.y);
    const goal =
      Number.isFinite(ty) && Math.abs(ty - bot.entity.position.y) <= 3
        ? new goals.GoalNear(tx, ty, tz, 2)
        : new goals.GoalXZ(tx, tz);
    const res = await gotoGoal(bot, goal, 16000);
    if (!res.ok) return goBlockedResponse(bot, res.reason);
    const p = bot.entity.position;
    return JSON.stringify({
      ok: true,
      mode: "point",
      pos: [Math.round(p.x), Math.round(p.y), Math.round(p.z)],
      near: buildNearSummary(bot),
    });
  }

  if (name === "attack") {
    const pos = bot.entity.position;
    const wanted = args.target ? String(args.target).toLowerCase() : "";
    const target = bot.nearestEntity((e) => {
      if (!e || !HOSTILE_NAMES.has(e.name)) return false;
      if (e.position.distanceTo(pos) > 18 || Math.abs(e.position.y - pos.y) > 3.5) return false;
      return !wanted || e.name.toLowerCase().includes(wanted);
    });
    if (!target) {
      return JSON.stringify({ ok: false, reason: "no_target", hint: "附近同高度没有可攻击的敌怪，先 observe 确认周围情况。" });
    }
    const sword =
      bot.inventory.items().find((i) => i.name === "diamond_sword") ||
      bot.inventory.items().find((i) => i.name.includes("sword"));
    if (sword) await bot.equip(sword, "hand").catch(() => {});
    bot.pvp.attack(target);
    const maxMs = Math.max(3, Math.min(10, Number(args.max_sec || 7))) * 1000;
    const start = Date.now();
    while (Date.now() - start < maxMs && bot.entities[target.id]) {
      if (bot.entity.position.distanceTo(target.position) > 20) break;
      await new Promise((r) => setTimeout(r, 350));
    }
    bot.pvp.stop();
    const defeated = !bot.entities[target.id];
    return JSON.stringify({ ok: true, target: target.name, defeated, hp: Math.round(bot.health) });
  }

  if (name === "eat") {
    const food = bot.inventory.items().find((i) => FOOD_NAMES.has(i.name));
    if (!food) {
      return JSON.stringify({ ok: false, reason: "no_food", hint: "背包里没有食物，去看看附近的箱子或农田吧。" });
    }
    try {
      await bot.equip(food, "hand");
      await bot.consume();
      return JSON.stringify({ ok: true, ate: food.name, hp: Math.round(bot.health), food: Math.round(bot.food) });
    } catch (e) {
      return JSON.stringify({ ok: false, reason: e.message });
    }
  }

  if (name === "harvest_crop") {
    const maxCount = Math.max(1, Math.min(8, Number(args.max_count || 5)));
    const mcData = require("minecraft-data")(bot.version);
    const cropNames = ["wheat", "carrots", "potatoes", "beetroots", "melon", "sugar_cane"];
    const ids = cropNames.map((n) => mcData.blocksByName[n]?.id).filter(Boolean);
    const found = bot.findBlocks({ matching: ids, maxDistance: 16, count: 32 });

    let harvested = 0;
    const picked = {};
    for (const bp of found) {
      if (harvested >= maxCount) break;
      const blk = bot.blockAt(bp);
      if (!blk) continue;
      // Only harvest mature crops (age 7 for wheat/carrots/potatoes, age 3 for beetroots, or upper sugar_cane, or melon)
      if (blk.name === "wheat" || blk.name === "carrots" || blk.name === "potatoes") {
        if ((blk.metadata ?? 0) < 7) continue;
      } else if (blk.name === "beetroots") {
        if ((blk.metadata ?? 0) < 3) continue;
      } else if (blk.name === "sugar_cane") {
        const below = bot.blockAt(bp.offset(0, -1, 0));
        if (!below || below.name !== "sugar_cane") continue; // keep base stalk
      }

      const goRes = await gotoGoal(bot, new goals.GoalNear(bp.x, bp.y, bp.z, 2.5), 7000);
      if (!goRes.ok) continue;
      const fresh = bot.blockAt(bp);
      if (!fresh || fresh.name === "air") continue;
      try {
        await bot.dig(fresh);
        harvested += 1;
        picked[fresh.name] = (picked[fresh.name] || 0) + 1;
        // Replant if farmland below
        const seedMap = { wheat: "wheat_seeds", carrots: "carrot", potatoes: "potato", beetroots: "beetroot_seeds" };
        const seedName = seedMap[fresh.name];
        if (seedName) {
          const soil = bot.blockAt(bp.offset(0, -1, 0));
          const seed = bot.inventory.items().find((i) => i.name === seedName);
          if (soil && soil.name === "farmland" && seed) {
            await bot.equip(seed, "hand").catch(() => {});
            await bot.placeBlock(soil, new Vec3(0, 1, 0)).catch(() => {});
          }
        }
      } catch {}
    }
    if (harvested === 0) {
      return JSON.stringify({ ok: false, reason: "no_mature_crops", hint: "附近 16 格内暂无成熟作物，可以去别处探索、挖矿或翻箱子。" });
    }
    return JSON.stringify({ ok: true, harvested, crops: picked });
  }

  if (name === "gather_resource") {
    const kw = String(args.block || "log").toLowerCase();
    const maxCount = Math.max(1, Math.min(5, Number(args.max_count || 3)));
    const mcData = require("minecraft-data")(bot.version);
    const ids = Object.values(mcData.blocksByName)
      .filter((b) => b.name.includes(kw))
      .map((b) => b.id);
    if (ids.length === 0) {
      return JSON.stringify({ ok: false, reason: "unknown_block", hint: "未识别的资源名，可用 log / coal_ore / iron_ore / stone。" });
    }
    const found = bot.findBlocks({ matching: ids, maxDistance: 18, count: 20 });
    if (found.length === 0) {
      return JSON.stringify({ ok: false, reason: "not_found", hint: `附近 18 格内没有找到 ${kw}，用 go(mode='wander', radius=16) 往城外或山边找找。` });
    }
    const toolItem = kw.includes("log") || kw.includes("wood")
      ? bot.inventory.items().find((i) => i.name.includes("axe"))
      : bot.inventory.items().find((i) => i.name.includes("pickaxe"));
    if (toolItem) await bot.equip(toolItem, "hand").catch(() => {});

    let dug = 0;
    for (const bp of found) {
      if (dug >= maxCount) break;
      const res = await gotoGoal(bot, new goals.GoalNear(bp.x, bp.y, bp.z, 2.5), 8000);
      if (!res.ok) continue;
      const blk = bot.blockAt(bp);
      if (!blk || blk.name === "air") continue;
      try {
        await bot.dig(blk);
        dug += 1;
      } catch {}
    }
    return JSON.stringify({ ok: dug > 0, gathered: dug, block: kw });
  }

  if (name === "place_torch") {
    const torch = bot.inventory.items().find((i) => i.name === "torch");
    if (!torch) return JSON.stringify({ ok: false, reason: "no_torch" });
    const ground = bot.blockAt(bot.entity.position.offset(0, -1, 0));
    if (!ground || ground.boundingBox !== "block") {
      return JSON.stringify({ ok: false, reason: "no_solid_ground" });
    }
    try {
      await bot.equip(torch, "hand");
      await bot.placeBlock(ground, new Vec3(0, 1, 0));
      return JSON.stringify({ ok: true, placedAt: [Math.round(bot.entity.position.x), Math.round(bot.entity.position.y), Math.round(bot.entity.position.z)] });
    } catch (e) {
      return JSON.stringify({ ok: false, reason: e.message });
    }
  }

  if (name === "interact_chest") {
    const x = Math.round(Number(args.x)), y = Math.round(Number(args.y)), z = Math.round(Number(args.z));
    const act = args.action || "inspect";
    await gotoGoal(bot, new goals.GoalNear(x, y + 1, z, 2.5), 9000);
    const block = bot.blockAt(new Vec3(x, y, z));
    if (!block || (!block.name.includes("chest") && !block.name.includes("barrel"))) {
      return JSON.stringify({ ok: false, reason: "not_found", hint: "这里没有箱子或木桶，去别处逛逛吧。" });
    }
    if (bot.entity.position.distanceTo(block.position) > 4.5) {
      return JSON.stringify({ ok: false, reason: "too_far", hint: "走不到这个箱子旁边，别再试它了，换个方向探索吧。" });
    }
    try {
      const chest = await Promise.race([
        bot.openContainer(block),
        new Promise((_, rej) => setTimeout(() => rej(new Error("open_timeout")), 4000)),
      ]);
      const summary = {};
      for (const item of chest.containerItems()) {
        summary[item.name] = (summary[item.name] || 0) + item.count;
      }
      if (act === "inspect") {
        chest.close();
        return JSON.stringify({ ok: true, action: "inspect", items: summary });
      }
      if (act === "take") {
        let taken = 0;
        for (const item of chest.containerItems()) {
          await chest.withdraw(item.type, null, item.count).catch(() => {});
          taken += item.count;
        }
        chest.close();
        return JSON.stringify({ ok: true, action: "take", taken, items: summary });
      }
      if (act === "put") {
        let put = 0;
        for (const item of bot.inventory.items()) {
          if (
            item.name.includes("sword") ||
            item.name.includes("pickaxe") ||
            item.name.includes("axe") ||
            item.name.includes("hoe") ||
            item.name.includes("shield") ||
            item.name === "torch" ||
            FOOD_NAMES.has(item.name)
          ) continue;
          await chest.deposit(item.type, null, item.count).catch(() => {});
          put += item.count;
        }
        chest.close();
        return JSON.stringify({ ok: true, action: "put", put });
      }
      chest.close();
      return JSON.stringify({ ok: false, reason: "unknown_action" });
    } catch (e) {
      return JSON.stringify({
        ok: false,
        reason: e.message,
        hint: "这个箱子上方可能被方块压住或被隔断打不开，别再重复试这个箱子，去别的地方探索吧。",
      });
    }
  }

  if (name === "sleep") {
    const x = Math.round(Number(args.x)), y = Math.round(Number(args.y)), z = Math.round(Number(args.z));
    await gotoGoal(bot, new goals.GoalNear(x, y, z, 2), 10000);
    const block = bot.blockAt(new Vec3(x, y, z));
    if (!block || !block.name.includes("bed")) {
      return JSON.stringify({ ok: false, reason: "not_a_bed", hint: "这里没有床，先 observe 找附近的 bed。" });
    }
    try {
      await bot.sleep(block);
      await new Promise((r) => setTimeout(r, 3000));
      return JSON.stringify({ ok: true, sleeping: Boolean(bot.isSleeping) });
    } catch (e) {
      return JSON.stringify({ ok: false, reason: e.message, hint: "现在可能不是晚上或附近有怪，稍后再试。" });
    }
  }

  if (name === "mark") {
    const act = args.action;
    if (act === "list") return JSON.stringify({ ok: true, marks: marks.list() });
    if (act === "save") {
      const label = String(args.name || "").trim().slice(0, 16);
      if (!label) return JSON.stringify({ ok: false, reason: "missing_name", hint: "请给地点起一个简短名字" });
      const p = bot.entity.position;
      const saved = marks.save(label, [Math.round(p.x), Math.round(p.y), Math.round(p.z)], String(args.note || "").slice(0, 40));
      return JSON.stringify(saved);
    }
    if (act === "delete") {
      const label = String(args.name || "").trim();
      return JSON.stringify(marks.remove(label));
    }
    return JSON.stringify({ ok: false, reason: "unknown_action" });
  }

  if (name === "chat") {
    const text = String(args.message || "").trim().slice(0, 100);
    if (!text) return JSON.stringify({ ok: false, reason: "empty" });
    bot.chat(text);
    return JSON.stringify({ ok: true, said: text });
  }

  return JSON.stringify({ ok: false, reason: `unknown_tool:${name}` });
}

module.exports = { TOOL_SCHEMAS, executeTool };
