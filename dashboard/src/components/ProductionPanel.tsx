import type { ProductionChest } from "../types";

interface Props {
  production: ProductionChest[];
  updatedAt: string | null;
}

export function ProductionPanel({ production, updatedAt }: Props) {
  return (
    <div className="border border-slate-200 rounded-lg bg-white p-4">
      <div className="flex items-center justify-between mb-3">
        <h2 className="text-sm font-semibold text-slate-900">全城自动化产线实时库存</h2>
        <span className="text-[11px] text-slate-400 tabular-nums">
          RCON 巡检 {updatedAt ? updatedAt.slice(11, 19) : "--:--:--"}
        </span>
      </div>

      <div className="grid grid-cols-2 gap-2.5">
        {production.length === 0 ? (
          <div className="col-span-2 text-xs text-slate-400 py-4 text-center">等待 RCON 采集箱内库存...</div>
        ) : (
          production.map((p) => {
            const entries = Object.entries(p.items);
            return (
              <div key={p.id} className="border border-slate-200 rounded-md p-2.5 bg-slate-50/40">
                <div className="flex items-center justify-between">
                  <span className="text-xs font-medium text-slate-800">{p.name}</span>
                  <span className="text-sm font-semibold text-slate-900 tabular-nums">{p.total}</span>
                </div>
                <div className="text-[11px] text-slate-400 mt-0.5">{p.layer}</div>
                <div className="flex flex-wrap gap-1 mt-1.5">
                  {entries.length === 0 ? (
                    <span className="text-[11px] text-slate-400">箱空（生产中）</span>
                  ) : (
                    entries.slice(0, 3).map(([item, cnt]) => (
                      <span key={item} className="text-[11px] px-1.5 py-0.5 rounded bg-white border border-slate-200 text-slate-600 tabular-nums">
                        {item.replace(/_/g, " ")} ×{cnt}
                      </span>
                    ))
                  )}
                </div>
              </div>
            );
          })
        )}
      </div>
    </div>
  );
}
