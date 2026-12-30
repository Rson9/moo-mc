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

async function init(modelsUrl, wasmUrl, preloadedBundle, preloadedWasmMod, preloadedWasmBytes) {
  try {
    let bundle = preloadedBundle;
    let instance;
    if (bundle && preloadedWasmMod) {
      instance = await WebAssembly.instantiate(preloadedWasmMod, {});
    } else if (bundle && preloadedWasmBytes) {
      ({ instance } = await WebAssembly.instantiate(preloadedWasmBytes, {}));
    } else {
      const [res, wasmRes] = await Promise.all([
        fetch(modelsUrl, { credentials: "same-origin" }),
        fetch(wasmUrl || "/mesher_core.wasm?v=20261230c", { credentials: "same-origin" }),
      ]);
      if (!res.ok) throw new Error(`models HTTP ${res.status}`);
      if (!wasmRes.ok) throw new Error(`wasm HTTP ${wasmRes.status}`);
      const [b, wasmBytes] = await Promise.all([res.json(), wasmRes.arrayBuffer()]);
      bundle = b;
      ({ instance } = await WebAssembly.instantiate(wasmBytes, {}));
    }
    wasm = instance.exports;

    const stateModel = bundle.stateModel;
    const models = bundle.models;
    const faces = bundle.faces;
    let totalModelFaces = 0;
    for (let i = 1; i < models.length; i++) {
      const m = models[i];
      if (m && m.f) totalModelFaces += m.f.length;
    }

    const ok = wasm.initMesher(
      bundle.atlasCols,
      bundle.atlasRows,
      bundle.whiteTile,
      stateModel.length,
      models.length,
      faces.length,
      totalModelFaces,
      3072
    );
    if (!ok) throw new Error("wasm initMesher OOM");

    // Upload static vanilla model & face tables once into Zig WASM linear memory
    const stView = new Uint16Array(wasm.memory.buffer, wasm.getStateModelPtr(), stateModel.length);
    for (let i = 0; i < stateModel.length; i++) stView[i] = stateModel[i] || 0;

    const faceScratch = new Float64Array(wasm.memory.buffer, wasm.getFaceScratchPtr(), 26);
    for (let fid = 0; fid < faces.length; fid++) {
      const fd = faces[fid];
      for (let j = 0; j < 26; j++) faceScratch[j] = fd[j];
      wasm.uploadFaceFromScratch(fid);
    }

    const mfView = new Uint16Array(wasm.memory.buffer, wasm.getModelFacesFlatPtr(), totalModelFaces);
    let mfCursor = 0;
    for (let mIdx = 1; mIdx < models.length; mIdx++) {
      const m = models[mIdx];
      if (!m) continue;
      const fids = m.f || [];
      const start = mfCursor;
      for (let i = 0; i < fids.length; i++) mfView[mfCursor++] = fids[i];
      wasm.setModelMeta(mIdx, m.k || 0, m.a || 0, m.fl || 0, m.e || 0, m.ao ? 1 : 0, start, fids.length);
    }
    wasm.finalizeTables();

    const atlasCols = bundle.atlasCols;
    const atlasRows = bundle.atlasRows;
    ready = true;
    // Allow V8 to GC the ~35MB JSON bundle immediately — everything now lives in Zig WASM!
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

function ingestChunk(raw, singleSectionMode = false) {
  if (!wasm) return;
  const ikey = chunkIntKey(raw.cx, raw.cz);
  const ch = chunks.get(ikey);
  const prevSecs = ch ? ch.sections : null;

  const rawStates = raw.states || [0];
  const sLen = Math.min(4096, rawStates.length);
  const targetSecs = singleSectionMode && prevSecs ? prevSecs : new Map();
  const changedSYs = [];

  for (const sec of raw.sections || []) {
    const rawRle = sec.rle || [];
    const rLen = Math.min(8192, rawRle.length);
    const slot = wasm.allocSectionSlot();
    if (slot < 0) continue;

    const buf = wasm.memory.buffer;
    const stDst = new Uint16Array(buf, wasm.getRleStatesPtr(), sLen);
    for (let i = 0; i < sLen; i++) stDst[i] = rawStates[i] || 0;
    const rleDst = new Uint16Array(buf, wasm.getRlePairsPtr(), rLen);
    for (let i = 0; i < rLen; i++) rleDst[i] = rawRle[i] || 0;

    const h = wasm.decodeRleIntoSlot(slot, sLen, rLen) >>> 0;
    const oldSec = prevSecs ? prevSecs.get(sec.sy) : null;
    if (oldSec && oldSec.hash === h) {
      wasm.freeSectionSlot(slot);
      targetSecs.set(sec.sy, oldSec);
    } else {
      if (oldSec) wasm.freeSectionSlot(oldSec.slot);
      targetSecs.set(sec.sy, { slot, hash: h });
      changedSYs.push(sec.sy);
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

  chunks.set(ikey, { cx: raw.cx, cz: raw.cz, rev: raw.rev, sections: targetSecs });

  const markDirtyIfOwned = (cx, sy, cz) => {
    if (ownsSection(cx, sy, cz)) dirtySections.add(`${cx},${sy},${cz}`);
  };
  for (const sy of changedSYs) {
    markDirtyIfOwned(raw.cx, sy, raw.cz);
    if (targetSecs.has(sy + 1)) markDirtyIfOwned(raw.cx, sy + 1, raw.cz);
    if (targetSecs.has(sy - 1)) markDirtyIfOwned(raw.cx, sy - 1, raw.cz);
    for (const [dx, dz] of [[1, 0], [-1, 0], [0, 1], [0, -1]]) {
      const nch = chunks.get(chunkIntKey(raw.cx + dx, raw.cz + dz));
      if (nch && nch.sections.has(sy)) markDirtyIfOwned(raw.cx + dx, sy, raw.cz + dz);
    }
  }
}

function broadcastToPeers(payload) {
  for (let i = 0; i < peerPorts.length; i++) peerPorts[i].postMessage(payload);
}

function fetchJsonWithTimeout(url, timeoutMs = 12000) {
  const ac = new AbortController();
  const timer = setTimeout(() => ac.abort(), timeoutMs);
  return fetch(url, { credentials: "same-origin", signal: ac.signal })
    .then((res) => {
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      return res.json();
    })
    .finally(() => clearTimeout(timer));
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

      if (now >= fetchBackoffUntil && pendingFetchSections.size > 0 && inFlight.size < 48) {
        const batch = Array.from(pendingFetchSections).slice(0, 16);
        for (const k of batch) {
          pendingFetchSections.delete(k);
          inFlight.add("s:" + k);
        }
        const reqEpoch = worldEpoch;
        fetchJsonWithTimeout(`/api/world/chunks?s=${encodeURIComponent(batch.join(";"))}`)
          .then((data) => {
            if (reqEpoch !== worldEpoch) return;
            if (data && Array.isArray(data.chunks) && data.chunks.length > 0) {
              broadcastToPeers({ type: "ingest", single: true, chunks: data.chunks });
              for (const ch of data.chunks) ingestChunk(ch, true);
            }
          })
          .catch(() => {
            if (reqEpoch !== worldEpoch) return;
            fetchBackoffUntil = Date.now() + 1200;
            for (const k of batch) {
              const [cx, , cz] = k.split(",");
              if (desiredRevs.has(`${cx},${cz}`)) pendingFetchSections.add(k);
            }
          })
          .finally(() => {
            for (const k of batch) inFlight.delete("s:" + k);
          });
      }

      while (now >= fetchBackoffUntil && pendingFetchChunks.size > 0 && inFlight.size < 48) {
        const list = Array.from(pendingFetchChunks).sort((a, b) => {
          const [ax, az] = a.split(",").map(Number);
          const [bx, bz] = b.split(",").map(Number);
          return (ax - playerCX) ** 2 + (az - playerCZ) ** 2 - ((bx - playerCX) ** 2 + (bz - playerCZ) ** 2);
        });
        const batch = list.slice(0, 16);
        for (const k of batch) {
          pendingFetchChunks.delete(k);
          inFlight.add("c:" + k);
        }
        const reqEpoch = worldEpoch;
        fetchJsonWithTimeout(`/api/world/chunks?c=${encodeURIComponent(batch.join(";"))}`)
          .then((data) => {
            if (reqEpoch !== worldEpoch) return;
            const returned = new Set();
            if (data && Array.isArray(data.chunks) && data.chunks.length > 0) {
              broadcastToPeers({ type: "ingest", single: false, chunks: data.chunks });
              for (const ch of data.chunks) {
                returned.add(`${ch.cx},${ch.cz}`);
                ingestChunk(ch, false);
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
            fetchBackoffUntil = Date.now() + 1200;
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
      const count = Math.min(16, list.length);
      for (let i = 0; i < count; i++) {
        const sk = list[i];
        dirtySections.delete(sk);
        const [cx, sy, cz] = sk.split(",").map(Number);
        try {
          buildSection(cx, sy, cz);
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
  if (msg.type === "ingest") {
    for (const ch of msg.chunks) ingestChunk(ch, !!msg.single);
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
    init(msg.modelsUrl, msg.wasmUrl, msg.bundle, msg.wasmModule, msg.wasmBytes);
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
    chunks.clear();
    if (wasm) wasm.resetSectionPool();
    desiredRevs.clear();
    pendingFetchChunks.clear();
    pendingFetchSections.clear();
    inFlight.clear();
    dirtySections.clear();
  } else if (msg.type === "sync" && workerId === 0) {
    playerCX = msg.pcx;
    playerCZ = msg.pcz;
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
