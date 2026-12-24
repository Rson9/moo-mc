import { useEffect, useState } from "react";
import type { OverviewPayload } from "./types";
import { FoodBar, HeartBar, XpBar } from "./components/McHudBars";
import { getItemIcon } from "./mcIcons";

function calcHudScale() {
  if (typeof window === "undefined") return 1;
  return Math.max(0.5, Math.min(1, window.innerWidth / 820, window.innerHeight / 520));
}

export default function App() {
  const [data, setData] = useState<OverviewPayload | null>(null);
  const [viewMode, setViewMode] = useState<"screen" | "logs">("screen");
  const [hudScale, setHudScale] = useState<number>(calcHudScale);

  useEffect(() => {
    const onResize = () => setHudScale(calcHudScale());
    window.addEventListener("resize", onResize);
    return () => window.removeEventListener("resize", onResize);
  }, []);

  useEffect(() => {
    let active = true;
    const load = async () => {
      try {
        const r = await fetch("/api/overview");
        if (!r.ok) return;
        const json: OverviewPayload = await r.json();
        if (active) setData(json);
      } catch {}
    };
    load();
    const t = setInterval(load, 2000);
    return () => {
      active = false;
      clearInterval(t);
    };
  }, []);

  const agent = data?.agent;
  const brain = data?.brain;
  const srv = data?.server;
  const invEntries = Object.entries(agent?.inv || {});
  const ctxMax = brain?.maxContextTokens ?? 250000;
  const ctxUsed = brain?.lastPromptTokens ?? 0;
  const ctxPct = Math.min(100, (ctxUsed / Math.max(1, ctxMax)) * 100);

  return (
    <div className="fixed inset-0 w-screen h-screen overflow-hidden bg-[#0b0d10] text-stone-100 select-none">
      {/* FULLSCREEN FIRST-PERSON 3D VIEW (mounted persistently so switching to logs & back is instant) */}
      <div className={`fixed inset-0 z-0 ${viewMode === "logs" ? "invisible pointer-events-none" : ""}`}>
        {agent?.online && agent?.viewerReady ? (
          <>
            <iframe
              src="/viewer/?mode=fp&vd=3"
              title="Moo_Agent First-Person Live View"
              className="w-full h-full border-0 block"
            />
            <img
              src="/mc/hud/crosshair.png"
              alt=""
              className="pointer-events-none fixed z-10 w-5 h-5 mc-pixel top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2 opacity-75"
            />
          </>
        ) : (
          <div className="w-full h-full mc-bg flex flex-col items-center justify-center gap-3 text-stone-300">
            <img src="/mc/item/ender_eye.png" alt="" className="w-10 h-10 mc-pixel opacity-75" />
            <span className="mc-font text-xs mc-shadow">
              {agent?.online ? "LOADING WORLD..." : "CONNECTING..."}
            </span>
          </div>
        )}
      </div>

      {/* FULLSCREEN LOG MODE */}
      {viewMode === "logs" && (
        <div className="fixed inset-0 z-10 mc-bg flex flex-col pt-16 px-4 pb-4 sm:px-6 sm:pb-6">
          <div className="max-w-5xl w-full mx-auto flex-1 flex flex-col min-h-0 mc-panel overflow-hidden">
            <div className="px-4 py-2.5 bg-[#1b1d22] border-b-2 border-[#0d0e11] flex flex-wrap items-center justify-between gap-2 text-xs">
              <div className="flex items-center gap-2">
                <img src="/mc/item/writable_book.png" alt="" className="w-4 h-4 mc-pixel" />
                <span className="font-bold text-stone-100 mc-shadow">实时观测日志</span>
              </div>
              <div className="mc-font text-[10px] text-stone-300 flex flex-wrap items-center gap-3 tabular-nums">
                <span>XYZ {agent?.pos ? `${agent.pos[0]}, ${agent.pos[1]}, ${agent.pos[2]}` : "--"}</span>
                <span className="text-[#80ff20]">{srv?.tps != null ? `${srv.tps.toFixed(1)} TPS` : "-- TPS"}</span>
                <span className="text-amber-300">
                  脑容量 {ctxUsed.toLocaleString()} / {ctxMax.toLocaleString()}
                </span>
                <span>CACHE {brain?.cacheRate ?? 0}%</span>
              </div>
            </div>

            <div className="flex-1 overflow-y-auto p-3.5 bg-[#121418] font-mono text-xs space-y-1.5 select-text">
              {(data?.logs || [])
                .slice()
                .reverse()
                .map((l, idx) => (
                  <div
                    key={`${l.ts}-${idx}`}
                    className="flex gap-2.5 border-b border-white/5 pb-1.5 last:border-0 leading-relaxed"
                  >
                    <span className="text-stone-500 shrink-0 tabular-nums">{l.ts.slice(11, 19)}</span>
                    <span
                      className={`mc-font text-[10px] w-12 shrink-0 pt-0.5 ${
                        l.level === "BRAIN"
                          ? "text-sky-400"
                          : l.level === "ACT"
                          ? "text-[#80ff20]"
                          : l.level === "ERR" || l.level === "WARN"
                          ? "text-red-400"
                          : "text-amber-300"
                      }`}
                    >
                      {l.level}
                    </span>
                    <span className="text-stone-200 break-all">{l.msg}</span>
                  </div>
                ))}
            </div>
          </div>
        </div>
      )}

      {/* MINIMAL FLOATING TOP BAR (Auto-scales cleanly in small moyu windows) */}
      <div className="fixed top-2.5 left-2.5 right-2.5 z-20 pointer-events-none flex items-start justify-between gap-2">
        {/* Top-Left: Minimal Status Pill */}
        <div
          className="bg-black/55 backdrop-blur-[2px] border-2 border-black/80 px-3 py-1.5 space-y-0.5 max-w-[70vw] origin-top-left"
          style={{ transform: `scale(${hudScale})` }}
        >
          <div className="flex items-center gap-2">
            <img src="/mc/block/grass_block_side.png" alt="" className="w-4 h-4 mc-pixel" />
            <span className="mc-font text-xs font-bold text-white mc-shadow">MOO_AGENT</span>
            <img
              src={agent?.online ? "/mc/block/redstone_lamp_on.png" : "/mc/block/redstone_lamp.png"}
              alt=""
              className="w-3.5 h-3.5 mc-pixel"
            />
            <span className="mc-font text-[10px] text-stone-300 mc-shadow hidden sm:inline tabular-nums">
              {agent?.pos ? `${agent.pos[0]}, ${agent.pos[1]}, ${agent.pos[2]}` : "--"}
            </span>
            <span className="mc-font text-[10px] text-[#80ff20] mc-shadow hidden sm:inline tabular-nums">
              {srv?.tps != null ? `${srv.tps.toFixed(1)} TPS` : ""}
            </span>
          </div>
          <div className="text-xs text-[#b9ff99] mc-shadow truncate">
            ▶ {agent?.currentAction || "-"}
          </div>
        </div>

        {/* Top-Right: ONLY the View / Log Mode Switch */}
        <div
          className="pointer-events-auto flex items-center bg-black/65 border-2 border-black p-0.5 gap-0.5 origin-top-right"
          style={{ transform: `scale(${hudScale})` }}
        >
          <button
            onClick={() => setViewMode("screen")}
            className={`px-3 py-1 text-xs inline-flex items-center gap-1.5 ${
              viewMode === "screen" ? "mc-btn-emerald" : "mc-btn opacity-80"
            }`}
          >
            <img src="/mc/item/ender_eye.png" alt="" className="w-3.5 h-3.5 mc-pixel" />
            画面
          </button>
          <button
            onClick={() => setViewMode("logs")}
            className={`px-3 py-1 text-xs inline-flex items-center gap-1.5 ${
              viewMode === "logs" ? "mc-btn-emerald" : "mc-btn opacity-80"
            }`}
          >
            <img src="/mc/item/writable_book.png" alt="" className="w-3.5 h-3.5 mc-pixel" />
            日志
          </button>
        </div>
      </div>

      {/* BOTTOM READ-ONLY MINECRAFT IN-GAME HUD (Auto-scales proportionally with window size) */}
      {viewMode === "screen" && (
        <div
          className="pointer-events-none fixed bottom-2.5 left-1/2 z-20 w-[420px] space-y-1.5 origin-bottom"
          style={{ transform: `translateX(-50%) scale(${hudScale})` }}
        >
          <div className="flex items-center justify-between px-0.5">
            <HeartBar value={agent?.hp ?? 0} />
            <FoodBar value={agent?.food ?? 0} />
          </div>

          <XpBar
            pct={ctxPct}
            label={`脑容量 ${ctxUsed.toLocaleString()} / ${ctxMax.toLocaleString()} (${ctxPct.toFixed(1)}%)`}
          />

          <div className="grid grid-cols-9 gap-0.5 bg-black/65 p-1 border-2 border-[#0d0e11]">
            {Array.from({ length: 9 }, (_, idx) => {
              const entry = invEntries[idx];
              if (!entry) {
                return <div key={idx} className="mc-slot aspect-square bg-[#2b2e35]/85" />;
              }
              const [name, cnt] = entry;
              return (
                <div
                  key={name}
                  className="mc-slot aspect-square relative flex items-center justify-center bg-[#3a3d45]/90"
                >
                  <img src={getItemIcon(name)} alt={name} className="w-7 h-7 mc-pixel" />
                  <span className="absolute right-0.5 bottom-0 mc-font text-[10px] text-white mc-shadow leading-none">
                    {cnt}
                  </span>
                </div>
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
}
