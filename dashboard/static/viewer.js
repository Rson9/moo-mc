import * as THREE from "/vendor/three.module.min.js";
import {
  loadPixelTexture,
  loadCelestialTexture,
  createPlayerRig,
  createFirstPersonHand,
  updatePlayerIdentity,
  updateHeldItemMesh,
  updatePlayerArmor,
  updateDroppedItemVisual,
  createVanillaEntity,
  animateEntityRig,
  setEntityDamageFlash,
  createSpeechBubble,
  updateSpeechBubble,
} from "/entities.js?v=20261231a";

// 6-face connectivity BFS helpers (matching mesher.worker.js PAIR_BIT)
const BFS_DIRS = [
  [0, 1, 0, 1],  // 0: +Y -> enters neighbor from -Y (1)
  [0, -1, 0, 0], // 1: -Y -> enters neighbor from +Y (0)
  [0, 0, 1, 3],  // 2: +Z -> enters neighbor from -Z (3)
  [0, 0, -1, 2], // 3: -Z -> enters neighbor from +Z (2)
  [1, 0, 0, 5],  // 4: +X -> enters neighbor from -X (5)
  [-1, 0, 0, 4], // 5: -X -> enters neighbor from +X (4)
];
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

// Pre-allocated scratch colors so requestAnimationFrame performs strictly ZERO heap allocations!
const _cSky = new THREE.Color();
const _cZenith = new THREE.Color();
const _cSunset = new THREE.Color(0xff6e32);
const _cSun = new THREE.Color();
const _cHemiSky = new THREE.Color();
const _cHemiGnd = new THREE.Color();
const _cWarmSun = new THREE.Color(0xff944d);
const _cMoonLight = new THREE.Color(0x7ea2eb);
const _cDaySun = new THREE.Color(0xfff8eb);
const _cNightHemiSky = new THREE.Color(0x233358);
const _cDayHemiSky = new THREE.Color(0xb4daff);
const _cNightHemiGnd = new THREE.Color(0x131722);
const _cDayHemiGnd = new THREE.Color(0x615749);

const _atmOut = {
  sky: _cSky,
  zenith: _cZenith,
  sunsetColor: _cSunset,
  warm: 0,
  fogDensity: 0.0068,
  sunColor: _cSun,
  sunIntensity: 1.5,
  hemiSky: _cHemiSky,
  hemiGround: _cHemiGnd,
  hemiIntensity: 0.9,
  ambient: 0.36,
  sunAngle: 0,
  dayFactor: 1,
  isOverworld: true,
};

function computeAtmosphereZeroAlloc(dim, dayTime) {
  if (dim === "the_nether") {
    _cSky.setHex(0x331616);
    _cZenith.setHex(0x220c0c);
    _cSun.setHex(0xffe4d0);
    _cHemiSky.setHex(0xe8cec4);
    _cHemiGnd.setHex(0x785048);
    _atmOut.warm = 0;
    _atmOut.fogDensity = 0.0072;
    _atmOut.sunIntensity = 0.72;
    _atmOut.hemiIntensity = 0.92;
    _atmOut.ambient = 0.56;
    _atmOut.sunAngle = 0.95;
    _atmOut.dayFactor = 0.5;
    _atmOut.isOverworld = false;
    return _atmOut;
  }
  if (dim === "the_end") {
    _cSky.setHex(0x120c1c);
    _cZenith.setHex(0x090510);
    _cSun.setHex(0xc4a8ff);
    _cHemiSky.setHex(0x8f75cc);
    _cHemiGnd.setHex(0x261d38);
    _atmOut.warm = 0;
    _atmOut.fogDensity = 0.009;
    _atmOut.sunIntensity = 0.9;
    _atmOut.hemiIntensity = 0.95;
    _atmOut.ambient = 0.44;
    _atmOut.sunAngle = 1.1;
    _atmOut.dayFactor = 0.2;
    _atmOut.isOverworld = false;
    return _atmOut;
  }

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
  } else if (t < 800) {
    // Gentle sunrise afterglow right after dawn (t = 0..800)
    warm = Math.sin(((800 - t) / 800) * (Math.PI * 0.5)) * 0.55;
  }

  // Horizon sky color (lighter/warmer near horizon)
  const hr = Math.min(255, Math.max(0, Math.round(14 + 160 * dayFactor + 125 * warm)));
  const hg = Math.min(255, Math.max(0, Math.round(20 + 194 * dayFactor + 48 * warm)));
  const hb = Math.min(255, Math.max(0, Math.round(42 + 213 * dayFactor - 48 * warm)));
  _cSky.setRGB(hr / 255, hg / 255, hb / 255, THREE.SRGBColorSpace);

  // Zenith sky color (deeper blue by day, deep indigo-black at night)
  const zr = Math.min(255, Math.max(0, Math.round(4 + 78 * dayFactor + 28 * warm)));
  const zg = Math.min(255, Math.max(0, Math.round(7 + 138 * dayFactor + 14 * warm)));
  const zb = Math.min(255, Math.max(0, Math.round(18 + 230 * dayFactor - 8 * warm)));
  _cZenith.setRGB(zr / 255, zg / 255, zb / 255, THREE.SRGBColorSpace);

  _cSunset.setHex(t >= 11500 && t < 14000 ? 0xff6228 : 0xff9342);
  _atmOut.warm = warm;

  _cSun.copy(_cDaySun);
  if (warm > 0.2) _cSun.lerp(_cWarmSun, Math.min(1, warm * 1.1));
  if (dayFactor < 0.35) _cSun.lerp(_cMoonLight, 1 - dayFactor / 0.35);

  _cHemiSky.copy(_cNightHemiSky).lerp(_cDayHemiSky, dayFactor);
  _cHemiGnd.copy(_cNightHemiGnd).lerp(_cDayHemiGnd, dayFactor);

  _atmOut.fogDensity = 0.0052;
  _atmOut.sunIntensity = 0.42 + 1.13 * dayFactor;
  _atmOut.hemiIntensity = 0.42 + 0.52 * dayFactor;
  _atmOut.ambient = 0.24 + 0.16 * dayFactor;
  _atmOut.sunAngle = sunAngle;
  _atmOut.dayFactor = dayFactor;
  _atmOut.isOverworld = true;
  return _atmOut;
}

function lerpAngleDeg(a, b, t) {
  const diff = ((b - a + 540) % 360) - 180;
  return a + diff * t;
}

export class MooWebGLViewer {
  constructor(container, opts = {}) {
    this.container = container;
    this.onHud = opts.onHud || (() => {});
    this.onChat = opts.onChat || (() => {});
    this.onDamage = opts.onDamage || (() => {});
    this.onSleepFade = opts.onSleepFade || (() => {});
    this.onMeta = opts.onMeta || (() => {});
    this.onLogs = opts.onLogs || (() => {});
    this.onFps = opts.onFps || (() => {});
    this.quality = this._resolveInitialQuality(opts.quality);
    this._shaderTime = { value: 0 };
    this._shaderDayFactor = { value: 1.0 };
    this._postReady = false;
    this._postEnabled = false;
    this.sleepFade = 0;
    this.sleepEyeOffset = 1.62;
    this.mode = "pov"; // "pov" | "third" | "follow" | "free"
    this.paused = false;

    // 16x16x16 section meshes, 15-bit visibility masks & compact 512-byte solid bitmasks
    this.sectionMeshes = new Map(); // "cx,sy,cz" -> THREE.Group
    this.sectionVis = new Map();    // "cx,sy,cz" -> 15-bit connectivity mask
    this.sectionEmitters = new Map(); // "cx,sy,cz" -> Float32Array of torch/lava world coords
    this.solidMasks = new Map();    // "cx,sy,cz" -> Uint8Array(512)
    this.uploadQueue = [];
    this.uploadMap = new Map(); // "cx,sy,cz" -> latest pending message (O(1) deduplication!)
    this.lastDim = "";
    this.lastCamSecKey = "";
    this.occlusionDirty = true;

    // 20Hz Timestamped Interpolation Buffer (110ms playhead eliminates network jitter!)
    this.poseBuffer = []; // [{ ts, x, y, z, yaw, pitch, entities }]
    this.clockOffset = null;
    this.curPose = { x: 0, y: 70, z: 0, yaw: 0, pitch: 0, visYaw: 0, visPitch: 0, ready: false };
    this.worldMeta = {
      dim: "overworld",
      dayTime: 6000,
      hp: 20,
      food: 20,
      exp: 0,
      expLvl: 0,
      air: 300,
      inWater: false,
      rain: 0,
      thunder: 0,
      sleeping: false,
      sneaking: false,
      online: false,
      heldSlot: 0,
      heldItem: "",
      effects: [],
      effectsSig: "",
      inv: null,
      invVer: 0,
    };
    this.interpDelayMs = 155;
    this.lastWsMsgMs = 0;
    this.lastShadowPlayerPos = { x: NaN, y: NaN, z: NaN };
    this.lastOcclusionMs = 0;
    this._occVisited = new Uint8Array(21 * 25 * 21);
    this._occQueue = new Int32Array(21 * 25 * 21 * 5);
    this._occStamp = 0;
    this._emberFireMat = new THREE.MeshBasicMaterial({ color: 0xffaa22, transparent: true, opacity: 0.85 });
    this._emberSmokeMat = new THREE.MeshBasicMaterial({ color: 0x555555, transparent: true, opacity: 0.5 });
    this._breakMats = [0x8b7355, 0x7d7d7d, 0x6b8e23, 0xa08563, 0x5c5c5c].map(
      (c) => new THREE.MeshLambertMaterial({ color: c })
    );
    this.prevHp = 20;
    this.prevExpLvl = 0;
    this.damageFlashUntil = 0;
    this.lastSwingSeq = 0;
    this.swingStartMs = 0;
    this.eating = false;
    this.lastDigTarget = null;
    this.itemManifest = null;
    this.atlasTex = null;
    this.breakParticles = [];
    this.lastEmberSpawn = 0;
    this.lastStepSfx = 0;
    this.sfxMuted = false;
    this.audioCtx = null;

    // Third-person orbit camera with smooth spring-damped collision distance
    this.orbitYaw = 0;
    this.orbitPitch = 20;
    this.orbitDist = 5.5;
    this.curOrbitDist = 5.5;
    this.dragging = false;
    this.lastMouse = { x: 0, y: 0 };

    // Smart behind-the-back chase camera (livestream director cam)
    this.followYaw = 0;
    this.followPitch = 18;
    this.followDist = 5.8;
    this.curFollowDist = 5.8;
    this.followManualYaw = 0;
    this.followManualPitch = 0;
    this.followLastDragMs = 0;
    this.followLookTarget = new THREE.Vector3(0, 71.5, 0);
    this.followLookReady = false;

    // Free-cam (God view): mouse drag / pointer-lock look + WASD/Space/Shift flight
    this.freePos = new THREE.Vector3(0, 74, 0);
    this.freeVel = new THREE.Vector3(0, 0, 0);
    this.freeYaw = 0;
    this.freePitch = -0.35;
    this.freeSpeed = 14;
    this.freeKeys = new Set();

    // Shadow anchor & on-demand shadow update throttling
    this.shadowAnchor = { x: NaN, y: NaN, z: NaN, qTick: -99999 };
    this.shadowDirty = true;
    this.lastShadowRender = 0;
    this.atmReady = false;
    this.walkBobPhase = 0;

    this.entityMeshes = new Map();

    this._initThree();
    this._bindInput();
    this._initAtlasAndWorker();
  }

  _resolveInitialQuality(explicit) {
    const valid = (v) => v === "ultra" || v === "high" || v === "low";
    if (valid(explicit)) return explicit;
    try {
      const qParam = (new URLSearchParams(location.search).get("quality") || "").toLowerCase();
      if (valid(qParam)) return qParam;
      const saved = (localStorage.getItem("moo_quality") || "").toLowerCase();
      if (valid(saved)) return saved;
    } catch (_) {}
    const isMobile = /Mobi|Android|iPhone|iPad/i.test(navigator.userAgent || "");
    const memGB = navigator.deviceMemory || 8;
    if (isMobile || memGB <= 2) return "low";
    // Default to crisp 60fps "high" (1.5x DPR + 1024 shadow, direct WebGL render without heavy 4x MSAA HalfFloat HDR Bloom);
    // "ultra" remains 1-click selectable in topbar and persisted in localStorage.
    return "high";
  }

  _initThree() {
    this.scene = new THREE.Scene();
    this.scene.background = new THREE.Color(0x0a0e1c);
    this.scene.fog = new THREE.FogExp2(0x0a0e1c, 0.0068);

    const w = Math.max(1, this.container.clientWidth);
    const h = Math.max(1, this.container.clientHeight);
    this.camera = new THREE.PerspectiveCamera(74, w / h, 0.08, 320);
    this._updateCameraProjection(w, h);
    this.scene.add(this.camera);

    this.fpHand = createFirstPersonHand("");
    this.camera.add(this.fpHand);
    this.playerName = "";

    const isUltra = this.quality === "ultra";
    const isLow = this.quality === "low";
    const maxDpr = isUltra ? 2.0 : isLow ? 1.0 : 1.5;

    this.renderer = new THREE.WebGLRenderer({
      antialias: !isLow,
      powerPreference: "high-performance",
    });
    this.renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, maxDpr));
    this.renderer.setSize(w, h);
    this.renderer.outputColorSpace = THREE.SRGBColorSpace;
    this.renderer.toneMapping = THREE.ACESFilmicToneMapping;
    this.renderer.toneMappingExposure = 1.06;

    // On-demand shadows: 2048 PCFSoft in Ultra, 1024 PCF in High, disabled in Low
    this.renderer.shadowMap.enabled = !isLow;
    this.renderer.shadowMap.type = isUltra ? THREE.PCFSoftShadowMap : THREE.PCFShadowMap;
    this.renderer.shadowMap.autoUpdate = false;
    this.renderer.shadowMap.needsUpdate = true;
    this.container.appendChild(this.renderer.domElement);

    this.ambientLight = new THREE.AmbientLight(0xffffff, 0.34);
    this.scene.add(this.ambientLight);

    this.hemiLight = new THREE.HemisphereLight(0xb4daff, 0x615749, 0.85);
    this.scene.add(this.hemiLight);

    this.sunLight = new THREE.DirectionalLight(0xfff8eb, 1.45);
    this.sunLight.castShadow = !isLow;
    const shadowSize = isUltra ? 2048 : 1024;
    this.sunLight.shadow.mapSize.width = shadowSize;
    this.sunLight.shadow.mapSize.height = shadowSize;
    const d = isUltra ? 64 : 52;
    this.sunLight.shadow.camera.left = -d;
    this.sunLight.shadow.camera.right = d;
    this.sunLight.shadow.camera.top = d;
    this.sunLight.shadow.camera.bottom = -d;
    this.sunLight.shadow.camera.near = 1;
    this.sunLight.shadow.camera.far = 240;
    this.sunLight.shadow.bias = -0.0005;
    this.sunLight.shadow.normalBias = 0.038;
    this.scene.add(this.sunLight);
    this.scene.add(this.sunLight.target);

    // Official MC 26.4.1 Sky Gradient Dome, Sun, Full Moon & Starfield
    this.skyGroup = new THREE.Group();
    this.skyDomeMat = new THREE.ShaderMaterial({
      side: THREE.BackSide,
      depthWrite: false,
      fog: false,
      uniforms: {
        uZenith: { value: new THREE.Color(0x5292f7) },
        uHorizon: { value: new THREE.Color(0xb7d8ff) },
        uSunset: { value: new THREE.Color(0xff7832) },
        uSunDir: { value: new THREE.Vector3(1, 0.2, 0.2).normalize() },
        uWarm: { value: 0.0 },
      },
      vertexShader: `
        varying vec3 vDir;
        void main() {
          vDir = normalize(position);
          gl_Position = projectionMatrix * modelViewMatrix * vec4(position, 1.0);
        }
      `,
      fragmentShader: `
        uniform vec3 uZenith;
        uniform vec3 uHorizon;
        uniform vec3 uSunset;
        uniform vec3 uSunDir;
        uniform float uWarm;
        varying vec3 vDir;
        void main() {
          vec3 d = normalize(vDir);
          float h = clamp(d.y, 0.0, 1.0);
          float grad = pow(h, 0.55);
          vec3 col = mix(uHorizon, uZenith, grad);
          // Directional sunrise/sunset warm glow along the horizon toward the sun
          float horizonBand = exp(-abs(d.y) * 5.5);
          float sunAlign = max(0.0, dot(normalize(vec3(d.x, 0.0, d.z)), normalize(vec3(uSunDir.x, 0.0, uSunDir.z))));
          float glow = uWarm * horizonBand * (0.28 + 0.72 * pow(sunAlign, 2.5));
          col = mix(col, uSunset, clamp(glow, 0.0, 0.85));
          // Subtle atmospheric solar halo when looking toward the sun
          float sunHalo = pow(max(0.0, dot(d, normalize(uSunDir))), 14.0) * (0.22 + 0.35 * uWarm);
          col += mix(vec3(1.0, 0.94, 0.82), uSunset, uWarm) * sunHalo;
          // Slightly darken below horizon so void doesn't glow unnaturally
          if (d.y < 0.0) {
            col = mix(col, uHorizon * 0.62, clamp(-d.y * 3.0, 0.0, 1.0));
          }
          gl_FragColor = vec4(col, 1.0);
          #include <tonemapping_fragment>
          #include <colorspace_fragment>
        }
      `,
    });
    this.skyDomeMesh = new THREE.Mesh(new THREE.SphereGeometry(245, 24, 16), this.skyDomeMat);
    this.skyDomeMesh.renderOrder = -2;
    this.skyGroup.add(this.skyDomeMesh);

    const sunTex = loadCelestialTexture("/mc/environment/celestial/sun.png");
    this.sunMesh = new THREE.Mesh(
      new THREE.PlaneGeometry(36, 36),
      new THREE.MeshBasicMaterial({
        map: sunTex,
        transparent: true,
        blending: THREE.AdditiveBlending,
        toneMapped: false,
        depthWrite: false,
        fog: false,
        side: THREE.DoubleSide,
      })
    );
    this.skyGroup.add(this.sunMesh);

    const moonTex = loadCelestialTexture("/mc/environment/celestial/moon/full_moon.png");
    this.moonMesh = new THREE.Mesh(
      new THREE.PlaneGeometry(28, 28),
      new THREE.MeshBasicMaterial({
        map: moonTex,
        transparent: true,
        blending: THREE.AdditiveBlending,
        toneMapped: false,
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

    // Blocky Minecraft clouds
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

    // Full 64x64 textured player character + live floating action bubble (skin loaded on first MetaStatus frame)
    this.mooAvatar = createPlayerRig("", "", 64, true);
    this.mooBubble = createSpeechBubble();
    this.mooBubble.position.set(0, 2.86, 0);
    this.mooAvatar.add(this.mooBubble);
    this.mooAvatar.visible = false;
    this.scene.add(this.mooAvatar);

    // Block breaking crack overlay (destroy_stage_0..9) + target block black wireframe outline
    this.crackTextures = [];
    for (let i = 0; i < 10; i++) {
      this.crackTextures.push(loadPixelTexture(`/mc/crack/destroy_stage_${i}.png`));
    }
    this.digMat = new THREE.MeshBasicMaterial({
      map: this.crackTextures[0],
      transparent: true,
      depthWrite: false,
      polygonOffset: true,
      polygonOffsetFactor: -2,
      polygonOffsetUnits: -2,
    });
    this.digBox = new THREE.Mesh(new THREE.BoxGeometry(1.005, 1.005, 1.005), this.digMat);
    this.digBox.visible = false;
    this.digBox.renderOrder = 2;
    this.scene.add(this.digBox);

    this.digOutline = new THREE.LineSegments(
      new THREE.EdgesGeometry(new THREE.BoxGeometry(1.007, 1.007, 1.007)),
      new THREE.LineBasicMaterial({ color: 0x111111, transparent: true, opacity: 0.72 })
    );
    this.digOutline.visible = false;
    this.scene.add(this.digOutline);

    // Lightweight 1-draw-call GPU rain curtain around camera using official MC 26.4.1 rain.png
    this.rainTex = loadPixelTexture("/mc/environment/rain.png");
    this.rainTex.wrapS = THREE.RepeatWrapping;
    this.rainTex.wrapT = THREE.RepeatWrapping;
    this.rainTex.repeat.set(16, 4);
    this.rainMesh = new THREE.Mesh(
      new THREE.CylinderGeometry(11, 11, 24, 16, 1, true),
      new THREE.MeshBasicMaterial({
        map: this.rainTex,
        transparent: true,
        opacity: 0.55,
        depthWrite: false,
        side: THREE.BackSide,
      })
    );
    this.rainMesh.visible = false;
    this.scene.add(this.rainMesh);

    // Lightweight reusable geometry for block break debris & torch ember particles
    this.particleGeo = new THREE.BoxGeometry(0.11, 0.11, 0.11);

    const handleResize = () => {
      const cw = Math.max(1, this.container.clientWidth);
      const ch = Math.max(1, this.container.clientHeight);
      this._updateCameraProjection(cw, ch);
      this.renderer.setSize(cw, ch);
      this._resizePostProcess();
    };
    this._ro = new ResizeObserver(handleResize);
    this._ro.observe(this.container);
    window.addEventListener("orientationchange", () => setTimeout(handleResize, 120));
    if (window.visualViewport) {
      window.visualViewport.addEventListener("resize", handleResize);
    }

    this._initPostProcess();
  }

  // Self-contained Quarter-Res Selective Bloom + WebGL2 4x MSAA HalfFloat HDR + ACES Filmic Grading.
  // Gives Complementary/BSL-style glowing torches, lava, portals, and sunlit water glints at ~0.3ms GPU cost!
  _initPostProcess() {
    try {
      const isWebGL2 = !!(this.renderer.capabilities && this.renderer.capabilities.isWebGL2);
      if (!isWebGL2) return;
      const gl = this.renderer.getContext();
      const hasHalfFloatRender =
        !!gl.getExtension("EXT_color_buffer_half_float") ||
        !!gl.getExtension("EXT_color_buffer_float");
      const rtType = hasHalfFloatRender ? THREE.HalfFloatType : THREE.UnsignedByteType;
      const samples = hasHalfFloatRender ? 4 : 0;

      const size = new THREE.Vector2();
      this.renderer.getDrawingBufferSize(size);
      const rw = Math.max(2, size.x);
      const rh = Math.max(2, size.y);
      const bw = Math.max(2, Math.floor(rw / 4));
      const bh = Math.max(2, Math.floor(rh / 4));

      this._rtScene = new THREE.WebGLRenderTarget(rw, rh, {
        type: rtType,
        minFilter: THREE.LinearFilter,
        magFilter: THREE.LinearFilter,
        depthBuffer: true,
        samples,
      });
      this._rtBloomA = new THREE.WebGLRenderTarget(bw, bh, {
        type: rtType,
        minFilter: THREE.LinearFilter,
        magFilter: THREE.LinearFilter,
        depthBuffer: false,
      });
      this._rtBloomB = new THREE.WebGLRenderTarget(bw, bh, {
        type: rtType,
        minFilter: THREE.LinearFilter,
        magFilter: THREE.LinearFilter,
        depthBuffer: false,
      });

      const fsVert = `
        varying vec2 vUv;
        void main() {
          vUv = uv;
          gl_Position = vec4(position.xy, 0.0, 1.0);
        }
      `;

      this._bloomExtractMat = new THREE.ShaderMaterial({
        depthTest: false,
        depthWrite: false,
        toneMapped: false,
        uniforms: {
          tDiffuse: { value: this._rtScene.texture },
          uThreshold: { value: hasHalfFloatRender ? 0.94 : 0.78 },
        },
        vertexShader: fsVert,
        fragmentShader: `
          uniform sampler2D tDiffuse;
          uniform float uThreshold;
          varying vec2 vUv;
          void main() {
            vec3 c = texture2D(tDiffuse, vUv).rgb;
            float br = max(c.r, max(c.g, c.b));
            float soft = clamp((br - uThreshold + 0.18) / 0.36, 0.0, 1.0);
            soft = soft * soft;
            float contrib = max(br - uThreshold, 0.0) + soft * 0.16;
            gl_FragColor = vec4(c * (contrib / max(br, 0.0001)), 1.0);
          }
        `,
      });

      this._bloomBlurMat = new THREE.ShaderMaterial({
        depthTest: false,
        depthWrite: false,
        toneMapped: false,
        uniforms: {
          tDiffuse: { value: null },
          uDir: { value: new THREE.Vector2(1 / bw, 0) },
        },
        vertexShader: fsVert,
        fragmentShader: `
          uniform sampler2D tDiffuse;
          uniform vec2 uDir;
          varying vec2 vUv;
          void main() {
            vec3 sum = texture2D(tDiffuse, vUv).rgb * 0.227027;
            sum += texture2D(tDiffuse, vUv + uDir * 1.384615).rgb * 0.316216;
            sum += texture2D(tDiffuse, vUv - uDir * 1.384615).rgb * 0.316216;
            sum += texture2D(tDiffuse, vUv + uDir * 3.230769).rgb * 0.070270;
            sum += texture2D(tDiffuse, vUv - uDir * 3.230769).rgb * 0.070270;
            gl_FragColor = vec4(sum, 1.0);
          }
        `,
      });

      this._compositeMat = new THREE.ShaderMaterial({
        depthTest: false,
        depthWrite: false,
        toneMapped: false,
        uniforms: {
          tScene: { value: this._rtScene.texture },
          tBloom: { value: this._rtBloomA.texture },
          uBloomStrength: { value: hasHalfFloatRender ? 0.38 : 0.24 },
          uExposure: { value: 1.06 },
          uLinearInput: { value: 1.0 },
        },
        vertexShader: fsVert,
        fragmentShader: `
          uniform sampler2D tScene;
          uniform sampler2D tBloom;
          uniform float uBloomStrength;
          uniform float uExposure;
          uniform float uLinearInput;
          varying vec2 vUv;

          vec3 acesFilmic(vec3 x) {
            const float a = 2.51;
            const float b = 0.03;
            const float c = 2.43;
            const float d = 0.59;
            const float e = 0.14;
            return clamp((x * (a * x + b)) / (x * (c * x + d) + e), 0.0, 1.0);
          }

          void main() {
            vec3 sceneCol = texture2D(tScene, vUv).rgb;
            vec3 bloomCol = texture2D(tBloom, vUv).rgb;
            vec3 col = sceneCol + bloomCol * uBloomStrength;
            if (uLinearInput > 0.5) {
              col = acesFilmic(col * uExposure);
              // Subtle livestream vibrance boost (richer grass, sky, sunsets without crushing blacks)
              float lum = dot(col, vec3(0.2126, 0.7152, 0.0722));
              col = mix(vec3(lum), col, 1.11);
              col = clamp(col, 0.0, 1.0);
              // Linear -> sRGB
              col = pow(col, vec3(1.0 / 2.2));
            } else {
              float lum = dot(col, vec3(0.2126, 0.7152, 0.0722));
              col = clamp(mix(vec3(lum), col, 1.08), 0.0, 1.0);
            }
            // Ultra-subtle cinema vignette
            vec2 d = vUv - 0.5;
            col *= 1.0 - dot(d, d) * 0.16;
            gl_FragColor = vec4(col, 1.0);
          }
        `,
      });

      this._postCam = new THREE.OrthographicCamera(-1, 1, 1, -1, 0, 1);
      this._postQuad = new THREE.Mesh(new THREE.PlaneGeometry(2, 2), this._compositeMat);
      this._postQuad.frustumCulled = false;
      this._postScene = new THREE.Scene();
      this._postScene.add(this._postQuad);

      this._postReady = true;
      this._postEnabled = this.quality === "ultra";
    } catch (_) {
      this._postReady = false;
      this._postEnabled = false;
    }
  }

  _resizePostProcess() {
    if (!this._postReady || !this._rtScene) return;
    const size = new THREE.Vector2();
    this.renderer.getDrawingBufferSize(size);
    const rw = Math.max(2, size.x);
    const rh = Math.max(2, size.y);
    const bw = Math.max(2, Math.floor(rw / 4));
    const bh = Math.max(2, Math.floor(rh / 4));
    this._rtScene.setSize(rw, rh);
    this._rtBloomA.setSize(bw, bh);
    this._rtBloomB.setSize(bw, bh);
  }

  setQuality(quality) {
    const q = quality === "ultra" || quality === "high" || quality === "low" ? quality : "ultra";
    if (q === this.quality) return;
    this.quality = q;
    try { localStorage.setItem("moo_quality", q); } catch (_) {}

    const isUltra = q === "ultra";
    const isLow = q === "low";
    const maxDpr = isUltra ? 2.0 : isLow ? 1.0 : 1.5;
    const cw = Math.max(1, this.container.clientWidth);
    const ch = Math.max(1, this.container.clientHeight);
    this.renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, maxDpr));
    this.renderer.setSize(cw, ch);

    this.renderer.shadowMap.enabled = !isLow;
    this.renderer.shadowMap.type = isUltra ? THREE.PCFSoftShadowMap : THREE.PCFShadowMap;
    this.sunLight.castShadow = !isLow;
    const shadowSize = isUltra ? 2048 : 1024;
    if (this.sunLight.shadow.mapSize.width !== shadowSize) {
      this.sunLight.shadow.mapSize.width = shadowSize;
      this.sunLight.shadow.mapSize.height = shadowSize;
      if (this.sunLight.shadow.map) {
        this.sunLight.shadow.map.dispose();
        this.sunLight.shadow.map = null;
      }
      const d = isUltra ? 64 : 52;
      this.sunLight.shadow.camera.left = -d;
      this.sunLight.shadow.camera.right = d;
      this.sunLight.shadow.camera.top = d;
      this.sunLight.shadow.camera.bottom = -d;
      this.sunLight.shadow.camera.updateProjectionMatrix();
    }

    this._postEnabled = isUltra && this._postReady;
    this._resizePostProcess();

    const emGain = this._postEnabled ? 1.55 : 1.0;
    if (this.emissiveMat) this.emissiveMat.color.setRGB(emGain, emGain, emGain);
    if (this.emissiveTransMat) this.emissiveTransMat.color.setRGB(emGain, emGain, emGain);
    this.shadowDirty = true;
  }

  _renderFrame() {
    if (!this._postEnabled || !this._postReady) {
      this.renderer.render(this.scene, this.camera);
      return;
    }
    const r = this.renderer;
    const prevTarget = r.getRenderTarget();

    // 1. Render main 3D scene into MSAA HalfFloat HDR render target
    r.setRenderTarget(this._rtScene);
    r.clear();
    r.render(this.scene, this.camera);

    // 2. Extract HDR bright areas (torches, lava, glowstone, portals, sun, water glints) @ 1/4 res
    this._postQuad.material = this._bloomExtractMat;
    r.setRenderTarget(this._rtBloomA);
    r.render(this._postScene, this._postCam);

    // 3. Separable 9-tap Gaussian blur H + V @ 1/4 res
    const bw = Math.max(2, this._rtBloomA.width);
    const bh = Math.max(2, this._rtBloomA.height);
    this._postQuad.material = this._bloomBlurMat;
    this._bloomBlurMat.uniforms.tDiffuse.value = this._rtBloomA.texture;
    this._bloomBlurMat.uniforms.uDir.value.set(1.25 / bw, 0);
    r.setRenderTarget(this._rtBloomB);
    r.render(this._postScene, this._postCam);

    this._bloomBlurMat.uniforms.tDiffuse.value = this._rtBloomB.texture;
    this._bloomBlurMat.uniforms.uDir.value.set(0, 1.25 / bh);
    r.setRenderTarget(this._rtBloomA);
    r.render(this._postScene, this._postCam);

    // 4. Composite HDR scene + soft Bloom + ACES Filmic grading + subtle vignette to screen
    this._postQuad.material = this._compositeMat;
    r.setRenderTarget(prevTarget);
    r.render(this._postScene, this._postCam);
  }

  _updateCameraProjection(cw, ch) {
    const aspect = cw / Math.max(1, ch);
    this.camera.aspect = aspect;
    if (aspect < 1) {
      // Preserve a comfortable ~66° horizontal FOV in portrait instead of tunnel vision
      const targetHFovRad = (66 * Math.PI) / 180;
      const vFovRad = 2 * Math.atan(Math.tan(targetHFovRad / 2) / aspect);
      this.camera.fov = Math.min(96, Math.max(74, (vFovRad * 180) / Math.PI));
    } else {
      this.camera.fov = 74;
    }
    this.camera.updateProjectionMatrix();
  }

  _pickAutoWorkerCount() {
    // Allow explicit URL override (?workers=auto or ?workers=1..8); default is smart adaptive auto!
    try {
      const param = new URLSearchParams(window.location.search).get("workers");
      if (param && param !== "auto") {
        const n = parseInt(param, 10);
        if (Number.isFinite(n) && n >= 1 && n <= 8) return n;
      }
    } catch {}

    const cores = navigator.hardwareConcurrency || 4;
    const memGB = navigator.deviceMemory || 8;
    const isMobile = /Mobi|Android|iPhone|iPad/i.test(navigator.userAgent || "");
    if (isMobile || memGB <= 2 || cores <= 2) return 1;
    if (memGB <= 4 || cores <= 4) return 2;
    // Cap at 3 workers: avoids 7x chunk ArrayBuffer structured-clone & 8x WASM RLE decode storms on 16-core PCs
    return Math.min(3, Math.max(2, Math.floor(cores / 3)));
  }

  async _initAtlasAndWorker() {
    const workerCount = this._pickAutoWorkerCount();
    const workers = [];
    let atlasCols = 32;
    let atlasRows = 36;
    let readyCount = 0;

    const workerReady = new Promise((resolve, reject) => {
      for (let i = 0; i < workerCount; i++) {
        const w = new Worker("/mesher.worker.js?v=20261231b");
        w.onmessage = (ev) => {
          const msg = ev.data;
          if (!msg) return;
          if (msg.type === "ready") {
            atlasCols = msg.atlasCols;
            atlasRows = msg.atlasRows;
            readyCount++;
            if (readyCount === workerCount) resolve();
          } else if (msg.type === "error") {
            reject(new Error(msg.message));
          } else if (msg.type === "sectionMesh" || msg.type === "sectionRemove") {
            const key = `${msg.cx},${msg.sy},${msg.cz}`;
            if (!this.uploadMap.has(key)) {
              this.uploadQueue.push(key);
            }
            this.uploadMap.set(key, msg);
          }
        };
        workers.push(w);
      }
    });

    // Fetch compact binary MOMB v1 (vanilla_models.bin, 173KB zstd), mesher_core.wasm, and vanilla_atlas.png
    // ONCE in parallel and share the ArrayBuffer + compiled WebAssembly.Module with all workers (zero JSON.parse!).
    const [modelsBin, wasmBytes, atlasBlob] = await Promise.all([
      fetch("/mc/vanilla_models.bin?v=20261230g", { credentials: "same-origin" }).then((r) => {
        if (!r.ok) throw new Error(`models HTTP ${r.status}`);
        return r.arrayBuffer();
      }),
      fetch("/mesher_core.wasm?v=20261230g", { credentials: "same-origin" }).then((r) => {
        if (!r.ok) throw new Error(`wasm HTTP ${r.status}`);
        return r.arrayBuffer();
      }),
      fetch("/mc/vanilla_atlas.png?v=20261228a", { credentials: "same-origin" }).then((r) => {
        if (!r.ok) throw new Error(`atlas HTTP ${r.status}`);
        return r.blob();
      }),
    ]);
    let wasmModule = null;
    try {
      wasmModule = await WebAssembly.compile(wasmBytes);
    } catch (_) {}

    // Initialize worker IDs first, then wire direct Worker 0 -> sibling MessageChannels with explicit roles
    for (let i = 0; i < workerCount; i++) {
      workers[i].postMessage({
        type: "init",
        workerId: i,
        workerCount,
        modelsUrl: "/mc/vanilla_models.bin?v=20261230g",
        wasmUrl: "/mesher_core.wasm?v=20261230g",
        modelsBin,
        wasmModule,
        wasmBytes: wasmModule ? null : wasmBytes,
      });
    }
    for (let i = 1; i < workerCount; i++) {
      const ch = new MessageChannel();
      workers[0].postMessage({ type: "peerPort", role: "sender" }, [ch.port1]);
      workers[i].postMessage({ type: "peerPort", role: "receiver" }, [ch.port2]);
    }

    this.workers = workers;
    this.worker = {
      postMessage: (m) => {
        if (m && m.type === "sync") {
          workers[0].postMessage(m);
        } else {
          for (let i = 0; i < workers.length; i++) workers[i].postMessage(m);
        }
      },
    };

    const objUrl = URL.createObjectURL(atlasBlob);
    const img = await new Promise((resolve, reject) => {
      const im = new Image();
      im.onload = () => resolve(im);
      im.onerror = reject;
      im.src = objUrl;
    });
    const canvas = document.createElement("canvas");
    canvas.width = img.width;
    canvas.height = img.height;
    const atlasCtx = canvas.getContext("2d");
    atlasCtx.drawImage(img, 0, 0);
    URL.revokeObjectURL(objUrl);
    this.atlasCtx = atlasCtx;
    this.animSprites = [];
    this.animAtlasImg = null;
    this.animLastTickMs = 0;

    const tex = new THREE.CanvasTexture(canvas);
    tex.magFilter = THREE.NearestFilter;
    tex.minFilter = THREE.NearestFilter;
    tex.generateMipmaps = false;
    tex.colorSpace = THREE.SRGBColorSpace;
    tex.flipY = false;
    tex.needsUpdate = true;
    this.atlasTex = tex;

    // Load official MC 26.4.1 animated block sprite sheet + per-texture mcmeta timings (fire, lava, water, portal, campfire, magma, lantern, seagrass, kelp, etc.)
    Promise.all([
      fetch("/mc/anim_manifest.json?v=20261228a", { credentials: "same-origin" }).then((r) => (r.ok ? r.json() : null)),
      fetch("/mc/anim_atlas.png?v=20261226m", { credentials: "same-origin" })
        .then((r) => (r.ok ? r.blob() : null))
        .then((blob) => {
          if (!blob) return null;
          const u = URL.createObjectURL(blob);
          return new Promise((res) => {
            const im = new Image();
            im.onload = () => {
              URL.revokeObjectURL(u);
              res(im);
            };
            im.onerror = () => {
              URL.revokeObjectURL(u);
              res(null);
            };
            im.src = u;
          });
        }),
    ])
      .then(([manifest, animImg]) => {
        if (!manifest || !manifest.sprites || !animImg) return;
        this.animAtlasImg = animImg;
        this.animSprites = manifest.sprites.map((s) => ({
          row: s.row,
          targets: s.targets,
          frames: s.frames,
          interp: !!s.interp,
          seqIdx: 0,
          subTick: 0,
        }));
      })
      .catch(() => {});

    // Load item & block icon manifest for 1st/3rd-person held items and HUD hotbar/inventory
    fetch("/mc/item_manifest.json?v=20261228a", { credentials: "same-origin" })
      .then((r) => (r.ok ? r.json() : null))
      .then((m) => {
        if (!m) return;
        m.itemSet = new Set(m.items || []);
        m.handheldSet = new Set(m.handheld || []);
        this.itemManifest = m;
        if (this.worldMeta.heldItem) {
          updateHeldItemMesh(this.fpHand, this.worldMeta.heldItem, m, this.atlasTex, true);
          updateHeldItemMesh(this.mooAvatar, this.worldMeta.heldItem, m, this.atlasTex, false);
        }
        this._emitHud();
      })
      .catch(() => {});

    await workerReady;

    // Greedy-meshed opaque material: razor-sharp pixel art up close + 4-tap rotated-grid anti-flicker AA at distance!
    const tileW = (1 / atlasCols).toFixed(8);
    const tileH = (1 / atlasRows).toFixed(8);
    const padU = (0.06 / (atlasCols * 16)).toFixed(8);
    const padV = (0.06 / (atlasRows * 16)).toFixed(8);

    this.opaqueMat = new THREE.MeshLambertMaterial({
      map: tex,
      vertexColors: true,
      alphaTest: 0.45,
      side: THREE.FrontSide,
    });
    this.opaqueMat.onBeforeCompile = (shader) => {
      shader.vertexShader = shader.vertexShader
        .replace(
          "#include <common>",
          "#include <common>\nattribute vec2 aTileOrigin;\nvarying vec2 vTileOrigin;"
        )
        .replace(
          "#include <begin_vertex>",
          "#include <begin_vertex>\nvTileOrigin = aTileOrigin;"
        );
      shader.fragmentShader = shader.fragmentShader
        .replace("#include <common>", "#include <common>\nvarying vec2 vTileOrigin;")
        .replace(
          "#include <map_fragment>",
          `#ifdef USE_MAP
            vec2 mUv = vMapUv;
            vec4 sampledDiffuseColor;
            if (vTileOrigin.x >= 0.0) {
              vec2 tSize = vec2(${tileW}, ${tileH});
              vec2 tPad = vec2(${padU}, ${padV});
              vec2 inner = tSize - 2.0 * tPad;
              vec2 local = fract(vMapUv);
              #if __VERSION__ >= 300 || defined(GL_OES_standard_derivatives)
              vec2 fw = fwidth(vMapUv);
              float footprint = max(fw.x, fw.y);
              if (footprint > 0.045) {
                vec2 d = min(fw * 0.35, vec2(0.24));
                vec2 u0 = vTileOrigin + tPad + fract(local + vec2( d.x * 0.37,  d.y * 0.93)) * inner;
                vec2 u1 = vTileOrigin + tPad + fract(local + vec2(-d.x * 0.93,  d.y * 0.37)) * inner;
                vec2 u2 = vTileOrigin + tPad + fract(local + vec2(-d.x * 0.37, -d.y * 0.93)) * inner;
                vec2 u3 = vTileOrigin + tPad + fract(local + vec2( d.x * 0.93, -d.y * 0.37)) * inner;
                sampledDiffuseColor = 0.25 * (
                  texture2D(map, u0) + texture2D(map, u1) +
                  texture2D(map, u2) + texture2D(map, u3)
                );
              } else {
                mUv = vTileOrigin + tPad + local * inner;
                sampledDiffuseColor = texture2D(map, mUv);
              }
              #else
              mUv = vTileOrigin + tPad + local * inner;
              sampledDiffuseColor = texture2D(map, mUv);
              #endif
            } else {
              sampledDiffuseColor = texture2D(map, mUv);
            }
            diffuseColor *= sampledDiffuseColor;
          #endif`
        );
    };
    this.opaqueMat.customProgramCacheKey = () => `moo-greedy-aa-${atlasCols}x${atlasRows}`;

    this.cutoutMat = new THREE.MeshLambertMaterial({
      map: tex,
      vertexColors: true,
      alphaTest: 0.45,
      side: THREE.FrontSide,
    });
    const emGain = this._postEnabled ? 1.55 : 1.0;
    this.emissiveMat = new THREE.MeshBasicMaterial({
      map: tex,
      color: new THREE.Color(emGain, emGain, emGain),
      vertexColors: true,
      alphaTest: 0.45,
      side: THREE.FrontSide,
      toneMapped: false,
    });
    this.emissiveTransMat = new THREE.MeshBasicMaterial({
      map: tex,
      color: new THREE.Color(emGain, emGain, emGain),
      vertexColors: true,
      transparent: true,
      opacity: 0.80,
      depthWrite: false,
      side: THREE.FrontSide,
      toneMapped: false,
    });
    // BSL/Complementary-inspired animated reflective water shader (world wave ripples + Fresnel sky reflection + sun glints)
    this.waterMat = new THREE.MeshLambertMaterial({
      map: tex,
      vertexColors: true,
      transparent: true,
      opacity: 0.76,
      depthWrite: false,
      side: THREE.FrontSide,
    });
    this.waterMat.onBeforeCompile = (shader) => {
      shader.uniforms.uTime = this._shaderTime;
      shader.uniforms.uHorizon = this.skyDomeMat.uniforms.uHorizon;
      shader.uniforms.uZenith = this.skyDomeMat.uniforms.uZenith;
      shader.uniforms.uSunDir = this.skyDomeMat.uniforms.uSunDir;
      shader.uniforms.uSunColor = { value: this.sunLight.color };
      shader.uniforms.uDayFactor = this._shaderDayFactor;
      shader.vertexShader = shader.vertexShader
        .replace(
          "#include <common>",
          "#include <common>\nvarying vec3 vWaterWPos;"
        )
        .replace(
          "#include <begin_vertex>",
          "#include <begin_vertex>\nvWaterWPos = (modelMatrix * vec4(transformed, 1.0)).xyz;"
        );
      shader.fragmentShader = shader.fragmentShader
        .replace(
          "#include <common>",
          `#include <common>
          uniform float uTime;
          uniform vec3 uHorizon;
          uniform vec3 uZenith;
          uniform vec3 uSunDir;
          uniform vec3 uSunColor;
          uniform float uDayFactor;
          varying vec3 vWaterWPos;`
        )
        .replace(
          "#include <opaque_fragment>",
          `#include <opaque_fragment>
          {
            vec3 viewDir = normalize(cameraPosition - vWaterWPos);
            float wt = uTime * 1.35;
            vec2 wp = vWaterWPos.xz;
            float w1 = sin(wp.x * 1.45 + wt) * cos(wp.y * 1.30 + wt * 0.85);
            float w2 = sin((wp.x - wp.y) * 2.35 - wt * 1.25) * 0.55;
            float w3 = cos((wp.x * 0.80 + wp.y * 1.90) + wt * 0.70) * 0.45;
            vec3 wn = normalize(vec3((w1 + w2) * 0.14, 1.0, (w2 - w3) * 0.14));
            float ndv = clamp(dot(wn, viewDir), 0.0, 1.0);
            float fresnel = 0.08 + 0.82 * pow(1.0 - ndv, 3.2);
            vec3 reflDir = reflect(-viewDir, wn);
            float reflUp = clamp(reflDir.y * 0.85 + 0.15, 0.0, 1.0);
            vec3 skyRefl = mix(uHorizon, uZenith, pow(reflUp, 0.7));
            float sunSpec = pow(max(dot(reflDir, normalize(uSunDir)), 0.0), 64.0) * (1.25 + 1.35 * uDayFactor);
            vec3 glint = uSunColor * sunSpec * (0.40 + 0.60 * uDayFactor);
            vec3 deepWater = gl_FragColor.rgb * (0.90 + 0.13 * (w1 + w3));
            gl_FragColor.rgb = mix(deepWater, skyRefl, fresnel * 0.65) + glint;
            gl_FragColor.a = clamp(mix(0.68, 0.94, fresnel) + sunSpec * 0.25, 0.0, 1.0);
          }`
        );
    };
    this.waterMat.customProgramCacheKey = () => "moo-water-bsl-v1";

    this._connectWS();
    this._animate();
  }

  setMuted(muted) {
    this.sfxMuted = !!muted;
    if (window.MooMcAudio) window.MooMcAudio.setMuted(this.sfxMuted);
  }

  _playSfx(kind) {
    if (this.sfxMuted || this.paused) return;
    if (window.MooMcAudio && window.MooMcAudio.playLocalKind(kind, this.worldMeta.dim)) {
      return;
    }
    try {
      if (!this.audioCtx) {
        const AC = window.AudioContext || window.webkitAudioContext;
        if (!AC) return;
        this.audioCtx = new AC();
      }
      if (this.audioCtx.state === "suspended") return;
      const ctx = this.audioCtx;
      const now = ctx.currentTime;
      const osc = ctx.createOscillator();
      const gain = ctx.createGain();
      osc.connect(gain);
      gain.connect(ctx.destination);
      if (kind === "step") {
        osc.type = "triangle";
        osc.frequency.setValueAtTime(110 + Math.random() * 25, now);
        osc.frequency.exponentialRampToValueAtTime(55, now + 0.045);
        gain.gain.setValueAtTime(0.035, now);
        gain.gain.exponentialRampToValueAtTime(0.001, now + 0.05);
        osc.start(now);
        osc.stop(now + 0.055);
      } else if (kind === "dig") {
        osc.type = "square";
        osc.frequency.setValueAtTime(160 + Math.random() * 40, now);
        osc.frequency.exponentialRampToValueAtTime(80, now + 0.05);
        gain.gain.setValueAtTime(0.03, now);
        gain.gain.exponentialRampToValueAtTime(0.001, now + 0.055);
        osc.start(now);
        osc.stop(now + 0.06);
      } else if (kind === "break") {
        osc.type = "sawtooth";
        osc.frequency.setValueAtTime(240, now);
        osc.frequency.exponentialRampToValueAtTime(65, now + 0.09);
        gain.gain.setValueAtTime(0.06, now);
        gain.gain.exponentialRampToValueAtTime(0.001, now + 0.095);
        osc.start(now);
        osc.stop(now + 0.1);
      } else if (kind === "hurt") {
        osc.type = "sawtooth";
        osc.frequency.setValueAtTime(190, now);
        osc.frequency.exponentialRampToValueAtTime(75, now + 0.14);
        gain.gain.setValueAtTime(0.09, now);
        gain.gain.exponentialRampToValueAtTime(0.001, now + 0.15);
        osc.start(now);
        osc.stop(now + 0.16);
      } else if (kind === "xp") {
        osc.type = "sine";
        osc.frequency.setValueAtTime(880, now);
        osc.frequency.setValueAtTime(1174, now + 0.07);
        gain.gain.setValueAtTime(0.05, now);
        gain.gain.exponentialRampToValueAtTime(0.001, now + 0.18);
        osc.start(now);
        osc.stop(now + 0.19);
      }
    } catch (_) {}
  }

  _bindInput() {
    const dom = this.renderer.domElement;
    dom.style.touchAction = "none";
    const unlockAudio = () => {
      if (this.audioCtx && this.audioCtx.state === "suspended") {
        this.audioCtx.resume().catch(() => {});
      }
    };
    window.addEventListener("pointerdown", unlockAudio, { passive: true });

    const activePointers = new Map();
    let lastPinchDist = 0;
    const pinchDist = () => {
      const pts = Array.from(activePointers.values());
      if (pts.length < 2) return 0;
      return Math.hypot(pts[0].x - pts[1].x, pts[0].y - pts[1].y);
    };

    dom.addEventListener("pointerdown", (e) => {
      if (this.mode !== "third" && this.mode !== "follow" && this.mode !== "free") return;
      if (this.mode === "free" && document.pointerLockElement === dom) return;
      activePointers.set(e.pointerId, { x: e.clientX, y: e.clientY });
      try {
        dom.setPointerCapture(e.pointerId);
      } catch (_) {}
      if (activePointers.size === 1) {
        this.dragging = true;
        this.lastMouse = { x: e.clientX, y: e.clientY };
      } else if (activePointers.size === 2) {
        this.dragging = false;
        lastPinchDist = pinchDist();
      }
    });
    dom.addEventListener("pointermove", (e) => {
      if (this.mode === "free" && document.pointerLockElement === dom) {
        this.freeYaw += (e.movementX || 0) * 0.0028;
        this.freePitch = Math.max(-1.52, Math.min(1.52, this.freePitch - (e.movementY || 0) * 0.0028));
        return;
      }
      if ((this.mode !== "third" && this.mode !== "follow" && this.mode !== "free") || !activePointers.has(e.pointerId)) return;
      activePointers.set(e.pointerId, { x: e.clientX, y: e.clientY });
      if ((this.mode === "third" || this.mode === "follow") && activePointers.size === 2) {
        const dist = pinchDist();
        if (lastPinchDist > 0 && dist > 0) {
          const delta = lastPinchDist - dist;
          if (this.mode === "follow") {
            this.followDist = Math.max(3.0, Math.min(16, this.followDist + delta * 0.04));
          } else {
            this.orbitDist = Math.max(2.0, Math.min(28, this.orbitDist + delta * 0.04));
          }
        }
        lastPinchDist = dist;
        return;
      }
      if (!this.dragging) return;
      const dx = e.clientX - this.lastMouse.x;
      const dy = e.clientY - this.lastMouse.y;
      this.lastMouse = { x: e.clientX, y: e.clientY };
      if (this.mode === "third") {
        this.orbitYaw += dx * 0.45;
        this.orbitPitch = Math.max(-70, Math.min(80, this.orbitPitch + dy * 0.35));
      } else if (this.mode === "follow") {
        this.followManualYaw += dx * 0.45;
        this.followManualPitch = Math.max(-35, Math.min(45, this.followManualPitch + dy * 0.3));
        this.followLastDragMs = performance.now();
      } else if (this.mode === "free") {
        this.freeYaw += dx * 0.0045;
        this.freePitch = Math.max(-1.52, Math.min(1.52, this.freePitch - dy * 0.0038));
      }
    });
    dom.addEventListener("dblclick", () => {
      if (this.mode !== "free") return;
      if (document.pointerLockElement === dom) {
        document.exitPointerLock?.();
      } else {
        dom.requestPointerLock?.();
      }
    });
    const endDrag = (e) => {
      activePointers.delete(e.pointerId);
      if (activePointers.size < 2) lastPinchDist = 0;
      if (activePointers.size === 1) {
        const [rem] = activePointers.values();
        this.dragging = true;
        this.lastMouse = { x: rem.x, y: rem.y };
      } else {
        this.dragging = false;
      }
    };
    dom.addEventListener("pointerup", endDrag);
    dom.addEventListener("pointercancel", endDrag);
    dom.addEventListener(
      "wheel",
      (e) => {
        if (this.mode === "third") {
          e.preventDefault();
          this.orbitDist = Math.max(2.0, Math.min(28, this.orbitDist + e.deltaY * 0.01));
        } else if (this.mode === "follow") {
          e.preventDefault();
          this.followDist = Math.max(3.0, Math.min(16, this.followDist + e.deltaY * 0.008));
        } else if (this.mode === "free") {
          e.preventDefault();
          const factor = e.deltaY < 0 ? 1.15 : 1 / 1.15;
          this.freeSpeed = Math.max(3, Math.min(64, this.freeSpeed * factor));
          this._emitHud();
        }
      },
      { passive: false }
    );

    const isEditable = (el) =>
      !!el && (el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT" || el.isContentEditable);
    const FREE_MOVE_CODES = new Set([
      "KeyW", "KeyS", "KeyA", "KeyD",
      "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight",
      "Space", "ShiftLeft", "ShiftRight",
      "KeyE", "KeyQ", "KeyC",
      "ControlLeft", "ControlRight", "AltLeft", "AltRight",
    ]);
    window.addEventListener("keydown", (e) => {
      if (this.mode !== "free" || this.paused || isEditable(document.activeElement)) return;
      if (e.code === "KeyR" && !e.metaKey && !e.ctrlKey && !e.altKey) {
        this.resetFreeCam(false);
        return;
      }
      if (FREE_MOVE_CODES.has(e.code)) {
        if (e.code === "Space" || e.code.startsWith("Arrow")) e.preventDefault();
        this.freeKeys.add(e.code);
      }
    });
    window.addEventListener("keyup", (e) => {
      this.freeKeys.delete(e.code);
    });
    window.addEventListener("blur", () => {
      this.freeKeys.clear();
    });
  }

  resetFreeCam(fromCurrentCamera = false) {
    const tx = this.curPose.x;
    const ty = this.curPose.y + 1.45;
    const tz = this.curPose.z;
    if (fromCurrentCamera) {
      this.freePos.copy(this.camera.position);
    } else {
      const yawRad = ((this.curPose.yaw + 180) * Math.PI) / 180;
      this.freePos.set(tx + Math.sin(yawRad) * 6.5, ty + 4.2, tz - Math.cos(yawRad) * 6.5);
    }
    const dx = tx - this.freePos.x;
    const dy = ty - this.freePos.y;
    const dz = tz - this.freePos.z;
    const horiz = Math.hypot(dx, dz);
    this.freeYaw = Math.atan2(-dx, dz);
    this.freePitch = Math.max(-1.52, Math.min(1.52, Math.atan2(dy, Math.max(0.001, horiz))));
    this.freeVel.set(0, 0, 0);
  }

  setMode(mode) {
    const prevMode = this.mode;
    if (mode === "third" || mode === "follow" || mode === "free") {
      this.mode = mode;
    } else {
      this.mode = "pov";
    }
    if (prevMode === "free" && this.mode !== "free") {
      this.freeKeys.clear();
      if (document.pointerLockElement === this.renderer.domElement) {
        document.exitPointerLock?.();
      }
    }
    if (this.mode === "third") {
      this.orbitYaw = this.curPose.yaw + 180;
      this.orbitPitch = 20;
      this.curOrbitDist = this.orbitDist;
    } else if (this.mode === "follow") {
      this.followYaw = this.curPose.visYaw;
      this.followPitch = 18;
      this.curFollowDist = this.followDist;
      this.followManualYaw = 0;
      this.followManualPitch = 0;
      this.followLookReady = false;
    } else if (this.mode === "free") {
      this.resetFreeCam(prevMode === "third" || prevMode === "follow");
    }
    this.mooAvatar.visible = this.mode !== "pov";
    this.fpHand.visible = this.mode === "pov";
    this.shadowDirty = true;
    this._emitHud();
  }

  setPlayerName(name) {
    const clean = (name || "").trim();
    if (!clean || clean === this.playerName) return;
    this.playerName = clean;
    updatePlayerIdentity(this.mooAvatar, this.fpHand, clean);
  }

  setPaused(p) {
    this.paused = p;
    if (this.worker) this.worker.postMessage({ type: "paused", value: !!p });
  }

  _connectWS() {
    if (this._ws) {
      try { this._ws.close(); } catch (_) {}
      this._ws = null;
    }
    if (this._wsRetryTimer) {
      clearTimeout(this._wsRetryTimer);
      this._wsRetryTimer = null;
    }
    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const ws = new WebSocket(`${proto}//${location.host}/api/world/ws`);
    ws.binaryType = "arraybuffer";
    this._ws = ws;
    ws.onopen = () => {
      this._wsBackoffMs = 1000;
    };
    ws.onmessage = (ev) => {
      if (!(ev.data instanceof ArrayBuffer) || ev.data.byteLength < 2) return;
      try {
        this._handleWSBinary(ev.data);
      } catch (err) {
        console.error("[ws] binary decode error:", err);
      }
    };
    ws.onclose = () => {
      if (this._ws !== ws) return;
      this._ws = null;
      const delay = Math.min(6000, this._wsBackoffMs || 1000);
      this._wsBackoffMs = Math.min(6000, Math.round(delay * 1.6));
      this._wsRetryTimer = setTimeout(() => this._connectWS(), delay);
    };
    ws.onerror = () => {
      try { ws.close(); } catch (_) {}
    };
  }

  _handleWSBinary(buf) {
    const dv = new DataView(buf);
    const u8 = new Uint8Array(buf);
    const td = this._textDecoder || (this._textDecoder = new TextDecoder("utf-8"));
    let off = 0;
    const rU8 = () => dv.getUint8(off++);
    const rU16 = () => { const v = dv.getUint16(off, true); off += 2; return v; };
    const rI16 = () => { const v = dv.getInt16(off, true); off += 2; return v; };
    const rU32 = () => { const v = dv.getUint32(off, true); off += 4; return v; };
    const rI32 = () => { const v = dv.getInt32(off, true); off += 4; return v; };
    const rI64 = () => {
      const lo = dv.getUint32(off, true);
      const hi = dv.getInt32(off + 4, true);
      off += 8;
      return hi * 4294967296 + lo;
    };
    const rU64 = () => {
      const lo = dv.getUint32(off, true);
      const hi = dv.getUint32(off + 4, true);
      off += 8;
      return hi * 4294967296 + lo;
    };
    const rF32 = () => { const v = dv.getFloat32(off, true); off += 4; return v; };
    const rF64 = () => { const v = dv.getFloat64(off, true); off += 8; return v; };
    const rStr = () => {
      const n = rU16();
      if (n === 0) return "";
      const s = td.decode(u8.subarray(off, off + n));
      off += n;
      return s;
    };
    const rSlot = () => {
      const fl = rU8();
      if ((fl & 1) === 0) return {};
      const n = rStr();
      const c = rU8();
      const d = rU16();
      const m = rU16();
      return { n, c, d, m, e: (fl & 2) !== 0 };
    };

    const frameType = rU8();
    if (frameType === 0x03) {
      // MetaStatus frame (replaces /api/overview polling!)
      const fl = rU8();
      const tps = rF32();
      const username = rStr();
      const action = rStr();
      const stage = rStr();
      const strategy = rStr();
      this.onMeta({
        online: (fl & 1) !== 0,
        tps: (fl & 2) !== 0 ? tps : null,
        username,
        action,
        stage,
        strategy,
      });
      return;
    }

    if (frameType === 0x02) {
      // LogDelta frame (mode=0 snapshot, mode=1 incremental append)
      const mode = rU8();
      const count = rU16();
      const levels = ["SYS", "ACT", "CHAT", "WARN"];
      const entries = new Array(count);
      for (let i = 0; i < count; i++) {
        const tsMs = rI64();
        const lvl = levels[rU8()] || "SYS";
        const msg = rStr();
        entries[i] = { tsMs, level: lvl, msg };
      }
      this.onLogs(mode, entries);
      return;
    }

    if (frameType !== 0x01) return;

    // 0x01 WorldState frame
    const flags = rU16();
    const s = {
      online: (flags & (1 << 0)) !== 0,
      inWater: (flags & (1 << 1)) !== 0,
      sleeping: (flags & (1 << 2)) !== 0,
      eating: (flags & (1 << 3)) !== 0,
      sneaking: (flags & (1 << 11)) !== 0,
      ts: rI64(),
      dayTime: rI64(),
      x: rF64(),
      y: rF64(),
      z: rF64(),
      yaw: rF32(),
      pitch: rF32(),
      hp: rF32(),
      exp: rF32(),
      rain: rF32(),
      thunder: rF32(),
      food: rI32(),
      expLvl: rI32(),
      air: rI32(),
      swingSeq: rU32(),
      heldSlot: rU8(),
      dim: rStr(),
      action: rStr(),
      heldItem: rStr(),
      sleepFacing: (flags & (1 << 2)) !== 0 ? rStr() : "",
      dig: null,
      effects: [],
      inv: null,
      entities: [],
      chat: null,
      sounds: null,
      chunks: null,
      dirty: null,
    };

    if (flags & (1 << 4)) {
      s.dig = { x: rI32(), y: rI32(), z: rI32(), p: rF32() };
    }
    if (flags & (1 << 10)) {
      const n = rU16();
      s.effects = new Array(n);
      for (let i = 0; i < n; i++) s.effects[i] = { n: rStr(), l: rI32() };
    }
    if (flags & (1 << 5)) {
      const armorPts = rU16();
      const hotbar = new Array(9);
      for (let i = 0; i < 9; i++) hotbar[i] = rSlot();
      const main = new Array(27);
      for (let i = 0; i < 27; i++) main[i] = rSlot();
      const armor = new Array(4);
      for (let i = 0; i < 4; i++) armor[i] = rSlot();
      const offhand = rSlot();
      s.inv = { hotbar, main, armor, offhand, armorPts };
    }
    const nEnt = rU16();
    s.entities = new Array(nEnt);
    for (let i = 0; i < nEnt; i++) {
      const id = rI32();
      const ef = rU8();
      const t = rStr();
      const name = rStr();
      const x = rF64();
      const y = rF64();
      const z = rF64();
      const yaw = rF32();
      const pitch = rF32();
      const sleeping = (ef & 1) !== 0;
      const sleepFacing = sleeping ? rStr() : "";
      s.entities[i] = { id, t, name, x, y, z, yaw, pitch, sleeping, sleepFacing };
    }
    if (flags & (1 << 8)) {
      const n = rU16();
      const kinds = ["chat", "self", "sys"];
      s.chat = new Array(n);
      for (let i = 0; i < n; i++) {
        const id = rU64();
        const ts = rI64();
        const kind = kinds[rU8()] || "chat";
        const sender = rStr();
        const text = rStr();
        s.chat[i] = { id, ts, kind, sender, text };
      }
    }
    if (flags & (1 << 9)) {
      const n = rU16();
      s.sounds = new Array(n);
      for (let i = 0; i < n; i++) {
        s.sounds[i] = { n: rStr(), x: rF32(), y: rF32(), z: rF32(), v: rF32(), p: rF32() };
      }
    }
    if (flags & (1 << 6)) {
      const n = rU16();
      const chunks = {};
      for (let i = 0; i < n; i++) {
        const cx = rI32();
        const cz = rI32();
        const rev = rU32();
        chunks[`${cx},${cz}`] = rev;
      }
      s.chunks = chunks;
    }
    if (flags & (1 << 7)) {
      const n = rU16();
      const dirty = new Array(n);
      for (let i = 0; i < n; i++) {
        const cx = rI32();
        const sy = rI16();
        const cz = rI32();
        dirty[i] = `${cx},${sy},${cz}`;
      }
      s.dirty = dirty;
    }

    this._onWorldState(s);
  }

  _onWorldState(s) {
    if (!s) return;
    const now = performance.now();
    if (this.lastWsMsgMs > 0) {
      const gap = now - this.lastWsMsgMs;
      if (gap < 800) {
        const targetDelay = Math.max(140, Math.min(250, gap + 65));
        const rate = targetDelay > this.interpDelayMs ? 0.25 : 0.015;
        this.interpDelayMs += (targetDelay - this.interpDelayMs) * rate;
      }
    }
    this.lastWsMsgMs = now;
    const serverTs = s.ts || Date.now();
    const sampleOffset = now - serverTs;
    if (this.clockOffset === null) {
      this.clockOffset = sampleOffset;
    } else if (sampleOffset < this.clockOffset) {
      // Fast-track downward (lower latency = closer to true clock offset), slow-track upward to ignore spikes
      this.clockOffset += (sampleOffset - this.clockOffset) * 0.2;
    } else {
      this.clockOffset += (sampleOffset - this.clockOffset) * 0.03;
    }

    this.worldMeta.dim = s.dim || "overworld";
    if (window.MooMcAudio) {
      window.MooMcAudio.setDim(this.worldMeta.dim);
      if (!this.sfxMuted && !this.paused && Array.isArray(s.sounds) && s.sounds.length > 0) {
        const px = this.curPose.ready ? this.curPose.x : (s.x || 0);
        const py = this.curPose.ready ? this.curPose.y : (s.y || 0);
        const pz = this.curPose.ready ? this.curPose.z : (s.z || 0);
        for (let i = 0; i < s.sounds.length; i++) {
          const ev = s.sounds[i];
          if (!ev || !ev.n) continue;
          const dx = (ev.x ?? px) - px;
          const dy = (ev.y ?? py) - py;
          const dz = (ev.z ?? pz) - pz;
          const dist = Math.hypot(dx, dy, dz);
          window.MooMcAudio.playEvent(ev.n, ev.v ?? 1, ev.p ?? 1, dist);
        }
      }
    }
    this.worldMeta.dayTime = s.dayTime ?? 6000;
    const newHp = s.hp ?? 20;
    if (this.curPose.ready && newHp < this.prevHp - 0.1) {
      this.damageFlashUntil = now + 280;
      this._playSfx("hurt");
      this.onDamage();
    }
    this.prevHp = newHp;
    this.worldMeta.hp = newHp;
    this.worldMeta.food = s.food ?? 20;
    const newExpLvl = s.expLvl ?? 0;
    if (this.curPose.ready && newExpLvl > this.prevExpLvl) {
      this._playSfx("xp");
    }
    this.prevExpLvl = newExpLvl;
    this.worldMeta.exp = s.exp ?? 0;
    this.worldMeta.expLvl = newExpLvl;
    this.worldMeta.air = s.air ?? 300;
    this.worldMeta.inWater = !!s.inWater;
    this.worldMeta.rain = s.rain ?? 0;
    this.worldMeta.thunder = s.thunder ?? 0;
    this.worldMeta.sleeping = !!s.sleeping;
    this.worldMeta.sneaking = !!s.sneaking;
    this.worldMeta.sleepFacing = s.sleepFacing || "";
    this.worldMeta.online = !!s.online;
    this.eating = !!s.eating;

    let hudChanged = false;
    if (typeof s.heldSlot === "number" && s.heldSlot !== this.worldMeta.heldSlot) {
      this.worldMeta.heldSlot = s.heldSlot;
      hudChanged = true;
    }
    const newHeld = s.heldItem || "";
    if (newHeld !== this.worldMeta.heldItem) {
      this.worldMeta.heldItem = newHeld;
      if (this.itemManifest) {
        updateHeldItemMesh(this.fpHand, newHeld, this.itemManifest, this.atlasTex, true);
        updateHeldItemMesh(this.mooAvatar, newHeld, this.itemManifest, this.atlasTex, false);
      }
      hudChanged = true;
    }
    if (s.inv) {
      this.worldMeta.inv = s.inv;
      this.worldMeta.invVer++;
      updatePlayerArmor(this.mooAvatar, s.inv.armor);
      hudChanged = true;
    }
    const nextEffs = Array.isArray(s.effects) ? s.effects : [];
    let nextEffSig = "";
    for (let i = 0; i < nextEffs.length; i++) {
      nextEffSig += (i ? "," : "") + nextEffs[i].n + ":" + nextEffs[i].l;
    }
    if (nextEffSig !== this.worldMeta.effectsSig) {
      this.worldMeta.effects = nextEffs;
      this.worldMeta.effectsSig = nextEffSig;
      hudChanged = true;
    }
    if (typeof s.swingSeq === "number" && s.swingSeq !== this.lastSwingSeq) {
      if (this.lastSwingSeq !== 0) {
        this.swingStartMs = now;
        this._playSfx("dig");
      }
      this.lastSwingSeq = s.swingSeq;
    }

    // Update block breaking crack overlay (destroy_stage_0..9) + burst debris when broken
    if (s.dig) {
      const stage = Math.max(0, Math.min(9, Math.floor((s.dig.p || 0) * 9.99)));
      this.digMat.map = this.crackTextures[stage];
      this.digMat.needsUpdate = true;
      this.digBox.position.set(s.dig.x + 0.5, s.dig.y + 0.5, s.dig.z + 0.5);
      this.digOutline.position.set(s.dig.x + 0.5, s.dig.y + 0.5, s.dig.z + 0.5);
      this.digBox.visible = true;
      this.digOutline.visible = true;
      this.lastDigTarget = { x: s.dig.x, y: s.dig.y, z: s.dig.z };
    } else {
      if (this.lastDigTarget) {
        this._spawnBreakParticles(this.lastDigTarget.x, this.lastDigTarget.y, this.lastDigTarget.z);
        this._playSfx("break");
        this.lastDigTarget = null;
      }
      this.digBox.visible = false;
      this.digOutline.visible = false;
    }

    if (hudChanged) {
      this._emitHud();
    }
    if (typeof s.action === "string") {
      updateSpeechBubble(this.mooBubble, s.action);
    }

    if (this.lastDim && this.lastDim !== this.worldMeta.dim) {
      this._clearAllSections();
      this.worker.postMessage({ type: "clear" });
      this.atmReady = false;
      this.poseBuffer.length = 0;
    }
    this.lastDim = this.worldMeta.dim;

    // Sync entities and update their smooth interpolation targets (MC mobs update every 3 ticks = 150ms)
    const seenIds = new Set();
    for (const e of s.entities || []) {
      seenIds.add(e.id);
      let group = this.entityMeshes.get(e.id);
      if (!group) {
        group = createVanillaEntity(e.t, e.name, this.itemManifest && this.itemManifest.entityDims);
        if ((e.t === "item" || e.t === "item_frame" || e.t === "glow_item_frame") && e.name && this.itemManifest) {
          updateDroppedItemVisual(group, e.name, this.itemManifest, this.atlasTex);
        }
        group.position.set(e.x, e.y, e.z);
        group.rotation.y = (-e.yaw * Math.PI) / 180;
        if (group.userData.isItemFrame && e.pitch) {
          group.rotation.x = (e.pitch * Math.PI) / 180;
        }
        group.userData.smooth = {
          x: e.x,
          y: e.y,
          z: e.z,
          yaw: e.yaw,
          pitch: e.pitch || 0,
          tx: e.x,
          ty: e.y,
          tz: e.z,
          tyaw: e.yaw,
          tpitch: e.pitch || 0,
          sleeping: !!e.sleeping,
          sleepFacing: e.sleepFacing || "",
          speed: 0,
        };
        this.scene.add(group);
        this.entityMeshes.set(e.id, group);
        this.shadowDirty = true;
      } else {
        if ((e.t === "item" || e.t === "item_frame" || e.t === "glow_item_frame") && e.name && this.itemManifest) {
          updateDroppedItemVisual(group, e.name, this.itemManifest, this.atlasTex);
        }
        const sm = group.userData.smooth;
        if (sm) {
          sm.tx = e.x;
          sm.ty = e.y;
          sm.tz = e.z;
          sm.tyaw = e.yaw;
          sm.tpitch = e.pitch || 0;
          sm.sleeping = !!e.sleeping;
          sm.sleepFacing = e.sleepFacing || "";
        }
      }
    }
    for (const [id, group] of this.entityMeshes.entries()) {
      if (!seenIds.has(id)) {
        this.scene.remove(group);
        group.traverse((child) => {
          if (child.geometry && typeof child.geometry.dispose === "function") {
            child.geometry.dispose();
          }
          if (child.material) {
            const mats = Array.isArray(child.material) ? child.material : [child.material];
            for (const m of mats) {
              if (m && typeof m.dispose === "function") {
                if (m.map && typeof m.map.dispose === "function" && m.map.isCanvasTexture) {
                  m.map.dispose();
                }
                m.dispose();
              }
            }
          }
        });
        this.entityMeshes.delete(id);
        this.shadowDirty = true;
      }
    }

    if (Array.isArray(s.chat) && s.chat.length > 0) {
      this.onChat(s.chat);
    }
    const snap = {
      ts: serverTs,
      x: s.x,
      y: s.y,
      z: s.z,
      yaw: s.yaw,
      pitch: s.pitch,
    };
    this.poseBuffer.push(snap);
    if (this.poseBuffer.length > 24) {
      this.poseBuffer.shift();
    }
    if (!this.curPose.ready) {
      this.curPose.x = s.x;
      this.curPose.y = s.y;
      this.curPose.z = s.z;
      this.curPose.yaw = s.yaw;
      this.curPose.pitch = s.pitch;
      this.curPose.visYaw = s.yaw;
      this.curPose.visPitch = s.pitch;
      this.curPose.ready = true;
    }

    // Forward chunk presence OR fine-grained dirty section keys to Web Worker
    const pcx = Math.floor(s.x) >> 4;
    const pcz = Math.floor(s.z) >> 4;
    if (s.chunks || (s.dirty && s.dirty.length > 0)) {
      this.worker.postMessage({ type: "sync", pcx, pcz, chunks: s.chunks, dirty: s.dirty });
    }
  }

  _clearAllSections() {
    for (const group of this.sectionMeshes.values()) {
      this.scene.remove(group);
      group.traverse((obj) => {
        if (obj.geometry) obj.geometry.dispose();
      });
    }
    this.sectionMeshes.clear();
    this.sectionVis.clear();
    this.sectionEmitters.clear();
    this.solidMasks.clear();
    this.uploadQueue.length = 0;
    this.uploadMap.clear();
    this.occlusionDirty = true;
    this.shadowDirty = true;
  }

  _removeSection(key) {
    this.solidMasks.delete(key);
    this.sectionVis.delete(key);
    this.sectionEmitters.delete(key);
    const prev = this.sectionMeshes.get(key);
    if (prev) {
      this.scene.remove(prev);
      prev.traverse((obj) => {
        if (obj.geometry) obj.geometry.dispose();
      });
      this.sectionMeshes.delete(key);
      this.occlusionDirty = true;
      this.shadowDirty = true;
    }
  }

  // Smooth 60fps-safe upload budget: deduplicate section updates & cap GPU buffer upload to 3.0ms per frame!
  _drainUploadQueue() {
    const startMs = performance.now();
    const pCX = this.curPose.ready ? (Math.floor(this.curPose.x) >> 4) : null;
    const pCZ = this.curPose.ready ? (Math.floor(this.curPose.z) >> 4) : null;
    let budget = this.uploadQueue.length > 32 ? 5 : 3;
    while (budget > 0 && this.uploadQueue.length > 0) {
      if (budget < 3 && performance.now() - startMs > 3.0) break;
      const key = this.uploadQueue.shift();
      const msg = this.uploadMap.get(key);
      if (!msg) continue;
      this.uploadMap.delete(key);
      if (msg.type === "sectionRemove") {
        this._removeSection(key);
        continue;
      }
      if (pCX !== null && (Math.abs(msg.cx - pCX) > 6 || Math.abs(msg.cz - pCZ) > 6)) {
        this._removeSection(key);
        continue;
      }

      budget--;
      this._removeSection(key);
      this.solidMasks.set(key, msg.solidMask);
      this.sectionVis.set(key, msg.visMask ?? 0x7fff);
      if (msg.emitters && msg.emitters.length >= 3) {
        this.sectionEmitters.set(key, msg.emitters);
      }

      const group = new THREE.Group();
      const cx0 = msg.cx * 16;
      const cy0 = msg.sy * 16;
      const cz0 = msg.cz * 16;
      const sphere = new THREE.Sphere(new THREE.Vector3(cx0 + 8, cy0 + 8, cz0 + 8), 14.0);

      const mount = (b, mat, castShadow, receiveShadow) => {
        if (!b) return null;
        const geo = new THREE.BufferGeometry();
        geo.setAttribute("position", new THREE.BufferAttribute(b.pos, 3));
        geo.setAttribute("normal", new THREE.BufferAttribute(b.norm, 3, true));
        geo.setAttribute("uv", new THREE.BufferAttribute(b.uv, 2));
        geo.setAttribute("color", new THREE.BufferAttribute(b.col, 3, true));
        if (b.tileOrigin) {
          geo.setAttribute("aTileOrigin", new THREE.BufferAttribute(b.tileOrigin, 2));
        }
        geo.setIndex(new THREE.BufferAttribute(b.idx, 1));
        geo.boundingSphere = sphere;
        const mesh = new THREE.Mesh(geo, mat);
        mesh.castShadow = castShadow;
        mesh.receiveShadow = receiveShadow;
        mesh.frustumCulled = true;
        return mesh;
      };

      const mOpaque = mount(msg.opaque, this.opaqueMat, true, true);
      // Foliage/grass cutouts skip shadow casting to avoid expensive alpha-discard depth passes on GPU
      const mCutout = mount(msg.cutout, this.cutoutMat, false, false);
      const mEmissive = mount(msg.emissive, this.emissiveMat, false, false);
      const mEmissiveTrans = mount(msg.emissiveTrans, this.emissiveTransMat, false, false);
      const mWater = mount(msg.water, this.waterMat, false, true);

      if (mOpaque) group.add(mOpaque);
      if (mCutout) group.add(mCutout);
      if (mEmissive) group.add(mEmissive);
      if (mEmissiveTrans) {
        mEmissiveTrans.renderOrder = 3;
        group.add(mEmissiveTrans);
      }
      if (mWater) {
        mWater.renderOrder = 2;
        group.add(mWater);
      }

      if (group.children.length > 0) {
        this.scene.add(group);
        this.sectionMeshes.set(key, group);
      }
      this.occlusionDirty = true;
      this.shadowDirty = true;
    }
  }

  // Classic Minecraft ChunkOcclusionGraph BFS using zero-allocation typed arrays (no GC spikes!)
  _updateCaveOcclusion(now) {
    const camCX = Math.floor(this.camera.position.x) >> 4;
    const camSY = Math.floor(this.camera.position.y) >> 4;
    const camCZ = Math.floor(this.camera.position.z) >> 4;
    const camKey = `${camCX},${camSY},${camCZ}`;
    const camMoved = camKey !== this.lastCamSecKey;
    if (!this.occlusionDirty && !camMoved) return;
    if (!camMoved && now - this.lastOcclusionMs < 160) return;
    this.occlusionDirty = false;
    this.lastCamSecKey = camKey;
    this.lastOcclusionMs = now;

    if (this.sectionMeshes.size === 0) return;

    const vis = this._occVisited;
    const q = this._occQueue;
    this._occStamp = (this._occStamp + 1) & 0xff;
    if (this._occStamp === 0) {
      vis.fill(0);
      this._occStamp = 1;
    }
    const stamp = this._occStamp;
    const idxOf = (cx, sy, cz) => {
      const dx = cx - camCX + 10;
      const dy = sy + 4;
      const dz = cz - camCZ + 10;
      if (dx < 0 || dx > 20 || dy < 0 || dy > 24 || dz < 0 || dz > 20) return -1;
      return (dy * 21 + dz) * 21 + dx;
    };

    let qHead = 0;
    let qTail = 0;
    const pushNode = (cx, sy, cz, fromFace, dirsUsed) => {
      const id = idxOf(cx, sy, cz);
      if (id < 0 || vis[id] === stamp) return;
      vis[id] = stamp;
      q[qTail++] = cx;
      q[qTail++] = sy;
      q[qTail++] = cz;
      q[qTail++] = fromFace;
      q[qTail++] = dirsUsed;
    };

    pushNode(camCX, camSY, camCZ, -1, 0);
    if (this.curPose.ready) {
      const pCX = Math.floor(this.curPose.x) >> 4;
      const pSY = Math.floor(this.curPose.y + 1.0) >> 4;
      const pCZ = Math.floor(this.curPose.z) >> 4;
      pushNode(pCX, pSY, pCZ, -1, 0);
    }

    while (qHead < qTail) {
      const ncx0 = q[qHead++];
      const nsy0 = q[qHead++];
      const ncz0 = q[qHead++];
      const fromFace = q[qHead++];
      const dirsUsed = q[qHead++];
      const nk = `${ncx0},${nsy0},${ncz0}`;
      const mask = this.sectionVis.has(nk) ? this.sectionVis.get(nk) : 0x7fff;

      for (let d = 0; d < 6; d++) {
        const opp = BFS_DIRS[d][3];
        if ((dirsUsed & (1 << opp)) !== 0) continue;
        if (fromFace >= 0 && (mask & (1 << PAIR_BIT[fromFace * 6 + d])) === 0) continue;
        pushNode(ncx0 + BFS_DIRS[d][0], nsy0 + BFS_DIRS[d][1], ncz0 + BFS_DIRS[d][2], opp, dirsUsed | (1 << d));
      }
    }

    for (const [key, group] of this.sectionMeshes.entries()) {
      const p1 = key.indexOf(",");
      const p2 = key.indexOf(",", p1 + 1);
      const cx = +key.slice(0, p1);
      const sy = +key.slice(p1 + 1, p2);
      const cz = +key.slice(p2 + 1);
      const id = idxOf(cx, sy, cz);
      group.visible = id >= 0 && vis[id] === stamp;
    }
  }

  _isSolidAt(wx, wy, wz) {
    const mask = this.solidMasks.get(`${wx >> 4},${wy >> 4},${wz >> 4}`);
    if (!mask) return false;
    const cellIdx = ((wy & 15) << 8) | ((wz & 15) << 4) | (wx & 15);
    return (mask[cellIdx >> 3] & (1 << (cellIdx & 7))) !== 0;
  }

  _updateAtmosphere(dt) {
    const atm = computeAtmosphereZeroAlloc(this.worldMeta.dim, this.worldMeta.dayTime);
    const k = !this.atmReady ? 1.0 : Math.min(1, dt * 2.5);
    this.atmReady = true;

    this.scene.background.lerp(atm.sky, k);
    this.scene.fog.color.copy(this.scene.background);
    this.scene.fog.density += (atm.fogDensity - this.scene.fog.density) * k;

    if (this.skyDomeMat) {
      this.skyDomeMat.uniforms.uHorizon.value.lerp(atm.sky, k);
      this.skyDomeMat.uniforms.uZenith.value.lerp(atm.zenith, k);
      this.skyDomeMat.uniforms.uSunset.value.lerp(atm.sunsetColor, k);
      this.skyDomeMat.uniforms.uWarm.value += (atm.warm - this.skyDomeMat.uniforms.uWarm.value) * k;
    }

    this.ambientLight.intensity += (atm.ambient - this.ambientLight.intensity) * k;
    this.hemiLight.color.lerp(atm.hemiSky, k);
    this.hemiLight.groundColor.lerp(atm.hemiGround, k);
    this.hemiLight.intensity += (atm.hemiIntensity - this.hemiLight.intensity) * k;
    this.sunLight.color.lerp(atm.sunColor, k);
    this.sunLight.intensity += (atm.sunIntensity - this.sunLight.intensity) * k;

    const sx = Math.round(this.curPose.x / 16) * 16;
    const sy = Math.round(this.curPose.y / 16) * 16;
    const sz = Math.round(this.curPose.z / 16) * 16;
    const qTick = Math.floor((((this.worldMeta.dayTime % 24000) + 24000) % 24000) / 100);

    if (
      sx !== this.shadowAnchor.x ||
      sy !== this.shadowAnchor.y ||
      sz !== this.shadowAnchor.z ||
      qTick !== this.shadowAnchor.qTick
    ) {
      this.shadowAnchor.x = sx;
      this.shadowAnchor.y = sy;
      this.shadowAnchor.z = sz;
      this.shadowAnchor.qTick = qTick;
      const qAngle = ((qTick * 100) / 24000) * Math.PI * 2;
      let lx = Math.cos(qAngle);
      let ly = Math.sin(qAngle);
      let lz = 0.34;
      if (ly < 0) {
        lx = -lx;
        ly = -ly;
        lz = -0.34;
      }
      ly = Math.max(0.5, ly);
      const len = Math.hypot(lx, ly, lz);
      this.sunLight.target.position.set(sx, sy, sz);
      this.sunLight.position.set(sx + (lx / len) * 96, sy + (ly / len) * 96, sz + (lz / len) * 96);
      this.sunLight.target.updateMatrixWorld();
      this.shadowDirty = true;
    }

    this._shaderDayFactor.value = atm.dayFactor;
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
      if (this.skyDomeMat) {
        this.skyDomeMat.uniforms.uSunDir.value.set(cx, cy, cz).normalize();
      }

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

  _samplePoseBuffer(now, dt) {
    const buf = this.poseBuffer;
    if (buf.length === 0 || this.clockOffset === null) return 0;

    // Adaptive playhead delay (140..250ms) absorbs public internet jitter without starving the buffer
    const renderTs = now - this.clockOffset - this.interpDelayMs;

    // Keep at least 2 snapshots so we can extrapolate briefly on sudden network hiccups
    while (buf.length > 2 && buf[1].ts <= renderTs) {
      buf.shift();
    }

    let a = buf[0];
    let b = buf.length > 1 ? buf[1] : buf[0];
    const span = b.ts - a.ts;
    let t = 0;
    if (span > 0) {
      const rawT = (renderTs - a.ts) / span;
      if (rawT <= 1) {
        t = Math.max(0, rawT);
      } else {
        // Gentle damped extrapolation (up to +80ms) if a packet arrives late so motion never hard-freezes!
        const overMs = Math.min(80, renderTs - b.ts);
        t = 1 + (overMs / Math.max(50, span)) * 0.65;
      }
    }

    const prevX = this.curPose.x;
    const prevZ = this.curPose.z;

    const jumpSq = (b.x - a.x) ** 2 + (b.y - a.y) ** 2 + (b.z - a.z) ** 2;
    if (jumpSq > 64) {
      this.curPose.x = b.x;
      this.curPose.y = b.y;
      this.curPose.z = b.z;
      this.curPose.yaw = b.yaw;
      this.curPose.pitch = b.pitch;
    } else {
      this.curPose.x = a.x + (b.x - a.x) * t;
      this.curPose.y = a.y + (b.y - a.y) * t;
      this.curPose.z = a.z + (b.z - a.z) * t;
      this.curPose.yaw = lerpAngleDeg(a.yaw, b.yaw, Math.min(1, t));
      this.curPose.pitch = a.pitch + (b.pitch - a.pitch) * Math.min(1, t);
    }

    const moved = Math.hypot(this.curPose.x - prevX, this.curPose.z - prevZ);
    const mooSpeed = moved / Math.max(0.008, dt);
    const sdx = this.curPose.x - this.lastShadowPlayerPos.x;
    const sdy = this.curPose.y - this.lastShadowPlayerPos.y;
    const sdz = this.curPose.z - this.lastShadowPlayerPos.z;
    if (!Number.isFinite(sdx) || sdx * sdx + sdy * sdy + sdz * sdz > 0.16) {
      this.lastShadowPlayerPos.x = this.curPose.x;
      this.lastShadowPlayerPos.y = this.curPose.y;
      this.lastShadowPlayerPos.z = this.curPose.z;
      this.shadowDirty = true;
    }

    // Smoothly damp all entities at 60fps to bridge MC's 3-tick (150ms) mob packet cadence
    const safeDt = Math.min(0.1, Math.max(0.001, dt));
    const posAlpha = 1 - Math.exp(-9.5 * safeDt);
    const rotAlpha = 1 - Math.exp(-12.0 * safeDt);
    const spdAlpha = 1 - Math.exp(-10.0 * safeDt);
    for (const group of this.entityMeshes.values()) {
      const sm = group.userData.smooth;
      if (!sm) continue;
      const dx = sm.tx - sm.x;
      const dy = sm.ty - sm.y;
      const dz = sm.tz - sm.z;
      const oldX = sm.x;
      const oldZ = sm.z;
      if (dx * dx + dy * dy + dz * dz > 36) {
        // Teleported > 6 blocks: snap directly
        sm.x = sm.tx;
        sm.y = sm.ty;
        sm.z = sm.tz;
        sm.yaw = sm.tyaw;
        sm.pitch = sm.tpitch;
        sm.speed = 0;
      } else {
        sm.x += dx * posAlpha;
        sm.y += dy * posAlpha;
        sm.z += dz * posAlpha;
        sm.yaw = lerpAngleDeg(sm.yaw, sm.tyaw, rotAlpha);
        sm.pitch += (sm.tpitch - sm.pitch) * rotAlpha;
        const instSpeed = Math.hypot(sm.x - oldX, sm.z - oldZ) / safeDt;
        sm.speed += (instSpeed - sm.speed) * spdAlpha;
      }
      group.position.set(sm.x, sm.y, sm.z);
      group.rotation.y = (-sm.yaw * Math.PI) / 180;
      if (group.userData.isItemFrame) {
        group.rotation.x = (sm.pitch * Math.PI) / 180;
      }
      animateEntityRig(group, sm.speed, sm.pitch, safeDt, 0, !!sm.sleeping, sm.sleepFacing || "");
    }

    return mooSpeed;
  }

  _spawnBreakParticles(bx, by, bz) {
    for (let i = 0; i < 12; i++) {
      const m = new THREE.Mesh(this.particleGeo, this._breakMats[i % this._breakMats.length]);
      m.position.set(
        bx + 0.2 + Math.random() * 0.6,
        by + 0.2 + Math.random() * 0.6,
        bz + 0.2 + Math.random() * 0.6
      );
      this.scene.add(m);
      this.breakParticles.push({
        mesh: m,
        vx: (Math.random() - 0.5) * 3.4,
        vy: 1.5 + Math.random() * 2.6,
        vz: (Math.random() - 0.5) * 3.4,
        life: 0.45 + Math.random() * 0.25,
        maxLife: 0.65,
        baseScale: 1.0,
      });
    }
  }

  _updateParticles(now, dt) {
    // Gently spawn rising flame/smoke embers using shared cached materials (zero GPU material allocations!)
    if (now - this.lastEmberSpawn > 320 && this.breakParticles.length < 24 && this.sectionEmitters.size > 0) {
      this.lastEmberSpawn = now;
      const px = this.curPose.x, py = this.curPose.y, pz = this.curPose.z;
      let spawned = 0;
      for (const arr of this.sectionEmitters.values()) {
        for (let i = 0; i < arr.length; i += 3) {
          const ex = arr[i], ey = arr[i + 1], ez = arr[i + 2];
          const d2 = (ex - px) * (ex - px) + (ey - py) * (ey - py) + (ez - pz) * (ez - pz);
          if (d2 < 24 * 24 && Math.random() < 0.25) {
            const isSmoke = Math.random() < 0.35;
            const m = new THREE.Mesh(this.particleGeo, isSmoke ? this._emberSmokeMat : this._emberFireMat);
            m.scale.set(0.55, 0.55, 0.55);
            m.position.set(ex + (Math.random() - 0.5) * 0.16, ey, ez + (Math.random() - 0.5) * 0.16);
            this.scene.add(m);
            this.breakParticles.push({
              mesh: m,
              vx: (Math.random() - 0.5) * 0.25,
              vy: 0.75 + Math.random() * 0.55,
              vz: (Math.random() - 0.5) * 0.25,
              grav: 0,
              life: 0.55 + Math.random() * 0.3,
              maxLife: 0.85,
              baseScale: 0.55,
            });
            if (++spawned >= 2) break;
          }
        }
        if (spawned >= 2) break;
      }
    }

    for (let i = this.breakParticles.length - 1; i >= 0; i--) {
      const p = this.breakParticles[i];
      p.life -= dt;
      if (p.life <= 0) {
        this.scene.remove(p.mesh);
        this.breakParticles.splice(i, 1);
        continue;
      }
      p.vy -= (p.grav ?? 11.5) * dt;
      p.mesh.position.x += p.vx * dt;
      p.mesh.position.y += p.vy * dt;
      p.mesh.position.z += p.vz * dt;
      p.mesh.rotation.x += dt * 7;
      p.mesh.rotation.y += dt * 6;
      const sc = Math.max(0.05, (p.life / p.maxLife) * (p.baseScale || 1));
      p.mesh.scale.setScalar(sc);
    }
  }

  _emitHud() {
    this.onHud({
      mode: this.mode,
      dim: this.worldMeta.dim,
      x: Math.floor(this.curPose.x),
      y: Math.floor(this.curPose.y),
      z: Math.floor(this.curPose.z),
      camX: Math.floor(this.camera.position.x),
      camY: Math.floor(this.camera.position.y),
      camZ: Math.floor(this.camera.position.z),
      freeSpeed: Math.round(this.freeSpeed),
      hp: this.worldMeta.hp,
      food: this.worldMeta.food,
      exp: this.worldMeta.exp,
      expLvl: this.worldMeta.expLvl,
      air: this.worldMeta.air,
      inWater: this.worldMeta.inWater,
      dayTime: this.worldMeta.dayTime,
      heldSlot: this.worldMeta.heldSlot,
      heldItem: this.worldMeta.heldItem,
      inv: this.worldMeta.inv,
      invVer: this.worldMeta.invVer,
      effects: this.worldMeta.effects,
      manifest: this.itemManifest,
    });
  }

  _tickAnimations(now) {
    if (!this.animAtlasImg || !this.animSprites || this.animSprites.length === 0 || !this.atlasCtx) return;
    if (!this.animLastTickMs) {
      this.animLastTickMs = now;
      return;
    }
    // Throttle animated atlas canvas->GPU texImage2D upload to 10Hz (every 100ms, advancing 2 MC ticks)
    // instead of 20Hz to halve WebGL texture upload stalls while keeping water/fire/lava smooth!
    const elapsed = now - this.animLastTickMs;
    if (elapsed < 100) return;
    const ticks = Math.min(4, Math.floor(elapsed / 50));
    this.animLastTickMs += ticks * 50;
    if (now - this.animLastTickMs > 300) this.animLastTickMs = now;

    const ctx = this.atlasCtx;
    const src = this.animAtlasImg;
    let dirty = false;

    for (let i = 0; i < this.animSprites.length; i++) {
      const sp = this.animSprites[i];
      const frames = sp.frames;
      if (!frames || frames.length <= 1) continue;
      let changed = false;
      for (let t = 0; t < ticks; t++) {
        sp.subTick++;
        const curDur = frames[sp.seqIdx][1] || 1;
        if (sp.subTick >= curDur) {
          sp.subTick = 0;
          sp.seqIdx = (sp.seqIdx + 1) % frames.length;
          changed = true;
        }
      }
      if (!changed) continue;
      dirty = true;
      const curFrame = frames[sp.seqIdx][0];
      const sy = sp.row * 16;
      const sx = curFrame * 16;

      for (let j = 0; j < sp.targets.length; j++) {
        const dx = sp.targets[j][0];
        const dy = sp.targets[j][1];
        ctx.clearRect(dx, dy, 16, 16);
        ctx.drawImage(src, sx, sy, 16, 16, dx, dy, 16, 16);
      }
    }
    if (dirty && this.atlasTex) {
      this.atlasTex.needsUpdate = true;
    }
  }

  _updateCamera(now, dt) {
    this._tickAnimations(now);
    const mooSpeed = this._samplePoseBuffer(now, dt);

    const swingElapsed = now - this.swingStartMs;
    const swingT = swingElapsed >= 0 && swingElapsed < 250 ? swingElapsed / 250 : 0;

    const rotAlpha = 1 - Math.exp(-16 * dt);
    this.curPose.visYaw = lerpAngleDeg(this.curPose.visYaw, this.curPose.yaw, rotAlpha);
    this.curPose.visPitch += (this.curPose.pitch - this.curPose.visPitch) * rotAlpha;

    this.mooAvatar.position.set(this.curPose.x, this.curPose.y, this.curPose.z);
    this.mooAvatar.rotation.y = (-this.curPose.visYaw * Math.PI) / 180;
    animateEntityRig(
      this.mooAvatar,
      mooSpeed,
      this.curPose.visPitch,
      dt,
      swingT,
      this.worldMeta.sleeping,
      this.worldMeta.sleepFacing,
      this.worldMeta.sneaking
    );
    if (this.mooBubble) {
      const targetBubbleY = this.worldMeta.sneaking ? 2.58 : 2.86;
      this.mooBubble.position.y += (targetBubbleY - this.mooBubble.position.y) * Math.min(1, dt * 14);
    }
    setEntityDamageFlash(this.mooAvatar, now < this.damageFlashUntil);
    if (mooSpeed > 1.2 && !this.worldMeta.inWater && now - this.lastStepSfx > 340) {
      this.lastStepSfx = now;
      this._playSfx("step");
    }

    // Authentic Minecraft sleep darkening fade (ramps up over ~4.2s while sleeping, fades out smoothly on wake)
    const targetFade = this.worldMeta.sleeping ? 1.0 : 0.0;
    const fadeRate = this.worldMeta.sleeping ? dt / 4.2 : dt / 0.85;
    const nextFade =
      targetFade > this.sleepFade
        ? Math.min(1.0, this.sleepFade + fadeRate)
        : Math.max(0.0, this.sleepFade - fadeRate);
    if (Math.abs(nextFade - this.sleepFade) > 0.002) {
      this.sleepFade = nextFade;
      this.onSleepFade(this.sleepFade);
    }

    // Update GPU rain curtain around camera when raining
    const rainAmt = this.worldMeta.rain || 0;
    if (rainAmt > 0.05 && this.worldMeta.dim === "overworld") {
      this.rainMesh.visible = true;
      this.rainMesh.position.set(this.camera.position.x, this.camera.position.y, this.camera.position.z);
      this.rainMesh.material.opacity = Math.min(0.62, rainAmt * 0.58);
      this.rainTex.offset.y = (this.rainTex.offset.y + dt * 3.8) % 1;
    } else {
      this.rainMesh.visible = false;
    }

    if (this.mode === "pov") {
      this.fpHand.visible = !this.worldMeta.sleeping;
      const heldKind = (this.fpHand.userData && this.fpHand.userData.heldKind) || "empty";
      // Match Vanilla MC firstperson_righthand: bare arm vs tucked compact handheld tool/item/block in bottom-right corner
      let bx = heldKind === "empty" ? 0.46 : 0.44;
      let by = heldKind === "empty" ? -0.44 : -0.34;
      let bz = heldKind === "empty" ? -0.58 : -0.74;
      let rx = heldKind === "empty" ? -0.55 : 0.0;
      let ry = heldKind === "empty" ? 0.35 : 0.0;
      let rz = heldKind === "empty" ? 0.22 : 0.0;

      if (mooSpeed > 0.2) {
        this.walkBobPhase += dt * 9;
        bx += Math.sin(this.walkBobPhase) * 0.018;
        by += Math.abs(Math.cos(this.walkBobPhase)) * 0.018;
      }
      if (this.eating) {
        const eatBob = Math.sin(now * 0.032) * 0.045;
        bx -= 0.16;
        by += 0.1 + eatBob;
        bz += 0.1;
        rx += 0.32;
      } else if (swingT > 0) {
        const s = Math.sin(swingT * Math.PI);
        bx -= s * 0.18;
        by += s * 0.08;
        bz -= s * 0.16;
        rx -= s * 0.85;
        rz += s * 0.38;
      }
      this.fpHand.position.set(bx, by, bz);
      this.fpHand.rotation.set(rx, ry, rz);

      // Smooth eye height: 1.62 standing vs 1.27 crouching vs 0.22 lying on pillow when sleeping
      const targetEyeOffset = this.worldMeta.sleeping ? 0.22 : this.worldMeta.sneaking ? 1.27 : 1.62;
      this.sleepEyeOffset += (targetEyeOffset - this.sleepEyeOffset) * Math.min(1, dt * 12);

      let camYawDeg = this.curPose.visYaw;
      let camPitchDeg = this.curPose.visPitch;
      if (this.worldMeta.sleeping) {
        // Look outward from pillow toward foot of bed with a slight upward angle like vanilla MC
        const sf = this.worldMeta.sleepFacing;
        if (sf === "north") camYawDeg = 0;
        else if (sf === "south") camYawDeg = 180;
        else if (sf === "east") camYawDeg = 90;
        else if (sf === "west") camYawDeg = -90;
        camPitchDeg = -14;
      }

      const yr = (camYawDeg * Math.PI) / 180;
      const pr = (camPitchDeg * Math.PI) / 180;
      const fx = -Math.sin(yr) * Math.cos(pr);
      const fy = -Math.sin(pr);
      const fz = Math.cos(yr) * Math.cos(pr);
      const ex = this.curPose.x;
      const ey = this.curPose.y + this.sleepEyeOffset;
      const ez = this.curPose.z;
      this.camera.position.set(ex, ey, ez);
      this.camera.lookAt(ex + fx, ey + fy, ez + fz);
    } else if (this.mode === "free") {
      const cy = Math.cos(this.freeYaw);
      const sy = Math.sin(this.freeYaw);
      const cp = Math.cos(this.freePitch);
      const sp = Math.sin(this.freePitch);
      const fx = -sy * cp;
      const fy = sp;
      const fz = cy * cp;
      const rx = -cy;
      const rz = -sy;

      let mx = 0;
      let my = 0;
      let mz = 0;
      if (this.freeKeys.has("KeyW") || this.freeKeys.has("ArrowUp")) {
        mx += fx;
        my += fy;
        mz += fz;
      }
      if (this.freeKeys.has("KeyS") || this.freeKeys.has("ArrowDown")) {
        mx -= fx;
        my -= fy;
        mz -= fz;
      }
      if (this.freeKeys.has("KeyD") || this.freeKeys.has("ArrowRight")) {
        mx += rx;
        mz += rz;
      }
      if (this.freeKeys.has("KeyA") || this.freeKeys.has("ArrowLeft")) {
        mx -= rx;
        mz -= rz;
      }
      if (this.freeKeys.has("Space") || this.freeKeys.has("KeyE")) {
        my += 1;
      }
      if (this.freeKeys.has("ShiftLeft") || this.freeKeys.has("ShiftRight") || this.freeKeys.has("KeyQ") || this.freeKeys.has("KeyC")) {
        my -= 1;
      }

      const len = Math.hypot(mx, my, mz);
      const boost = this.freeKeys.has("ControlLeft") || this.freeKeys.has("ControlRight") || this.freeKeys.has("AltLeft") || this.freeKeys.has("AltRight");
      const speed = this.freeSpeed * (boost ? 2.4 : 1.0);
      const tx = len > 1e-4 ? (mx / len) * speed : 0;
      const ty = len > 1e-4 ? (my / len) * speed : 0;
      const tz = len > 1e-4 ? (mz / len) * speed : 0;

      const damp = Math.min(1, dt * 12);
      this.freeVel.x += (tx - this.freeVel.x) * damp;
      this.freeVel.y += (ty - this.freeVel.y) * damp;
      this.freeVel.z += (tz - this.freeVel.z) * damp;

      this.freePos.x += this.freeVel.x * dt;
      this.freePos.y = Math.max(-96, Math.min(384, this.freePos.y + this.freeVel.y * dt));
      this.freePos.z += this.freeVel.z * dt;

      this.camera.position.copy(this.freePos);
      this.camera.lookAt(this.freePos.x + fx, this.freePos.y + fy, this.freePos.z + fz);
    } else if (this.mode === "follow") {
      const cx = this.curPose.x;
      const cy = this.curPose.y + 1.5;
      const cz = this.curPose.z;

      // Detect whether Moo is indoors/underground (solid ceiling within 6 blocks) to tighten framing.
      let underRoof = false;
      const bx = Math.floor(cx);
      const by = Math.floor(this.curPose.y);
      const bz = Math.floor(cz);
      for (let dy = 2; dy <= 6; dy++) {
        if (this._isSolidAt(bx, by + dy, bz)) {
          underRoof = true;
          break;
        }
      }

      // Gently decay temporary manual drag offset back behind Moo after 3.5s idle.
      if (!this.dragging && now - this.followLastDragMs > 3500) {
        const decay = Math.min(1, dt * 2.2);
        this.followManualYaw += (0 - this.followManualYaw) * decay;
        this.followManualPitch += (0 - this.followManualPitch) * decay;
      }

      const desiredDist = underRoof ? Math.min(this.followDist, 3.8) : this.followDist;
      const desiredPitch = Math.max(-25, Math.min(60, (underRoof ? 12 : 20) + this.followManualPitch));
      const baseYaw = this.curPose.visYaw + this.followManualYaw;

      const probeClear = (yawDeg, pitchDeg, maxD) => {
        const yr = (yawDeg * Math.PI) / 180;
        const pr = (pitchDeg * Math.PI) / 180;
        const dx = Math.sin(yr) * Math.cos(pr);
        const dy = Math.sin(pr);
        const dz = -Math.cos(yr) * Math.cos(pr);
        const steps = Math.ceil(maxD / 0.25);
        for (let i = 1; i <= steps; i++) {
          const s = (i / steps) * maxD;
          if (this._isSolidAt(Math.floor(cx + dx * s), Math.floor(cy + dy * s), Math.floor(cz + dz * s))) {
            return Math.max(0.75, s - 0.35);
          }
        }
        return maxD;
      };

      // If directly behind Moo's back is blocked by a wall, smartly drift to the clearest angle!
      let targetYaw = baseYaw;
      let bestClear = probeClear(baseYaw, desiredPitch, desiredDist);
      if (!this.dragging && bestClear < Math.min(desiredDist * 0.6, 2.6)) {
        const offsets = [-35, 35, -70, 70, -110, 110];
        let bestScore = bestClear;
        for (const off of offsets) {
          const c = probeClear(baseYaw + off, desiredPitch, desiredDist);
          const score = c - Math.abs(off) * 0.012;
          if (score > bestScore + 0.35) {
            bestScore = score;
            bestClear = c;
            targetYaw = baseYaw + off;
          }
        }
      }

      // Shortest-angle smooth damping so head twitches never jitter the livestream camera.
      let yawDiff = ((targetYaw - this.followYaw + 540) % 360) - 180;
      const yawRate = this.dragging ? 12 : (mooSpeed > 0.35 ? 3.4 : 1.7);
      this.followYaw += yawDiff * Math.min(1, dt * yawRate);
      this.followPitch += (desiredPitch - this.followPitch) * Math.min(1, dt * 4.5);

      const finalClear = probeClear(this.followYaw, this.followPitch, desiredDist);
      const distRate = finalClear < this.curFollowDist ? 14 : 4.5;
      this.curFollowDist += (finalClear - this.curFollowDist) * Math.min(1, dt * distRate);

      const yr = (this.followYaw * Math.PI) / 180;
      const pr = (this.followPitch * Math.PI) / 180;
      const dx = Math.sin(yr) * Math.cos(pr);
      const dy = Math.sin(pr);
      const dz = -Math.cos(yr) * Math.cos(pr);

      this.camera.position.set(
        cx + dx * this.curFollowDist,
        cy + dy * this.curFollowDist,
        cz + dz * this.curFollowDist
      );

      // Frame slightly ahead of Moo so both Moo and her target/build stay centered on screen.
      const faceRad = (this.curPose.visYaw * Math.PI) / 180;
      const lookAhead = underRoof ? 0.6 : 1.2;
      const lx = cx - Math.sin(faceRad) * lookAhead;
      const ly = cy + 0.1;
      const lz = cz + Math.cos(faceRad) * lookAhead;
      if (!this.followLookReady) {
        this.followLookTarget.set(lx, ly, lz);
        this.followLookReady = true;
      } else {
        const lk = Math.min(1, dt * 8);
        this.followLookTarget.x += (lx - this.followLookTarget.x) * lk;
        this.followLookTarget.y += (ly - this.followLookTarget.y) * lk;
        this.followLookTarget.z += (lz - this.followLookTarget.z) * lk;
      }
      this.camera.lookAt(this.followLookTarget);
    } else {
      const yr = (this.orbitYaw * Math.PI) / 180;
      const pr = (this.orbitPitch * Math.PI) / 180;
      const cx = this.curPose.x;
      const cy = this.curPose.y + 1.45;
      const cz = this.curPose.z;
      const dx = Math.sin(yr) * Math.cos(pr);
      const dy = Math.sin(pr);
      const dz = -Math.cos(yr) * Math.cos(pr);

      let targetDist = this.orbitDist;
      const steps = Math.ceil(targetDist / 0.25);
      for (let i = 1; i <= steps; i++) {
        const s = (i / steps) * targetDist;
        if (this._isSolidAt(Math.floor(cx + dx * s), Math.floor(cy + dy * s), Math.floor(cz + dz * s))) {
          targetDist = Math.max(0.65, s - 0.35);
          break;
        }
      }
      // Smooth spring damper: pull in quickly on wall contact, ease back out gently (zero camera pop!)
      const rate = targetDist < this.curOrbitDist ? 18 : 6;
      this.curOrbitDist += (targetDist - this.curOrbitDist) * Math.min(1, dt * rate);

      this.camera.position.set(
        cx + dx * this.curOrbitDist,
        cy + dy * this.curOrbitDist,
        cz + dz * this.curOrbitDist
      );
      this.camera.lookAt(cx, cy, cz);
    }
  }

  _animate() {
    let lastTime = performance.now();
    let lastHud = 0;
    let fpsFrames = 0;
    let fpsStart = lastTime;
    const fpsParam = Number(new URLSearchParams(location.search).get("fps")) || 0;
    const minFrameMs = fpsParam > 0 ? 1000 / Math.min(60, Math.max(5, fpsParam)) : 0;
    let lastRender = 0;
    const loop = (now) => {
      requestAnimationFrame(loop);
      if (this.paused || document.hidden) {
        lastTime = now;
        return;
      }
      if (minFrameMs > 0 && now - lastRender < minFrameMs) {
        return;
      }
      lastRender = now;
      const dt = Math.min(0.1, (now - lastTime) / 1000);
      lastTime = now;
      this._shaderTime.value += dt;

      this._drainUploadQueue();
      this._updateCamera(now, dt);
      this._updateParticles(now, dt);
      this._updateCaveOcclusion(now);
      this._updateAtmosphere(dt);

      // On-demand shadow map update (throttled to <= 2Hz when moving, 0Hz when static)
      if (this.renderer.shadowMap.enabled && this.shadowDirty && now - this.lastShadowRender >= 500) {
        this.renderer.shadowMap.needsUpdate = true;
        this.shadowDirty = false;
        this.lastShadowRender = now;
      }

      this._renderFrame();

      fpsFrames++;
      if (now - fpsStart >= 1000) {
        const fps = Math.round((fpsFrames * 1000) / (now - fpsStart));
        fpsFrames = 0;
        fpsStart = now;
        this.onFps(fps);
      }

      if (now - lastHud >= 400) {
        lastHud = now;
        this._emitHud();
      }
    };
    requestAnimationFrame(loop);
  }
}
