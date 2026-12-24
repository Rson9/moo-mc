import { useEffect, useState } from "react";
import type { OverviewPayload } from "./types";

const LEVEL_COLOR: Record<string, string> = {
  BRAIN: "text-sky-400",
  ACT: "text-[#80ff20]",
  CHAT: "text-emerald-300",
  ERR: "text-red-400",
  WARN: "text-red-400",
};

export default function App() {
  const [data, setData] = useState<OverviewPayload | null>(null);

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
  const ctxMax = brain?.maxContextTokens ?? 250000;
  const ctxUsed = brain?.lastPromptTokens ?? 0;
  const ctxPct = Math.min(100, (ctxUsed / Math.max(1, ctxMax)) * 100);

  return (
    <div className="fixed inset-0 w-screen h-screen mc-bg text-stone-100 flex flex-col p-3 sm:p-5">
      <div className="max-w-5xl w-full mx-auto flex-1 flex flex-col min-h-0 mc-panel overflow-hidden">
        <div className="px-4 py-3 bg-[#1b1d22] border-b-2 border-[#0d0e11] flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2 min-w-0">
            <img src="/mc/block/grass_block_side.png" alt="" className="w-4 h-4 mc-pixel shrink-0" />
            <span className="mc-font text-xs font-bold text-white mc-shadow">MOO_AGENT</span>
            <img
              src={agent?.online ? "/mc/block/redstone_lamp_on.png" : "/mc/block/redstone_lamp.png"}
              alt=""
              className="w-3.5 h-3.5 mc-pixel shrink-0"
            />
            <span className="text-xs text-[#b9ff99] truncate">
              ▶ {agent?.currentAction || (agent?.online ? "运行中" : "连接中...")}
            </span>
          </div>

          <div className="mc-font text-[10px] text-stone-300 flex flex-wrap items-center gap-3 tabular-nums">
            <span>XYZ {agent?.pos ? `${agent.pos[0]}, ${agent.pos[1]}, ${agent.pos[2]}` : "--"}</span>
            <span className="text-[#80ff20]">{srv?.tps != null ? `${srv.tps.toFixed(1)} TPS` : "-- TPS"}</span>
            <span className="text-amber-300">
              脑容量 {ctxUsed.toLocaleString()} / {ctxMax.toLocaleString()} ({ctxPct.toFixed(1)}%)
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
                <span className={`mc-font text-[10px] w-12 shrink-0 pt-0.5 ${LEVEL_COLOR[l.level] || "text-amber-300"}`}>
                  {l.level}
                </span>
                <span className="text-stone-200 break-all">{l.msg}</span>
              </div>
            ))}
        </div>
      </div>
    </div>
  );
}
