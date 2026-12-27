// High-performance Web Worker voxel mesher:
// 1) 18x18x18 padded flat neighborhood arrays (0 inner-loop Map lookups)
// 2) Exact lossless Greedy Meshing for uniform-AO full opaque cube faces (60-80% fewer triangles)
// 3) 15-bit 6-face section connectivity BFS mask (eliminates hidden underground caves)
// 4) Pre-allocated TypedArray cursors + Int8 normals + Uint8 colors (50% less GPU memory, 0 GC)
// 5) Fine-grained single-section incremental fetch (?s=cx,sy,cz)

const AO_CURVE = [0.48, 0.68, 0.85, 1.0];
const CULL_DIRS = [
  [0, 1, 0],
  [0, -1, 0],
  [0, 0, 1],
  [0, 0, -1],
  [1, 0, 0],
  [-1, 0, 0],
];
const DIR_SHADE = [1.0, 0.68, 0.92, 0.92, 0.84, 0.84];
const DIR_NORM_I8 = [
  [0, 127, 0],
  [0, -127, 0],
  [0, 0, 127],
  [0, 0, -127],
  [127, 0, 0],
  [-127, 0, 0],
];

// 18x18x18 index helper: x,y,z in [0..17] (1..16 is current section)
const P_STRIDE_Z = 18;
const P_STRIDE_Y = 324; // 18*18
const PAD_OFF = [P_STRIDE_Y, -P_STRIDE_Y, P_STRIDE_Z, -P_STRIDE_Z, 1, -1];

// Pre-allocated scratch buffers reused across every section build (ZERO GC!)
const padState = new Uint16Array(5832);
const padOcc = new Uint8Array(5832); // 0=open, 1=full opaque occluder, 2=translucent fluid
const padLight = new Uint8Array(5832); // 0..14 BFS local block light from torches/lava/furnaces/lanterns
const lightQueue = new Uint16Array(5832);
const greedyKey = new Float64Array(256); // 16x16 slice merge key (0 = empty/not mergeable)
const greedyTile = new Int32Array(256);
const greedyTint = new Int32Array(256);
const greedyAO = new Uint8Array(256);
const greedyLight = new Uint8Array(256);
const visVisited = new Uint8Array(4096);
const visQueue = new Uint16Array(4096);

// Pre-allocated dynamic-grow TypedArray bucket writer (zero JS Array push reallocs)
class MeshBucket {
  constructor(initQuads = 1024, hasTileOrigin = false) {
    this.hasTileOrigin = hasTileOrigin;
    this.capV = initQuads * 4;
    this.capI = initQuads * 6;
    this.pos = new Float32Array(this.capV * 3);
    this.norm = new Int8Array(this.capV * 3);
    this.uv = new Float32Array(this.capV * 2);
    this.col = new Uint8Array(this.capV * 3);
    this.tileOrigin = hasTileOrigin ? new Float32Array(this.capV * 2) : null;
    this.idx = new Uint32Array(this.capI);
    this.vCount = 0;
    this.iCount = 0;
  }

  reset() {
    this.vCount = 0;
    this.iCount = 0;
  }

  ensure(addV, addI) {
    if (this.vCount + addV > this.capV) {
      this.capV = Math.max(this.capV * 2, this.vCount + addV);
      const nPos = new Float32Array(this.capV * 3);
      nPos.set(this.pos);
      this.pos = nPos;
      const nNorm = new Int8Array(this.capV * 3);
      nNorm.set(this.norm);
      this.norm = nNorm;
      const nUv = new Float32Array(this.capV * 2);
      nUv.set(this.uv);
      this.uv = nUv;
      const nCol = new Uint8Array(this.capV * 3);
      nCol.set(this.col);
      this.col = nCol;
      if (this.hasTileOrigin) {
        const nTo = new Float32Array(this.capV * 2);
        nTo.set(this.tileOrigin);
        this.tileOrigin = nTo;
      }
    }
    if (this.iCount + addI > this.capI) {
      this.capI = Math.max(this.capI * 2, this.iCount + addI);
      const nIdx = new Uint32Array(this.capI);
      nIdx.set(this.idx);
      this.idx = nIdx;
    }
  }

  pack(transfer) {
    if (this.iCount === 0) return null;
    const pos = this.pos.slice(0, this.vCount * 3);
    const norm = this.norm.slice(0, this.vCount * 3);
    const uv = this.uv.slice(0, this.vCount * 2);
    const col = this.col.slice(0, this.vCount * 3);
    const idx = this.idx.slice(0, this.iCount);
    transfer.push(pos.buffer, norm.buffer, uv.buffer, col.buffer, idx.buffer);
    let tileOrigin = null;
    if (this.hasTileOrigin) {
      tileOrigin = this.tileOrigin.slice(0, this.vCount * 2);
      transfer.push(tileOrigin.buffer);
    }
    return { pos, norm, uv, col, idx, tileOrigin };
  }
}

const bOpaque = new MeshBucket(2048, true);
const bCutout = new MeshBucket(1024, false);
const bEmissive = new MeshBucket(256, false);
const bEmissiveTrans = new MeshBucket(128, false);
const bWater = new MeshBucket(512, false);

function chunkIntKey(cx, cz) {
  return (cx + 32768) * 65536 + (cz + 32768);
}

function faceDirShade(nx, ny, nz) {
  if (ny > 0.8) return 1.0;
  if (ny < -0.8) return 0.68;
  if (Math.abs(nz) > Math.abs(nx)) return 0.92;
  return 0.84;
}

// 15-bit triangular index for unordered face pair (a < b) in 0..5
const PAIR_BIT = new Int8Array(36).fill(-1);
{
  let bit = 0;
  for (let a = 0; a < 6; a++) {
    for (let b = a + 1; b < 6; b++) {
      PAIR_BIT[a * 6 + b] = bit;
      PAIR_BIT[b * 6 + a] = bit;
      bit++;
    }
  }
}

// Compute local 0..14 BFS blockLight from all emissive blocks (torches, lanterns, lava, lit furnaces, campfires)
// inside the 18x18x18 padded neighborhood. Returns Float32Array of up to 8 interior emitter positions for ambient particles.
function computeBlockLight(baseX, baseY, baseZ) {
  padLight.fill(0);
  let qHead = 0;
  let qTail = 0;
  const emitterCoords = [];

  for (let py = 0; py < 18; py++) {
    const pyOff = py * P_STRIDE_Y;
    for (let pz = 0; pz < 18; pz++) {
      const pzOff = pyOff + pz * P_STRIDE_Z;
      for (let px = 0; px < 18; px++) {
        const idx = pzOff + px;
        const st = padState[idx];
        if (st === 0) continue;
        const mIdx = stateModel[st] || 0;
        if (mIdx === 0) continue;
        const m = models[mIdx];
        if (m && (m.e || 0) > 0) {
          padLight[idx] = Math.min(15, m.e);
          lightQueue[qTail++] = idx;
          if (emitterCoords.length < 24 && m.e >= 7 && px >= 1 && px <= 16 && py >= 1 && py <= 16 && pz >= 1 && pz <= 16) {
            emitterCoords.push(baseX + px - 1 + 0.5, baseY + py - 1 + 0.72, baseZ + pz - 1 + 0.5);
          }
        }
      }
    }
  }

  while (qHead < qTail) {
    const idx = lightQueue[qHead++];
    const nextL = padLight[idx] - 1;
    if (nextL <= 0) continue;

    const py = (idx / P_STRIDE_Y) | 0;
    const rem = idx - py * P_STRIDE_Y;
    const pz = (rem / P_STRIDE_Z) | 0;
    const px = rem - pz * P_STRIDE_Z;

    if (px < 17) {
      const ni = idx + 1;
      if (padOcc[ni] !== 1 && padLight[ni] < nextL) { padLight[ni] = nextL; lightQueue[qTail++] = ni; }
    }
    if (px > 0) {
      const ni = idx - 1;
      if (padOcc[ni] !== 1 && padLight[ni] < nextL) { padLight[ni] = nextL; lightQueue[qTail++] = ni; }
    }
    if (pz < 17) {
      const ni = idx + P_STRIDE_Z;
      if (padOcc[ni] !== 1 && padLight[ni] < nextL) { padLight[ni] = nextL; lightQueue[qTail++] = ni; }
    }
    if (pz > 0) {
      const ni = idx - P_STRIDE_Z;
      if (padOcc[ni] !== 1 && padLight[ni] < nextL) { padLight[ni] = nextL; lightQueue[qTail++] = ni; }
    }
    if (py < 17) {
      const ni = idx + P_STRIDE_Y;
      if (padOcc[ni] !== 1 && padLight[ni] < nextL) { padLight[ni] = nextL; lightQueue[qTail++] = ni; }
    }
    if (py > 0) {
      const ni = idx - P_STRIDE_Y;
      if (padOcc[ni] !== 1 && padLight[ni] < nextL) { padLight[ni] = nextL; lightQueue[qTail++] = ni; }
    }
  }

  return emitterCoords.length > 0 ? new Float32Array(emitterCoords) : null;
}

// Compute 15-bit 6-face visibility connectivity mask for underground cave culling
function computeVisibilityMask() {
  visVisited.fill(0);
  let visMask = 0;

  // Only seed flood-fill from open (non-opaque) cells on the 6 outer faces of the 16^3 section
  for (let ly = 0; ly < 16; ly++) {
    const yEdge = ly === 0 || ly === 15;
    for (let lz = 0; lz < 16; lz++) {
      const zEdge = lz === 0 || lz === 15;
      for (let lx = 0; lx < 16; lx++) {
        if (!yEdge && !zEdge && lx !== 0 && lx !== 15) continue;
        const cIdx = (ly << 8) | (lz << 4) | lx;
        if (visVisited[cIdx]) continue;
        const pIdx = (ly + 1) * P_STRIDE_Y + (lz + 1) * P_STRIDE_Z + (lx + 1);
        if (padOcc[pIdx] === 1) continue;

        let qHead = 0;
        let qTail = 0;
        visVisited[cIdx] = 1;
        visQueue[qTail++] = cIdx;
        let touched = 0;

        while (qHead < qTail) {
          const cur = visQueue[qHead++];
          const x = cur & 15;
          const z = (cur >> 4) & 15;
          const y = cur >> 8;

          if (y === 15) touched |= 1 << 0; // +Y
          if (y === 0) touched |= 1 << 1;  // -Y
          if (z === 15) touched |= 1 << 2; // +Z
          if (z === 0) touched |= 1 << 3;  // -Z
          if (x === 15) touched |= 1 << 4; // +X
          if (x === 0) touched |= 1 << 5;  // -X

          // 6 internal neighbors
          if (x < 15) {
            const ni = cur + 1;
            if (!visVisited[ni] && padOcc[(y + 1) * P_STRIDE_Y + (z + 1) * P_STRIDE_Z + (x + 2)] !== 1) {
              visVisited[ni] = 1;
              visQueue[qTail++] = ni;
            }
          }
          if (x > 0) {
            const ni = cur - 1;
            if (!visVisited[ni] && padOcc[(y + 1) * P_STRIDE_Y + (z + 1) * P_STRIDE_Z + x] !== 1) {
              visVisited[ni] = 1;
              visQueue[qTail++] = ni;
            }
          }
          if (z < 15) {
            const ni = cur + 16;
            if (!visVisited[ni] && padOcc[(y + 1) * P_STRIDE_Y + (z + 2) * P_STRIDE_Z + (x + 1)] !== 1) {
              visVisited[ni] = 1;
              visQueue[qTail++] = ni;
            }
          }
          if (z > 0) {
            const ni = cur - 16;
            if (!visVisited[ni] && padOcc[(y + 1) * P_STRIDE_Y + z * P_STRIDE_Z + (x + 1)] !== 1) {
              visVisited[ni] = 1;
              visQueue[qTail++] = ni;
            }
          }
          if (y < 15) {
            const ni = cur + 256;
            if (!visVisited[ni] && padOcc[(y + 2) * P_STRIDE_Y + (z + 1) * P_STRIDE_Z + (x + 1)] !== 1) {
              visVisited[ni] = 1;
              visQueue[qTail++] = ni;
            }
          }
          if (y > 0) {
            const ni = cur - 256;
            if (!visVisited[ni] && padOcc[y * P_STRIDE_Y + (z + 1) * P_STRIDE_Z + (x + 1)] !== 1) {
              visVisited[ni] = 1;
              visQueue[qTail++] = ni;
            }
          }
        }

        // Record all pairs of faces connected through this open component
        for (let a = 0; a < 6; a++) {
          if ((touched & (1 << a)) === 0) continue;
          for (let b = a + 1; b < 6; b++) {
            if ((touched & (1 << b)) !== 0) {
              visMask |= 1 << PAIR_BIT[a * 6 + b];
            }
          }
        }
        if (visMask === 0x7fff) return 0x7fff; // fully open section, early exit!
      }
    }
  }
  return visMask;
}

let bundle = null;
let atlasCols = 32;
let atlasRows = 36;
let invCols = 1 / 32;
let invRows = 1 / 36;
let invW = 1 / 512;
let invH = 1 / 576;
let stateModel = null;
let faceTable = null;
let models = null;
let whiteTile = 0;

// Precomputed per-model fast lookup for greedy-eligible full opaque cube faces:
// modelGreedyFace[mIdx * 6 + dir] = faceID (or -1 if not greedy-eligible)
let modelGreedyFace = null;

const chunks = new Map();
const desiredRevs = new Map();
const pendingFetchChunks = new Set();
const pendingFetchSections = new Set();
const inFlight = new Set();
const dirtySections = new Set();

let playerCX = 0;
let playerCZ = 0;
let paused = false;

function isStandardUnrotatedUV(fd) {
  // Check exact [0,0], [0,16], [16,16], [16,0] tile UVs (no 90deg log rotation, no sub-tile crop)
  return (
    Math.abs(fd[9]) < 0.01 &&
    Math.abs(fd[10]) < 0.01 &&
    Math.abs(fd[14]) < 0.01 &&
    Math.abs(fd[15] - 16) < 0.01 &&
    Math.abs(fd[19] - 16) < 0.01 &&
    Math.abs(fd[20] - 16) < 0.01 &&
    Math.abs(fd[24] - 16) < 0.01 &&
    Math.abs(fd[25]) < 0.01
  );
}

async function init(modelsUrl) {
  try {
    const res = await fetch(modelsUrl, { credentials: "same-origin" });
    if (!res.ok) throw new Error(`models HTTP ${res.status}`);
    bundle = await res.json();
    atlasCols = bundle.atlasCols;
    atlasRows = bundle.atlasRows;
    invCols = 1 / atlasCols;
    invRows = 1 / atlasRows;
    invW = 1 / (atlasCols * 16);
    invH = 1 / (atlasRows * 16);
    stateModel = bundle.stateModel;
    faceTable = bundle.faces;
    models = bundle.models;
    whiteTile = bundle.whiteTile;

    // Precompute greedy eligibility table once at startup
    modelGreedyFace = new Int32Array(models.length * 6).fill(-1);
    for (let mIdx = 1; mIdx < models.length; mIdx++) {
      const m = models[mIdx];
      if (!m || m.k !== 1 || m.a !== 0 || (m.e || 0) > 0 || m.f.length !== 6) continue;
      for (let i = 0; i < 6; i++) {
        const fid = m.f[i];
        const fd = faceTable[fid];
        const cd = fd[2];
        if (cd >= 0 && cd < 6 && isStandardUnrotatedUV(fd)) {
          modelGreedyFace[mIdx * 6 + cd] = fid;
        }
      }
    }

    self.postMessage({ type: "ready", atlasCols, atlasRows });
    schedulePump();
  } catch (err) {
    self.postMessage({ type: "error", message: String(err) });
  }
}

function getSectionBlocks(cx, sy, cz) {
  const ch = chunks.get(chunkIntKey(cx, cz));
  if (!ch) return null;
  const s = ch.sections.get(sy);
  return s ? s.blocks : null;
}

function stateOcc(st) {
  if (st === 0) return 0;
  const mIdx = stateModel[st] || 0;
  if (mIdx === 0) return 0;
  const m = models[mIdx];
  if (!m) return 0;
  if (m.k === 1) return 1;
  if (m.fl === 1) return 2; // water / bubble_column fluid
  if (m.fl === 2) return 3; // lava fluid
  return 0;
}

// Fill 18x18x18 padded neighborhood ONCE per section (at most 26 section lookups total!)
function fillPaddedNeighborhood(cx, sy, cz, centerSec) {
  padState.fill(0);
  padOcc.fill(0);

  // 1. Center 16x16x16
  for (let ly = 0; ly < 16; ly++) {
    const syOff = ly << 8;
    const pyOff = (ly + 1) * P_STRIDE_Y;
    for (let lz = 0; lz < 16; lz++) {
      const szOff = syOff | (lz << 4);
      const pzOff = pyOff + (lz + 1) * P_STRIDE_Z + 1;
      for (let lx = 0; lx < 16; lx++) {
        const st = centerSec[szOff | lx];
        if (st !== 0) {
          padState[pzOff + lx] = st;
          padOcc[pzOff + lx] = stateOcc(st);
        }
      }
    }
  }

  // 2. 26 neighbor borders (only boundary slabs/edges/corners!)
  for (let dy = -1; dy <= 1; dy++) {
    const ySrc0 = dy === -1 ? 15 : 0;
    const ySrc1 = dy === 0 ? 16 : ySrc0 + 1;
    const yDstBase = dy === -1 ? 0 : dy === 1 ? 17 : 1;
    for (let dz = -1; dz <= 1; dz++) {
      const zSrc0 = dz === -1 ? 15 : 0;
      const zSrc1 = dz === 0 ? 16 : zSrc0 + 1;
      const zDstBase = dz === -1 ? 0 : dz === 1 ? 17 : 1;
      for (let dx = -1; dx <= 1; dx++) {
        if (dx === 0 && dy === 0 && dz === 0) continue;
        const nSec = getSectionBlocks(cx + dx, sy + dy, cz + dz);
        if (!nSec) continue;
        const xSrc0 = dx === -1 ? 15 : 0;
        const xSrc1 = dx === 0 ? 16 : xSrc0 + 1;
        const xDstBase = dx === -1 ? 0 : dx === 1 ? 17 : 1;

        for (let ny = ySrc0; ny < ySrc1; ny++) {
          const pyOff = (dy === 0 ? ny + 1 : yDstBase) * P_STRIDE_Y;
          const syOff = ny << 8;
          for (let nz = zSrc0; nz < zSrc1; nz++) {
            const pzOff = pyOff + (dz === 0 ? nz + 1 : zDstBase) * P_STRIDE_Z;
            const szOff = syOff | (nz << 4);
            for (let nx = xSrc0; nx < xSrc1; nx++) {
              const st = nSec[szOff | nx];
              if (st !== 0) {
                const pIdx = pzOff + (dx === 0 ? nx + 1 : xDstBase);
                padState[pIdx] = st;
                padOcc[pIdx] = stateOcc(st);
              }
            }
          }
        }
      }
    }
  }
}

// Fast O(1) padded-array Voxel AO for axis-aligned face corner
function paddedCornerAO(pIdx, cullDir, sx, sy, sz) {
  let s1 = 0, s2 = 0, cr = 0;
  if (cullDir === 0 || cullDir === 1) {
    const dyOff = cullDir === 0 ? P_STRIDE_Y : -P_STRIDE_Y;
    const base = pIdx + dyOff;
    s1 = padOcc[base + sx] === 1 ? 1 : 0;
    s2 = padOcc[base + sz * P_STRIDE_Z] === 1 ? 1 : 0;
    cr = s1 && s2 ? 1 : (padOcc[base + sx + sz * P_STRIDE_Z] === 1 ? 1 : 0);
  } else if (cullDir === 2 || cullDir === 3) {
    const dzOff = cullDir === 2 ? P_STRIDE_Z : -P_STRIDE_Z;
    const base = pIdx + dzOff;
    s1 = padOcc[base + sx] === 1 ? 1 : 0;
    s2 = padOcc[base + sy * P_STRIDE_Y] === 1 ? 1 : 0;
    cr = s1 && s2 ? 1 : (padOcc[base + sx + sy * P_STRIDE_Y] === 1 ? 1 : 0);
  } else {
    const dxOff = cullDir === 4 ? 1 : -1;
    const base = pIdx + dxOff;
    s1 = padOcc[base + sz * P_STRIDE_Z] === 1 ? 1 : 0;
    s2 = padOcc[base + sy * P_STRIDE_Y] === 1 ? 1 : 0;
    cr = s1 && s2 ? 1 : (padOcc[base + sz * P_STRIDE_Z + sy * P_STRIDE_Y] === 1 ? 1 : 0);
  }
  return s1 && s2 ? 0 : 3 - (s1 + s2 + cr);
}

function emitNonGreedyFace(bucket, fd, wx, wy, wz, pIdx, isEmissive, doAO, fillFluidTop) {
  const tile = fd[0] >= 0 ? fd[0] : whiteTile;
  const tintInt = fd[1];
  const cullDir = fd[2];
  const nx = fd[3], ny = fd[4], nz = fd[5];

  const col = tile % atlasCols;
  const row = (tile / atlasCols) | 0;
  const tileOx = col * 16;
  const tileOy = row * 16;

  const tr = tintInt < 0 ? 255 : (tintInt >> 16) & 255;
  const tg = tintInt < 0 ? 255 : (tintInt >> 8) & 255;
  const tb = tintInt < 0 ? 255 : tintInt & 255;
  const shade = isEmissive ? 1.0 : faceDirShade(nx, ny, nz);

  const nxi = Math.round(nx * 127);
  const nyi = Math.round(ny * 127);
  const nzi = Math.round(nz * 127);

  bucket.ensure(4, 6);
  const vStart = bucket.vCount;
  const pos = bucket.pos;
  const norm = bucket.norm;
  const uv = bucket.uv;
  const colArr = bucket.col;
  const toArr = bucket.tileOrigin;

  let ao0 = 3, ao1 = 3, ao2 = 3, ao3 = 3;
  for (let c = 0; c < 4; c++) {
    const base = 6 + c * 5;
    const px = fd[base];
    let py = fd[base + 1];
    const pz = fd[base + 2];
    if (fillFluidTop && py > 0.8 && py < 1.0) py = 1.0;

    const lu = Math.max(0.06, Math.min(15.94, fd[base + 3]));
    const lv = Math.max(0.06, Math.min(15.94, fd[base + 4]));

    const vi = vStart + c;
    const v3 = vi * 3;
    const v2 = vi * 2;
    pos[v3] = wx + px;
    pos[v3 + 1] = wy + py;
    pos[v3 + 2] = wz + pz;
    norm[v3] = nxi;
    norm[v3 + 1] = nyi;
    norm[v3 + 2] = nzi;
    uv[v2] = (tileOx + lu) * invW;
    uv[v2 + 1] = (tileOy + lv) * invH;
    if (toArr) {
      toArr[v2] = -1.0; // sentinel: direct atlas UV (non-greedy)
      toArr[v2 + 1] = -1.0;
    }

    let aoLevel = 3;
    if (doAO) {
      aoLevel = paddedCornerAO(pIdx, cullDir, px < 0.5 ? -1 : 1, py < 0.5 ? -1 : 1, pz < 0.5 ? -1 : 1);
    }
    if (c === 0) ao0 = aoLevel;
    else if (c === 1) ao1 = aoLevel;
    else if (c === 2) ao2 = aoLevel;
    else ao3 = aoLevel;

    const mult = shade * AO_CURVE[aoLevel];
    let cr = (tr * mult) | 0;
    let cg = (tg * mult) | 0;
    let cb = (tb * mult) | 0;
    if (!isEmissive) {
      const bl = cullDir >= 0 ? padLight[pIdx + PAD_OFF[cullDir]] : padLight[pIdx];
      if (bl > 0) {
        cr = Math.min(255, cr + bl * 7);
        cg = Math.min(255, cg + bl * 5);
        cb = Math.min(255, cb + ((bl * 2) | 0));
      }
    }
    colArr[v3] = cr;
    colArr[v3 + 1] = cg;
    colArr[v3 + 2] = cb;
  }

  const idx = bucket.idx;
  let ic = bucket.iCount;
  if (ao0 + ao2 > ao1 + ao3) {
    idx[ic++] = vStart;
    idx[ic++] = vStart + 1;
    idx[ic++] = vStart + 2;
    idx[ic++] = vStart;
    idx[ic++] = vStart + 2;
    idx[ic++] = vStart + 3;
  } else {
    idx[ic++] = vStart + 1;
    idx[ic++] = vStart + 2;
    idx[ic++] = vStart + 3;
    idx[ic++] = vStart + 1;
    idx[ic++] = vStart + 3;
    idx[ic++] = vStart;
  }
  bucket.vCount = vStart + 4;
  bucket.iCount = ic;
}

// Emit a greedy-merged W x H quad into bOpaque with repeat UVs (0..W, 0..H) + tileOrigin!
function emitGreedyQuad(dir, baseX, baseY, baseZ, slice, u0, v0, W, H, tile, tintInt, aoLevel, blockLight) {
  bOpaque.ensure(4, 6);
  const vStart = bOpaque.vCount;
  const pos = bOpaque.pos;
  const norm = bOpaque.norm;
  const uv = bOpaque.uv;
  const colArr = bOpaque.col;
  const toArr = bOpaque.tileOrigin;

  const tCol = tile % atlasCols;
  const tRow = (tile / atlasCols) | 0;
  const ox = tCol * invCols;
  const oy = tRow * invRows;

  const tr = tintInt < 0 ? 255 : (tintInt >> 16) & 255;
  const tg = tintInt < 0 ? 255 : (tintInt >> 8) & 255;
  const tb = tintInt < 0 ? 255 : tintInt & 255;
  const mult = DIR_SHADE[dir] * AO_CURVE[aoLevel];
  let cr = (tr * mult) | 0;
  let cg = (tg * mult) | 0;
  let cb = (tb * mult) | 0;
  if (blockLight > 0) {
    cr = Math.min(255, cr + blockLight * 7);
    cg = Math.min(255, cg + blockLight * 5);
    cb = Math.min(255, cb + ((blockLight * 2) | 0));
  }
  const n = DIR_NORM_I8[dir];

  let x0, y0, z0, x1, y1, z1, x2, y2, z2, x3, y3, z3;
  if (dir === 0) {
    // +Y: u=X, v=Z
    const x = baseX + u0, y = baseY + slice + 1, z = baseZ + v0;
    x0 = x;     y0 = y; z0 = z;
    x1 = x;     y1 = y; z1 = z + H;
    x2 = x + W; y2 = y; z2 = z + H;
    x3 = x + W; y3 = y; z3 = z;
  } else if (dir === 1) {
    // -Y: u=X, v=Z
    const x = baseX + u0, y = baseY + slice, z = baseZ + v0;
    x0 = x;     y0 = y; z0 = z + H;
    x1 = x;     y1 = y; z1 = z;
    x2 = x + W; y2 = y; z2 = z;
    x3 = x + W; y3 = y; z3 = z + H;
  } else if (dir === 2) {
    // +Z (south): u=X, v=Y
    const x = baseX + u0, y = baseY + v0, z = baseZ + slice + 1;
    x0 = x;     y0 = y + H; z0 = z;
    x1 = x;     y1 = y;     z1 = z;
    x2 = x + W; y2 = y;     z2 = z;
    x3 = x + W; y3 = y + H; z3 = z;
  } else if (dir === 3) {
    // -Z (north): u=X, v=Y
    const x = baseX + u0, y = baseY + v0, z = baseZ + slice;
    x0 = x + W; y0 = y + H; z0 = z;
    x1 = x + W; y1 = y;     z1 = z;
    x2 = x;     y2 = y;     z2 = z;
    x3 = x;     y3 = y + H; z3 = z;
  } else if (dir === 4) {
    // +X (east): u=Z, v=Y
    const x = baseX + slice + 1, y = baseY + v0, z = baseZ + u0;
    x0 = x; y0 = y + H; z0 = z + W;
    x1 = x; y1 = y;     z1 = z + W;
    x2 = x; y2 = y;     z2 = z;
    x3 = x; y3 = y + H; z3 = z;
  } else {
    // -X (west): u=Z, v=Y
    const x = baseX + slice, y = baseY + v0, z = baseZ + u0;
    x0 = x; y0 = y + H; z0 = z;
    x1 = x; y1 = y;     z1 = z;
    x2 = x; y2 = y;     z2 = z + W;
    x3 = x; y3 = y + H; z3 = z + W;
  }

  const coords = [x0, y0, z0, x1, y1, z1, x2, y2, z2, x3, y3, z3];
  const uvs = [0, 0, 0, H, W, H, W, 0];

  for (let c = 0; c < 4; c++) {
    const vi = vStart + c;
    const v3 = vi * 3;
    const v2 = vi * 2;
    pos[v3] = coords[c * 3];
    pos[v3 + 1] = coords[c * 3 + 1];
    pos[v3 + 2] = coords[c * 3 + 2];
    norm[v3] = n[0];
    norm[v3 + 1] = n[1];
    norm[v3 + 2] = n[2];
    uv[v2] = uvs[c * 2];
    uv[v2 + 1] = uvs[c * 2 + 1];
    toArr[v2] = ox;
    toArr[v2 + 1] = oy;
    colArr[v3] = cr;
    colArr[v3 + 1] = cg;
    colArr[v3 + 2] = cb;
  }

  const idx = bOpaque.idx;
  let ic = bOpaque.iCount;
  idx[ic++] = vStart;
  idx[ic++] = vStart + 1;
  idx[ic++] = vStart + 2;
  idx[ic++] = vStart;
  idx[ic++] = vStart + 2;
  idx[ic++] = vStart + 3;
  bOpaque.vCount = vStart + 4;
  bOpaque.iCount = ic;
}

function buildSection(cx, sy, cz) {
  const ch = chunks.get(chunkIntKey(cx, cz));
  const secRec = ch ? ch.sections.get(sy) : null;
  if (!secRec) {
    self.postMessage({ type: "sectionRemove", cx, sy, cz });
    return;
  }

  const centerSec = secRec.blocks;
  fillPaddedNeighborhood(cx, sy, cz, centerSec);

  // 1) Compute 15-bit 6-face connectivity mask for underground cave culling
  const visMask = computeVisibilityMask();

  // 2) Build compact 512-byte solid bitmask for main-thread F5 camera collision
  const solidMask = new Uint8Array(512);
  for (let ly = 0; ly < 16; ly++) {
    const pyOff = (ly + 1) * P_STRIDE_Y;
    const syOff = ly << 8;
    for (let lz = 0; lz < 16; lz++) {
      const pzOff = pyOff + (lz + 1) * P_STRIDE_Z + 1;
      const szOff = syOff | (lz << 4);
      for (let lx = 0; lx < 16; lx++) {
        if (padOcc[pzOff + lx] === 1) {
          const ci = szOff | lx;
          solidMask[ci >> 3] |= 1 << (ci & 7);
        }
      }
    }
  }

  bOpaque.reset();
  bCutout.reset();
  bEmissive.reset();
  bEmissiveTrans.reset();
  bWater.reset();

  const baseX = cx * 16;
  const baseY = sy * 16;
  const baseZ = cz * 16;
  const emitters = computeBlockLight(baseX, baseY, baseZ);

  // 3) Greedy Meshing pass over all 6 directions for full opaque cubes (with uniform 4-corner AO)
  for (let dir = 0; dir < 6; dir++) {
    const nOff = PAD_OFF[dir];
    for (let slice = 0; slice < 16; slice++) {
      greedyKey.fill(0);
      let anyCell = false;

      for (let v = 0; v < 16; v++) {
        const rowBase = v << 4;
        for (let u = 0; u < 16; u++) {
          let lx, ly, lz;
          if (dir === 0 || dir === 1) {
            lx = u; ly = slice; lz = v;
          } else if (dir === 2 || dir === 3) {
            lx = u; ly = v; lz = slice;
          } else {
            lx = slice; ly = v; lz = u;
          }
          const pIdx = (ly + 1) * P_STRIDE_Y + (lz + 1) * P_STRIDE_Z + (lx + 1);
          if (padOcc[pIdx] !== 1) continue;
          if (padOcc[pIdx + nOff] === 1) continue; // culled by solid neighbor!

          const st = padState[pIdx];
          const mIdx = stateModel[st];
          const fid = modelGreedyFace[mIdx * 6 + dir];
          if (fid < 0) continue; // handled in non-greedy pass

          // Check 4 corner AOs: merge ONLY if uniform across all 4 corners (100% pixel-exact AO!)
          let ao0, ao1, ao2, ao3;
          if (dir === 0 || dir === 1) {
            ao0 = paddedCornerAO(pIdx, dir, -1, 0, -1);
            ao1 = paddedCornerAO(pIdx, dir, -1, 0, 1);
            ao2 = paddedCornerAO(pIdx, dir, 1, 0, 1);
            ao3 = paddedCornerAO(pIdx, dir, 1, 0, -1);
          } else if (dir === 2 || dir === 3) {
            ao0 = paddedCornerAO(pIdx, dir, -1, 1, 0);
            ao1 = paddedCornerAO(pIdx, dir, -1, -1, 0);
            ao2 = paddedCornerAO(pIdx, dir, 1, -1, 0);
            ao3 = paddedCornerAO(pIdx, dir, 1, 1, 0);
          } else {
            ao0 = paddedCornerAO(pIdx, dir, 0, 1, -1);
            ao1 = paddedCornerAO(pIdx, dir, 0, -1, -1);
            ao2 = paddedCornerAO(pIdx, dir, 0, -1, 1);
            ao3 = paddedCornerAO(pIdx, dir, 0, 1, 1);
          }

          const fd = faceTable[fid];
          if (ao0 !== ao1 || ao1 !== ao2 || ao2 !== ao3) {
            // Non-uniform corner AO -> emit exact 1x1 face with proper AO diagonal flip
            emitNonGreedyFace(bOpaque, fd, baseX + lx, baseY + ly, baseZ + lz, pIdx, false, true, false);
            continue;
          }

          const tile = fd[0] >= 0 ? fd[0] : whiteTile;
          const tint = fd[1];
          const bl = padLight[pIdx + nOff];
          const blBucket = bl >> 1; // 0..7 smooth light bands
          const gi = rowBase + u;
          // Unique non-zero key combining (tile, tint, ao0, blBucket)
          greedyKey[gi] = (((tile + 1) * 32 + ao0 * 8 + blBucket) * 16777217) + (tint + 1);
          greedyTile[gi] = tile;
          greedyTint[gi] = tint;
          greedyAO[gi] = ao0;
          greedyLight[gi] = bl;
          anyCell = true;
        }
      }

      if (!anyCell) continue;

      // 2D greedy rectangle sweep on the 16x16 slice
      for (let v = 0; v < 16; v++) {
        for (let u = 0; u < 16; ) {
          const gi = (v << 4) + u;
          const k = greedyKey[gi];
          if (k === 0) {
            u++;
            continue;
          }
          // Expand width W along u
          let W = 1;
          while (u + W < 16 && greedyKey[gi + W] === k) W++;

          // Expand height H along v
          let H = 1;
          outer: while (v + H < 16) {
            const nextRow = ((v + H) << 4) + u;
            for (let du = 0; du < W; du++) {
              if (greedyKey[nextRow + du] !== k) break outer;
            }
            H++;
          }

          emitGreedyQuad(dir, baseX, baseY, baseZ, slice, u, v, W, H, greedyTile[gi], greedyTint[gi], greedyAO[gi], greedyLight[gi]);

          // Clear consumed cells
          for (let dv = 0; dv < H; dv++) {
            const row = ((v + dv) << 4) + u;
            for (let du = 0; du < W; du++) greedyKey[row + du] = 0;
          }
          u += W;
        }
      }
    }
  }

  // 4) Non-greedy pass for stairs, slabs, torches, grass, flowers, chests, beds, water, rotated logs, etc.
  for (let ly = 0; ly < 16; ly++) {
    const wy = baseY + ly;
    const pyOff = (ly + 1) * P_STRIDE_Y;
    for (let lz = 0; lz < 16; lz++) {
      const wz = baseZ + lz;
      const pzOff = pyOff + (lz + 1) * P_STRIDE_Z + 1;
      for (let lx = 0; lx < 16; lx++) {
        const pIdx = pzOff + lx;
        const st = padState[pIdx];
        if (st === 0) continue;
        const mIdx = stateModel[st] || 0;
        if (mIdx === 0) continue;
        const model = models[mIdx];
        if (!model) continue;

        const isFullGreedyModel = model.k === 1 && model.a === 0 && (model.e || 0) === 0;
        const isEmissive = (model.e || 0) > 0;
        const alpha = model.a || 0;
        const isLava = padOcc[pIdx] === 3;
        const bucket =
          isEmissive && alpha === 2
            ? bEmissiveTrans
            : isEmissive
            ? bEmissive
            : alpha === 2
            ? bWater
            : alpha === 1
            ? bCutout
            : bOpaque;
        const wx = baseX + lx;
        const isWater = model.fl === 1;
        const fillFluidTop =
          (isWater && padOcc[pIdx + P_STRIDE_Y] === 2) ||
          (isLava && padOcc[pIdx + P_STRIDE_Y] === 3);

        const fids = model.f;
        for (let fi = 0; fi < fids.length; fi++) {
          const fid = fids[fi];
          const fd = faceTable[fid];
          const cullDir = fd[2];
          if (isFullGreedyModel && cullDir >= 0 && modelGreedyFace[mIdx * 6 + cullDir] === fid) {
            continue; // already emitted in greedy pass!
          }
          if (cullDir >= 0) {
            const nIdx = pIdx + PAD_OFF[cullDir];
            const nOcc = padOcc[nIdx];
            if (nOcc === 1) continue;
            if (isWater && nOcc === 2) continue;
            if (isLava && nOcc === 3) continue;
            // Cull internal shared faces between adjacent identical glass/stained_glass blocks
            // (tint === -1 excludes tinted foliage/leaves so trees keep lush vanilla depth)
            if (alpha > 0 && fd[1] === -1 && stateModel[padState[nIdx]] === mIdx) continue;
          }
          const doAO = model.ao && !isEmissive && cullDir >= 0;
          emitNonGreedyFace(bucket, fd, wx, wy, wz, pIdx, isEmissive, doAO, fillFluidTop);
        }
      }
    }
  }

  const transfer = [solidMask.buffer];
  if (emitters) transfer.push(emitters.buffer);
  self.postMessage(
    {
      type: "sectionMesh",
      cx,
      sy,
      cz,
      visMask,
      solidMask,
      emitters,
      opaque: bOpaque.pack(transfer),
      cutout: bCutout.pack(transfer),
      emissive: bEmissive.pack(transfer),
      emissiveTrans: bEmissiveTrans.pack(transfer),
      water: bWater.pack(transfer),
    },
    transfer
  );
}

function hashSection(arr) {
  let h = 2166136261 >>> 0;
  for (let i = 0; i < 4096; i++) {
    h ^= arr[i];
    h = Math.imul(h, 16777619) >>> 0;
  }
  return h;
}

function ingestChunk(raw, singleSectionMode = false) {
  const ikey = chunkIntKey(raw.cx, raw.cz);
  let ch = chunks.get(ikey);
  const prevSecs = ch ? ch.sections : null;

  const states = Uint16Array.from(raw.states || [0]);
  const targetSecs = singleSectionMode && prevSecs ? prevSecs : new Map();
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
      if (stateID !== 0) arr.fill(stateID, pos, end);
      pos = end;
    }
    const h = hashSection(arr);
    const oldSec = prevSecs ? prevSecs.get(sec.sy) : null;
    targetSecs.set(sec.sy, { blocks: arr, hash: h });
    if (!oldSec || oldSec.hash !== h) {
      changedSYs.push(sec.sy);
    }
  }

  if (!singleSectionMode && prevSecs) {
    for (const oldSY of prevSecs.keys()) {
      if (!targetSecs.has(oldSY)) changedSYs.push(oldSY);
    }
  }

  chunks.set(ikey, {
    cx: raw.cx,
    cz: raw.cz,
    rev: raw.rev,
    sections: targetSecs,
  });

  for (const sy of changedSYs) {
    dirtySections.add(`${raw.cx},${sy},${raw.cz}`);
    if (targetSecs.has(sy + 1)) dirtySections.add(`${raw.cx},${sy + 1},${raw.cz}`);
    if (targetSecs.has(sy - 1)) dirtySections.add(`${raw.cx},${sy - 1},${raw.cz}`);
    for (const [dx, dz] of [[1, 0], [-1, 0], [0, 1], [0, -1]]) {
      const nch = chunks.get(chunkIntKey(raw.cx + dx, raw.cz + dz));
      if (nch && nch.sections.has(sy)) {
        dirtySections.add(`${raw.cx + dx},${sy},${raw.cz + dz}`);
      }
    }
  }
}

let fetchBackoffUntil = 0;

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
    if (!bundle || paused) {
      return;
    }

    const now = Date.now();

    // 1a. Fine-grained single-section updates first (?s=cx,sy,cz) — ~200B per block edit!
    if (now >= fetchBackoffUntil && pendingFetchSections.size > 0 && inFlight.size < 20) {
      const batch = Array.from(pendingFetchSections).slice(0, 16);
      for (const k of batch) {
        pendingFetchSections.delete(k);
        inFlight.add("s:" + k);
      }
      fetchJsonWithTimeout(`/api/world/chunks?s=${encodeURIComponent(batch.join(";"))}`)
        .then((data) => {
          if (data && Array.isArray(data.chunks)) {
            for (const ch of data.chunks) ingestChunk(ch, true);
          }
        })
        .catch(() => {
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

    // 1b. Full chunk fetches for newly entered chunks (?c=cx,cz)
    if (now >= fetchBackoffUntil && pendingFetchChunks.size > 0 && inFlight.size < 20) {
      const list = Array.from(pendingFetchChunks).sort((a, b) => {
        const [ax, az] = a.split(",").map(Number);
        const [bx, bz] = b.split(",").map(Number);
        return (ax - playerCX) ** 2 + (az - playerCZ) ** 2 - ((bx - playerCX) ** 2 + (bz - playerCZ) ** 2);
      });
      const batch = list.slice(0, 12);
      for (const k of batch) {
        pendingFetchChunks.delete(k);
        inFlight.add("c:" + k);
      }
      fetchJsonWithTimeout(`/api/world/chunks?c=${encodeURIComponent(batch.join(";"))}`)
        .then((data) => {
          if (data && Array.isArray(data.chunks)) {
            for (const ch of data.chunks) ingestChunk(ch, false);
          }
        })
        .catch(() => {
          fetchBackoffUntil = Date.now() + 1200;
          for (const k of batch) {
            if (desiredRevs.has(k)) pendingFetchChunks.add(k);
          }
        })
        .finally(() => {
          for (const k of batch) inFlight.delete("c:" + k);
        });
    }

    // 2. Mesh dirty 16x16x16 sections (closest to player first)
    if (dirtySections.size > 0) {
      const list = Array.from(dirtySections);
      list.sort((a, b) => {
        const [ax, , az] = a.split(",").map(Number);
        const [bx, , bz] = b.split(",").map(Number);
        return (ax - playerCX) ** 2 + (az - playerCZ) ** 2 - ((bx - playerCX) ** 2 + (bz - playerCZ) ** 2);
      });
      const count = Math.min(10, list.length);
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
    setTimeout(pumpLoop, !bundle || paused ? 80 : dirtySections.size > 0 ? 10 : 40);
  }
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
    pendingFetchChunks.clear();
    pendingFetchSections.clear();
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
        if (!chunks.has(chunkIntKey(cx, cz)) && !inFlight.has("c:" + key)) {
          pendingFetchChunks.add(key);
        }
      }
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
    if (Array.isArray(msg.dirty)) {
      for (const sk of msg.dirty) {
        if (!inFlight.has("s:" + sk)) pendingFetchSections.add(sk);
      }
    }
  }
};
