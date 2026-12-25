import * as THREE from "/vendor/three.module.min.js";

const ATLAS_COLS = 16;
const ATLAS_ROWS = 30;
const WHITE_TILE = 479; // unused bottom-right slot in 16x30 atlas, filled with #fff
const UV_EPS = 0.0005;

// Classic Minecraft smooth-lighting vertex AO curve (0 = 3 occluders, 3 = 0 occluders)
const AO_CURVE = [0.42, 0.65, 0.84, 1.0];

// 6 faces with verified CCW outward winding, normals, upright V (flipY = false),
// and tangent axes (uAxis, vAxis) for voxel corner Ambient Occlusion.
const FACES = [
  {
    name: "top",
    dir: [0, 1, 0],
    shade: 1.0,
    corners: [
      { p: [0, 1, 0], uv: [0, 0], ao: [[-1, 1, 0], [0, 1, -1], [-1, 1, -1]] },
      { p: [0, 1, 1], uv: [0, 1], ao: [[-1, 1, 0], [0, 1, 1], [-1, 1, 1]] },
      { p: [1, 1, 1], uv: [1, 1], ao: [[1, 1, 0], [0, 1, 1], [1, 1, 1]] },
      { p: [1, 1, 0], uv: [1, 0], ao: [[1, 1, 0], [0, 1, -1], [1, 1, -1]] },
    ],
  },
  {
    name: "bottom",
    dir: [0, -1, 0],
    shade: 0.72,
    corners: [
      { p: [0, 0, 1], uv: [0, 0], ao: [[-1, -1, 0], [0, -1, 1], [-1, -1, 1]] },
      { p: [0, 0, 0], uv: [0, 1], ao: [[-1, -1, 0], [0, -1, -1], [-1, -1, -1]] },
      { p: [1, 0, 0], uv: [1, 1], ao: [[1, -1, 0], [0, -1, -1], [1, -1, -1]] },
      { p: [1, 0, 1], uv: [1, 0], ao: [[1, -1, 0], [0, -1, 1], [1, -1, 1]] },
    ],
  },
  {
    name: "south",
    dir: [0, 0, 1],
    shade: 0.94,
    corners: [
      { p: [0, 1, 1], uv: [0, 0], ao: [[-1, 0, 1], [0, 1, 1], [-1, 1, 1]] },
      { p: [0, 0, 1], uv: [0, 1], ao: [[-1, 0, 1], [0, -1, 1], [-1, -1, 1]] },
      { p: [1, 0, 1], uv: [1, 1], ao: [[1, 0, 1], [0, -1, 1], [1, -1, 1]] },
      { p: [1, 1, 1], uv: [1, 0], ao: [[1, 0, 1], [0, 1, 1], [1, 1, 1]] },
    ],
  },
  {
    name: "north",
    dir: [0, 0, -1],
    shade: 0.94,
    corners: [
      { p: [1, 1, 0], uv: [0, 0], ao: [[1, 0, -1], [0, 1, -1], [1, 1, -1]] },
      { p: [1, 0, 0], uv: [0, 1], ao: [[1, 0, -1], [0, -1, -1], [1, -1, -1]] },
      { p: [0, 0, 0], uv: [1, 1], ao: [[-1, 0, -1], [0, -1, -1], [-1, -1, -1]] },
      { p: [0, 1, 0], uv: [1, 0], ao: [[-1, 0, -1], [0, 1, -1], [-1, 1, -1]] },
    ],
  },
  {
    name: "east",
    dir: [1, 0, 0],
    shade: 0.86,
    corners: [
      { p: [1, 1, 1], uv: [0, 0], ao: [[1, 0, 1], [1, 1, 0], [1, 1, 1]] },
      { p: [1, 0, 1], uv: [0, 1], ao: [[1, 0, 1], [1, -1, 0], [1, -1, 1]] },
      { p: [1, 0, 0], uv: [1, 1], ao: [[1, 0, -1], [1, -1, 0], [1, -1, -1]] },
      { p: [1, 1, 0], uv: [1, 0], ao: [[1, 0, -1], [1, 1, 0], [1, 1, -1]] },
    ],
  },
  {
    name: "west",
    dir: [-1, 0, 0],
    shade: 0.86,
    corners: [
      { p: [0, 1, 0], uv: [0, 0], ao: [[-1, 0, -1], [-1, 1, 0], [-1, 1, -1]] },
      { p: [0, 0, 0], uv: [0, 1], ao: [[-1, 0, -1], [-1, -1, 0], [-1, -1, -1]] },
      { p: [0, 0, 1], uv: [1, 1], ao: [[-1, 0, 1], [-1, -1, 0], [-1, -1, 1]] },
      { p: [0, 1, 1], uv: [1, 0], ao: [[-1, 0, 1], [-1, 1, 0], [-1, 1, 1]] },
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

function atmosphereForDimension(dim, dayTime) {
  if (dim === "the_nether") {
    return {
      sky: 0x3b1212,
      fog: 0x3b1212,
      fogDensity: 0.015,
      sunColor: 0xff9966,
      sunIntensity: 0.9,
      hemiSky: 0xd96b43,
      hemiGround: 0x3d1414,
      hemiIntensity: 1.05,
      ambient: 0.35,
      sunAngle: 0.9,
      isOverworld: false,
      torchIntensity: 1.4,
    };
  }
  if (dim === "the_end") {
    return {
      sky: 0x140d20,
      fog: 0x1a112b,
      fogDensity: 0.01,
      sunColor: 0xc4a8ff,
      sunIntensity: 0.95,
      hemiSky: 0x8f75cc,
      hemiGround: 0x261d38,
      hemiIntensity: 1.0,
      ambient: 0.4,
      sunAngle: 1.1,
      isOverworld: false,
      torchIntensity: 1.2,
    };
  }

  // Overworld authentic day/sunset/night/dawn cycle
  const t = ((dayTime % 24000) + 24000) % 24000;
  // MC: 0 = sunrise (east), 6000 = noon (zenith), 12000 = sunset (west), 18000 = midnight
  const sunAngle = (t / 24000) * Math.PI * 2;
  const sunElev = Math.sin(sunAngle); // +1 at noon, -1 at midnight

  let dayFactor = 1.0;
  let warm = 0.0;
  if (t >= 11500 && t < 13500) {
    const k = (t - 11500) / 2000;
    dayFactor = 1 - k * 0.88;
    warm = Math.sin(k * Math.PI);
  } else if (t >= 13500 && t < 22500) {
    dayFactor = 0.12;
  } else if (t >= 22500) {
    const k = (t - 22500) / 1500;
    dayFactor = 0.12 + k * 0.88;
    warm = Math.sin(k * Math.PI);
  }

  const r = Math.min(255, Math.max(0, Math.round(14 + 108 * dayFactor + 115 * warm)));
  const g = Math.min(255, Math.max(0, Math.round(20 + 160 * dayFactor + 42 * warm)));
  const b = Math.min(255, Math.max(0, Math.round(42 + 208 * dayFactor - 35 * warm)));
  const skyHex = (r << 16) | (g << 8) | b;

  // Sun color shifts warm orange at dawn/dusk, crisp warm white at noon, cool blue-white moonlight at night
  let sunColor = 0xfff7e6;
  let sunIntensity = 1.65;
  if (warm > 0.25) {
    sunColor = 0xff9b54;
    sunIntensity = 1.3;
  } else if (sunElev < 0) {
    sunColor = 0x8fb2ff;
    sunIntensity = 0.55;
  }

  return {
    sky: skyHex,
    fog: skyHex,
    fogDensity: 0.0085,
    sunColor,
    sunIntensity,
    hemiSky: dayFactor > 0.35 ? 0xaad4ff : 0x2d3f6b,
    hemiGround: dayFactor > 0.35 ? 0x5c5346 : 0x161924,
    hemiIntensity: 0.5 + 0.5 * dayFactor,
    ambient: 0.18 + 0.14 * dayFactor,
    sunAngle,
    sunElev,
    dayFactor,
    isOverworld: true,
    torchIntensity: dayFactor < 0.35 ? 1.1 : 0.25,
  };
}

function makeNameTag(text, bg = "rgba(12,14,18,0.72)", fg = "#ffffff") {
  const canvas = document.createElement("canvas");
  canvas.width = 256;
  canvas.height = 64;
  const ctx = canvas.getContext("2d");
  ctx.font = "bold 26px monospace";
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
  sprite.scale.set(1.75, 0.44, 1);
  return sprite;
}

function createHumanoidMesh(bodyColor, headColor, label) {
  const group = new THREE.Group();
  const bodyMat = new THREE.MeshLambertMaterial({ color: bodyColor });
  const headMat = new THREE.MeshLambertMaterial({ color: headColor });
  const legMat = new THREE.MeshLambertMaterial({ color: 0x2a2f3a });

  const legs = new THREE.Mesh(new THREE.BoxGeometry(0.5, 0.72, 0.28), legMat);
  legs.position.y = 0.36;
  legs.castShadow = true;
  legs.receiveShadow = true;
  group.add(legs);

  const torso = new THREE.Mesh(new THREE.BoxGeometry(0.56, 0.68, 0.3), bodyMat);
  torso.position.y = 1.06;
  torso.castShadow = true;
  torso.receiveShadow = true;
  group.add(torso);

  const head = new THREE.Mesh(new THREE.BoxGeometry(0.48, 0.48, 0.48), headMat);
  head.position.y = 1.64;
  head.castShadow = true;
  head.receiveShadow = true;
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
    this.shadowsEnabled = true;

    // Chunk storage
    this.chunkData = new Map();   // key -> { cx, cz, rev, minY, palette, sections: Map<sy, Uint16Array> }
    this.chunkMeshes = new Map(); // key -> { group }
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
    this.entityMeshes = new Map();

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
    this.scene.background = new THREE.Color(0x7ab4f5);
    this.scene.fog = new THREE.FogExp2(0x7ab4f5, 0.0085);

    const w = Math.max(1, this.container.clientWidth);
    const h = Math.max(1, this.container.clientHeight);
    this.camera = new THREE.PerspectiveCamera(74, w / h, 0.1, 280);

    this.renderer = new THREE.WebGLRenderer({
      antialias: true,
      powerPreference: "high-performance",
    });
    this.renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, 2));
    this.renderer.setSize(w, h);
    this.renderer.outputColorSpace = THREE.SRGBColorSpace;
    this.renderer.toneMapping = THREE.ACESFilmicToneMapping;
    this.renderer.toneMappingExposure = 1.06;
    this.renderer.shadowMap.enabled = this.shadowsEnabled;
    this.renderer.shadowMap.type = THREE.PCFSoftShadowMap;
    this.container.appendChild(this.renderer.domElement);

    // Lighting rig: Sun/Moon DirectionalLight (shadows) + Hemisphere sky/ground + Ambient + Soft local torch
    this.ambientLight = new THREE.AmbientLight(0xffffff, 0.3);
    this.scene.add(this.ambientLight);

    this.hemiLight = new THREE.HemisphereLight(0xaad4ff, 0x5c5346, 0.9);
    this.scene.add(this.hemiLight);

    this.sunLight = new THREE.DirectionalLight(0xfff7e6, 1.6);
    this.sunLight.castShadow = true;
    this.sunLight.shadow.mapSize.width = 2048;
    this.sunLight.shadow.mapSize.height = 2048;
    const d = 56;
    this.sunLight.shadow.camera.left = -d;
    this.sunLight.shadow.camera.right = d;
    this.sunLight.shadow.camera.top = d;
    this.sunLight.shadow.camera.bottom = -d;
    this.sunLight.shadow.camera.near = 1;
    this.sunLight.shadow.camera.far = 220;
    this.sunLight.shadow.bias = -0.0007;
    this.sunLight.shadow.normalBias = 0.045;
    this.scene.add(this.sunLight);
    this.scene.add(this.sunLight.target);

    // Soft warm local fill light around Moo (helps caves / night / Nether visibility)
    this.torchLight = new THREE.PointLight(0xffb86c, 0.4, 24, 1.5);
    this.scene.add(this.torchLight);

    // Celestial group (Sun, Moon, Stars) anchored to camera position so it's infinitely far
    this.skyGroup = new THREE.Group();
    const sunGeo = new THREE.PlaneGeometry(18, 18);
    const sunMat = new THREE.MeshBasicMaterial({ color: 0xfff4c2, fog: false, side: THREE.DoubleSide });
    this.sunMesh = new THREE.Mesh(sunGeo, sunMat);
    this.skyGroup.add(this.sunMesh);

    const moonGeo = new THREE.PlaneGeometry(13, 13);
    const moonMat = new THREE.MeshBasicMaterial({ color: 0xdbeafe, fog: false, side: THREE.DoubleSide });
    this.moonMesh = new THREE.Mesh(moonGeo, moonMat);
    this.skyGroup.add(this.moonMesh);

    // Starfield
    const starPos = [];
    for (let i = 0; i < 420; i++) {
      const theta = Math.random() * Math.PI * 2;
      const phi = Math.acos(2 * Math.random() - 1);
      const r = 195;
      starPos.push(
        r * Math.sin(phi) * Math.cos(theta),
        Math.abs(r * Math.cos(phi)) + 8,
        r * Math.sin(phi) * Math.sin(theta)
      );
    }
    const starGeo = new THREE.BufferGeometry();
    starGeo.setAttribute("position", new THREE.Float32BufferAttribute(starPos, 3));
    this.starMat = new THREE.PointsMaterial({ color: 0xffffff, size: 1.4, transparent: true, opacity: 0, fog: false });
    this.starPoints = new THREE.Points(starGeo, this.starMat);
    this.skyGroup.add(this.starPoints);
    this.scene.add(this.skyGroup);

    // Blocky Minecraft clouds drifting slowly in Overworld
    this.cloudGroup = new THREE.Group();
    const cloudMat = new THREE.MeshLambertMaterial({
      color: 0xffffff,
      transparent: true,
      opacity: 0.78,
      fog: true,
    });
    for (let i = 0; i < 24; i++) {
      const cw = 12 + Math.floor(Math.random() * 20);
      const cd = 10 + Math.floor(Math.random() * 16);
      const cm = new THREE.Mesh(new THREE.BoxGeometry(cw, 3.5, cd), cloudMat);
      cm.position.set(
        (Math.random() - 0.5) * 240,
        155 + (Math.random() - 0.5) * 6,
        (Math.random() - 0.5) * 240
      );
      this.cloudGroup.add(cm);
    }
    this.scene.add(this.cloudGroup);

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

    this.opaqueMat = new THREE.MeshLambertMaterial({
      map: tex,
      vertexColors: true,
      alphaTest: 0.45,
      side: THREE.FrontSide,
    });
    this.cutoutMat = new THREE.MeshLambertMaterial({
      map: tex,
      vertexColors: true,
      alphaTest: 0.45,
      side: THREE.DoubleSide,
    });
    this.cutoutDepthMat = new THREE.MeshDepthMaterial({
      depthPacking: THREE.RGBADepthPacking,
      map: tex,
      alphaTest: 0.45,
    });
    this.waterMat = new THREE.MeshStandardMaterial({
      map: tex,
      vertexColors: true,
      transparent: true,
      opacity: 0.74,
      roughness: 0.16,
      metalness: 0.08,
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
          this.orbitDist = Math.max(2.5, Math.min(36, this.orbitDist + e.deltaY * 0.01));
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

  setShadows(enabled) {
    this.shadowsEnabled = !!enabled;
    this.renderer.shadowMap.enabled = this.shadowsEnabled;
    this.sunLight.castShadow = this.shadowsEnabled;
    this.renderer.shadowMap.needsUpdate = true;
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
    es.onerror = () => {};
  }

  _onWorldState(s) {
    if (!s) return;
    this.worldMeta.dim = s.dim || "overworld";
    this.worldMeta.dayTime = s.dayTime || 0;
    this.worldMeta.hp = s.hp ?? 20;
    this.worldMeta.food = s.food ?? 20;
    this.worldMeta.online = !!s.online;

    if (this.lastDim && this.lastDim !== this.worldMeta.dim) {
      this._clearAllChunks();
    }
    this.lastDim = this.worldMeta.dim;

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
        const pcx = Math.floor(this.targetPose.x) >> 4;
        const pcz = Math.floor(this.targetPose.z) >> 4;
        const list = Array.from(this.pendingChunks).sort((a, b) => {
          const [ax, az] = a.split(",").map(Number);
          const [bx, bz] = b.split(",").map(Number);
          return (ax - pcx) ** 2 + (az - pcz) ** 2 - ((bx - pcx) ** 2 + (bz - pcz) ** 2);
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

  _isOccluder(cx, cz, lx, wy, lz) {
    const v = this._getBlockVisual(cx, cz, lx, wy, lz);
    return v !== null && (v.a || 0) === 0;
  }

  _rebuildChunkMesh(key) {
    const ch = this.chunkData.get(key);
    if (!ch || !this.opaqueMat) return;

    const buckets = {
      opaque: { pos: [], norm: [], uv: [], col: [], idx: [] },
      cutout: { pos: [], norm: [], uv: [], col: [], idx: [] },
      water: { pos: [], norm: [], uv: [], col: [], idx: [] },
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
            const waterTopDrop = alpha === 2 && !this._getBlockVisual(ch.cx, ch.cz, lx, wy + 1, lz) ? 0.12 : 0;

            for (let f = 0; f < 6; f++) {
              const face = FACES[f];
              const nx = lx + face.dir[0];
              const ny = wy + face.dir[1];
              const nz = lz + face.dir[2];

              const nvis = this._getBlockVisual(ch.cx, ch.cz, nx, ny, nz);
              if (nvis) {
                const nAlpha = nvis.a || 0;
                if (alpha === 0 && nAlpha === 0) continue;
                if (alpha === 2 && (nAlpha === 2 || nAlpha === 0)) continue;
                if (alpha === 1 && nAlpha === 0) continue;
              }

              const tile = f === 0 ? vis.t : f === 1 ? vis.b : vis.s;
              const [u0, v0, u1, v1] = tileUV(tile);

              let tint = [1, 1, 1];
              if (f === 0 && vis.tt) {
                tint = parseHexColor(vis.tt);
              } else if (vis.c) {
                tint = parseHexColor(vis.c);
              }

              const vStart = bucket.pos.length / 3;
              const aoVals = [3, 3, 3, 3];

              for (let c = 0; c < 4; c++) {
                const cn = face.corners[c];
                let py = wy + cn.p[1];
                if (waterTopDrop > 0 && cn.p[1] === 1) {
                  py -= waterTopDrop;
                }
                bucket.pos.push(wx + cn.p[0], py, wz + cn.p[2]);
                bucket.norm.push(face.dir[0], face.dir[1], face.dir[2]);
                bucket.uv.push(cn.uv[0] === 0 ? u0 : u1, cn.uv[1] === 0 ? v0 : v1);

                // Compute Minecraft voxel vertex AO for opaque & cutout faces
                let aoFactor = 1.0;
                if (alpha !== 2) {
                  const s1 = this._isOccluder(ch.cx, ch.cz, lx + cn.ao[0][0], wy + cn.ao[0][1], lz + cn.ao[0][2]) ? 1 : 0;
                  const s2 = this._isOccluder(ch.cx, ch.cz, lx + cn.ao[1][0], wy + cn.ao[1][1], lz + cn.ao[1][2]) ? 1 : 0;
                  const cr = this._isOccluder(ch.cx, ch.cz, lx + cn.ao[2][0], wy + cn.ao[2][1], lz + cn.ao[2][2]) ? 1 : 0;
                  const aoLevel = s1 && s2 ? 0 : 3 - (s1 + s2 + cr);
                  aoVals[c] = aoLevel;
                  aoFactor = AO_CURVE[aoLevel];
                }

                const mult = face.shade * aoFactor;
                bucket.col.push(tint[0] * mult, tint[1] * mult, tint[2] * mult);
              }

              // Flip quad diagonal to prevent AO interpolation artifacts
              if (aoVals[0] + aoVals[2] > aoVals[1] + aoVals[3]) {
                bucket.idx.push(vStart, vStart + 1, vStart + 2, vStart, vStart + 2, vStart + 3);
              } else {
                bucket.idx.push(vStart + 1, vStart + 2, vStart + 3, vStart + 1, vStart + 3, vStart);
              }
            }
          }
        }
      }
    }

    const prev = this.chunkMeshes.get(key);
    if (prev) {
      this.scene.remove(prev.group);
      prev.group.traverse((obj) => {
        if (obj.geometry) obj.geometry.dispose();
      });
    }

    const group = new THREE.Group();
    const buildMesh = (b, mat, castShadow, receiveShadow, customDepthMat = null) => {
      if (b.idx.length === 0) return null;
      const geo = new THREE.BufferGeometry();
      geo.setAttribute("position", new THREE.Float32BufferAttribute(b.pos, 3));
      geo.setAttribute("normal", new THREE.Float32BufferAttribute(b.norm, 3));
      geo.setAttribute("uv", new THREE.Float32BufferAttribute(b.uv, 2));
      geo.setAttribute("color", new THREE.Float32BufferAttribute(b.col, 3));
      geo.setIndex(b.idx);
      const mesh = new THREE.Mesh(geo, mat);
      mesh.castShadow = castShadow;
      mesh.receiveShadow = receiveShadow;
      if (customDepthMat) mesh.customDepthMaterial = customDepthMat;
      mesh.frustumCulled = true;
      return mesh;
    };

    const mOpaque = buildMesh(buckets.opaque, this.opaqueMat, true, true);
    const mCutout = buildMesh(buckets.cutout, this.cutoutMat, true, true, this.cutoutDepthMat);
    const mWater = buildMesh(buckets.water, this.waterMat, false, true);
    if (mOpaque) group.add(mOpaque);
    if (mCutout) group.add(mCutout);
    if (mWater) {
      mWater.renderOrder = 2;
      group.add(mWater);
    }

    this.scene.add(group);
    this.chunkMeshes.set(key, { group });
  }

  _updateAtmosphere(dt) {
    const atm = atmosphereForDimension(this.worldMeta.dim, this.worldMeta.dayTime);
    this.scene.background.setHex(atm.sky);
    this.scene.fog.color.setHex(atm.fog);
    this.scene.fog.density = atm.fogDensity;

    this.ambientLight.intensity = atm.ambient;
    this.hemiLight.color.setHex(atm.hemiSky);
    this.hemiLight.groundColor.setHex(atm.hemiGround);
    this.hemiLight.intensity = atm.hemiIntensity;
    this.sunLight.color.setHex(atm.sunColor);
    this.sunLight.intensity = atm.sunIntensity;

    // Anchor shadow camera around Moo (or Free Cam) for crisp shadows everywhere
    const anchorX = this.mode === "free" ? this.freePos.x : this.curPose.x;
    const anchorY = this.mode === "free" ? this.freePos.y : this.curPose.y;
    const anchorZ = this.mode === "free" ? this.freePos.z : this.curPose.z;

    // Snap shadow target to 1-block grid to prevent shadow edge shimmering while walking
    const sx = Math.floor(anchorX);
    const sy = Math.floor(anchorY);
    const sz = Math.floor(anchorZ);

    let lx = Math.cos(atm.sunAngle);
    let ly = Math.sin(atm.sunAngle);
    let lz = 0.32;
    // At night, cast soft moonlight from the moon side above the horizon
    if (ly < 0.12) {
      lx = -lx;
      ly = Math.max(0.28, -ly);
      lz = -0.32;
    }
    const len = Math.hypot(lx, ly, lz);
    lx /= len;
    ly /= len;
    lz /= len;

    this.sunLight.target.position.set(sx, sy, sz);
    this.sunLight.position.set(sx + lx * 85, sy + ly * 85, sz + lz * 85);
    this.sunLight.target.updateMatrixWorld();

    // Soft torchlight around Moo
    this.torchLight.position.set(this.curPose.x, this.curPose.y + 1.8, this.curPose.z);
    this.torchLight.intensity = atm.torchIntensity;

    // Celestial bodies (Sun, Moon, Stars) & drifting clouds in Overworld
    this.skyGroup.visible = atm.isOverworld;
    this.cloudGroup.visible = atm.isOverworld;
    if (atm.isOverworld) {
      this.skyGroup.position.copy(this.camera.position);
      const r = 185;
      const cx = Math.cos(atm.sunAngle) * r;
      const cy = Math.sin(atm.sunAngle) * r;
      const cz = 40;
      this.sunMesh.position.set(cx, cy, cz);
      this.sunMesh.lookAt(this.camera.position);
      this.moonMesh.position.set(-cx, -cy, -cz);
      this.moonMesh.lookAt(this.camera.position);
      this.starMat.opacity = Math.max(0, Math.min(0.85, (0.45 - (atm.dayFactor || 0)) * 2.2));

      // Keep clouds centered loosely around Moo and drifting gently
      this.cloudGroup.position.x = Math.floor(anchorX / 240) * 240;
      this.cloudGroup.position.z = Math.floor(anchorZ / 240) * 240;
      for (const c of this.cloudGroup.children) {
        c.position.x += dt * 1.4;
        if (c.position.x > 120) c.position.x = -120;
      }
    }
  }

  _updateCamera(dt) {
    const alpha = Math.min(1, dt * 12);
    if (this.targetPose.ready) {
      const distSq =
        (this.targetPose.x - this.curPose.x) ** 2 +
        (this.targetPose.y - this.curPose.y) ** 2 +
        (this.targetPose.z - this.curPose.z) ** 2;
      if (distSq > 64) {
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

    this.mooAvatar.position.set(this.curPose.x, this.curPose.y, this.curPose.z);
    this.mooAvatar.rotation.y = (-this.curPose.yaw * Math.PI) / 180;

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
      this._updateAtmosphere(dt);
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
          food: this.worldMeta.food,
          dayTime: this.worldMeta.dayTime,
          mode: this.mode,
        });
      }
    };
    requestAnimationFrame(loop);
  }
}
