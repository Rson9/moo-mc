export interface EntityPoint {
  name: string;
  type: "player" | "hostile" | "mob";
  pos: [number, number, number];
  dist: number;
}

export interface BrainCallRecord {
  ts: string;
  action: string;
  target: string;
  tokens: number;
  cached: number;
  latencyMs: number;
}

export interface ProductionChest {
  id: string;
  name: string;
  layer: string;
  pos: [number, number, number];
  total: number;
  items: Record<string, number>;
}

export interface LogEntry {
  ts: string;
  level: string;
  msg: string;
}

export interface OverviewPayload {
  agent: {
    online: boolean;
    paused: boolean;
    viewerReady: boolean;
    username: string;
    thinkIntervalSec: number;
    currentAction: string;
    pos: [number, number, number] | null;
    yaw: number | null;
    pitch: number | null;
    dimension: string | null;
    hp: number;
    food: number;
    time: "day" | "night";
    players: EntityPoint[];
    hostiles: EntityPoint[];
    nearbyEntities: EntityPoint[];
    inv: Record<string, number>;
    recent: string[];
  };
  brain: {
    model: string;
    dailyTokens: number;
    dailyTokenLimit: number;
    lastPromptTokens?: number;
    maxContextTokens?: number;
    callCountToday: number;
    avgTokens: number;
    cacheRate: number;
    actionCounts: Record<string, number>;
    history: BrainCallRecord[];
  };
  server: {
    updatedAt: string | null;
    tps: number | null;
    mspt: number | null;
    p95Mspt: number | null;
    dayTick: number | null;
    villagers: number;
    ironGolems: number;
    production: ProductionChest[];
  };
  logs: LogEntry[];
}
