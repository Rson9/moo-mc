const { Vec3 } = require("vec3");
const { goals } = require("mineflayer-pathfinder");
const { HOSTILE_NAMES } = require("./world");
const { MARK_LIMIT } = require("./prompt");
const { buildRichObservation } = require("./sense");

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
      description: "观察当前世界：8方向地形、周边生物、附近可交互方块（箱子/床/门/作物等）、自身状态与已记录地点。",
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
      name: "move_to",
      description: "平滑走到指定坐标 (x, y, z) 附近。",
      parameters: {
        type: "object",
        properties: {
          description: DESC_PROP,
          x: { type: "number" },
          y: { type: "number" },
          z: { type: "number" },
          range: { type: "number", description: "到达容差格数，默认2" },
        },
        required: ["description", "x", "y", "z"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "wander",
      description: "自由探索：朝周围开阔方向漫步几格并自然转头张望。",
      parameters: {
        type: "object",
        properties: {
          description: DESC_PROP,
          radius: { type: "number", description: "漫步半径(4-14格)，默认8" },
        },
        required: ["description"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "look_at",
      description: "转头看向指定坐标或实体方向。",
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
          name: { type: "string", description: "地点名称（save/delete 时填写，如「大仓库」「北门」）" },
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

async function gotoPos(bot, x, y, z, range = 2, timeoutMs = 16000) {
  const goal = new goals.GoalNear(x, y, z, range);
  return new Promise((resolve) => {
    let done = false;
    const finish = (ok, reason = "reached") => {
      if (done) return;
      done = true;
      clearTimeout(t);
      bot.removeListener("goal_reached", onReached);
      bot.removeListener("path_update", onPath);
      bot.pathfinder.setGoal(null);
      resolve({ ok, reason });
    };
    const onReached = () => finish(true, "reached");
    const onPath = (r) => {
      if (r.status === "noPath") finish(false, "no_path");
    };
    const t = setTimeout(() => finish(false, "timeout"), timeoutMs);
    bot.once("goal_reached", onReached);
    bot.on("path_update", onPath);
    bot.pathfinder.setGoal(goal);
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

  if (name === "move_to") {
    const tx = Number(args.x), ty = Number(args.y), tz = Number(args.z);
    if (!Number.isFinite(tx) || !Number.isFinite(ty) || !Number.isFinite(tz)) {
      return JSON.stringify({ ok: false, reason: "invalid_coords", hint: "请先 observe 获取有效坐标" });
    }
    const res = await gotoPos(bot, tx, ty, tz, Number(args.range || 2), 16000);
    const p = bot.entity.position;
    const pos = [Math.round(p.x), Math.round(p.y), Math.round(p.z)];
    if (!res.ok) {
      return JSON.stringify({
        ok: false,
        reason: res.reason,
        pos,
        hint: "这条路走不通或被挡住了，请先 observe 看 terrain 里 status 为 clear 的方向再换路。",
      });
    }
    return JSON.stringify({ ok: true, pos });
  }

  if (name === "wander") {
    const r = Math.max(4, Math.min(14, Number(args.radius || 8)));
    const p = bot.entity.position;
    const tx = Math.round(p.x + (Math.random() * 2 - 1) * r);
    const tz = Math.round(p.z + (Math.random() * 2 - 1) * r);
    const res = await gotoPos(bot, tx, Math.round(p.y), tz, 2, 12000);
    const lookYaw = bot.entity.yaw + (Math.random() - 0.5) * 1.4;
    await bot.look(lookYaw, (Math.random() - 0.5) * 0.25, false).catch(() => {});
    const np = bot.entity.position;
    return JSON.stringify({
      ok: res.ok,
      pos: [Math.round(np.x), Math.round(np.y), Math.round(np.z)],
      ...(res.ok ? {} : { hint: "附近有点挤，可以 observe 挑一个 clear 的方向走。" }),
    });
  }

  if (name === "look_at") {
    const x = Number(args.x), y = Number(args.y), z = Number(args.z);
    if (!Number.isFinite(x) || !Number.isFinite(y) || !Number.isFinite(z)) {
      return JSON.stringify({ ok: false, reason: "invalid_coords" });
    }
    await bot.lookAt(new Vec3(x, y, z), false).catch(() => {});
    return JSON.stringify({ ok: true, lookedAt: [Math.round(x), Math.round(y), Math.round(z)] });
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
    const sword = bot.inventory.items().find((i) => i.name.includes("sword"));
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
    return JSON.stringify({
      ok: true,
      target: target.name,
      defeated,
      hp: Math.round(bot.health),
    });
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

  if (name === "interact_chest") {
    const x = Math.round(Number(args.x)), y = Math.round(Number(args.y)), z = Math.round(Number(args.z));
    const act = args.action || "inspect";
    await gotoPos(bot, x, y + 1, z, 2.5, 10000);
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
          if (item.name.includes("sword") || item.name.includes("pickaxe") || FOOD_NAMES.has(item.name)) continue;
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
    await gotoPos(bot, x, y, z, 2, 14000);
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
