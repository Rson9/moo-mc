(() => {
  // Real vanilla Minecraft 26.4.1 WebAudio engine:
  // Plays authentic Mojang .ogg sound events streamed from S2CPlaySound / S2CPlaySoundEntity
  // plus gentle Overworld/Nether/End vanilla background music.
  const MAX_BUFFER_CACHE = 160;
  const MAX_CONCURRENT_SFX = 18;
  const SFX_MASTER_VOL = 0.55;
  const BGM_VOL = 0.14; // keep gentle underneath livestream MiMo TTS replies

  class VanillaMcAudio {
    constructor() {
      this.soundMap = null;
      this.loadingMap = false;
      this.ctx = null;
      this.muted = true; // Default muted + lazy-loaded so first-paint uses ZERO audio bandwidth!
      this.dim = "overworld";
      this.bufferCache = new Map();
      this.pendingLoads = new Map();
      this.activeVoices = 0;
      this.lastPlayAt = new Map();
      this.bgmEl = null;
      this.bgmTimer = null;
      this.bgmPlaying = false;

      this._init();
    }

    _init() {
      // Lazy audio initialization: do NOT fetch sound_map.bin or BGM on page load while muted.
      const unlock = () => {
        if (this.muted) return;
        this._ensureCtx();
        if (this.ctx && this.ctx.state === "suspended") {
          this.ctx.resume().catch(() => {});
        }
        if (!this.soundMap) this._fetchMap();
        if (!this.bgmPlaying && this.soundMap) {
          this._scheduleBgm(2500);
        }
      };
      window.addEventListener("pointerdown", unlock, { passive: true });
      window.addEventListener("keydown", unlock, { passive: true });
    }

    _ensureCtx() {
      if (this.ctx) return this.ctx;
      const AC = window.AudioContext || window.webkitAudioContext;
      if (!AC) return null;
      try {
        this.ctx = new AC();
      } catch (_) {
        return null;
      }
      return this.ctx;
    }

    async _fetchMap() {
      if (this.loadingMap || this.soundMap) return;
      this.loadingMap = true;
      try {
        const res = await fetch("/mc-sounds/sound_map.bin", { cache: "force-cache" });
        if (res.ok) {
          this.soundMap = this._decodeSoundMapBin(await res.arrayBuffer());
          if (!this.muted && this.soundMap) {
            this._scheduleBgm(2500);
          }
        }
      } catch (_) {
      } finally {
        this.loadingMap = false;
      }
    }

    // Zero-JSON MSND v1 binary decoder: stores raw 20-byte SHA1 slices per sound event.
    _decodeSoundMapBin(buf) {
      if (!buf || buf.byteLength < 8) return null;
      const dv = new DataView(buf);
      const u8 = new Uint8Array(buf);
      if (u8[0] !== 0x4d || u8[1] !== 0x53 || u8[2] !== 0x4e || u8[3] !== 0x44) return null;
      const nEvents = dv.getUint16(6, true);
      const td = new TextDecoder("utf-8");
      const map = new Map();
      let off = 8;
      for (let i = 0; i < nEvents; i++) {
        if (off + 3 > buf.byteLength) break;
        const nameLen = u8[off++];
        const nHashes = dv.getUint16(off, true); off += 2;
        const name = td.decode(u8.subarray(off, off + nameLen));
        off += nameLen;
        const byteLen = nHashes * 20;
        if (off + byteLen > buf.byteLength) break;
        map.set(name, u8.subarray(off, off + byteLen));
        off += byteLen;
      }
      return map;
    }

    setMuted(muted) {
      this.muted = !!muted;
      if (this.muted) {
        if (this.bgmEl) {
          this.bgmEl.pause();
          this.bgmPlaying = false;
        }
        return;
      }
      this._ensureCtx();
      if (this.ctx && this.ctx.state === "suspended") {
        this.ctx.resume().catch(() => {});
      }
      if (!this.soundMap) {
        this._fetchMap();
      } else if (!this.bgmPlaying) {
        this._scheduleBgm(1500);
      }
    }

    setDim(dim) {
      const next = (dim || "overworld").replace(/^minecraft:/, "");
      if (next !== this.dim) {
        this.dim = next;
        if (this.bgmEl && this.bgmPlaying) {
          this.bgmEl.pause();
          this.bgmPlaying = false;
          this._scheduleBgm(3000);
        }
      }
    }

    _pickHash(eventName) {
      if (!this.soundMap || !eventName) return null;
      const key = eventName.replace(/^minecraft:/, "");
      const raw = this.soundMap.get(key);
      if (!raw || raw.length < 20) return null;
      const count = (raw.length / 20) | 0;
      const idx = Math.floor(Math.random() * count) * 20;
      let hex = "";
      for (let i = 0; i < 20; i++) {
        hex += raw[idx + i].toString(16).padStart(2, "0");
      }
      return `${hex.slice(0, 2)}/${hex}`;
    }

    async _loadBuffer(hashPath) {
      if (this.bufferCache.has(hashPath)) {
        const buf = this.bufferCache.get(hashPath);
        // Touch LRU
        this.bufferCache.delete(hashPath);
        this.bufferCache.set(hashPath, buf);
        return buf;
      }
      if (this.pendingLoads.has(hashPath)) {
        return this.pendingLoads.get(hashPath);
      }
      const ctx = this._ensureCtx();
      if (!ctx) return null;
      const p = (async () => {
        try {
          const res = await fetch(`/mc-sounds/obj/${hashPath}`, { cache: "force-cache" });
          if (!res.ok) return null;
          const ab = await res.arrayBuffer();
          const decoded = await ctx.decodeAudioData(ab);
          if (this.bufferCache.size >= MAX_BUFFER_CACHE) {
            const oldest = this.bufferCache.keys().next().value;
            if (oldest) this.bufferCache.delete(oldest);
          }
          this.bufferCache.set(hashPath, decoded);
          return decoded;
        } catch (_) {
          return null;
        } finally {
          this.pendingLoads.delete(hashPath);
        }
      })();
      this.pendingLoads.set(hashPath, p);
      return p;
    }

    playEvent(eventName, vol = 1.0, pitch = 1.0, dist = 0) {
      if (this.muted || !this.soundMap || !eventName) return false;
      if (this.activeVoices >= MAX_CONCURRENT_SFX) return false;
      const key = eventName.replace(/^minecraft:/, "");
      // Skip server-triggered music events (handled cleanly by our dedicated BGM player)
      if (key.startsWith("music.")) return true;

      const maxDist = Math.max(16, (Number(vol) || 1) * 16);
      if (dist > maxDist) return false;

      const nowMs = performance.now();
      const prev = this.lastPlayAt.get(key) || 0;
      if (nowMs - prev < 55) return true;
      this.lastPlayAt.set(key, nowMs);

      const hashPath = this._pickHash(key);
      if (!hashPath) return false;

      const ctx = this._ensureCtx();
      if (!ctx) return false;
      if (ctx.state === "suspended") {
        ctx.resume().catch(() => {});
        if (ctx.state === "suspended") return false;
      }

      const atten = Math.max(0, 1 - dist / maxDist);
      const gainVal = Math.min(1.0, Math.max(0.02, (Number(vol) || 1) * atten * SFX_MASTER_VOL));
      const rate = Math.min(2.0, Math.max(0.5, Number(pitch) || 1.0));

      this._loadBuffer(hashPath).then((buf) => {
        if (!buf || this.muted || !this.ctx || this.ctx.state !== "running") return;
        if (this.activeVoices >= MAX_CONCURRENT_SFX) return;
        try {
          const src = this.ctx.createBufferSource();
          src.buffer = buf;
          src.playbackRate.value = rate;
          const g = this.ctx.createGain();
          g.gain.value = gainVal;
          src.connect(g);
          g.connect(this.ctx.destination);
          this.activeVoices++;
          src.onended = () => {
            this.activeVoices = Math.max(0, this.activeVoices - 1);
          };
          src.start(0);
        } catch (_) {}
      });
      return true;
    }

    playLocalKind(kind, dim) {
      if (!this.soundMap) return false;
      const d = (dim || this.dim || "overworld").replace(/^minecraft:/, "");
      let ev = "";
      let vol = 0.55;
      let pitch = 0.92 + Math.random() * 0.16;
      if (kind === "step") {
        ev = d === "the_nether" ? "block.netherrack.step" : "block.stone.step";
        vol = 0.24;
      } else if (kind === "dig") {
        ev = d === "the_nether" ? "block.netherrack.hit" : "block.stone.hit";
        vol = 0.36;
      } else if (kind === "break") {
        ev = d === "the_nether" ? "block.netherrack.break" : "block.stone.break";
        vol = 0.65;
      } else if (kind === "hurt") {
        ev = "entity.player.hurt";
        vol = 0.75;
      } else if (kind === "xp") {
        ev = "entity.experience_orb.pickup";
        vol = 0.5;
        pitch = 0.8 + Math.random() * 0.4;
      } else {
        return false;
      }
      return this.playEvent(ev, vol, pitch, 0);
    }

    _scheduleBgm(delayMs) {
      if (this.bgmTimer) {
        clearTimeout(this.bgmTimer);
        this.bgmTimer = null;
      }
      if (this.muted || !this.soundMap) return;
      this.bgmTimer = setTimeout(() => {
        this.bgmTimer = null;
        this._startBgmTrack();
      }, delayMs);
    }

    _startBgmTrack() {
      if (this.muted || !this.soundMap) return;
      let ev = "music.game";
      if (this.dim === "the_nether") {
        ev = "music.nether.nether_wastes";
      } else if (this.dim === "the_end") {
        ev = "music.end";
      }
      const hashPath = this._pickHash(ev) || this._pickHash("music.game");
      if (!hashPath) return;

      if (!this.bgmEl) {
        this.bgmEl = new Audio();
        this.bgmEl.preload = "none";
        this.bgmEl.crossOrigin = "anonymous";
        this.bgmEl.addEventListener("ended", () => {
          this.bgmPlaying = false;
          // Natural Minecraft-style quiet pause (15–35s) between music tracks
          this._scheduleBgm(15000 + Math.random() * 20000);
        });
        this.bgmEl.addEventListener("error", () => {
          this.bgmPlaying = false;
          this._scheduleBgm(20000);
        });
      }
      this.bgmEl.volume = BGM_VOL;
      this.bgmEl.src = `/mc-sounds/obj/${hashPath}`;
      this.bgmEl.play().then(() => {
        this.bgmPlaying = true;
      }).catch(() => {
        this.bgmPlaying = false;
      });
    }
  }

  window.MooMcAudio = new VanillaMcAudio();
})();
