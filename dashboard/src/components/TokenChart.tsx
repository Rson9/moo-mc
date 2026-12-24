import type { BrainCallRecord } from "../types";

interface Props {
  history: BrainCallRecord[];
  dailyTokens: number;
  dailyTokenLimit: number;
  avgTokens: number;
  cacheRate: number;
  actionCounts: Record<string, number>;
}

const ACTION_LABELS: Record<string, string> = {
  patrol: "巡逻",
  collect_farms: "收菜",
  deposit_storage: "入库",
  fight: "迎战",
  follow: "跟随",
  rest: "歇息",
  chat: "对话",
};

export function TokenChart({ history, dailyTokens, dailyTokenLimit, avgTokens, cacheRate, actionCounts }: Props) {
  const maxTok = Math.max(300, ...history.map((h) => h.tokens));
  const pct = Math.min(100, (dailyTokens / Math.max(1, dailyTokenLimit)) * 100);
  const actions = Object.entries(actionCounts).sort((a, b) => b[1] - a[1]);

  return (
    <div className="border border-slate-200 rounded-lg bg-white p-4">
      <div className="flex items-center justify-between mb-3">
        <h2 className="text-sm font-semibold text-slate-900">Token 消耗与决策效率</h2>
        <span className="text-xs text-slate-500 tabular-nums">
          均耗 {avgTokens} tok/次 · 缓存命中 {cacheRate}%
        </span>
      </div>

      {/* Budget bar */}
      <div className="mb-3">
        <div className="flex justify-between text-xs text-slate-600 mb-1 tabular-nums">
          <span>今日累计 {dailyTokens.toLocaleString()} tok</span>
          <span>日限额 {dailyTokenLimit.toLocaleString()} ({pct.toFixed(1)}%)</span>
        </div>
        <div className="h-2 rounded-full bg-slate-100 overflow-hidden">
          <div className="h-full bg-slate-900 transition-all" style={{ width: `${pct}%` }} />
        </div>
      </div>

      {/* Per-call SVG bar chart */}
      <div className="h-24 border border-slate-100 rounded bg-slate-50/50 p-2 flex items-end gap-1">
        {history.length === 0 ? (
          <div className="w-full h-full flex items-center justify-center text-xs text-slate-400">
            等待首次模型决策...
          </div>
        ) : (
          history.slice(-32).map((h, i) => {
            const barH = Math.max(6, Math.round((h.tokens / maxTok) * 100));
            return (
              <div
                key={`${h.ts}-${i}`}
                className="flex-1 flex flex-col justify-end h-full group relative"
                title={`${h.ts.slice(11, 19)} · ${h.action}(${h.target}) · ${h.tokens} tok · ${h.latencyMs}ms`}
              >
                <div
                  className="w-full rounded-t bg-blue-600/80 group-hover:bg-blue-700 transition-colors"
                  style={{ height: `${barH}%` }}
                />
              </div>
            );
          })
        )}
      </div>

      {/* Action breakdown */}
      <div className="flex flex-wrap gap-1.5 mt-3">
        {actions.length === 0 ? (
          <span className="text-xs text-slate-400">暂无行动分布</span>
        ) : (
          actions.map(([act, cnt]) => (
            <span
              key={act}
              className="text-xs px-2 py-0.5 rounded border border-slate-200 bg-slate-50 text-slate-700 tabular-nums"
            >
              {ACTION_LABELS[act] || act} · {cnt}
            </span>
          ))
        )}
      </div>
    </div>
  );
}
