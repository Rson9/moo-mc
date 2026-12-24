import { useState } from "react";
import { Eye, ExternalLink, RefreshCw } from "lucide-react";

interface Props {
  online: boolean;
  viewerReady: boolean;
  pos: [number, number, number] | null;
  yaw: number | null;
  pitch: number | null;
  dimension: string | null;
  currentAction: string;
}

export function FirstPersonView({
  online,
  viewerReady,
  pos,
  yaw,
  pitch,
  dimension,
  currentAction,
}: Props) {
  const [reloadKey, setReloadKey] = useState(0);

  return (
    <div className="border border-slate-200 rounded-lg bg-white overflow-hidden">
      <div className="px-4 py-3 border-b border-slate-200 flex items-center justify-between gap-2">
        <div className="flex items-center gap-2 min-w-0">
          <Eye className="w-4 h-4 text-slate-600 shrink-0" />
          <h2 className="text-sm font-semibold text-slate-900 truncate">Agent 第一人称 3D 实景</h2>
          <span
            className={`text-[11px] px-1.5 py-0.5 rounded border ${
              online && viewerReady
                ? "border-teal-200 bg-teal-50 text-teal-800"
                : "border-slate-200 bg-slate-50 text-slate-500"
            }`}
          >
            {online && viewerReady ? "WebGL 实时" : "等待就绪"}
          </span>
        </div>

        <div className="flex items-center gap-1.5">
          <button
            onClick={() => setReloadKey((k) => k + 1)}
            className="inline-flex items-center gap-1 text-xs px-2 py-1 rounded border border-slate-200 text-slate-600 hover:bg-slate-50"
            title="刷新 3D 视角流"
          >
            <RefreshCw className="w-3 h-3" />
            刷新
          </button>
          <a
            href="/viewer/"
            target="_blank"
            rel="noreferrer"
            className="inline-flex items-center gap-1 text-xs px-2 py-1 rounded border border-slate-200 text-slate-600 hover:bg-slate-50"
            title="新标签全屏打开"
          >
            <ExternalLink className="w-3 h-3" />
            全屏
          </a>
        </div>
      </div>

      {/* 3D WebGL Viewport */}
      <div className="relative w-full aspect-[16/10] bg-slate-950">
        {online && viewerReady ? (
          <iframe
            key={reloadKey}
            src="/viewer/"
            title="Moo_Agent First-Person 3D View"
            className="w-full h-full border-0 block"
            allow="fullscreen"
          />
        ) : (
          <div className="w-full h-full flex flex-col items-center justify-center text-slate-400 text-xs gap-1.5">
            <span>{online ? "正在初始化 3D 区块渲染服务..." : "Agent 离线，等待重连..."}</span>
          </div>
        )}
      </div>

      {/* Real-time telemetry bar directly from Mineflayer */}
      <div className="px-4 py-2.5 border-t border-slate-200 bg-slate-50/50 flex flex-wrap items-center justify-between gap-2 text-xs text-slate-600 tabular-nums">
        <span>
          XYZ {pos ? `${pos[0]}, ${pos[1]}, ${pos[2]}` : "--"}
          {dimension ? ` · ${dimension.replace("minecraft:", "")}` : ""}
        </span>
        <span>
          视角 {yaw != null ? `Yaw ${yaw}°` : "--"} {pitch != null ? `/ Pitch ${pitch}°` : ""}
        </span>
        <span className="text-slate-800 font-medium truncate max-w-[220px]">{currentAction}</span>
      </div>
    </div>
  );
}
