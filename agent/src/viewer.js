const http = require("http");
const express = require("express");
const socketio = require("socket.io");
const { WorldView } = require("prismarine-viewer/viewer/lib/worldView");
const { setupRoutes } = require("prismarine-viewer/lib/common");

function startFirstPersonViewer(bot, { port = 3007, viewDistance = 4, prefix = "/viewer" } = {}) {
  const app = express();
  const server = http.createServer(app);
  const io = socketio(server, { path: prefix + "/socket.io" });
  setupRoutes(app, prefix);

  const sockets = [];

  io.on("connection", (socket) => {
    socket.emit("version", bot.version);
    sockets.push(socket);

    const worldView = new WorldView(bot.world, viewDistance, bot.entity.position, socket);
    worldView.init(bot.entity.position);

    function botPosition() {
      if (!bot.entity) return;
      socket.emit("position", {
        pos: bot.entity.position,
        yaw: bot.entity.yaw,
        pitch: bot.entity.pitch,
        addMesh: true,
      });
      worldView.updatePosition(bot.entity.position);
    }

    botPosition();
    bot.on("move", botPosition);
    worldView.listenToBot(bot);

    socket.on("disconnect", () => {
      bot.removeListener("move", botPosition);
      worldView.removeListenersFromBot(bot);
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
