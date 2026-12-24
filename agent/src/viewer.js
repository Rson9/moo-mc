const http = require("http");
const express = require("express");
const socketio = require("socket.io");
const { Vec3 } = require("vec3");
const { WorldView } = require("prismarine-viewer/viewer/lib/worldView");
const { setupRoutes } = require("prismarine-viewer/lib/common");

const ENTITY_RANGE = 28;
const BLOCK_RANGE = 24;
const TICK_MS = 50; // 20Hz — matches Minecraft tick & prismarine-viewer 50ms TWEEN
const ENTITY_INTERVAL_MS = 180;
const SELF_ENTITY_ID = -999;

function lerp(a, b, t) {
  return a + (b - a) * t;
}

function lerpAngle(a, b, t) {
  let diff = (b - a) % (Math.PI * 2);
  if (diff > Math.PI) diff -= Math.PI * 2;
  if (diff < -Math.PI) diff += Math.PI * 2;
  return a + diff * t;
}

function computeBehindCamera(bot, pos, yaw, maxDist = 4.2, heightOffset = 1.45) {
  const backX = Math.sin(yaw);
  const backZ = Math.cos(yaw);
  let safeDist = maxDist;

  for (let d = 0.8; d <= maxDist; d += 0.45) {
    const cx = pos.x + backX * d;
    const cy = pos.y + 1.6 + (heightOffset * d) / maxDist;
    const cz = pos.z + backZ * d;
    const blk = bot.blockAt(new Vec3(Math.floor(cx), Math.floor(cy), Math.floor(cz)));
    if (blk && blk.boundingBox === "block") {
      safeDist = Math.max(0.8, d - 0.5);
      break;
    }
  }

  return {
    x: pos.x + backX * safeDist,
    y: pos.y + (heightOffset * safeDist) / maxDist,
    z: pos.z + backZ * safeDist,
  };
}

function startFirstPersonViewer(bot, { port = 3007, viewDistance = 3, prefix = "/viewer" } = {}) {
  const app = express();
  const server = http.createServer(app);
  const io = socketio(server, {
    path: prefix + "/socket.io",
    perMessageDeflate: { threshold: 512 },
  });
  setupRoutes(app, prefix);

  const sockets = [];

  io.on("connection", (socket) => {
    let reqVd = Number(socket.handshake.query?.vd);
    let mode = String(socket.handshake.query?.mode || "tp");
    if (socket.handshake.headers?.referer) {
      try {
        const u = new URL(socket.handshake.headers.referer);
        if (!Number.isFinite(reqVd)) reqVd = Number(u.searchParams.get("vd"));
        if (u.searchParams.get("mode")) mode = u.searchParams.get("mode");
      } catch {}
    }
    const vd = Number.isFinite(reqVd) && reqVd >= 2 && reqVd <= 5 ? Math.round(reqVd) : viewDistance;
    const camMode = mode === "fp" || mode === "orbit" ? mode : "tp";

    socket.emit("version", bot.version);
    sockets.push(socket);

    const worldView = new WorldView(bot.world, vd, bot.entity.position, socket);
    const origLoadChunks = worldView._loadChunks.bind(worldView);
    worldView._loadChunks = (positions) => origLoadChunks(positions, 2, 35);
    worldView.init(bot.entity.position);

    let selfSpawned = false;
    let smoothYaw = bot.entity ? bot.entity.yaw : 0;
    let smoothCam = bot.entity ? computeBehindCamera(bot, bot.entity.position, smoothYaw) : { x: 0, y: 66, z: 0 };
    let lastEmitX = NaN, lastEmitY = NaN, lastEmitZ = NaN, lastEmitYaw = NaN, lastEmitPitch = NaN;
    let tickCount = 0;

    function emitTick(force = false) {
      if (!bot.entity) return;
      tickCount += 1;
      const p = bot.entity.position;
      const rawYaw = bot.entity.yaw;
      const rawPitch = bot.entity.pitch;

      smoothYaw = force ? rawYaw : lerpAngle(smoothYaw, rawYaw, 0.22);

      if (camMode === "tp") {
        const targetCam = computeBehindCamera(bot, p, smoothYaw);
        if (force) {
          smoothCam = targetCam;
        } else {
          smoothCam = {
            x: lerp(smoothCam.x, targetCam.x, 0.35),
            y: lerp(smoothCam.y, targetCam.y, 0.35),
            z: lerp(smoothCam.z, targetCam.z, 0.35),
          };
        }

        const changed =
          force ||
          Math.abs(smoothCam.x - lastEmitX) > 0.005 ||
          Math.abs(smoothCam.y - lastEmitY) > 0.005 ||
          Math.abs(smoothCam.z - lastEmitZ) > 0.005 ||
          Math.abs(smoothYaw - lastEmitYaw) > 0.004;

        if (!changed) return;
        lastEmitX = smoothCam.x; lastEmitY = smoothCam.y; lastEmitZ = smoothCam.z; lastEmitYaw = smoothYaw;

        if (!selfSpawned) {
          selfSpawned = true;
          socket.emit("entity", {
            id: SELF_ENTITY_ID,
            name: "player",
            username: bot.username,
            pos: p,
            yaw: rawYaw,
            pitch: rawPitch,
            width: 0.6,
            height: 1.8,
          });
        } else {
          socket.emit("entity", {
            id: SELF_ENTITY_ID,
            pos: p,
            yaw: rawYaw,
            pitch: rawPitch,
          });
        }

        socket.emit("position", {
          pos: smoothCam,
          yaw: smoothYaw,
          pitch: -0.25,
        });
      } else if (camMode === "fp") {
        const changed =
          force ||
          Math.abs(p.x - lastEmitX) > 0.005 ||
          Math.abs(p.y - lastEmitY) > 0.005 ||
          Math.abs(p.z - lastEmitZ) > 0.005 ||
          Math.abs(smoothYaw - lastEmitYaw) > 0.004 ||
          Math.abs(rawPitch - lastEmitPitch) > 0.004;
        if (!changed) return;
        lastEmitX = p.x; lastEmitY = p.y; lastEmitZ = p.z; lastEmitYaw = smoothYaw; lastEmitPitch = rawPitch;

        socket.emit("position", { pos: p, yaw: smoothYaw, pitch: rawPitch });
      } else {
        const changed =
          force ||
          Math.abs(p.x - lastEmitX) > 0.01 ||
          Math.abs(p.y - lastEmitY) > 0.01 ||
          Math.abs(p.z - lastEmitZ) > 0.01 ||
          Math.abs(rawYaw - lastEmitYaw) > 0.01;
        if (!changed) return;
        lastEmitX = p.x; lastEmitY = p.y; lastEmitZ = p.z; lastEmitYaw = rawYaw;

        socket.emit("position", { pos: p, yaw: rawYaw, addMesh: true });
      }

      if (force || tickCount % 6 === 0) {
        worldView.updatePosition(p);
      }
    }

    const entityLastEmit = new Map();
    const visibleEntities = new Set();

    function syncEntitySpawn(e) {
      if (!e || e === bot.entity || !bot.entity) return;
      if (e.position.distanceTo(bot.entity.position) > ENTITY_RANGE) return;
      visibleEntities.add(e.id);
      socket.emit("entity", {
        id: e.id,
        name: e.name,
        pos: e.position,
        width: e.width,
        height: e.height,
        username: e.username,
      });
    }

    function onEntityMoved(e) {
      if (!e || e === bot.entity || !bot.entity) return;
      const dist = e.position.distanceTo(bot.entity.position);
      if (dist > ENTITY_RANGE) {
        if (visibleEntities.has(e.id)) {
          visibleEntities.delete(e.id);
          entityLastEmit.delete(e.id);
          socket.emit("entity", { id: e.id, delete: true });
        }
        return;
      }
      if (!visibleEntities.has(e.id)) {
        syncEntitySpawn(e);
        return;
      }
      const now = Date.now();
      const prev = entityLastEmit.get(e.id) || 0;
      if (now - prev < ENTITY_INTERVAL_MS) return;
      entityLastEmit.set(e.id, now);
      socket.emit("entity", { id: e.id, pos: e.position, pitch: e.pitch, yaw: e.yaw });
    }

    function onEntityGone(e) {
      if (!e || !visibleEntities.has(e.id)) return;
      visibleEntities.delete(e.id);
      entityLastEmit.delete(e.id);
      socket.emit("entity", { id: e.id, delete: true });
    }

    let lastBlockEmit = 0;
    function onBlockUpdate(oldBlock, newBlock) {
      if (!oldBlock || !newBlock || !bot.entity) return;
      if (oldBlock.position.distanceTo(bot.entity.position) > BLOCK_RANGE) return;
      const now = Date.now();
      if (now - lastBlockEmit < 80) return;
      lastBlockEmit = now;
      const stateId = newBlock.stateId ? newBlock.stateId : ((newBlock.type << 4) | newBlock.metadata);
      socket.emit("blockUpdate", { pos: oldBlock.position, stateId });
    }

    function onChunkLoad(pos) {
      worldView.loadChunk(pos);
    }

    emitTick(true);
    for (const id in bot.entities) syncEntitySpawn(bot.entities[id]);

    const ticker = setInterval(() => emitTick(false), TICK_MS);
    bot.on("entitySpawn", syncEntitySpawn);
    bot.on("entityMoved", onEntityMoved);
    bot.on("entityGone", onEntityGone);
    bot.on("blockUpdate", onBlockUpdate);
    bot.on("chunkColumnLoad", onChunkLoad);

    socket.on("disconnect", () => {
      clearInterval(ticker);
      bot.removeListener("entitySpawn", syncEntitySpawn);
      bot.removeListener("entityMoved", onEntityMoved);
      bot.removeListener("entityGone", onEntityGone);
      bot.removeListener("blockUpdate", onBlockUpdate);
      bot.removeListener("chunkColumnLoad", onChunkLoad);
      const idx = sockets.indexOf(socket);
      if (idx !== -1) sockets.splice(idx, 1);
    });
  });

  server.listen(port, "0.0.0.0");

  return {
    close() {
      for (const s of sockets) s.disconnect(true);
      server.close();
    },
  };
}

module.exports = { startFirstPersonViewer };
