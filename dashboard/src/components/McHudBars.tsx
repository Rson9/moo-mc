interface BarProps {
  value: number; // 0..20
}

export function HeartBar({ value }: BarProps) {
  const clamped = Math.max(0, Math.min(20, Math.round(value)));
  return (
    <div className="inline-flex items-center gap-[1px]" title={`HP ${clamped}/20`}>
      {Array.from({ length: 10 }, (_, i) => {
        const threshold = (i + 1) * 2;
        const sprite =
          clamped >= threshold
            ? "/mc/hud/heart_full.png"
            : clamped === threshold - 1
            ? "/mc/hud/heart_half.png"
            : null;
        return (
          <span key={i} className="relative inline-block w-4 h-4">
            <img
              src="/mc/hud/heart_container.png"
              alt=""
              className="w-4 h-4 mc-pixel block"
            />
            {sprite && (
              <img
                src={sprite}
                alt=""
                className="w-4 h-4 mc-pixel absolute inset-0"
              />
            )}
          </span>
        );
      })}
    </div>
  );
}

export function FoodBar({ value }: BarProps) {
  const clamped = Math.max(0, Math.min(20, Math.round(value)));
  return (
    <div className="inline-flex items-center gap-[1px]" title={`饱食度 ${clamped}/20`}>
      {Array.from({ length: 10 }, (_, i) => {
        const threshold = (i + 1) * 2;
        const sprite =
          clamped >= threshold
            ? "/mc/hud/food_full.png"
            : clamped === threshold - 1
            ? "/mc/hud/food_half.png"
            : null;
        return (
          <span key={i} className="relative inline-block w-4 h-4">
            <img
              src="/mc/hud/food_empty.png"
              alt=""
              className="w-4 h-4 mc-pixel block"
            />
            {sprite && (
              <img
                src={sprite}
                alt=""
                className="w-4 h-4 mc-pixel absolute inset-0"
              />
            )}
          </span>
        );
      })}
    </div>
  );
}

interface XpProps {
  pct: number; // 0..100
  label: string;
}

export function XpBar({ pct, label }: XpProps) {
  const width = Math.max(0, Math.min(100, pct));
  return (
    <div className="relative pt-3">
      <div className="absolute -top-0.5 left-1/2 -translate-x-1/2 mc-font text-[11px] text-[#80ff20] mc-shadow whitespace-nowrap">
        {label}
      </div>
      <div className="relative h-3 w-full overflow-hidden border border-black bg-[#1b2216]">
        <img
          src="/mc/hud/experience_bar_background.png"
          alt=""
          className="w-full h-full object-fill mc-pixel block"
        />
        <div
          className="absolute inset-y-0 left-0 overflow-hidden transition-all duration-300"
          style={{ width: `${width}%` }}
        >
          <img
            src="/mc/hud/experience_bar_progress.png"
            alt=""
            className="h-full max-w-none mc-pixel block"
            style={{ width: width > 0 ? `${(100 / width) * 100}%` : "100%" }}
          />
        </div>
      </div>
    </div>
  );
}
