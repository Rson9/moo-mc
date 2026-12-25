// Dedicated Web Worker: fetches chunks, diffs 16x16x16 sections, computes face culling + Voxel AO,
// and transfers zero-copy Float32Array/Uint32Array geometry buffers to the main WebGL thread.

const AO_CURVE = [0.48, 0.68, 0.85, 1.0];
const CULL_DIRS = [
  [0, 1, 0],
  [0, -1, 0],
  [0, 0, 1],
  [0, 0, -1],
  [1, 0, 0],
  [-1, 0, 0],
];

function chunkIntKey(cx, cz) {
  return (cx + 32768) * 65536 + (cz + 32768);
}

function hashSection(arr) {
  let h = 2166136261 >>> 0;
  for (let i = 0; i < 4096; i++) {
    h ^= arr[i];
    h = Math.imul(h, 16777619) >>> 0;
  }
  return h;
}

function faceDirShade(nx, ny, nz) {
  if (ny > 0.8) return 1.0;
  if (ny < -0.8) return 0.68;
  if (Math.abs(nz) > Math.abs(nx)) return 0.92;
  return 0.84;
}

let bundle = null;
let atlasCols = 32;
let invW = 1 / 512;
let invH = 1 / 576;
let stateModel = null;
let faceTable = null;
let models = null;
let whiteTile = 0;

// Map<chunkIntKey, { cx, cz, rev, sections: Map<sy, { blocks: Uint16Array, hash: number }> }>
const chunks = new Map();
const desiredRevs = new Map(); // string "cx,cz" -> rev
const pendingFetch = new Set(); // string "cx,cz"
const inFlight = new Set();
const dirtySections = new Set(); // string "cx,sy,cz"

let playerCX = 0;
let playerCZ = 0;
let paused = false;

async function init(modelsUrl) {
  try {
    const res = await fetch(modelsUrl, { credentials: "same-origin" });
    if (!res.ok) throw new Error(`models HTTP ${res.status}`);
    bundle = await res.json();
    atlasCols = bundle.atlasCols;
    invW = 1 / (bundle.atlasCols * 16);
    invH = 1 / (bundle.atlasRows * 16);
    stateModel = bundle.stateModel;
    faceTable = bundle.faces;
    models = bundle.models;
    whiteTile = bundle.whiteTile;
    self.postMessage({ type: "ready", atlasCols: bundle.atlasCols, atlasRows: bundle.atlasRows });
    schedulePump();
  } catch (err) {
    self.postMessage({ type: "error", message: String(err) });
  }
}

function getModelAt(cx, cz, lx, wy, lz) {
  let ch;
  if ((lx & ~15) === 0 && (lz & ~15) === 0) {
    ch = chunks.get(chunkIntKey(cx, cz));
  } else {
    const ncx = cx + (lx < 0 ? -1 : lx > 15 ? 1 : 0);
    const ncz = cz + (lz < 0 ? -1 : lz > 15 ? 1 : 0);
    ch = chunks.get(chunkIntKey(ncx, ncz));
    lx &= 15;
    lz &= 15;
  }
  if (!ch) return null;
  const secRec = ch.sections.get(wy >> 4);
  if (!secRec) return null;
  const st = secRec.blocks[((wy & 15) << 8) | (lz << 4) | lx];
  if (st === 0) return null;
  const mIdx = stateModel[st] || 0;
  return mIdx > 0 ? models[mIdx] : null;
}

function isOccluder(cx, cz, lx, wy, lz) {
  const m = getModelAt(cx, cz, lx, wy, lz);
  return m !== null && m.k === 1;
}

function vertexAO(cx, cz, lx, wy, lz, cullDir, px, py, pz) {
  const sx = px < 0.5 ? -1 : 1;
  const sy = py < 0.5 ? -1 : 1;
  const sz = pz < 0.5 ? -1 : 1;
  let s1 = 0, s2 = 0, cr = 0;
  if (cullDir === 0 || cullDir === 1) {
    const dy = cullDir === 0 ? 1 : -1;
    s1 = isOccluder(cx, cz, lx + sx, wy + dy, lz) ? 1 : 0;
    s2 = isOccluder(cx, cz, lx, wy + dy, lz + sz) ? 1 : 0;
    cr = s1 && s2 ? 1 : (isOccluder(cx, cz, lx + sx, wy + dy, lz + sz) ? 1 : 0);
  } else if (cullDir === 2 || cullDir === 3) {
    const dz = cullDir === 2 ? 1 : -1;
    s1 = isOccluder(cx, cz, lx + sx, wy, lz + dz) ? 1 : 0;
    s2 = isOccluder(cx, cz, lx, wy + sy, lz + dz) ? 1 : 0;
    cr = s1 && s2 ? 1 : (isOccluder(cx, cz, lx + sx, wy + sy, lz + dz) ? 1 : 0);
  } else if (cullDir === 4 || cullDir === 5) {
    const dx = cullDir === 4 ? 1 : -1;
    s1 = isOccluder(cx, cz, lx + dx, wy, lz + sz) ? 1 : 0;
    s2 = isOccluder(cx, cz, lx + dx, wy + sy, lz) ? 1 : 0;
    cr = s1 && s2 ? 1 : (isOccluder(cx, cz, lx + dx, wy + sy, lz + sz) ? 1 : 0);
  } else {
    return 3;
  }
  return s1 && s2 ? 0 : 3 - (s1 + s2 + cr);
}

function buildSection(cx, sy, cz) {
  const ch = chunks.get(chunkIntKey(cx, cz));
  const secRec = ch ? ch.sections.get(sy) : null;
  if (!secRec) {
    self.postMessage({ type: "sectionRemove", cx, sy, cz });
    return;
  }

  const sec = secRec.blocks;
  const solidMask = new Uint8Array(512); // 4096 bits for main-thread F5 camera collision

  const buckets = {
    opaque: { pos: [], norm: [], uv: [], col: [], idx: [] },
    cutout: { pos: [], norm: [], uv: [], col: [], idx: [] },
    emissive: { pos: [], norm: [], uv: [], col: [], idx: [] },
    water: { pos: [], norm: [], uv: [], col: [], idx: [] },
  };

  const baseX = cx * 16;
  const baseY = sy * 16;
  const baseZ = cz * 16;

  for (let ly = 0; ly < 16; ly++) {
    const wy = baseY + ly;
    const yOff = ly << 8;
    for (let lz = 0; lz < 16; lz++) {
      const zOff = yOff | (lz << 4);
      for (let lx = 0; lx < 16; lx++) {
        const cellIdx = zOff | lx;
        const st = sec[cellIdx];
        if (st === 0) continue;
        const mIdx = stateModel[st] || 0;
        if (mIdx === 0) continue;
        const model = models[mIdx];
        if (!model) continue;

        if (model.k === 1) {
          solidMask[cellIdx >> 3] |= 1 << (cellIdx & 7);
        }

        const isEmissive = (model.e || 0) > 0;
        const alpha = model.a || 0;
        const bucket = isEmissive
          ? buckets.emissive
          : alpha === 2
          ? buckets.water
          : alpha === 1
          ? buckets.cutout
          : buckets.opaque;

        const wx = baseX + lx;
        const wz = baseZ + lz;

        let fillFluidTop = false;
        if (alpha === 2) {
          const above = getModelAt(cx, cz, lx, wy + 1, lz);
          if (above && above.a === 2) fillFluidTop = true;
        }

        const fids = model.f;
        for (let fi = 0; fi < fids.length; fi++) {
          const fd = faceTable[fids[fi]];
          const tile = fd[0] >= 0 ? fd[0] : whiteTile;
          const tintInt = fd[1];
          const cullDir = fd[2];
          const nx = fd[3], ny = fd[4], nz = fd[5];

          if (cullDir >= 0) {
            const d = CULL_DIRS[cullDir];
            const nm = getModelAt(cx, cz, lx + d[0], wy + d[1], lz + d[2]);
            if (nm) {
              if (nm.k === 1) continue;
              if (alpha === 2 && nm.a === 2) continue;
            }
          }

          const col = tile % atlasCols;
          const row = (tile / atlasCols) | 0;
          const tileOx = col * 16;
          const tileOy = row * 16;

          const tr = tintInt < 0 ? 1 : ((tintInt >> 16) & 255) / 255;
          const tg = tintInt < 0 ? 1 : ((tintInt >> 8) & 255) / 255;
          const tb = tintInt < 0 ? 1 : (tintInt & 255) / 255;
          const shade = isEmissive ? 1.0 : faceDirShade(nx, ny, nz);
          const doAO = model.ao && !isEmissive && cullDir >= 0;

          const vStart = bucket.pos.length / 3;
          let ao0 = 3, ao1 = 3, ao2 = 3, ao3 = 3;

          for (let c = 0; c < 4; c++) {
            const base = 6 + c * 5;
            const px = fd[base];
            let py = fd[base + 1];
            const pz = fd[base + 2];
            if (fillFluidTop && py > 0.8 && py < 1.0) py = 1.0;

            const lu = Math.max(0.06, Math.min(15.94, fd[base + 3]));
            const lv = Math.max(0.06, Math.min(15.94, fd[base + 4]));

            bucket.pos.push(wx + px, wy + py, wz + pz);
            bucket.norm.push(nx, ny, nz);
            bucket.uv.push((tileOx + lu) * invW, (tileOy + lv) * invH);

            let aoLevel = 3;
            if (doAO) {
              aoLevel = vertexAO(cx, cz, lx, wy, lz, cullDir, px, py, pz);
            }
            if (c === 0) ao0 = aoLevel;
            else if (c === 1) ao1 = aoLevel;
            else if (c === 2) ao2 = aoLevel;
            else ao3 = aoLevel;

            const mult = shade * AO_CURVE[aoLevel];
            bucket.col.push(tr * mult, tg * mult, tb * mult);
          }

          if (ao0 + ao2 > ao1 + ao3) {
            bucket.idx.push(vStart, vStart + 1, vStart + 2, vStart, vStart + 2, vStart + 3);
          } else {
            bucket.idx.push(vStart + 1, vStart + 2, vStart + 3, vStart + 1, vStart + 3, vStart);
          }
        }
      }
    }
  }

  const transfer = [solidMask.buffer];
  const pack = (b) => {
    if (b.idx.length === 0) return null;
    const pos = new Float32Array(b.pos);
    const norm = new Float32Array(b.norm);
    const uv = new Float32Array(b.uv);
    const col = new Float32Array(b.col);
    const idx = new Uint32Array(b.idx);
    transfer.push(pos.buffer, norm.buffer, uv.buffer, col.buffer, idx.buffer);
    return { pos, norm, uv, col, idx };
  };

  self.postMessage(
    {
      type: "sectionMesh",
      cx,
      sy,
      cz,
      solidMask,
      opaque: pack(buckets.opaque),
      cutout: pack(buckets.cutout),
      emissive: pack(buckets.emissive),
      water: pack(buckets.water),
    },
    transfer
  );
}

function ingestChunk(raw) {
  const ikey = chunkIntKey(raw.cx, raw.cz);
  const prev = chunks.get(ikey);
  const prevSecs = prev ? prev.sections : null;

  const states = Uint16Array.from(raw.states || [0]);
  const newSecs = new Map();
  const changedSYs = [];

  for (const sec of raw.sections || []) {
    const arr = new Uint16Array(4096);
    const rle = sec.rle || [];
    let pos = 0;
    for (let i = 0; i < rle.length; i += 2) {
      const palIdx = rle[i];
      const cnt = rle[i + 1];
      const end = Math.min(4096, pos + cnt);
      const stateID = states[palIdx] || 0;
      if (stateID !== 0) {
        arr.fill(stateID, pos, end);
      }
      pos = end;
    }
    const h = hashSection(arr);
    newSecs.set(sec.sy, { blocks: arr, hash: h });
    const oldSec = prevSecs ? prevSecs.get(sec.sy) : null;
    if (!oldSec || oldSec.hash !== h) {
      changedSYs.push(sec.sy);
    }
  }

  // Sections that became completely empty
  if (prevSecs) {
    for (const oldSY of prevSecs.keys()) {
      if (!newSecs.has(oldSY)) {
        changedSYs.push(oldSY);
      }
    }
  }

  chunks.set(ikey, {
    cx: raw.cx,
    cz: raw.cz,
    rev: raw.rev,
    sections: newSecs,
  });

  // Queue ONLY the changed 16x16x16 sections (+ immediate 6-neighbors at the same/adjacent SY)
  for (const sy of changedSYs) {
    dirtySections.add(`${raw.cx},${sy},${raw.cz}`);
    if (newSecs.has(sy + 1)) dirtySections.add(`${raw.cx},${sy + 1},${raw.cz}`);
    if (newSecs.has(sy - 1)) dirtySections.add(`${raw.cx},${sy - 1},${raw.cz}`);
    for (const [dx, dz] of [[1, 0], [-1, 0], [0, 1], [0, -1]]) {
      const nch = chunks.get(chunkIntKey(raw.cx + dx, raw.cz + dz));
      if (nch && nch.sections.has(sy)) {
        dirtySections.add(`${raw.cx + dx},${sy},${raw.cz + dz}`);
      }
    }
  }
}

async function pumpLoop() {
  if (!bundle || paused) {
    setTimeout(pumpLoop, 80);
    return;
  }

  // 1. Fetch pending chunks in closest-first batches
  if (pendingFetch.size > 0 && inFlight.size < 20) {
    const list = Array.from(pendingFetch).sort((a, b) => {
      const [ax, az] = a.split(",").map(Number);
      const [bx, bz] = b.split(",").map(Number);
      return (ax - playerCX) ** 2 + (az - playerCZ) ** 2 - ((bx - playerCX) ** 2 + (bz - playerCZ) ** 2);
    });
    const batch = list.slice(0, 12);
    for (const k of batch) {
      pendingFetch.delete(k);
      inFlight.add(k);
    }
    fetch(`/api/world/chunks?c=${encodeURIComponent(batch.join(";"))}`, { credentials: "same-origin" })
      .then((res) => (res.ok ? res.json() : null))
      .then((data) => {
        if (data && Array.isArray(data.chunks)) {
          for (const ch of data.chunks) {
            ingestChunk(ch);
          }
        }
      })
      .catch(() => {
        for (const k of batch) {
          if (desiredRevs.has(k)) pendingFetch.add(k);
        }
      })
      .finally(() => {
        for (const k of batch) inFlight.delete(k);
      });
  }

  // 2. Mesh dirty 16x16x16 sections (closest to player first) in small bursts
  if (dirtySections.size > 0) {
    const list = Array.from(dirtySections);
    list.sort((a, b) => {
      const [ax, , az] = a.split(",").map(Number);
      const [bx, , bz] = b.split(",").map(Number);
      return (ax - playerCX) ** 2 + (az - playerCZ) ** 2 - ((bx - playerCX) ** 2 + (bz - playerCZ) ** 2);
    });
    const count = Math.min(8, list.length);
    for (let i = 0; i < count; i++) {
      const sk = list[i];
      dirtySections.delete(sk);
      const [cx, sy, cz] = sk.split(",").map(Number);
      buildSection(cx, sy, cz);
    }
  }

  setTimeout(pumpLoop, dirtySections.size > 0 ? 12 : 45);
}

let pumpStarted = false;
function schedulePump() {
  if (!pumpStarted) {
    pumpStarted = true;
    pumpLoop();
  }
}

self.onmessage = (ev) => {
  const msg = ev.data;
  if (!msg) return;
  if (msg.type === "init") {
    init(msg.modelsUrl);
  } else if (msg.type === "paused") {
    paused = !!msg.value;
  } else if (msg.type === "clear") {
    chunks.clear();
    desiredRevs.clear();
    pendingFetch.clear();
    inFlight.clear();
    dirtySections.clear();
  } else if (msg.type === "sync") {
    playerCX = msg.pcx;
    playerCZ = msg.pcz;
    if (msg.chunks) {
      desiredRevs.clear();
      for (const [key, rev] of Object.entries(msg.chunks)) {
        desiredRevs.set(key, rev);
        const [cx, cz] = key.split(",").map(Number);
        const existing = chunks.get(chunkIntKey(cx, cz));
        if (!existing || existing.rev !== rev) {
          if (!inFlight.has(key)) pendingFetch.add(key);
        }
      }
      // Unload out-of-range chunks
      for (const [ikey, ch] of Array.from(chunks.entries())) {
        const sk = `${ch.cx},${ch.cz}`;
        if (!desiredRevs.has(sk)) {
          for (const sy of ch.sections.keys()) {
            self.postMessage({ type: "sectionRemove", cx: ch.cx, sy, cz: ch.cz });
          }
          chunks.delete(ikey);
        }
      }
    }
  }
};
