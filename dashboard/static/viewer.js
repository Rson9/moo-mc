import * as THREE from "/vendor/three.module.min.js";
import {
  loadPixelTexture,
  createPlayerRig,
  createFirstPersonHand,
  createVanillaEntity,
  animateEntityRig,
  createSpeechBubble,
  updateSpeechBubble,
} from "/entities.js?v=20261226c";

// Classic Minecraft smooth-lighting vertex AO curve
const AO_CURVE = [0.48, 0.68, 0.85, 1.0];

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
      sky: new THREE.Color(0x3b1212),
      fogDensity: 0.014,
      sunColor: new THREE.Color(0xff9966),
      sunIntensity: 0.85,
      hemiSky: new THREE.Color(0xd96b43),
      hemiGround: new THREE.Color(0x3d1414),
      hemiIntensity: 1.0,
      ambient: 0.42,
      sunAngle: 0.95,
      dayFactor: 0.5,
      isOverworld: false,
    };
  }
  if (dim === "the_end") {
    return {
      sky: new THREE.Color(0x120c1c),
      fogDensity: 0.009,
      sunColor: new THREE.Color(0xc4a8ff),
      sunIntensity: 0.9,
      hemiSky: new THREE.Color(0x8f75cc),
      hemiGround: new THREE.Color(0x261d38),
      hemiIntensity: 0.95,
      ambient: 0.44,
      sunAngle: 1.1,
      dayFactor: 0.2,
      isOverworld: false,
    };
  }

  // Overworld authentic day / sunset / night / dawn cycle
  // MC ticks: 0=06:00 sunrise, 6000=12:00 noon, 12000=18:00 sunset, 13000..23000=night, 18000=00:00 midnight
  const t = ((dayTime % 24000) + 24000) % 24000;
  const sunAngle = (t / 24000) * Math.PI * 2;

  let dayFactor = 1.0;
  let warm = 0.0;
  if (t >= 11500 && t < 13600) {
    const k = (t - 11500) / 2100;
    dayFactor = 1 - k;
    warm = Math.sin(k * Math.PI);
  } else if (t >= 13600 && t < 22400) {
    dayFactor = 0.0;
  } else if (t >= 22400) {
    const k = (t - 22400) / 1600;
    dayFactor = k;
    warm = Math.sin(k * Math.PI);
  }

  // Deep starry indigo night (10,14,28) -> crisp blue daytime sky (120,178,250)
  const r = Math.min(255, Math.max(0, Math.round(10 + 110 * dayFactor + 110 * warm)));
  const g = Math.min(255, Math.max(0, Math.round(14 + 164 * dayFactor + 38 * warm)));
  const b = Math.min(255, Math.max(0, Math.round(28 + 222 * dayFactor - 30 * warm)));

  const sunColor = new THREE.Color(0xfff8eb);
  if (warm > 0.2) {
    sunColor.lerp(new THREE.Color(0xff944d), Math.min(1, warm * 1.1));
  }
  if (dayFactor < 0.35) {
    sunColor.lerp(new THREE.Color(0x7ea2eb), 1 - dayFactor / 0.35);
  }

  const hemiSky = new THREE.Color(0x233358).lerp(new THREE.Color(0xb4daff), dayFactor);
  const hemiGround = new THREE.Color(0x131722).lerp(new THREE.Color(0x615749), dayFactor);

  return {
    sky: new THREE.Color((r << 16) | (g << 8) | b),
    fogDensity: 0.0068,
    sunColor,
    // Steady moonlight (0.42) -> daylight (1.55) with continuous curve (no sudden threshold step!)
    sunIntensity: 0.42 + 1.13 * dayFactor,
    hemiSky,
    hemiGround,
    hemiIntensity: 0.42 + 0.52 * dayFactor,
    ambient: 0.24 + 0.16 * dayFactor,
    sunAngle,
    dayFactor,
    isOverworld: true,
  };
}

export class MooWebGLViewer {
  constructor(container, opts = {}) {
    this.container = container;
    this.onHud = opts.onHud || (() => {});
    this.mode = "pov"; // ONLY "pov" | "third"
    this.paused = false;

    this.bundle = null;
    this.atlasW = 512;
    this.atlasH = 576;

    this.chunkData = new Map();
    this.chunkMeshes = new Map();
    this.pendingChunks = new Set();
    this.fetchingChunks = new Set();
    this.desiredRevs = new Map();
    this.lastDim = "";

    this.targetPose = { x: 0, y: 70, z: 0, yaw: 0, pitch: 0, ready: false };
    this.curPose = { x: 0, y: 70, z: 0, yaw: 0, pitch: 0 };
    this.worldMeta = { dim: "overworld", dayTime: 6000, hp: 20, food: 20, online: false };

    // Third-person orbit camera
    this.orbitYaw = 0;
    this.orbitPitch = 20;
    this.orbitDist = 5.5;
    this.dragging = false;
    this.lastMouse = { x: 0, y: 0 };

    // Shadow anchor locked to coarse 16-block cells to guarantee ZERO shadow-texel shimmer/flicker
    this.shadowAnchor = { x: NaN, y: NaN, z: NaN, qTick: -99999 };
    this.atmReady = false;
    this.walkBobPhase = 0;

    this.entityMeshes = new Map();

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
      });
  }

  _initThree() {
    this.scene = new THREE.Scene();
    this.scene.background = new THREE.Color(0x0a0e1c);
    this.scene.fog = new THREE.FogExp2(0x0a0e1c, 0.0068);

    const w = Math.max(1, this.container.clientWidth);
    const h = Math.max(1, this.container.clientHeight);
    this.camera = new THREE.PerspectiveCamera(74, w / h, 0.08, 320);
    this.scene.add(this.camera);

    // First-person right hand viewmodel attached to camera
    this.fpHand = createFirstPersonHand("moo");
    this.camera.add(this.fpHand);

    this.renderer = new THREE.WebGLRenderer({
      antialias: true,
      powerPreference: "high-performance",
    });
    this.renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, 2));
    this.renderer.setSize(w, h);
    this.renderer.outputColorSpace = THREE.SRGBColorSpace;
    this.renderer.toneMapping = THREE.ACESFilmicToneMapping;
    this.renderer.toneMappingExposure = 1.04;
    // Shadows permanently ON
    this.renderer.shadowMap.enabled = true;
    this.renderer.shadowMap.type = THREE.PCFSoftShadowMap;
    this.container.appendChild(this.renderer.domElement);

    // Steady, flicker-free global lighting (NO eye-level PointLight!)
    this.ambientLight = new THREE.AmbientLight(0xffffff, 0.34);
    this.scene.add(this.ambientLight);

    this.hemiLight = new THREE.HemisphereLight(0xb4daff, 0x615749, 0.85);
    this.scene.add(this.hemiLight);

    this.sunLight = new THREE.DirectionalLight(0xfff8eb, 1.4);
    this.sunLight.castShadow = true;
    this.sunLight.shadow.mapSize.width = 2048;
    this.sunLight.shadow.mapSize.height = 2048;
    const d = 64;
    this.sunLight.shadow.camera.left = -d;
    this.sunLight.shadow.camera.right = d;
    this.sunLight.shadow.camera.top = d;
    this.sunLight.shadow.camera.bottom = -d;
    this.sunLight.shadow.camera.near = 1;
    this.sunLight.shadow.camera.far = 240;
    this.sunLight.shadow.bias = -0.0008;
    this.sunLight.shadow.normalBias = 0.045;
    this.scene.add(this.sunLight);
    this.scene.add(this.sunLight.target);

    // Official MC 26.4.1 Sun, Full Moon & Starfield
    this.skyGroup = new THREE.Group();
    const sunTex = loadPixelTexture("/mc/environment/celestial/sun.png");
    this.sunMesh = new THREE.Mesh(
      new THREE.PlaneGeometry(24, 24),
      new THREE.MeshBasicMaterial({
        map: sunTex,
        transparent: true,
        blending: THREE.AdditiveBlending,
        depthWrite: false,
        fog: false,
        side: THREE.DoubleSide,
      })
    );
    this.skyGroup.add(this.sunMesh);

    const moonTex = loadPixelTexture("/mc/environment/celestial/moon/full_moon.png");
    this.moonMesh = new THREE.Mesh(
      new THREE.PlaneGeometry(18, 18),
      new THREE.MeshBasicMaterial({
        map: moonTex,
        transparent: true,
        depthWrite: false,
        fog: false,
        side: THREE.DoubleSide,
      })
    );
    this.skyGroup.add(this.moonMesh);

    const starPos = [];
    for (let i = 0; i < 480; i++) {
      const theta = Math.random() * Math.PI * 2;
      const phi = Math.acos(2 * Math.random() - 1);
      const r = 210;
      starPos.push(
        r * Math.sin(phi) * Math.cos(theta),
        Math.abs(r * Math.cos(phi)) + 6,
        r * Math.sin(phi) * Math.sin(theta)
      );
    }
    const starGeo = new THREE.BufferGeometry();
    starGeo.setAttribute("position", new THREE.Float32BufferAttribute(starPos, 3));
    this.starMat = new THREE.PointsMaterial({ color: 0xffffff, size: 1.5, transparent: true, opacity: 0, fog: false });
    this.skyGroup.add(new THREE.Points(starGeo, this.starMat));
    this.scene.add(this.skyGroup);

    // Blocky Minecraft clouds (fade smoothly at night)
    this.cloudGroup = new THREE.Group();
    this.cloudMat = new THREE.MeshLambertMaterial({ color: 0xffffff, transparent: true, opacity: 0.76, fog: true });
    for (let i = 0; i < 22; i++) {
      const cw = 14 + Math.floor(Math.random() * 22);
      const cd = 12 + Math.floor(Math.random() * 18);
      const cm = new THREE.Mesh(new THREE.BoxGeometry(cw, 3.5, cd), this.cloudMat);
      cm.position.set((Math.random() - 0.5) * 260, 160 + (Math.random() - 0.5) * 5, (Math.random() - 0.5) * 260);
      this.cloudGroup.add(cm);
    }
    this.scene.add(this.cloudGroup);

    // Full 64x64 textured Moo player character (shown in 3rd-person) + floating action bubble
    this.mooAvatar = createPlayerRig("/api/skin?name=moo", "moo", 64, true);
    this.mooBubble = createSpeechBubble();
    this.mooBubble.position.set(0, 2.86, 0);
    this.mooAvatar.add(this.mooBubble);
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
    const [atlasBlob, bundleRes] = await Promise.all([
      fetch("/mc/vanilla_atlas.png?v=20261226b", { credentials: "same-origin" }).then((r) => {
        if (!r.ok) throw new Error(`atlas HTTP ${r.status}`);
        return r.blob();
      }),
      fetch("/mc/vanilla_models.json?v=20261226b", { credentials: "same-origin" }).then((r) => {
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

    const canvas = document.createElement("canvas");
    canvas.width = this.atlasW;
    canvas.height = this.atlasH;
    canvas.getContext("2d").drawImage(img, 0, 0);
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
    // FrontSide prevents camera water-trench bobbing from flashing a dark back-face across the viewport
    this.waterMat = new THREE.MeshStandardMaterial({
      map: tex,
      vertexColors: true,
      transparent: true,
      opacity: 0.76,
      roughness: 0.16,
      metalness: 0.06,
      depthWrite: false,
      side: THREE.FrontSide,
    });
  }

  _bindInput() {
    const dom = this.renderer.domElement;
    dom.addEventListener("pointerdown", (e) => {
      if (this.mode !== "third") return;
      this.dragging = true;
      this.lastMouse = { x: e.clientX, y: e.clientY };
      dom.setPointerCapture(e.pointerId);
    });
    dom.addEventListener("pointermove", (e) => {
      if (!this.dragging || this.mode !== "third") return;
      const dx = e.clientX - this.lastMouse.x;
      const dy = e.clientY - this.lastMouse.y;
      this.lastMouse = { x: e.clientX, y: e.clientY };
      this.orbitYaw += dx * 0.45;
      this.orbitPitch = Math.max(-70, Math.min(80, this.orbitPitch + dy * 0.35));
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
          this.orbitDist = Math.max(2.0, Math.min(28, this.orbitDist + e.deltaY * 0.01));
        }
      },
      { passive: false }
    );
  }

  setMode(mode) {
    this.mode = mode === "third" ? "third" : "pov";
    if (this.mode === "third") {
      this.orbitYaw = this.curPose.yaw + 180;
      this.orbitPitch = 20;
    }
    this.mooAvatar.visible = this.mode === "third";
    this.fpHand.visible = this.mode === "pov";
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
        this._onWorldState(JSON.parse(ev.data));
      } catch (_) {}
    };
  }

  _onWorldState(s) {
    if (!s) return;
    this.worldMeta.dim = s.dim || "overworld";
    this.worldMeta.dayTime = s.dayTime ?? 6000;
    this.worldMeta.hp = s.hp ?? 20;
    this.worldMeta.food = s.food ?? 20;
    this.worldMeta.online = !!s.online;
    if (typeof s.action === "string") {
      updateSpeechBubble(this.mooBubble, s.action);
    }

    if (this.lastDim && this.lastDim !== this.worldMeta.dim) {
      this._clearAllChunks();
      this.atmReady = false;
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
    }

    const seenIds = new Set();
    for (const e of s.entities || []) {
      seenIds.add(e.id);
      let rec = this.entityMeshes.get(e.id);
      if (!rec) {
        const group = createVanillaEntity(e.t, e.name);
        group.position.set(e.x, e.y, e.z);
        group.rotation.y = (-e.yaw * Math.PI) / 180;
        this.scene.add(group);
        rec = { group, target: { x: e.x, y: e.y, z: e.z, yaw: e.yaw, pitch: e.pitch || 0 } };
        this.entityMeshes.set(e.id, rec);
      } else {
        rec.target.x = e.x;
        rec.target.y = e.y;
        rec.target.z = e.z;
        rec.target.yaw = e.yaw;
        rec.target.pitch = e.pitch || 0;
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
                  if (nm.k === 1) continue;
                  if (alpha === 2 && nm.a === 2) continue;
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

    // Cutout plants/leaves cast dappled shadows onto terrain, but do NOT receiveShadow on DoubleSide faces (prevents self-shadow flicker!)
    const mOpaque = buildMesh(buckets.opaque, this.opaqueMat, true, true);
    const mCutout = buildMesh(buckets.cutout, this.cutoutMat, true, false, this.cutoutDepthMat);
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
    const k = !this.atmReady ? 1.0 : Math.min(1, dt * 2.5);
    this.atmReady = true;

    this.scene.background.lerp(atm.sky, k);
    this.scene.fog.color.copy(this.scene.background);
    this.scene.fog.density += (atm.fogDensity - this.scene.fog.density) * k;

    this.ambientLight.intensity += (atm.ambient - this.ambientLight.intensity) * k;
    this.hemiLight.color.lerp(atm.hemiSky, k);
    this.hemiLight.groundColor.lerp(atm.hemiGround, k);
    this.hemiLight.intensity += (atm.hemiIntensity - this.hemiLight.intensity) * k;
    this.sunLight.color.lerp(atm.sunColor, k);
    this.sunLight.intensity += (atm.sunIntensity - this.sunLight.intensity) * k;

    // Lock shadow camera to coarse 16-block cells & quantized 100-tick sun steps -> ZERO shadow map shimmer!
    const sx = Math.round(this.curPose.x / 16) * 16;
    const sy = Math.round(this.curPose.y / 16) * 16;
    const sz = Math.round(this.curPose.z / 16) * 16;
    const qTick = Math.floor(((this.worldMeta.dayTime % 24000) + 24000) % 24000 / 100);

    if (
      sx !== this.shadowAnchor.x ||
      sy !== this.shadowAnchor.y ||
      sz !== this.shadowAnchor.z ||
      qTick !== this.shadowAnchor.qTick
    ) {
      this.shadowAnchor = { x: sx, y: sy, z: sz, qTick };
      const qAngle = ((qTick * 100) / 24000) * Math.PI * 2;
      let lx = Math.cos(qAngle);
      let ly = Math.sin(qAngle);
      let lz = 0.34;
      if (ly < 0) {
        // Moonlight direction at night
        lx = -lx;
        ly = -ly;
        lz = -0.34;
      }
      // Clamp minimum shadow-casting elevation to >= 28 deg to eliminate grazing-angle shadow acne
      ly = Math.max(0.5, ly);
      const len = Math.hypot(lx, ly, lz);
      this.sunLight.target.position.set(sx, sy, sz);
      this.sunLight.position.set(sx + (lx / len) * 96, sy + (ly / len) * 96, sz + (lz / len) * 96);
      this.sunLight.target.updateMatrixWorld();
    }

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
      this.sunMesh.visible = cy > -18;

      this.moonMesh.position.set(-cx, -cy, -cz);
      this.moonMesh.lookAt(this.camera.position);
      this.moonMesh.visible = -cy > -18;

      this.starMat.opacity = Math.max(0, Math.min(0.92, (0.5 - atm.dayFactor) * 2.0));
      this.cloudMat.opacity = 0.22 + 0.56 * atm.dayFactor;

      this.cloudGroup.position.x = Math.floor(this.curPose.x / 260) * 260;
      this.cloudGroup.position.z = Math.floor(this.curPose.z / 260) * 260;
      for (const c of this.cloudGroup.children) {
        c.position.x += dt * 1.2;
        if (c.position.x > 130) c.position.x = -130;
      }
    }
  }

  _updateCamera(dt) {
    const alpha = Math.min(1, dt * 12);
    let mooSpeed = 0;

    if (this.targetPose.ready) {
      const dx = this.targetPose.x - this.curPose.x;
      const dy = this.targetPose.y - this.curPose.y;
      const dz = this.targetPose.z - this.curPose.z;
      const distSq = dx * dx + dy * dy + dz * dz;
      if (distSq > 64) {
        Object.assign(this.curPose, this.targetPose);
      } else {
        mooSpeed = Math.hypot(dx, dz) / Math.max(0.016, dt) * alpha;
        this.curPose.x += dx * alpha;
        this.curPose.y += dy * alpha;
        this.curPose.z += dz * alpha;
        const dyaw = ((this.targetPose.yaw - this.curPose.yaw + 540) % 360) - 180;
        this.curPose.yaw += dyaw * alpha;
        this.curPose.pitch += (this.targetPose.pitch - this.curPose.pitch) * alpha;
      }
    }

    // Animate Moo avatar (3rd-person) & first-person right hand
    this.mooAvatar.position.set(this.curPose.x, this.curPose.y, this.curPose.z);
    this.mooAvatar.rotation.y = (-this.curPose.yaw * Math.PI) / 180;
    animateEntityRig(this.mooAvatar, mooSpeed, this.curPose.pitch, dt);

    if (this.mode === "pov") {
      if (mooSpeed > 0.2) {
        this.walkBobPhase += dt * 9;
        this.fpHand.position.set(
          0.46 + Math.sin(this.walkBobPhase) * 0.025,
          -0.44 + Math.abs(Math.cos(this.walkBobPhase)) * 0.025,
          -0.58
        );
      } else {
        this.fpHand.position.x += (0.46 - this.fpHand.position.x) * Math.min(1, dt * 8);
        this.fpHand.position.y += (-0.44 - this.fpHand.position.y) * Math.min(1, dt * 8);
      }
    }

    // Animate all nearby players & mobs
    for (const rec of this.entityMeshes.values()) {
      const g = rec.group;
      const t = rec.target;
      const edx = t.x - g.position.x;
      const edz = t.z - g.position.z;
      const espeed = Math.hypot(edx, edz) / Math.max(0.016, dt) * alpha;
      g.position.x += edx * alpha;
      g.position.y += (t.y - g.position.y) * alpha;
      g.position.z += edz * alpha;
      const tgtRotY = (-t.yaw * Math.PI) / 180;
      let dRot = ((tgtRotY - g.rotation.y + Math.PI * 3) % (Math.PI * 2)) - Math.PI;
      g.rotation.y += dRot * alpha;
      animateEntityRig(g, espeed, t.pitch || 0, dt);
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
    } else {
      const yr = (this.orbitYaw * Math.PI) / 180;
      const pr = (this.orbitPitch * Math.PI) / 180;
      const cx = this.curPose.x;
      const cy = this.curPose.y + 1.45;
      const cz = this.curPose.z;
      const dx = Math.sin(yr) * Math.cos(pr);
      const dy = Math.sin(pr);
      const dz = -Math.cos(yr) * Math.cos(pr);

      let dist = this.orbitDist;
      const steps = Math.ceil(dist / 0.25);
      for (let i = 1; i <= steps; i++) {
        const t = (i / steps) * dist;
        const wx = Math.floor(cx + dx * t);
        const wy = Math.floor(cy + dy * t);
        const wz = Math.floor(cz + dz * t);
        if (this._isOccluder(wx >> 4, wz >> 4, wx & 15, wy, wz & 15)) {
          dist = Math.max(0.65, t - 0.35);
          break;
        }
      }
      this.camera.position.set(cx + dx * dist, cy + dy * dist, cz + dz * dist);
      this.camera.lookAt(cx, cy, cz);
    }
  }

  _animate() {
    let lastTime = performance.now();
    let lastHud = 0;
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

      if (now - lastHud >= 400) {
        lastHud = now;
        this.onHud({
          dim: this.worldMeta.dim,
          x: Math.floor(this.curPose.x),
          y: Math.floor(this.curPose.y),
          z: Math.floor(this.curPose.z),
          hp: this.worldMeta.hp,
          food: this.worldMeta.food,
          dayTime: this.worldMeta.dayTime,
        });
      }
    };
    requestAnimationFrame(loop);
  }
}
