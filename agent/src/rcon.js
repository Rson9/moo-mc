const fs = require("fs");
const net = require("net");
const { FARM_CHESTS } = require("./world");

function loadRconPassword() {
  if (process.env.RCON_PASSWORD) return process.env.RCON_PASSWORD;
  const propPath = process.env.SERVER_PROPERTIES_PATH || "/mc-data/server.properties";
  try {
    const txt = fs.readFileSync(propPath, "utf8");
    const m = txt.match(/^rcon\.password=(.*)$/m);
    if (m) return m[1].trim();
  } catch {}
  return "";
}

function encodePacket(id, type, body) {
  const bodyBuf = Buffer.from(body, "utf8");
  const len = 4 + 4 + bodyBuf.length + 2;
  const buf = Buffer.alloc(4 + len);
  buf.writeInt32LE(len, 0);
  buf.writeInt32LE(id, 4);
  buf.writeInt32LE(type, 8);
  bodyBuf.copy(buf, 12);
  buf.writeUInt16LE(0, 12 + bodyBuf.length);
  return buf;
}

function rconExec(commands) {
  const password = loadRconPassword();
  const host = process.env.RCON_HOST || "mc";
  const port = Number(process.env.RCON_PORT || 25575);
  if (!password) return Promise.resolve({});

  return new Promise((resolve) => {
    const results = {};
    let finished = false;
    const done = () => {
      if (finished) return;
      finished = true;
      sock.destroy();
      resolve(results);
    };
    const timer = setTimeout(done, 4000);
    const sock = net.createConnection({ host, port });
    let buf = Buffer.alloc(0);
    let authed = false;
    const idToKey = new Map();
    let pending = 0;

    sock.on("error", () => { clearTimeout(timer); done(); });
    sock.on("connect", () => {
      sock.write(encodePacket(1, 3, password));
    });
    sock.on("data", (chunk) => {
      buf = Buffer.concat([buf, chunk]);
      while (buf.length >= 4) {
        const len = buf.readInt32LE(0);
        if (buf.length < 4 + len) break;
        const id = buf.readInt32LE(4);
        const type = buf.readInt32LE(8);
        const payload = buf.subarray(12, 4 + len - 2).toString("utf8");
        buf = buf.subarray(4 + len);

        if (!authed && type === 2) {
          if (id === -1) { clearTimeout(timer); return done(); }
          authed = true;
          let seq = 10;
          for (const [key, cmd] of Object.entries(commands)) {
            idToKey.set(seq, key);
            pending += 1;
            sock.write(encodePacket(seq, 2, cmd));
            seq += 1;
          }
          if (pending === 0) { clearTimeout(timer); return done(); }
        } else if (authed && idToKey.has(id)) {
          results[idToKey.get(id)] = payload;
          pending -= 1;
          if (pending <= 0) { clearTimeout(timer); return done(); }
        }
      }
    });
  });
}

function parseCount(str) {
  const m = String(str || "").match(/Count:\s*(\d+)/);
  return m ? Number(m[1]) : 0;
}

function parseChestItems(raw) {
  const items = {};
  let total = 0;
  const re = /count:\s*(\d+)[^}]*id:\s*"minecraft:([^"]+)"/g;
  let m;
  while ((m = re.exec(String(raw || ""))) !== null) {
    const cnt = Number(m[1]);
    const name = m[2];
    items[name] = (items[name] || 0) + cnt;
    total += cnt;
  }
  return { total, items };
}

async function pollServerTelemetry() {
  const cmds = {
    tick: "tick query",
    day: "time query day",
    villagers: "execute if entity @e[type=minecraft:villager]",
    golems: "execute if entity @e[type=minecraft:iron_golem]",
  };
  for (const fc of FARM_CHESTS) {
    cmds[`chest_${fc.id}`] = `data get block ${fc.pos.x} ${fc.pos.y} ${fc.pos.z} Items`;
  }

  const res = await rconExec(cmds);
  const tickStr = res.tick || "";
  const avgM = tickStr.match(/Average time per tick:\s*([\d.]+)ms/);
  const p95M = tickStr.match(/P95:\s*([\d.]+)ms/);
  const mspt = avgM ? Number(avgM[1]) : null;
  const tps = mspt !== null ? Math.min(20.0, Number((1000 / Math.max(50, mspt)).toFixed(1))) : null;
  const dayM = String(res.day || "").match(/at\s+(\d+)\s+tick/);

  const production = FARM_CHESTS.map((fc) => {
    const parsed = parseChestItems(res[`chest_${fc.id}`]);
    return {
      id: fc.id,
      name: fc.name,
      layer: fc.layer,
      pos: [fc.pos.x, fc.pos.y, fc.pos.z],
      total: parsed.total,
      items: parsed.items,
    };
  });

  return {
    updatedAt: new Date().toISOString(),
    tps,
    mspt,
    p95Mspt: p95M ? Number(p95M[1]) : null,
    dayTick: dayM ? Number(dayM[1]) : null,
    villagers: parseCount(res.villagers),
    ironGolems: parseCount(res.golems),
    production,
  };
}

module.exports = { pollServerTelemetry, rconExec };
