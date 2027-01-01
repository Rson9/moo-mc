#!/usr/bin/env python3
"""Standalone telemetry data-quality report for the local cerebellum (no torch/numpy needed).

Usage:
  python3 ml/trace_stats.py --db telemetry.db [--world-id w...] [--since-ms N] [--until-ms N] [--json]
"""
import argparse
import json
import os
import sqlite3
import sys
from collections import Counter

ACTION_NAMES = [
    "eat", "escape_surface", "craft_tool", "smelt_iron",
    "stash", "drop_clutter", "pickup_drop", "hunt",
    "farm", "gather_wood", "gather_ore", "explore",
    "repair_structure", "bridge_gap", "build_stairs", "expedition_advance",
]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--db", default=os.environ.get("TELEMETRY_DB", "telemetry.db"))
    ap.add_argument("--world-id", default="")
    ap.add_argument("--since-ms", type=int, default=0)
    ap.add_argument("--until-ms", type=int, default=0)
    ap.add_argument("--json", action="store_true")
    args = ap.parse_args()
    if not os.path.exists(args.db):
        print(f"db not found: {args.db}", file=sys.stderr)
        sys.exit(1)
    conn = sqlite3.connect(f"file:{args.db}?mode=ro", uri=True)
    cols = {row[1] for row in conn.execute("PRAGMA table_info(rl_traces)").fetchall()}
    if not cols:
        print("rl_traces table missing", file=sys.stderr)
        sys.exit(1)
    want = ["ts_ms", "source", "dim", "chosen_by", "action", "reward", "delta_inv_val", "delta_y", "delta_hp",
            "delta_food", "delta_sat", "delta_slots", "ok", "meta_json", "world_id"]
    sel = [c if c in cols else ("''" if c in ("chosen_by", "meta_json", "world_id") else "0") for c in want]
    where, params = [], []
    if args.world_id:
        if "world_id" in cols:
            where.append("world_id = ?")
            params.append(args.world_id)
    if args.since_ms > 0:
        where.append("ts_ms >= ?")
        params.append(args.since_ms)
    if args.until_ms > 0:
        where.append("ts_ms <= ?")
        params.append(args.until_ms)
    q = f"SELECT {', '.join(sel)} FROM rl_traces"
    if where:
        q += " WHERE " + " AND ".join(where)
    q += " ORDER BY ts_ms ASC"
    rows = conn.execute(q, params).fetchall()
    # Approximate real-transition mining that train_colab.py additionally adds from other tables.
    mined = {}
    world_where = ""
    world_params = []
    if args.world_id and "world_id" in {r[1] for r in conn.execute("PRAGMA table_info(progress)").fetchall()}:
        world_where = " AND world_id = ?"
        world_params = [args.world_id]
    def count_sql(sql, extra_params=()):
        try:
            return int(conn.execute(sql, list(extra_params) + world_params).fetchone()[0] or 0)
        except Exception:
            return 0
    # Repair/bridge task/smelt/escape/bridge pathfind approximations (trainer dedupes by time buckets).
    mined["repair_structure"] = count_sql("SELECT COUNT(*) FROM struct_events WHERE kind='repair' AND done>0")
    mined["bridge_gap_tasks"] = count_sql("SELECT COUNT(*) FROM tasks WHERE phase='end' AND kind='bridge' AND status='completed' AND done_steps>0")
    try:
        mined["smelt_iron"] = int(conn.execute("SELECT COUNT(DISTINCT ts_ms/15000) FROM tool_calls WHERE tool='use' AND ok=1 AND (args LIKE '%\"action\": \"smelt\"%' OR args LIKE '%\"action\":\"smelt\"%')").fetchone()[0] or 0)
        mined["escape_surface"] = int(conn.execute("SELECT COUNT(DISTINCT ts_ms/20000) FROM pathfinds WHERE ok=1 AND arrived=1 AND sy<58 AND gy>=58").fetchone()[0] or 0)
        mined["bridge_gap_pf"] = int(conn.execute("SELECT COUNT(DISTINCT ts_ms/15000) FROM pathfinds WHERE ok=1 AND arrived=1 AND blocks_placed>=2 AND abs(sy-gy)<=2 AND dist>=2").fetchone()[0] or 0)
    except Exception:
        pass
    conn.close()
    total = len(rows)
    actions = Counter()
    pos_actions = Counter()
    by_source = Counter()
    by_chosen = Counter()
    by_world = Counter()
    repeat_total = 0
    delta_food_sum = 0.0
    delta_hp_sum = 0.0
    reward_sum = 0.0
    ok_n = 0
    ts_min, ts_max = 0, 0
    for r in rows:
        ts_ms, source, dim, chosen, action, reward, d_inv, d_y, d_hp, d_food, d_sat, d_slots, ok, meta_json, world = r
        if not ts_min:
            ts_min = ts_ms
        ts_max = ts_ms
        actions[action] += 1
        by_source[source] += 1
        by_chosen[chosen] += 1
        by_world[world or "(none)"] += 1
        reward_sum += float(reward or 0)
        delta_hp_sum += float(d_hp or 0)
        delta_food_sum += float(d_food or 0)
        if int(ok or 0) == 1:
            ok_n += 1
            pos_actions[action] += 1
        if meta_json:
            try:
                m = json.loads(meta_json)
                repeat_total += int(m.get("repeat_no_progress", 0) or 0)
            except Exception:
                pass
    coverage = {a: actions.get(a, 0) for a in ACTION_NAMES}
    pos_coverage = {a: pos_actions.get(a, 0) for a in ACTION_NAMES}
    est_pos = dict(pos_coverage)
    est_pos["repair_structure"] += mined.get("repair_structure", 0)
    est_pos["bridge_gap"] += mined.get("bridge_gap_tasks", 0) + mined.get("bridge_gap_pf", 0)
    est_pos["smelt_iron"] += mined.get("smelt_iron", 0)
    est_pos["escape_surface"] += mined.get("escape_surface", 0)
    mined_total = mined.get("repair_structure", 0) + mined.get("bridge_gap_tasks", 0) + mined.get("smelt_iron", 0) + mined.get("escape_surface", 0) + mined.get("bridge_gap_pf", 0)
    est_total = total + mined_total
    min_cov = min(est_pos.values()) if est_pos else 0
    strong_actions = sum(1 for v in est_pos.values() if v >= 10)
    min_pos_cov = min(est_pos.values()) if est_pos else 0
    report = {
        "db": args.db,
        "total": total,
        "ok": ok_n,
        "ok_ratio": round(ok_n / total, 3) if total else 0.0,
        "ts_min": ts_min,
        "ts_max": ts_max,
        "by_source": dict(by_source),
        "by_chosen_by": dict(by_chosen),
        "by_world": dict(by_world),
        "action_coverage": coverage,
        "action_positive_coverage": pos_coverage,
        "mined_extra_estimate": mined,
        "estimated_training_transitions": est_total,
        "estimated_positive_coverage": est_pos,
        "min_estimated_positive_coverage": min_cov,
        "strong_actions_ge_10": strong_actions,
        "avg_reward": round(reward_sum / total, 3) if total else 0.0,
        "avg_delta_hp": round(delta_hp_sum / total, 3) if total else 0.0,
        "avg_delta_food": round(delta_food_sum / total, 3) if total else 0.0,
        "repeat_no_progress_sum": repeat_total,
        "gate_readiness": {
            "real_transitions_ge_3000": est_total >= 3000,
            "min_action_positive_ge_3": min_cov >= 3,
            "strong_actions_ge_10_at_least_13": strong_actions >= 13,
        },
    }
    if args.json:
        print(json.dumps(report, ensure_ascii=False, indent=2))
    else:
        print(f"file: {args.db}")
        if ts_min:
            import datetime
            fmt = lambda ms: datetime.datetime.fromtimestamp(ms / 1000, datetime.timezone.utc).strftime("%Y-%m-%d %H:%M UTC")
            print(f"range: {fmt(ts_min)} -> {fmt(ts_max)}")
        print(f"total={total} ok={ok_n} ({report['ok_ratio']*100:.1f}%) avg_reward={report['avg_reward']}")
        print(f"by_source={dict(by_source)}")
        print(f"by_chosen_by={dict(by_chosen)}")
        print(f"by_world={dict(by_world)}")
        print("action coverage (all / positive):")
        for a in ACTION_NAMES:
            print(f"  {a:20s} {coverage[a]:5d} / {pos_coverage[a]:5d}")
        print(f"mined extra estimate={mined} -> estimated training transitions={est_total}")
        print("estimated positive coverage:", {a: est_pos[a] for a in ACTION_NAMES})
        print(f"min est positive={min_cov}, strong(>=10)={strong_actions}/16, repeat_no_progress_sum={repeat_total}")
        print(f"avg delta_hp={report['avg_delta_hp']} avg delta_food={report['avg_delta_food']}")
        print("gate readiness:", report["gate_readiness"])


if __name__ == "__main__":
    main()
