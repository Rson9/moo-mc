const { Vec3 } = require("vec3");
const { HOSTILE_NAMES } = require("./world");

const REL_DIRS = [
  { name: "front", offset: 0 },
  { name: "right", offset: -Math.PI / 2 },
  { name: "back", offset: Math.PI },
  { name: "left", offset: Math.PI / 2 },
];

const INTERESTING_BLOCK_KEYWORDS = [
  "chest", "barrel", "bed", "crafting_table", "furnace", "blast_furnace",
  "smoker", "enchanting_table", "anvil", "bell", "composter", "lectern",
  "lever", "button", "cauldron",
  "sugar_cane", "melon", "wheat", "carrots", "potatoes", "nether_portal",
];

function relativeDirection(botYaw, dx, dz) {
  const targetYaw = Math.atan2(-dx, -dz);
  let diff = (targetYaw - botYaw) % (Math.PI * 2);
  if (diff > Math.PI) diff -= Math.PI * 2;
  if (diff < -Math.PI) diff += Math.PI * 2;
  const deg = (diff * 180) / Math.PI;
  if (deg >= -22.5 && deg < 22.5) return "front";
  if (deg >= 22.5 && deg < 67.5) return "front_left";
  if (deg >= 67.5 && deg < 112.5) return "left";
  if (deg >= 112.5 && deg < 157.5) return "back_left";
  if (deg >= -67.5 && deg < -22.5) return "front_right";
  if (deg >= -112.5 && deg < -67.5) return "right";
  if (deg >= -157.5 && deg < -112.5) return "back_right";
  return "back";
}

function sampleTerrain8(bot) {
  const pos = bot.entity.position;
  const baseY = Math.floor(pos.y);
  const yaw = bot.entity.yaw;
  const out = [];

  for (const d of REL_DIRS) {
    const angle = yaw + d.offset;
    const dist = 4;
    const sx = Math.floor(pos.x - Math.sin(angle) * dist);
    const sz = Math.floor(pos.z - Math.cos(angle) * dist);

    // Find walkable surface within [baseY - 3, baseY + 3]
    let foundY = null;
    let surface = "air";
    for (let y = baseY + 2; y >= baseY - 3; y--) {
      const floor = bot.blockAt(new Vec3(sx, y - 1, sz));
      const feet = bot.blockAt(new Vec3(sx, y, sz));
      const head = bot.blockAt(new Vec3(sx, y + 1, sz));
      if (!floor || !feet || !head) continue;
      if (floor.name === "water") {
        foundY = y;
        surface = "water";
        break;
      }
      if (floor.boundingBox === "block" && feet.boundingBox === "empty" && head.boundingBox === "empty") {
        foundY = y;
        surface = floor.name;
        break;
      }
    }

    if (foundY === null) {
      const wall = bot.blockAt(new Vec3(sx, baseY + 1, sz));
      out.push({ dir: d.name, x: sx, z: sz, by: wall?.name || "wall" });
    } else {
      const rise = foundY - baseY;
      const entry = { dir: d.name, x: sx, z: sz, surface };
      if (rise !== 0) entry.rise = rise;
      if (surface === "water") entry.by = "water";
      else if (rise > 0) entry.by = "step_up";
      else if (rise <= -2) entry.by = "drop";
      out.push(entry);
    }
  }
  return out;
}

function scanNearbyBlocks(bot) {
  const pos = bot.entity.position;
  const mcData = require("minecraft-data")(bot.version);
  const ids = [];
  for (const b of Object.values(mcData.blocksByName)) {
    if (INTERESTING_BLOCK_KEYWORDS.some((kw) => b.name.includes(kw))) {
      ids.push(b.id);
    }
  }
  const found = bot.findBlocks({
    matching: ids,
    maxDistance: 16,
    count: 40,
  });

  // Deduplicate blocks of same name within 3 blocks of each other so the list stays compact & informative
  const picked = [];
  for (const bp of found) {
    const blk = bot.blockAt(bp);
    if (!blk) continue;
    const tooClose = picked.some(
      (p) => p.name === blk.name && Math.hypot(p.pos[0] - bp.x, p.pos[2] - bp.z) < 3.5
    );
    if (tooClose) continue;
    picked.push({
      name: blk.name,
      dist: Math.round(bp.distanceTo(pos)),
      rise: Math.round(bp.y - pos.y),
      pos: [bp.x, bp.y, bp.z],
    });
    if (picked.length >= 6) break;
  }
  return picked.sort((a, b) => a.dist - b.dist);
}

const HOME_POS = { x: 304, y: 66, z: -468 };

function distFromHome(pos) {
  return Math.round(Math.hypot(pos.x - HOME_POS.x, pos.z - HOME_POS.z));
}

function buildHeartbeat(bot) {
  const pos = bot.entity.position;
  const isNight = bot.time ? (bot.time.timeOfDay >= 12500 && bot.time.timeOfDay <= 23500) : false;
  const players = Object.values(bot.players)
    .filter((p) => p.username !== bot.username && p.entity)
    .map((p) => `${p.username}(${Math.round(p.entity.position.distanceTo(pos))}m)`);
  const hostiles = Object.values(bot.entities)
    .filter((e) => e && HOSTILE_NAMES.has(e.name) && e.position.distanceTo(pos) <= 16 && Math.abs(e.position.y - pos.y) <= 3.5)
    .map((e) => `${e.name}(${Math.round(e.position.distanceTo(pos))}m)`)
    .slice(0, 3);
  return {
    pos: [Math.round(pos.x), Math.round(pos.y), Math.round(pos.z)],
    distFromHome: distFromHome(pos),
    hp: Math.round(bot.health || 0),
    food: Math.round(bot.food || 0),
    time: isNight ? "night" : "day",
    ...(players.length ? { players } : {}),
    ...(hostiles.length ? { hostiles } : {}),
  };
}

function buildRichObservation(bot, marks = []) {
  const pos = bot.entity.position;
  const yaw = bot.entity.yaw;
  const isNight = bot.time ? (bot.time.timeOfDay >= 12500 && bot.time.timeOfDay <= 23500) : false;
  const below = bot.blockAt(pos.offset(0, -0.5, 0));

  const entities = Object.values(bot.entities)
    .filter((e) => e && e.id !== bot.entity.id && e.position.distanceTo(pos) <= 22)
    .filter((e) => e.type === "player" || e.type === "mob" || e.type === "animal" || e.type === "hostile")
    .map((e) => {
      const dx = e.position.x - pos.x;
      const dz = e.position.z - pos.z;
      const isPlayer = e.type === "player";
      const label = isPlayer ? (e.username || "player") : (e.name || "mob");
      const kind = isPlayer ? "player" : HOSTILE_NAMES.has(e.name) ? "hostile" : "mob";
      return {
        name: label,
        kind,
        dist: Math.round(e.position.distanceTo(pos)),
        rise: Math.round(e.position.y - pos.y),
        dir: relativeDirection(yaw, dx, dz),
        pos: [Math.round(e.position.x), Math.round(e.position.y), Math.round(e.position.z)],
      };
    })
    .sort((a, b) => a.dist - b.dist)
    .slice(0, 6);

  const inv = {};
  const invItems = bot.inventory.items();
  for (const item of invItems) {
    inv[item.name] = (inv[item.name] || 0) + item.count;
  }
  const slots = bot.inventory.slots || [];
  const armor = {
    head: slots[5]?.name || null,
    torso: slots[6]?.name || null,
    legs: slots[7]?.name || null,
    feet: slots[8]?.name || null,
    offHand: slots[45]?.name || null,
  };

  return {
    world: {
      time: isNight ? "night" : "day",
      timeOfDay: bot.time?.timeOfDay ?? null,
      raining: Boolean(bot.isRaining),
      dimension: (bot.game?.dimension || "overworld").replace("minecraft:", ""),
    },
    self: {
      pos: [Math.round(pos.x), Math.round(pos.y), Math.round(pos.z)],
      distFromHome: distFromHome(pos),
      gameMode: bot.game?.gameMode || "unknown",
      hp: Math.round(bot.health || 0),
      food: Math.round(bot.food || 0),
      standingOn: below?.name || "air",
      heldItem: bot.heldItem?.name || null,
      armor,
      invSlots: `${invItems.length}/36`,
      ...(bot.vehicle ? { riding: bot.vehicle.name || true } : {}),
      inv,
    },
    terrain: sampleTerrain8(bot),
    entities,
    nearby_blocks: scanNearbyBlocks(bot),
    marks,
  };
}

function findWalkableWays(bot) {
  const pos = bot.entity.position;
  const baseY = Math.floor(pos.y);
  const yaw = bot.entity.yaw;
  const dirs = [
    { name: "front", offset: 0 },
    { name: "front_right", offset: -Math.PI / 4 },
    { name: "right", offset: -Math.PI / 2 },
    { name: "back_right", offset: (-3 * Math.PI) / 4 },
    { name: "back", offset: Math.PI },
    { name: "back_left", offset: (3 * Math.PI) / 4 },
    { name: "left", offset: Math.PI / 2 },
    { name: "front_left", offset: Math.PI / 4 },
  ];
  const ways = [];
  for (const d of dirs) {
    const angle = yaw + d.offset;
    for (const dist of [4, 2.5]) {
      const sx = Math.floor(pos.x - Math.sin(angle) * dist);
      const sz = Math.floor(pos.z - Math.cos(angle) * dist);
      let ok = false;
      for (let y = baseY + 1; y >= baseY - 2; y--) {
        const floor = bot.blockAt(new Vec3(sx, y - 1, sz));
        const feet = bot.blockAt(new Vec3(sx, y, sz));
        const head = bot.blockAt(new Vec3(sx, y + 1, sz));
        if (floor && feet && head && floor.boundingBox === "block" && floor.name !== "water" && feet.boundingBox === "empty" && head.boundingBox === "empty") {
          ok = true;
          break;
        }
      }
      if (ok) {
        ways.push({ dir: d.name, x: sx, z: sz });
        break;
      }
    }
    if (ways.length >= 4) break;
  }
  return ways;
}

function buildNearSummary(bot) {
  const pos = bot.entity.position;
  const entities = Object.values(bot.entities)
    .filter((e) => e && e.id !== bot.entity.id && e.position.distanceTo(pos) <= 12)
    .filter((e) => e.type === "player" || e.type === "mob" || e.type === "animal" || e.type === "hostile")
    .map((e) => ({
      name: e.type === "player" ? (e.username || "player") : (e.name || "mob"),
      dist: Math.round(e.position.distanceTo(pos)),
      pos: [Math.round(e.position.x), Math.round(e.position.y), Math.round(e.position.z)],
    }))
    .sort((a, b) => a.dist - b.dist)
    .slice(0, 3);

  const blocks = scanNearbyBlocks(bot).slice(0, 3);
  return {
    ...(entities.length ? { entities } : {}),
    ...(blocks.length ? { blocks } : {}),
  };
}

module.exports = { buildRichObservation, buildHeartbeat, findWalkableWays, buildNearSummary };
