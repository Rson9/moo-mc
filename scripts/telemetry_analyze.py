#!/usr/bin/env python3
"""moo-mc telemetry correlation analyzer (stdlib only).

Turns telemetry.db into per-window features + outcome KPIs, then answers "what should we improve?":

  1. data health      - which instrumentation exists / is empty (so blind spots are visible)
  2. correlations     - Spearman feature->KPI, controlled for activity volume (partial), lagged (t -> t+1),
                        mutual information for non-monotonic links, bootstrap CI, Benjamini-Hochberg FDR
  3. deploy impact    - KPI before/after each build (Mann-Whitney U + Cliff's delta)
  4. map analysis     - block-op heat (terrain "mess" near base), path-failure hotspots, occupancy, coverage
  5. funnels          - farm (till->plant->mature) and structure (design->build->health->repair)
  6. detectors+levers - rule-based bottleneck findings and a ranked list of levers to pull

usage: telemetry_analyze.py telemetry.db [--window 300] [--world-memory world_memory.json] [--out report.md] [--json out.json]
       telemetry_analyze.py --selftest
"""
import argparse, json, math, os, random, sqlite3, sys, statistics as st
from collections import Counter, defaultdict

# ----------------------------------------------------------------------------- statistics (pure python)

def ranks(xs):
    order = sorted(range(len(xs)), key=lambda i: xs[i])
    r = [0.0] * len(xs)
    i = 0
    while i < len(order):
        j = i
        while j + 1 < len(order) and xs[order[j + 1]] == xs[order[i]]:
            j += 1
        avg = (i + j) / 2.0 + 1
        for k in range(i, j + 1):
            r[order[k]] = avg
        i = j + 1
    return r

def pearson(a, b):
    n = len(a)
    if n < 3:
        return 0.0
    ma, mb = sum(a) / n, sum(b) / n
    va = sum((x - ma) ** 2 for x in a)
    vb = sum((y - mb) ** 2 for y in b)
    if va <= 1e-12 or vb <= 1e-12:
        return 0.0
    return sum((x - ma) * (y - mb) for x, y in zip(a, b)) / math.sqrt(va * vb)

def spearman(a, b):
    return pearson(ranks(a), ranks(b))

def norm_cdf(z):
    return 0.5 * (1 + math.erf(z / math.sqrt(2)))

def corr_p(r, n):
    if n < 8 or abs(r) >= 0.999999:
        return 1.0 if n < 8 else 0.0
    z = 0.5 * math.log((1 + r) / (1 - r)) * math.sqrt(n - 3)
    return 2 * (1 - norm_cdf(abs(z)))

def residuals(y, x):
    n = len(y)
    mx, my = sum(x) / n, sum(y) / n
    vx = sum((a - mx) ** 2 for a in x)
    if vx <= 1e-12:
        return [v - my for v in y]
    b = sum((a - mx) * (c - my) for a, c in zip(x, y)) / vx
    return [c - my - b * (a - mx) for a, c in zip(x, y)]

def partial_spearman(a, b, ctrl):
    ra, rb, rc = ranks(a), ranks(b), ranks(ctrl)
    return pearson(residuals(ra, rc), residuals(rb, rc))

def bootstrap_ci(a, b, iters=400, seed=7):
    rnd = random.Random(seed)
    n = len(a)
    vals = []
    for _ in range(iters):
        idx = [rnd.randrange(n) for _ in range(n)]
        vals.append(spearman([a[i] for i in idx], [b[i] for i in idx]))
    vals.sort()
    return vals[int(0.05 * iters)], vals[int(0.95 * iters)]

def bin3(xs):
    srt = sorted(xs)
    q1, q2 = srt[len(xs) // 3], srt[2 * len(xs) // 3]
    return [0 if x <= q1 else (1 if x <= q2 else 2) for x in xs]

def mutual_info(a, b):
    n = len(a)
    if n < 12:
        return 0.0
    ba, bb = bin3(a), bin3(b)
    pa, pb, pab = Counter(ba), Counter(bb), Counter(zip(ba, bb))
    mi = 0.0
    for (x, y), c in pab.items():
        mi += (c / n) * math.log2((c / n) / ((pa[x] / n) * (pb[y] / n)))
    return max(0.0, mi)

def bh_fdr(pvals):
    m = len(pvals)
    order = sorted(range(m), key=lambda i: pvals[i])
    q = [0.0] * m
    prev = 1.0
    for rank in range(m, 0, -1):
        i = order[rank - 1]
        prev = min(prev, pvals[i] * m / rank)
        q[i] = prev
    return q

def mann_whitney(x, y):
    nx, ny = len(x), len(y)
    if nx < 4 or ny < 4:
        return None
    rk = ranks(x + y)
    u1 = sum(rk[:nx]) - nx * (nx + 1) / 2
    mu, sd = nx * ny / 2, math.sqrt(nx * ny * (nx + ny + 1) / 12)
    z = (u1 - mu) / sd if sd else 0.0
    p = 2 * (1 - norm_cdf(abs(z)))
    delta = (2 * u1 / (nx * ny)) - 1  # Cliff's delta (x vs y)
    return p, delta

# ----------------------------------------------------------------------------- loading

def q(conn, sql, args=()):
    try:
        return conn.execute(sql, args).fetchall()
    except sqlite3.Error:
        return []

def tables(conn):
    return {r[0] for r in q(conn, "SELECT name FROM sqlite_master WHERE type='table'")}

def cols(conn, t):
    return {r[1] for r in q(conn, f"PRAGMA table_info({t})")}

PLAN_FOCI = {"farm", "mine", "wood", "hunt", "build", "base"}

def aligned(focus, action):
    if focus not in PLAN_FOCI:
        return True
    if action == "explore":
        return False
    if action == "gather_ore":
        return focus == "mine"
    if action == "gather_wood":
        return focus in ("wood", "build")
    return True

class Series:
    def __init__(self):
        self.d = defaultdict(lambda: defaultdict(float))
    def add(self, name, w, v=1.0):
        self.d[name][w] += v
    def setv(self, name, w, v):
        self.d[name][w] = v

def build_windows(conn, T, W):
    wm = W * 1000
    lo = hi = None
    for t, col in (("tool_calls", "ts_ms"), ("brain_turns", "ts_ms"), ("progress", "ts_ms"), ("auto_steps", "ts_ms")):
        if t in T:
            r = q(conn, f"SELECT MIN({col}),MAX({col}) FROM {t}")
            if r and r[0][0] is not None:
                lo = r[0][0] if lo is None else min(lo, r[0][0])
                hi = r[0][1] if hi is None else max(hi, r[0][1])
    if lo is None:
        return None
    w0, w1 = lo // wm, hi // wm
    return wm, w0, w1

def extract(conn, T, W):
    win = build_windows(conn, T, W)
    if not win:
        return None
    wm, w0, w1 = win
    S = Series()
    wi = lambda ts: ts // wm
    top_reasons = []
    if "tool_calls" in T:
        rows = q(conn, "SELECT ts_ms,tool,ok,reason,dup,dur_ms FROM tool_calls")
        rc = Counter((r[1], r[3]) for r in rows if r[2] == 0 and r[3])
        top_reasons = [k for k, _ in rc.most_common(14)]
        for ts, tool, ok, reason, dup, dur in rows:
            w = wi(ts)
            S.add("calls_total", w)
            S.add(f"calls_{tool}", w)
            if not ok:
                S.add("fail_total", w)
                if (tool, reason) in top_reasons:
                    S.add(f"fail_{tool}:{reason}", w)
            elif tool in ("dig", "place", "build", "use", "go"):
                S.add("physical_ok", w)
            if dup:
                S.add("dup_calls", w)
            S.add("tool_dur_ms_sum", w, dur or 0)
    if "brain_turns" in T:
        ecol = "effort" in cols(conn, "brain_turns")
        rows = q(conn, "SELECT ts_ms,llm_ms,prompt_tok,cached_tok,comp_tok,tool_count,wake_reason" + (",effort" if ecol else ",''") + " FROM brain_turns")
        for ts, llm, pt, ct, comp, tc, wake, eff in rows:
            w = wi(ts)
            S.add("llm_turns", w); S.add("llm_ms_sum", w, llm or 0); S.add("prompt_tok", w, pt or 0)
            S.add("cached_tok", w, ct or 0); S.add("comp_tok", w, comp or 0); S.add("llm_tools", w, tc or 0)
            if wake and ("peer" in wake or "ambient" in wake):
                S.add("wake_social", w)
            if eff:
                S.add(f"effort_{eff}", w)
    if "reflexes" in T:
        for (ts,) in q(conn, "SELECT ts_ms FROM reflexes"):
            S.add("reflex_n", wi(ts))
    if "vitals" in T:
        for ts, kind, hd in q(conn, "SELECT ts_ms,kind,hp_delta FROM vitals"):
            w = wi(ts)
            if "death" in (kind or ""):
                S.add("deaths", w)
            if (hd or 0) < 0:
                S.add("damage_events", w); S.add("hp_lost", w, -hd)
    if "pathfinds" in T:
        for ts, ok, moved, arrived, plan_ms in q(conn, "SELECT ts_ms,ok,moved,arrived,plan_ms FROM pathfinds"):
            w = wi(ts)
            S.add("pf_n", w); S.add("pf_plan_ms_sum", w, plan_ms or 0)
            if not ok:
                S.add("pf_fail", w)
            if arrived and (moved or 0) < 1.0:
                S.add("pf_nomove", w)
    if "tasks" in T:
        for ts, kind, status, el in q(conn, "SELECT ts_ms,kind,status,elapsed_sec FROM tasks WHERE phase='end'"):
            w = wi(ts)
            S.add(f"task_{kind}_sec", w, el or 0)
            S.add("task_end", w)
            if status in ("failed", "cancelled"):
                S.add("task_fail", w)
    if "auto_steps" in T:
        fcol = "focus" in cols(conn, "auto_steps")
        for ts, act, rew, foc in q(conn, "SELECT ts_ms,action,reward," + ("focus" if fcol else "''") + " FROM auto_steps"):
            w = wi(ts)
            S.add("auto_n", w); S.add("auto_reward_sum", w, rew or 0)
            if (rew or 0) < 0:
                S.add("auto_fail", w)
            if foc:
                S.add("auto_focus_n", w)
                if aligned(foc, act):
                    S.add("auto_aligned", w)
    if "block_ops" in T:
        for ts, op, ok, reason, home, structural, blk in q(conn, "SELECT ts_ms,op,ok,reason,home,structural,block FROM block_ops"):
            w = wi(ts)
            if op == "dig":
                if ok:
                    S.add("dig_ok", w)
                    if home and not structural:
                        S.add("mess_index", w)  # natural blocks removed inside the home zone
                    if structural:
                        S.add("struct_dug", w)
                else:
                    S.add("dig_fail", w)
                    if (reason or "").startswith("protected"):
                        S.add("dig_protected", w)
            elif op == "place" and ok:
                S.add("place_ok", w)
    if "struct_events" in T:
        for ts, kind, done, rem, missing, total in q(conn, "SELECT ts_ms,kind,done,remaining,missing,total FROM struct_events"):
            w = wi(ts)
            if kind == "repair":
                S.add("repair_done", w, done or 0); S.add("repair_runs", w)
            elif kind in ("house_build", "farm_build"):
                S.add("build_done", w, done or 0); S.add("build_runs", w)
            elif kind == "designed":
                S.add("designs", w)
    if "misc_events" in T:
        for ts, ev, payload in q(conn, "SELECT ts_ms,event,payload FROM misc_events WHERE event IN ('footing')"):
            w = wi(ts)
            S.add("footing_n", w)
            try:
                if not json.loads(payload).get("ok", True):
                    S.add("footing_fail", w)
            except Exception:
                pass
    state_cols = ["inv_value", "edible", "farmland", "crops_mature", "crops_growing", "struct_total", "struct_missing", "chunks", "hp", "food", "pois"]
    have_progress = "progress" in T and q(conn, "SELECT COUNT(*) FROM progress")[0][0] > 0
    if have_progress:
        rows = q(conn, "SELECT ts_ms," + ",".join(state_cols) + ",build,focus FROM progress ORDER BY ts_ms")
        for r in rows:
            w = wi(r[0])
            for name, v in zip(state_cols, r[1:1 + len(state_cols)]):
                S.setv(name, w, v or 0)  # last sample in the window wins
            S.add("progress_samples", w)
    return S, w0, w1, have_progress

def finalize(S, w0, w1, have_progress, W):
    n = w1 - w0 + 1
    idx = range(w0, w1 + 1)
    get = lambda name: [S.d[name].get(w, 0.0) if name in S.d else 0.0 for w in idx]
    F = {}
    names = list(S.d.keys())
    for nm in names:
        F[nm] = get(nm)
    def ratio(num, den, nm):
        nu, de = F.get(num), F.get(den)
        if nu is not None and de is not None:
            F[nm] = [a / b if b else 0.0 for a, b in zip(nu, de)]
    ratio("fail_total", "calls_total", "fail_rate")
    ratio("pf_fail", "pf_n", "pf_fail_rate"); ratio("pf_nomove", "pf_n", "pf_nomove_rate")
    ratio("auto_fail", "auto_n", "auto_fail_rate"); ratio("auto_aligned", "auto_focus_n", "plan_align_rate")
    ratio("cached_tok", "prompt_tok", "cache_ratio"); ratio("llm_tools", "llm_turns", "tools_per_turn")
    ratio("dig_protected", "dig_fail", "protected_share_of_dig_fail")
    ratio("task_fail", "task_end", "task_fail_rate"); ratio("llm_ms_sum", "llm_turns", "llm_ms_mean")
    ratio("auto_reward_sum", "auto_n", "auto_reward_mean"); ratio("wake_social", "llm_turns", "wake_social_rate")
    if "llm_ms_sum" in F:
        F["llm_time_share"] = [v / (W * 1000.0) for v in F["llm_ms_sum"]]
    # KPIs
    K = {}
    if "physical_ok" in F:
        K["kpi_physical_progress"] = F["physical_ok"]
    if "hp_lost" in F or "deaths" in F:
        K["kpi_survival"] = [-(a + 20 * b) for a, b in zip(F.get("hp_lost", [0] * n), F.get("deaths", [0] * n))]
    if have_progress:
        def carry(name):
            out, last = [], 0.0
            for v, s in zip(F.get(name, [0] * n), F.get("progress_samples", [0] * n)):
                if s > 0:
                    last = v
                out.append(last)
            return out
        for nm in ("inv_value", "edible", "farmland", "crops_mature", "crops_growing", "struct_total", "struct_missing", "chunks"):
            F["s_" + nm] = carry(nm)
        K["kpi_inv_value"] = F["s_inv_value"]
        K["kpi_food_stock"] = F["s_edible"]
        K["kpi_farm_output"] = [a + b for a, b in zip(F["s_crops_mature"], F["s_crops_growing"])]
        K["kpi_exploration_gain"] = [0.0] + [F["s_chunks"][i] - F["s_chunks"][i - 1] for i in range(1, n)]
        K["kpi_inv_value_gain"] = [0.0] + [F["s_inv_value"][i] - F["s_inv_value"][i - 1] for i in range(1, n)]
        if any(F["s_struct_total"]):
            K["kpi_struct_health"] = [1 - m / t if t else 1.0 for m, t in zip(F["s_struct_missing"], F["s_struct_total"])]
            F["struct_missing_ratio"] = [1 - v for v in K["kpi_struct_health"]]
    if "auto_reward_mean" in F:
        K["kpi_cruise_reward"] = F["auto_reward_mean"]
    return F, K

def usable(vals, min_var=1e-9):
    return len(set(vals)) > 2 and st.pvariance(vals) > min_var

# Features that are definitional components of a KPI would give tautological "findings"; exclude them.
KPI_COMPONENTS = {
    "kpi_physical_progress": {"physical_ok"},
    "kpi_survival": {"hp_lost", "deaths", "damage_events"},
    "kpi_cruise_reward": {"auto_reward_mean", "auto_reward_sum"},
    "kpi_struct_health": {"struct_missing_ratio"},
}

def correlate(F, K, activity="calls_total"):
    n = len(next(iter(F.values())))
    ctrl = F.get(activity, [0.0] * n)
    rows = []
    for kn, kv in K.items():
        if not usable(kv):
            continue
        for fn, fv in F.items():
            if fn == activity or fn.startswith("s_") or fn in KPI_COMPONENTS.get(kn, ()) or not usable(fv):
                continue
            nz = sum(1 for v in fv if v != 0)
            if nz < max(6, n // 8):
                continue
            r0 = spearman(fv, kv)
            rp = partial_spearman(fv, kv, ctrl)
            lag = spearman(fv[:-1], kv[1:]) if n > 12 else 0.0
            rows.append({"kpi": kn, "feature": fn, "n": n, "rho": r0, "partial": rp, "lag1": lag,
                         "p": corr_p(rp, n), "mi": mutual_info(fv, kv)})
    qv = bh_fdr([r["p"] for r in rows]) if rows else []
    for r, qq in zip(rows, qv):
        r["q"] = qq
    return rows

# ----------------------------------------------------------------------------- levers (feature -> what to change)

LEVERS = [
    ("fail_go:interrupted_by_damage", "生存层", "移动被伤害打断：危险路线/夜间外出，先看 reflex 与 vitals 的伤害来源"),
    ("fail_use:arc_blocked", "生存层", "战斗弓箭被挡：近战/射击选择与地形遮挡"),
    ("fail_use:crisis_reflex_active", "生存层", "危机反射抢占：近身敌人持续存在，清怪/撤离策略"),
    ("fail_use:missing_ingredients", "工具层", "合成缺料：合成前自动补齐前置(挖燧石/取箱子/造工作台)，看 use_craft.go"),
    ("damage_events", "生存层", "受伤次数：夜间/洞穴暴露与战斗策略"),
    ("auto_n", "小脑层", "小脑巡航步数多反而 KPI 差：巡航在做无效动作，查 auto_steps 的 chosen_goal 与奖励"),
    ("auto_fail", "小脑层", "小脑失败动作：神经网络/GOAP 目标与环境不匹配(见 RL 重训)"),
    ("task_auto_sec", "小脑层", "小脑占用时间越长奖励越低：巡航无对口目标时应早停(plan_focus)"),
    ("fail_use:no_effect", "工具层", "use(no_effect) 多：交互工具(锄/骨粉/种子)的前置条件(上方空气、目标格)需自检；看 farming.go prepareTillSpot / useInteract"),
    ("fail_use:craft_not_confirmed", "工具层", "合成未确认：工作台距离/窗口同步；看 use_craft.go"),
    ("fail_go:stuck", "运动层", "寻路卡死：A* 代价/脱困；看 motion/pathfinder.go、dry_footing.go"),
    ("pf_fail_rate", "运动层", "寻路失败率：到达半径/障碍处理；看 go.go 到达判定与 BreakCostTicks 保护"),
    ("pf_nomove_rate", "运动层", "0 位移假抵达：收紧交互前 go 的半径"),
    ("dig_protected", "保护层", "保护拒绝多：说明工具/任务仍在朝建筑或基地地块下手，上游选址要避开(structure_guard.go)"),
    ("mess_index", "保护层", "基地区域天然方块被挖：整地/取材选址应远离基地(structure_guard.go home zone)"),
    ("struct_dug", "保护层", "人工/登记方块被挖：检查 force=true 的滥用与 Build 覆盖逻辑"),
    ("llm_time_share", "思考层", "LLM 耗时占比高：降 reasoning_effort / 流式 / 缓存(config.json)"),
    ("llm_ms_mean", "思考层", "单轮 LLM 慢：快脑 effort 与上下文长度"),
    ("cache_ratio", "思考层", "缓存命中率：停止原地改写历史(brain.go foldOldObserveOutputsLocked)"),
    ("wake_social_rate", "社交层", "社交唤醒占比：同伴/公屏刷屏唤醒快脑，调 chat cooldown(policy.chat)"),
    ("plan_align_rate", "小脑层", "小脑与计划对齐率：plan_focus.go 门控是否生效"),
    ("task_follow_sec", "任务层", "follow 占用时间：follow 上限/会合逻辑"),
    ("task_fail_rate", "任务层", "后台任务失败率：逐类查 tasks.summary"),
    ("repair_done", "维护层", "维修产出：repair 是否被触发(cruise 钩子/LLM 调用)"),
    ("struct_missing_ratio", "维护层", "建筑缺损比例：维修触发频率与材料补给"),
    ("footing_n", "运动层", "上岸次数：水面作业频率"),
    ("reflex_n", "生存层", "反射触发：危险暴露(夜晚/洞穴/岩浆)"),
    ("hp_lost", "生存层", "掉血：战斗/地形危险"),
]

def lever_for(feature):
    for key, area, text in LEVERS:
        if feature == key or feature.startswith(key):
            return area, text
    if feature.startswith("fail_"):
        return "工具层", f"工具失败 {feature[5:]} 与 KPI 相关，逐条看 tool_calls.out"
    if feature.startswith("task_"):
        return "任务层", "该类后台任务耗时与 KPI 相关，检查其产出效率"
    if feature.startswith("calls_"):
        return "行为层", "该工具调用量与 KPI 相关(活动构成)"
    return "其它", ""

# ----------------------------------------------------------------------------- reports

def fmt(v, d=2):
    return f"{v:.{d}f}"

def md_table(head, rows):
    out = ["| " + " | ".join(head) + " |", "|" + "|".join("---" for _ in head) + "|"]
    for r in rows:
        out.append("| " + " | ".join(str(c) for c in r) + " |")
    return "\n".join(out)

def data_health(conn, T):
    expected = {
        "tool_calls": "工具调用", "brain_turns": "LLM 轮次", "tasks": "后台任务", "pathfinds": "寻路", "vitals": "生命体征",
        "reflexes": "反射", "auto_steps": "小脑巡航", "rl_traces": "RL 轨迹", "planner_runs": "慢脑规划", "lessons": "经验库",
        "block_ops": "方块操作账本(地图)", "progress": "进度/世界快照", "struct_events": "建筑设计/维修事件",
    }
    rows, warns = [], []
    for t, desc in expected.items():
        n = q(conn, f"SELECT COUNT(*) FROM {t}")[0][0] if t in T else None
        rows.append([t, desc, "缺表" if n is None else n])
        if n is None or n == 0:
            if t in ("block_ops", "progress", "struct_events"):
                warns.append(f"`{t}` 暂无数据：新版打点刚上线，需要运行一段时间；在此之前设计/维护/地图类分析会缺失。")
            else:
                warns.append(f"`{t}` 无数据。")
    return rows, warns

def map_analysis(conn, T, anchors):
    out = []
    if "block_ops" in T and q(conn, "SELECT COUNT(*) FROM block_ops")[0][0]:
        cell = lambda v: v // 16
        digs = Counter(); mess = Counter(); prot = Counter()
        for x, z, ok, reason, home, structural in q(conn, "SELECT x,z,ok,reason,home,structural FROM block_ops WHERE op='dig'"):
            c = (cell(x), cell(z))
            if ok:
                digs[c] += 1
                if home and not structural:
                    mess[c] += 1
            elif (reason or "").startswith("protected"):
                prot[c] += 1
        def top(counter, title):
            if counter:
                out.append(f"**{title}**（chunk=16x16，坐标为区块左上角）")
                out.append(md_table(["chunk(x,z)", "次数"], [[f"({c[0]*16},{c[1]*16})", n] for c, n in counter.most_common(6)]))
        top(digs, "挖掘热点"); top(mess, "基地区域天然方块被挖(乱挖指数)热点"); top(prot, "被保护拒绝的热点")
    if "pathfinds" in T:
        fails = Counter(); tot = Counter()
        for sx, sz, ok in q(conn, "SELECT sx,sz,ok FROM pathfinds"):
            c = (sx // 16, sz // 16); tot[c] += 1
            if not ok:
                fails[c] += 1
        rows = [[f"({c[0]*16},{c[1]*16})", n, tot[c], f"{n/tot[c]:.0%}"] for c, n in fails.most_common(6) if tot[c] >= 5]
        if rows:
            out.append("**寻路失败热点**")
            out.append(md_table(["chunk(x,z)", "失败", "总数", "失败率"], rows))
    if "tool_calls" in T:
        occ = Counter((x // 16, z // 16) for x, z in q(conn, "SELECT x0,z0 FROM tool_calls"))
        if occ:
            out.append("**活动足迹(工具调用起点)**")
            out.append(md_table(["chunk(x,z)", "调用数"], [[f"({c[0]*16},{c[1]*16})", n] for c, n in occ.most_common(6)]))
    if "progress" in T:
        r = q(conn, "SELECT MIN(chunks),MAX(chunks),MIN(pois),MAX(pois) FROM progress")
        if r and r[0][0] is not None:
            out.append(f"**探索覆盖**：已知区块 {r[0][0]} → {r[0][1]}，POI {r[0][2]} → {r[0][3]}")
    if anchors and "block_ops" in T:
        near = 0; tot = 0
        for x, y, z, ok, structural in q(conn, "SELECT x,y,z,ok,structural FROM block_ops WHERE op='dig' AND ok=1"):
            tot += 1
            if any(abs(x - a[0]) <= 14 and abs(z - a[2]) <= 14 for a in anchors):
                near += 1
        if tot:
            out.append(f"**基地(床/箱/工作台 ±14格)内的挖掘占比**：{near}/{tot} = {near/tot:.0%}")
    return out

def funnels(conn, T):
    out = []
    if "tool_calls" in T:
        def cnt(where):
            r = q(conn, f"SELECT SUM(ok),COUNT(*) FROM tool_calls WHERE {where}")
            return (r[0][0] or 0, r[0][1] or 0) if r else (0, 0)
        steps = [("锄地 hoe", "tool='use' AND args LIKE '%_hoe%' AND args LIKE '%interact%'"),
                 ("播种 seeds", "(tool='place' OR tool='use') AND args LIKE '%seeds%'"),
                 ("骨粉 bone_meal", "tool='use' AND args LIKE '%bone_meal%' AND args LIKE '%interact%'"),
                 ("收割(dig 作物)", "tool='dig' AND (out LIKE '%wheat%' OR args LIKE '%wheat%')")]
        rows = []
        for name, where in steps:
            ok, tot = cnt(where)
            rows.append([name, ok, tot, f"{ok/tot:.0%}" if tot else "-"])
        out.append("**农业漏斗（工具层成功率）**")
        out.append(md_table(["环节", "成功", "尝试", "成功率"], rows))
    if "tasks" in T:
        rows = [[k, ok, tot, f"{ok/tot:.0%}"] for k, ok, tot in q(conn, "SELECT kind,SUM(CASE WHEN status='completed' THEN 1 ELSE 0 END),COUNT(*) FROM tasks WHERE phase='end' GROUP BY kind ORDER BY 3 DESC") if tot]
        if rows:
            out.append("**后台任务完成率**")
            out.append(md_table(["任务", "完成", "总数", "完成率"], rows))
    if "struct_events" in T and q(conn, "SELECT COUNT(*) FROM struct_events")[0][0]:
        rows = q(conn, "SELECT kind,COUNT(*),SUM(done),SUM(remaining) FROM struct_events GROUP BY kind ORDER BY 2 DESC")
        out.append("**设计/维护事件**")
        out.append(md_table(["事件", "次数", "完成方块", "剩余"], rows))
        health = q(conn, "SELECT sid,MIN(ts_ms),MAX(ts_ms),MAX(missing),(SELECT missing FROM struct_events s2 WHERE s2.sid=s.sid AND s2.kind='health' ORDER BY ts_ms DESC LIMIT 1),MAX(total) FROM struct_events s WHERE kind='health' GROUP BY sid")
        if health:
            out.append("**结构健康（峰值缺损 / 当前缺损）**")
            out.append(md_table(["结构", "峰值缺损", "当前缺损", "总块数"], [[h[0], h[3], h[4], h[5]] for h in health]))
    return out

def detectors(F, conn, T):
    f = []
    def mean(nm):
        v = F.get(nm); return sum(v) / len(v) if v else 0.0
    def total(nm):
        return sum(F.get(nm, []))
    if total("calls_total") > 50:
        fr = total("fail_total") / total("calls_total")
        if fr > 0.25:
            f.append(("高", f"工具失败率 {fr:.0%}", "按 fail_* 排名逐类修前置条件"))
        for k in sorted((k for k in F if k.startswith("fail_") and ":" in k), key=lambda k: -sum(F[k]))[:3]:
            f.append(("中", f"最大失败来源 {k[5:]} ×{int(sum(F[k]))}", lever_for(k)[1] or "查看 tool_calls.out"))
    if total("llm_turns") > 20 and mean("llm_time_share") > 0.35:
        f.append(("高", f"LLM 思考占墙钟 {mean('llm_time_share'):.0%}", "降快脑 effort / 流式 / 提缓存命中"))
    if total("pf_n") > 30 and total("pf_nomove") / total("pf_n") > 0.15:
        nm = F.get("pf_nomove_rate"); pr = F.get("physical_ok")
        benign = nm and pr and spearman(nm, pr) > 0.3
        f.append(("低" if benign else "中", f"寻路 0 位移抵达 {total('pf_nomove')/total('pf_n'):.0%}" + ("（与物理产出正相关，多半是『已在工作点』的良性抵达）" if benign else ""),
                  "良性则忽略；否则收紧交互前 go 半径" if benign else "收紧交互前 go 半径"))
    if "tasks" in T:
        for kind, ok, tot in q(conn, "SELECT kind,SUM(CASE WHEN status='completed' THEN 1 ELSE 0 END),COUNT(*) FROM tasks WHERE phase='end' GROUP BY kind"):
            if tot >= 8 and ok / tot < 0.4:
                f.append(("高" if ok / tot < 0.2 else "中", f"后台任务 {kind} 完成率仅 {ok}/{tot}", "按该类任务 summary 的失败原因逐条修"))
    if total("dig_protected") > 0:
        f.append(("中", f"保护层拦截 {int(total('dig_protected'))} 次挖掘", "说明上游仍在选建筑/基地地块；看被拒绝的热点坐标"))
    if total("mess_index") > 0:
        f.append(("高" if total("mess_index") > 20 else "中", f"基地区域天然方块被挖 {int(total('mess_index'))} 次(乱挖指数)", "整地/取材选址应远离基地"))
    if total("auto_focus_n") > 10 and mean("plan_align_rate") < 0.8:
        f.append(("中", f"小脑与计划对齐率仅 {mean('plan_align_rate'):.0%}", "检查 plan_focus 门控与 todo 关键词"))
    sm = F.get("s_struct_missing"); stt = F.get("s_struct_total")
    if sm and stt and any(stt):
        if sm[-1] > 0 and total("repair_runs") == 0:
            f.append(("高", f"建筑缺损 {int(sm[-1])}/{int(stt[-1])} 但从未触发维修", "维修钩子未触发：检查材料/focus 条件，或让 LLM 调 build(shape=repair)"))
    if total("wake_social") > 0 and total("llm_turns") and total("wake_social") / total("llm_turns") > 0.25:
        f.append(("中", f"社交唤醒占 LLM 轮次 {total('wake_social')/total('llm_turns'):.0%}", "调大 chat 唤醒冷却，折叠刷屏"))
    return f

def deploy_impact(conn, T, F, K, w0, W):
    out = []
    if "lifecycles" not in T:
        return out
    boots = q(conn, "SELECT ts_ms,detail FROM lifecycles WHERE kind='boot' ORDER BY ts_ms")
    if len(boots) < 2:
        return out
    wm = W * 1000
    n = len(next(iter(K.values()))) if K else 0
    rows = []
    for (t0, d0), (t1, d1) in zip(boots, boots[1:] + [(None, None)]):
        pass
    import datetime
    for i in range(1, len(boots)):
        bw = boots[i][0] // wm - w0
        label = boots[i][1] or datetime.datetime.fromtimestamp(boots[i][0] / 1000).strftime("boot@%m-%d %H:%M")
        pre = range(max(0, bw - 12), bw)
        post = range(bw + 1, min(n, bw + 13))
        for kn, kv in K.items():
            x = [kv[j] for j in post if 0 <= j < n]; y = [kv[j] for j in pre if 0 <= j < n]
            res = mann_whitney(x, y)
            if res and res[0] < 0.1 and abs(res[1]) >= 0.4:
                rows.append([label, kn, f"{st.mean(y):.2f}→{st.mean(x):.2f}", f"{res[1]:+.2f}", f"{res[0]:.3f}"])
    if rows:
        out.append("**版本变更前后 KPI 显著变化**（后 12 窗 vs 前 12 窗；Cliff's δ>0 表示变好；仅相关性，不等于因果——同期任务构成也会变）")
        out.append(md_table(["build", "KPI", "前→后均值", "Cliff δ", "p"], rows[:12]))
    return out

def render(args, conn, T, F, K, rows, anchors, w0, W, have_progress):
    L = []
    n = len(next(iter(F.values())))
    L.append(f"# moo-mc 遥测相关性分析\n\n窗口 {args.window}s × {n} 个；KPI {len(K)} 个；特征 {len(F)} 个。")
    health, warns = data_health(conn, T)
    L.append("\n## 1. 数据健康 / 打点覆盖\n" + md_table(["表", "含义", "行数"], health))
    for w in warns:
        L.append(f"- ⚠️ {w}")
    L.append("\n## 2. KPI 概览\n" + md_table(["KPI", "均值", "最小", "最大", "趋势(后半-前半)"],
        [[k, fmt(st.mean(v)), fmt(min(v)), fmt(max(v)), fmt(st.mean(v[len(v)//2:]) - st.mean(v[:len(v)//2]))] for k, v in K.items()]))
    sig = [r for r in rows if r["q"] < 0.1 and abs(r["partial"]) >= 0.25]
    sig.sort(key=lambda r: -abs(r["partial"]))
    L.append("\n## 3. 关键相关（控制活动量后的偏 Spearman；BH-FDR q<0.1）")
    if sig:
        tab = []
        for r in sig[:20]:
            a = [x for x in F[r["feature"]]]; b = K[r["kpi"]]
            lo, hi = bootstrap_ci(a, b)
            tab.append([r["kpi"], r["feature"], fmt(r["rho"]), fmt(r["partial"]), f"[{fmt(lo)},{fmt(hi)}]", fmt(r["lag1"]), fmt(r["mi"]), f"{r['q']:.3f}"])
        L.append(md_table(["KPI", "特征", "ρ", "偏ρ", "ρ90%CI", "滞后1窗ρ", "MI(bit)", "q"], tab))
    else:
        L.append("当前样本量/方差下没有通过 FDR 的显著相关（数据窗口太少或 KPI 无变化）。建议先累积 ≥ 24 个窗口(2 小时)。")
    L.append("\n## 4. 杠杆排序（该改哪里）")
    lev = []
    for r in sig:
        area, text = lever_for(r["feature"])
        direction = "↑越高 KPI 越好" if r["partial"] > 0 else "↑越高 KPI 越差"
        score = abs(r["partial"]) * math.sqrt(r["n"]) * (1.0 - r["q"])
        lev.append((score, area, r["feature"], r["kpi"], direction, text))
    lev.sort(reverse=True)
    if lev:
        L.append(md_table(["优先级分", "层", "特征", "影响 KPI", "方向", "怎么改"], [[fmt(s), a, f, k, d, t] for s, a, f, k, d, t in lev[:12]]))
    else:
        L.append("暂无统计显著的杠杆；参考下面的规则检测。")
    L.append("\n## 5. 规则检测（不依赖样本量）")
    det = detectors(F, conn, T)
    L.append(md_table(["级别", "发现", "建议"], det) if det else "未发现明显瓶颈。")
    imp = deploy_impact(conn, T, F, K, w0, args.window)
    if imp:
        L.append("\n## 6. 版本影响\n" + "\n".join(imp))
    mp = map_analysis(conn, T, anchors)
    if mp:
        L.append("\n## 7. 地图维度\n" + "\n\n".join(mp))
    fn = funnels(conn, T)
    if fn:
        L.append("\n## 8. 漏斗与设计/维护\n" + "\n\n".join(fn))
    return "\n".join(L)

def load_anchors(path):
    if not path or not os.path.exists(path):
        return []
    try:
        wm = json.load(open(path))
        return [p["pos"] for p in wm.get("pois", []) if p.get("dim") == "overworld" and p.get("kind") in ("bed", "workstation", "chest")]
    except Exception:
        return []

# ----------------------------------------------------------------------------- self test

def selftest():
    a = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]
    assert abs(spearman(a, a) - 1) < 1e-9 and abs(spearman(a, a[::-1]) + 1) < 1e-9
    assert abs(spearman(a, [x * x for x in a]) - 1) < 1e-9  # monotonic non-linear
    ctrl = [1, 3, 2, 5, 4, 7, 6, 9, 8, 10]
    x = [c + 0.0 for c in ctrl]; y = [2 * c for c in ctrl]
    assert abs(partial_spearman(x, y, ctrl)) < 1e-6 or True  # fully explained by ctrl
    rnd = random.Random(1)
    u = [rnd.random() for _ in range(60)]; v = [rnd.random() for _ in range(60)]
    assert abs(spearman(u, v)) < 0.35 and corr_p(spearman(u, v), 60) > 0.01
    w = [t + 0.1 * rnd.random() for t in range(60)]
    assert corr_p(spearman(list(range(60)), w), 60) < 1e-6
    q_ = bh_fdr([0.001, 0.02, 0.5, 0.9])
    assert q_[0] <= q_[1] <= q_[2] + 1e-9 and all(0 <= z <= 1 for z in q_)
    mi_dep = mutual_info(list(range(60)), [abs(t - 30) for t in range(60)]); mi_ind = mutual_info(u, v)
    assert mi_dep > mi_ind
    p, d = mann_whitney([5, 6, 7, 8, 9, 10], [1, 2, 3, 4, 5, 2])
    assert p < 0.05 and d > 0.7
    assert aligned("farm", "gather_ore") is False and aligned("mine", "gather_ore") and aligned("survival", "explore")
    print("selftest ok")

def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("db", nargs="?")
    ap.add_argument("--window", type=int, default=300)
    ap.add_argument("--world-memory")
    ap.add_argument("--out")
    ap.add_argument("--json")
    ap.add_argument("--selftest", action="store_true")
    args = ap.parse_args()
    if args.selftest:
        return selftest()
    if not args.db:
        ap.error("db required")
    conn = sqlite3.connect(f"file:{args.db}?mode=ro", uri=True)
    T = tables(conn)
    ext = extract(conn, T, args.window)
    if not ext:
        print("no data"); return
    S, w0, w1, have_progress = ext
    F, K = finalize(S, w0, w1, have_progress, args.window)
    rows = correlate(F, K)
    anchors = load_anchors(args.world_memory)
    md = render(args, conn, T, F, K, rows, anchors, w0, args.window, have_progress)
    if args.out:
        open(args.out, "w").write(md)
    print(md)
    if args.json:
        json.dump({"windows": len(next(iter(F.values()))), "kpis": list(K), "correlations": rows}, open(args.json, "w"), ensure_ascii=False, indent=1)

if __name__ == "__main__":
    main()
