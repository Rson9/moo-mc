import * as THREE from "/vendor/three.module.min.js";

const SCALE = 1 / 16; // 16 MC pixels = 1 world block
const UV_INSET = 0.04;
const texCache = new Map();

export function loadPixelTexture(url) {
  if (texCache.has(url)) return texCache.get(url);
  const tex = new THREE.Texture();
  tex.magFilter = THREE.NearestFilter;
  tex.minFilter = THREE.NearestFilter;
  tex.generateMipmaps = false;
  tex.colorSpace = THREE.SRGBColorSpace;
  tex.flipY = false;

  fetch(url, { credentials: "same-origin" })
    .then((r) => {
      if (!r.ok) throw new Error(`HTTP ${r.status}`);
      return r.blob();
    })
    .then((blob) => {
      const objUrl = URL.createObjectURL(blob);
      const img = new Image();
      img.onload = () => {
        const canvas = document.createElement("canvas");
        canvas.width = img.width;
        canvas.height = img.height;
        canvas.getContext("2d").drawImage(img, 0, 0);
        URL.revokeObjectURL(objUrl);
        tex.image = canvas;
        tex.needsUpdate = true;
      };
      img.src = objUrl;
    })
    .catch(() => {});

  texCache.set(url, tex);
  return tex;
}

// Loads a celestial PNG (sun/moon) whose black background is opaque in vanilla MC,
// converting black pixels to transparent alpha so it never renders as a black square.
export function loadCelestialTexture(url) {
  const key = "celestial:" + url;
  if (texCache.has(key)) return texCache.get(key);
  const tex = new THREE.Texture();
  tex.magFilter = THREE.NearestFilter;
  tex.minFilter = THREE.NearestFilter;
  tex.generateMipmaps = false;
  tex.colorSpace = THREE.SRGBColorSpace;
  tex.flipY = false;

  fetch(url, { credentials: "same-origin" })
    .then((r) => {
      if (!r.ok) throw new Error(`HTTP ${r.status}`);
      return r.blob();
    })
    .then((blob) => {
      const objUrl = URL.createObjectURL(blob);
      const img = new Image();
      img.onload = () => {
        const canvas = document.createElement("canvas");
        canvas.width = img.width;
        canvas.height = img.height;
        const ctx = canvas.getContext("2d");
        ctx.drawImage(img, 0, 0);
        URL.revokeObjectURL(objUrl);
        const id = ctx.getImageData(0, 0, canvas.width, canvas.height);
        const d = id.data;
        for (let i = 0; i < d.length; i += 4) {
          const lum = Math.max(d[i], d[i + 1], d[i + 2]);
          d[i + 3] = lum < 14 ? 0 : Math.min(255, Math.round(lum * 1.35));
        }
        ctx.putImageData(id, 0, 0);
        tex.image = canvas;
        tex.needsUpdate = true;
      };
      img.src = objUrl;
    })
    .catch(() => {});

  texCache.set(key, tex);
  return tex;
}

// Builds a BoxGeometry of pixel size (dx, dy, dz) mapped to official Mojang box UV at (u, v) in (texW, texH).
// Local orientation: +Z = Front (face), -Z = Back, -X = Right arm/side, +X = Left arm/side, +Y = Up.
export function mcBox(dx, dy, dz, u, v, texW = 64, texH = 64, inflate = 0) {
  const geo = new THREE.BoxGeometry(
    (dx + inflate * 2) * SCALE,
    (dy + inflate * 2) * SCALE,
    (dz + inflate * 2) * SCALE
  );
  const uv = geo.attributes.uv;

  const setFace = (faceIdx, x1, y1, x2, y2) => {
    const sx = x1 < x2 ? UV_INSET : -UV_INSET;
    const sy = y1 < y2 ? UV_INSET : -UV_INSET;
    const u1 = (x1 + sx) / texW;
    const v1 = (y1 + sy) / texH;
    const u2 = (x2 - sx) / texW;
    const v2 = (y2 - sy) / texH;
    const o = faceIdx * 4;
    // Three.js BoxGeometry vertex order per face (with flipY = false):
    // 0: top-left, 1: top-right, 2: bottom-left, 3: bottom-right
    uv.setXY(o + 0, u1, v1);
    uv.setXY(o + 1, u2, v1);
    uv.setXY(o + 2, u1, v2);
    uv.setXY(o + 3, u2, v2);
  };

  // 0: +X (character Left)
  setFace(0, u + dz + dx, v + dz, u + 2 * dz + dx, v + dz + dy);
  // 1: -X (character Right)
  setFace(1, u, v + dz, u + dz, v + dz + dy);
  // 2: +Y (Top)
  setFace(2, u + dz, v, u + dz + dx, v + dz);
  // 3: -Y (Bottom)
  setFace(3, u + dz + dx, v + dz, u + dz + 2 * dx, v);
  // 4: +Z (Front / Face)
  setFace(4, u + dz, v + dz, u + dz + dx, v + dz + dy);
  // 5: -Z (Back)
  setFace(5, u + 2 * dz + dx, v + dz, u + 2 * dz + 2 * dx, v + dz + dy);

  uv.needsUpdate = true;
  return geo;
}

function makeNameTag(text) {
  const canvas = document.createElement("canvas");
  canvas.width = 256;
  canvas.height = 64;
  const ctx = canvas.getContext("2d");
  ctx.font = "bold 26px monospace";
  const w = Math.min(244, ctx.measureText(text).width + 24);
  ctx.fillStyle = "rgba(10, 12, 16, 0.68)";
  ctx.fillRect((256 - w) / 2, 12, w, 40);
  ctx.fillStyle = "#ffffff";
  ctx.textAlign = "center";
  ctx.textBaseline = "middle";
  ctx.fillText(text, 128, 32);
  const tex = new THREE.CanvasTexture(canvas);
  tex.colorSpace = THREE.SRGBColorSpace;
  const mat = new THREE.SpriteMaterial({ map: tex, transparent: true, depthTest: false });
  const sprite = new THREE.Sprite(mat);
  sprite.scale.set(1.7, 0.42, 1);
  return sprite;
}

// Floating speech/action bubble above Moo's head in 3rd-person view
export function createSpeechBubble() {
  const canvas = document.createElement("canvas");
  canvas.width = 512;
  canvas.height = 112;
  const tex = new THREE.CanvasTexture(canvas);
  tex.colorSpace = THREE.SRGBColorSpace;
  const mat = new THREE.SpriteMaterial({ map: tex, transparent: true, depthTest: false });
  const sprite = new THREE.Sprite(mat);
  sprite.scale.set(3.2, 0.7, 1);
  sprite.visible = false;
  sprite.userData.bubble = { canvas, tex, lastText: "" };
  return sprite;
}

export function updateSpeechBubble(sprite, text) {
  if (!sprite || !sprite.userData.bubble) return;
  const clean = (text || "").trim();
  const b = sprite.userData.bubble;
  if (clean === b.lastText) return;
  b.lastText = clean;

  if (!clean || clean === "初始化中" || clean === "运行中") {
    sprite.visible = false;
    return;
  }

  const { canvas, tex } = b;
  const ctx = canvas.getContext("2d");
  ctx.clearRect(0, 0, canvas.width, canvas.height);

  const label = clean.length > 22 ? clean.slice(0, 21) + "…" : clean;
  ctx.font = '600 28px "PingFang SC", "Microsoft YaHei", sans-serif';
  const textW = ctx.measureText(label).width;
  const padX = 24;
  const boxW = Math.min(canvas.width - 16, Math.max(120, textW + padX * 2));
  const boxH = 56;
  const x = (canvas.width - boxW) / 2;
  const y = 16;
  const r = 14;

  // Rounded speech bubble background
  ctx.fillStyle = "rgba(18, 22, 30, 0.84)";
  ctx.strokeStyle = "rgba(185, 255, 153, 0.55)";
  ctx.lineWidth = 3;
  ctx.beginPath();
  ctx.moveTo(x + r, y);
  ctx.lineTo(x + boxW - r, y);
  ctx.quadraticCurveTo(x + boxW, y, x + boxW, y + r);
  ctx.lineTo(x + boxW, y + boxH - r);
  ctx.quadraticCurveTo(x + boxW, y + boxH, x + boxW - r, y + boxH);
  // Downward pointer triangle
  const cx = canvas.width / 2;
  ctx.lineTo(cx + 12, y + boxH);
  ctx.lineTo(cx, y + boxH + 14);
  ctx.lineTo(cx - 12, y + boxH);
  ctx.lineTo(x + r, y + boxH);
  ctx.quadraticCurveTo(x, y + boxH, x, y + boxH - r);
  ctx.lineTo(x, y + r);
  ctx.quadraticCurveTo(x, y, x + r, y);
  ctx.closePath();
  ctx.fill();
  ctx.stroke();

  // Crisp text
  ctx.fillStyle = "#eaffdf";
  ctx.textAlign = "center";
  ctx.textBaseline = "middle";
  ctx.fillText(label, cx, y + boxH / 2 + 1);

  tex.needsUpdate = true;
  sprite.visible = true;
}

function addPart(parent, geo, mat, px, py, pz, castShadow = true) {
  const m = new THREE.Mesh(geo, mat);
  m.position.set(px * SCALE, py * SCALE, pz * SCALE);
  m.castShadow = castShadow;
  m.receiveShadow = false;
  parent.add(m);
  return m;
}

function pivotPart(parent, geo, mat, pivotX, pivotY, pivotZ, offX, offY, offZ) {
  const piv = new THREE.Group();
  piv.position.set(pivotX * SCALE, pivotY * SCALE, pivotZ * SCALE);
  addPart(piv, geo, mat, offX, offY, offZ);
  parent.add(piv);
  return piv;
}

// Creates a first-person right-hand viewmodel attached to camera (bottom-right corner)
export function createFirstPersonHand(playerName = "") {
  const tex = playerName ? loadPixelTexture(`/api/skin?name=${encodeURIComponent(playerName)}`) : null;
  const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
  const matOverlay = new THREE.MeshLambertMaterial({
    map: tex,
    transparent: true,
    alphaTest: 0.1,
    side: THREE.DoubleSide,
  });

  const holder = new THREE.Group();
  const arm = new THREE.Mesh(mcBox(4, 12, 4, 40, 16, 64, 64, 0), mat);
  const sleeve = new THREE.Mesh(mcBox(4, 12, 4, 40, 32, 64, 64, 0.22), matOverlay);
  holder.add(arm);
  holder.add(sleeve);

  // Classic Minecraft first-person right-hand pose
  holder.position.set(0.46, -0.44, -0.58);
  holder.rotation.set(-0.55, 0.35, 0.22);
  holder.userData.armMeshes = [arm, sleeve];
  holder.userData.handMats = [mat, matOverlay];
  holder.userData.itemSlot = new THREE.Group();
  holder.add(holder.userData.itemSlot);
  holder.userData.heldItemName = "";
  holder.userData.heldKind = "empty"; // "empty" | "handheld" | "item" | "block"
  return holder;
}

function isHandheldTool(name) {
  return (
    name.endsWith("_sword") ||
    name.endsWith("_spear") ||
    name.endsWith("_pickaxe") ||
    name.endsWith("_axe") ||
    name.endsWith("_shovel") ||
    name.endsWith("_hoe") ||
    name === "stick" ||
    name === "blaze_rod" ||
    name === "breeze_rod" ||
    name === "fishing_rod" ||
    name === "carrot_on_a_stick" ||
    name === "warped_fungus_on_a_stick" ||
    name === "trident" ||
    name === "mace" ||
    name === "bow" ||
    name === "crossbow" ||
    name === "spyglass" ||
    name === "shield" ||
    name === "shears" ||
    name === "flint_and_steel" ||
    name === "brush" ||
    name === "debug_stick" ||
    name === "bone" ||
    name === "bamboo"
  );
}

// Updates a hand/arm holder (1st-person or 3rd-person) to render the exact held item sprite or mini 3D block.
export function updateHeldItemMesh(holder, itemName, manifest, atlasTex, isFirstPerson = true) {
  if (!holder || !holder.userData) return;
  const clean = (itemName || "").replace(/^minecraft:/, "");
  if (holder.userData.heldItemName === clean) return;
  holder.userData.heldItemName = clean;
  holder.userData.heldKind = "empty";

  const slot = holder.userData.itemSlot;
  if (!slot) return;
  while (slot.children.length > 0) {
    const ch = slot.children.pop();
    if (ch.geometry) ch.geometry.dispose();
    if (ch.material) {
      if (Array.isArray(ch.material)) ch.material.forEach((m) => m.dispose());
      else ch.material.dispose();
    }
  }

  // Show bare arm when empty-handed in 1st-person
  if (isFirstPerson && holder.userData.armMeshes) {
    for (const am of holder.userData.armMeshes) {
      am.visible = !clean;
    }
  }
  if (!clean || !manifest) return;

  const itemSet = manifest.itemSet;
  if (itemSet && itemSet.has(clean)) {
    const tex = loadPixelTexture(`/mc/item/${clean}.png`);
    const mat = new THREE.MeshBasicMaterial({
      map: tex,
      transparent: true,
      alphaTest: 0.2,
      side: THREE.DoubleSide,
    });
    const handheld = manifest.handheldSet ? manifest.handheldSet.has(clean) : isHandheldTool(clean);
    holder.userData.heldKind = handheld ? "handheld" : "item";
    const sz = isFirstPerson ? (handheld ? 0.42 : 0.34) : (handheld ? 0.42 : 0.32);
    const geo = new THREE.PlaneGeometry(sz, sz);
    // loadPixelTexture uses flipY = false (for mcBox UVs), so flip PlaneGeometry V so handle is at bottom-left and blade/head points up-right.
    // Also mirror U horizontally in 1st-person so handle sits in bottom-right corner and blade/head points up-left toward center like Vanilla MC!
    const uv = geo.attributes.uv;
    for (let i = 0; i < uv.count; i++) {
      if (isFirstPerson) uv.setX(i, 1 - uv.getX(i));
      uv.setY(i, 1 - uv.getY(i));
    }
    uv.needsUpdate = true;
    const mesh = new THREE.Mesh(geo, mat);
    if (isFirstPerson) {
      if (handheld) {
        mesh.position.set(0.0, 0.0, 0.0);
        mesh.rotation.set(0.18, -0.78, 0.22);
      } else {
        mesh.position.set(0.0, -0.02, 0.0);
        mesh.rotation.set(0.12, -0.45, 0.08);
      }
    } else {
      mesh.position.set(0, -0.56, 0.22);
      mesh.rotation.set(-0.35, Math.PI / 2, -0.18);
    }
    slot.add(mesh);
    return;
  }

  // Block item: render a crisp textured mini 3D block cube from the vanilla atlas at classic 45-deg isometric angle!
  const tile = manifest.blockTiles ? manifest.blockTiles[clean] : -1;
  if (tile >= 0 && atlasTex) {
    holder.userData.heldKind = "block";
    const cols = manifest.atlasCols || 32;
    const rows = manifest.atlasRows || 36;
    const col = tile % cols;
    const row = Math.floor(tile / cols);
    const u0 = (col + 0.01) / cols;
    const u1 = (col + 0.99) / cols;
    const v0 = (row + 0.01) / rows;
    const v1 = (row + 0.99) / rows;
    const sz = isFirstPerson ? 0.27 : 0.22;
    const geo = new THREE.BoxGeometry(sz, sz, sz);
    const uv = geo.attributes.uv;
    for (let f = 0; f < 6; f++) {
      const o = f * 4;
      uv.setXY(o + 0, u0, v0);
      uv.setXY(o + 1, u1, v0);
      uv.setXY(o + 2, u0, v1);
      uv.setXY(o + 3, u1, v1);
    }
    uv.needsUpdate = true;
    const mat = new THREE.MeshLambertMaterial({ map: atlasTex, alphaTest: 0.4 });
    const mesh = new THREE.Mesh(geo, mat);
    if (isFirstPerson) {
      mesh.position.set(0.0, -0.02, 0.0);
      mesh.rotation.set(0.15, Math.PI / 4, 0.0);
    } else {
      mesh.position.set(0, -0.54, 0.18);
      mesh.rotation.set(0.2, Math.PI / 4, 0);
    }
    slot.add(mesh);
  }
}

// Creates a full 64x64 Minecraft player or humanoid mob with articulated head, arms, legs, and outer skin layer.
export function createPlayerRig(skinUrl, label, texH = 64, hasOuterLayer = true) {
  const tex = skinUrl ? loadPixelTexture(skinUrl) : null;
  const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
  const matOuter = new THREE.MeshLambertMaterial({
    map: tex,
    transparent: true,
    alphaTest: 0.1,
    side: THREE.DoubleSide,
  });

  const root = new THREE.Group();

  // Head pivot at neck (y = 24px = 1.5 blocks)
  const headPivot = new THREE.Group();
  headPivot.position.set(0, 24 * SCALE, 0);
  addPart(headPivot, mcBox(8, 8, 8, 0, 0, 64, texH, 0), mat, 0, 4, 0);
  addPart(headPivot, mcBox(8, 8, 8, 32, 0, 64, texH, 0.45), matOuter, 0, 4, 0, false);
  root.add(headPivot);

  // Torso pivot at waist (y = 12px) so crouching tilts body + armor forward cleanly like Vanilla MC
  const torsoPivot = new THREE.Group();
  torsoPivot.position.set(0, 12 * SCALE, 0);
  addPart(torsoPivot, mcBox(8, 12, 4, 16, 16, 64, texH, 0), mat, 0, 6, 0);
  if (hasOuterLayer && texH === 64) {
    addPart(torsoPivot, mcBox(8, 12, 4, 16, 32, 64, 64, 0.25), matOuter, 0, 6, 0, false);
  }
  root.add(torsoPivot);

  // Right arm (-X) & Left arm (+X)
  const rightArm = pivotPart(root, mcBox(4, 12, 4, 40, 16, 64, texH, 0), mat, -6, 22, 0, 0, -4, 0);
  const leftArmU = texH === 64 ? 32 : 40;
  const leftArmV = texH === 64 ? 48 : 16;
  const leftArm = pivotPart(root, mcBox(4, 12, 4, leftArmU, leftArmV, 64, texH, 0), mat, 6, 22, 0, 0, -4, 0);
  if (hasOuterLayer && texH === 64) {
    addPart(rightArm, mcBox(4, 12, 4, 40, 32, 64, 64, 0.25), matOuter, 0, -4, 0, false);
    addPart(leftArm, mcBox(4, 12, 4, 48, 48, 64, 64, 0.25), matOuter, 0, -4, 0, false);
  }

  // Right leg (-X) & Left leg (+X)
  const rightLeg = pivotPart(root, mcBox(4, 12, 4, 0, 16, 64, texH, 0), mat, -2, 12, 0, 0, -6, 0);
  const leftLegU = texH === 64 ? 16 : 0;
  const leftLegV = texH === 64 ? 48 : 16;
  const leftLeg = pivotPart(root, mcBox(4, 12, 4, leftLegU, leftLegV, 64, texH, 0), mat, 2, 12, 0, 0, -6, 0);
  if (hasOuterLayer && texH === 64) {
    addPart(rightLeg, mcBox(4, 12, 4, 0, 32, 64, 64, 0.25), matOuter, 0, -6, 0, false);
    addPart(leftLeg, mcBox(4, 12, 4, 0, 48, 64, 64, 0.25), matOuter, 0, -6, 0, false);
  }

  if (label) {
    const tag = makeNameTag(label);
    tag.position.y = 2.3;
    root.add(tag);
    root.userData.nameTag = tag;
  }

  // Attach 3D worn armor layers (initially hidden, toggled dynamically by updatePlayerArmor)
  const makeArmorMat = () =>
    new THREE.MeshLambertMaterial({
      transparent: true,
      alphaTest: 0.1,
      side: THREE.DoubleSide,
    });
  const helmMat = makeArmorMat();
  const chestMat = makeArmorMat();
  const legsMat = makeArmorMat();
  const bootsMat = makeArmorMat();

  const armorHead = addPart(headPivot, mcBox(8, 8, 8, 0, 0, 64, 32, 0.92), helmMat, 0, 4, 0, false);
  const armorChestBody = addPart(torsoPivot, mcBox(8, 12, 4, 16, 16, 64, 32, 0.85), chestMat, 0, 6, 0, false);
  const armorChestRArm = addPart(rightArm, mcBox(4, 12, 4, 40, 16, 64, 32, 0.82), chestMat, 0, -4, 0, false);
  const armorChestLArm = addPart(leftArm, mcBox(4, 12, 4, 40, 16, 64, 32, 0.82), chestMat, 0, -4, 0, false);
  const armorLegsBody = addPart(torsoPivot, mcBox(8, 12, 4, 16, 16, 64, 32, 0.52), legsMat, 0, 6, 0, false);
  const armorLegsR = addPart(rightLeg, mcBox(4, 12, 4, 0, 16, 64, 32, 0.52), legsMat, 0, -6, 0, false);
  const armorLegsL = addPart(leftLeg, mcBox(4, 12, 4, 0, 16, 64, 32, 0.52), legsMat, 0, -6, 0, false);
  const armorBootsR = addPart(rightLeg, mcBox(4, 12, 4, 0, 16, 64, 32, 0.86), bootsMat, 0, -6, 0, false);
  const armorBootsL = addPart(leftLeg, mcBox(4, 12, 4, 0, 16, 64, 32, 0.86), bootsMat, 0, -6, 0, false);

  for (const m of [armorHead, armorChestBody, armorChestRArm, armorChestLArm, armorLegsBody, armorLegsR, armorLegsL, armorBootsR, armorBootsL]) {
    m.visible = false;
  }

  const rightArmItemSlot = new THREE.Group();
  rightArm.add(rightArmItemSlot);
  root.userData.itemSlot = rightArmItemSlot;
  root.userData.heldItemName = "";
  root.userData.armorSig = "";
  root.userData.armorSlots = {
    head: { meshes: [armorHead], mat: helmMat, layer: 1 },
    chest: { meshes: [armorChestBody, armorChestRArm, armorChestLArm], mat: chestMat, layer: 1 },
    legs: { meshes: [armorLegsBody, armorLegsR, armorLegsL], mat: legsMat, layer: 2 },
    feet: { meshes: [armorBootsR, armorBootsL], mat: bootsMat, layer: 1 },
  };
  root.userData.rig = {
    headPivot,
    torsoPivot,
    rightArm,
    leftArm,
    rightLeg,
    leftLeg,
    walkPhase: 0,
    swingProg: 0,
    crouchAmt: 0,
    bodyMats: [mat, matOuter],
  };
  return root;
}

// Dynamically updates the player's 3D skin texture and overhead nameplate when the active
// Minecraft username arrives on the first WebSocket MetaStatus frame.
export function updatePlayerIdentity(rig, fpHand, playerName) {
  const name = (playerName || "").trim();
  if (!name) return;
  const skinUrl = `/api/skin?name=${encodeURIComponent(name)}`;
  const tex = loadPixelTexture(skinUrl);
  if (rig) {
    if (rig.userData.rig && Array.isArray(rig.userData.rig.bodyMats)) {
      for (const m of rig.userData.rig.bodyMats) {
        m.map = tex;
        m.needsUpdate = true;
      }
    }
    if (rig.userData.nameTag) {
      rig.remove(rig.userData.nameTag);
      if (rig.userData.nameTag.material && rig.userData.nameTag.material.map) {
        rig.userData.nameTag.material.map.dispose();
      }
      if (rig.userData.nameTag.material) rig.userData.nameTag.material.dispose();
      rig.userData.nameTag = null;
    }
    const tag = makeNameTag(name);
    tag.position.y = 2.3;
    rig.add(tag);
    rig.userData.nameTag = tag;
  }
  if (fpHand && Array.isArray(fpHand.userData.handMats)) {
    for (const m of fpHand.userData.handMats) {
      m.map = tex;
      m.needsUpdate = true;
    }
  }
}

function armorMaterialKey(itemName) {
  const n = (itemName || "").replace(/^minecraft:/, "");
  if (!n) return "";
  if (n === "turtle_helmet") return "turtle_scute";
  if (n.startsWith("leather_")) return "leather";
  if (n.startsWith("chainmail_")) return "chainmail";
  if (n.startsWith("copper_")) return "copper";
  if (n.startsWith("iron_")) return "iron";
  if (n.startsWith("golden_")) return "gold";
  if (n.startsWith("diamond_")) return "diamond";
  if (n.startsWith("netherite_")) return "netherite";
  return "";
}

// Dynamically shows/hides official 3D worn armor (helmet, chestplate, leggings, boots) on a player rig.
export function updatePlayerArmor(playerGroup, armorArr) {
  if (!playerGroup || !playerGroup.userData || !playerGroup.userData.armorSlots) return;
  const list = Array.isArray(armorArr) ? armorArr : [];
  const names = [0, 1, 2, 3].map((i) => (list[i] && list[i].n ? list[i].n : ""));
  const sig = names.join("|");
  if (playerGroup.userData.armorSig === sig) return;
  playerGroup.userData.armorSig = sig;

  const keys = ["head", "chest", "legs", "feet"];
  for (let i = 0; i < 4; i++) {
    const slotObj = playerGroup.userData.armorSlots[keys[i]];
    const matKey = armorMaterialKey(names[i]);
    const show = !!matKey;
    for (const m of slotObj.meshes) m.visible = show;
    if (show) {
      slotObj.mat.map = loadPixelTexture(`/mc/armor/layer${slotObj.layer}_${matKey}.png`);
      slotObj.mat.color.setHex(matKey === "leather" ? 0xa06540 : 0xffffff);
      slotObj.mat.needsUpdate = true;
    }
  }
}

// Creates official textured models for Minecraft 26.4.1 mobs & vehicles
export function createVanillaEntity(type, name, entityDims = null) {
  const t = (type || "").replace(/^minecraft:/, "");

  if (t === "player" || t === "mannequin") {
    const pname = name || "Player";
    const url = t === "mannequin" ? "/mc/entity/player/wide/steve.png" : `/api/skin?name=${encodeURIComponent(pname)}`;
    return createPlayerRig(url, t === "mannequin" ? "" : pname, 64, true);
  }

  // Zombie family (64x64 humanoid with raised arms; drowned/frostbite with outer overlay; giant 6x)
  if (t === "zombie" || t === "husk" || t === "drowned" || t === "frostbite" || t === "giant") {
    const texMap = {
      zombie: "/mc/entity/zombie/zombie.png",
      husk: "/mc/entity/zombie/husk.png",
      drowned: "/mc/entity/zombie/drowned.png",
      frostbite: "/mc/entity/zombie/frostbite.png",
      giant: "/mc/entity/zombie/zombie.png",
    };
    const rig = createPlayerRig(texMap[t], "", 64, false);
    rig.userData.rig.zombieArms = true;
    rig.userData.rig.rightArm.rotation.x = -Math.PI / 2;
    rig.userData.rig.leftArm.rotation.x = -Math.PI / 2;
    if (t === "drowned" || t === "frostbite") {
      const ovTex = loadPixelTexture(
        t === "drowned" ? "/mc/entity/zombie/drowned_outer_layer.png" : "/mc/entity/zombie/frostbite_outer_layer.png"
      );
      const ovMat = new THREE.MeshLambertMaterial({ map: ovTex, transparent: true, alphaTest: 0.1, side: THREE.DoubleSide });
      const r = rig.userData.rig;
      addPart(r.headPivot, mcBox(8, 8, 8, 0, 0, 64, 64, 0.35), ovMat, 0, 4, 0, false);
      addPart(rig, mcBox(8, 12, 4, 16, 16, 64, 64, 0.3), ovMat, 0, 18, 0, false);
      addPart(r.rightArm, mcBox(4, 12, 4, 40, 16, 64, 64, 0.3), ovMat, 0, -4, 0, false);
      addPart(r.leftArm, mcBox(4, 12, 4, 32, 48, 64, 64, 0.3), ovMat, 0, -4, 0, false);
      addPart(r.rightLeg, mcBox(4, 12, 4, 0, 16, 64, 64, 0.3), ovMat, 0, -6, 0, false);
      addPart(r.leftLeg, mcBox(4, 12, 4, 16, 48, 64, 64, 0.3), ovMat, 0, -6, 0, false);
    }
    if (t === "giant") rig.scale.set(6, 6, 6);
    return rig;
  }

  // Piglin family (exact Mojang PiglinModel 64x64: 10x8x8 head + snout + floppy ears + outer clothing)
  if (t === "piglin" || t === "piglin_brute" || t === "zombified_piglin") {
    const texMap = {
      piglin: "/mc/entity/piglin/piglin.png",
      piglin_brute: "/mc/entity/piglin/piglin_brute.png",
      zombified_piglin: "/mc/entity/piglin/zombified_piglin.png",
    };
    const tex = loadPixelTexture(texMap[t]);
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const matOuter = new THREE.MeshLambertMaterial({ map: tex, transparent: true, alphaTest: 0.1, side: THREE.DoubleSide });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 24 * SCALE, 0);
    addPart(headPivot, mcBox(10, 8, 8, 0, 0, 64, 64), mat, 0, 4, 0);
    addPart(headPivot, mcBox(4, 4, 1, 31, 1, 64, 64), mat, 0, 2, 4.5); // snout
    const rEar = addPart(headPivot, mcBox(1, 5, 4, 39, 6, 64, 64), mat, -5.2, 4.5, 0);
    rEar.rotation.z = -0.35;
    const lEar = addPart(headPivot, mcBox(1, 5, 4, 51, 6, 64, 64), mat, 5.2, 4.5, 0);
    lEar.rotation.z = 0.35;
    root.add(headPivot);
    addPart(root, mcBox(8, 12, 4, 16, 16, 64, 64), mat, 0, 18, 0);
    addPart(root, mcBox(8, 12, 4, 16, 32, 64, 64, 0.25), matOuter, 0, 18, 0, false);
    const rightArm = pivotPart(root, mcBox(4, 12, 4, 40, 16, 64, 64), mat, -6, 22, 0, 0, -4, 0);
    const leftArm = pivotPart(root, mcBox(4, 12, 4, 32, 48, 64, 64), mat, 6, 22, 0, 0, -4, 0);
    addPart(rightArm, mcBox(4, 12, 4, 40, 32, 64, 64, 0.25), matOuter, 0, -4, 0, false);
    addPart(leftArm, mcBox(4, 12, 4, 48, 48, 64, 64, 0.25), matOuter, 0, -4, 0, false);
    const rightLeg = pivotPart(root, mcBox(4, 12, 4, 0, 16, 64, 64), mat, -2, 12, 0, 0, -6, 0);
    const leftLeg = pivotPart(root, mcBox(4, 12, 4, 16, 48, 64, 64), mat, 2, 12, 0, 0, -6, 0);
    addPart(rightLeg, mcBox(4, 12, 4, 0, 32, 64, 64, 0.25), matOuter, 0, -6, 0, false);
    addPart(leftLeg, mcBox(4, 12, 4, 0, 48, 64, 64, 0.25), matOuter, 0, -6, 0, false);
    const isZom = t === "zombified_piglin";
    if (isZom) {
      rightArm.rotation.x = -Math.PI / 2;
      leftArm.rotation.x = -Math.PI / 2;
    }
    root.userData.rig = { headPivot, rightArm, leftArm, rightLeg, leftLeg, walkPhase: 0, zombieArms: isZom };
    return root;
  }

  // Skeleton family (64x32 thin limbs 2x12x2; parched is 64x64; wither_skeleton is 1.2x taller; stray/bogged overlays)
  if (t === "skeleton" || t === "stray" || t === "wither_skeleton" || t === "bogged" || t === "parched") {
    const texMap = {
      skeleton: "/mc/entity/skeleton/skeleton.png",
      stray: "/mc/entity/skeleton/stray.png",
      wither_skeleton: "/mc/entity/skeleton/wither_skeleton.png",
      bogged: "/mc/entity/skeleton/bogged.png",
      parched: "/mc/entity/skeleton/parched.png",
    };
    const texH = t === "parched" ? 64 : 32;
    const tex = loadPixelTexture(texMap[t]);
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 24 * SCALE, 0);
    addPart(headPivot, mcBox(8, 8, 8, 0, 0, 64, texH), mat, 0, 4, 0);
    root.add(headPivot);
    addPart(root, mcBox(8, 12, 4, 16, 16, 64, texH), mat, 0, 18, 0);
    const rightArm = pivotPart(root, mcBox(2, 12, 2, 40, 16, 64, texH), mat, -5, 22, 0, 0, -4, 0);
    const leftArm = pivotPart(root, mcBox(2, 12, 2, 40, 16, 64, texH), mat, 5, 22, 0, 0, -4, 0);
    const rightLeg = pivotPart(root, mcBox(2, 12, 2, 0, 16, 64, texH), mat, -2, 12, 0, 0, -6, 0);
    const leftLeg = pivotPart(root, mcBox(2, 12, 2, 0, 16, 64, texH), mat, 2, 12, 0, 0, -6, 0);
    if (t === "stray" || t === "bogged") {
      const ovTex = loadPixelTexture(
        t === "stray" ? "/mc/entity/skeleton/stray_overlay.png" : "/mc/entity/skeleton/bogged_overlay.png"
      );
      const ovMat = new THREE.MeshLambertMaterial({ map: ovTex, transparent: true, alphaTest: 0.1, side: THREE.DoubleSide });
      addPart(headPivot, mcBox(8, 8, 8, 0, 0, 64, 32, 0.35), ovMat, 0, 4, 0, false);
      addPart(root, mcBox(8, 12, 4, 16, 16, 64, 32, 0.3), ovMat, 0, 18, 0, false);
      addPart(rightArm, mcBox(4, 12, 4, 40, 16, 64, 32, 0.2), ovMat, 0, -4, 0, false);
      addPart(leftArm, mcBox(4, 12, 4, 40, 16, 64, 32, 0.2), ovMat, 0, -4, 0, false);
    }
    if (t === "wither_skeleton") root.scale.set(1.2, 1.2, 1.2);
    root.userData.rig = { headPivot, rightArm, leftArm, rightLeg, leftLeg, walkPhase: 0 };
    return root;
  }

  // Creeper (64x32)
  if (t === "creeper") {
    const tex = loadPixelTexture("/mc/entity/creeper/creeper.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 18 * SCALE, 0);
    addPart(headPivot, mcBox(8, 8, 8, 0, 0, 64, 32), mat, 0, 4, 0);
    root.add(headPivot);
    addPart(root, mcBox(8, 12, 4, 16, 16, 64, 32), mat, 0, 12, 0);
    const fl = pivotPart(root, mcBox(4, 6, 4, 0, 16, 64, 32), mat, -2, 6, 4, 0, -3, 0);
    const fr = pivotPart(root, mcBox(4, 6, 4, 0, 16, 64, 32), mat, 2, 6, 4, 0, -3, 0);
    const bl = pivotPart(root, mcBox(4, 6, 4, 0, 16, 64, 32), mat, -2, 6, -4, 0, -3, 0);
    const br = pivotPart(root, mcBox(4, 6, 4, 0, 16, 64, 32), mat, 2, 6, -4, 0, -3, 0);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }

  // Villager / Wandering Trader / Witch (64x128 with hat!) / Zombie Villager (own texture + raised arms)
  if (t === "villager" || t === "wandering_trader" || t === "witch" || t === "zombie_villager") {
    const isWitch = t === "witch";
    const isZV = t === "zombie_villager";
    const url =
      t === "wandering_trader"
        ? "/mc/entity/wandering_trader/wandering_trader.png"
        : isWitch
        ? "/mc/entity/witch/witch.png"
        : isZV
        ? "/mc/entity/zombie_villager/zombie_villager.png"
        : "/mc/entity/villager/villager.png";
    const texH = isWitch ? 128 : 64;
    const tex = loadPixelTexture(url);
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 24 * SCALE, 0);
    addPart(headPivot, mcBox(8, 10, 8, 0, 0, 64, texH), mat, 0, 5, 0);
    addPart(headPivot, mcBox(2, 4, 2, 24, 0, 64, texH), mat, 0, 2, 5); // iconic villager nose
    if (isWitch) {
      addPart(headPivot, mcBox(1, 1, 1, 0, 0, 64, 128), mat, 0.5, 1.5, 6.2); // witch mole
      addPart(headPivot, mcBox(10, 2, 10, 0, 64, 64, 128), mat, 0, 10.5, 0); // hat brim
      const hatMid = addPart(headPivot, mcBox(7, 4, 7, 0, 76, 64, 128), mat, 0, 13.5, -0.5);
      hatMid.rotation.x = -0.08;
      const hatTop = addPart(headPivot, mcBox(4, 4, 4, 0, 87, 64, 128), mat, 0, 17, -1.2);
      hatTop.rotation.x = -0.16;
      const hatTip = addPart(headPivot, mcBox(1, 2, 1, 0, 95, 64, 128), mat, 0, 19.5, -2);
      hatTip.rotation.x = -0.24;
    }
    root.add(headPivot);
    addPart(root, mcBox(8, 12, 6, 16, 20, 64, texH), mat, 0, 18, 0);
    addPart(root, mcBox(8, 18, 6, 0, 38, 64, texH, 0.35), mat, 0, 15, 0); // robe
    const rightLeg = pivotPart(root, mcBox(4, 12, 4, 0, 22, 64, texH), mat, -2, 12, 0, 0, -6, 0);
    const leftLeg = pivotPart(root, mcBox(4, 12, 4, 0, 22, 64, texH), mat, 2, 12, 0, 0, -6, 0);
    if (isZV) {
      const rightArm = pivotPart(root, mcBox(4, 12, 4, 44, 22, 64, 64), mat, -6, 22, 0, 0, -4, 0);
      const leftArm = pivotPart(root, mcBox(4, 12, 4, 44, 22, 64, 64), mat, 6, 22, 0, 0, -4, 0);
      rightArm.rotation.x = -Math.PI / 2;
      leftArm.rotation.x = -Math.PI / 2;
      root.userData.rig = { headPivot, rightArm, leftArm, rightLeg, leftLeg, walkPhase: 0, zombieArms: true };
    } else {
      addPart(root, mcBox(8, 4, 4, 40, 38, 64, texH), mat, 0, 17, 3); // folded arms
      root.userData.rig = { headPivot, rightLeg, leftLeg, walkPhase: 0 };
    }
    return root;
  }

  // Iron Golem (128x128)
  if (t === "iron_golem") {
    const tex = loadPixelTexture("/mc/entity/iron_golem/iron_golem.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 31 * SCALE, 2 * SCALE);
    addPart(headPivot, mcBox(8, 10, 8, 0, 0, 128, 128), mat, 0, 5, 0);
    addPart(headPivot, mcBox(2, 4, 2, 24, 0, 128, 128), mat, 0, 2, 5);
    root.add(headPivot);
    addPart(root, mcBox(18, 12, 11, 0, 40, 128, 128), mat, 0, 25, 0);
    addPart(root, mcBox(9, 5, 6, 0, 70, 128, 128, 0.3), mat, 0, 16.5, 0);
    const rightArm = pivotPart(root, mcBox(4, 30, 6, 60, 21, 128, 128), mat, -11, 31, 0, 0, -13, 0);
    const leftArm = pivotPart(root, mcBox(4, 30, 6, 60, 58, 128, 128), mat, 11, 31, 0, 0, -13, 0);
    const rightLeg = pivotPart(root, mcBox(6, 16, 5, 37, 0, 128, 128), mat, -4, 16, 0, 0, -8, 0);
    const leftLeg = pivotPart(root, mcBox(6, 16, 5, 60, 0, 128, 128), mat, 4, 16, 0, 0, -8, 0);
    root.userData.rig = { headPivot, rightArm, leftArm, rightLeg, leftLeg, walkPhase: 0 };
    return root;
  }

  // Enderman (64x32 + glowing purple eyes overlay)
  if (t === "enderman") {
    const tex = loadPixelTexture("/mc/entity/enderman/enderman.png");
    const eyeTex = loadPixelTexture("/mc/entity/enderman/enderman_eyes.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const eyeMat = new THREE.MeshBasicMaterial({ map: eyeTex, transparent: true, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 38 * SCALE, 0);
    addPart(headPivot, mcBox(8, 8, 8, 0, 0, 64, 32), mat, 0, 4, 0);
    addPart(headPivot, mcBox(8, 8, 8, 0, 0, 64, 32, 0.08), eyeMat, 0, 4, 0, false);
    root.add(headPivot);
    addPart(root, mcBox(8, 12, 4, 32, 16, 64, 32), mat, 0, 32, 0);
    const rightArm = pivotPart(root, mcBox(2, 28, 2, 56, 0, 64, 32), mat, -5, 36, 0, 0, -12, 0);
    const leftArm = pivotPart(root, mcBox(2, 28, 2, 56, 0, 64, 32), mat, 5, 36, 0, 0, -12, 0);
    const rightLeg = pivotPart(root, mcBox(2, 26, 2, 56, 0, 64, 32), mat, -2, 26, 0, 0, -13, 0);
    const leftLeg = pivotPart(root, mcBox(2, 26, 2, 56, 0, 64, 32), mat, 2, 26, 0, 0, -13, 0);
    root.userData.rig = { headPivot, rightArm, leftArm, rightLeg, leftLeg, walkPhase: 0 };
    return root;
  }

  // Cow / Mooshroom (64x64)
  if (t === "cow" || t === "mooshroom") {
    const tex = loadPixelTexture(t === "mooshroom" ? "/mc/entity/cow/mooshroom_red.png" : "/mc/entity/cow/cow_temperate.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 20 * SCALE, 8 * SCALE);
    addPart(headPivot, mcBox(8, 8, 6, 0, 0, 64, 64), mat, 0, 0, 3);
    root.add(headPivot);
    const body = addPart(root, mcBox(12, 18, 10, 18, 4, 64, 64), mat, 0, 17, 1);
    body.rotation.x = Math.PI / 2;
    const fl = pivotPart(root, mcBox(4, 12, 4, 0, 16, 64, 64), mat, -4, 12, 6, 0, -6, 0);
    const fr = pivotPart(root, mcBox(4, 12, 4, 0, 16, 64, 64), mat, 4, 12, 6, 0, -6, 0);
    const bl = pivotPart(root, mcBox(4, 12, 4, 0, 16, 64, 64), mat, -4, 12, -6, 0, -6, 0);
    const br = pivotPart(root, mcBox(4, 12, 4, 0, 16, 64, 64), mat, 4, 12, -6, 0, -6, 0);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }

  // Pig (64x64)
  if (t === "pig") {
    const tex = loadPixelTexture("/mc/entity/pig/pig_temperate.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 12 * SCALE, 6 * SCALE);
    addPart(headPivot, mcBox(8, 8, 8, 0, 0, 64, 64), mat, 0, 0, 4);
    addPart(headPivot, mcBox(4, 3, 1, 16, 16, 64, 64), mat, 0, -2, 8.5); // snout
    root.add(headPivot);
    const body = addPart(root, mcBox(10, 16, 8, 28, 8, 64, 64), mat, 0, 10, 0);
    body.rotation.x = Math.PI / 2;
    const fl = pivotPart(root, mcBox(4, 6, 4, 0, 16, 64, 64), mat, -3, 6, 5, 0, -3, 0);
    const fr = pivotPart(root, mcBox(4, 6, 4, 0, 16, 64, 64), mat, 3, 6, 5, 0, -3, 0);
    const bl = pivotPart(root, mcBox(4, 6, 4, 0, 16, 64, 64), mat, -3, 6, -5, 0, -3, 0);
    const br = pivotPart(root, mcBox(4, 6, 4, 0, 16, 64, 64), mat, 3, 6, -5, 0, -3, 0);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }

  // Sheep (64x32 + wool coat)
  if (t === "sheep") {
    const tex = loadPixelTexture("/mc/entity/sheep/sheep.png");
    const woolTex = loadPixelTexture("/mc/entity/sheep/sheep_wool.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const woolMat = new THREE.MeshLambertMaterial({ map: woolTex });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 18 * SCALE, 8 * SCALE);
    addPart(headPivot, mcBox(6, 6, 8, 0, 0, 64, 32), mat, 0, 0, 2);
    addPart(headPivot, mcBox(6, 6, 6, 0, 0, 64, 32, 0.5), woolMat, 0, 0, 1);
    root.add(headPivot);
    const body = addPart(root, mcBox(8, 16, 6, 28, 8, 64, 32, 1.3), woolMat, 0, 15, 0);
    body.rotation.x = Math.PI / 2;
    const fl = pivotPart(root, mcBox(4, 12, 4, 0, 16, 64, 32), mat, -3, 12, 5, 0, -6, 0);
    const fr = pivotPart(root, mcBox(4, 12, 4, 0, 16, 64, 32), mat, 3, 12, 5, 0, -6, 0);
    const bl = pivotPart(root, mcBox(4, 12, 4, 0, 16, 64, 32), mat, -3, 12, -5, 0, -6, 0);
    const br = pivotPart(root, mcBox(4, 12, 4, 0, 16, 64, 32), mat, 3, 12, -5, 0, -6, 0);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }

  // Chicken (64x32)
  if (t === "chicken") {
    const tex = loadPixelTexture("/mc/entity/chicken/chicken_temperate.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 9 * SCALE, 4 * SCALE);
    addPart(headPivot, mcBox(4, 6, 3, 0, 0, 64, 32), mat, 0, 3, 0);
    addPart(headPivot, mcBox(4, 2, 2, 14, 0, 64, 32), mat, 0, 3, 2.5); // beak
    addPart(headPivot, mcBox(2, 2, 2, 14, 4, 64, 32), mat, 0, 1, 2); // wattle
    root.add(headPivot);
    const body = addPart(root, mcBox(6, 8, 6, 0, 9, 64, 32), mat, 0, 8, 0);
    body.rotation.x = Math.PI / 2;
    addPart(root, mcBox(1, 4, 6, 24, 13, 64, 32), mat, -3.5, 9, 0);
    addPart(root, mcBox(1, 4, 6, 24, 13, 64, 32), mat, 3.5, 9, 0);
    const rl = pivotPart(root, mcBox(3, 5, 3, 26, 0, 64, 32), mat, -1.5, 5, 0, 0, -2.5, 0);
    const ll = pivotPart(root, mcBox(3, 5, 3, 26, 0, 64, 32), mat, 1.5, 5, 0, 0, -2.5, 0);
    root.userData.rig = { headPivot, rightLeg: rl, leftLeg: ll, walkPhase: 0 };
    return root;
  }

  // Spider / Cave Spider (64x32 + glowing red eyes; cave_spider is 0.7x scale)
  if (t === "spider" || t === "cave_spider") {
    const tex = loadPixelTexture(t === "cave_spider" ? "/mc/entity/spider/cave_spider.png" : "/mc/entity/spider/spider.png");
    const eyeTex = loadPixelTexture("/mc/entity/spider/spider_eyes.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const eyeMat = new THREE.MeshBasicMaterial({ map: eyeTex, transparent: true, alphaTest: 0.1 });
    const root = new THREE.Group();
    addPart(root, mcBox(8, 8, 8, 32, 4, 64, 32), mat, 0, 9, 7);
    addPart(root, mcBox(8, 8, 8, 32, 4, 64, 32, 0.08), eyeMat, 0, 9, 7, false);
    addPart(root, mcBox(6, 6, 6, 0, 0, 64, 32), mat, 0, 8, 0);
    addPart(root, mcBox(10, 8, 12, 0, 12, 64, 32), mat, 0, 9, -8);
    for (let i = 0; i < 4; i++) {
      const z = (i - 1.5) * 3;
      const l = addPart(root, mcBox(12, 2, 2, 18, 0, 64, 32), mat, -9, 6, z);
      l.rotation.z = 0.45;
      const r = addPart(root, mcBox(12, 2, 2, 18, 0, 64, 32), mat, 9, 6, z);
      r.rotation.z = -0.45;
    }
    if (t === "cave_spider") root.scale.set(0.7, 0.7, 0.7);
    return root;
  }

  // Wolf / Fox (full vanilla proportions: head + snout + ears + body + 4 rigged legs + tail)
  if (t === "wolf" || t === "fox") {
    const isFox = t === "fox";
    const tex = loadPixelTexture(isFox ? "/mc/entity/fox/fox.png" : "/mc/entity/wolf/wolf.png");
    const tw = isFox ? 48 : 64;
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    if (isFox) {
      headPivot.position.set(0, 8 * SCALE, 6 * SCALE);
      addPart(headPivot, mcBox(8, 6, 6, 1, 5, tw, 32), mat, 0, 0, 2);
      addPart(headPivot, mcBox(4, 2, 3, 6, 18, tw, 32), mat, 0, -2, 6); // snout
      addPart(headPivot, mcBox(2, 2, 1, 8, 1, tw, 32), mat, -3, 4, 1); // right ear
      addPart(headPivot, mcBox(2, 2, 1, 15, 1, tw, 32), mat, 3, 4, 1); // left ear
      root.add(headPivot);
      const body = addPart(root, mcBox(6, 11, 6, 24, 15, tw, 32), mat, 0, 7, 0);
      body.rotation.x = Math.PI / 2;
      const tail = addPart(root, mcBox(4, 9, 5, 30, 0, tw, 32), mat, 0, 7, -9);
      tail.rotation.x = Math.PI / 2;
      const fl = pivotPart(root, mcBox(2, 6, 2, 13, 24, tw, 32), mat, -2, 6, 4, 0, -3, 0);
      const fr = pivotPart(root, mcBox(2, 6, 2, 4, 24, tw, 32), mat, 2, 6, 4, 0, -3, 0);
      const bl = pivotPart(root, mcBox(2, 6, 2, 13, 24, tw, 32), mat, -2, 6, -4, 0, -3, 0);
      const br = pivotPart(root, mcBox(2, 6, 2, 4, 24, tw, 32), mat, 2, 6, -4, 0, -3, 0);
      root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    } else {
      headPivot.position.set(0, 10.5 * SCALE, 6 * SCALE);
      addPart(headPivot, mcBox(6, 6, 4, 0, 0, tw, 32), mat, 0, 0, 2);
      addPart(headPivot, mcBox(3, 3, 4, 0, 10, tw, 32), mat, 0, -1.5, 5.5); // snout
      addPart(headPivot, mcBox(2, 2, 1, 16, 14, tw, 32), mat, -2, 4, 1); // right ear
      addPart(headPivot, mcBox(2, 2, 1, 16, 14, tw, 32), mat, 2, 4, 1); // left ear
      root.add(headPivot);
      const mane = addPart(root, mcBox(8, 6, 7, 21, 0, tw, 32), mat, 0, 10, 3);
      mane.rotation.x = Math.PI / 2;
      const body = addPart(root, mcBox(6, 9, 6, 18, 14, tw, 32), mat, 0, 10, -3);
      body.rotation.x = Math.PI / 2;
      const tail = addPart(root, mcBox(2, 8, 2, 9, 18, tw, 32), mat, 0, 10, -9);
      tail.rotation.x = 1.1;
      const fl = pivotPart(root, mcBox(2, 8, 2, 0, 18, tw, 32), mat, -2, 8, 4, 0, -4, 0);
      const fr = pivotPart(root, mcBox(2, 8, 2, 0, 18, tw, 32), mat, 2, 8, 4, 0, -4, 0);
      const bl = pivotPart(root, mcBox(2, 8, 2, 0, 18, tw, 32), mat, -2, 8, -5, 0, -4, 0);
      const br = pivotPart(root, mcBox(2, 8, 2, 0, 18, tw, 32), mat, 2, 8, -5, 0, -4, 0);
      root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    }
    return root;
  }

  // Minecart family (open hull + cargo block for chest/furnace/tnt/hopper/spawner/command_block)
  if (t.includes("minecart")) {
    const tex = loadPixelTexture("/mc/entity/minecart/minecart.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    // Bottom + 4 walls (20x10x16)
    addPart(root, mcBox(16, 2, 20, 0, 10, 64, 32), mat, 0, 2, 0);
    addPart(root, mcBox(2, 8, 20, 0, 0, 64, 32), mat, -7, 7, 0);
    addPart(root, mcBox(2, 8, 20, 0, 0, 64, 32), mat, 7, 7, 0);
    addPart(root, mcBox(14, 8, 2, 0, 0, 64, 32), mat, 0, 7, 9);
    addPart(root, mcBox(14, 8, 2, 0, 0, 64, 32), mat, 0, 7, -9);
    if (t === "chest_minecart") {
      const chestMat = new THREE.MeshLambertMaterial({ color: 0xa47236 });
      const latchMat = new THREE.MeshLambertMaterial({ color: 0xd0d0d0 });
      addPart(root, new THREE.BoxGeometry(11 * SCALE, 11 * SCALE, 11 * SCALE), chestMat, 0, 9.5, 0);
      addPart(root, new THREE.BoxGeometry(2 * SCALE, 3 * SCALE, 1 * SCALE), latchMat, 0, 10.5, 5.8);
    } else if (t === "furnace_minecart") {
      const stoneMat = new THREE.MeshLambertMaterial({ color: 0x6b6b6b });
      const frontMat = new THREE.MeshBasicMaterial({ color: 0xff7b29 });
      addPart(root, new THREE.BoxGeometry(12 * SCALE, 12 * SCALE, 12 * SCALE), stoneMat, 0, 9.5, 0);
      addPart(root, new THREE.BoxGeometry(7 * SCALE, 5 * SCALE, 0.8 * SCALE), frontMat, 0, 8, 6.1);
    } else if (t === "tnt_minecart") {
      const redMat = new THREE.MeshLambertMaterial({ color: 0xd03828 });
      const bandMat = new THREE.MeshLambertMaterial({ color: 0xe8e4dc });
      addPart(root, new THREE.BoxGeometry(12 * SCALE, 12 * SCALE, 12 * SCALE), redMat, 0, 9.5, 0);
      addPart(root, new THREE.BoxGeometry(12.2 * SCALE, 4 * SCALE, 12.2 * SCALE), bandMat, 0, 9.5, 0);
    } else if (t === "hopper_minecart") {
      const ironMat = new THREE.MeshLambertMaterial({ color: 0x4b4b4f });
      addPart(root, new THREE.BoxGeometry(12 * SCALE, 6 * SCALE, 12 * SCALE), ironMat, 0, 10, 0);
      addPart(root, new THREE.BoxGeometry(7 * SCALE, 4 * SCALE, 7 * SCALE), ironMat, 0, 6, 0);
    } else if (t === "spawner_minecart") {
      const cageMat = new THREE.MeshLambertMaterial({ color: 0x22303c, wireframe: false });
      const flameMat = new THREE.MeshBasicMaterial({ color: 0xff9224 });
      addPart(root, new THREE.BoxGeometry(12 * SCALE, 12 * SCALE, 12 * SCALE), cageMat, 0, 9.5, 0);
      addPart(root, new THREE.BoxGeometry(5 * SCALE, 5 * SCALE, 5 * SCALE), flameMat, 0, 9.5, 0);
    } else if (t === "command_block_minecart") {
      const cmdMat = new THREE.MeshLambertMaterial({ color: 0xc28a62 });
      const panelMat = new THREE.MeshBasicMaterial({ color: 0x55d696 });
      addPart(root, new THREE.BoxGeometry(12 * SCALE, 12 * SCALE, 12 * SCALE), cmdMat, 0, 9.5, 0);
      addPart(root, new THREE.BoxGeometry(6 * SCALE, 6 * SCALE, 12.3 * SCALE), panelMat, 0, 9.5, 0);
    }
    return root;
  }

  // Cod (32x32)
  if (t === "cod") {
    const tex = loadPixelTexture("/mc/entity/fish/cod.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1, side: THREE.DoubleSide });
    const root = new THREE.Group();
    addPart(root, mcBox(2, 4, 7, 0, 0, 32, 32), mat, 0, 3, 0, false);
    addPart(root, mcBox(2, 4, 3, 11, 0, 32, 32), mat, 0, 3, 5, false);
    addPart(root, mcBox(2, 3, 1, 0, 0, 32, 32), mat, 0, 3, 7, false);
    const tail = pivotPart(root, mcBox(0.4, 4, 4, 22, 3, 32, 32), mat, 0, 3, -3.5, 0, 0, -2);
    addPart(root, mcBox(0.4, 1.5, 6, 20, 0, 32, 32), mat, 0, 5.5, 0, false);
    root.userData.rig = { tailFin: tail, walkPhase: Math.random() * 6 };
    return root;
  }

  // Salmon (32x32)
  if (t === "salmon") {
    const tex = loadPixelTexture("/mc/entity/fish/salmon.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1, side: THREE.DoubleSide });
    const root = new THREE.Group();
    addPart(root, mcBox(2, 4, 8, 0, 0, 32, 32), mat, 0, 3, 2, false);
    addPart(root, mcBox(2, 4, 3, 22, 0, 32, 32), mat, 0, 3, 7.5, false);
    const tail = pivotPart(root, mcBox(2, 4, 8, 0, 13, 32, 32), mat, 0, 3, -2, 0, 0, -4);
    addPart(tail, mcBox(0.4, 4, 5, 20, 10, 32, 32), mat, 0, 0, -9.5, false);
    root.userData.rig = { tailFin: tail, walkPhase: Math.random() * 6 };
    return root;
  }

  // Tropical Fish (32x32 grayscale tinted with lively reef color)
  if (t === "tropical_fish") {
    const tex = loadPixelTexture("/mc/entity/fish/tropical_a.png");
    const reefColors = [0xff8c42, 0xffd166, 0x4cc9f0, 0xf72585, 0x80ed99];
    const col = reefColors[Math.floor(Math.random() * reefColors.length)];
    const mat = new THREE.MeshLambertMaterial({ map: tex, color: col, alphaTest: 0.1, side: THREE.DoubleSide });
    const root = new THREE.Group();
    addPart(root, mcBox(2, 3, 6, 0, 0, 32, 32), mat, 0, 2.5, 0, false);
    const tail = pivotPart(root, mcBox(0.4, 3, 4, 22, 0, 32, 32), mat, 0, 2.5, -3, 0, 0, -2);
    root.userData.rig = { tailFin: tail, walkPhase: Math.random() * 6 };
    return root;
  }

  // Pufferfish (32x32)
  if (t === "pufferfish") {
    const tex = loadPixelTexture("/mc/entity/fish/pufferfish.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    addPart(root, mcBox(5, 5, 5, 0, 20, 32, 32), mat, 0, 3, 0, false);
    return root;
  }

  // Squid / Glow Squid (64x32)
  if (t === "squid" || t === "glow_squid") {
    const isGlow = t === "glow_squid";
    const tex = loadPixelTexture(isGlow ? "/mc/entity/squid/glow_squid.png" : "/mc/entity/squid/squid.png");
    const mat = isGlow
      ? new THREE.MeshBasicMaterial({ map: tex })
      : new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    addPart(root, mcBox(12, 16, 12, 0, 0, 64, 32), mat, 0, 14, 0, false);
    for (let i = 0; i < 8; i++) {
      const a = (i / 8) * Math.PI * 2;
      const tent = addPart(root, mcBox(2, 14, 2, 48, 0, 64, 32), mat, Math.cos(a) * 4.5, 1, Math.sin(a) * 4.5, false);
      tent.rotation.x = Math.sin(a) * 0.18;
      tent.rotation.z = -Math.cos(a) * 0.18;
    }
    return root;
  }

  // Dolphin (64x64)
  if (t === "dolphin") {
    const tex = loadPixelTexture("/mc/entity/dolphin/dolphin.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    addPart(root, mcBox(8, 7, 13, 22, 0, 64, 64), mat, 0, 5, 0, false);
    addPart(root, mcBox(8, 7, 6, 0, 0, 64, 64), mat, 0, 5, 9.5, false);
    addPart(root, mcBox(4, 2, 4, 0, 13, 64, 64), mat, 0, 3, 14, false);
    const tail = pivotPart(root, mcBox(4, 5, 11, 0, 19, 64, 64), mat, 0, 5, -6.5, 0, 0, -5.5);
    addPart(root, mcBox(1, 4, 5, 51, 0, 64, 64), mat, 0, 10, 0, false);
    root.userData.rig = { tailFin: tail, walkPhase: Math.random() * 6 };
    return root;
  }

  // Turtle (128x64)
  if (t === "turtle") {
    const tex = loadPixelTexture("/mc/entity/turtle/turtle.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    addPart(root, mcBox(16, 6, 18, 7, 37, 128, 64), mat, 0, 4, 0, false);
    addPart(root, mcBox(6, 5, 6, 3, 0, 128, 64), mat, 0, 4, 11, false);
    addPart(root, mcBox(10, 1.5, 5, 27, 24, 128, 64), mat, -11, 2, 5, false);
    addPart(root, mcBox(10, 1.5, 5, 27, 30, 128, 64), mat, 11, 2, 5, false);
    return root;
  }

  // Axolotl (64x64)
  if (t === "axolotl") {
    const tex = loadPixelTexture("/mc/entity/axolotl/axolotl_lucy.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1, side: THREE.DoubleSide });
    const root = new THREE.Group();
    addPart(root, mcBox(8, 4, 10, 0, 11, 64, 64), mat, 0, 3, 0, false);
    addPart(root, mcBox(8, 5, 5, 0, 1, 64, 64), mat, 0, 3.5, 7, false);
    const tail = pivotPart(root, mcBox(0.5, 5, 11, 2, 19, 64, 64), mat, 0, 3, -5, 0, 0, -5.5);
    root.userData.rig = { tailFin: tail, walkPhase: Math.random() * 6 };
    return root;
  }

  // Tadpole & Frog
  if (t === "tadpole") {
    const tex = loadPixelTexture("/mc/entity/tadpole/tadpole.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1, side: THREE.DoubleSide });
    const root = new THREE.Group();
    addPart(root, mcBox(3, 2, 3, 0, 0, 16, 16), mat, 0, 2, 0, false);
    const tail = pivotPart(root, mcBox(0.4, 2, 6, 0, 0, 16, 16), mat, 0, 2, -1.5, 0, 0, -3);
    root.userData.rig = { tailFin: tail, walkPhase: Math.random() * 6 };
    return root;
  }
  if (t === "frog") {
    const tex = loadPixelTexture("/mc/entity/frog/frog_temperate.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    addPart(root, mcBox(7, 3, 9, 3, 1, 48, 48), mat, 0, 3, 0, false);
    addPart(root, mcBox(3, 2, 3, 0, 0, 48, 48), mat, -2.5, 5.2, 2.5, false); // right eye
    addPart(root, mcBox(3, 2, 3, 0, 5, 48, 48), mat, 2.5, 5.2, 2.5, false); // left eye
    addPart(root, mcBox(2, 3, 3, 0, 32, 48, 48), mat, -4, 1.5, 3, false); // front right leg
    addPart(root, mcBox(2, 3, 3, 0, 38, 48, 48), mat, 4, 1.5, 3, false); // front left leg
    addPart(root, mcBox(3, 3, 4, 0, 25, 48, 48), mat, -4, 1.5, -3, false); // back right leg
    addPart(root, mcBox(3, 3, 4, 14, 25, 48, 48), mat, 4, 1.5, -3, false); // back left leg
    return root;
  }

  // Boats & Chest Boats / Rafts (128x64 / 128x128 with exact wood texture & open hull)
  if (t === "boat" || t.endsWith("_boat") || t.endsWith("_raft")) {
    const isChest = t.includes("_chest_");
    const isRaft = t.endsWith("_raft");
    let wood = t.replace(/_chest_boat$|_boat$|_chest_raft$|_raft$/, "");
    const validWoods = new Set([
      "oak", "spruce", "birch", "jungle", "acacia", "dark_oak",
      "mangrove", "cherry", "pale_oak", "poplar", "bamboo",
    ]);
    if (!validWoods.has(wood)) wood = isRaft ? "bamboo" : "oak";
    const texH = isChest ? 128 : 64;
    const tex = loadPixelTexture(isChest ? `/mc/entity/chest_boat/${wood}.png` : `/mc/entity/boat/${wood}.png`);
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    if (isRaft) {
      addPart(root, mcBox(20, 4, 28, 0, 0, 128, texH), mat, 0, 2, 0);
    } else {
      addPart(root, mcBox(16, 3, 28, 0, 0, 128, texH), mat, 0, 1.5, 0); // hull bottom
      addPart(root, mcBox(2, 6, 28, 0, 19, 128, texH), mat, -9, 5, 0); // right wall
      addPart(root, mcBox(2, 6, 28, 0, 35, 128, texH), mat, 9, 5, 0); // left wall
      addPart(root, mcBox(18, 6, 2, 0, 27, 128, texH), mat, 0, 5, 13); // bow
      addPart(root, mcBox(18, 6, 2, 0, 43, 128, texH), mat, 0, 5, -13); // stern
    }
    if (isChest) {
      const chestMat = new THREE.MeshLambertMaterial({ color: 0xa47236 });
      const latchMat = new THREE.MeshLambertMaterial({ color: 0xd0d0d0 });
      addPart(root, new THREE.BoxGeometry(12 * SCALE, 12 * SCALE, 12 * SCALE), chestMat, 0, 9, -5);
      addPart(root, new THREE.BoxGeometry(2 * SCALE, 3 * SCALE, 1 * SCALE), latchMat, 0, 10, 1.3);
    }
    return root;
  }

  // Horse / Donkey / Mule / Skeleton Horse / Zombie Horse (64x64 with ears, mane & tail)
  if (t === "horse" || t === "donkey" || t === "mule" || t === "skeleton_horse" || t === "zombie_horse") {
    const urlMap = {
      horse: "/mc/entity/horse/horse_brown.png",
      donkey: "/mc/entity/horse/donkey.png",
      mule: "/mc/entity/horse/mule.png",
      skeleton_horse: "/mc/entity/horse/horse_skeleton.png",
      zombie_horse: "/mc/entity/horse/horse_zombie.png",
    };
    const tex = loadPixelTexture(urlMap[t]);
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 22 * SCALE, 10 * SCALE);
    addPart(headPivot, mcBox(6, 5, 11, 0, 13, 64, 64), mat, 0, 7, 4);
    addPart(headPivot, mcBox(4, 12, 7, 0, 35, 64, 64), mat, 0, 2, 0);
    const earH = t === "donkey" || t === "mule" ? 7 : 3;
    addPart(headPivot, mcBox(2, earH, 1, 19, 16, 64, 64), mat, -2, 10 + (earH - 3) * 0.5, 0);
    addPart(headPivot, mcBox(2, earH, 1, 19, 16, 64, 64), mat, 2, 10 + (earH - 3) * 0.5, 0);
    addPart(headPivot, mcBox(2, 14, 2, 56, 36, 64, 64), mat, 0, 2, -4); // mane
    root.add(headPivot);
    addPart(root, mcBox(10, 10, 22, 0, 32, 64, 64), mat, 0, 16, 0);
    const tail = addPart(root, mcBox(3, 14, 4, 42, 36, 64, 64), mat, 0, 14, -12.5);
    tail.rotation.x = 0.35;
    const fl = pivotPart(root, mcBox(4, 11, 4, 48, 21, 64, 64), mat, -3, 11, 8, 0, -5.5, 0);
    const fr = pivotPart(root, mcBox(4, 11, 4, 48, 21, 64, 64), mat, 3, 11, 8, 0, -5.5, 0);
    const bl = pivotPart(root, mcBox(4, 11, 4, 48, 21, 64, 64), mat, -3, 11, -8, 0, -5.5, 0);
    const br = pivotPart(root, mcBox(4, 11, 4, 48, 21, 64, 64), mat, 3, 11, -8, 0, -5.5, 0);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }

  // Cat / Ocelot (64x32 exact Mojang CatModel: head + nose + ears + rotated body + 4 rigged legs + 2-part tail)
  if (t === "cat" || t === "ocelot") {
    const tex = loadPixelTexture(t === "ocelot" ? "/mc/entity/cat/ocelot.png" : "/mc/entity/cat/cat_tabby.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 9 * SCALE, 8 * SCALE);
    addPart(headPivot, mcBox(5, 4, 5, 0, 0, 64, 32), mat, 0, 0, 2);
    addPart(headPivot, mcBox(3, 2, 2, 0, 24, 64, 32), mat, 0, -1, 5); // nose
    addPart(headPivot, mcBox(1, 1, 2, 0, 10, 64, 32), mat, -1.8, 2.5, 1.5); // right ear
    addPart(headPivot, mcBox(1, 1, 2, 6, 10, 64, 32), mat, 1.8, 2.5, 1.5); // left ear
    root.add(headPivot);
    const body = addPart(root, mcBox(4, 16, 6, 20, 0, 64, 32), mat, 0, 8, 0);
    body.rotation.x = Math.PI / 2;
    const fl = pivotPart(root, mcBox(2, 10, 2, 40, 0, 64, 32), mat, -1.2, 9, 5, 0, -4.5, 0);
    const fr = pivotPart(root, mcBox(2, 10, 2, 40, 0, 64, 32), mat, 1.2, 9, 5, 0, -4.5, 0);
    const bl = pivotPart(root, mcBox(2, 6, 2, 8, 13, 64, 32), mat, -1.2, 6, -5, 0, -3, 0);
    const br = pivotPart(root, mcBox(2, 6, 2, 8, 13, 64, 32), mat, 1.2, 6, -5, 0, -3, 0);
    const tail1 = addPart(root, mcBox(1, 8, 1, 0, 15, 64, 32), mat, 0, 9.5, -10);
    tail1.rotation.x = 0.9;
    const tail2 = addPart(root, mcBox(1, 8, 1, 4, 15, 64, 32), mat, 0, 13, -15);
    tail2.rotation.x = 1.45;
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }

  // Rabbit (64x64 exact Mojang RabbitModel: head + nose + long ears + body + fluffy tail + 4 legs)
  if (t === "rabbit") {
    const tex = loadPixelTexture("/mc/entity/rabbit/rabbit_brown.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 7.5 * SCALE, 4 * SCALE);
    addPart(headPivot, mcBox(5, 4, 5, 32, 0, 64, 64), mat, 0, 0, 1.5);
    addPart(headPivot, mcBox(1, 1, 1, 32, 9, 64, 64), mat, 0, -0.5, 4.2); // nose
    addPart(headPivot, mcBox(2, 5, 1, 52, 0, 64, 64), mat, -1.5, 4.2, 0.5); // right ear
    addPart(headPivot, mcBox(2, 5, 1, 58, 0, 64, 64), mat, 1.5, 4.2, 0.5); // left ear
    root.add(headPivot);
    const body = addPart(root, mcBox(6, 5, 8, 0, 0, 64, 64), mat, 0, 4.5, -0.5);
    body.rotation.x = -0.25;
    addPart(root, mcBox(3, 3, 2, 52, 6, 64, 64), mat, 0, 5, -5.2); // fluffy tail
    const fl = pivotPart(root, mcBox(2, 7, 2, 8, 15, 64, 64), mat, -2.5, 6, 3, 0, -3, 0);
    const fr = pivotPart(root, mcBox(2, 7, 2, 0, 15, 64, 64), mat, 2.5, 6, 3, 0, -3, 0);
    const bl = pivotPart(root, mcBox(2, 4, 5, 30, 15, 64, 64), mat, -3, 3, -2, 0, -1.5, 0);
    const br = pivotPart(root, mcBox(2, 4, 5, 16, 15, 64, 64), mat, 3, 3, -2, 0, -1.5, 0);
    addPart(root, mcBox(2, 1, 7, 26, 24, 64, 64), mat, -3, 0.5, -1); // hind feet
    addPart(root, mcBox(2, 1, 7, 8, 24, 64, 64), mat, 3, 0.5, -1);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }

  // Bee (64x64 with antennae, translucent flapping wings, and 6 tiny legs)
  if (t === "bee") {
    const tex = loadPixelTexture("/mc/entity/bee/bee.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1, side: THREE.DoubleSide });
    const root = new THREE.Group();
    addPart(root, mcBox(7, 7, 10, 0, 0, 64, 64), mat, 0, 6, 0, false);
    addPart(root, mcBox(1, 2, 3, 2, 0, 64, 64), mat, -1.5, 8, 6.2, false); // right antenna
    addPart(root, mcBox(1, 2, 3, 2, 3, 64, 64), mat, 1.5, 8, 6.2, false); // left antenna
    const wingMat = new THREE.MeshLambertMaterial({ color: 0xe6f4ff, transparent: true, opacity: 0.55, side: THREE.DoubleSide });
    const rw = pivotPart(root, new THREE.BoxGeometry(9 * SCALE, 0.4 * SCALE, 6 * SCALE), wingMat, -2, 9.8, 0.5, -4.5, 0, 0);
    const lw = pivotPart(root, new THREE.BoxGeometry(9 * SCALE, 0.4 * SCALE, 6 * SCALE), wingMat, 2, 9.8, 0.5, 4.5, 0, 0);
    for (const z of [-2.5, 0, 2.5]) {
      addPart(root, mcBox(1, 2, 1, 26, 1, 64, 64), mat, -2, 2, z, false);
      addPart(root, mcBox(1, 2, 1, 26, 1, 64, 64), mat, 2, 2, z, false);
    }
    root.userData.rig = { wings: [rw, lw], wingSpeed: 28, wingAmp: 0.45, walkPhase: Math.random() * 6 };
    return root;
  }

  // Bat (32x32 modern 1.20.3+ BatModel with ears and flapping wings)
  if (t === "bat") {
    const tex = loadPixelTexture("/mc/entity/bat/bat.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1, side: THREE.DoubleSide });
    const root = new THREE.Group();
    addPart(root, mcBox(4, 3, 3, 0, 7, 32, 32), mat, 0, 8.5, 0, false); // head
    addPart(root, mcBox(2, 3, 1, 1, 15, 32, 32), mat, -1.5, 11, 0, false); // right ear
    addPart(root, mcBox(2, 3, 1, 8, 15, 32, 32), mat, 1.5, 11, 0, false); // left ear
    addPart(root, mcBox(3, 5, 3, 0, 0, 32, 32), mat, 0, 5, 0, false); // body
    const rw = pivotPart(root, mcBox(8, 7, 0.5, 12, 0, 32, 32), mat, -1.5, 6, 0, -4, 0, 0);
    const lw = pivotPart(root, mcBox(8, 7, 0.5, 12, 7, 32, 32), mat, 1.5, 6, 0, 4, 0, 0);
    root.userData.rig = { wings: [rw, lw], wingSpeed: 18, wingAmp: 0.6, walkPhase: Math.random() * 6 };
    return root;
  }

  // Illager family (Pillager, Vindicator, Evoker, Illusioner)
  if (t === "pillager" || t === "vindicator" || t === "evoker" || t === "illusioner") {
    const tex = loadPixelTexture(`/mc/entity/illager/${t}.png`);
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 24 * SCALE, 0);
    addPart(headPivot, mcBox(8, 10, 8, 0, 0, 64, 64), mat, 0, 5, 0);
    addPart(headPivot, mcBox(2, 4, 2, 24, 0, 64, 64), mat, 0, 2, 5);
    root.add(headPivot);
    addPart(root, mcBox(8, 12, 6, 16, 20, 64, 64), mat, 0, 18, 0);
    addPart(root, mcBox(8, 18, 6, 0, 38, 64, 64, 0.35), mat, 0, 15, 0); // coat
    const rightArm = pivotPart(root, mcBox(4, 12, 4, 40, 46, 64, 64), mat, -6, 22, 0, 0, -4, 0);
    const leftArm = pivotPart(root, mcBox(4, 12, 4, 40, 46, 64, 64), mat, 6, 22, 0, 0, -4, 0);
    const rightLeg = pivotPart(root, mcBox(4, 12, 4, 0, 22, 64, 64), mat, -2, 12, 0, 0, -6, 0);
    const leftLeg = pivotPart(root, mcBox(4, 12, 4, 0, 22, 64, 64), mat, 2, 12, 0, 0, -6, 0);
    root.userData.rig = { headPivot, rightArm, leftArm, rightLeg, leftLeg, walkPhase: 0 };
    return root;
  }

  // Blaze (64x32 glowing head + 12 spinning rods in 3 rings)
  if (t === "blaze") {
    const tex = loadPixelTexture("/mc/entity/blaze/blaze.png");
    const mat = new THREE.MeshBasicMaterial({ map: tex });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 20 * SCALE, 0);
    addPart(headPivot, mcBox(8, 8, 8, 0, 0, 64, 32), mat, 0, 4, 0, false);
    root.add(headPivot);
    const rods = new THREE.Group();
    const rings = [
      { r: 8, y: 17, offset: 0 },
      { r: 6.5, y: 11, offset: Math.PI / 4 },
      { r: 4.5, y: 5, offset: Math.PI / 8 },
    ];
    for (const ring of rings) {
      for (let i = 0; i < 4; i++) {
        const a = ring.offset + (i / 4) * Math.PI * 2;
        addPart(rods, mcBox(2, 8, 2, 0, 16, 64, 32), mat, Math.cos(a) * ring.r, ring.y, Math.sin(a) * ring.r, false);
      }
    }
    root.add(rods);
    root.userData.rig = { headPivot, spinGroup: rods, spinSpeed: 2.2, walkPhase: Math.random() * 6 };
    return root;
  }

  // Ghast / Happy Ghast (4x4x4 block giant floating cube + 9 swaying tentacles)
  if (t === "ghast" || t === "happy_ghast") {
    const isHappy = t === "happy_ghast";
    const tex = loadPixelTexture(isHappy ? "/mc/entity/ghast/happy_ghast.png" : "/mc/entity/ghast/ghast.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const texH = isHappy ? 64 : 32;
    const root = new THREE.Group();
    // 16x16x16 scaled by 4 = 4x4x4 blocks; centered at y=8 so bottom sits at y=0 and top at y=4 blocks
    addPart(root, mcBox(16, 16, 16, 0, 0, 64, texH), mat, 0, 8, 0, false);
    const tentacles = [];
    const lens = [9, 11, 13, 10, 12, 9, 11, 10, 12];
    for (let i = 0; i < 9; i++) {
      const gx = (i % 3) - 1;
      const gz = Math.floor(i / 3) - 1;
      const len = lens[i];
      const piv = pivotPart(root, mcBox(2, len, 2, 0, 0, 64, texH), mat, gx * 4.5, 0, gz * 4.5, 0, -len * 0.5, 0);
      tentacles.push(piv);
    }
    root.scale.set(4, 4, 4);
    root.userData.rig = { tentacles, walkPhase: Math.random() * 6 };
    return root;
  }

  // Guardian / Elder Guardian (64x64 cube + spikes + animated 3-segment tail fin)
  if (t === "guardian" || t === "elder_guardian") {
    const tex = loadPixelTexture(t === "elder_guardian" ? "/mc/entity/guardian/guardian_elder.png" : "/mc/entity/guardian/guardian.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    addPart(root, mcBox(12, 12, 12, 0, 0, 64, 64), mat, 0, 8, 0, false);
    addPart(root, mcBox(2, 12, 12, 0, 28, 64, 64), mat, -7, 8, 0, false);
    addPart(root, mcBox(2, 12, 12, 0, 28, 64, 64), mat, 7, 8, 0, false);
    addPart(root, mcBox(12, 2, 12, 16, 40, 64, 64), mat, 0, 15, 0, false);
    addPart(root, mcBox(12, 2, 12, 16, 40, 64, 64), mat, 0, 1, 0, false);
    // 12 protruding spikes
    const spikePos = [
      [-6, 14, 0, 0, 0, 0.78], [6, 14, 0, 0, 0, -0.78],
      [-6, 2, 0, 0, 0, 2.35], [6, 2, 0, 0, 0, -2.35],
      [0, 14, 6, 0.78, 0, 0], [0, 14, -6, -0.78, 0, 0],
      [0, 2, 6, 2.35, 0, 0], [0, 2, -6, -2.35, 0, 0],
      [-6, 8, 6, 0.78, 0, 0.78], [6, 8, 6, 0.78, 0, -0.78],
      [-6, 8, -6, -0.78, 0, 0.78], [6, 8, -6, -0.78, 0, -0.78],
    ];
    for (const [sx, sy, sz, rx, ry, rz] of spikePos) {
      const sp = addPart(root, mcBox(2, 9, 2, 0, 0, 64, 64), mat, sx, sy, sz, false);
      sp.rotation.set(rx, ry, rz);
    }
    const tail = pivotPart(root, mcBox(4, 4, 8, 40, 0, 64, 64), mat, 0, 8, -6, 0, 0, -4);
    addPart(tail, mcBox(3, 3, 7, 0, 54, 64, 64), mat, 0, 0, -10.5, false);
    addPart(tail, mcBox(2, 2, 6, 41, 32, 64, 64), mat, 0, 0, -16, false);
    addPart(tail, mcBox(1, 9, 9, 25, 19, 64, 64), mat, 0, 0, -21, false);
    if (t === "elder_guardian") root.scale.set(2.1, 2.1, 2.1);
    root.userData.rig = { tailFin: tail, walkPhase: Math.random() * 6 };
    return root;
  }

  // Llama / Trader Llama (128x64 exact Mojang LlamaModel UVs: snout + neck/head + ears + rotated 12x18x10 body + 4 legs)
  if (t === "llama" || t === "trader_llama") {
    const tex = loadPixelTexture("/mc/entity/llama/llama_creamy.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 17 * SCALE, 6 * SCALE);
    addPart(headPivot, mcBox(8, 18, 6, 0, 14, 128, 64), mat, 0, 7, 0); // head + long neck
    addPart(headPivot, mcBox(4, 4, 9, 0, 0, 128, 64), mat, 0, 13, 5.5); // snout
    addPart(headPivot, mcBox(3, 3, 2, 17, 0, 128, 64), mat, -2.5, 17.5, 0); // right ear
    addPart(headPivot, mcBox(3, 3, 2, 17, 0, 128, 64), mat, 2.5, 17.5, 0); // left ear
    root.add(headPivot);
    const body = addPart(root, mcBox(12, 18, 10, 29, 0, 128, 64), mat, 0, 19, 0);
    body.rotation.x = Math.PI / 2;
    const fl = pivotPart(root, mcBox(4, 14, 4, 29, 29, 128, 64), mat, -3.5, 14, 6, 0, -7, 0);
    const fr = pivotPart(root, mcBox(4, 14, 4, 29, 29, 128, 64), mat, 3.5, 14, 6, 0, -7, 0);
    const bl = pivotPart(root, mcBox(4, 14, 4, 29, 29, 128, 64), mat, -3.5, 14, -5, 0, -7, 0);
    const br = pivotPart(root, mcBox(4, 14, 4, 29, 29, 128, 64), mat, 3.5, 14, -5, 0, -7, 0);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }
  if (t === "panda") {
    const tex = loadPixelTexture("/mc/entity/panda/panda.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 12 * SCALE, 12 * SCALE);
    addPart(headPivot, mcBox(13, 10, 9, 0, 6, 64, 64), mat, 0, 0, 2);
    addPart(headPivot, mcBox(5, 4, 1, 52, 25, 64, 64), mat, -6, 6, 2); // right ear
    addPart(headPivot, mcBox(5, 4, 1, 52, 25, 64, 64), mat, 6, 6, 2); // left ear
    root.add(headPivot);
    addPart(root, mcBox(18, 13, 26, 0, 25, 64, 64), mat, 0, 14, 0);
    const fl = pivotPart(root, mcBox(6, 9, 6, 40, 0, 64, 64), mat, -5.5, 9, 9, 0, -4.5, 0);
    const fr = pivotPart(root, mcBox(6, 9, 6, 40, 0, 64, 64), mat, 5.5, 9, 9, 0, -4.5, 0);
    const bl = pivotPart(root, mcBox(6, 9, 6, 40, 0, 64, 64), mat, -5.5, 9, -9, 0, -4.5, 0);
    const br = pivotPart(root, mcBox(6, 9, 6, 40, 0, 64, 64), mat, 5.5, 9, -9, 0, -4.5, 0);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }
  if (t === "goat") {
    const tex = loadPixelTexture("/mc/entity/goat/goat.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 15 * SCALE, 8 * SCALE);
    addPart(headPivot, mcBox(5, 7, 10, 34, 46, 64, 64), mat, 0, 1, 2);
    addPart(headPivot, mcBox(2, 7, 2, 12, 55, 64, 64), mat, -1.8, 6.5, 0); // right horn
    addPart(headPivot, mcBox(2, 7, 2, 12, 55, 64, 64), mat, 1.8, 6.5, 0); // left horn
    root.add(headPivot);
    addPart(root, mcBox(9, 11, 16, 1, 1, 64, 64), mat, 0, 14, 0);
    const fl = pivotPart(root, mcBox(3, 10, 3, 49, 2, 64, 64), mat, -3, 10, 5, 0, -5, 0);
    const fr = pivotPart(root, mcBox(3, 10, 3, 35, 2, 64, 64), mat, 3, 10, 5, 0, -5, 0);
    const bl = pivotPart(root, mcBox(3, 10, 3, 49, 29, 64, 64), mat, -3, 10, -5, 0, -5, 0);
    const br = pivotPart(root, mcBox(3, 10, 3, 36, 29, 64, 64), mat, 3, 10, -5, 0, -5, 0);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }
  if (t === "parrot") {
    const tex = loadPixelTexture("/mc/entity/parrot/parrot_red_blue.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    addPart(root, mcBox(2, 3, 2, 2, 2, 32, 32), mat, 0, 9.5, 1, false); // head
    addPart(root, mcBox(1, 2, 2, 11, 7, 32, 32), mat, 0, 9, 2.5, false); // beak
    addPart(root, mcBox(0.5, 2, 3, 2, 18, 32, 32), mat, 0, 11.5, 0.5, false); // crest feather
    addPart(root, mcBox(3, 6, 3, 2, 8, 32, 32), mat, 0, 5, 0, false); // body
    addPart(root, mcBox(1, 5, 3, 19, 8, 32, 32), mat, -2, 5.5, 0, false); // right wing
    addPart(root, mcBox(1, 5, 3, 19, 8, 32, 32), mat, 2, 5.5, 0, false); // left wing
    const tail = addPart(root, mcBox(2, 4, 1, 22, 1, 32, 32), mat, 0, 2, -2, false);
    tail.rotation.x = 0.35;
    addPart(root, mcBox(1, 2, 1, 14, 18, 32, 32), mat, -1, 1, 0, false);
    addPart(root, mcBox(1, 2, 1, 14, 18, 32, 32), mat, 1, 1, 0, false);
    return root;
  }
  // Phantom (64x64 + glowing green eyes + flapping wings + tail)
  if (t === "phantom") {
    const tex = loadPixelTexture("/mc/entity/phantom/phantom.png");
    const eyeTex = loadPixelTexture("/mc/entity/phantom/phantom_eyes.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const eyeMat = new THREE.MeshBasicMaterial({ map: eyeTex, transparent: true, alphaTest: 0.1 });
    const root = new THREE.Group();
    addPart(root, mcBox(7, 3, 5, 0, 0, 64, 64), mat, 0, 4, 6, false);
    addPart(root, mcBox(7, 3, 5, 0, 0, 64, 64, 0.08), eyeMat, 0, 4, 6, false);
    addPart(root, mcBox(5, 3, 9, 0, 8, 64, 64), mat, 0, 4, 0, false);
    addPart(root, mcBox(3, 2, 6, 3, 20, 64, 64), mat, 0, 4, -7, false); // tail
    addPart(root, mcBox(1, 1, 6, 4, 29, 64, 64), mat, 0, 3.8, -12.5, false); // tail tip
    const rw = pivotPart(root, mcBox(13, 1, 9, 23, 12, 64, 64), mat, -2.5, 4.5, 0, -6.5, 0, 0);
    const lw = pivotPart(root, mcBox(13, 1, 9, 23, 12, 64, 64), mat, 2.5, 4.5, 0, 6.5, 0, 0);
    root.userData.rig = { wings: [rw, lw], wingSpeed: 7, wingAmp: 0.38, walkPhase: Math.random() * 6 };
    return root;
  }

  // Warden (128x128 full body: head + sculpted tendrils + torso + glowing bioluminescent layer + massive arms + legs)
  if (t === "warden") {
    const tex = loadPixelTexture("/mc/entity/warden/warden.png");
    const glowTex = loadPixelTexture("/mc/entity/warden/warden_bioluminescent_layer.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const glowMat = new THREE.MeshBasicMaterial({ map: glowTex, transparent: true, alphaTest: 0.1, side: THREE.DoubleSide });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 34 * SCALE, 0);
    addPart(headPivot, mcBox(16, 16, 10, 0, 32, 128, 128), mat, 0, 8, 0);
    addPart(headPivot, mcBox(16, 16, 10, 0, 32, 128, 128, 0.1), glowMat, 0, 8, 0, false);
    addPart(headPivot, mcBox(10, 10, 0.5, 58, 0, 128, 128), mat, -12, 14, 0, false); // right tendril
    addPart(headPivot, mcBox(10, 10, 0.5, 58, 0, 128, 128, 0.08), glowMat, -12, 14, 0, false);
    addPart(headPivot, mcBox(10, 10, 0.5, 58, 10, 128, 128), mat, 12, 14, 0, false); // left tendril
    addPart(headPivot, mcBox(10, 10, 0.5, 58, 10, 128, 128, 0.08), glowMat, 12, 14, 0, false);
    root.add(headPivot);
    addPart(root, mcBox(18, 21, 11, 0, 0, 128, 128), mat, 0, 23.5, 0);
    addPart(root, mcBox(18, 21, 11, 0, 0, 128, 128, 0.1), glowMat, 0, 23.5, 0, false);
    const rightArm = pivotPart(root, mcBox(8, 28, 8, 44, 50, 128, 128), mat, -13, 33, 0, 0, -12, 0);
    const leftArm = pivotPart(root, mcBox(8, 28, 8, 0, 58, 128, 128), mat, 13, 33, 0, 0, -12, 0);
    addPart(rightArm, mcBox(8, 28, 8, 44, 50, 128, 128, 0.1), glowMat, 0, -12, 0, false);
    addPart(leftArm, mcBox(8, 28, 8, 0, 58, 128, 128, 0.1), glowMat, 0, -12, 0, false);
    const rightLeg = pivotPart(root, mcBox(6, 13, 6, 76, 48, 128, 128), mat, -5, 13, 0, 0, -6.5, 0);
    const leftLeg = pivotPart(root, mcBox(6, 13, 6, 76, 76, 128, 128), mat, 5, 13, 0, 0, -6.5, 0);
    root.userData.rig = { headPivot, rightArm, leftArm, rightLeg, leftLeg, walkPhase: 0 };
    return root;
  }

  // Slime (translucent outer gel + opaque inner body + eyes & mouth)
  if (t === "slime") {
    const tex = loadPixelTexture("/mc/entity/slime/slime.png");
    const outerMat = new THREE.MeshLambertMaterial({ map: tex, transparent: true, opacity: 0.72 });
    const innerMat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    addPart(root, mcBox(12, 12, 12, 0, 16, 64, 32), innerMat, 0, 8, 0, false); // inner cube
    addPart(root, mcBox(2.5, 2.5, 2.5, 32, 0, 64, 32), innerMat, -3, 10, 5.5, false); // right eye
    addPart(root, mcBox(2.5, 2.5, 2.5, 32, 4, 64, 32), innerMat, 3, 10, 5.5, false); // left eye
    addPart(root, mcBox(1.5, 1.5, 1.5, 32, 8, 64, 32), innerMat, 0, 6, 5.8, false); // mouth
    addPart(root, mcBox(16, 16, 16, 0, 0, 64, 32), outerMat, 0, 8, 0); // outer gel
    return root;
  }

  // Magma Cube (64x64 opaque stacked basalt slices + glowing lava core)
  if (t === "magma_cube") {
    const tex = loadPixelTexture("/mc/entity/slime/magmacube.png");
    const sliceMat = new THREE.MeshLambertMaterial({ map: tex });
    const coreMat = new THREE.MeshBasicMaterial({ map: tex });
    const root = new THREE.Group();
    addPart(root, mcBox(9, 9, 9, 0, 16, 64, 64), coreMat, 0, 8, 0, false); // glowing lava core
    for (let i = 0; i < 8; i++) {
      const u = i === 2 ? 24 : i === 3 ? 24 : 0;
      const v = i === 2 ? 10 : i === 3 ? 19 : i * 1;
      addPart(root, mcBox(14, 1.5, 14, u, v, 64, 64), sliceMat, 0, 1 + i * 2, 0);
    }
    return root;
  }

  // Sulfur Cube (128x128 outer translucent + inner opaque)
  if (t === "sulfur_cube") {
    const outerMat = new THREE.MeshLambertMaterial({ map: loadPixelTexture("/mc/entity/sulfur_cube/sulfur_cube_outer.png"), transparent: true, opacity: 0.78 });
    const innerMat = new THREE.MeshLambertMaterial({ map: loadPixelTexture("/mc/entity/sulfur_cube/sulfur_cube_inner.png") });
    const root = new THREE.Group();
    addPart(root, mcBox(10, 10, 10, 0, 0, 128, 128), innerMat, 0, 8, 0, false);
    addPart(root, mcBox(16, 16, 16, 0, 0, 128, 128), outerMat, 0, 8, 0);
    return root;
  }

  // Hoglin & Zoglin (128x64 Nether boar: massive head + curved tusks + floppy ears + mane + 4 legs)
  if (t === "hoglin" || t === "zoglin") {
    const tex = loadPixelTexture(t === "zoglin" ? "/mc/entity/hoglin/zoglin.png" : "/mc/entity/hoglin/hoglin.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 19 * SCALE, 12 * SCALE);
    const headMesh = addPart(headPivot, mcBox(14, 6, 19, 61, 1, 128, 64), mat, 0, -2, 7);
    headMesh.rotation.x = 0.65;
    addPart(headPivot, mcBox(2, 11, 2, 1, 13, 128, 64), mat, -7.2, -1, 13); // right tusk
    addPart(headPivot, mcBox(2, 11, 2, 10, 13, 128, 64), mat, 7.2, -1, 13); // left tusk
    const rEar = addPart(headPivot, mcBox(6, 1, 4, 1, 1, 128, 64), mat, -9, 2, 1);
    rEar.rotation.z = -0.65;
    const lEar = addPart(headPivot, mcBox(6, 1, 4, 1, 6, 128, 64), mat, 9, 2, 1);
    lEar.rotation.z = 0.65;
    root.add(headPivot);
    addPart(root, mcBox(16, 14, 26, 1, 1, 128, 64), mat, 0, 17, 0); // body
    addPart(root, mcBox(1, 10, 19, 90, 33, 128, 64), mat, 0, 26, 2, false); // dorsal mane
    const fl = pivotPart(root, mcBox(6, 14, 6, 66, 42, 128, 64), mat, -4.5, 14, 8, 0, -7, 0);
    const fr = pivotPart(root, mcBox(6, 14, 6, 41, 42, 128, 64), mat, 4.5, 14, 8, 0, -7, 0);
    const bl = pivotPart(root, mcBox(5, 11, 5, 21, 45, 128, 64), mat, -4.5, 11, -9, 0, -5.5, 0);
    const br = pivotPart(root, mcBox(5, 11, 5, 0, 45, 128, 64), mat, 4.5, 11, -9, 0, -5.5, 0);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }

  // Strider (64x128 Nether lava-strider: square head-body + 2 tall legs + 6 side bristles)
  if (t === "strider") {
    const tex = loadPixelTexture("/mc/entity/strider/strider.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1, side: THREE.DoubleSide });
    const root = new THREE.Group();
    addPart(root, mcBox(16, 14, 16, 0, 0, 64, 128), mat, 0, 23, 0);
    // 6 side bristles (3 per side)
    const bristleYs = [28, 24, 20];
    const bristleVs = [33, 49, 65];
    for (let i = 0; i < 3; i++) {
      const rb = addPart(root, mcBox(10, 0.5, 14, 4, bristleVs[i], 64, 128), mat, -12, bristleYs[i], 0, false);
      rb.rotation.z = 0.9;
      const lb = addPart(root, mcBox(10, 0.5, 14, 4, bristleVs[i], 64, 128), mat, 12, bristleYs[i], 0, false);
      lb.rotation.z = -0.9;
    }
    const rightLeg = pivotPart(root, mcBox(4, 16, 4, 0, 32, 64, 128), mat, -4, 16, 0, 0, -8, 0);
    const leftLeg = pivotPart(root, mcBox(4, 16, 4, 0, 55, 64, 128), mat, 4, 16, 0, 0, -8, 0);
    root.userData.rig = { rightLeg, leftLeg, walkPhase: 0 };
    return root;
  }

  // Wither Boss (64x64: 3 skulls + ribcage spine + 3 ribs + tail)
  if (t === "wither") {
    const tex = loadPixelTexture("/mc/entity/wither/wither.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 38 * SCALE, 0);
    addPart(headPivot, mcBox(8, 8, 8, 0, 0, 64, 64), mat, 0, 4, 0); // center skull
    root.add(headPivot);
    addPart(root, mcBox(6, 6, 6, 32, 0, 64, 64), mat, -10, 37, 0); // right skull
    addPart(root, mcBox(6, 6, 6, 32, 0, 64, 64), mat, 10, 37, 0); // left skull
    addPart(root, mcBox(20, 3, 3, 0, 16, 64, 64), mat, 0, 33, 0); // shoulders
    addPart(root, mcBox(3, 10, 3, 0, 22, 64, 64), mat, 0, 26, 0); // spine
    addPart(root, mcBox(11, 2, 2, 24, 22, 64, 64), mat, 0, 30, 0); // rib 1
    addPart(root, mcBox(11, 2, 2, 24, 22, 64, 64), mat, 0, 27, 0); // rib 2
    addPart(root, mcBox(11, 2, 2, 24, 22, 64, 64), mat, 0, 24, 0); // rib 3
    const tail = addPart(root, mcBox(3, 8, 3, 12, 22, 64, 64), mat, 0, 17, -1.5);
    tail.rotation.x = 0.25;
    root.userData.rig = { headPivot, walkPhase: 0 };
    return root;
  }

  // Ender Dragon (256x256: body + segmented neck + horned head with glowing purple eyes + huge flapping wings + segmented tail)
  if (t === "ender_dragon") {
    const tex = loadPixelTexture("/mc/entity/enderdragon/dragon.png");
    const eyeTex = loadPixelTexture("/mc/entity/enderdragon/dragon_eyes.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1, side: THREE.DoubleSide });
    const eyeMat = new THREE.MeshBasicMaterial({ map: eyeTex, transparent: true, alphaTest: 0.1 });
    const root = new THREE.Group();
    // Main body
    addPart(root, mcBox(24, 24, 64, 0, 0, 256, 256), mat, 0, 26, 0);
    for (const z of [-16, 0, 16]) {
      addPart(root, mcBox(2, 12, 12, 220, 53, 256, 256), mat, 0, 42, z); // dorsal spines
    }
    // Segmented neck (+Z)
    for (let i = 0; i < 5; i++) {
      addPart(root, mcBox(10, 10, 10, 192, 104, 256, 256), mat, 0, 26 + i * 1.5, 36 + i * 10);
      addPart(root, mcBox(2, 4, 6, 48, 0, 256, 256), mat, 0, 33 + i * 1.5, 36 + i * 10);
    }
    // Head + snout + jaw + horns + glowing purple eyes
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 34 * SCALE, 86 * SCALE);
    addPart(headPivot, mcBox(16, 16, 16, 112, 30, 256, 256), mat, 0, 0, 6);
    addPart(headPivot, mcBox(16, 16, 16, 112, 30, 256, 256, 0.12), eyeMat, 0, 0, 6, false);
    addPart(headPivot, mcBox(12, 5, 16, 176, 44, 256, 256), mat, 0, -1, 20); // upper snout
    addPart(headPivot, mcBox(12, 4, 16, 176, 65, 256, 256), mat, 0, -6, 19); // lower jaw
    addPart(headPivot, mcBox(2, 4, 6, 0, 0, 256, 256), mat, -4, 10, 4); // right horn
    addPart(headPivot, mcBox(2, 4, 6, 0, 0, 256, 256), mat, 4, 10, 4); // left horn
    root.add(headPivot);
    // Segmented tail (-Z)
    for (let i = 0; i < 10; i++) {
      const sz = Math.max(5, 10 - i * 0.45);
      addPart(root, mcBox(sz, sz, 10, 192, 104, 256, 256), mat, 0, 26 - i * 0.8, -36 - i * 10);
    }
    // Huge flapping wings
    const wingMemMat = new THREE.MeshLambertMaterial({ color: 0x1a1520, side: THREE.DoubleSide });
    const rw = new THREE.Group();
    rw.position.set(-12 * SCALE, 34 * SCALE, 8 * SCALE);
    addPart(rw, mcBox(56, 8, 8, 112, 88, 256, 256), mat, -28, 0, 0);
    addPart(rw, new THREE.BoxGeometry(56 * SCALE, 1 * SCALE, 52 * SCALE), wingMemMat, -28, 0, -24, false);
    addPart(rw, mcBox(56, 4, 4, 112, 136, 256, 256), mat, -84, 0, 0);
    addPart(rw, new THREE.BoxGeometry(56 * SCALE, 1 * SCALE, 44 * SCALE), wingMemMat, -84, 0, -20, false);
    root.add(rw);
    const lw = new THREE.Group();
    lw.position.set(12 * SCALE, 34 * SCALE, 8 * SCALE);
    addPart(lw, mcBox(56, 8, 8, 112, 88, 256, 256), mat, 28, 0, 0);
    addPart(lw, new THREE.BoxGeometry(56 * SCALE, 1 * SCALE, 52 * SCALE), wingMemMat, 28, 0, -24, false);
    addPart(lw, mcBox(56, 4, 4, 112, 136, 256, 256), mat, 84, 0, 0);
    addPart(lw, new THREE.BoxGeometry(56 * SCALE, 1 * SCALE, 44 * SCALE), wingMemMat, 84, 0, -20, false);
    root.add(lw);
    // Folded legs
    addPart(root, mcBox(8, 24, 8, 112, 104, 256, 256), mat, -12, 8, 16);
    addPart(root, mcBox(8, 24, 8, 112, 104, 256, 256), mat, 12, 8, 16);
    addPart(root, mcBox(14, 28, 14, 0, 0, 256, 256), mat, -14, 6, -18);
    addPart(root, mcBox(14, 28, 14, 0, 0, 256, 256), mat, 14, 6, -18);
    root.userData.rig = { headPivot, wings: [rw, lw], wingSpeed: 3.2, wingAmp: 0.35, walkPhase: Math.random() * 6 };
    return root;
  }

  // Shulker (64x64 purple shell base + peeking lid + inner head)
  if (t === "shulker") {
    const tex = loadPixelTexture("/mc/entity/shulker/shulker.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    addPart(root, mcBox(16, 8, 16, 0, 28, 64, 64), mat, 0, 4, 0); // base shell
    addPart(root, mcBox(6, 6, 6, 0, 52, 64, 64), mat, 0, 8, 0); // inner head
    addPart(root, mcBox(16, 12, 16, 0, 0, 64, 64), mat, 0, 12, 0); // lid slightly open
    return root;
  }

  // Endermite (64x32 4-segment purple mite)
  if (t === "endermite") {
    const tex = loadPixelTexture("/mc/entity/endermite/endermite.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    addPart(root, mcBox(4, 3, 2, 0, 0, 64, 32), mat, 0, 1.5, 3.5, false);
    addPart(root, mcBox(6, 4, 5, 0, 5, 64, 32), mat, 0, 2, 0, false);
    addPart(root, mcBox(3, 3, 1, 0, 14, 64, 32), mat, 0, 1.5, -3, false);
    addPart(root, mcBox(2, 2, 1, 0, 18, 64, 32), mat, 0, 1, -4, false);
    return root;
  }

  // Silverfish (64x32 7 tapering gray segments + dorsal fins)
  if (t === "silverfish") {
    const tex = loadPixelTexture("/mc/entity/silverfish/silverfish.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1, side: THREE.DoubleSide });
    const root = new THREE.Group();
    const segs = [
      [3, 2, 2, 0, 0, 5],
      [4, 3, 2, 0, 4, 3],
      [6, 4, 3, 0, 9, 0.5],
      [3, 3, 3, 0, 16, -2.5],
      [2, 2, 3, 0, 22, -5.5],
      [2, 1, 2, 11, 0, -8],
      [1, 1, 2, 13, 4, -10],
    ];
    for (const [w, h, d, u, v, z] of segs) {
      addPart(root, mcBox(w, h, d, u, v, 64, 32), mat, 0, h * 0.5, z, false);
    }
    addPart(root, mcBox(10, 8, 3, 20, 0, 64, 32), mat, 0, 4, 0.5, false); // dorsal bristles
    return root;
  }

  // Ravager (128x128 massive horned illager beast)
  if (t === "ravager") {
    const tex = loadPixelTexture("/mc/entity/illager/ravager.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 26 * SCALE, 14 * SCALE);
    addPart(headPivot, mcBox(16, 20, 16, 0, 0, 128, 128), mat, 0, 0, 8);
    addPart(headPivot, mcBox(4, 8, 4, 0, 0, 128, 128), mat, 0, -4, 17); // nose
    const rHorn = addPart(headPivot, mcBox(2, 14, 4, 74, 55, 128, 128), mat, -9, 6, 12);
    rHorn.rotation.x = 1.05;
    const lHorn = addPart(headPivot, mcBox(2, 14, 4, 74, 55, 128, 128), mat, 9, 6, 12);
    lHorn.rotation.x = 1.05;
    root.add(headPivot);
    addPart(root, mcBox(16, 20, 16, 0, 55, 128, 128), mat, 0, 26, 4); // chest
    addPart(root, mcBox(14, 14, 12, 0, 91, 128, 128), mat, 0, 24, -10); // abdomen
    const fl = pivotPart(root, mcBox(8, 24, 8, 64, 0, 128, 128), mat, -7, 24, 6, 0, -12, 0);
    const fr = pivotPart(root, mcBox(8, 24, 8, 64, 0, 128, 128), mat, 7, 24, 6, 0, -12, 0);
    const bl = pivotPart(root, mcBox(8, 22, 8, 96, 0, 128, 128), mat, -7, 22, -10, 0, -11, 0);
    const br = pivotPart(root, mcBox(8, 22, 8, 96, 0, 128, 128), mat, 7, 22, -10, 0, -11, 0);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }

  // Vex & Allay (32x32 tiny floating spirits with flapping wings)
  if (t === "vex" || t === "allay") {
    const isAllay = t === "allay";
    const tex = loadPixelTexture(isAllay ? "/mc/entity/allay/allay.png" : "/mc/entity/illager/vex.png");
    const mat = isAllay
      ? new THREE.MeshBasicMaterial({ map: tex, transparent: true, alphaTest: 0.1, side: THREE.DoubleSide })
      : new THREE.MeshLambertMaterial({ map: tex, transparent: true, alphaTest: 0.1, side: THREE.DoubleSide });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 11 * SCALE, 0);
    addPart(headPivot, mcBox(5, 5, 5, 0, 0, 32, 32), mat, 0, 2.5, 0, false);
    root.add(headPivot);
    addPart(root, mcBox(3, 5, 2, 0, 10, 32, 32), mat, 0, 8.5, 0, false);
    const rightArm = pivotPart(root, mcBox(2, 4, 2, 23, 0, 32, 32), mat, -2.5, 10, 0, 0, -1.5, 0);
    const leftArm = pivotPart(root, mcBox(2, 4, 2, 23, 6, 32, 32), mat, 2.5, 10, 0, 0, -1.5, 0);
    const rw = pivotPart(root, mcBox(0.5, 5, 8, 16, 14, 32, 32), mat, -1, 10, -1.5, -3.5, 0, -3);
    const lw = pivotPart(root, mcBox(0.5, 5, 8, 16, 14, 32, 32), mat, 1, 10, -1.5, 3.5, 0, -3);
    root.userData.rig = { headPivot, rightArm, leftArm, wings: [rw, lw], wingSpeed: 16, wingAmp: 0.45, walkPhase: Math.random() * 6 };
    return root;
  }

  // Evoker Fangs (64x32 snapping jaws)
  if (t === "evoker_fangs") {
    const tex = loadPixelTexture("/mc/entity/illager/evoker_fangs.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    addPart(root, mcBox(10, 10, 10, 0, 0, 64, 32), mat, 0, 5, 0);
    const j1 = addPart(root, mcBox(4, 14, 8, 40, 0, 64, 32), mat, -2.5, 13, 0);
    j1.rotation.z = -0.25;
    const j2 = addPart(root, mcBox(4, 14, 8, 40, 0, 64, 32), mat, 2.5, 13, 0);
    j2.rotation.z = 0.25;
    return root;
  }

  // Snow Golem (64x64 two stacked snowballs + head + stick arms)
  if (t === "snow_golem") {
    const tex = loadPixelTexture("/mc/entity/snow_golem/snow_golem.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    addPart(root, mcBox(12, 12, 12, 0, 36, 64, 64), mat, 0, 6, 0); // lower snowball
    addPart(root, mcBox(10, 10, 10, 0, 16, 64, 64), mat, 0, 16, 0); // upper snowball
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 21 * SCALE, 0);
    addPart(headPivot, mcBox(8, 8, 8, 0, 0, 64, 64), mat, 0, 4, 0); // snow head
    root.add(headPivot);
    const rArm = addPart(root, mcBox(12, 2, 2, 32, 0, 64, 64), mat, -10, 18, 0);
    rArm.rotation.z = 0.45;
    const lArm = addPart(root, mcBox(12, 2, 2, 32, 0, 64, 64), mat, 10, 18, 0);
    lArm.rotation.z = -0.45;
    root.userData.rig = { headPivot, walkPhase: 0 };
    return root;
  }

  // Copper Golem (64x64 compact oxidized-copper helper with lightning-rod antenna & glowing eyes)
  if (t === "copper_golem") {
    const tex = loadPixelTexture("/mc/entity/copper_golem/copper_golem.png");
    const eyeTex = loadPixelTexture("/mc/entity/copper_golem/copper_golem_eyes.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const eyeMat = new THREE.MeshBasicMaterial({ map: eyeTex, transparent: true, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 12 * SCALE, 0);
    addPart(headPivot, mcBox(8, 5, 8, 0, 0, 64, 64), mat, 0, 2.5, 0);
    addPart(headPivot, mcBox(8, 5, 8, 0, 0, 64, 64, 0.08), eyeMat, 0, 2.5, 0, false);
    addPart(headPivot, mcBox(2, 4, 2, 37, 8, 64, 64), mat, 0, 7, 0); // lightning rod antenna
    addPart(headPivot, mcBox(4, 3, 4, 37, 0, 64, 64), mat, 0, 9.5, 0); // rod tip
    root.add(headPivot);
    addPart(root, mcBox(8, 6, 6, 0, 15, 64, 64), mat, 0, 9, 0);
    const rightArm = pivotPart(root, mcBox(3, 10, 4, 36, 16, 64, 64), mat, -5.5, 11, 0, 0, -4, 0);
    const leftArm = pivotPart(root, mcBox(3, 10, 4, 50, 16, 64, 64), mat, 5.5, 11, 0, 0, -4, 0);
    const rightLeg = pivotPart(root, mcBox(4, 5, 4, 0, 27, 64, 64), mat, -2, 5, 0, 0, -2.5, 0);
    const leftLeg = pivotPart(root, mcBox(4, 5, 4, 16, 27, 64, 64), mat, 2, 5, 0, 0, -2.5, 0);
    root.userData.rig = { headPivot, rightArm, leftArm, rightLeg, leftLeg, walkPhase: 0 };
    return root;
  }

  // Breeze (32x32 glowing-eyed head + rods + 128x128 spinning wind tornado skirt)
  if (t === "breeze") {
    const tex = loadPixelTexture("/mc/entity/breeze/breeze.png");
    const eyeTex = loadPixelTexture("/mc/entity/breeze/breeze_eyes.png");
    const windTex = loadPixelTexture("/mc/entity/breeze/breeze_wind.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const eyeMat = new THREE.MeshBasicMaterial({ map: eyeTex, transparent: true, alphaTest: 0.1 });
    const windMat = new THREE.MeshBasicMaterial({ map: windTex, transparent: true, opacity: 0.72, side: THREE.DoubleSide });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 20 * SCALE, 0);
    addPart(headPivot, mcBox(8, 8, 8, 0, 0, 32, 32), mat, 0, 4, 0);
    addPart(headPivot, mcBox(8, 8, 8, 0, 0, 32, 32, 0.08), eyeMat, 0, 4, 0, false);
    root.add(headPivot);
    const vortex = new THREE.Group();
    addPart(vortex, mcBox(14, 5, 14, 0, 0, 128, 128), windMat, 0, 16, 0, false); // upper wind ring
    addPart(vortex, mcBox(10, 6, 10, 0, 32, 128, 128), windMat, 0, 10, 0, false); // mid wind ring
    addPart(vortex, mcBox(6, 5, 6, 0, 64, 128, 128), windMat, 0, 4, 0, false); // bottom wind tip
    for (let i = 0; i < 3; i++) {
      const a = (i / 3) * Math.PI * 2;
      addPart(vortex, mcBox(2, 8, 2, 0, 17, 32, 32), mat, Math.cos(a) * 6, 14, Math.sin(a) * 6, false);
    }
    root.add(vortex);
    root.userData.rig = { headPivot, spinGroup: vortex, spinSpeed: 4.5, walkPhase: Math.random() * 6 };
    return root;
  }

  // Creaking (64x64 tall Pale Garden wooden mob with glowing orange eyes)
  if (t === "creaking") {
    const tex = loadPixelTexture("/mc/entity/creaking/creaking.png");
    const eyeTex = loadPixelTexture("/mc/entity/creaking/creaking_eyes.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const eyeMat = new THREE.MeshBasicMaterial({ map: eyeTex, transparent: true, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 34 * SCALE, 0);
    addPart(headPivot, mcBox(6, 10, 6, 0, 0, 64, 64), mat, 0, 5, 0);
    addPart(headPivot, mcBox(6, 10, 6, 0, 0, 64, 64, 0.08), eyeMat, 0, 5, 0, false);
    addPart(headPivot, mcBox(3, 6, 2, 24, 0, 64, 64), mat, -4, 10, 0); // branch horn
    addPart(headPivot, mcBox(3, 8, 2, 24, 0, 64, 64), mat, 4, 11, 0); // taller branch horn
    root.add(headPivot);
    addPart(root, mcBox(10, 14, 5, 0, 16, 64, 64), mat, 0, 27, 0);
    const rightArm = pivotPart(root, mcBox(3, 24, 3, 30, 16, 64, 64), mat, -6.5, 32, 0, 0, -11, 0);
    const leftArm = pivotPart(root, mcBox(3, 24, 3, 42, 16, 64, 64), mat, 6.5, 32, 0, 0, -11, 0);
    const rightLeg = pivotPart(root, mcBox(3, 20, 3, 0, 35, 64, 64), mat, -2.5, 20, 0, 0, -10, 0);
    const leftLeg = pivotPart(root, mcBox(3, 20, 3, 12, 35, 64, 64), mat, 2.5, 20, 0, 0, -10, 0);
    root.userData.rig = { headPivot, rightArm, leftArm, rightLeg, leftLeg, walkPhase: 0 };
    return root;
  }

  // Polar Bear (128x64 large arctic bear)
  if (t === "polar_bear") {
    const tex = loadPixelTexture("/mc/entity/bear/polarbear.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 14 * SCALE, 14 * SCALE);
    addPart(headPivot, mcBox(7, 7, 7, 0, 0, 128, 64), mat, 0, 0, 3);
    addPart(headPivot, mcBox(5, 3, 3, 0, 44, 128, 64), mat, 0, -2, 7.5); // snout
    addPart(headPivot, mcBox(2, 2, 1, 26, 0, 128, 64), mat, -3, 4, 2); // ears
    addPart(headPivot, mcBox(2, 2, 1, 26, 0, 128, 64), mat, 3, 4, 2);
    root.add(headPivot);
    const rear = addPart(root, mcBox(14, 14, 12, 0, 19, 128, 64), mat, 0, 15, -5);
    rear.rotation.x = Math.PI / 2;
    const front = addPart(root, mcBox(12, 12, 10, 39, 0, 128, 64), mat, 0, 15, 7);
    front.rotation.x = Math.PI / 2;
    const fl = pivotPart(root, mcBox(4, 10, 6, 50, 40, 128, 64), mat, -4, 10, 8, 0, -5, 0);
    const fr = pivotPart(root, mcBox(4, 10, 6, 50, 40, 128, 64), mat, 4, 10, 8, 0, -5, 0);
    const bl = pivotPart(root, mcBox(4, 10, 8, 50, 22, 128, 64), mat, -4.5, 10, -8, 0, -5, 0);
    const br = pivotPart(root, mcBox(4, 10, 8, 50, 22, 128, 64), mat, 4.5, 10, -8, 0, -5, 0);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }

  // Camel & Camel Husk (128x128 tall desert mount with hump & long neck)
  if (t === "camel" || t === "camel_husk") {
    const tex = loadPixelTexture(t === "camel_husk" ? "/mc/entity/camel/camel_husk.png" : "/mc/entity/camel/camel.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 24 * SCALE, 12 * SCALE);
    addPart(headPivot, mcBox(7, 14, 7, 21, 0, 128, 128), mat, 0, 6, 4); // neck/head
    addPart(headPivot, mcBox(7, 8, 11, 50, 0, 128, 128), mat, 0, 11, 11); // snout
    addPart(headPivot, mcBox(3, 1, 2, 45, 0, 128, 128), mat, -4.5, 13, 4); // ears
    addPart(headPivot, mcBox(3, 1, 2, 45, 0, 128, 128), mat, 4.5, 13, 4);
    root.add(headPivot);
    addPart(root, mcBox(15, 12, 27, 0, 25, 128, 128), mat, 0, 25, 0); // body
    addPart(root, mcBox(15, 5, 10, 74, 0, 128, 128), mat, 0, 33.5, -1); // hump
    const fl = pivotPart(root, mcBox(5, 21, 5, 0, 0, 128, 128), mat, -5, 21, 9, 0, -10.5, 0);
    const fr = pivotPart(root, mcBox(5, 21, 5, 0, 26, 128, 128), mat, 5, 21, 9, 0, -10.5, 0);
    const bl = pivotPart(root, mcBox(5, 21, 5, 58, 16, 128, 128), mat, -5, 21, -10, 0, -10.5, 0);
    const br = pivotPart(root, mcBox(5, 21, 5, 94, 16, 128, 128), mat, 5, 21, -10, 0, -10.5, 0);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }

  // Sniffer (192x192 huge 6-legged mossy ancient mob)
  if (t === "sniffer") {
    const tex = loadPixelTexture("/mc/entity/sniffer/sniffer.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 14 * SCALE, 20 * SCALE);
    addPart(headPivot, mcBox(13, 18, 11, 8, 15, 192, 192), mat, 0, 0, 5);
    addPart(headPivot, mcBox(13, 10, 9, 8, 57, 192, 192), mat, 0, -2, 14); // big nose
    addPart(headPivot, mcBox(1, 19, 7, 2, 0, 192, 192), mat, -7.2, 0, 4); // right floppy ear
    addPart(headPivot, mcBox(1, 19, 7, 48, 0, 192, 192), mat, 7.2, 0, 4); // left floppy ear
    root.add(headPivot);
    addPart(root, mcBox(25, 24, 40, 62, 68, 192, 192), mat, 0, 20, 0);
    const fl = pivotPart(root, mcBox(7, 10, 8, 0, 87, 192, 192), mat, -7.5, 10, 13, 0, -5, 0);
    const fr = pivotPart(root, mcBox(7, 10, 8, 32, 87, 192, 192), mat, 7.5, 10, 13, 0, -5, 0);
    pivotPart(root, mcBox(7, 10, 8, 0, 105, 192, 192), mat, -7.5, 10, 0, 0, -5, 0);
    pivotPart(root, mcBox(7, 10, 8, 32, 105, 192, 192), mat, 7.5, 10, 0, 0, -5, 0);
    const bl = pivotPart(root, mcBox(7, 10, 8, 0, 123, 192, 192), mat, -7.5, 10, -13, 0, -5, 0);
    const br = pivotPart(root, mcBox(7, 10, 8, 32, 123, 192, 192), mat, 7.5, 10, -13, 0, -5, 0);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }

  // Armadillo (64x64 armored shell + small head + 4 short legs + tail)
  if (t === "armadillo") {
    const tex = loadPixelTexture("/mc/entity/armadillo/armadillo.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    const headPivot = new THREE.Group();
    headPivot.position.set(0, 6 * SCALE, 6 * SCALE);
    addPart(headPivot, mcBox(3, 5, 2, 43, 15, 64, 64), mat, 0, -1, 1.5);
    addPart(headPivot, mcBox(2, 5, 0.5, 43, 10, 64, 64), mat, -2, 2, 0.5);
    addPart(headPivot, mcBox(2, 5, 0.5, 47, 10, 64, 64), mat, 2, 2, 0.5);
    root.add(headPivot);
    addPart(root, mcBox(10, 8, 12, 0, 20, 64, 64), mat, 0, 7, 0); // armored shell
    const tail = addPart(root, mcBox(2, 6, 2, 44, 53, 64, 64), mat, 0, 4, -7);
    tail.rotation.x = 0.5;
    const fl = pivotPart(root, mcBox(2, 3, 2, 42, 43, 64, 64), mat, -2, 3, 4, 0, -1.5, 0);
    const fr = pivotPart(root, mcBox(2, 3, 2, 51, 43, 64, 64), mat, 2, 3, 4, 0, -1.5, 0);
    const bl = pivotPart(root, mcBox(2, 3, 2, 42, 31, 64, 64), mat, -2, 3, -4, 0, -1.5, 0);
    const br = pivotPart(root, mcBox(2, 3, 2, 51, 31, 64, 64), mat, 2, 3, -4, 0, -1.5, 0);
    root.userData.rig = { headPivot, rightLeg: fl, leftLeg: fr, rightArm: br, leftArm: bl, walkPhase: 0 };
    return root;
  }

  // Nautilus & Zombie Nautilus (128x128 coiled shell + tentacles)
  if (t === "nautilus" || t === "zombie_nautilus") {
    const tex = loadPixelTexture(t === "zombie_nautilus" ? "/mc/entity/nautilus/zombie_nautilus.png" : "/mc/entity/nautilus/nautilus.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex, alphaTest: 0.1 });
    const root = new THREE.Group();
    addPart(root, mcBox(12, 14, 14, 0, 0, 128, 128), mat, 0, 9, -2, false); // coiled shell
    addPart(root, mcBox(8, 8, 8, 0, 28, 128, 128), mat, 0, 7, 7, false); // head
    return root;
  }

  // Cushion (64x64)
  if (t === "cushion") {
    const tex = loadPixelTexture("/mc/entity/cushion/white_cushion.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    addPart(root, mcBox(14, 4, 14, 0, 0, 64, 64), mat, 0, 2, 0);
    return root;
  }

  // End Crystal (bedrock base + 2 counter-spinning glass cubes + glowing magenta core)
  if (t === "end_crystal") {
    const root = new THREE.Group();
    const baseMat = new THREE.MeshLambertMaterial({ color: 0x3b3b3b });
    addPart(root, new THREE.BoxGeometry(0.9, 0.25, 0.9), baseMat, 0, 2, 0);
    const outer = new THREE.Mesh(
      new THREE.BoxGeometry(0.95, 0.95, 0.95),
      new THREE.MeshBasicMaterial({ color: 0xf4c8ff, transparent: true, opacity: 0.42, wireframe: false })
    );
    outer.position.y = 1.2;
    const inner = new THREE.Mesh(
      new THREE.BoxGeometry(0.72, 0.72, 0.72),
      new THREE.MeshBasicMaterial({ color: 0xff80ff, transparent: true, opacity: 0.58 })
    );
    inner.position.y = 1.2;
    const core = new THREE.Mesh(
      new THREE.BoxGeometry(0.42, 0.42, 0.42),
      new THREE.MeshBasicMaterial({ color: 0xe020ff })
    );
    core.position.y = 1.2;
    root.add(outer, inner, core);
    root.userData.rig = { crystalOuter: outer, crystalInner: inner, crystalCore: core, walkPhase: Math.random() * 6 };
    return root;
  }

  // Dropped Item entity (gently bobbing & rotating real item sprite or mini 3D block)
  if (t === "item") {
    const root = new THREE.Group();
    const spinHolder = new THREE.Group();
    spinHolder.position.y = 0.24;
    root.add(spinHolder);
    root.userData.dropHolder = spinHolder;
    root.userData.dropItemName = "";
    root.userData.rig = { spinMesh: spinHolder, walkPhase: Math.random() * 6.28 };
    const fallback = new THREE.Mesh(
      new THREE.BoxGeometry(0.22, 0.22, 0.22),
      new THREE.MeshLambertMaterial({ color: 0xb8b2a6 })
    );
    spinHolder.add(fallback);
    return root;
  }

  // Experience Orb entity (glowing green-yellow pulsing orb)
  if (t === "experience_orb") {
    const root = new THREE.Group();
    const mat = new THREE.MeshBasicMaterial({ color: 0x9bff4d, transparent: true, opacity: 0.9 });
    const orb = new THREE.Mesh(new THREE.BoxGeometry(0.18, 0.18, 0.18), mat);
    orb.position.y = 0.2;
    root.add(orb);
    root.userData.rig = { spinMesh: orb, walkPhase: Math.random() * 6.28 };
    return root;
  }

  // Arrow & Spectral Arrow projectiles (shaft + metal/gold tip + fletching)
  if (t === "arrow" || t === "spectral_arrow") {
    const isSpec = t === "spectral_arrow";
    const root = new THREE.Group();
    const shaft = new THREE.Mesh(
      new THREE.BoxGeometry(0.05, 0.05, 0.65),
      isSpec ? new THREE.MeshBasicMaterial({ color: 0xffe46b }) : new THREE.MeshLambertMaterial({ color: 0xb08a57 })
    );
    const tip = new THREE.Mesh(
      new THREE.BoxGeometry(0.09, 0.09, 0.14),
      isSpec ? new THREE.MeshBasicMaterial({ color: 0xfff5a8 }) : new THREE.MeshLambertMaterial({ color: 0xcfd6de })
    );
    tip.position.z = 0.34;
    const fletchMat = new THREE.MeshLambertMaterial({ color: isSpec ? 0xffd24d : 0xf0f0f0 });
    const f1 = new THREE.Mesh(new THREE.BoxGeometry(0.18, 0.02, 0.16), fletchMat);
    f1.position.z = -0.26;
    const f2 = new THREE.Mesh(new THREE.BoxGeometry(0.02, 0.18, 0.16), fletchMat);
    f2.position.z = -0.26;
    root.add(shaft, tip, f1, f2);
    return root;
  }

  // Thrown Trident (3D prismarine shaft + 3 prongs)
  if (t === "trident") {
    const tex = loadPixelTexture("/mc/entity/trident/trident.png");
    const mat = new THREE.MeshLambertMaterial({ map: tex });
    const root = new THREE.Group();
    addPart(root, mcBox(1.2, 1.2, 24, 0, 6, 32, 32), mat, 0, 0, 0, false); // pole
    addPart(root, mcBox(6, 1.4, 2, 4, 0, 32, 32), mat, 0, 0, 12, false); // crossbar
    addPart(root, mcBox(1.2, 1.2, 6, 0, 0, 32, 32), mat, 0, 0, 15, false); // center prong
    addPart(root, mcBox(1.2, 1.2, 5, 4, 3, 32, 32), mat, -2.5, 0, 14.5, false); // right prong
    addPart(root, mcBox(1.2, 1.2, 5, 4, 3, 32, 32), mat, 2.5, 0, 14.5, false); // left prong
    return root;
  }

  // Ghast Fireball, Blaze Small Fireball & Dragon Fireball (official vanilla billboard sprites)
  if (t === "fireball" || t === "small_fireball" || t === "dragon_fireball") {
    const isDragon = t === "dragon_fireball";
    const isLarge = t === "fireball" || isDragon;
    const sz = isDragon ? 0.95 : t === "fireball" ? 0.95 : 0.48;
    const texUrl = isDragon
      ? "/mc/entity/enderdragon/dragon_fireball.png"
      : "/mc/item/fire_charge.png";
    const cacheKey = "sprite:" + texUrl;
    let tex = texCache.get(cacheKey);
    if (!tex) {
      tex = new THREE.TextureLoader().load(texUrl);
      tex.magFilter = THREE.NearestFilter;
      tex.minFilter = THREE.NearestFilter;
      tex.generateMipmaps = false;
      tex.colorSpace = THREE.SRGBColorSpace;
      tex.flipY = true;
      texCache.set(cacheKey, tex);
    }
    const sp = new THREE.Sprite(
      new THREE.SpriteMaterial({
        map: tex,
        transparent: true,
        alphaTest: 0.1,
        depthWrite: false,
      })
    );
    sp.scale.set(sz, sz, 1);
    sp.position.y = isLarge ? 0.45 : 0.25;
    const root = new THREE.Group();
    root.add(sp);
    return root;
  }

  // Wither Skull projectile (8x8x8 floating skull from wither.png)
  if (t === "wither_skull") {
    const tex = loadPixelTexture("/mc/entity/wither/wither.png");
    const mat = new THREE.MeshBasicMaterial({ map: tex });
    const root = new THREE.Group();
    addPart(root, mcBox(8, 8, 8, 0, 0, 64, 64), mat, 0, 4, 0, false);
    root.scale.set(0.75, 0.75, 0.75);
    return root;
  }

  // Shulker Bullet (spinning pale-yellow spark)
  if (t === "shulker_bullet") {
    const tex = loadPixelTexture("/mc/entity/shulker/spark.png");
    const mat = new THREE.MeshBasicMaterial({ map: tex, transparent: true, alphaTest: 0.1 });
    const root = new THREE.Group();
    const sp = new THREE.Group();
    sp.position.y = 0.25;
    addPart(sp, mcBox(6, 6, 6, 0, 0, 64, 32), mat, 0, 0, 0, false);
    root.add(sp);
    root.userData.rig = { spinMesh: sp, walkPhase: Math.random() * 6 };
    return root;
  }

  // Wind Charge / Breeze Wind Charge (spinning wind sphere)
  if (t === "wind_charge" || t === "breeze_wind_charge") {
    const tex = loadPixelTexture("/mc/entity/projectiles/wind_charge.png");
    const mat = new THREE.MeshBasicMaterial({ map: tex, transparent: true, opacity: 0.85, side: THREE.DoubleSide });
    const root = new THREE.Group();
    const sp = new THREE.Group();
    sp.position.y = 0.25;
    addPart(sp, mcBox(6, 6, 6, 0, 0, 64, 32), mat, 0, 0, 0, false);
    root.add(sp);
    root.userData.rig = { spinMesh: sp, walkPhase: Math.random() * 6 };
    return root;
  }

  // Primed TNT (1x1x1 red-white-black explosive block)
  if (t === "tnt") {
    const root = new THREE.Group();
    const redMat = new THREE.MeshLambertMaterial({ color: 0xdb3b26 });
    const bandMat = new THREE.MeshLambertMaterial({ color: 0xf2efe9 });
    const topMat = new THREE.MeshLambertMaterial({ color: 0x3b3430 });
    addPart(root, new THREE.BoxGeometry(1, 1, 1), redMat, 0, 8, 0);
    addPart(root, new THREE.BoxGeometry(1.01, 0.34, 1.01), bandMat, 0, 8, 0, false);
    addPart(root, new THREE.BoxGeometry(0.98, 0.04, 0.98), topMat, 0, 16, 0, false);
    return root;
  }

  // Falling Block (1x1x1 sand/gravel block)
  if (t === "falling_block") {
    const root = new THREE.Group();
    const mat = new THREE.MeshLambertMaterial({ color: 0xd8cb9a });
    addPart(root, new THREE.BoxGeometry(1, 1, 1), mat, 0, 8, 0);
    return root;
  }

  // Lightning Bolt (tall glowing jagged cyan-white bolt)
  if (t === "lightning_bolt") {
    const root = new THREE.Group();
    const mat = new THREE.MeshBasicMaterial({ color: 0xdff6ff, transparent: true, opacity: 0.9 });
    const segs = [
      [0, 3, 0], [0.25, 9, -0.15], [-0.2, 15, 0.2], [0.15, 21, -0.1],
    ];
    for (const [x, y, z] of segs) {
      const m = new THREE.Mesh(new THREE.BoxGeometry(0.32, 6.2, 0.32), mat);
      m.position.set(x, y, z);
      root.add(m);
    }
    return root;
  }

  // Area Effect Cloud (translucent glowing potion ring on the ground)
  if (t === "area_effect_cloud") {
    const root = new THREE.Group();
    const disc = new THREE.Mesh(
      new THREE.CylinderGeometry(1.4, 1.4, 0.08, 16),
      new THREE.MeshBasicMaterial({ color: 0xaa44ff, transparent: true, opacity: 0.32 })
    );
    disc.position.y = 0.06;
    root.add(disc);
    return root;
  }

  // Technical / invisible marker & display entities (do not pollute the scene with gray cubes)
  if (
    t === "marker" || t === "interaction" || t === "block_display" ||
    t === "item_display" || t === "text_display" || t === "ominous_item_spawner"
  ) {
    return new THREE.Group();
  }

  // Item Frame & Glow Item Frame (flat wooden border + leather/glow backing + static displayed item)
  if (t === "item_frame" || t === "glow_item_frame") {
    const isGlow = t === "glow_item_frame";
    const root = new THREE.Group();
    const borderMat = isGlow
      ? new THREE.MeshBasicMaterial({ color: 0xdec896 })
      : new THREE.MeshLambertMaterial({ color: 0xb8945c });
    const backMat = isGlow
      ? new THREE.MeshBasicMaterial({ color: 0x5c8b78 })
      : new THREE.MeshLambertMaterial({ color: 0x6f4726 });
    const f = 0.75; // 12px outer frame
    const b = 0.0625; // 1px border width & depth
    const back = new THREE.Mesh(new THREE.BoxGeometry(f - b * 2, f - b * 2, b * 0.5), backMat);
    back.position.z = b * 0.25;
    root.add(back);
    const topBar = new THREE.Mesh(new THREE.BoxGeometry(f, b, b), borderMat);
    topBar.position.set(0, f * 0.5 - b * 0.5, b * 0.5);
    const botBar = new THREE.Mesh(new THREE.BoxGeometry(f, b, b), borderMat);
    botBar.position.set(0, -f * 0.5 + b * 0.5, b * 0.5);
    const leftBar = new THREE.Mesh(new THREE.BoxGeometry(b, f - b * 2, b), borderMat);
    leftBar.position.set(-f * 0.5 + b * 0.5, 0, b * 0.5);
    const rightBar = new THREE.Mesh(new THREE.BoxGeometry(b, f - b * 2, b), borderMat);
    rightBar.position.set(f * 0.5 - b * 0.5, 0, b * 0.5);
    root.add(topBar, botBar, leftBar, rightBar);
    const itemHolder = new THREE.Group();
    itemHolder.position.set(0, 0, b + 0.015);
    itemHolder.scale.set(1.18, 1.18, 0.35);
    root.add(itemHolder);
    root.userData.dropHolder = itemHolder;
    root.userData.dropItemName = "";
    root.userData.isItemFrame = true;
    return root;
  }

  // Painting (flat wall-mounted wooden frame + canvas)
  if (t === "painting") {
    const root = new THREE.Group();
    const frameMat = new THREE.MeshLambertMaterial({ color: 0x7d5a34 });
    const canvasMat = new THREE.MeshLambertMaterial({ color: 0x4b6b8a });
    const frame = new THREE.Mesh(new THREE.BoxGeometry(1.0, 1.0, 0.0625), frameMat);
    frame.position.z = 0.03125;
    const canvas = new THREE.Mesh(new THREE.BoxGeometry(0.86, 0.86, 0.02), canvasMat);
    canvas.position.z = 0.06;
    root.add(frame, canvas);
    root.userData.isItemFrame = true;
    return root;
  }

  // Armor Stand (stone base plate + wooden stand frame)
  if (t === "armor_stand") {
    const root = new THREE.Group();
    const baseMat = new THREE.MeshLambertMaterial({ color: 0x9b9b9b });
    const woodMat = new THREE.MeshLambertMaterial({ color: 0xb8945c });
    const addBox = (w, h, d, x, y, z, mat) => {
      const m = new THREE.Mesh(new THREE.BoxGeometry(w * SCALE, h * SCALE, d * SCALE), mat);
      m.position.set(x * SCALE, y * SCALE, z * SCALE);
      m.castShadow = true;
      root.add(m);
    };
    addBox(12, 1, 12, 0, 0.5, 0, baseMat); // base plate
    addBox(2, 11, 2, -2, 6.5, 0, woodMat); // right leg
    addBox(2, 11, 2, 2, 6.5, 0, woodMat); // left leg
    addBox(8, 2, 2, 0, 13, 0, woodMat); // waist
    addBox(2, 7, 2, -2, 17.5, 0, woodMat); // right torso post
    addBox(2, 7, 2, 2, 17.5, 0, woodMat); // left torso post
    addBox(12, 3, 3, 0, 22, 0, woodMat); // shoulders
    addBox(2, 12, 2, -6, 17, 0, woodMat); // right arm
    addBox(2, 12, 2, 6, 17, 0, woodMat); // left arm
    addBox(2, 7, 2, 0, 27, 0, woodMat); // head post
    return root;
  }

  // Leash Knot (small rope wrap on fence post)
  if (t === "leash_knot") {
    const root = new THREE.Group();
    const knot = new THREE.Mesh(
      new THREE.BoxGeometry(0.375, 0.5, 0.375),
      new THREE.MeshLambertMaterial({ color: 0x8a6439 })
    );
    knot.position.y = 0.25;
    root.add(knot);
    return root;
  }

  // Remaining projectiles & throwables (eye_of_ender, ender_pearl, egg, snowball, potions, firework_rocket, llama_spit, ice_ball, fishing_bobber)
  if (
    t === "egg" || t === "snowball" || t === "ender_pearl" || t === "eye_of_ender" ||
    t === "experience_bottle" || t === "potion" || t === "splash_potion" || t === "lingering_potion" ||
    t === "firework_rocket" || t === "llama_spit" || t === "ice_ball" || t === "fishing_bobber"
  ) {
    const colors = {
      egg: 0xe6d6b8, snowball: 0xf4f8ff, ender_pearl: 0x1b6b63, eye_of_ender: 0x38d9a9,
      experience_bottle: 0x9bff4d, potion: 0x8e5ce6, splash_potion: 0x8e5ce6, lingering_potion: 0xb05ce6,
      firework_rocket: 0xe84838, llama_spit: 0xf2f0e6, ice_ball: 0xa8e4ff, fishing_bobber: 0xd93838,
    };
    const root = new THREE.Group();
    const sz = t === "firework_rocket" ? [0.16, 0.42, 0.16] : [0.24, 0.24, 0.24];
    const mesh = new THREE.Mesh(
      new THREE.BoxGeometry(sz[0], sz[1], sz[2]),
      new THREE.MeshBasicMaterial({ color: colors[t] || 0xa7c4e5 })
    );
    mesh.position.y = 0.2;
    root.add(mesh);
    if (t === "eye_of_ender") {
      root.userData.rig = { spinMesh: mesh, walkPhase: Math.random() * 6 };
    }
    return root;
  }

  // Subtle neutral fallback marker sized from MC 26.4.1 entities_props.json when available
  const root = new THREE.Group();
  const dim = entityDims && entityDims[t];
  const fw = dim ? Math.max(0.25, Math.min(2.5, dim[0])) : 0.28;
  const fh = dim ? Math.max(0.25, Math.min(3.5, dim[1])) : 0.28;
  const marker = new THREE.Mesh(
    new THREE.BoxGeometry(fw, fh, fw),
    new THREE.MeshLambertMaterial({ color: 0xc2c8d0, transparent: true, opacity: 0.75 })
  );
  marker.position.y = fh / 2;
  root.add(marker);
  return root;
}

export function updateDroppedItemVisual(group, itemName, manifest, atlasTex) {
  if (!group || !group.userData || !group.userData.dropHolder || !manifest) return;
  const clean = (itemName || "").replace(/^minecraft:/, "");
  if (!clean || group.userData.dropItemName === clean) return;
  group.userData.dropItemName = clean;

  const holder = group.userData.dropHolder;
  while (holder.children.length > 0) {
    const ch = holder.children.pop();
    if (ch.geometry) ch.geometry.dispose();
    if (ch.material) {
      if (Array.isArray(ch.material)) ch.material.forEach((m) => m.dispose());
      else ch.material.dispose();
    }
  }

  if (manifest.itemSet && manifest.itemSet.has(clean)) {
    const tex = loadPixelTexture(`/mc/item/${clean}.png`);
    const geo = new THREE.PlaneGeometry(0.38, 0.38);
    const uv = geo.attributes.uv;
    for (let i = 0; i < uv.count; i++) {
      uv.setY(i, 1 - uv.getY(i));
    }
    uv.needsUpdate = true;
    const mat = new THREE.MeshBasicMaterial({
      map: tex,
      transparent: true,
      alphaTest: 0.2,
      side: THREE.DoubleSide,
    });
    holder.add(new THREE.Mesh(geo, mat));
    return;
  }

  const tile = manifest.blockTiles ? manifest.blockTiles[clean] : -1;
  if (tile >= 0 && atlasTex) {
    const cols = manifest.atlasCols || 32;
    const rows = manifest.atlasRows || 36;
    const col = tile % cols;
    const row = Math.floor(tile / cols);
    const u0 = (col + 0.01) / cols;
    const u1 = (col + 0.99) / cols;
    const v0 = (row + 0.01) / rows;
    const v1 = (row + 0.99) / rows;
    const geo = new THREE.BoxGeometry(0.26, 0.26, 0.26);
    const uv = geo.attributes.uv;
    for (let f = 0; f < 6; f++) {
      const o = f * 4;
      uv.setXY(o + 0, u0, v0);
      uv.setXY(o + 1, u1, v0);
      uv.setXY(o + 2, u0, v1);
      uv.setXY(o + 3, u1, v1);
    }
    uv.needsUpdate = true;
    const mesh = new THREE.Mesh(geo, new THREE.MeshLambertMaterial({ map: atlasTex, alphaTest: 0.4 }));
    mesh.castShadow = true;
    holder.add(mesh);
  }
}

export function setEntityDamageFlash(group, active) {
  const rig = group && group.userData && group.userData.rig;
  if (!rig || !rig.bodyMats) return;
  for (const m of rig.bodyMats) {
    if (m.emissive) m.emissive.setHex(active ? 0xaa1111 : 0x000000);
  }
}

export function animateEntityRig(
  group,
  movedSpeed,
  pitchDeg,
  dt,
  swingT = 0,
  sleeping = false,
  sleepFacing = "",
  sneaking = false
) {
  const rig = group.userData && group.userData.rig;
  if (!rig) return;

  if (rig.spinMesh) {
    rig.walkPhase += dt * 2.6;
    rig.spinMesh.rotation.y = rig.walkPhase;
    if (group.userData.dropHolder) {
      rig.spinMesh.position.y = 0.24 + Math.sin(rig.walkPhase * 1.4) * 0.06;
    }
    return;
  }

  // End Crystal bobbing & counter-spinning glass cubes
  if (rig.crystalOuter) {
    rig.walkPhase += dt * 2.2;
    const bob = 1.2 + Math.sin(rig.walkPhase * 1.5) * 0.16;
    rig.crystalOuter.position.y = bob;
    rig.crystalOuter.rotation.set(rig.walkPhase * 0.7, rig.walkPhase, 0);
    if (rig.crystalInner) {
      rig.crystalInner.position.y = bob;
      rig.crystalInner.rotation.set(-rig.walkPhase, rig.walkPhase * 1.3, rig.walkPhase * 0.5);
    }
    if (rig.crystalCore) {
      rig.crystalCore.position.y = bob;
      rig.crystalCore.rotation.set(rig.walkPhase * 1.2, -rig.walkPhase * 0.8, 0);
    }
    return;
  }

  // Continuous spinning sub-group (Blaze rods, Breeze wind vortex)
  if (rig.spinGroup) {
    rig.walkPhase += dt * (rig.spinSpeed || 2.5);
    rig.spinGroup.rotation.y = rig.walkPhase;
  }

  // Swaying tentacles (Ghast, Happy Ghast)
  if (rig.tentacles) {
    rig.walkPhase += dt * 2.4;
    for (let i = 0; i < rig.tentacles.length; i++) {
      rig.tentacles[i].rotation.x = Math.sin(rig.walkPhase + i * 0.7) * 0.22;
    }
  }

  // Flapping wings (Ender Dragon, Phantom, Bat, Bee, Vex, Allay)
  if (rig.wings) {
    rig.walkPhase += dt * (rig.wingSpeed || 8);
    const flap = Math.sin(rig.walkPhase) * (rig.wingAmp || 0.4);
    rig.wings[0].rotation.z = flap;
    rig.wings[1].rotation.z = -flap;
  }

  // Authentic Minecraft horizontal sleeping pose: head resting on the pillow, body flat along the mattress
  if (sleeping) {
    group.rotation.order = "YXZ";
    let yawRad = group.rotation.y;
    let ox = 0;
    let oz = 0;
    const bodyLen = 1.48;
    if (sleepFacing === "north") {
      yawRad = 0;
      oz = bodyLen;
    } else if (sleepFacing === "south") {
      yawRad = Math.PI;
      oz = -bodyLen;
    } else if (sleepFacing === "east") {
      yawRad = -Math.PI / 2;
      ox = -bodyLen;
    } else if (sleepFacing === "west") {
      yawRad = Math.PI / 2;
      ox = bodyLen;
    } else {
      ox = Math.sin(yawRad) * bodyLen;
      oz = Math.cos(yawRad) * bodyLen;
    }
    group.rotation.set(-Math.PI / 2, yawRad, 0);
    group.position.x += ox;
    group.position.y += 0.14;
    group.position.z += oz;
    if (rig.headPivot) rig.headPivot.rotation.set(0, 0, 0);
    if (rig.torsoPivot) {
      rig.torsoPivot.rotation.set(0, 0, 0);
      rig.torsoPivot.position.set(0, 12 * SCALE, 0);
    }
    if (rig.leftLeg) rig.leftLeg.rotation.x = 0;
    if (rig.rightLeg) rig.rightLeg.rotation.x = 0;
    if (rig.leftArm) rig.leftArm.rotation.set(0, 0, 0);
    if (rig.rightArm) rig.rightArm.rotation.set(0, 0, 0);
    return;
  } else if (group.rotation.x !== 0 || group.rotation.z !== 0) {
    group.rotation.x = 0;
    group.rotation.z = 0;
  }

  // Smooth Vanilla Minecraft crouching / sneaking posture (HumanoidModel.crouching: 0.5 rad forward torso lean, lowered head & shoulders, tucked hips)
  let crouch = 0;
  if (rig.torsoPivot) {
    const targetCrouch = sneaking ? 1 : 0;
    rig.crouchAmt = (rig.crouchAmt || 0) + (targetCrouch - (rig.crouchAmt || 0)) * Math.min(1, dt * 14);
    if (Math.abs(rig.crouchAmt) < 0.002) rig.crouchAmt = 0;
    crouch = rig.crouchAmt;
    rig.torsoPivot.rotation.x = 0.5 * crouch;
    rig.torsoPivot.position.set(0, (12 - 1.8 * crouch) * SCALE, -2.2 * crouch * SCALE);
    if (rig.headPivot) {
      rig.headPivot.position.set(0, (24 - 3.2 * crouch) * SCALE, 3.4 * crouch * SCALE);
    }
    if (rig.rightArm) {
      rig.rightArm.position.set(-6 * SCALE, (22 - 2.8 * crouch) * SCALE, 2.2 * crouch * SCALE);
    }
    if (rig.leftArm) {
      rig.leftArm.position.set(6 * SCALE, (22 - 2.8 * crouch) * SCALE, 2.2 * crouch * SCALE);
    }
    if (rig.rightLeg) {
      rig.rightLeg.position.set(-2 * SCALE, (12 - 1.2 * crouch) * SCALE, -2.4 * crouch * SCALE);
    }
    if (rig.leftLeg) {
      rig.leftLeg.position.set(2 * SCALE, (12 - 1.2 * crouch) * SCALE, -2.4 * crouch * SCALE);
    }
    if (group.userData && group.userData.nameTag) {
      group.userData.nameTag.position.y = 2.3 - 0.25 * crouch;
    }
  }

  if (rig.headPivot) {
    const targetPitch = ((pitchDeg || 0) * Math.PI) / 180;
    rig.headPivot.rotation.x += (targetPitch - rig.headPivot.rotation.x) * Math.min(1, dt * 12);
  }

  if (rig.tailFin) {
    rig.walkPhase += dt * (movedSpeed > 0.1 ? 11 : 4.5);
    rig.tailFin.rotation.y = Math.sin(rig.walkPhase) * (movedSpeed > 0.1 ? 0.35 : 0.16);
    return;
  }

  const armCrouchBias = -0.38 * crouch;
  if (movedSpeed > 0.15) {
    rig.walkPhase += dt * Math.min(12, movedSpeed * 2.6);
    const swing = Math.sin(rig.walkPhase) * (0.65 - 0.15 * crouch);
    if (rig.rightLeg) rig.rightLeg.rotation.x = swing;
    if (rig.leftLeg) rig.leftLeg.rotation.x = -swing;
    if (!rig.zombieArms) {
      if (rig.rightArm) rig.rightArm.rotation.x = -swing * 0.8 + armCrouchBias;
      if (rig.leftArm) rig.leftArm.rotation.x = swing * 0.8 + armCrouchBias;
    }
  } else {
    const damp = Math.min(1, dt * 10);
    if (rig.rightLeg) rig.rightLeg.rotation.x *= 1 - damp;
    if (rig.leftLeg) rig.leftLeg.rotation.x *= 1 - damp;
    if (!rig.zombieArms) {
      if (rig.rightArm) rig.rightArm.rotation.x += (armCrouchBias - rig.rightArm.rotation.x) * damp;
      if (rig.leftArm) rig.leftArm.rotation.x += (armCrouchBias - rig.leftArm.rotation.x) * damp;
    }
  }

  // Overlay active right-arm swing (dig / attack / place) in 3rd-person!
  if (swingT > 0 && rig.rightArm) {
    rig.rightArm.rotation.x = -Math.sin(swingT * Math.PI) * 1.45 - 0.35 + armCrouchBias * 0.5;
  }
}
