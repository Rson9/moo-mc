import type { BrainCallRecord } from "../types";
import { XpBar } from "./McHudBars";

interface Props {
  history: BrainCallRecord[];
  dailyTokens: number;
  dailyTokenLimit: number;
  lastPromptTokens?: number;
  maxContextTokens?: number;
  avgTokens: number;
  cacheRate: number;
  actionCounts: Record<string, number>;
}

const ACTION_LABELS: Record<string, string> = {
  observe: "观察",
  go: "移动",
  attack: "迎战",
  eat: "进食",
  harvest_crop: "收割种地",
  gather_resource: "采集挖矿",
  place_torch: "插火把",
  interact_chest: "箱子",
  sleep: "睡觉",
  mark: "记地标",
  chat: "发言",
  compact: "摘要压缩",
  reply: "小结",
};

export function TokenChart({
  history,
  dailyTokens,
  dailyTokenLimit,
  lastPromptTokens = 0,
  maxContextTokens,
  avgTokens,
  cacheRate,
  actionCounts,
}: Props) {
  const maxTok = Math.max(300, ...history.map((h) => h.tokens));
  const ctxLimit = maxContextTokens || dailyTokenLimit || 250000;
  const pct = Math.min(100, (lastPromptTokens / Math.max(1, ctxLimit)) * 100);
  const actions = Object.entries(actionCounts).sort((a, b) => b[1] - a[1]);

  return (
    <div className="mc-panel p-3.5">
      <div className="flex items-center justify-between gap-2 mb-2.5">
        <div className="flex items-center gap-2">
          <img src="/mc/item/experience_bottle.png" alt="" className="w-5 h-5 mc-pixel" />
          <h2 className="text-sm font-bold text-stone-100 mc-shadow">脑容量与决策效率</h2>
        </div>
        <span className="mc-font text-[10px] text-stone-300 tabular-nums">
          今日 {dailyTokens.toLocaleString()} · CACHE {cacheRate}%
        </span>
      </div>

      {/* Minecraft XP Bar for Context Window (auto-compacts at 80% of 250k) */}
      <div className="mb-3">
        <XpBar
          pct={pct}
          label={`脑容量 ${lastPromptTokens.toLocaleString()} / ${ctxLimit.toLocaleString()} (${pct.toFixed(1)}%)`}
        />
      </div>

      {/* Per-call pixel bar chart */}
      <div className="h-24 mc-panel-inset p-2 flex items-end gap-1">
        {history.length === 0 ? (
          <div className="w-full h-full flex items-center justify-center text-xs text-stone-500">
            等待首次模型决策...
          </div>
        ) : (
          history.slice(-32).map((h, i) => {
            const barH = Math.max(8, Math.round((h.tokens / maxTok) * 100));
            return (
              <div
                key={`${h.ts}-${i}`}
                className="flex-1 flex flex-col justify-end h-full group"
                title={`${h.ts.slice(11, 19)} · ${h.action}(${h.target}) · ${h.tokens} tok · ${h.latencyMs}ms`}
              >
                <div
                  className="w-full bg-[#4ca82e] border-t-2 border-[#80ff20] group-hover:bg-[#62c93f] transition-colors"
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
          <span className="text-xs text-stone-500">暂无行动分布</span>
        ) : (
          actions.map(([act, cnt]) => (
            <span
              key={act}
              className="mc-slot text-xs px-2 py-0.5 text-stone-100 tabular-nums"
            >
              {ACTION_LABELS[act] || act}{" "}
              <span className="mc-font text-[#80ff20] ml-1">{cnt}</span>
            </span>
          ))
        )}
      </div>
    </div>
  );
}
