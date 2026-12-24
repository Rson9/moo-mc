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

// Hard-protected Moo Town perimeter (surface, walls, water elevators, redstone layer, sky villa)
const TOWN_PROTECTED = { minX: 268, maxX: 340, minZ: -500, maxZ: -428 };
const TOWN_DIG_ALLOW = new Set([
  "wheat", "carrots", "potatoes", "beetroots", "sugar_cane", "melon", "pumpkin",
]);
const NATURAL_LOGS = new Set([
  "oak_log", "spruce_log", "birch_log", "jungle_log", "acacia_log", "dark_oak_log", "cherry_log", "mangrove_log",
]);

function isInProtectedTown(x, z) {
  return (
    x >= TOWN_PROTECTED.minX &&
    x <= TOWN_PROTECTED.maxX &&
    z >= TOWN_PROTECTED.minZ &&
    z <= TOWN_PROTECTED.maxZ
  );
}

function isAllowedNaturalDig(blockName, x, z) {
  if (isInProtectedTown(x, z)) {
    return TOWN_DIG_ALLOW.has(blockName);
  }
  if (TOWN_DIG_ALLOW.has(blockName) || NATURAL_LOGS.has(blockName)) return true;
  if (blockName === "stone" || blockName === "deepslate" || blockName === "gravel" || blockName === "sand" || blockName === "dirt" || blockName === "grass_block") return true;
  if (blockName.endsWith("_ore")) return true;
  return false;
}

const DESC_PROP = {
  type: "string",
  description: "用第一人称说一句你正在做什么，20字以内，不写坐标和工具名。",
};

const TOOL_SCHEMAS = [
  {
    type: "function",
    function: {
      name: "observe",
      description: "观察当前世界：4方向地形、周边生物、附近可交互方块、背包与书签。",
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
      description: "移动、转向或传送。point=A*寻路到x,z；target=走向玩家/生物；wander=自由探索；turn=转身；tp=直接传送（掉水/卡死/回书签/找玩家）。",
      parameters: {
        type: "object",
        properties: {
          description: DESC_PROP,
          mode: { type: "string", enum: ["point", "target", "wander", "turn", "tp"] },
          x: { type: "number" },
          y: { type: "number" },
          z: { type: "number" },
          target: { type: "string", description: "target/tp 时的玩家或生物名" },
          mark: { type: "string", description: "tp 时的书签名" },
          radius: { type: "number", description: "wander 半径(6-20)，默认12" },
          degrees: { type: "number", description: "turn 相对角度" },
        },
        required: ["description", "mode"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "dig",
      description: "破坏或采集方块（自动切最佳工具）。可传具体坐标(x,y,z)，或传方块关键词 block + count 批量采集。",
      parameters: {
        type: "object",
        properties: {
          description: DESC_PROP,
          x: { type: "number" },
          y: { type: "number" },
          z: { type: "number" },
          block: { type: "string", description: "按关键词寻找采集，如 wheat/carrots/sugar_cane/log/coal_ore/iron_ore/stone" },
          count: { type: "number", description: "采集数量(1-6)，默认3" },
        },
        required: ["description"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "place",
      description: "放置背包里的方块或物品（插火把、补种、铺路、建造）。不传坐标时默认放在当前脚下或身旁。",
      parameters: {
        type: "object",
        properties: {
          description: DESC_PROP,
          item: { type: "string", description: "物品名，如 torch/oak_planks/cobblestone/wheat_seeds/carrot/crafting_table" },
          x: { type: "number" },
          y: { type: "number" },
          z: { type: "number" },
        },
        required: ["description", "item"],
      },
    },
  },
  {
    type: "function",
    function: {
      name: "use",
      description: "交互与使用：eat(进食)、attack(打怪)、sleep(睡床)、chest(翻/取/存箱子)、craft(合成物品)。",
      parameters: {
        type: "object",
        properties: {
          description: DESC_PROP,
          action: { type: "string", enum: ["eat", "attack", "sleep", "chest", "craft"] },
          target: { type: "string", description: "attack 的怪物名" },
          chest_op: { type: "string", enum: ["inspect", "take", "put"], description: "chest 操作类型" },
          item: { type: "string", description: "craft 的目标物品名，如 oak_planks/stick/torch/chest/crafting_table" },
          count: { type: "number", description: "craft 次数或 attack 秒数" },
          x: { type: "number" },
          y: { type: "number" },
          z: { type: "number" },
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
          description: DESC_PROP,
          action: { type: "string", enum: ["save", "list", "delete"] },
          name: { type: "string" },
          note: { type: "string" },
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
          message: { type: "string" },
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
      if (bot.entity.position.distanceTo(lastPos) < 0.25) {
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
    self: { pos: [Math.round(p.x), Math.round(p.y), Math.round(p.z)], ways },
    hint: ways.length
      ? "被挡住了。可用 self.ways 里的坐标绕开，或掉水/卡死时直接用 go(mode='tp') 脱困。"
      : "周围卡住了，可直接用 go(mode='tp') 传送到空地或已保存的书签。",
  });
}

async function equipBestToolFor(bot, blockName) {
  const items = bot.inventory.items();
  let tool = null;
  if (blockName.includes("log") || blockName.includes("plank") || blockName.includes("wood")) {
    tool = items.find((i) => i.name.includes("axe"));
  } else if (blockName.includes("ore") || blockName.includes("stone") || blockName.includes("cobble") || blockName.includes("deepslate")) {
    tool = items.find((i) => i.name.includes("pickaxe"));
  }
  if (tool) await bot.equip(tool, "hand").catch(() => {});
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

  if (args.description) setAction(String(args.description).slice(0, 36));

  if (name === "observe") {
    return JSON.stringify({ ok: true, ...buildRichObservation(bot, marks.list()) });
  }

  if (name === "go") {
    const mode = args.mode || "point";

    if (mode === "tp") {
      bot.pathfinder.setGoal(null);
      let tpCmd = "";
      if (args.mark) {
        const m = marks.list().find((x) => x.name === args.mark);
        if (!m) return JSON.stringify({ ok: false, reason: "mark_not_found", hint: "没有这个书签，先 mark(list) 查看。" });
        tpCmd = `tp ${bot.username} ${m.pos[0]} ${m.pos[1]} ${m.pos[2]}`;
      } else if (args.target) {
        tpCmd = `tp ${bot.username} ${String(args.target).replace(/[^a-zA-Z0-9_]/g, "")}`;
      } else if (Number.isFinite(Number(args.x)) && Number.isFinite(Number(args.z))) {
        const ty = Number.isFinite(Number(args.y)) ? Math.round(Number(args.y)) : 66;
        tpCmd = `tp ${bot.username} ${Math.round(Number(args.x))} ${ty} ${Math.round(Number(args.z))}`;
      } else {
        // Default rescue teleport to dry nearby ground or first mark
        const firstMark = marks.list()[0];
        tpCmd = firstMark
          ? `tp ${bot.username} ${firstMark.pos[0]} ${firstMark.pos[1]} ${firstMark.pos[2]}`
          : `tp ${bot.username} 304 66 -468`;
      }
      const res = await rconExec({ tp: tpCmd });
      await new Promise((r) => setTimeout(r, 400));
      const p = bot.entity.position;
      return JSON.stringify({
        ok: true,
        mode: "tp",
        pos: [Math.round(p.x), Math.round(p.y), Math.round(p.z)],
        result: (res.tp || "").trim(),
        near: buildNearSummary(bot),
      });
    }

    if (mode === "turn") {
      if (Number.isFinite(Number(args.x)) && Number.isFinite(Number(args.z))) {
        const y = Number.isFinite(Number(args.y)) ? Number(args.y) : bot.entity.position.y + 1.5;
        await bot.lookAt(new Vec3(Number(args.x), y, Number(args.z)), false).catch(() => {});
        return JSON.stringify({ ok: true, mode: "turn" });
      }
      const deg = Number(args.degrees || 90);
      await bot.look(bot.entity.yaw - (deg * Math.PI) / 180, 0, false).catch(() => {});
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
      if (!ent) return JSON.stringify({ ok: false, reason: "not_found", hint: "附近没找到目标，先 observe 看看。" });
      const res = await gotoGoal(bot, new goals.GoalNear(ent.position.x, ent.position.y, ent.position.z, 2), 12000);
      if (bot.entities[ent.id]) await bot.lookAt(ent.position.offset(0, ent.height * 0.8, 0), false).catch(() => {});
      if (!res.ok) return goBlockedResponse(bot, res.reason);
      const p = bot.entity.position;
      return JSON.stringify({ ok: true, mode: "target", pos: [Math.round(p.x), Math.round(p.y), Math.round(p.z)], near: buildNearSummary(bot) });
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
      return JSON.stringify({ ok: true, mode: "wander", pos: [Math.round(p.x), Math.round(p.y), Math.round(p.z)], near: buildNearSummary(bot) });
    }

    // point
    const tx = Number(args.x), tz = Number(args.z);
    if (!Number.isFinite(tx) || !Number.isFinite(tz)) {
      return JSON.stringify({ ok: false, reason: "invalid_coords", hint: "请提供有效 x、z 坐标" });
    }
    const ty = Number(args.y);
    const goal = Number.isFinite(ty) && Math.abs(ty - bot.entity.position.y) <= 3
      ? new goals.GoalNear(tx, ty, tz, 2)
      : new goals.GoalXZ(tx, tz);
    const res = await gotoGoal(bot, goal, 15000);
    if (!res.ok) return goBlockedResponse(bot, res.reason);
    const p = bot.entity.position;
    return JSON.stringify({ ok: true, mode: "point", pos: [Math.round(p.x), Math.round(p.y), Math.round(p.z)], near: buildNearSummary(bot) });
  }

  if (name === "dig") {
    // Specific block coordinate
    if (Number.isFinite(Number(args.x)) && Number.isFinite(Number(args.y)) && Number.isFinite(Number(args.z))) {
      const bp = new Vec3(Math.round(args.x), Math.round(args.y), Math.round(args.z));
      const peek = bot.blockAt(bp);
      if (!peek || peek.name === "air") return JSON.stringify({ ok: false, reason: "air" });
      if (!isAllowedNaturalDig(peek.name, bp.x, bp.z)) {
        return JSON.stringify({
          ok: false,
          reason: "town_protected",
          hint: isInProtectedTown(bp.x, bp.z)
            ? "城内建筑与设施受严格保护，禁止破坏！城内只能收割农作物，想挖矿或砍树请到城墙外（x<268 或 x>340 或 z<-500 或 z>-428）。"
            : `禁止破坏建筑类方块 (${peek.name})，只允许采集自然原木、矿石、原石或农作物。`,
        });
      }
      await gotoGoal(bot, new goals.GoalNear(bp.x, bp.y, bp.z, 3), 9000);
      const blk = bot.blockAt(bp);
      if (!blk || blk.name === "air" || !isAllowedNaturalDig(blk.name, bp.x, bp.z)) {
        return JSON.stringify({ ok: false, reason: "protected_or_air" });
      }
      await equipBestToolFor(bot, blk.name);
      try {
        await bot.dig(blk);
        return JSON.stringify({ ok: true, dug: blk.name, pos: [bp.x, bp.y, bp.z] });
      } catch (e) {
        return JSON.stringify({ ok: false, reason: e.message });
      }
    }

    // Keyword batch dig
    const kw = String(args.block || "").toLowerCase();
    if (!kw) return JSON.stringify({ ok: false, reason: "missing_target", hint: "请提供坐标或 block 关键词" });
    const maxCount = Math.max(1, Math.min(6, Number(args.count || 3)));
    const mcData = require("minecraft-data")(bot.version);
    const ids = Object.values(mcData.blocksByName)
      .filter((b) => {
        if (!b.name.includes(kw)) return false;
        // Never match architectural blocks (stone_bricks, stripped_log, planks, stairs, slabs, walls)
        if (b.name.includes("brick") || b.name.includes("stripped") || b.name.includes("plank") || b.name.includes("stair") || b.name.includes("slab") || b.name.includes("wall") || b.name.includes("smooth")) {
          return false;
        }
        return true;
      })
      .map((b) => b.id);
    if (!ids.length) return JSON.stringify({ ok: false, reason: "unknown_or_protected_block", hint: "只能采集自然资源（wheat/carrots/sugar_cane/oak_log/coal_ore/iron_ore/stone）。" });

    const found = bot.findBlocks({ matching: ids, maxDistance: 16, count: 32 });
    let dug = 0;
    const summary = {};
    for (const bp of found) {
      if (dug >= maxCount) break;
      const blk = bot.blockAt(bp);
      if (!blk || !isAllowedNaturalDig(blk.name, bp.x, bp.z)) continue;
      if ((blk.name === "wheat" || blk.name === "carrots" || blk.name === "potatoes") && (blk.metadata ?? 0) < 7) continue;
      if (blk.name === "sugar_cane") {
        const below = bot.blockAt(bp.offset(0, -1, 0));
        if (!below || below.name !== "sugar_cane") continue;
      }
      const goRes = await gotoGoal(bot, new goals.GoalNear(bp.x, bp.y, bp.z, 2.5), 7000);
      if (!goRes.ok) continue;
      const fresh = bot.blockAt(bp);
      if (!fresh || fresh.name === "air" || !isAllowedNaturalDig(fresh.name, bp.x, bp.z)) continue;
      await equipBestToolFor(bot, fresh.name);
      try {
        await bot.dig(fresh);
        dug += 1;
        summary[fresh.name] = (summary[fresh.name] || 0) + 1;
      } catch {}
    }
    if (dug === 0) {
      return JSON.stringify({
        ok: false,
        reason: "none_dug",
        hint: `附近没找到允许采集的 ${kw}（城内建筑受保护仅可收割作物，砍树挖矿请先去城墙外）。`,
      });
    }
    return JSON.stringify({ ok: true, dug, items: summary });
  }

  if (name === "place") {
    const itemName = String(args.item || "").toLowerCase();
    const item = bot.inventory.items().find((i) => i.name === itemName || i.name.includes(itemName));
    if (!item) return JSON.stringify({ ok: false, reason: "no_item", hint: `背包里没有 ${itemName}，先 observe 看背包或用 use(craft) 合成。` });

    const isSeed = item.name.includes("seed") || item.name === "carrot" || item.name === "potato";
    let targetPos;
    if (isSeed) {
      // Auto-snap to nearest empty farmland (farmland with air above) within 6 blocks if requested spot isn't empty farmland
      const reqPos =
        Number.isFinite(Number(args.x)) && Number.isFinite(Number(args.y)) && Number.isFinite(Number(args.z))
          ? new Vec3(Math.round(args.x), Math.round(args.y), Math.round(args.z))
          : null;
      const reqOk =
        reqPos &&
        bot.blockAt(reqPos)?.name === "air" &&
        bot.blockAt(reqPos.offset(0, -1, 0))?.name === "farmland";
      if (reqOk) {
        targetPos = reqPos;
      } else {
        const mcData = require("minecraft-data")(bot.version);
        const soils = bot.findBlocks({ matching: mcData.blocksByName.farmland?.id, maxDistance: 6, count: 24 });
        const emptySoil = soils.find((s) => bot.blockAt(s.offset(0, 1, 0))?.name === "air");
        if (!emptySoil) {
          return JSON.stringify({ ok: false, reason: "no_empty_farmland", hint: "附近 6 格内没有空耕地了，不用再补种，去干别的事吧。" });
        }
        targetPos = emptySoil.offset(0, 1, 0);
      }
      if (bot.entity.position.distanceTo(targetPos) > 4) {
        await gotoGoal(bot, new goals.GoalNear(targetPos.x, targetPos.y, targetPos.z, 2.5), 7000);
      }
    } else if (Number.isFinite(Number(args.x)) && Number.isFinite(Number(args.y)) && Number.isFinite(Number(args.z))) {
      targetPos = new Vec3(Math.round(args.x), Math.round(args.y), Math.round(args.z));
      if (bot.entity.position.distanceTo(targetPos) > 4) {
        await gotoGoal(bot, new goals.GoalNear(targetPos.x, targetPos.y, targetPos.z, 2.5), 8000);
      }
    } else {
      const p = bot.entity.position;
      targetPos =
        item.name === "torch"
          ? new Vec3(Math.floor(p.x), Math.floor(p.y), Math.floor(p.z))
          : new Vec3(
              Math.floor(p.x - Math.sin(bot.entity.yaw) * 1.5),
              Math.floor(p.y),
              Math.floor(p.z - Math.cos(bot.entity.yaw) * 1.5)
            );
    }

    if (isInProtectedTown(targetPos.x, targetPos.z) && !isSeed && item.name !== "torch") {
      return JSON.stringify({
        ok: false,
        reason: "town_protected",
        hint: "城内建筑布局受保护，只允许补种农作物和插火把；想自由搭建筑请到城墙外空地（x<268 或 x>340 或 z<-500 或 z>-428）！",
      });
    }

    const below = bot.blockAt(targetPos.offset(0, -1, 0));
    if (!below || below.boundingBox !== "block") {
      return JSON.stringify({ ok: false, reason: "no_support", hint: "目标下方没有实体支撑方块，换个平地坐标再放。" });
    }
    try {
      await bot.equip(item, "hand");
      await bot.placeBlock(below, new Vec3(0, 1, 0));
      return JSON.stringify({ ok: true, placed: item.name, pos: [targetPos.x, targetPos.y, targetPos.z] });
    } catch (e) {
      return JSON.stringify({ ok: false, reason: e.message, hint: "这个位置放不下，可以走开一格再放。" });
    }
  }

  if (name === "use") {
    const act = args.action;

    if (act === "eat") {
      const food = bot.inventory.items().find((i) => FOOD_NAMES.has(i.name));
      if (!food) return JSON.stringify({ ok: false, reason: "no_food" });
      try {
        await bot.equip(food, "hand");
        await bot.consume();
        return JSON.stringify({ ok: true, ate: food.name, hp: Math.round(bot.health), food: Math.round(bot.food) });
      } catch (e) {
        return JSON.stringify({ ok: false, reason: e.message });
      }
    }

    if (act === "attack") {
      const pos = bot.entity.position;
      const wanted = args.target ? String(args.target).toLowerCase() : "";
      const target = bot.nearestEntity((e) => {
        if (!e || !HOSTILE_NAMES.has(e.name)) return false;
        if (e.position.distanceTo(pos) > 18 || Math.abs(e.position.y - pos.y) > 3.5) return false;
        return !wanted || e.name.toLowerCase().includes(wanted);
      });
      if (!target) return JSON.stringify({ ok: false, reason: "no_target", hint: "附近同高度没有敌怪。" });
      const sword =
        bot.inventory.items().find((i) => i.name === "diamond_sword") ||
        bot.inventory.items().find((i) => i.name.includes("sword"));
      if (sword) await bot.equip(sword, "hand").catch(() => {});
      bot.pvp.attack(target);
      const maxMs = Math.max(3, Math.min(10, Number(args.count || 7))) * 1000;
      const start = Date.now();
      while (Date.now() - start < maxMs && bot.entities[target.id]) {
        if (bot.entity.position.distanceTo(target.position) > 20) break;
        await new Promise((r) => setTimeout(r, 350));
      }
      bot.pvp.stop();
      return JSON.stringify({ ok: true, target: target.name, defeated: !bot.entities[target.id], hp: Math.round(bot.health) });
    }

    if (act === "sleep") {
      let block = null;
      if (Number.isFinite(Number(args.x)) && Number.isFinite(Number(args.y)) && Number.isFinite(Number(args.z))) {
        const x = Math.round(Number(args.x)), y = Math.round(Number(args.y)), z = Math.round(Number(args.z));
        await gotoGoal(bot, new goals.GoalNear(x, y, z, 2), 9000);
        const b = bot.blockAt(new Vec3(x, y, z));
        if (b && b.name.includes("bed")) block = b;
      }
      if (!block) {
        block = bot.findBlock({ matching: (b) => b.name.includes("bed"), maxDistance: 6 });
      }
      if (!block) {
        return JSON.stringify({ ok: false, reason: "not_a_bed", hint: "附近没有可睡的床，别再尝试睡觉了，去外面冒险或清怪吧。" });
      }
      try {
        await bot.sleep(block);
        await new Promise((r) => setTimeout(r, 3000));
        return JSON.stringify({ ok: true, sleeping: Boolean(bot.isSleeping) });
      } catch (e) {
        return JSON.stringify({ ok: false, reason: e.message, hint: "这张床可能被村民占了或附近有怪睡不了，别再反复试床了，去外面清怪或干点别的吧。" });
      }
    }

    if (act === "chest") {
      const x = Math.round(Number(args.x)), y = Math.round(Number(args.y)), z = Math.round(Number(args.z));
      const op = args.chest_op || "inspect";
      await gotoGoal(bot, new goals.GoalNear(x, y + 1, z, 2.5), 9000);
      const block = bot.blockAt(new Vec3(x, y, z));
      if (!block || (!block.name.includes("chest") && !block.name.includes("barrel"))) {
        return JSON.stringify({ ok: false, reason: "not_found" });
      }
      if (bot.entity.position.distanceTo(block.position) > 4.5) {
        return JSON.stringify({ ok: false, reason: "too_far", hint: "走不到箱子旁，别再试它了。" });
      }
      try {
        const chest = await Promise.race([
          bot.openContainer(block),
          new Promise((_, rej) => setTimeout(() => rej(new Error("open_timeout")), 4000)),
        ]);
        const summary = {};
        for (const item of chest.containerItems()) summary[item.name] = (summary[item.name] || 0) + item.count;
        if (op === "inspect") {
          chest.close();
          return JSON.stringify({ ok: true, op, items: summary });
        }
        if (op === "take") {
          let taken = 0;
          for (const item of chest.containerItems()) {
            await chest.withdraw(item.type, null, item.count).catch(() => {});
            taken += item.count;
          }
          chest.close();
          return JSON.stringify({ ok: true, op, taken, items: summary });
        }
        if (op === "put") {
          let put = 0;
          for (const item of bot.inventory.items()) {
            if (
              item.name.includes("sword") || item.name.includes("pickaxe") ||
              item.name.includes("axe") || item.name.includes("hoe") ||
              item.name.includes("shield") || item.name === "torch" ||
              item.name === "oak_planks" || item.name === "cobblestone" ||
              FOOD_NAMES.has(item.name)
            ) continue;
            await chest.deposit(item.type, null, item.count).catch(() => {});
            put += item.count;
          }
          chest.close();
          return JSON.stringify({ ok: true, op, put });
        }
        chest.close();
        return JSON.stringify({ ok: false, reason: "unknown_op" });
      } catch (e) {
        return JSON.stringify({ ok: false, reason: e.message, hint: "箱子打不开，别再试这个箱子。" });
      }
    }

    if (act === "craft") {
      const mcData = require("minecraft-data")(bot.version);
      const itemInfo = mcData.itemsByName[String(args.item || "").toLowerCase()];
      if (!itemInfo) return JSON.stringify({ ok: false, reason: "unknown_item" });
      const cnt = Math.max(1, Math.min(8, Number(args.count || 1)));
      const tablePos = bot.findBlock({ matching: mcData.blocksByName.crafting_table?.id, maxDistance: 6 });
      const recipes = bot.recipesFor(itemInfo.id, null, 1, tablePos || null);
      if (!recipes || recipes.length === 0) {
        return JSON.stringify({ ok: false, reason: "no_recipe_or_materials", hint: "材料不足或附近 6 格内需要工作台。" });
      }
      try {
        await bot.craft(recipes[0], cnt, tablePos || null);
        return JSON.stringify({ ok: true, crafted: itemInfo.name, count: cnt });
      } catch (e) {
        return JSON.stringify({ ok: false, reason: e.message });
      }
    }

    return JSON.stringify({ ok: false, reason: `unknown_use:${act}` });
  }

  if (name === "mark") {
    const act = args.action;
    if (act === "list") return JSON.stringify({ ok: true, marks: marks.list() });
    if (act === "save") {
      const label = String(args.name || "").trim().slice(0, 16);
      if (!label) return JSON.stringify({ ok: false, reason: "missing_name" });
      const p = bot.entity.position;
      return JSON.stringify(marks.save(label, [Math.round(p.x), Math.round(p.y), Math.round(p.z)], String(args.note || "").slice(0, 40)));
    }
    if (act === "delete") return JSON.stringify(marks.remove(String(args.name || "").trim()));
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
