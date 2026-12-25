import * as THREE from "/vendor/three.module.min.js";

// Classic Minecraft smooth-lighting vertex AO curve (0 = 3 occluders, 3 = 0 occluders)
const AO_CURVE = [0.46, 0.68, 0.85, 1.0];

// Cull directions matching bakeassets: 0=up(+Y), 1=down(-Y), 2=south(+Z), 3=north(-Z), 4=east(+X), 5=west(-X)
const CULL_DIRS = [
  [0, 1, 0],
  [0, -1, 0],
  [0, 0, 1],
  [0, 0, -1],
  [1, 0, 0],
  [-1, 0, 0],
];

function intToRGB(hexInt) {
  if (hexInt < 0) return [1, 1, 1];
  return [
    ((hexInt >> 16) & 255) / 255,
    ((hexInt >> 8) & 255) / 255,
    (hexInt & 255) / 255,
  ];
}

function faceDirShade(nx, ny, nz) {
  if (ny > 0.8) return 1.0;
  if (ny < -0.8) return 0.68;
  if (Math.abs(nz) > Math.abs(nx)) return 0.92;
  return 0.84;
}

function atmosphereForDimension(dim, dayTime) {
  if (dim === "the_nether") {
    return {
      sky: 0x3b1212,
      fog: 0x3b1212,
      fogDensity: 0.014,
      sunColor: 0xff9966,
      sunIntensity: 0.9,
      hemiSky: 0xd96b43,
      hemiGround: 0x3d1414,
      hemiIntensity: 1.05,
      ambient: 0.38,
      sunAngle: 0.9,
      isOverworld: false,
      torchIntensity: 1.4,
    };
  }
  if (dim === "the_end") {
    return {
      sky: 0x140d20,
      fog: 0x1a112b,
      fogDensity: 0.009,
      sunColor: 0xc4a8ff,
      sunIntensity: 0.95,
      hemiSky: 0x8f75cc,
      hemiGround: 0x261d38,
      hemiIntensity: 1.0,
      ambient: 0.42,
      sunAngle: 1.1,
      isOverworld: false,
      torchIntensity: 1.2,
    };
  }

  const t = ((dayTime % 24000) + 24000) % 24000;
  const sunAngle = (t / 24000) * Math.PI * 2;
  const sunElev = Math.sin(sunAngle);

  let dayFactor = 1.0;
  let warm = 0.0;
  if (t >= 11500 && t < 13500) {
    const k = (t - 11500) / 2000;
    dayFactor = 1 - k * 0.88;
    warm = Math.sin(k * Math.PI);
  } else if (t >= 13500 && t < 22500) {
    dayFactor = 0.14;
  } else if (t >= 22500) {
    const k = (t - 22500) / 1500;
    dayFactor = 0.14 + k * 0.86;
    warm = Math.sin(k * Math.PI);
  }

  const r = Math.min(255, Math.max(0, Math.round(16 + 106 * dayFactor + 115 * warm)));
  const g = Math.min(255, Math.max(0, Math.round(22 + 160 * dayFactor + 42 * warm)));
  const b = Math.min(255, Math.max(0, Math.round(44 + 206 * dayFactor - 35 * warm)));
  const skyHex = (r << 16) | (g << 8) | b;

  let sunColor = 0xfff8eb;
  let sunIntensity = 1.65;
  if (warm > 0.25) {
    sunColor = 0xff9b54;
    sunIntensity = 1.3;
  } else if (sunElev < 0) {
    sunColor = 0x8fb2ff;
    sunIntensity = 0.6;
  }

  return {
    sky: skyHex,
    fog: skyHex,
    fogDensity: 0.0072,
    sunColor,
    sunIntensity,
    hemiSky: dayFactor > 0.35 ? 0xb4daff : 0x324675,
    hemiGround: dayFactor > 0.35 ? 0x615749 : 0x181c28,
    hemiIntensity: 0.55 + 0.5 * dayFactor,
    ambient: 0.22 + 0.14 * dayFactor,
    sunAngle,
    sunElev,
    dayFactor,
    isOverworld: true,
    torchIntensity: dayFactor < 0.35 ? 1.15 : 0.25,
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

function createEntityModel(type, label) {
  const group = new THREE.Group();
  const t = (type || "").replace(/^minecraft:/, "");

  if (t === "cow" || t === "pig" || t === "sheep" || t === "horse" || t === "donkey" || t === "wolf" || t === "fox") {
    const colMap = { cow: 0x5c3e26, pig: 0xf2a6a6, sheep: 0xf3f4f6, horse: 0x7c4f2b, wolf: 0xd1d5db, fox: 0xe07a2b };
    const mat = new THREE.MeshLambertMaterial({ color: colMap[t] || 0xd6d3d1 });
    const body = new THREE.Mesh(new THREE.BoxGeometry(0.7, 0.62, 1.15), mat);
    body.position.set(0, 0.72, 0);
    body.castShadow = true;
    group.add(body);
    const head = new THREE.Mesh(new THREE.BoxGeometry(0.5, 0.48, 0.5), mat);
    head.position.set(0, 0.98, 0.72);
    head.castShadow = true;
    group.add(head);
    for (const [lx, lz] of [[-0.22, -0.4], [0.22, -0.4], [-0.22, 0.4], [0.22, 0.4]]) {
      const leg = new THREE.Mesh(new THREE.BoxGeometry(0.22, 0.45, 0.22), mat);
      leg.position.set(lx, 0.225, lz);
      leg.castShadow = true;
      group.add(leg);
    }
    if (label) {
      const tag = makeNameTag(label);
      tag.position.y = 1.65;
      group.add(tag);
    }
    return group;
  }

  const isPlayer = t === "player";
  const bodyColors = {
    zombie: 0x2f7d6d, skeleton: 0xd6d3d1, creeper: 0x45a834, enderman: 0x18181b,
    villager: 0x6e472b, blaze: 0xf59e0b, piglin: 0xd99b66, zombified_piglin: 0x7da364,
  };
  const headColors = {
    zombie: 0x4d8a45, skeleton: 0xe5e7eb, creeper: 0x52bd3e, enderman: 0x111113,
    villager: 0xc4956c, blaze: 0xfbbf24,
  };
  const bodyMat = new THREE.MeshLambertMaterial({ color: isPlayer ? 0x38bdf8 : (bodyColors[t] || 0x9ca3af) });
  const headMat = new THREE.MeshLambertMaterial({ color: isPlayer ? 0xf5d0a9 : (headColors[t] || 0xd1d5db) });
  const legMat = new THREE.MeshLambertMaterial({ color: 0x2a2f3a });

  const legs = new THREE.Mesh(new THREE.BoxGeometry(0.5, 0.72, 0.26), legMat);
  legs.position.y = 0.36;
  legs.castShadow = true;
  group.add(legs);

  const torso = new THREE.Mesh(new THREE.BoxGeometry(0.54, 0.68, 0.28), bodyMat);
  torso.position.y = 1.06;
  torso.castShadow = true;
  group.add(torso);

  const head = new THREE.Mesh(new THREE.BoxGeometry(0.48, 0.48, 0.48), headMat);
  head.position.y = 1.64;
  head.castShadow = true;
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

    this.bundle = null; // { atlasCols, atlasRows, whiteTile, stateModel, faces, models }
    this.atlasW = 512;
    this.atlasH = 576;

    this.chunkData = new Map();   // key -> { cx, cz, rev, minY, states: Uint16Array, sections: Map<sy, Uint16Array> }
    this.chunkMeshes = new Map(); // key -> { group }
    this.pendingChunks = new Set();
    this.fetchingChunks = new Set();
    this.desiredRevs = new Map();
    this.lastDim = "";

    this.targetPose = { x: 0, y: 70, z: 0, yaw: 0, pitch: 0, ready: false };
    this.curPose = { x: 0, y: 70, z: 0, yaw: 0, pitch: 0 };
    this.worldMeta = { dim: "overworld", dayTime: 6000, hp: 20, food: 20, online: false };

    this.orbitYaw = 0;
    this.orbitPitch = 22;
    this.orbitDist = 7.5;
    this.freePos = new THREE.Vector3(0, 75, 0);
    this.freeYaw = 0;
    this.freePitch = 15;
    this.keys = new Set();
    this.dragging = false;
    this.lastMouse = { x: 0, y: 0 };

    this.entityMeshes = new Map();

    this.fpsFrames = 0;
    this.fpsLast = performance.now();
    this.fpsValue = 60;

    this._initThree();
    this._bindInput();
    this._loadVanillaAssets()
      .then(() => {
        this._connectSSE();
        this._startChunkPump();
        this._animate();
      })
      .catch((err) => {
        console.error("Failed to load vanilla WebGL assets:", err);
        this.onHud({
          fps: 0,
          chunks: 0,
          dim: "资源加载失败(请刷新)",
          x: 0,
          y: 0,
          z: 0,
          hp: 20,
          food: 20,
        });
      });
  }

  _initThree() {
    this.scene = new THREE.Scene();
    this.scene.background = new THREE.Color(0x7ab4f5);
    this.scene.fog = new THREE.FogExp2(0x7ab4f5, 0.0072);

    const w = Math.max(1, this.container.clientWidth);
    const h = Math.max(1, this.container.clientHeight);
    this.camera = new THREE.PerspectiveCamera(74, w / h, 0.1, 320);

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

    this.ambientLight = new THREE.AmbientLight(0xffffff, 0.34);
    this.scene.add(this.ambientLight);

    this.hemiLight = new THREE.HemisphereLight(0xb4daff, 0x615749, 0.95);
    this.scene.add(this.hemiLight);

    this.sunLight = new THREE.DirectionalLight(0xfff8eb, 1.65);
    this.sunLight.castShadow = true;
    this.sunLight.shadow.mapSize.width = 2048;
    this.sunLight.shadow.mapSize.height = 2048;
    const d = 60;
    this.sunLight.shadow.camera.left = -d;
    this.sunLight.shadow.camera.right = d;
    this.sunLight.shadow.camera.top = d;
    this.sunLight.shadow.camera.bottom = -d;
    this.sunLight.shadow.camera.near = 1;
    this.sunLight.shadow.camera.far = 230;
    this.sunLight.shadow.bias = -0.0007;
    this.sunLight.shadow.normalBias = 0.04;
    this.scene.add(this.sunLight);
    this.scene.add(this.sunLight.target);

    this.torchLight = new THREE.PointLight(0xffb86c, 0.4, 24, 1.5);
    this.scene.add(this.torchLight);

    // Sun, Moon, Stars
    this.skyGroup = new THREE.Group();
    this.sunMesh = new THREE.Mesh(
      new THREE.PlaneGeometry(18, 18),
      new THREE.MeshBasicMaterial({ color: 0xfff4c2, fog: false, side: THREE.DoubleSide })
    );
    this.skyGroup.add(this.sunMesh);

    this.moonMesh = new THREE.Mesh(
      new THREE.PlaneGeometry(13, 13),
      new THREE.MeshBasicMaterial({ color: 0xdbeafe, fog: false, side: THREE.DoubleSide })
    );
    this.skyGroup.add(this.moonMesh);

    const starPos = [];
    for (let i = 0; i < 420; i++) {
      const theta = Math.random() * Math.PI * 2;
      const phi = Math.acos(2 * Math.random() - 1);
      const r = 210;
      starPos.push(
        r * Math.sin(phi) * Math.cos(theta),
        Math.abs(r * Math.cos(phi)) + 8,
        r * Math.sin(phi) * Math.sin(theta)
      );
    }
    const starGeo = new THREE.BufferGeometry();
    starGeo.setAttribute("position", new THREE.Float32BufferAttribute(starPos, 3));
    this.starMat = new THREE.PointsMaterial({ color: 0xffffff, size: 1.4, transparent: true, opacity: 0, fog: false });
    this.skyGroup.add(new THREE.Points(starGeo, this.starMat));
    this.scene.add(this.skyGroup);

    // Blocky Minecraft clouds
    this.cloudGroup = new THREE.Group();
    const cloudMat = new THREE.MeshLambertMaterial({ color: 0xffffff, transparent: true, opacity: 0.78, fog: true });
    for (let i = 0; i < 24; i++) {
      const cw = 14 + Math.floor(Math.random() * 22);
      const cd = 12 + Math.floor(Math.random() * 18);
      const cm = new THREE.Mesh(new THREE.BoxGeometry(cw, 3.5, cd), cloudMat);
      cm.position.set((Math.random() - 0.5) * 260, 160 + (Math.random() - 0.5) * 6, (Math.random() - 0.5) * 260);
      this.cloudGroup.add(cm);
    }
    this.scene.add(this.cloudGroup);

    this.mooAvatar = createEntityModel("player", "moo");
    this.mooAvatar.visible = false;
    this.scene.add(this.mooAvatar);

    this._ro = new ResizeObserver(() => {
      const cw = Math.max(1, this.container.clientWidth);
      const ch = Math.max(1, this.container.clientHeight);
      this.camera.aspect = cw / ch;
      this.camera.updateProjectionMatrix();
      this.renderer.setSize(cw, ch);
    });
    this._ro.observe(this.container);
  }

  async _loadVanillaAssets() {
    // Use same-origin credentials (NO crossOrigin="anonymous") so Cloudflare cf_clearance cookie is always sent!
    const [atlasBlob, bundleRes] = await Promise.all([
      fetch("/mc/vanilla_atlas.png?v=20261226a", { credentials: "same-origin" }).then((r) => {
        if (!r.ok) throw new Error(`atlas HTTP ${r.status}`);
        return r.blob();
      }),
      fetch("/mc/vanilla_models.json?v=20261226a", { credentials: "same-origin" }).then((r) => {
        if (!r.ok) throw new Error(`models HTTP ${r.status}`);
        return r;
      }),
    ]);

    const objUrl = URL.createObjectURL(atlasBlob);
    const img = await new Promise((resolve, reject) => {
      const im = new Image();
      im.onload = () => resolve(im);
      im.onerror = reject;
      im.src = objUrl;
    });

    this.bundle = await bundleRes.json();
    this.atlasW = this.bundle.atlasCols * 16;
    this.atlasH = this.bundle.atlasRows * 16;

    // Draw onto offscreen canvas so Safari/WebKit guarantees synchronous decoded pixel upload to WebGL
    const canvas = document.createElement("canvas");
    canvas.width = this.atlasW;
    canvas.height = this.atlasH;
    const ctx = canvas.getContext("2d");
    ctx.drawImage(img, 0, 0);
    URL.revokeObjectURL(objUrl);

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
    this.emissiveMat = new THREE.MeshBasicMaterial({
      map: tex,
      vertexColors: true,
      alphaTest: 0.45,
      side: THREE.DoubleSide,
    });
    this.waterMat = new THREE.MeshStandardMaterial({
      map: tex,
      vertexColors: true,
      transparent: true,
      opacity: 0.76,
      roughness: 0.14,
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
          this.orbitDist = Math.max(2.5, Math.min(40, this.orbitDist + e.deltaY * 0.01));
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
        this._onWorldState(JSON.parse(ev.data));
      } catch (_) {}
    };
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

    const seenIds = new Set();
    for (const e of s.entities || []) {
      seenIds.add(e.id);
      let rec = this.entityMeshes.get(e.id);
      if (!rec) {
        const label = e.name || (e.t === "player" ? "Player" : "");
        const group = createEntityModel(e.t, label);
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
      if (!this.paused && !document.hidden && this.bundle && this.pendingChunks.size > 0 && this.fetchingChunks.size < 25) {
        const pcx = Math.floor(this.targetPose.x) >> 4;
        const pcz = Math.floor(this.targetPose.z) >> 4;
        const list = Array.from(this.pendingChunks).sort((a, b) => {
          const [ax, az] = a.split(",").map(Number);
          const [bx, bz] = b.split(",").map(Number);
          return (ax - pcx) ** 2 + (az - pcz) ** 2 - ((bx - pcx) ** 2 + (bz - pcz) ** 2);
        });
        const batch = list.slice(0, 15);
        for (const k of batch) {
          this.pendingChunks.delete(k);
          this.fetchingChunks.add(k);
        }
        try {
          const res = await fetch(`/api/world/chunks?c=${encodeURIComponent(batch.join(";"))}`);
          if (res.ok) {
            const data = await res.json();
            const toRebuild = new Set();
            for (const ch of data.chunks || []) {
              const key = `${ch.cx},${ch.cz}`;
              this._ingestChunk(key, ch);
              toRebuild.add(key);
              // Refresh already-meshed neighbors so cross-chunk face culling leaves zero seams
              for (const [dx, dz] of [[1, 0], [-1, 0], [0, 1], [0, -1]]) {
                const nk = `${ch.cx + dx},${ch.cz + dz}`;
                if (this.chunkMeshes.has(nk)) toRebuild.add(nk);
              }
            }
            for (const key of toRebuild) {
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
      setTimeout(pump, 50);
    };
    pump();
  }

  _ingestChunk(key, raw) {
    const states = Uint16Array.from(raw.states || [0]);
    const sections = new Map();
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
      sections.set(sec.sy, arr);
    }
    this.chunkData.set(key, {
      cx: raw.cx,
      cz: raw.cz,
      rev: raw.rev,
      minY: raw.minY,
      sections,
    });
  }

  _getModelAt(cx, cz, lx, wy, lz) {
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
    const sec = ch.sections.get(wy >> 4);
    if (!sec) return null;
    const st = sec[((wy & 15) << 8) | (lz << 4) | lx];
    if (st === 0) return null;
    const mIdx = this.bundle.stateModel[st] || 0;
    return mIdx > 0 ? this.bundle.models[mIdx] : null;
  }

  _isOccluder(cx, cz, lx, wy, lz) {
    const m = this._getModelAt(cx, cz, lx, wy, lz);
    return m !== null && m.k === 1;
  }

  _vertexAO(cx, cz, lx, wy, lz, cullDir, px, py, pz) {
    const sx = px < 0.5 ? -1 : 1;
    const sy = py < 0.5 ? -1 : 1;
    const sz = pz < 0.5 ? -1 : 1;
    let s1 = 0, s2 = 0, cr = 0;
    if (cullDir === 0 || cullDir === 1) {
      const dy = cullDir === 0 ? 1 : -1;
      s1 = this._isOccluder(cx, cz, lx + sx, wy + dy, lz) ? 1 : 0;
      s2 = this._isOccluder(cx, cz, lx, wy + dy, lz + sz) ? 1 : 0;
      cr = s1 && s2 ? 1 : (this._isOccluder(cx, cz, lx + sx, wy + dy, lz + sz) ? 1 : 0);
    } else if (cullDir === 2 || cullDir === 3) {
      const dz = cullDir === 2 ? 1 : -1;
      s1 = this._isOccluder(cx, cz, lx + sx, wy, lz + dz) ? 1 : 0;
      s2 = this._isOccluder(cx, cz, lx, wy + sy, lz + dz) ? 1 : 0;
      cr = s1 && s2 ? 1 : (this._isOccluder(cx, cz, lx + sx, wy + sy, lz + dz) ? 1 : 0);
    } else if (cullDir === 4 || cullDir === 5) {
      const dx = cullDir === 4 ? 1 : -1;
      s1 = this._isOccluder(cx, cz, lx + dx, wy, lz + sz) ? 1 : 0;
      s2 = this._isOccluder(cx, cz, lx + dx, wy + sy, lz) ? 1 : 0;
      cr = s1 && s2 ? 1 : (this._isOccluder(cx, cz, lx + dx, wy + sy, lz + sz) ? 1 : 0);
    } else {
      return 3;
    }
    return s1 && s2 ? 0 : 3 - (s1 + s2 + cr);
  }

  _rebuildChunkMesh(key) {
    const ch = this.chunkData.get(key);
    if (!ch || !this.bundle || !this.opaqueMat) return;

    const buckets = {
      opaque: { pos: [], norm: [], uv: [], col: [], idx: [] },
      cutout: { pos: [], norm: [], uv: [], col: [], idx: [] },
      emissive: { pos: [], norm: [], uv: [], col: [], idx: [] },
      water: { pos: [], norm: [], uv: [], col: [], idx: [] },
    };

    const baseX = ch.cx * 16;
    const baseZ = ch.cz * 16;
    const { atlasCols, stateModel, faces: faceTable, models } = this.bundle;
    const invW = 1 / this.atlasW;
    const invH = 1 / this.atlasH;

    for (const [sy, sec] of ch.sections.entries()) {
      const baseY = sy * 16;
      for (let ly = 0; ly < 16; ly++) {
        const wy = baseY + ly;
        const yOff = ly << 8;
        for (let lz = 0; lz < 16; lz++) {
          const zOff = yOff | (lz << 4);
          for (let lx = 0; lx < 16; lx++) {
            const st = sec[zOff | lx];
            if (st === 0) continue;
            const mIdx = stateModel[st] || 0;
            if (mIdx === 0) continue;
            const model = models[mIdx];
            if (!model) continue;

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

            // Stacked water check: if block above is also translucent fluid, fill water top to 1.0
            let fillFluidTop = false;
            if (alpha === 2) {
              const above = this._getModelAt(ch.cx, ch.cz, lx, wy + 1, lz);
              if (above && above.a === 2) fillFluidTop = true;
            }

            const fids = model.f;
            for (let fi = 0; fi < fids.length; fi++) {
              const fd = faceTable[fids[fi]];
              const tile = fd[0] >= 0 ? fd[0] : this.bundle.whiteTile;
              const tintInt = fd[1];
              const cullDir = fd[2];
              const nx = fd[3], ny = fd[4], nz = fd[5];

              if (cullDir >= 0) {
                const d = CULL_DIRS[cullDir];
                const nm = this._getModelAt(ch.cx, ch.cz, lx + d[0], wy + d[1], lz + d[2]);
                if (nm) {
                  if (nm.k === 1) continue; // hidden behind full opaque cube
                  if (alpha === 2 && nm.a === 2) continue; // seamless internal water/glass
                }
              }

              const col = tile % atlasCols;
              const row = (tile / atlasCols) | 0;
              const tileOx = col * 16;
              const tileOy = row * 16;

              const [tr, tg, tb] = intToRGB(tintInt);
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
                  aoLevel = this._vertexAO(ch.cx, ch.cz, lx, wy, lz, cullDir, px, py, pz);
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
    const mEmissive = buildMesh(buckets.emissive, this.emissiveMat, false, false);
    const mWater = buildMesh(buckets.water, this.waterMat, false, true);

    if (mOpaque) group.add(mOpaque);
    if (mCutout) group.add(mCutout);
    if (mEmissive) group.add(mEmissive);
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

    const anchorX = this.mode === "free" ? this.freePos.x : this.curPose.x;
    const anchorY = this.mode === "free" ? this.freePos.y : this.curPose.y;
    const anchorZ = this.mode === "free" ? this.freePos.z : this.curPose.z;

    const sx = Math.floor(anchorX);
    const sy = Math.floor(anchorY);
    const sz = Math.floor(anchorZ);

    let lx = Math.cos(atm.sunAngle);
    let ly = Math.sin(atm.sunAngle);
    let lz = 0.32;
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
    this.sunLight.position.set(sx + lx * 90, sy + ly * 90, sz + lz * 90);
    this.sunLight.target.updateMatrixWorld();

    this.torchLight.position.set(this.curPose.x, this.curPose.y + 1.8, this.curPose.z);
    this.torchLight.intensity = atm.torchIntensity;

    this.skyGroup.visible = atm.isOverworld;
    this.cloudGroup.visible = atm.isOverworld;
    if (atm.isOverworld) {
      this.skyGroup.position.copy(this.camera.position);
      const r = 200;
      const cx = Math.cos(atm.sunAngle) * r;
      const cy = Math.sin(atm.sunAngle) * r;
      const cz = 42;
      this.sunMesh.position.set(cx, cy, cz);
      this.sunMesh.lookAt(this.camera.position);
      this.moonMesh.position.set(-cx, -cy, -cz);
      this.moonMesh.lookAt(this.camera.position);
      this.starMat.opacity = Math.max(0, Math.min(0.85, (0.45 - (atm.dayFactor || 0)) * 2.2));

      this.cloudGroup.position.x = Math.floor(anchorX / 260) * 260;
      this.cloudGroup.position.z = Math.floor(anchorZ / 260) * 260;
      for (const c of this.cloudGroup.children) {
        c.position.x += dt * 1.4;
        if (c.position.x > 130) c.position.x = -130;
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
        const dyaw = ((this.targetPose.yaw - this.curPose.yaw + 540) % 360) - 180;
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
      const cy = this.curPose.y + 1.45;
      const cz = this.curPose.z;
      const dx = Math.sin(yr) * Math.cos(pr);
      const dy = Math.sin(pr);
      const dz = -Math.cos(yr) * Math.cos(pr);

      // Vanilla MC F5 camera collision: pull camera forward if a solid block obstructs line-of-sight
      let dist = this.orbitDist;
      const steps = Math.ceil(dist / 0.25);
      for (let i = 1; i <= steps; i++) {
        const t = (i / steps) * dist;
        const wx = Math.floor(cx + dx * t);
        const wy = Math.floor(cy + dy * t);
        const wz = Math.floor(cz + dz * t);
        if (this._isOccluder(wx >> 4, wz >> 4, wx & 15, wy, wz & 15)) {
          dist = Math.max(0.6, t - 0.35);
          break;
        }
      }
      this.camera.position.set(cx + dx * dist, cy + dy * dist, cz + dz * dist);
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
