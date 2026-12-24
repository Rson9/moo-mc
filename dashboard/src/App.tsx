import { useEffect, useState } from "react";
import { Pause, Play, Send, Zap } from "lucide-react";
import type { OverviewPayload } from "./types";
import { FirstPersonView } from "./components/FirstPersonView";
import { TokenChart } from "./components/TokenChart";
import { ProductionPanel } from "./components/ProductionPanel";
import { getEntityIcon, getItemIcon } from "./mcIcons";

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
  const hotbarSlots = Math.max(9, Math.ceil(invEntries.length / 9) * 9);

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
    <div className="min-h-screen text-stone-100">
      {/* Minecraft Top Bar */}
      <header className="mc-header sticky top-0 z-20">
        <div className="max-w-7xl mx-auto px-4 sm:px-5 h-16 flex items-center justify-between gap-3">
          <div className="flex items-center gap-3 min-w-0">
            <div className="mc-slot w-10 h-10 flex items-center justify-center shrink-0">
              <img src="/mc/block/grass_block_side.png" alt="Moo" className="w-7 h-7 mc-pixel" />
            </div>
            <div className="min-w-0">
              <div className="flex items-center gap-2">
                <span className="mc-font text-sm sm:text-base font-bold text-white mc-shadow tracking-wide truncate">
                  MOO_AGENT
                </span>
                <span className="inline-flex items-center gap-1.5 text-xs px-2 py-0.5 bg-black/50 border border-black">
                  <img
                    src={agent?.online ? "/mc/block/redstone_lamp_on.png" : "/mc/block/redstone_lamp.png"}
                    alt=""
                    className="w-3.5 h-3.5 mc-pixel"
                  />
                  <span className={agent?.online ? "text-[#80ff20]" : "text-red-400"}>
                    {agent?.online ? (agent.paused ? "已暂停" : "自主运行") : "重连中"}
                  </span>
                </span>
              </div>
              <div className="hidden sm:flex items-center gap-2.5 text-[11px] text-stone-300 mt-0.5">
                <span className="mc-font text-[10px] text-amber-300">{brain?.model || "-"}</span>
                <span>·</span>
                <span className="inline-flex items-center gap-1">
                  <img
                    src={agent?.time === "night" ? "/mc/item/clock_32.png" : "/mc/item/clock_00.png"}
                    alt=""
                    className="w-3.5 h-3.5 mc-pixel"
                  />
                  {agent?.time === "night" ? "夜晚" : "白天"}
                  {srv?.dayTick != null ? ` · 第 ${srv.dayTick} 天` : ""}
                </span>
              </div>
            </div>
          </div>

          <div className="flex items-center gap-2">
            <select
              className="mc-input text-xs px-2 py-1.5"
              value={agent?.thinkIntervalSec ?? 5}
              onChange={(e) => handleControl({ thinkIntervalSec: Number(e.target.value) })}
              title="自主决策间隔"
            >
              <option value={2}>间隔 2s</option>
              <option value={3}>间隔 3s</option>
              <option value={5}>间隔 5s</option>
              <option value={15}>间隔 15s</option>
              <option value={30}>间隔 30s</option>
              <option value={90}>间隔 90s</option>
            </select>
            <button
              onClick={() => handleControl({ paused: !agent?.paused })}
              className={`${agent?.paused ? "mc-btn-emerald" : "mc-btn-redstone"} inline-flex items-center gap-1 text-xs px-3 py-1.5`}
            >
              {agent?.paused ? <Play className="w-3.5 h-3.5" /> : <Pause className="w-3.5 h-3.5" />}
              {agent?.paused ? "恢复" : "暂停"}
            </button>
            <button
              onClick={() => handleControl({ triggerNow: true })}
              className="mc-btn-emerald inline-flex items-center gap-1 text-xs px-3 py-1.5"
            >
              <Zap className="w-3.5 h-3.5" />
              立即决策
            </button>
          </div>
        </div>
      </header>

      <main className="max-w-7xl mx-auto px-4 sm:px-5 py-5 space-y-5">
        {err && (
          <div className="mc-panel border-red-700 bg-red-950/70 text-red-200 text-xs px-3.5 py-2.5">
            后端遥测暂不可达：{err}
          </div>
        )}

        {/* KPI Row — authentic MC icon cards */}
        <section className="grid grid-cols-2 lg:grid-cols-4 gap-3">
          <div className="mc-panel p-3.5 flex items-start gap-3">
            <div className="mc-slot w-10 h-10 flex items-center justify-center shrink-0">
              <img src="/mc/item/compass_16.png" alt="" className="w-7 h-7 mc-pixel" />
            </div>
            <div className="min-w-0">
              <div className="text-[11px] text-stone-400">当前行动</div>
              <div className="text-sm font-bold text-white mc-shadow mt-0.5 truncate">
                {agent?.currentAction || "-"}
              </div>
              <div className="mc-font text-[10px] text-stone-400 mt-1 tabular-nums">
                {agent?.pos ? `${agent.pos[0]}, ${agent.pos[1]}, ${agent.pos[2]}` : "--"}
              </div>
            </div>
          </div>

          <div className="mc-panel p-3.5 flex items-start gap-3">
            <div className="mc-slot w-10 h-10 flex items-center justify-center shrink-0">
              <img src="/mc/item/redstone.png" alt="" className="w-7 h-7 mc-pixel" />
            </div>
            <div className="min-w-0">
              <div className="text-[11px] text-stone-400">服务端健康 · Fabric 26.4.1</div>
              <div className="mc-font text-base font-bold text-[#80ff20] mc-shadow mt-0.5 tabular-nums">
                {srv?.tps != null ? `${srv.tps.toFixed(1)} TPS` : "-- TPS"}
              </div>
              <div className="text-[11px] text-stone-400 mt-0.5 tabular-nums">
                MSPT {srv?.mspt ?? "-"}ms · P95 {srv?.p95Mspt ?? "-"}ms
              </div>
            </div>
          </div>

          <div className="mc-panel p-3.5 flex items-start gap-3">
            <div className="mc-slot w-10 h-10 flex items-center justify-center shrink-0">
              <img src="/mc/item/diamond_sword.png" alt="" className="w-7 h-7 mc-pixel" />
            </div>
            <div className="min-w-0">
              <div className="text-[11px] text-stone-400">周边 24 格态势</div>
              <div className="mc-font text-base font-bold text-white mc-shadow mt-0.5 tabular-nums">
                {agent?.hostiles.length ?? 0} 敌怪 · {agent?.players.length ?? 0} 玩家
              </div>
              <div className="text-[11px] text-stone-400 mt-0.5 tabular-nums">
                HP {agent?.hp ?? 0}/20 · Food {agent?.food ?? 0}/20
              </div>
            </div>
          </div>

          <div className="mc-panel p-3.5 flex items-start gap-3">
            <div className="mc-slot w-10 h-10 flex items-center justify-center shrink-0">
              <img src="/mc/item/emerald.png" alt="" className="w-7 h-7 mc-pixel" />
            </div>
            <div className="min-w-0">
              <div className="text-[11px] text-stone-400">今日模型开销 · Go</div>
              <div className="mc-font text-base font-bold text-amber-300 mc-shadow mt-0.5 tabular-nums">
                {(brain?.dailyTokens ?? 0).toLocaleString()} TOK
              </div>
              <div className="text-[11px] text-stone-400 mt-0.5 tabular-nums">
                {brain?.callCountToday ?? 0} 次 · 均耗 {brain?.avgTokens ?? 0} tok
              </div>
            </div>
          </div>
        </section>

        {/* Main 2-column workspace */}
        <section className="grid grid-cols-1 lg:grid-cols-12 gap-5">
          {/* Left: 3D First-Person POV + Nearby Entities + Minecraft Inventory Grid */}
          <div className="lg:col-span-6 space-y-5">
            <FirstPersonView
              online={Boolean(agent?.online)}
              viewerReady={Boolean(agent?.viewerReady)}
              pos={agent?.pos ?? null}
              yaw={agent?.yaw ?? null}
              pitch={agent?.pitch ?? null}
              dimension={agent?.dimension ?? null}
              hp={agent?.hp ?? 0}
              food={agent?.food ?? 0}
              currentAction={agent?.currentAction || "-"}
            />

            {/* Real nearby entities */}
            <div className="mc-panel p-3.5">
              <div className="flex items-center justify-between mb-2.5">
                <div className="flex items-center gap-2">
                  <img src="/mc/item/spyglass.png" alt="" className="w-5 h-5 mc-pixel" />
                  <h2 className="text-sm font-bold text-stone-100 mc-shadow">周边 24 格内实测生物</h2>
                </div>
                <span className="mc-font text-[10px] text-stone-400 tabular-nums">
                  {agent?.nearbyEntities?.length ?? 0} ENTITIES
                </span>
              </div>
              <div className="flex flex-wrap gap-1.5">
                {(agent?.nearbyEntities || []).length === 0 ? (
                  <span className="text-xs text-stone-500">周围 24 格内暂无其他生物</span>
                ) : (
                  agent!.nearbyEntities.map((e, i) => (
                    <span
                      key={`${e.name}-${i}`}
                      className={`inline-flex items-center gap-1.5 text-xs px-2 py-1 border border-black tabular-nums ${
                        e.type === "player"
                          ? "bg-[#1e3a5f] text-sky-200"
                          : e.type === "hostile"
                          ? "bg-[#4a1d1f] text-red-200"
                          : "bg-[#2f333a] text-stone-200"
                      }`}
                      title={`坐标 [${e.pos.join(", ")}]`}
                    >
                      <img
                        src={getEntityIcon(e.name, e.type)}
                        alt=""
                        className="w-4 h-4 mc-pixel"
                      />
                      <span>{e.name}</span>
                      <span className="mc-font text-[10px] opacity-80">{e.dist}m</span>
                    </span>
                  ))
                )}
              </div>
            </div>

            {/* Authentic Minecraft 9-column Inventory Grid */}
            <div className="mc-panel p-3.5">
              <div className="flex items-center justify-between mb-2.5">
                <div className="flex items-center gap-2">
                  <img src="/mc/item/diamond.png" alt="" className="w-5 h-5 mc-pixel" />
                  <h2 className="text-sm font-bold text-stone-100 mc-shadow">Agent 实时背包</h2>
                </div>
                <span className="mc-font text-[10px] text-stone-400 tabular-nums">
                  {invEntries.length} ITEMS
                </span>
              </div>
              <div className="grid grid-cols-9 gap-1 bg-[#16181c] p-1.5 border-2 border-[#0d0e11]">
                {Array.from({ length: hotbarSlots }, (_, idx) => {
                  const entry = invEntries[idx];
                  if (!entry) {
                    return <div key={idx} className="mc-slot aspect-square" />;
                  }
                  const [name, cnt] = entry;
                  return (
                    <div
                      key={name}
                      className="mc-slot aspect-square relative flex items-center justify-center"
                      title={`${name.replace(/_/g, " ")} ×${cnt}`}
                    >
                      <img src={getItemIcon(name)} alt={name} className="w-7 h-7 mc-pixel" />
                      <span className="absolute right-1 bottom-0.5 mc-font text-[10px] text-white mc-shadow leading-none">
                        {cnt}
                      </span>
                    </div>
                  );
                })}
              </div>
            </div>
          </div>

          {/* Right: Production + Token XP Analytics + Minecraft Chat & Command Console */}
          <div className="lg:col-span-6 space-y-5">
            <ProductionPanel
              production={srv?.production || []}
              updatedAt={srv?.updatedAt || null}
            />

            {brain && (
              <TokenChart
                history={brain.history}
                dailyTokens={brain.dailyTokens}
                dailyTokenLimit={brain.dailyTokenLimit}
                avgTokens={brain.avgTokens}
                cacheRate={brain.cacheRate}
                actionCounts={brain.actionCounts}
              />
            )}

            {/* Minecraft Chat & Action Console */}
            <div className="mc-panel p-3.5">
              <div className="flex items-center gap-2 mb-3">
                <img src="/mc/item/writable_book.png" alt="" className="w-5 h-5 mc-pixel" />
                <h2 className="text-sm font-bold text-stone-100 mc-shadow">指令下发与实时决策流</h2>
              </div>

              <div className="flex gap-2 mb-3">
                <input
                  value={cmdText}
                  onChange={(e) => setCmdText(e.target.value)}
                  onKeyDown={(e) => e.key === "Enter" && handleSendCmd()}
                  placeholder="输入中文指令（例如：去收甘蔗和羊毛然后存进大仓库）..."
                  className="mc-input flex-1 text-xs px-3 py-2"
                />
                <button
                  onClick={handleSendCmd}
                  className="mc-btn-emerald inline-flex items-center gap-1 text-xs px-3.5 py-2"
                >
                  <Send className="w-3.5 h-3.5" />
                  发送
                </button>
              </div>

              <div className="flex flex-wrap gap-1.5 mb-3">
                {[
                  ["巡逻广场", "patrol", "plaza", "/mc/item/compass_16.png"],
                  ["巡逻北门", "patrol", "north_gate", "/mc/item/compass_16.png"],
                  ["回家门口", "patrol", "home", "/mc/block/oak_planks.png"],
                  ["农场收菜", "collect_farms", "", "/mc/item/wheat.png"],
                  ["仓库存货", "deposit_storage", "", "/mc/block/barrel_top.png"],
                  ["清理敌怪", "fight", "", "/mc/item/iron_sword.png"],
                  ["原地歇息", "rest", "", "/mc/item/bread.png"],
                ].map(([label, act, tgt, icon]) => (
                  <button
                    key={label}
                    onClick={() => handleQuick(act, tgt)}
                    className="mc-btn inline-flex items-center gap-1.5 text-xs px-2.5 py-1"
                  >
                    <img src={icon} alt="" className="w-3.5 h-3.5 mc-pixel" />
                    {label}
                  </button>
                ))}
              </div>

              <div className="h-64 overflow-y-auto mc-panel-inset p-2.5 font-mono text-[11px] space-y-1">
                {(data?.logs || [])
                  .slice()
                  .reverse()
                  .map((l, idx) => (
                    <div
                      key={`${l.ts}-${idx}`}
                      className="flex gap-2 border-b border-white/5 pb-1 last:border-0"
                    >
                      <span className="text-stone-500 shrink-0 tabular-nums">
                        {l.ts.slice(11, 19)}
                      </span>
                      <span
                        className={`mc-font text-[10px] w-12 shrink-0 ${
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
        </section>
      </main>
    </div>
  );
}
