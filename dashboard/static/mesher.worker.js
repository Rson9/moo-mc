// Ultra-thin Web Worker transport shim for the 100% Zig WASM voxel meshing engine.
// All RLE decoding, section pooling, 18^3 neighborhood assembly, BFS lighting,
// 15-bit cave occlusion culling, 4-corner smooth AO, greedy & non-greedy meshing,
// and vertex buffer packing execute natively inside mesher_core.wasm (zero JS GC!).

let wasm = null;
let ready = false;
let workerId = 0;
let workerCount = 1;
const peerPorts = [];

const chunks = new Map(); // chunkIntKey -> { cx, cz, rev, sections: Map<sy, { slot, hash }> }
const desiredRevs = new Map();
const pendingFetchChunks = new Set();
const pendingFetchSections = new Set();
const inFlight = new Set();
const activeControllers = new Set();
const dirtySections = new Set();

let playerCX = 0;
let playerCZ = 0;
let paused = false;
let fetchBackoffUntil = 0;
let lastMissingSweepAt = 0;
let worldEpoch = 0;

function chunkIntKey(cx, cz) {
  return (cx + 32768) * 65536 + (cz + 32768);
}

function ownsSection(cx, sy, cz) {
  if (workerCount <= 1) return true;
  const h = (Math.imul(cx, 73856093) ^ Math.imul(cz, 19349663) ^ Math.imul(sy, 83492791)) >>> 0;
  return (h % workerCount) === workerId;
}

function getSectionSlot(cx, sy, cz) {
  const ch = chunks.get(chunkIntKey(cx, cz));
  if (!ch) return -1;
  const s = ch.sections.get(sy);
  return s ? s.slot : -1;
}

async function init(modelsUrl, wasmUrl, preloadedBin, preloadedWasmMod, preloadedWasmBytes) {
  try {
    let binBytes = preloadedBin ? new Uint8Array(preloadedBin) : null;
    let instance;
    if (binBytes && preloadedWasmMod) {
      instance = await WebAssembly.instantiate(preloadedWasmMod, {});
    } else if (binBytes && preloadedWasmBytes) {
      ({ instance } = await WebAssembly.instantiate(preloadedWasmBytes, {}));
    } else {
      const [res, wasmRes] = await Promise.all([
        fetch(modelsUrl || "/mc/vanilla_models.bin?v=20261230g", { credentials: "same-origin" }),
        fetch(wasmUrl || "/mesher_core.wasm?v=20261230g", { credentials: "same-origin" }),
      ]);
      if (!res.ok) throw new Error(`models HTTP ${res.status}`);
      if (!wasmRes.ok) throw new Error(`wasm HTTP ${wasmRes.status}`);
      const [binBuf, wasmBytes] = await Promise.all([res.arrayBuffer(), wasmRes.arrayBuffer()]);
      binBytes = new Uint8Array(binBuf);
      ({ instance } = await WebAssembly.instantiate(wasmBytes, {}));
    }
    wasm = instance.exports;

    // Zero-parse direct binary copy into Zig WASM linear memory (MOMB v1)
    const ptr = wasm.allocBinBuf(binBytes.byteLength) >>> 0;
    if (!ptr) throw new Error("wasm allocBinBuf OOM");
    new Uint8Array(wasm.memory.buffer, ptr, binBytes.byteLength).set(binBytes);
    if (!wasm.loadModelsBin(binBytes.byteLength, 3072)) {
      throw new Error("wasm loadModelsBin failed");
    }

    const atlasCols = wasm.getAtlasCols() >>> 0;
    const atlasRows = wasm.getAtlasRows() >>> 0;
    ready = true;
    self.postMessage({ type: "ready", workerId, atlasCols, atlasRows });
    schedulePump();
  } catch (err) {
    self.postMessage({ type: "error", message: String(err) });
  }
}

function packWasmBucket(bIdx, hasTileOrigin, transfer) {
  const iCount = wasm.getBucketICount(bIdx) >>> 0;
  if (iCount === 0) return null;
  const vCount = wasm.getBucketVCount(bIdx) >>> 0;
  const buf = wasm.memory.buffer;

  const pos = new Float32Array(buf, wasm.getBucketPosPtr(bIdx), vCount * 3).slice();
  const norm = new Int8Array(buf, wasm.getBucketNormPtr(bIdx), vCount * 3).slice();
  const uv = new Float32Array(buf, wasm.getBucketUvPtr(bIdx), vCount * 2).slice();
  const col = new Uint8Array(buf, wasm.getBucketColPtr(bIdx), vCount * 3).slice();
  const idx = new Uint32Array(buf, wasm.getBucketIdxPtr(bIdx), iCount).slice();
  transfer.push(pos.buffer, norm.buffer, uv.buffer, col.buffer, idx.buffer);

  let tileOrigin = null;
  if (hasTileOrigin) {
    tileOrigin = new Float32Array(buf, wasm.getBucketTileOriginPtr(bIdx), vCount * 2).slice();
    transfer.push(tileOrigin.buffer);
  }
  return { pos, norm, uv, col, idx, tileOrigin };
}

function buildSection(cx, sy, cz) {
  const centerSlot = getSectionSlot(cx, sy, cz);
  if (centerSlot < 0) {
    self.postMessage({ type: "sectionRemove", cx, sy, cz });
    return;
  }

  // Write the 27 section slot IDs (108 bytes) into Zig WASM and execute full meshing in 1 call!
  const nSlots = new Int32Array(wasm.memory.buffer, wasm.getNeighborSlotsPtr(), 27);
  let ni = 0;
  for (let dy = -1; dy <= 1; dy++) {
    for (let dz = -1; dz <= 1; dz++) {
      for (let dx = -1; dx <= 1; dx++) {
        nSlots[ni++] = (dx === 0 && dy === 0 && dz === 0)
          ? centerSlot
          : getSectionSlot(cx + dx, sy + dy, cz + dz);
      }
    }
  }

  const packed = wasm.buildSectionFull(cx * 16, sy * 16, cz * 16) >>> 0;
  const visMask = packed >>> 8;
  const emitCount = packed & 0xff;
  const buf = wasm.memory.buffer;

  const solidMask = new Uint8Array(buf, wasm.getSolidMaskPtr(), 512).slice();
  const transfer = [solidMask.buffer];
  let emitters = null;
  if (emitCount > 0) {
    emitters = new Float32Array(buf, wasm.getEmitterOutPtr(), emitCount * 3).slice();
    transfer.push(emitters.buffer);
  }

  self.postMessage(
    {
      type: "sectionMesh",
      cx,
      sy,
      cz,
      visMask,
      solidMask,
      emitters,
      opaque: packWasmBucket(0, true, transfer),
      cutout: packWasmBucket(1, false, transfer),
      emissive: packWasmBucket(2, false, transfer),
      emissiveTrans: packWasmBucket(3, false, transfer),
      water: packWasmBucket(4, false, transfer),
    },
    transfer
  );
}

// Zero-JSON binary MCHK v1 parser: reads chunk palettes and RLE runs directly via DataView/Uint16Array
// and copies straight into Zig WASM linear memory with zero intermediate JS objects!
function ingestChunksBin(arrayBuf, singleSectionMode = false) {
  if (!wasm || !arrayBuf || arrayBuf.byteLength < 8) return null;
  const dv = new DataView(arrayBuf);
  // Magic "MCHK" = 0x4D, 0x43, 0x48, 0x4B
  if (dv.getUint8(0) !== 0x4d || dv.getUint8(1) !== 0x43 || dv.getUint8(2) !== 0x48 || dv.getUint8(3) !== 0x4b) {
    return null;
  }
  const numChunks = dv.getUint16(6, true);
  let off = 8;
  const returnedKeys = [];

  for (let c = 0; c < numChunks; c++) {
    if (off + 18 > arrayBuf.byteLength) break;
    const cx = dv.getInt32(off, true);
    const cz = dv.getInt32(off + 4, true);
    const rev = dv.getUint32(off + 8, true);
    const nStates = dv.getUint16(off + 14, true);
    const nSecs = dv.getUint16(off + 16, true);
    off += 18;

    const statesOff = off;
    const sLen = Math.min(4096, nStates);
    off += nStates * 2;
    if (off > arrayBuf.byteLength) break;
    const statesView = new Uint16Array(arrayBuf, statesOff, sLen);

    const ikey = chunkIntKey(cx, cz);
    const ch = chunks.get(ikey);
    const prevSecs = ch ? ch.sections : null;
    const targetSecs = singleSectionMode && prevSecs ? prevSecs : new Map();
    const changedSYs = [];

    let poolSkipped = false;
    for (let s = 0; s < nSecs; s++) {
      if (off + 4 > arrayBuf.byteLength) break;
      const sy = dv.getInt16(off, true);
      const rleLen = dv.getUint16(off + 2, true);
      off += 4;
      const rleOff = off;
      off += rleLen * 2;
      if (off > arrayBuf.byteLength) break;

      const rLen = Math.min(8192, rleLen);
      const oldSec = prevSecs ? prevSecs.get(sy) : null;
      const slot = wasm.allocSectionSlot();
      if (slot < 0) {
        // Pool exhausted: preserve any previously allocated section for this sy so existing
        // terrain never flickers or disappears, and never drop this chunk from returnedKeys.
        if (oldSec) targetSecs.set(sy, oldSec);
        continue;
      }

      const buf = wasm.memory.buffer;
      new Uint16Array(buf, wasm.getRleStatesPtr(), sLen).set(statesView);
      new Uint16Array(buf, wasm.getRlePairsPtr(), rLen).set(new Uint16Array(arrayBuf, rleOff, rLen));

      const h = wasm.decodeRleIntoSlot(slot, sLen, rLen) >>> 0;
      if (oldSec && oldSec.hash === h) {
        wasm.freeSectionSlot(slot);
        targetSecs.set(sy, oldSec);
      } else {
        if (oldSec) wasm.freeSectionSlot(oldSec.slot);
        targetSecs.set(sy, { slot, hash: h });
        changedSYs.push(sy);
      }
    }

    if (!singleSectionMode && prevSecs) {
      for (const [oldSY, oldRec] of prevSecs.entries()) {
        if (!targetSecs.has(oldSY)) {
          wasm.freeSectionSlot(oldRec.slot);
          changedSYs.push(oldSY);
        }
      }
    }

    chunks.set(ikey, { cx, cz, rev, sections: targetSecs });
    returnedKeys.push(`${cx},${cz}`);

    const markDirtyIfOwned = (mcx, msy, mcz) => {
      if (ownsSection(mcx, msy, mcz)) dirtySections.add(`${mcx},${msy},${mcz}`);
    };
    for (const sy of changedSYs) {
      markDirtyIfOwned(cx, sy, cz);
      if (targetSecs.has(sy + 1)) markDirtyIfOwned(cx, sy + 1, cz);
      if (targetSecs.has(sy - 1)) markDirtyIfOwned(cx, sy - 1, cz);
      for (const [dx, dz] of [[1, 0], [-1, 0], [0, 1], [0, -1]]) {
        const nch = chunks.get(chunkIntKey(cx + dx, cz + dz));
        if (nch && nch.sections.has(sy)) markDirtyIfOwned(cx + dx, sy, cz + dz);
      }
    }
  }
  return returnedKeys;
}

function broadcastToPeers(payload) {
  for (let i = 0; i < peerPorts.length; i++) peerPorts[i].postMessage(payload);
}

function abortAllInFlight() {
  for (const ac of Array.from(activeControllers)) {
    try { ac.abort(); } catch (_) {}
  }
  activeControllers.clear();
  inFlight.clear();
}

function fetchBinWithTimeout(url, timeoutMs = 25000) {
  const ac = new AbortController();
  activeControllers.add(ac);
  const timer = setTimeout(() => ac.abort(), timeoutMs);
  return fetch(url, { credentials: "same-origin", signal: ac.signal })
    .then((res) => {
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      return res.arrayBuffer();
    })
    .finally(() => {
      clearTimeout(timer);
      activeControllers.delete(ac);
    });
}

async function pumpLoop() {
  try {
    if (!ready || paused) return;
    const now = Date.now();

    if (workerId === 0) {
      if (now - lastMissingSweepAt >= 1800) {
        lastMissingSweepAt = now;
        for (const key of desiredRevs.keys()) {
          const [cx, cz] = key.split(",").map(Number);
          if (!chunks.has(chunkIntKey(cx, cz)) && !inFlight.has("c:" + key)) {
            pendingFetchChunks.add(key);
          }
        }
      }

      if (now >= fetchBackoffUntil && pendingFetchSections.size > 0 && inFlight.size < 16) {
        const batch = Array.from(pendingFetchSections).slice(0, 12);
        for (const k of batch) {
          pendingFetchSections.delete(k);
          inFlight.add("s:" + k);
        }
        const reqEpoch = worldEpoch;
        fetchBinWithTimeout(`/api/world/chunks?s=${encodeURIComponent(batch.join(";"))}`)
          .then((buf) => {
            if (reqEpoch !== worldEpoch) return;
            if (buf && buf.byteLength >= 8) {
              broadcastToPeers({ type: "ingestBin", single: true, buf });
              ingestChunksBin(buf, true);
            }
          })
          .catch(() => {
            if (reqEpoch !== worldEpoch) return;
            fetchBackoffUntil = Date.now() + 800;
            for (const k of batch) {
              const [cx, , cz] = k.split(",");
              if (desiredRevs.has(`${cx},${cz}`)) pendingFetchSections.add(k);
            }
          })
          .finally(() => {
            for (const k of batch) inFlight.delete("s:" + k);
          });
      }

      // Stream nearest chunks in right-sized 6-chunk batches (max 12 chunks = 2 concurrent HTTP/2 streams)
      // so cross-border links never accumulate 1.5MB+ TCP Send-Q bufferbloat or hit 12s timeout abort loops!
      while (now >= fetchBackoffUntil && pendingFetchChunks.size > 0 && inFlight.size < 12) {
        const list = Array.from(pendingFetchChunks).sort((a, b) => {
          const [ax, az] = a.split(",").map(Number);
          const [bx, bz] = b.split(",").map(Number);
          return (ax - playerCX) ** 2 + (az - playerCZ) ** 2 - ((bx - playerCX) ** 2 + (bz - playerCZ) ** 2);
        });
        const batch = list.slice(0, 6);
        for (const k of batch) {
          pendingFetchChunks.delete(k);
          inFlight.add("c:" + k);
        }
        const reqEpoch = worldEpoch;
        fetchBinWithTimeout(`/api/world/chunks?c=${encodeURIComponent(batch.join(";"))}`)
          .then((buf) => {
            if (reqEpoch !== worldEpoch) return;
            const returned = new Set();
            if (buf && buf.byteLength >= 8) {
              broadcastToPeers({ type: "ingestBin", single: false, buf });
              const keys = ingestChunksBin(buf, false);
              if (keys) {
                for (const k of keys) returned.add(k);
              }
            }
            const missing = batch.filter((k) => !returned.has(k) && desiredRevs.has(k));
            if (missing.length > 0) {
              setTimeout(() => {
                if (reqEpoch !== worldEpoch) return;
                for (const k of missing) {
                  if (desiredRevs.has(k) && !inFlight.has("c:" + k)) pendingFetchChunks.add(k);
                }
              }, 1500);
            }
          })
          .catch(() => {
            if (reqEpoch !== worldEpoch) return;
            fetchBackoffUntil = Date.now() + 800;
            for (const k of batch) {
              if (desiredRevs.has(k)) pendingFetchChunks.add(k);
            }
          })
          .finally(() => {
            for (const k of batch) inFlight.delete("c:" + k);
          });
      }
    }

    if (dirtySections.size > 0) {
      const list = Array.from(dirtySections);
      list.sort((a, b) => {
        const [ax, , az] = a.split(",").map(Number);
        const [bx, , bz] = b.split(",").map(Number);
        return (ax - playerCX) ** 2 + (az - playerCZ) ** 2 - ((bx - playerCX) ** 2 + (bz - playerCZ) ** 2);
      });
      let built = 0;
      for (let i = 0; i < list.length && built < 16; i++) {
        const sk = list[i];
        dirtySections.delete(sk);
        const [cx, sy, cz] = sk.split(",").map(Number);
        if (!chunks.has(chunkIntKey(cx, cz))) continue;
        try {
          buildSection(cx, sy, cz);
          built++;
        } catch (err) {
          console.error("[mesher] buildSection failed:", sk, err);
        }
      }
    }
  } catch (err) {
    console.error("[mesher] pumpLoop error:", err);
  } finally {
    setTimeout(pumpLoop, !ready || paused ? 80 : dirtySections.size > 0 ? 2 : 30);
  }
}

let pumpStarted = false;
function schedulePump() {
  if (!pumpStarted) {
    pumpStarted = true;
    pumpLoop();
  }
}

function pruneUnlisted(keepSet) {
  for (const [ikey, ch] of Array.from(chunks.entries())) {
    if (!keepSet.has(`${ch.cx},${ch.cz}`)) {
      for (const [sy, rec] of ch.sections.entries()) {
        if (wasm) wasm.freeSectionSlot(rec.slot);
        if (ownsSection(ch.cx, sy, ch.cz)) {
          self.postMessage({ type: "sectionRemove", cx: ch.cx, sy, cz: ch.cz });
        }
      }
      chunks.delete(ikey);
    }
  }
}

function handlePeerMessage(msg) {
  if (!msg) return;
  if (msg.type === "ingestBin") {
    ingestChunksBin(msg.buf, !!msg.single);
  } else if (msg.type === "prune") {
    playerCX = msg.pcx;
    playerCZ = msg.pcz;
    pruneUnlisted(new Set(msg.keepKeys));
  }
}

self.onmessage = (ev) => {
  const msg = ev.data;
  if (!msg) return;
  if (msg.type === "init") {
    workerId = msg.workerId || 0;
    workerCount = msg.workerCount || 1;
    init(msg.modelsUrl, msg.wasmUrl, msg.modelsBin, msg.wasmModule, msg.wasmBytes);
  } else if (msg.type === "peerPort") {
    const port = ev.ports && ev.ports[0];
    if (port) {
      const isSender = msg.role ? msg.role === "sender" : workerId === 0;
      if (isSender) {
        peerPorts.push(port);
      } else {
        port.onmessage = (pe) => handlePeerMessage(pe.data);
        if (typeof port.start === "function") port.start();
      }
    }
  } else if (msg.type === "paused") {
    paused = !!msg.value;
  } else if (msg.type === "clear") {
    worldEpoch++;
    abortAllInFlight();
    chunks.clear();
    if (wasm) wasm.resetSectionPool();
    desiredRevs.clear();
    pendingFetchChunks.clear();
    pendingFetchSections.clear();
    dirtySections.clear();
  } else if (msg.type === "sync" && workerId === 0) {
    const jumpedFar = Math.abs(msg.pcx - playerCX) > 8 || Math.abs(msg.pcz - playerCZ) > 8;
    playerCX = msg.pcx;
    playerCZ = msg.pcz;
    if (jumpedFar && msg.chunks) {
      worldEpoch++;
      abortAllInFlight();
      pendingFetchChunks.clear();
      pendingFetchSections.clear();
    }
    if (msg.chunks) {
      desiredRevs.clear();
      const keepKeys = [];
      for (const [key, rev] of Object.entries(msg.chunks)) {
        desiredRevs.set(key, rev);
        keepKeys.push(key);
        const [cx, cz] = key.split(",").map(Number);
        if (!chunks.has(chunkIntKey(cx, cz)) && !inFlight.has("c:" + key)) {
          pendingFetchChunks.add(key);
        }
      }
      for (const k of Array.from(pendingFetchChunks)) {
        if (!desiredRevs.has(k)) pendingFetchChunks.delete(k);
      }
      broadcastToPeers({ type: "prune", pcx: msg.pcx, pcz: msg.pcz, keepKeys });
      pruneUnlisted(desiredRevs);
    }
    if (Array.isArray(msg.dirty)) {
      for (const sk of msg.dirty) {
        if (!inFlight.has("s:" + sk)) pendingFetchSections.add(sk);
      }
    }
  }
};
