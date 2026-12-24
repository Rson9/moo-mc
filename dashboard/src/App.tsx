import { useEffect, useState } from "react";
import { Activity, Pause, Play, Send, Zap, Shield, Sun, Moon, Package, Radar } from "lucide-react";
import type { OverviewPayload } from "./types";
import { FirstPersonView } from "./components/FirstPersonView";
import { TokenChart } from "./components/TokenChart";
import { ProductionPanel } from "./components/ProductionPanel";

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
    <div className="min-h-screen bg-white text-slate-900">
      {/* Top Header */}
      <header className="border-b border-slate-200 bg-white sticky top-0 z-10">
        <div className="max-w-7xl mx-auto px-5 h-14 flex items-center justify-between gap-4">
          <div className="flex items-center gap-3 min-w-0">
            <span className="font-semibold text-base tracking-tight">Moo_Agent 控制台</span>
            <span
              className={`text-xs px-2 py-0.5 rounded-full border ${
                agent?.online
                  ? "border-teal-200 bg-teal-50 text-teal-800"
                  : "border-red-200 bg-red-50 text-red-700"
              }`}
            >
              {agent?.online ? (agent.paused ? "在线 · 已暂停" : "在线 · 自主运行") : "离线重连中"}
            </span>
            <span className="hidden sm:inline-flex items-center gap-1 text-xs px-2 py-0.5 rounded border border-slate-200 text-slate-600">
              {brain?.model || "-"} · 关闭思考
            </span>
            <span className="hidden md:inline-flex items-center gap-1 text-xs px-2 py-0.5 rounded border border-slate-200 text-slate-600 tabular-nums">
              {agent?.time === "night" ? <Moon className="w-3.5 h-3.5" /> : <Sun className="w-3.5 h-3.5" />}
              {agent?.time === "night" ? "夜晚" : "白天"}
              {srv?.dayTick != null ? ` · 第 ${srv.dayTick} 天` : ""}
            </span>
          </div>

          <div className="flex items-center gap-2">
            <select
              className="text-xs border border-slate-200 rounded-md px-2 py-1.5 bg-white text-slate-700"
              value={agent?.thinkIntervalSec ?? 90}
              onChange={(e) => handleControl({ thinkIntervalSec: Number(e.target.value) })}
              title="自主决策间隔"
            >
              <option value={30}>间隔 30s</option>
              <option value={60}>间隔 60s</option>
              <option value={90}>间隔 90s</option>
              <option value={180}>间隔 180s</option>
              <option value={300}>间隔 300s</option>
            </select>
            <button
              onClick={() => handleControl({ paused: !agent?.paused })}
              className="inline-flex items-center gap-1 text-xs border border-slate-200 rounded-md px-2.5 py-1.5 hover:bg-slate-50"
            >
              {agent?.paused ? <Play className="w-3.5 h-3.5" /> : <Pause className="w-3.5 h-3.5" />}
              {agent?.paused ? "恢复" : "暂停"}
            </button>
            <button
              onClick={() => handleControl({ triggerNow: true })}
              className="inline-flex items-center gap-1 text-xs rounded-md px-3 py-1.5 bg-slate-900 text-white hover:bg-slate-800"
            >
              <Zap className="w-3.5 h-3.5" />
              立即决策
            </button>
          </div>
        </div>
      </header>

      <main className="max-w-7xl mx-auto px-5 py-5 space-y-5">
        {err && (
          <div className="border border-red-200 bg-red-50 text-red-700 text-xs rounded-md px-3 py-2">
            后端遥测暂不可达：{err}
          </div>
        )}

        {/* KPI Row — 100% live accurate telemetry */}
        <section className="grid grid-cols-2 lg:grid-cols-4 gap-3">
          <div className="border border-slate-200 rounded-lg p-3.5">
            <div className="text-xs text-slate-500 flex items-center justify-between">
              <span>当前行动</span>
              <Activity className="w-3.5 h-3.5 text-slate-400" />
            </div>
            <div className="text-base font-semibold mt-1 truncate">{agent?.currentAction || "-"}</div>
            <div className="text-xs text-slate-500 mt-1 tabular-nums">
              坐标 {agent?.pos ? `[${agent.pos.join(", ")}]` : "-"}
            </div>
          </div>

          <div className="border border-slate-200 rounded-lg p-3.5">
            <div className="text-xs text-slate-500 flex items-center justify-between">
              <span>服务端健康（Fabric 26.4.1）</span>
              <Shield className="w-3.5 h-3.5 text-slate-400" />
            </div>
            <div className="text-base font-semibold mt-1 tabular-nums">
              {srv?.tps != null ? `${srv.tps.toFixed(1)} TPS` : "-- TPS"}
              <span className="text-xs font-normal text-slate-500 ml-2">
                {srv?.mspt != null ? `${srv.mspt}ms` : ""}
              </span>
            </div>
            <div className="text-xs text-slate-500 mt-1 tabular-nums">
              村民 {srv?.villagers ?? 0} · 铁傀儡 {srv?.ironGolems ?? 0} · P95 {srv?.p95Mspt ?? "-"}ms
            </div>
          </div>

          <div className="border border-slate-200 rounded-lg p-3.5">
            <div className="text-xs text-slate-500">Agent 生命 / 饱食 / 周边</div>
            <div className="text-base font-semibold mt-1 tabular-nums">
              HP {agent?.hp ?? 0}/20 · Food {agent?.food ?? 0}/20
            </div>
            <div className="text-xs text-slate-500 mt-1 tabular-nums">
              附近玩家 {agent?.players.length ?? 0} · 24格内敌对怪 {agent?.hostiles.length ?? 0}
            </div>
          </div>

          <div className="border border-slate-200 rounded-lg p-3.5">
            <div className="text-xs text-slate-500">今日模型开销（OpenCode Go）</div>
            <div className="text-base font-semibold mt-1 tabular-nums">
              {(brain?.dailyTokens ?? 0).toLocaleString()} tok
            </div>
            <div className="text-xs text-slate-500 mt-1 tabular-nums">
              调用 {brain?.callCountToday ?? 0} 次 · 均耗 {brain?.avgTokens ?? 0} tok/次
            </div>
          </div>
        </section>

        {/* Main 2-column workspace */}
        <section className="grid grid-cols-1 lg:grid-cols-12 gap-5">
          {/* Left: First-Person 3D Rendered POV + Nearby Entities + Inventory */}
          <div className="lg:col-span-6 space-y-5">
            <FirstPersonView
              online={Boolean(agent?.online)}
              viewerReady={Boolean(agent?.viewerReady)}
              pos={agent?.pos ?? null}
              yaw={agent?.yaw ?? null}
              pitch={agent?.pitch ?? null}
              dimension={agent?.dimension ?? null}
              currentAction={agent?.currentAction || "-"}
            />

            {/* Real nearby entities from Mineflayer */}
            <div className="border border-slate-200 rounded-lg p-4">
              <div className="flex items-center justify-between mb-2.5">
                <h2 className="text-sm font-semibold text-slate-900 inline-flex items-center gap-1.5">
                  <Radar className="w-4 h-4 text-slate-500" />
                  周边 24 格内实测实体
                </h2>
                <span className="text-xs text-slate-400 tabular-nums">
                  {agent?.nearbyEntities?.length ?? 0} 个
                </span>
              </div>
              <div className="flex flex-wrap gap-1.5">
                {(agent?.nearbyEntities || []).length === 0 ? (
                  <span className="text-xs text-slate-400">周围 24 格内暂无其他生物</span>
                ) : (
                  agent!.nearbyEntities.map((e, i) => (
                    <span
                      key={`${e.name}-${i}`}
                      className={`text-xs px-2 py-0.5 rounded border tabular-nums ${
                        e.type === "player"
                          ? "border-blue-200 bg-blue-50 text-blue-700"
                          : e.type === "hostile"
                          ? "border-red-200 bg-red-50 text-red-700"
                          : "border-slate-200 bg-slate-50 text-slate-700"
                      }`}
                    >
                      {e.name} · {e.dist}m
                    </span>
                  ))
                )}
              </div>
            </div>

            {/* Real inventory */}
            <div className="border border-slate-200 rounded-lg p-4">
              <div className="flex items-center justify-between mb-2.5">
                <h2 className="text-sm font-semibold text-slate-900 inline-flex items-center gap-1.5">
                  <Package className="w-4 h-4 text-slate-500" />
                  Agent 实时背包
                </h2>
                <span className="text-xs text-slate-400 tabular-nums">
                  {Object.keys(agent?.inv || {}).length} 种物品
                </span>
              </div>
              <div className="flex flex-wrap gap-1.5">
                {Object.entries(agent?.inv || {}).length === 0 ? (
                  <span className="text-xs text-slate-400">背包为空</span>
                ) : (
                  Object.entries(agent!.inv).map(([name, cnt]) => (
                    <span
                      key={name}
                      className="text-xs px-2 py-0.5 rounded border border-slate-200 bg-slate-50 text-slate-700 tabular-nums"
                    >
                      {name.replace(/_/g, " ")} ×{cnt}
                    </span>
                  ))
                )}
              </div>
            </div>
          </div>

          {/* Right: Production + Token Analytics + Control & Logs */}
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

            {/* Command + Quick Actions + Live Log */}
            <div className="border border-slate-200 rounded-lg p-4">
              <h2 className="text-sm font-semibold text-slate-900 mb-3">指令下发与实时决策流</h2>
              <div className="flex gap-2 mb-3">
                <input
                  value={cmdText}
                  onChange={(e) => setCmdText(e.target.value)}
                  onKeyDown={(e) => e.key === "Enter" && handleSendCmd()}
                  placeholder="输入中文指令（例如：去收甘蔗和羊毛然后存进大仓库）..."
                  className="flex-1 text-xs border border-slate-200 rounded-md px-3 py-2 focus:outline-none focus:border-slate-400"
                />
                <button
                  onClick={handleSendCmd}
                  className="inline-flex items-center gap-1 text-xs px-3.5 py-2 rounded-md bg-slate-900 text-white hover:bg-slate-800"
                >
                  <Send className="w-3.5 h-3.5" />
                  发送
                </button>
              </div>

              <div className="flex flex-wrap gap-1.5 mb-3">
                {[
                  ["巡逻广场", "patrol", "plaza"],
                  ["巡逻北门", "patrol", "north_gate"],
                  ["去你家门口", "patrol", "home"],
                  ["农场收菜", "collect_farms", ""],
                  ["仓库存货", "deposit_storage", ""],
                  ["清理附近怪", "fight", ""],
                  ["原地歇息", "rest", ""],
                ].map(([label, act, tgt]) => (
                  <button
                    key={label}
                    onClick={() => handleQuick(act, tgt)}
                    className="text-xs px-2.5 py-1 rounded border border-slate-200 hover:bg-slate-50 text-slate-700"
                  >
                    {label}
                  </button>
                ))}
              </div>

              <div className="h-64 overflow-y-auto border border-slate-200 rounded-md bg-slate-50/50 p-2.5 font-mono text-[11px] space-y-1">
                {(data?.logs || [])
                  .slice()
                  .reverse()
                  .map((l, idx) => (
                    <div key={`${l.ts}-${idx}`} className="flex gap-2 border-b border-slate-100 pb-1 last:border-0">
                      <span className="text-slate-400 shrink-0 tabular-nums">{l.ts.slice(11, 19)}</span>
                      <span
                        className={`font-semibold w-11 shrink-0 ${
                          l.level === "BRAIN"
                            ? "text-blue-600"
                            : l.level === "ACT"
                            ? "text-teal-700"
                            : l.level === "ERR" || l.level === "WARN"
                            ? "text-red-600"
                            : "text-violet-600"
                        }`}
                      >
                        {l.level}
                      </span>
                      <span className="text-slate-700 break-all">{l.msg}</span>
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
