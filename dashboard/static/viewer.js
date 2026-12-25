import * as THREE from "/vendor/three.module.min.js";

const ATLAS_COLS = 16;
const ATLAS_ROWS = 30;
const WHITE_TILE = 479; // unused bottom-right slot in 16x30 atlas, filled with #fff
const UV_EPS = 0.0005;

// 6 faces with verified CCW outward winding and upright V (flipY = false: v0=top, v1=bottom)
const FACES = [
  {
    name: "top",
    dir: [0, 1, 0],
    shade: 1.0,
    corners: [
      [0, 1, 0, 0, 0],
      [0, 1, 1, 0, 1],
      [1, 1, 1, 1, 1],
      [1, 1, 0, 1, 0],
    ],
  },
  {
    name: "bottom",
    dir: [0, -1, 0],
    shade: 0.56,
    corners: [
      [0, 0, 1, 0, 0],
      [0, 0, 0, 0, 1],
      [1, 0, 0, 1, 1],
      [1, 0, 1, 1, 0],
    ],
  },
  {
    name: "south",
    dir: [0, 0, 1],
    shade: 0.86,
    corners: [
      [0, 1, 1, 0, 0],
      [0, 0, 1, 0, 1],
      [1, 0, 1, 1, 1],
      [1, 1, 1, 1, 0],
    ],
  },
  {
    name: "north",
    dir: [0, 0, -1],
    shade: 0.86,
    corners: [
      [1, 1, 0, 0, 0],
      [1, 0, 0, 0, 1],
      [0, 0, 0, 1, 1],
      [0, 1, 0, 1, 0],
    ],
  },
  {
    name: "east",
    dir: [1, 0, 0],
    shade: 0.74,
    corners: [
      [1, 1, 1, 0, 0],
      [1, 0, 1, 0, 1],
      [1, 0, 0, 1, 1],
      [1, 1, 0, 1, 0],
    ],
  },
  {
    name: "west",
    dir: [0 - 1, 0, 0],
    shade: 0.74,
    corners: [
      [0, 1, 0, 0, 0],
      [0, 0, 0, 0, 1],
      [0, 0, 1, 1, 1],
      [0, 1, 1, 1, 0],
    ],
  },
];

function parseHexColor(hex) {
  if (!hex || hex.length < 7) return [1, 1, 1];
  const n = parseInt(hex.slice(1, 7), 16);
  if (Number.isNaN(n)) return [1, 1, 1];
  return [((n >> 16) & 255) / 255, ((n >> 8) & 255) / 255, (n & 255) / 255];
}

function tileUV(tileIdx) {
  const idx = tileIdx >= 0 && tileIdx < ATLAS_COLS * ATLAS_ROWS ? tileIdx : WHITE_TILE;
  const col = idx % ATLAS_COLS;
  const row = Math.floor(idx / ATLAS_COLS);
  const u0 = col / ATLAS_COLS + UV_EPS;
  const u1 = (col + 1) / ATLAS_COLS - UV_EPS;
  const v0 = row / ATLAS_ROWS + UV_EPS;
  const v1 = (row + 1) / ATLAS_ROWS - UV_EPS;
  return [u0, v0, u1, v1];
}

function skyForDimension(dim, dayTime) {
  if (dim === "the_nether") {
    return { sky: 0x3a1414, fog: 0x3a1414, fogDensity: 0.018, light: 0.85 };
  }
  if (dim === "the_end") {
    return { sky: 0x161022, fog: 0x161022, fogDensity: 0.012, light: 0.85 };
  }
  const t = ((dayTime % 24000) + 24000) % 24000;
  // Day: 0..12000, Sunset: 12000..13500, Night: 13500..22500, Dawn: 22500..24000
  let dayFactor = 1.0;
  let warm = 0.0;
  if (t >= 12000 && t < 13500) {
    const k = (t - 12000) / 1500;
    dayFactor = 1 - k * 0.85;
    warm = Math.sin(k * Math.PI);
  } else if (t >= 13500 && t < 22500) {
    dayFactor = 0.15;
  } else if (t >= 22500) {
    const k = (t - 22500) / 1500;
    dayFactor = 0.15 + k * 0.85;
    warm = Math.sin(k * Math.PI);
  }
  const r = Math.round((18 + 114 * dayFactor + 95 * warm));
  const g = Math.round((24 + 162 * dayFactor + 35 * warm));
  const b = Math.round((46 + 205 * dayFactor - 25 * warm));
  const hex =
    (Math.min(255, Math.max(0, r)) << 16) |
    (Math.min(255, Math.max(0, g)) << 8) |
    Math.min(255, Math.max(0, b));
  return { sky: hex, fog: hex, fogDensity: 0.011, light: 0.35 + 0.65 * dayFactor };
}

function makeNameTag(text, bg = "rgba(12,14,18,0.75)", fg = "#ffffff") {
  const canvas = document.createElement("canvas");
  canvas.width = 256;
  canvas.height = 64;
  const ctx = canvas.getContext("2d");
  ctx.font = "bold 28px monospace";
  const w = Math.min(240, ctx.measureText(text).width + 24);
  ctx.fillStyle = bg;
  ctx.fillRect((256 - w) / 2, 12, w, 40);
  ctx.fillStyle = fg;
  ctx.textAlign = "center";
  ctx.textBaseline = "middle";
  ctx.fillText(text, 128, 32);
  const tex = new THREE.CanvasTexture(canvas);
  tex.colorSpace = THREE.SRGBColorSpace;
  const mat = new THREE.SpriteMaterial({ map: tex, transparent: true, depthTest: false });
  const sprite = new THREE.Sprite(mat);
  sprite.scale.set(1.8, 0.45, 1);
  return sprite;
}

function createHumanoidMesh(bodyColor, headColor, label) {
  const group = new THREE.Group();
  const bodyMat = new THREE.MeshBasicMaterial({ color: bodyColor });
  const headMat = new THREE.MeshBasicMaterial({ color: headColor });
  const legMat = new THREE.MeshBasicMaterial({ color: 0x2a2f3a });

  const legs = new THREE.Mesh(new THREE.BoxGeometry(0.5, 0.72, 0.28), legMat);
  legs.position.y = 0.36;
  group.add(legs);

  const torso = new THREE.Mesh(new THREE.BoxGeometry(0.56, 0.68, 0.3), bodyMat);
  torso.position.y = 1.06;
  group.add(torso);

  const head = new THREE.Mesh(new THREE.BoxGeometry(0.48, 0.48, 0.48), headMat);
  head.position.y = 1.64;
  group.add(head);

  if (label) {
    const tag = makeNameTag(label);
    tag.position.y = 2.25;
    group.add(tag);
  }
  return group;
}

export class MooWebGLViewer {
  constructor(container, opts = {}) {
    this.container = container;
    this.onHud = opts.onHud || (() => {});
    this.mode = "pov"; // "pov" | "third" | "free"
    this.paused = false;

    // Chunk storage
    this.chunkData = new Map();   // key -> { cx, cz, rev, minY, palette, sections: Map<sy, Uint16Array> }
    this.chunkMeshes = new Map(); // key -> { group, opaqueMesh, waterMesh }
    this.pendingChunks = new Set();
    this.fetchingChunks = new Set();
    this.desiredRevs = new Map();
    this.lastDim = "";

    // Pose interpolation state
    this.targetPose = { x: 0, y: 70, z: 0, yaw: 0, pitch: 0, ready: false };
    this.curPose = { x: 0, y: 70, z: 0, yaw: 0, pitch: 0 };
    this.worldMeta = { dim: "overworld", dayTime: 6000, hp: 20, food: 20, online: false };

    // Third-person orbit & Free-cam state
    this.orbitYaw = 0;
    this.orbitPitch = 22;
    this.orbitDist = 7.5;
    this.freePos = new THREE.Vector3(0, 75, 0);
    this.freeYaw = 0;
    this.freePitch = 15;
    this.keys = new Set();
    this.dragging = false;
    this.lastMouse = { x: 0, y: 0 };

    // Entity meshes
    this.entityMeshes = new Map(); // id -> { group, target: {x,y,z,yaw} }

    // FPS counter
    this.fpsFrames = 0;
    this.fpsLast = performance.now();
    this.fpsValue = 60;

    this._initThree();
    this._bindInput();
    this._loadAtlas().then(() => {
      this._connectSSE();
      this._startChunkPump();
      this._animate();
    });
  }

  _initThree() {
    this.scene = new THREE.Scene();
    this.scene.background = new THREE.Color(0x84b8eb);
    this.scene.fog = new THREE.FogExp2(0x84b8eb, 0.011);

    const w = Math.max(1, this.container.clientWidth);
    const h = Math.max(1, this.container.clientHeight);
    this.camera = new THREE.PerspectiveCamera(74, w / h, 0.1, 220);

    this.renderer = new THREE.WebGLRenderer({
      antialias: false,
      powerPreference: "high-performance",
    });
    this.renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, 2));
    this.renderer.setSize(w, h);
    this.renderer.outputColorSpace = THREE.SRGBColorSpace;
    this.container.appendChild(this.renderer.domElement);

    // Moo character avatar (shown in 3rd-person & free-cam)
    this.mooAvatar = createHumanoidMesh(0x3a8f3a, 0xe8c39e, "moo");
    this.mooAvatar.visible = false;
    this.scene.add(this.mooAvatar);

    // Resize observer
    this._ro = new ResizeObserver(() => {
      const cw = Math.max(1, this.container.clientWidth);
      const ch = Math.max(1, this.container.clientHeight);
      this.camera.aspect = cw / ch;
      this.camera.updateProjectionMatrix();
      this.renderer.setSize(cw, ch);
    });
    this._ro.observe(this.container);
  }

  async _loadAtlas() {
    const img = new Image();
    img.crossOrigin = "anonymous";
    img.src = "/mc/atlas.png";
    await new Promise((resolve, reject) => {
      img.onload = resolve;
      img.onerror = reject;
    });

    const canvas = document.createElement("canvas");
    canvas.width = img.width || 256;
    canvas.height = img.height || 480;
    const ctx = canvas.getContext("2d");
    ctx.drawImage(img, 0, 0);
    // Paint tile 479 (bottom-right empty slot) solid white for untextured/solid-color blocks
    const col = WHITE_TILE % ATLAS_COLS;
    const row = Math.floor(WHITE_TILE / ATLAS_COLS);
    ctx.fillStyle = "#ffffff";
    ctx.fillRect(col * 16, row * 16, 16, 16);

    const tex = new THREE.CanvasTexture(canvas);
    tex.magFilter = THREE.NearestFilter;
    tex.minFilter = THREE.NearestFilter;
    tex.generateMipmaps = false;
    tex.colorSpace = THREE.SRGBColorSpace;
    tex.flipY = false;
    tex.needsUpdate = true;

    this.opaqueMat = new THREE.MeshBasicMaterial({
      map: tex,
      vertexColors: true,
      alphaTest: 0.45,
      side: THREE.FrontSide,
    });
    this.cutoutMat = new THREE.MeshBasicMaterial({
      map: tex,
      vertexColors: true,
      alphaTest: 0.45,
      side: THREE.DoubleSide,
    });
    this.waterMat = new THREE.MeshBasicMaterial({
      map: tex,
      vertexColors: true,
      transparent: true,
      opacity: 0.72,
      depthWrite: false,
      side: THREE.DoubleSide,
    });
  }

  _bindInput() {
    const dom = this.renderer.domElement;
    dom.addEventListener("pointerdown", (e) => {
      if (this.mode === "pov") return;
      this.dragging = true;
      this.lastMouse = { x: e.clientX, y: e.clientY };
      dom.setPointerCapture(e.pointerId);
    });
    dom.addEventListener("pointermove", (e) => {
      if (!this.dragging) return;
      const dx = e.clientX - this.lastMouse.x;
      const dy = e.clientY - this.lastMouse.y;
      this.lastMouse = { x: e.clientX, y: e.clientY };
      if (this.mode === "third") {
        this.orbitYaw += dx * 0.45;
        this.orbitPitch = Math.max(-75, Math.min(82, this.orbitPitch + dy * 0.35));
      } else if (this.mode === "free") {
        this.freeYaw += dx * 0.35;
        this.freePitch = Math.max(-85, Math.min(85, this.freePitch + dy * 0.35));
      }
    });
    const endDrag = () => {
      this.dragging = false;
    };
    dom.addEventListener("pointerup", endDrag);
    dom.addEventListener("pointercancel", endDrag);
    dom.addEventListener(
      "wheel",
      (e) => {
        if (this.mode === "third") {
          e.preventDefault();
          this.orbitDist = Math.max(2.5, Math.min(32, this.orbitDist + e.deltaY * 0.01));
        }
      },
      { passive: false }
    );

    window.addEventListener("keydown", (e) => {
      if (this.mode !== "free") return;
      if (e.target && (e.target.tagName === "INPUT" || e.target.tagName === "TEXTAREA")) return;
      this.keys.add(e.code);
    });
    window.addEventListener("keyup", (e) => {
      this.keys.delete(e.code);
    });
  }

  setMode(mode) {
    this.mode = mode;
    if (mode === "third") {
      this.orbitYaw = this.curPose.yaw + 180;
      this.orbitPitch = 22;
    } else if (mode === "free") {
      this.freePos.set(this.curPose.x, this.curPose.y + 4, this.curPose.z);
      this.freeYaw = this.curPose.yaw;
      this.freePitch = Math.max(-60, Math.min(60, this.curPose.pitch));
    }
    this.mooAvatar.visible = mode !== "pov";
  }

  setPaused(p) {
    this.paused = p;
  }

  _connectSSE() {
    if (this._es) {
      this._es.close();
      this._es = null;
    }
    const es = new EventSource("/api/world/stream");
    this._es = es;
    es.onmessage = (ev) => {
      try {
        const s = JSON.parse(ev.data);
        this._onWorldState(s);
      } catch (_) {}
    };
    es.onerror = () => {
      // EventSource reconnects automatically
    };
  }

  _onWorldState(s) {
    if (!s) return;
    this.worldMeta.dim = s.dim || "overworld";
    this.worldMeta.dayTime = s.dayTime || 0;
    this.worldMeta.hp = s.hp ?? 20;
    this.worldMeta.food = s.food ?? 20;
    this.worldMeta.online = !!s.online;

    // Dimension change -> flush all cached chunks
    if (this.lastDim && this.lastDim !== this.worldMeta.dim) {
      this._clearAllChunks();
    }
    this.lastDim = this.worldMeta.dim;

    // Update target pose
    const first = !this.targetPose.ready;
    this.targetPose.x = s.x;
    this.targetPose.y = s.y;
    this.targetPose.z = s.z;
    this.targetPose.yaw = s.yaw;
    this.targetPose.pitch = s.pitch;
    this.targetPose.ready = true;
    if (first) {
      Object.assign(this.curPose, this.targetPose);
      this.freePos.set(s.x, s.y + 4, s.z);
    }

    // Update entities
    const seenIds = new Set();
    for (const e of s.entities || []) {
      seenIds.add(e.id);
      let rec = this.entityMeshes.get(e.id);
      if (!rec) {
        const isPlayer = e.t === "player";
        const bodyCol = isPlayer ? 0x38bdf8 : 0xe5e7eb;
        const headCol = isPlayer ? 0xf5d0a9 : 0xcbd5e1;
        const label = e.name || (isPlayer ? "Player" : e.t);
        const group = createHumanoidMesh(bodyCol, headCol, label);
        group.position.set(e.x, e.y, e.z);
        this.scene.add(group);
        rec = { group, target: { x: e.x, y: e.y, z: e.z, yaw: e.yaw } };
        this.entityMeshes.set(e.id, rec);
      } else {
        rec.target.x = e.x;
        rec.target.y = e.y;
        rec.target.z = e.z;
        rec.target.yaw = e.yaw;
      }
    }
    for (const [id, rec] of this.entityMeshes.entries()) {
      if (!seenIds.has(id)) {
        this.scene.remove(rec.group);
        this.entityMeshes.delete(id);
      }
    }

    // Diff desired chunks
    const desired = s.chunks || {};
    this.desiredRevs.clear();
    for (const [key, rev] of Object.entries(desired)) {
      this.desiredRevs.set(key, rev);
      const existing = this.chunkData.get(key);
      if (!existing || existing.rev !== rev) {
        if (!this.fetchingChunks.has(key)) {
          this.pendingChunks.add(key);
        }
      }
    }

    // Unload far chunks no longer in desired set
    for (const key of Array.from(this.chunkData.keys())) {
      if (!this.desiredRevs.has(key)) {
        this._removeChunk(key);
      }
    }
  }

  _clearAllChunks() {
    for (const key of Array.from(this.chunkData.keys())) {
      this._removeChunk(key);
    }
    this.pendingChunks.clear();
    this.fetchingChunks.clear();
  }

  _removeChunk(key) {
    this.chunkData.delete(key);
    const meshRec = this.chunkMeshes.get(key);
    if (meshRec) {
      this.scene.remove(meshRec.group);
      meshRec.group.traverse((obj) => {
        if (obj.geometry) obj.geometry.dispose();
      });
      this.chunkMeshes.delete(key);
    }
  }

  _startChunkPump() {
    const pump = async () => {
      if (!this.paused && !document.hidden && this.pendingChunks.size > 0 && this.fetchingChunks.size < 24) {
        // Prioritize chunks closest to Moo
        const pcx = Math.floor(this.targetPose.x) >> 4;
        const pcz = Math.floor(this.targetPose.z) >> 4;
        const list = Array.from(this.pendingChunks).sort((a, b) => {
          const [ax, az] = a.split(",").map(Number);
          const [bx, bz] = b.split(",").map(Number);
          const da = (ax - pcx) ** 2 + (az - pcz) ** 2;
          const db = (bx - pcx) ** 2 + (bz - pcz) ** 2;
          return da - db;
        });
        const batch = list.slice(0, 12);
        for (const k of batch) {
          this.pendingChunks.delete(k);
          this.fetchingChunks.add(k);
        }
        try {
          const res = await fetch(`/api/world/chunks?c=${encodeURIComponent(batch.join(";"))}`);
          if (res.ok) {
            const data = await res.json();
            const updatedKeys = [];
            for (const ch of data.chunks || []) {
              const key = `${ch.cx},${ch.cz}`;
              this._ingestChunk(key, ch);
              updatedKeys.push(key);
            }
            for (const key of updatedKeys) {
              this._rebuildChunkMesh(key);
            }
          }
        } catch (_) {
          // Re-queue on transient error
          for (const k of batch) {
            if (this.desiredRevs.has(k)) this.pendingChunks.add(k);
          }
        } finally {
          for (const k of batch) {
            this.fetchingChunks.delete(k);
          }
        }
      }
      setTimeout(pump, 60);
    };
    pump();
  }

  _ingestChunk(key, raw) {
    const sections = new Map();
    for (const sec of raw.sections || []) {
      const arr = new Uint16Array(4096);
      const rle = sec.rle || [];
      let pos = 0;
      for (let i = 0; i < rle.length; i += 2) {
        const val = rle[i];
        const cnt = rle[i + 1];
        const end = Math.min(4096, pos + cnt);
        if (val !== 0) {
          arr.fill(val, pos, end);
        }
        pos = end;
      }
      sections.set(sec.sy, arr);
    }
    this.chunkData.set(key, {
      cx: raw.cx,
      cz: raw.cz,
      rev: raw.rev,
      minY: raw.minY,
      palette: raw.palette || [],
      sections,
    });
  }

  _getBlockVisual(cx, cz, lx, wy, lz) {
    let ch;
    if (lx >= 0 && lx < 16 && lz >= 0 && lz < 16) {
      ch = this.chunkData.get(`${cx},${cz}`);
    } else {
      const ncx = cx + (lx < 0 ? -1 : lx > 15 ? 1 : 0);
      const ncz = cz + (lz < 0 ? -1 : lz > 15 ? 1 : 0);
      ch = this.chunkData.get(`${ncx},${ncz}`);
      lx = (lx + 16) & 15;
      lz = (lz + 16) & 15;
    }
    if (!ch) return null;
    const sy = wy >> 4;
    const sec = ch.sections.get(sy);
    if (!sec) return null;
    const palIdx = sec[((wy & 15) << 8) | (lz << 4) | lx];
    if (palIdx === 0) return null;
    return ch.palette[palIdx] || null;
  }

  _rebuildChunkMesh(key) {
    const ch = this.chunkData.get(key);
    if (!ch || !this.opaqueMat) return;

    const buckets = {
      opaque: { pos: [], uv: [], col: [], idx: [] },
      cutout: { pos: [], uv: [], col: [], idx: [] },
      water: { pos: [], uv: [], col: [], idx: [] },
    };

    const baseX = ch.cx * 16;
    const baseZ = ch.cz * 16;

    for (const [sy, sec] of ch.sections.entries()) {
      const baseY = sy * 16;
      for (let ly = 0; ly < 16; ly++) {
        const wy = baseY + ly;
        const yOff = ly << 8;
        for (let lz = 0; lz < 16; lz++) {
          const zOff = yOff | (lz << 4);
          for (let lx = 0; lx < 16; lx++) {
            const palIdx = sec[zOff | lx];
            if (palIdx === 0) continue;
            const vis = ch.palette[palIdx];
            if (!vis) continue;

            const alpha = vis.a || 0; // 0=opaque, 1=cutout, 2=water
            const bucket = alpha === 2 ? buckets.water : alpha === 1 ? buckets.cutout : buckets.opaque;
            const wx = baseX + lx;
            const wz = baseZ + lz;

            for (let f = 0; f < 6; f++) {
              const face = FACES[f];
              const nx = lx + face.dir[0];
              const ny = wy + face.dir[1];
              const nz = lz + face.dir[2];

              const nvis = this._getBlockVisual(ch.cx, ch.cz, nx, ny, nz);
              if (nvis) {
                const nAlpha = nvis.a || 0;
                if (alpha === 0 && nAlpha === 0) continue; // opaque hides opaque
                if (alpha === 2 && (nAlpha === 2 || nAlpha === 0)) continue; // water hides water & behind opaque
                if (alpha === 1 && nAlpha === 0) continue; // cutout hidden behind solid
              }

              const tile = f === 0 ? vis.t : f === 1 ? vis.b : vis.s;
              const [u0, v0, u1, v1] = tileUV(tile);

              let tint = [1, 1, 1];
              if (f === 0 && vis.tt) {
                tint = parseHexColor(vis.tt);
              } else if (vis.c) {
                tint = parseHexColor(vis.c);
              }
              const r = tint[0] * face.shade;
              const g = tint[1] * face.shade;
              const b = tint[2] * face.shade;

              const vStart = bucket.pos.length / 3;
              for (let c = 0; c < 4; c++) {
                const cn = face.corners[c];
                bucket.pos.push(wx + cn[0], wy + cn[1], wz + cn[2]);
                bucket.uv.push(cn[3] === 0 ? u0 : u1, cn[4] === 0 ? v0 : v1);
                bucket.col.push(r, g, b);
              }
              bucket.idx.push(vStart, vStart + 1, vStart + 2, vStart, vStart + 2, vStart + 3);
            }
          }
        }
      }
    }

    // Replace existing chunk group
    const prev = this.chunkMeshes.get(key);
    if (prev) {
      this.scene.remove(prev.group);
      prev.group.traverse((obj) => {
        if (obj.geometry) obj.geometry.dispose();
      });
    }

    const group = new THREE.Group();
    const buildMesh = (b, mat) => {
      if (b.idx.length === 0) return null;
      const geo = new THREE.BufferGeometry();
      geo.setAttribute("position", new THREE.Float32BufferAttribute(b.pos, 3));
      geo.setAttribute("uv", new THREE.Float32BufferAttribute(b.uv, 2));
      geo.setAttribute("color", new THREE.Float32BufferAttribute(b.col, 3));
      geo.setIndex(b.idx);
      const mesh = new THREE.Mesh(geo, mat);
      mesh.frustumCulled = true;
      return mesh;
    };

    const mOpaque = buildMesh(buckets.opaque, this.opaqueMat);
    const mCutout = buildMesh(buckets.cutout, this.cutoutMat);
    const mWater = buildMesh(buckets.water, this.waterMat);
    if (mOpaque) group.add(mOpaque);
    if (mCutout) group.add(mCutout);
    if (mWater) {
      mWater.renderOrder = 2;
      group.add(mWater);
    }

    this.scene.add(group);
    this.chunkMeshes.set(key, { group });
  }

  _updateCamera(dt) {
    // Smooth 60Hz interpolation of Moo's pose
    const alpha = Math.min(1, dt * 12);
    if (this.targetPose.ready) {
      const distSq =
        (this.targetPose.x - this.curPose.x) ** 2 +
        (this.targetPose.y - this.curPose.y) ** 2 +
        (this.targetPose.z - this.curPose.z) ** 2;
      if (distSq > 64) {
        // Teleport snap
        Object.assign(this.curPose, this.targetPose);
      } else {
        this.curPose.x += (this.targetPose.x - this.curPose.x) * alpha;
        this.curPose.y += (this.targetPose.y - this.curPose.y) * alpha;
        this.curPose.z += (this.targetPose.z - this.curPose.z) * alpha;
        let dyaw = ((this.targetPose.yaw - this.curPose.yaw + 540) % 360) - 180;
        this.curPose.yaw += dyaw * alpha;
        this.curPose.pitch += (this.targetPose.pitch - this.curPose.pitch) * alpha;
      }
    }

    // Update Moo avatar
    this.mooAvatar.position.set(this.curPose.x, this.curPose.y, this.curPose.z);
    this.mooAvatar.rotation.y = (-this.curPose.yaw * Math.PI) / 180;

    // Update entities smoothly
    for (const rec of this.entityMeshes.values()) {
      const g = rec.group;
      const t = rec.target;
      g.position.x += (t.x - g.position.x) * alpha;
      g.position.y += (t.y - g.position.y) * alpha;
      g.position.z += (t.z - g.position.z) * alpha;
      g.rotation.y = (-t.yaw * Math.PI) / 180;
    }

    if (this.mode === "pov") {
      const yr = (this.curPose.yaw * Math.PI) / 180;
      const pr = (this.curPose.pitch * Math.PI) / 180;
      const fx = -Math.sin(yr) * Math.cos(pr);
      const fy = -Math.sin(pr);
      const fz = Math.cos(yr) * Math.cos(pr);
      const ex = this.curPose.x;
      const ey = this.curPose.y + 1.62;
      const ez = this.curPose.z;
      this.camera.position.set(ex, ey, ez);
      this.camera.lookAt(ex + fx, ey + fy, ez + fz);
    } else if (this.mode === "third") {
      const yr = (this.orbitYaw * Math.PI) / 180;
      const pr = (this.orbitPitch * Math.PI) / 180;
      const cx = this.curPose.x;
      const cy = this.curPose.y + 1.4;
      const cz = this.curPose.z;
      const ox = Math.sin(yr) * Math.cos(pr) * this.orbitDist;
      const oy = Math.sin(pr) * this.orbitDist;
      const oz = -Math.cos(yr) * Math.cos(pr) * this.orbitDist;
      this.camera.position.set(cx + ox, cy + oy, cz + oz);
      this.camera.lookAt(cx, cy, cz);
    } else if (this.mode === "free") {
      const yr = (this.freeYaw * Math.PI) / 180;
      const pr = (this.freePitch * Math.PI) / 180;
      const fx = -Math.sin(yr) * Math.cos(pr);
      const fy = -Math.sin(pr);
      const fz = Math.cos(yr) * Math.cos(pr);
      const rx = -Math.cos(yr);
      const rz = -Math.sin(yr);
      const speed = (this.keys.has("ShiftLeft") || this.keys.has("ShiftRight") ? 28 : 14) * dt;
      if (this.keys.has("KeyW")) {
        this.freePos.x += fx * speed;
        this.freePos.y += fy * speed;
        this.freePos.z += fz * speed;
      }
      if (this.keys.has("KeyS")) {
        this.freePos.x -= fx * speed;
        this.freePos.y -= fy * speed;
        this.freePos.z -= fz * speed;
      }
      if (this.keys.has("KeyD")) {
        this.freePos.x -= rx * speed;
        this.freePos.z -= rz * speed;
      }
      if (this.keys.has("KeyA")) {
        this.freePos.x += rx * speed;
        this.freePos.z += rz * speed;
      }
      if (this.keys.has("Space") || this.keys.has("KeyE")) this.freePos.y += speed;
      if (this.keys.has("KeyQ") || this.keys.has("ControlLeft")) this.freePos.y -= speed;
      this.camera.position.copy(this.freePos);
      this.camera.lookAt(this.freePos.x + fx, this.freePos.y + fy, this.freePos.z + fz);
    }

    // Dynamic sky & fog
    const sky = skyForDimension(this.worldMeta.dim, this.worldMeta.dayTime);
    this.scene.background.setHex(sky.sky);
    this.scene.fog.color.setHex(sky.fog);
    this.scene.fog.density = sky.fogDensity;
  }

  _animate() {
    let lastTime = performance.now();
    const loop = (now) => {
      requestAnimationFrame(loop);
      if (this.paused || document.hidden) {
        lastTime = now;
        return;
      }
      const dt = Math.min(0.1, (now - lastTime) / 1000);
      lastTime = now;

      this._updateCamera(dt);
      this.renderer.render(this.scene, this.camera);

      this.fpsFrames++;
      if (now - this.fpsLast >= 500) {
        this.fpsValue = Math.round((this.fpsFrames * 1000) / (now - this.fpsLast));
        this.fpsFrames = 0;
        this.fpsLast = now;
        this.onHud({
          fps: this.fpsValue,
          chunks: this.chunkMeshes.size,
          dim: this.worldMeta.dim,
          x: Math.floor(this.curPose.x),
          y: Math.floor(this.curPose.y),
          z: Math.floor(this.curPose.z),
          hp: this.worldMeta.hp,
          mode: this.mode,
        });
      }
    };
    requestAnimationFrame(loop);
  }
}
