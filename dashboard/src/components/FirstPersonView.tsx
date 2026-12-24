import { useState } from "react";
import { ExternalLink, RefreshCw } from "lucide-react";
import { HeartBar, FoodBar } from "./McHudBars";

interface Props {
  online: boolean;
  viewerReady: boolean;
  pos: [number, number, number] | null;
  yaw: number | null;
  pitch: number | null;
  dimension: string | null;
  hp: number;
  food: number;
  currentAction: string;
}

export function FirstPersonView({
  online,
  viewerReady,
  pos,
  yaw,
  pitch,
  dimension,
  hp,
  food,
  currentAction,
}: Props) {
  const [reloadKey, setReloadKey] = useState(0);
  const [viewDist, setViewDist] = useState<number>(3);
  const [mode, setMode] = useState<"tp" | "fp">("tp");
  const viewerUrl = `/viewer/?mode=${mode}&vd=${viewDist}`;

  return (
    <div className="mc-panel overflow-hidden">
      <div className="px-3.5 py-2.5 border-b-2 border-[#0d0e11] bg-[#202227] flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 min-w-0">
          <img src="/mc/item/ender_eye.png" alt="" className="w-5 h-5 mc-pixel shrink-0" />
          <h2 className="text-sm font-bold tracking-wide text-stone-100 mc-shadow truncate">
            {mode === "tp" ? "Agent 沉浸式第三人称 3D 视角" : "Agent 第一人称 3D 视角"}
          </h2>
          <span
            className={`mc-font text-[10px] px-1.5 py-0.5 border border-black ${
              online && viewerReady
                ? "bg-[#2e6b1e] text-[#b9ff99]"
                : "bg-[#3a3d45] text-stone-300"
            }`}
          >
            {online && viewerReady ? "LIVE 3D" : "INIT"}
          </span>
          {mode === "tp" && (
            <span className="hidden md:inline text-[11px] text-stone-400">
              拖拽旋转 · 滚轮缩放
            </span>
          )}
        </div>

        <div className="flex items-center gap-1.5">
          <button
            onClick={() => {
              setMode((m) => (m === "tp" ? "fp" : "tp"));
              setReloadKey((k) => k + 1);
            }}
            className="mc-btn text-[11px] px-2 py-1"
            title="切换第三人称 / 第一人称"
          >
            {mode === "tp" ? "切第一人称" : "切第三人称"}
          </button>
          <select
            className="mc-input text-[11px] px-1.5 py-1"
            value={viewDist}
            onChange={(e) => {
              setViewDist(Number(e.target.value));
              setReloadKey((k) => k + 1);
            }}
            title="3D 渲染视距（区块）"
          >
            <option value={2}>极速 2区块</option>
            <option value={3}>标准 3区块</option>
            <option value={4}>远景 4区块</option>
          </select>
          <button
            onClick={() => setReloadKey((k) => k + 1)}
            className="mc-btn inline-flex items-center gap-1 text-xs px-2 py-1"
            title="刷新 3D 视角流"
          >
            <RefreshCw className="w-3 h-3" />
            刷新
          </button>
          <a
            href={viewerUrl}
            target="_blank"
            rel="noreferrer"
            className="mc-btn inline-flex items-center gap-1 text-xs px-2 py-1"
            title="新标签全屏打开"
          >
            <ExternalLink className="w-3 h-3" />
            全屏
          </a>
        </div>
      </div>

      {/* Immersive 3D WebGL Theater */}
      <div className="relative w-full h-[420px] sm:h-[500px] bg-[#0b0d10] border-b-2 border-[#0d0e11]">
        {online && viewerReady ? (
          <>
            <iframe
              key={`${mode}-${viewDist}-${reloadKey}`}
              src={viewerUrl}
              title="Moo_Agent 3D View"
              className="w-full h-full border-0 block"
              allow="fullscreen"
            />
            {mode === "fp" && (
              <img
                src="/mc/hud/crosshair.png"
                alt=""
                className="pointer-events-none w-5 h-5 mc-pixel absolute top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2 opacity-75"
              />
            )}
            <div className="pointer-events-none absolute top-2.5 left-2.5 px-2.5 py-1 bg-black/60 border border-white/10 text-[11px] mc-font text-stone-100 mc-shadow tabular-nums">
              XYZ: {pos ? `${pos[0]} / ${pos[1]} / ${pos[2]}` : "--"}
            </div>
            <div className="pointer-events-none absolute top-2.5 right-2.5 px-2.5 py-1 bg-black/60 border border-white/10 text-xs text-[#80ff20] mc-shadow max-w-[55%] truncate">
              {currentAction}
            </div>
          </>
        ) : (
          <div className="w-full h-full flex flex-col items-center justify-center text-stone-400 text-xs gap-2">
            <img src="/mc/item/ender_eye.png" alt="" className="w-8 h-8 mc-pixel opacity-60" />
            <span>{online ? "正在加载 3D 区块渲染服务..." : "Agent 离线，等待重连..."}</span>
          </div>
        )}
      </div>

      {/* Authentic Minecraft HUD Bar: Hearts + Hunger + Facing */}
      <div className="px-3.5 py-2.5 bg-[#1b1d22] flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-3">
          <HeartBar value={hp} />
          <FoodBar value={food} />
        </div>
        <div className="mc-font text-[10px] text-stone-400 tabular-nums">
          {dimension ? dimension.replace("minecraft:", "").toUpperCase() : "--"} · YAW{" "}
          {yaw ?? "--"}° · PITCH {pitch ?? "--"}°
        </div>
      </div>
    </div>
  );
}
