const http = require("http");
const express = require("express");
const socketio = require("socket.io");
const { WorldView } = require("prismarine-viewer/viewer/lib/worldView");
const { setupRoutes } = require("prismarine-viewer/lib/common");

const ENTITY_RANGE = 28;
const BLOCK_RANGE = 24;
const POS_INTERVAL_MS = 100;
const ENTITY_INTERVAL_MS = 200;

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
    const isFirstPerson = mode === "fp";

    socket.emit("version", bot.version);
    sockets.push(socket);

    const worldView = new WorldView(bot.world, vd, bot.entity.position, socket);
    // Smooth chunk slicing so browser WebWorker doesn't stall on initial burst
    const origLoadChunks = worldView._loadChunks.bind(worldView);
    worldView._loadChunks = (positions) => origLoadChunks(positions, 2, 35);
    worldView.init(bot.entity.position);

    let lastPosEmit = 0;
    let lastX = 0, lastY = 0, lastZ = 0, lastYaw = 0, lastPitch = 0;
    function botPosition(force = false) {
      if (!bot.entity) return;
      const now = Date.now();
      if (!force && now - lastPosEmit < POS_INTERVAL_MS) return;
      const p = bot.entity.position;
      const moved =
        Math.abs(p.x - lastX) > 0.02 ||
        Math.abs(p.y - lastY) > 0.02 ||
        Math.abs(p.z - lastZ) > 0.02 ||
        Math.abs(bot.entity.yaw - lastYaw) > 0.02 ||
        Math.abs(bot.entity.pitch - lastPitch) > 0.02;
      if (!force && !moved) return;

      lastPosEmit = now;
      lastX = p.x; lastY = p.y; lastZ = p.z;
      lastYaw = bot.entity.yaw; lastPitch = bot.entity.pitch;

      const packet = {
        pos: p,
        yaw: bot.entity.yaw,
        addMesh: true,
      };
      if (isFirstPerson) packet.pitch = bot.entity.pitch;
      socket.emit("position", packet);
      worldView.updatePosition(p);
    }

    // Distance-culled & throttled entity sync (prevents 500+ pkt/s flood in dense towns)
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

    // Initial snapshot
    botPosition(true);
    for (const id in bot.entities) syncEntitySpawn(bot.entities[id]);

    const onMove = () => botPosition(false);
    bot.on("move", onMove);
    bot.on("entitySpawn", syncEntitySpawn);
    bot.on("entityMoved", onEntityMoved);
    bot.on("entityGone", onEntityGone);
    bot.on("blockUpdate", onBlockUpdate);
    bot.on("chunkColumnLoad", onChunkLoad);

    socket.on("disconnect", () => {
      bot.removeListener("move", onMove);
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
