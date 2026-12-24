const { Vec3 } = require("vec3");
const { goals } = require("mineflayer-pathfinder");
const { LANDMARKS, HOSTILE_NAMES } = require("./world");

const FOOD_NAMES = new Set([
  "cooked_beef", "cooked_porkchop", "cooked_chicken", "cooked_mutton",
  "bread", "baked_potato", "golden_carrot", "apple", "melon_slice", "carrot",
]);

const TOOL_SCHEMAS = [
  {
    type: "function",
    function: {
      name: "observe",
      description: "查看当前精确坐标、血量、饱食、昼夜、周边24格生物、附近箱子与背包。",
      parameters: { type: "object", properties: {} },
    },
  },
  {
    type: "function",
    function: {
      name: "move_to",
      description: "A* 寻路走到指定坐标，或直接传入地标名(plaza/north_gate/south_gate/west_gate/east_gate/farm/pasture/storage/home)。",
      parameters: {
        type: "object",
        properties: {
          landmark: { type: "string", description: "可选地标名" },
          x: { type: "number" },
          y: { type: "number" },
          z: { type: "number" },
          range: { type: "number", description: "到达容差格数，默认2" },
        },
      },
    },
  },
  {
    type: "function",
    function: {
      name: "wander",
      description: "在附近随机漫步几格并自然转头张望，适合巡视或放松。",
      parameters: {
        type: "object",
        properties: {
          radius: { type: "number", description: "漫步半径(4-14格)，默认8" },
        },
      },
    },
  },
  {
    type: "function",
    function: {
      name: "look_at",
      description: "转头看向指定坐标或附近某个实体/玩家。",
      parameters: {
        type: "object",
        properties: {
          x: { type: "number" },
          y: { type: "number" },
          z: { type: "number" },
        },
        required: ["x", "y", "z"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "attack",
      description: "装备最佳武器并攻击附近指定或最近的敌对生物。",
      parameters: {
        type: "object",
        properties: {
          target: { type: "string", description: "可选怪物名，如 creeper/skeleton/zombie；留空打最近的敌怪" },
          max_sec: { type: "number", description: "最长追击秒数(3-12)，默认7" },
        },
      },
    },
  },
  {
    type: "function",
    function: {
      name: "eat",
      description: "从背包中装备并食用食物恢复生命或饱食度。",
      parameters: { type: "object", properties: {} },
    },
  },
  {
    type: "function",
    function: {
      name: "chest_take",
      description: "走到指定坐标的箱子旁并取出箱内物品。",
      parameters: {
        type: "object",
        properties: {
          x: { type: "number" },
          y: { type: "number" },
          z: { type: "number" },
        },
        required: ["x", "y", "z"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "chest_put",
      description: "走到指定坐标的箱子旁，将背包里的农牧/采集物资存入（保留武器、工具和食物）。",
      parameters: {
        type: "object",
        properties: {
          x: { type: "number" },
          y: { type: "number" },
          z: { type: "number" },
        },
        required: ["x", "y", "z"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "chat",
      description: "在游戏公屏发言（仅在有玩家在线或需要回应玩家时使用，简短自然）。",
      parameters: {
        type: "object",
        properties: {
          message: { type: "string", description: "简短中文发言" },
        },
        required: ["message"],
      },
    },
  },
];

async function gotoPos(bot, x, y, z, range = 2, timeoutMs = 18000) {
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

function buildObservation(bot) {
  const pos = bot.entity.position;
  const isNight = bot.time ? (bot.time.timeOfDay >= 12500 && bot.time.timeOfDay <= 23500) : false;
  const players = Object.values(bot.players)
    .filter((p) => p.username !== bot.username && p.entity)
    .map((p) => ({
      name: p.username,
      pos: [Math.round(p.entity.position.x), Math.round(p.entity.position.y), Math.round(p.entity.position.z)],
      dist: Math.round(p.entity.position.distanceTo(pos)),
    }));
  const hostiles = Object.values(bot.entities)
    .filter((e) => e && HOSTILE_NAMES.has(e.name) && e.position.distanceTo(pos) <= 20 && Math.abs(e.position.y - pos.y) <= 3.5)
    .map((e) => ({
      name: e.name,
      pos: [Math.round(e.position.x), Math.round(e.position.y), Math.round(e.position.z)],
      dist: Math.round(e.position.distanceTo(pos)),
    }))
    .sort((a, b) => a.dist - b.dist)
    .slice(0, 6);
  const inv = {};
  for (const item of bot.inventory.items()) {
    inv[item.name] = (inv[item.name] || 0) + item.count;
  }
  return {
    pos: [Math.round(pos.x), Math.round(pos.y), Math.round(pos.z)],
    hp: Math.round(bot.health || 0),
    food: Math.round(bot.food || 0),
    time: isNight ? "night" : "day",
    players,
    hostiles,
    inv,
  };
}

async function executeTool(name, rawArgs, ctx) {
  const { bot, setAction } = ctx;
  if (!bot || !bot.entity) return "错误：当前离线";

  let args = {};
  try {
    args = typeof rawArgs === "string" ? JSON.parse(rawArgs || "{}") : (rawArgs || {});
  } catch {
    return "错误：工具参数 JSON 无效";
  }

  if (name === "observe") {
    setAction("观察周边环境");
    return JSON.stringify(buildObservation(bot));
  }

  if (name === "move_to") {
    let tx = Number(args.x), ty = Number(args.y), tz = Number(args.z);
    let label = "";
    if (args.landmark && LANDMARKS[args.landmark]) {
      const lm = LANDMARKS[args.landmark];
      tx = lm.x; ty = lm.y; tz = lm.z; label = lm.label;
    }
    if (!Number.isFinite(tx) || !Number.isFinite(ty) || !Number.isFinite(tz)) {
      return "错误：缺少有效坐标或地标";
    }
    setAction(label ? `前往 ${label}` : `移动到 [${Math.round(tx)}, ${Math.round(ty)}, ${Math.round(tz)}]`);
    const ok = await gotoPos(bot, tx, ty, tz, Number(args.range || 2), 18000);
    const p = bot.entity.position;
    return `${ok ? "已到达" : "已尽量靠近"}目标，当前坐标 [${Math.round(p.x)}, ${Math.round(p.y)}, ${Math.round(p.z)}]`;
  }

  if (name === "wander") {
    const r = Math.max(4, Math.min(14, Number(args.radius || 8)));
    const p = bot.entity.position;
    const dx = Math.round((Math.random() * 2 - 1) * r);
    const dz = Math.round((Math.random() * 2 - 1) * r);
    const tx = Math.max(275, Math.min(333, Math.round(p.x) + dx));
    const tz = Math.max(-493, Math.min(-435, Math.round(p.z) + dz));
    setAction(`漫步巡视 -> [${tx}, ${Math.round(p.y)}, ${tz}]`);
    const ok = await gotoPos(bot, tx, Math.round(p.y), tz, 2, 12000);
    // Natural head glance after walking
    const lookYaw = bot.entity.yaw + (Math.random() - 0.5) * 1.4;
    await bot.look(lookYaw, (Math.random() - 0.5) * 0.25, false).catch(() => {});
    const np = bot.entity.position;
    return `${ok ? "漫步到达" : "漫步停在"} [${Math.round(np.x)}, ${Math.round(np.y)}, ${Math.round(np.z)}]`;
  }

  if (name === "look_at") {
    const x = Number(args.x), y = Number(args.y), z = Number(args.z);
    if (!Number.isFinite(x) || !Number.isFinite(y) || !Number.isFinite(z)) return "错误：坐标无效";
    setAction(`张望 [${Math.round(x)}, ${Math.round(y)}, ${Math.round(z)}]`);
    await bot.lookAt(new Vec3(x, y, z), false).catch(() => {});
    return `已看向 [${Math.round(x)}, ${Math.round(y)}, ${Math.round(z)}]`;
  }

  if (name === "attack") {
    const pos = bot.entity.position;
    const wanted = args.target ? String(args.target).toLowerCase() : "";
    const target = bot.nearestEntity((e) => {
      if (!e || !HOSTILE_NAMES.has(e.name) || e.position.distanceTo(pos) > 18 || Math.abs(e.position.y - pos.y) > 3.5) return false;
      return !wanted || e.name.toLowerCase().includes(wanted);
    });
    if (!target) return "附近 18 格内没有可攻击的敌对目标";
    const sword = bot.inventory.items().find((i) => i.name.includes("sword"));
    if (sword) await bot.equip(sword, "hand").catch(() => {});
    setAction(`迎战 ${target.name}`);
    bot.pvp.attack(target);
    const maxMs = Math.max(3, Math.min(12, Number(args.max_sec || 7))) * 1000;
    const start = Date.now();
    while (Date.now() - start < maxMs && bot.entities[target.id]) {
      if (bot.entity.position.distanceTo(target.position) > 22) break;
      await new Promise((r) => setTimeout(r, 400));
    }
    bot.pvp.stop();
    const dead = !bot.entities[target.id];
    return dead
      ? `已击杀 ${target.name}，当前 HP ${Math.round(bot.health)}/20`
      : `与 ${target.name} 交战结束（未击杀或已脱离），当前 HP ${Math.round(bot.health)}/20`;
  }

  if (name === "eat") {
    const food = bot.inventory.items().find((i) => FOOD_NAMES.has(i.name));
    if (!food) return "背包里没有可食用的食物";
    setAction(`进食 ${food.name}`);
    try {
      await bot.equip(food, "hand");
      await bot.consume();
      return `已食用 ${food.name}，当前 HP ${Math.round(bot.health)}/20，饱食 ${Math.round(bot.food)}/20`;
    } catch (e) {
      return `进食失败：${e.message}`;
    }
  }

  if (name === "chest_take") {
    const x = Math.round(Number(args.x)), y = Math.round(Number(args.y)), z = Math.round(Number(args.z));
    setAction(`前往箱子 [${x},${y},${z}] 取货`);
    await gotoPos(bot, x, y + 1, z, 3, 15000);
    const block = bot.blockAt(new Vec3(x, y, z));
    if (!block || !block.name.includes("chest")) return `位置 [${x},${y},${z}] 未找到箱子`;
    let taken = 0;
    try {
      const chest = await bot.openContainer(block);
      for (const item of chest.containerItems()) {
        await chest.withdraw(item.type, null, item.count).catch(() => {});
        taken += item.count;
      }
      chest.close();
      return `已从 [${x},${y},${z}] 取出 ${taken} 件物品`;
    } catch (e) {
      return `开箱取货失败：${e.message}`;
    }
  }

  if (name === "chest_put") {
    const x = Math.round(Number(args.x)), y = Math.round(Number(args.y)), z = Math.round(Number(args.z));
    setAction(`前往箱子 [${x},${y},${z}] 存货`);
    await gotoPos(bot, x + 1, y, z, 2, 15000);
    const block = bot.blockAt(new Vec3(x, y, z));
    if (!block || !block.name.includes("chest")) return `位置 [${x},${y},${z}] 未找到箱子`;
    let put = 0;
    try {
      const chest = await bot.openContainer(block);
      for (const item of bot.inventory.items()) {
        if (item.name.includes("sword") || item.name.includes("pickaxe") || FOOD_NAMES.has(item.name)) continue;
        await chest.deposit(item.type, null, item.count).catch(() => {});
        put += item.count;
      }
      chest.close();
      return `已向 [${x},${y},${z}] 存入 ${put} 件物品`;
    } catch (e) {
      return `开箱存货失败：${e.message}`;
    }
  }

  if (name === "chat") {
    const text = String(args.message || "").trim().slice(0, 100);
    if (!text) return "空发言已忽略";
    bot.chat(text);
    return `已发言：${text}`;
  }

  return `未知工具：${name}`;
}

module.exports = { TOOL_SCHEMAS, executeTool, buildObservation };
