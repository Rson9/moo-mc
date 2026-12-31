(() => {
  const params = new URLSearchParams(window.location.search);
  if (params.get('minimap') === '0') return;

  const style = document.createElement('style');
  style.textContent = `
    .moo-minimap-wrap {
      position: fixed;
      top: calc(56px + var(--safe-top, 0px));
      right: max(12px, var(--safe-right, 0px));
      z-index: 26;
      display: flex;
      flex-direction: column;
      align-items: flex-end;
      gap: 5px;
      pointer-events: auto;
      user-select: none;
    }
    .moo-minimap-card {
      background: rgba(11, 14, 20, 0.76);
      border: 1px solid rgba(255, 255, 255, 0.16);
      border-radius: 8px;
      padding: 6px;
      backdrop-filter: blur(8px);
      -webkit-backdrop-filter: blur(8px);
      box-shadow: 0 6px 20px rgba(0, 0, 0, 0.45);
      width: 158px;
    }
    .moo-minimap-head {
      display: flex;
      align-items: center;
      justify-content: space-between;
      font-size: 10px;
      color: #d6d3d1;
      margin-bottom: 4px;
      gap: 6px;
    }
    .moo-minimap-toggle {
      background: rgba(255, 255, 255, 0.08);
      border: 1px solid rgba(255, 255, 255, 0.14);
      color: #e7e5e4;
      border-radius: 4px;
      font-size: 10px;
      padding: 1px 5px;
      cursor: pointer;
    }
    .moo-minimap-toggle:hover { background: rgba(255, 255, 255, 0.18); }
    .moo-minimap-canvas {
      display: block;
      width: 144px;
      height: 144px;
      border-radius: 4px;
      background: #0a0d13;
      border: 1px solid rgba(255, 255, 255, 0.08);
    }
    .moo-minimap-meta {
      margin-top: 4px;
      font-size: 10px;
      color: #a8a29e;
      display: flex;
      justify-content: space-between;
      font-variant-numeric: tabular-nums;
    }
    .moo-strategy-pill {
      max-width: 158px;
      background: rgba(15, 23, 42, 0.78);
      border: 1px solid rgba(128, 255, 32, 0.28);
      border-radius: 6px;
      padding: 4px 7px;
      font-size: 10px;
      line-height: 1.35;
      color: #d9f99d;
      backdrop-filter: blur(6px);
      -webkit-backdrop-filter: blur(6px);
      display: none;
      word-break: break-word;
    }
    .moo-minimap-wrap.collapsed .moo-minimap-canvas,
    .moo-minimap-wrap.collapsed .moo-minimap-meta {
      display: none;
    }
    .moo-minimap-wrap.collapsed .moo-minimap-card {
      width: auto;
      padding: 4px 8px;
    }
    .moo-minimap-wrap.collapsed .moo-minimap-head {
      margin-bottom: 0;
    }
    @media (max-width: 640px) {
      .moo-minimap-wrap { display: none; }
    }
  `;
  document.head.appendChild(style);

  const wrap = document.createElement('div');
  wrap.className = 'moo-minimap-wrap';
  wrap.innerHTML = `
    <div class="moo-minimap-card">
      <div class="moo-minimap-head">
        <span class="mc-font" id="mooMapTitle">MAP · 0 CHUNKS</span>
        <button class="moo-minimap-toggle" id="mooMapToggle" type="button" title="收起/展开探索小地图">−</button>
      </div>
      <canvas class="moo-minimap-canvas" id="mooMapCanvas" width="144" height="144"></canvas>
      <div class="moo-minimap-meta">
        <span id="mooMapPoi">POI 0</span>
        <span id="mooMapLegend">箱·炉·床·矿</span>
      </div>
    </div>
    <div class="moo-strategy-pill" id="mooStrategyPill"></div>
  `;
  document.body.appendChild(wrap);

  const canvas = document.getElementById('mooMapCanvas');
  const ctx = canvas.getContext('2d');
  const titleEl = document.getElementById('mooMapTitle');
  const poiEl = document.getElementById('mooMapPoi');
  const stratEl = document.getElementById('mooStrategyPill');
  const toggleBtn = document.getElementById('mooMapToggle');

  let collapsed = false;
  toggleBtn.addEventListener('click', () => {
    collapsed = !collapsed;
    wrap.classList.toggle('collapsed', collapsed);
    toggleBtn.textContent = collapsed ? '+' : '−';
  });

  const POI_COLORS = {
    chest: '#facc15',
    workstation: '#fb923c',
    bed: '#f87171',
    portal: '#c084fc',
    village: '#fde047',
    farm: '#4ade80',
    ore: '#38bdf8',
  };

  function drawMap(data) {
    if (!data || collapsed) return;
    const W = canvas.width;
    const H = canvas.height;
    ctx.clearRect(0, 0, W, H);
    ctx.fillStyle = '#090d14';
    ctx.fillRect(0, 0, W, H);

    const pos = Array.isArray(data.pos) ? data.pos : [0, 64, 0];
    const px = pos[0] || 0;
    const pz = pos[2] || 0;
    const scale = 0.65; // pixels per block (~220x220 blocks visible)
    const cx = W / 2;
    const cy = H / 2;

    const toX = (wx) => cx + (wx - px) * scale;
    const toY = (wz) => cy + (wz - pz) * scale;

    // 1. Subtle compass grid
    ctx.strokeStyle = 'rgba(255,255,255,0.05)';
    ctx.lineWidth = 1;
    ctx.beginPath();
    ctx.moveTo(cx, 0); ctx.lineTo(cx, H);
    ctx.moveTo(0, cy); ctx.lineTo(W, cy);
    ctx.stroke();

    // 2. Explored chunks (fog-of-war tiles)
    const chunks = Array.isArray(data.visitedChunks) ? data.visitedChunks : [];
    const tile = 16 * scale;
    ctx.fillStyle = 'rgba(74, 222, 128, 0.16)';
    ctx.strokeStyle = 'rgba(74, 222, 128, 0.08)';
    for (let i = 0; i < chunks.length; i++) {
      const ch = chunks[i];
      const sx = toX(ch[0] * 16);
      const sy = toY(ch[1] * 16);
      if (sx + tile < 0 || sx > W || sy + tile < 0 || sy > H) continue;
      ctx.fillRect(sx, sy, tile, tile);
    }

    // 3. Remembered POIs
    const pois = Array.isArray(data.pois) ? data.pois : [];
    for (let i = 0; i < pois.length; i++) {
      const p = pois[i];
      if (!p || !Array.isArray(p.pos)) continue;
      const sx = toX(p.pos[0]);
      const sy = toY(p.pos[2]);
      if (sx < -4 || sx > W + 4 || sy < -4 || sy > H + 4) continue;
      ctx.fillStyle = POI_COLORS[p.kind] || '#e5e7eb';
      const sz = (p.kind === 'chest' || p.kind === 'bed' || p.kind === 'portal') ? 4 : 3;
      ctx.fillRect(Math.round(sx - sz / 2), Math.round(sy - sz / 2), sz, sz);
    }

    // 4. Saved Marks (white diamonds)
    const marks = Array.isArray(data.marks) ? data.marks : [];
    ctx.fillStyle = '#ffffff';
    for (let i = 0; i < marks.length; i++) {
      const m = marks[i];
      if (!m || !Array.isArray(m.pos)) continue;
      const sx = toX(m.pos[0]);
      const sy = toY(m.pos[2]);
      if (sx < -4 || sx > W + 4 || sy < -4 || sy > H + 4) continue;
      ctx.beginPath();
      ctx.arc(sx, sy, 2.5, 0, Math.PI * 2);
      ctx.fill();
    }

    // 5. Player heading arrow (MC yaw: 0=+Z south, 90=-X west, 180=-Z north, -90=+X east)
    const yawRad = ((Number(data.yaw) || 0) * Math.PI) / 180;
    const dx = -Math.sin(yawRad);
    const dz = Math.cos(yawRad);
    const ang = Math.atan2(dz, dx);
    ctx.save();
    ctx.translate(cx, cy);
    ctx.rotate(ang);
    ctx.fillStyle = '#80ff20';
    ctx.strokeStyle = '#052e16';
    ctx.lineWidth = 1.2;
    ctx.beginPath();
    ctx.moveTo(6, 0);
    ctx.lineTo(-4, -3.5);
    ctx.lineTo(-2, 0);
    ctx.lineTo(-4, 3.5);
    ctx.closePath();
    ctx.fill();
    ctx.stroke();
    ctx.restore();

    // 6. North marker
    ctx.fillStyle = 'rgba(255,255,255,0.55)';
    ctx.font = 'bold 9px monospace';
    ctx.fillText('N', cx - 3, 10);

    const totalC = Number.isFinite(data.totalChunks) ? data.totalChunks : chunks.length;
    const totalP = Number.isFinite(data.totalPOIs) ? data.totalPOIs : pois.length;
    titleEl.textContent = `MAP · ${totalC}C`;
    poiEl.textContent = `记忆点 ${totalP}`;
  }

  const POI_KIND_BY_ENUM = ['', 'chest', 'workstation', 'bed', 'portal', 'village', 'farm', 'ore', 'milestone'];
  const textDecoder = new TextDecoder('utf-8');

  function decodeMapMemoryBin(buf) {
    if (!buf || buf.byteLength < 28) return null;
    const dv = new DataView(buf);
    const u8 = new Uint8Array(buf);
    // Magic "MMAP"
    if (u8[0] !== 0x4d || u8[1] !== 0x4d || u8[2] !== 0x41 || u8[3] !== 0x50) return null;
    let off = 6;
    const dimEnum = dv.getUint8(off++);
    off++; // pad
    const px = dv.getInt32(off, true); off += 4;
    const py = dv.getInt32(off, true); off += 4;
    const pz = dv.getInt32(off, true); off += 4;
    const yaw = dv.getFloat32(off, true); off += 4;

    const nChunks = dv.getUint32(off, true); off += 4;
    const visitedChunks = new Array(nChunks);
    for (let i = 0; i < nChunks; i++) {
      const cx = dv.getInt32(off, true); off += 4;
      const cz = dv.getInt32(off, true); off += 4;
      visitedChunks[i] = [cx, cz];
    }

    const nPOIs = dv.getUint16(off, true); off += 2;
    const pois = new Array(nPOIs);
    for (let i = 0; i < nPOIs; i++) {
      const kind = POI_KIND_BY_ENUM[dv.getUint8(off++)] || '';
      const x = dv.getInt32(off, true); off += 4;
      const y = dv.getInt32(off, true); off += 4;
      const z = dv.getInt32(off, true); off += 4;
      pois[i] = { kind, pos: [x, y, z] };
    }

    const nMarks = dv.getUint16(off, true); off += 2;
    const marks = new Array(nMarks);
    for (let i = 0; i < nMarks; i++) {
      const x = dv.getInt32(off, true); off += 4;
      const y = dv.getInt32(off, true); off += 4;
      const z = dv.getInt32(off, true); off += 4;
      marks[i] = { pos: [x, y, z] };
    }

    const rStr = () => {
      if (off + 2 > buf.byteLength) return '';
      const n = dv.getUint16(off, true); off += 2;
      if (n === 0 || off + n > buf.byteLength) return '';
      const s = textDecoder.decode(u8.subarray(off, off + n));
      off += n;
      return s;
    };
    const stage = rStr();
    const strategy = rStr();
    let totalChunks = visitedChunks.length;
    let totalPOIs = pois.length;
    if (off + 8 <= buf.byteLength) {
      totalChunks = dv.getUint32(off, true); off += 4;
      totalPOIs = dv.getUint32(off, true); off += 4;
    }
    const dims = ['overworld', 'the_nether', 'the_end'];
    return {
      dim: dims[dimEnum] || 'overworld',
      pos: [px, py, pz],
      yaw,
      visitedChunks,
      pois,
      marks,
      totalChunks,
      totalPOIs,
      strategy: { stage, strategy },
    };
  }

  async function poll() {
    if (document.hidden || collapsed) return;
    try {
      const res = await fetch('/api/map-memory', { cache: 'no-store' });
      if (!res.ok) return;
      const data = decodeMapMemoryBin(await res.arrayBuffer());
      if (!data) return;
      drawMap(data);
      const st = data.strategy;
      if (st && (st.stage || st.strategy)) {
        stratEl.style.display = 'block';
        stratEl.textContent = st.stage ? `🧠 ${st.stage}` : `🧠 ${st.strategy}`;
        stratEl.title = st.strategy || '';
      }
    } catch (_) {
      // ignore transient network errors
    }
  }

  poll();
  setInterval(poll, 8000);
})();
