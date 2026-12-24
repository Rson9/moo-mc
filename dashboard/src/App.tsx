import { useEffect, useState } from "react";
import { Pause, Play, RefreshCw, Send, X, Zap } from "lucide-react";
import type { OverviewPayload } from "./types";
import { FoodBar, HeartBar, XpBar } from "./components/McHudBars";
import { TokenChart } from "./components/TokenChart";
import { ProductionPanel } from "./components/ProductionPanel";
import { getItemIcon } from "./mcIcons";

async function apiPost(path: string, body: Record<string, unknown>) {
  await fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

export default function App() {
  const [data, setData] = useState<OverviewPayload | null>(null);
  const [cmdText, setCmdText] = useState("");
  const [err, setErr] = useState<string | null>(null);
  const [mode, setMode] = useState<"tp" | "fp" | "orbit">("tp");
  const [viewDist, setViewDist] = useState<number>(3);
  const [reloadKey, setReloadKey] = useState(0);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [chatOpen, setChatOpen] = useState(true);

  const load = async () => {
    try {
      const r = await fetch("/api/overview");
      if (!r.ok) throw new Error(`HTTP ${r.status}`);
      const json: OverviewPayload = await r.json();
      setData(json);
      setErr(null);
    } catch (e) {
      setErr(e instanceof Error ? e.message : "连接失败");
    }
  };

  useEffect(() => {
    load();
    const t = setInterval(load, 2000);
    return () => clearInterval(t);
  }, []);

  const agent = data?.agent;
  const brain = data?.brain;
  const srv = data?.server;
  const invEntries = Object.entries(agent?.inv || {});
  const viewerUrl = `/viewer/?mode=${mode}&vd=${viewDist}`;
  const ctxMax = brain?.maxContextTokens ?? 250000;
  const ctxUsed = brain?.lastPromptTokens ?? 0;
  const ctxPct = Math.min(100, (ctxUsed / Math.max(1, ctxMax)) * 100);

  const handleSendCmd = async () => {
    if (!cmdText.trim()) return;
    await apiPost("/api/command", { text: cmdText.trim() });
    setCmdText("");
    setTimeout(load, 300);
  };

  const handleQuick = async (action: string, target = "") => {
    await apiPost("/api/action", { action, target });
    setTimeout(load, 300);
  };

  const handleControl = async (patch: Record<string, unknown>) => {
    await apiPost("/api/control", patch);
    setTimeout(load, 300);
  };

  return (
    <div className="fixed inset-0 w-screen h-screen overflow-hidden bg-[#0b0d10] text-stone-100 select-none">
      {/* FULLSCREEN 3D LIVE GAME VIEWPORT */}
      <div className="fixed inset-0 z-0">
        {agent?.online && agent?.viewerReady ? (
          <iframe
            key={`${mode}-${viewDist}-${reloadKey}`}
            src={viewerUrl}
            title="Moo_Agent Live 3D View"
            className="w-full h-full border-0 block"
            allow="fullscreen"
          />
        ) : (
          <div className="w-full h-full mc-bg flex flex-col items-center justify-center gap-3 text-stone-300">
            <img src="/mc/item/ender_eye.png" alt="" className="w-10 h-10 mc-pixel opacity-75" />
            <span className="mc-font text-xs mc-shadow">
              {agent?.online ? "LOADING 3D WORLD..." : "CONNECTING TO MOO TOWN..."}
            </span>
          </div>
        )}
      </div>

      {/* First-person crosshair only in FP mode */}
      {mode === "fp" && agent?.online && agent?.viewerReady && (
        <img
          src="/mc/hud/crosshair.png"
          alt=""
          className="pointer-events-none fixed z-10 w-5 h-5 mc-pixel top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2 opacity-80"
        />
      )}

      {/* OVERLAY HUD LAYER */}
      <div className="fixed inset-0 z-10 pointer-events-none flex flex-col justify-between p-3 sm:p-4">
        {/* TOP HUD BAR */}
        <div className="flex flex-wrap items-start justify-between gap-2">
          {/* Top-Left: F3-style Live Status + Action HUD */}
          <div className="pointer-events-auto bg-black/55 backdrop-blur-[2px] border-2 border-black/80 px-3 py-2 space-y-1 max-w-md">
            <div className="flex items-center gap-2">
              <img src="/mc/block/grass_block_side.png" alt="" className="w-5 h-5 mc-pixel" />
              <span className="mc-font text-xs font-bold text-white mc-shadow">MOO_AGENT</span>
              <img
                src={agent?.online ? "/mc/block/redstone_lamp_on.png" : "/mc/block/redstone_lamp.png"}
                alt=""
                className="w-4 h-4 mc-pixel"
              />
              <span className={`text-xs font-bold mc-shadow ${agent?.online ? "text-[#80ff20]" : "text-red-400"}`}>
                {agent?.online ? (agent.paused ? "已暂停" : "运行中") : "重连中"}
              </span>
              <span className="text-stone-500">|</span>
              <span className="inline-flex items-center gap-1 text-xs text-stone-200 mc-shadow">
                <img
                  src={agent?.time === "night" ? "/mc/item/clock_32.png" : "/mc/item/clock_00.png"}
                  alt=""
                  className="w-3.5 h-3.5 mc-pixel"
                />
                {agent?.time === "night" ? "夜晚" : "白天"}
              </span>
            </div>

            <div className="mc-font text-[10px] text-stone-200 mc-shadow flex flex-wrap items-center gap-x-3 gap-y-0.5 tabular-nums">
              <span>XYZ {agent?.pos ? `${agent.pos[0]} / ${agent.pos[1]} / ${agent.pos[2]}` : "--"}</span>
              <span className="text-[#80ff20]">
                {srv?.tps != null ? `${srv.tps.toFixed(1)} TPS` : "-- TPS"}
                {srv?.mspt != null ? ` (${srv.mspt}ms)` : ""}
              </span>
              <span className="text-amber-300">
                {(brain?.dailyTokens ?? 0).toLocaleString()} TOK
              </span>
            </div>

            <div className="text-xs text-[#b9ff99] mc-shadow truncate">
              ▶ {agent?.currentAction || "-"}
            </div>
            {err && <div className="text-[11px] text-red-400">遥测异常：{err}</div>}
          </div>

          {/* Top-Right: Compact MC Controls + Drawer Toggle */}
          <div className="pointer-events-auto flex flex-wrap items-center justify-end gap-1.5">
            <select
              className="mc-input text-[11px] px-2 py-1.5 bg-black/70"
              value={mode}
              onChange={(e) => {
                setMode(e.target.value as "tp" | "fp" | "orbit");
                setReloadKey((k) => k + 1);
              }}
              title="镜头模式"
            >
              <option value="tp">背后跟随 (F5)</option>
              <option value="fp">第一人称</option>
              <option value="orbit">自由旋转</option>
            </select>

            <select
              className="mc-input text-[11px] px-2 py-1.5 bg-black/70"
              value={viewDist}
              onChange={(e) => {
                setViewDist(Number(e.target.value));
                setReloadKey((k) => k + 1);
              }}
              title="视距"
            >
              <option value={2}>极速 2区块</option>
              <option value={3}>标准 3区块</option>
              <option value={4}>远景 4区块</option>
            </select>

            <select
              className="mc-input text-[11px] px-2 py-1.5 bg-black/70"
              value={agent?.thinkIntervalSec ?? -1}
              onChange={(e) => handleControl({ thinkIntervalSec: Number(e.target.value) })}
              title="思考节奏"
            >
              <option value={-1}>自适应</option>
              <option value={0}>无冷却</option>
              <option value={2}>2s</option>
              <option value={5}>5s</option>
              <option value={15}>15s</option>
              <option value={30}>30s</option>
            </select>

            <button
              onClick={() => handleControl({ paused: !agent?.paused })}
              className={`${agent?.paused ? "mc-btn-emerald" : "mc-btn-redstone"} inline-flex items-center gap-1 text-xs px-2.5 py-1.5`}
              title={agent?.paused ? "恢复运行" : "暂停自主行动"}
            >
              {agent?.paused ? <Play className="w-3.5 h-3.5" /> : <Pause className="w-3.5 h-3.5" />}
            </button>

            <button
              onClick={() => handleControl({ triggerNow: true })}
              className="mc-btn-emerald inline-flex items-center gap-1 text-xs px-2.5 py-1.5"
              title="立即触发新一轮决策"
            >
              <Zap className="w-3.5 h-3.5" />
            </button>

            <button
              onClick={() => setReloadKey((k) => k + 1)}
              className="mc-btn inline-flex items-center gap-1 text-xs px-2.5 py-1.5"
              title="刷新 3D 画面"
            >
              <RefreshCw className="w-3.5 h-3.5" />
            </button>

            <button
              onClick={() => setChatOpen((v) => !v)}
              className="mc-btn inline-flex items-center gap-1.5 text-xs px-2.5 py-1.5"
              title="开关左下角聊天/指令栏"
            >
              <img src="/mc/item/writable_book.png" alt="" className="w-4 h-4 mc-pixel" />
              <span className="hidden sm:inline">指令</span>
            </button>

            <button
              onClick={() => setDrawerOpen((v) => !v)}
              className="mc-btn inline-flex items-center gap-1.5 text-xs px-2.5 py-1.5"
              title="展开产线库存与 Token 统计面板"
            >
              <img src="/mc/block/barrel_top.png" alt="" className="w-4 h-4 mc-pixel" />
              <span className="hidden sm:inline">统计</span>
            </button>
          </div>
        </div>

        {/* BOTTOM HUD ROW: Left Minecraft Chat + Center Authentic MC Hotbar/Hearts/Food/XP */}
        <div className="flex flex-col lg:flex-row lg:items-end justify-between gap-3">
          {/* Bottom-Left: Translucent Minecraft Chat & Quick Commands */}
          <div className="pointer-events-auto w-full lg:w-[420px]">
            {chatOpen && (
              <div className="bg-black/55 backdrop-blur-[2px] border-2 border-black/80 p-2.5 space-y-2">
                <div className="max-h-36 overflow-y-auto space-y-1 font-mono text-[11px] select-text">
                  {(data?.logs || []).slice(-7).map((l, idx) => (
                    <div key={`${l.ts}-${idx}`} className="leading-snug mc-shadow">
                      <span className="text-stone-400 mr-1.5 tabular-nums">{l.ts.slice(11, 19)}</span>
                      <span
                        className={`mc-font text-[9px] mr-1.5 ${
                          l.level === "BRAIN"
                            ? "text-sky-400"
                            : l.level === "ACT"
                            ? "text-[#80ff20]"
                            : l.level === "ERR" || l.level === "WARN"
                            ? "text-red-400"
                            : "text-amber-300"
                        }`}
                      >
                        [{l.level}]
                      </span>
                      <span className="text-stone-100 break-all">{l.msg}</span>
                    </div>
                  ))}
                </div>

                {/* Quick MC Action Strip */}
                <div className="flex flex-wrap gap-1">
                  {[
                    ["广场", "patrol", "plaza", "/mc/item/compass_16.png"],
                    ["回家", "patrol", "home", "/mc/block/oak_planks.png"],
                    ["收菜", "collect_farms", "", "/mc/item/wheat.png"],
                    ["存货", "deposit_storage", "", "/mc/block/barrel_top.png"],
                    ["打怪", "fight", "", "/mc/item/iron_sword.png"],
                    ["逛逛", "rest", "", "/mc/item/bread.png"],
                  ].map(([label, act, tgt, icon]) => (
                    <button
                      key={label}
                      onClick={() => handleQuick(act, tgt)}
                      className="mc-btn inline-flex items-center gap-1 text-[11px] px-2 py-0.5"
                    >
                      <img src={icon} alt="" className="w-3 h-3 mc-pixel" />
                      {label}
                    </button>
                  ))}
                </div>

                {/* Chat Command Input */}
                <div className="flex gap-1.5">
                  <input
                    value={cmdText}
                    onChange={(e) => setCmdText(e.target.value)}
                    onKeyDown={(e) => e.key === "Enter" && handleSendCmd()}
                    placeholder="输入指令回车下发给 Moo_Agent..."
                    className="mc-input flex-1 text-xs px-2.5 py-1.5 bg-black/75"
                  />
                  <button
                    onClick={handleSendCmd}
                    className="mc-btn-emerald inline-flex items-center gap-1 text-xs px-3 py-1.5"
                  >
                    <Send className="w-3.5 h-3.5" />
                  </button>
                </div>
              </div>
            )}
          </div>

          {/* Bottom-Center: Authentic Minecraft In-Game HUD (Hearts + Hunger + XP + 9-Slot Hotbar) */}
          <div className="pointer-events-auto mx-auto lg:mx-0 w-full max-w-[420px] space-y-1.5">
            <div className="flex items-center justify-between px-0.5">
              <HeartBar value={agent?.hp ?? 0} />
              <FoodBar value={agent?.food ?? 0} />
            </div>

            <XpBar
              pct={ctxPct}
              label={`脑容量 ${ctxUsed.toLocaleString()} / ${ctxMax.toLocaleString()} (${ctxPct.toFixed(1)}%)`}
            />

            {/* 9-Slot Minecraft Hotbar */}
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
                    title={`${name.replace(/_/g, " ")} ×${cnt}`}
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

          {/* Right spacer on wide screens to keep Hotbar visually balanced */}
          <div className="hidden xl:block w-[220px]" />
        </div>
      </div>

      {/* RIGHT COLLAPSIBLE TELEMETRY DRAWER (Production Chests + Token Chart + Full Logs) */}
      {drawerOpen && (
        <aside className="fixed top-16 right-3 bottom-3 z-30 w-[380px] max-w-[calc(100vw-24px)] mc-panel bg-[#22242a]/95 backdrop-blur-sm flex flex-col overflow-hidden">
          <div className="px-3.5 py-2.5 border-b-2 border-[#0d0e11] bg-[#1a1c21] flex items-center justify-between">
            <div className="flex items-center gap-2">
              <img src="/mc/item/emerald.png" alt="" className="w-5 h-5 mc-pixel" />
              <span className="text-sm font-bold text-white mc-shadow">Moo Town 遥测与产线</span>
            </div>
            <button
              onClick={() => setDrawerOpen(false)}
              className="mc-btn p-1"
              title="关闭侧边面板"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>

          <div className="flex-1 overflow-y-auto p-3 space-y-3">
            <ProductionPanel
              production={srv?.production || []}
              updatedAt={srv?.updatedAt || null}
            />

            {brain && (
              <TokenChart
                history={brain.history}
                dailyTokens={brain.dailyTokens}
                dailyTokenLimit={brain.dailyTokenLimit}
                lastPromptTokens={brain.lastPromptTokens}
                maxContextTokens={brain.maxContextTokens}
                avgTokens={brain.avgTokens}
                cacheRate={brain.cacheRate}
                actionCounts={brain.actionCounts}
              />
            )}

            {/* Full Inventory if > 9 items */}
            {invEntries.length > 9 && (
              <div className="mc-panel p-3">
                <div className="text-xs font-bold text-stone-200 mb-2">完整背包 ({invEntries.length})</div>
                <div className="grid grid-cols-9 gap-1 bg-[#16181c] p-1 border border-black">
                  {invEntries.map(([name, cnt]) => (
                    <div
                      key={name}
                      className="mc-slot aspect-square relative flex items-center justify-center"
                      title={`${name} ×${cnt}`}
                    >
                      <img src={getItemIcon(name)} alt={name} className="w-5 h-5 mc-pixel" />
                      <span className="absolute right-0.5 bottom-0 mc-font text-[8px] text-white mc-shadow leading-none">
                        {cnt}
                      </span>
                    </div>
                  ))}
                </div>
              </div>
            )}
          </div>
        </aside>
      )}
    </div>
  );
}
