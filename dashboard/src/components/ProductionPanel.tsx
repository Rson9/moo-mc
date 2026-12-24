import type { ProductionChest } from "../types";
import { getFarmIcon, getItemIcon } from "../mcIcons";

interface Props {
  production: ProductionChest[];
  updatedAt: string | null;
}

export function ProductionPanel({ production, updatedAt }: Props) {
  return (
    <div className="mc-panel p-3.5">
      <div className="flex items-center justify-between mb-3">
        <div className="flex items-center gap-2">
          <img src="/mc/block/barrel_top.png" alt="" className="w-5 h-5 mc-pixel" />
          <h2 className="text-sm font-bold text-stone-100 mc-shadow">产线箱内实测库存</h2>
        </div>
        <span className="mc-font text-[10px] text-stone-400 tabular-nums">
          RCON {updatedAt ? updatedAt.slice(11, 19) : "--:--:--"}
        </span>
      </div>

      <div className="grid grid-cols-2 gap-2.5">
        {production.length === 0 ? (
          <div className="col-span-2 mc-panel-inset text-xs text-stone-400 py-5 text-center">
            等待 RCON 采集箱内库存...
          </div>
        ) : (
          production.map((p) => {
            const entries = Object.entries(p.items);
            return (
              <div key={p.id} className="mc-panel-inset p-2.5">
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-2 min-w-0">
                    <div className="mc-slot w-8 h-8 flex items-center justify-center shrink-0">
                      <img src={getFarmIcon(p.id)} alt="" className="w-6 h-6 mc-pixel" />
                    </div>
                    <div className="min-w-0">
                      <div className="text-xs font-bold text-stone-100 truncate">{p.name}</div>
                      <div className="text-[10px] text-stone-400 truncate">{p.layer}</div>
                    </div>
                  </div>
                  <span className="mc-font text-sm font-bold text-[#80ff20] mc-shadow tabular-nums shrink-0">
                    {p.total}
                  </span>
                </div>

                <div className="flex flex-wrap gap-1.5 mt-2">
                  {entries.length === 0 ? (
                    <span className="text-[11px] text-stone-500">箱空（生产中）</span>
                  ) : (
                    entries.slice(0, 4).map(([item, cnt]) => (
                      <div
                        key={item}
                        className="mc-slot relative w-8 h-8 flex items-center justify-center"
                        title={`${item} ×${cnt}`}
                      >
                        <img src={getItemIcon(item)} alt={item} className="w-6 h-6 mc-pixel" />
                        <span className="absolute right-0.5 bottom-0 mc-font text-[9px] text-white mc-shadow leading-none">
                          {cnt}
                        </span>
                      </div>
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
