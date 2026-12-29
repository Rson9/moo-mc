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
      this.muted = false;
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
      this._fetchMap();
      const unlock = () => {
        this._ensureCtx();
        if (this.ctx && this.ctx.state === "suspended") {
          this.ctx.resume().catch(() => {});
        }
        if (!this.bgmPlaying && !this.muted) {
          this._scheduleBgm(2500);
        }
      };
      window.addEventListener("pointerdown", unlock, { passive: true });
      window.addEventListener("keydown", unlock, { passive: true });
      // Attempt immediate autoplay (succeeds automatically in Chrome launched with --autoplay-policy=no-user-gesture-required)
      setTimeout(unlock, 600);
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
        const res = await fetch("/mc-sounds/sound_map.json", { cache: "force-cache" });
        if (res.ok) {
          this.soundMap = await res.json();
          if (!this.muted) {
            this._scheduleBgm(4000);
          }
        }
      } catch (_) {
      } finally {
        this.loadingMap = false;
      }
    }

    setMuted(muted) {
      this.muted = !!muted;
      if (this.bgmEl) {
        if (this.muted) {
          this.bgmEl.pause();
          this.bgmPlaying = false;
        } else {
          this._scheduleBgm(1500);
        }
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
      const arr = this.soundMap[key];
      if (!Array.isArray(arr) || arr.length === 0) return null;
      return arr[Math.floor(Math.random() * arr.length)];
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
