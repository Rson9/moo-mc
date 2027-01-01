#!/usr/bin/env python3
"""
High-speed Zig-Simulated PyTorch Trainer for moo-mc Survival Neural Networks:
  1) GoalNet (32 -> 64 -> 64 -> 12): Vectorized PPO over 2.4M+ Zig-simulated MC survival steps
  2) InvNet  (20 -> 48 -> 32 -> 1):  Contextual marginal inventory utility regression (200K samples)

Exports compact MOOW v1 binary weights (`policy_weights.bin`, ~40KB) directly loadable by Go
`agent/internal/tools/nn_policy.go` with zero CGO/Python dependencies.

Works seamlessly on BOTH Google Colab GPU (`colab run --gpu T4`) and local macOS/Linux.
"""

import bisect
import ctypes
import json
import math
import os
import platform
import re
import sqlite3
import struct
import sys
import time
import numpy as np
from collections import Counter
import torch
import torch.nn as nn
import torch.nn.functional as F

OBS_DIM = 36
NUM_ACTIONS = 16
INV_FEAT_DIM = 20

ACTION_NAMES = [
    "eat", "escape_surface", "craft_tool", "smelt_iron",
    "stash", "drop_clutter", "pickup_drop", "hunt",
    "farm", "gather_wood", "gather_ore", "explore",
    "repair_structure", "bridge_gap", "build_stairs", "expedition_advance",
]


class EnvState(ctypes.Structure):
    _fields_ = [
        ("rng", ctypes.c_uint64),
        ("step", ctypes.c_int32),
        ("dim", ctypes.c_int32),
        ("y", ctypes.c_float),
        ("underground", ctypes.c_int32),
        ("hp", ctypes.c_float),
        ("food", ctypes.c_float),
        ("saturation", ctypes.c_float),
        ("is_night", ctypes.c_int32),
        ("wearing_gold", ctypes.c_int32),
        ("has_gold_in_inv", ctypes.c_int32),
        ("pick_tier", ctypes.c_int32),
        ("pick_dur", ctypes.c_float),
        ("axe_tier", ctypes.c_int32),
        ("used_slots", ctypes.c_int32),
        ("lowest_slot_weight", ctypes.c_float),
        ("food_count", ctypes.c_int32),
        ("wood_count", ctypes.c_int32),
        ("cobble_stacks", ctypes.c_int32),
        ("raw_iron", ctypes.c_int32),
        ("iron_ingot", ctypes.c_int32),
        ("coal", ctypes.c_int32),
        ("diamonds", ctypes.c_int32),
        ("has_table", ctypes.c_int32),
        ("has_furnace", ctypes.c_int32),
        ("near_chest", ctypes.c_int32),
        ("near_drop", ctypes.c_int32),
        ("near_animal", ctypes.c_int32),
        ("near_crop", ctypes.c_int32),
        ("near_ore", ctypes.c_int32),
        ("near_wood", ctypes.c_int32),
        ("hostile_dist", ctypes.c_float),
        ("focus", ctypes.c_int32),
        ("struct_missing", ctypes.c_float),
        ("has_chasm_gap", ctypes.c_int32),
        ("elev_delta", ctypes.c_float),
        ("expedition_active", ctypes.c_int32),
    ]


def load_zig_sim():
    script_dir = os.path.dirname(os.path.abspath(__file__)) if "__file__" in globals() else os.getcwd()
    candidates = []
    if platform.system() == "Darwin":
        candidates.append(os.path.join(script_dir, "libmc_sim_local.dylib"))
    candidates.extend([
        os.path.join(script_dir, "libmc_sim_linux_x86_64.so"),
        "/content/libmc_sim_linux_x86_64.so",
        "./libmc_sim_linux_x86_64.so",
    ])
    lib_path = None
    for c in candidates:
        if os.path.exists(c):
            lib_path = c
            break
    if not lib_path:
        raise FileNotFoundError(f"Could not find Zig simulator library in {candidates}")

    lib = ctypes.CDLL(lib_path)
    lib.simResetBatch.argtypes = [
        ctypes.POINTER(EnvState), ctypes.POINTER(ctypes.c_float),
        ctypes.c_uint32, ctypes.c_uint64,
    ]
    lib.simStepBatch.argtypes = [
        ctypes.POINTER(EnvState), ctypes.POINTER(ctypes.c_int32),
        ctypes.POINTER(ctypes.c_float), ctypes.POINTER(ctypes.c_float),
        ctypes.POINTER(ctypes.c_uint8), ctypes.c_uint32,
    ]
    lib.simSampleInvBatch.argtypes = [
        ctypes.POINTER(ctypes.c_float), ctypes.POINTER(ctypes.c_float),
        ctypes.c_uint32, ctypes.c_uint64,
    ]
    lib.zigMlpLayerRelu.argtypes = [
        ctypes.POINTER(ctypes.c_float), ctypes.POINTER(ctypes.c_float),
        ctypes.POINTER(ctypes.c_float), ctypes.POINTER(ctypes.c_float),
        ctypes.c_uint32, ctypes.c_uint32, ctypes.c_uint32,
    ]
    print(f"[zig-sim] Loaded native Zig library: {lib_path}")
    return lib


class ActorCriticGoalNet(nn.Module):
    def __init__(self):
        super().__init__()
        self.policy = nn.Sequential(
            nn.Linear(OBS_DIM, 64),
            nn.ReLU(),
            nn.Linear(64, 64),
            nn.ReLU(),
            nn.Linear(64, NUM_ACTIONS),
        )
        self.value = nn.Sequential(
            nn.Linear(OBS_DIM, 64),
            nn.ReLU(),
            nn.Linear(64, 64),
            nn.ReLU(),
            nn.Linear(64, 1),
        )

    def forward(self, x):
        return self.policy(x), self.value(x).squeeze(-1)


class InvValueNet(nn.Module):
    def __init__(self):
        super().__init__()
        self.net = nn.Sequential(
            nn.Linear(INV_FEAT_DIM, 48),
            nn.ReLU(),
            nn.Linear(48, 32),
            nn.ReLU(),
            nn.Linear(32, 1),
        )

    def forward(self, x):
        return self.net(x).squeeze(-1)


def train_goal_policy_ppo(lib, device, num_envs=512, rollout_len=32, updates=320):
    print(f"\n[PPO] Training GoalNet on {device} ({num_envs} parallel Zig envs x {rollout_len} steps x {updates} updates = {num_envs*rollout_len*updates:,} steps)")
    model = ActorCriticGoalNet().to(device)
    opt = torch.optim.Adam(model.parameters(), lr=3e-3)

    envs = (EnvState * num_envs)()
    obs_np = np.zeros((num_envs, OBS_DIM), dtype=np.float32)
    rew_np = np.zeros(num_envs, dtype=np.float32)
    done_np = np.zeros(num_envs, dtype=np.uint8)
    act_np = np.zeros(num_envs, dtype=np.int32)

    lib.simResetBatch(envs, obs_np.ctypes.data_as(ctypes.POINTER(ctypes.c_float)), num_envs, 42)
    t0 = time.time()

    gamma = 0.95
    gae_lambda = 0.92
    clip_eps = 0.2

    for upd in range(1, updates + 1):
        obs_buf = np.zeros((rollout_len, num_envs, OBS_DIM), dtype=np.float32)
        act_buf = np.zeros((rollout_len, num_envs), dtype=np.int64)
        logp_buf = np.zeros((rollout_len, num_envs), dtype=np.float32)
        rew_buf = np.zeros((rollout_len, num_envs), dtype=np.float32)
        done_buf = np.zeros((rollout_len, num_envs), dtype=np.float32)
        val_buf = np.zeros((rollout_len, num_envs), dtype=np.float32)

        with torch.no_grad():
            for t in range(rollout_len):
                obs_buf[t] = obs_np
                x = torch.from_numpy(obs_np).to(device)
                logits, val = model(x)
                dist = torch.distributions.Categorical(logits=logits)
                act = dist.sample()
                logp = dist.log_prob(act)

                act_np[:] = act.cpu().numpy().astype(np.int32)
                act_buf[t] = act_np
                logp_buf[t] = logp.cpu().numpy()
                val_buf[t] = val.cpu().numpy()

                lib.simStepBatch(
                    envs,
                    act_np.ctypes.data_as(ctypes.POINTER(ctypes.c_int32)),
                    obs_np.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
                    rew_np.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
                    done_np.ctypes.data_as(ctypes.POINTER(ctypes.c_uint8)),
                    num_envs,
                )
                rew_buf[t] = rew_np
                done_buf[t] = done_np.astype(np.float32)

            _, next_val = model(torch.from_numpy(obs_np).to(device))
            next_val_np = next_val.cpu().numpy()

        # Compute GAE advantages
        adv_buf = np.zeros_like(rew_buf)
        last_gae = np.zeros(num_envs, dtype=np.float32)
        for t in reversed(range(rollout_len)):
            non_term = 1.0 - done_buf[t]
            nv = next_val_np if t == rollout_len - 1 else val_buf[t + 1]
            delta = rew_buf[t] + gamma * nv * non_term - val_buf[t]
            last_gae = delta + gamma * gae_lambda * non_term * last_gae
            adv_buf[t] = last_gae
        ret_buf = adv_buf + val_buf

        b_obs = torch.from_numpy(obs_buf.reshape(-1, OBS_DIM)).to(device)
        b_act = torch.from_numpy(act_buf.reshape(-1)).to(device)
        b_logp = torch.from_numpy(logp_buf.reshape(-1)).to(device)
        b_adv = torch.from_numpy(adv_buf.reshape(-1)).to(device)
        b_ret = torch.from_numpy(ret_buf.reshape(-1)).to(device)
        b_adv = (b_adv - b_adv.mean()) / (b_adv.std() + 1e-8)

        batch_size = b_obs.shape[0]
        mb_size = 1024
        for _ in range(4):
            perm = torch.randperm(batch_size, device=device)
            for start in range(0, batch_size, mb_size):
                idx = perm[start:start + mb_size]
                logits, val = model(b_obs[idx])
                dist = torch.distributions.Categorical(logits=logits)
                new_logp = dist.log_prob(b_act[idx])
                ent = dist.entropy().mean()
                ratio = torch.exp(new_logp - b_logp[idx])
                s1 = ratio * b_adv[idx]
                s2 = torch.clamp(ratio, 1.0 - clip_eps, 1.0 + clip_eps) * b_adv[idx]
                pi_loss = -torch.min(s1, s2).mean()
                v_loss = F.mse_loss(val, b_ret[idx])
                loss = pi_loss + 0.5 * v_loss - 0.015 * ent
                opt.zero_grad()
                loss.backward()
                nn.utils.clip_grad_norm_(model.parameters(), 0.5)
                opt.step()

        if upd % 50 == 0 or upd == 1 or upd == updates:
            sps = (upd * num_envs * rollout_len) / max(1e-3, time.time() - t0)
            print(f"  upd {upd:3d}/{updates} | mean_step_rew={rew_buf.mean():+.3f} | {sps:,.0f} steps/s")

    return model.policy.cpu().eval()


def train_inv_value_net(lib, device, n_samples=500_000, epochs=30):
    print(f"\n[InvNet] Training Contextual Inventory Value Net on {device} ({n_samples:,} Zig samples)")
    feats = np.zeros((n_samples, INV_FEAT_DIM), dtype=np.float32)
    targets = np.zeros(n_samples, dtype=np.float32)
    lib.simSampleInvBatch(
        feats.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
        targets.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
        n_samples,
        1337,
    )

    split = int(n_samples * 0.9)
    x_tr = torch.from_numpy(feats[:split]).to(device)
    y_tr = torch.from_numpy(targets[:split]).to(device)
    x_va = torch.from_numpy(feats[split:]).to(device)
    y_va = torch.from_numpy(targets[split:]).to(device)

    model = InvValueNet().to(device)
    opt = torch.optim.Adam(model.parameters(), lr=4e-3)
    bs = 1024
    for ep in range(1, epochs + 1):
        perm = torch.randperm(split, device=device)
        for s in range(0, split, bs):
            idx = perm[s:s + bs]
            pred = torch.sigmoid(model(x_tr[idx]))
            loss = F.mse_loss(pred, y_tr[idx])
            opt.zero_grad()
            loss.backward()
            opt.step()
        if ep % 5 == 0 or ep == epochs:
            with torch.no_grad():
                vp = torch.sigmoid(model(x_va))
                mae = (vp - y_va).abs().mean().item()
            print(f"  epoch {ep:2d}/{epochs} | val_MAE={mae:.4f} (weight scale ±{mae*100:.2f}/100)")

    return model.net.cpu().eval()


def write_sequential_bin(f, seq):
    linears = [m for m in seq if isinstance(m, nn.Linear)]
    f.write(struct.pack("<I", len(linears)))
    for m in linears:
        w = m.weight.detach().cpu().numpy().astype(np.float32)  # [out_dim, in_dim]
        b = m.bias.detach().cpu().numpy().astype(np.float32)    # [out_dim]
        out_dim, in_dim = w.shape
        f.write(struct.pack("<II", in_dim, out_dim))
        f.write(w.tobytes(order="C"))
        f.write(b.tobytes(order="C"))


def export_moow_weights(goal_seq, inv_seq, out_path):
    os.makedirs(os.path.dirname(os.path.abspath(out_path)), exist_ok=True)
    with open(out_path, "wb") as f:
        f.write(b"MOOW")
        f.write(struct.pack("<I", 2))
        write_sequential_bin(f, goal_seq)
        write_sequential_bin(f, inv_seq)
    sz = os.path.getsize(out_path)
    print(f"\n[export] Wrote {out_path} ({sz:,} bytes / {sz/1024:.1f} KB)")


def export_policy_meta(out_path, stats, sim_reward=0.0, sim_deaths=0):
    """Write policy_meta.json beside weights. Runtime only trusts Enabled=true models."""
    coverage = stats.get("action_coverage", {}) or {}
    min_cov = min(coverage.values()) if coverage else 0
    strong_actions = sum(1 for v in coverage.values() if v >= 10)
    real_n = int(stats.get("real_transitions", 0))
    val_n = int(stats.get("val_transitions", 0))
    val_top1 = float(stats.get("val_pos_top1", 0.0))
    reasons = []
    if real_n < 3000:
        reasons.append(f"real_transitions={real_n}<3000")
    if val_n < 400:
        reasons.append(f"val_transitions={val_n}<400")
    if val_top1 < 0.55:
        reasons.append(f"val_pos_top1={val_top1:.3f}<0.55")
    if min_cov < 3:
        reasons.append(f"min_action_coverage={min_cov}<3")
    if strong_actions < 13:
        reasons.append(f"strong_action_coverage={strong_actions}/16<13")
    if sim_reward < 1.05:
        reasons.append(f"sim_reward={sim_reward:.3f}<1.05")
    enabled = len(reasons) == 0
    meta = {
        "enabled": enabled,
        "obs_schema_ver": 2,
        "action_count": NUM_ACTIONS,
        "policy_ver": "moow-v2",
        "trained_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "real_transitions": real_n,
        "val_transitions": val_n,
        "val_pos_top1": round(val_top1, 4),
        "val_mean_pos_prob": round(float(stats.get("val_mean_pos_prob", 0.0)), 4),
        "sim_reward": round(float(sim_reward), 4),
        "sim_deaths": int(sim_deaths),
        "action_coverage": coverage,
        "strong_actions_ge_10": strong_actions,
        "gate_reason": "validated" if enabled else "; ".join(reasons),
    }
    meta_path = os.path.join(os.path.dirname(os.path.abspath(out_path)), "policy_meta.json")
    with open(meta_path, "w", encoding="utf-8") as f:
        json.dump(meta, f, ensure_ascii=False, indent=2)
    print(f"[export] Wrote {meta_path}: enabled={enabled} ({meta['gate_reason']})")
    return meta


def verify_key_scenarios(lib, goal_seq, inv_seq):
    print("\n[verify] Sanity-checking trained policies on critical Minecraft scenarios:")
    # Scenario 1: InvNet marginal cobblestone curve (Overworld vs Nether bridging)
    def score_inv(cat_idx, stack_rank, in_nether=0, bridging=0, wearing_gold=0):
        x = np.zeros(INV_FEAT_DIM, dtype=np.float32)
        x[cat_idx] = 1.0
        x[12] = stack_rank / 4.0
        x[14] = 1.0
        x[15] = 1.0
        x[16] = float(in_nether)
        x[17] = float(bridging)
        x[18] = 34.0 / 36.0
        x[19] = float(wearing_gold)
        with torch.no_grad():
            return torch.sigmoid(inv_seq(torch.from_numpy(x))).item() * 100.0

    c1 = score_inv(8, 0, 0, 0)
    c2 = score_inv(8, 1, 0, 0)
    c3 = score_inv(8, 2, 0, 0)
    c2_nether = score_inv(8, 1, 1, 1)
    gold_nether = score_inv(3, 0, 1, 0, wearing_gold=0)
    gold_ow = score_inv(3, 0, 0, 0, wearing_gold=0)
    print(f"  Cobblestone Overworld: stack1={c1:.1f}, stack2={c2:.1f}, stack3={c3:.1f}")
    print(f"  Cobblestone Nether/Bridge stack2={c2_nether:.1f}")
    print(f"  Gold Armor: Overworld={gold_ow:.1f}, Nether(no gold worn)={gold_nether:.1f}")

    # Verify Zig SIMD MLP forward pass matches PyTorch to <1e-5
    x_test = np.random.randn(OBS_DIM).astype(np.float32)
    with torch.no_grad():
        pt_out = goal_seq(torch.from_numpy(x_test)).numpy()
    cur = x_test.copy()
    linears = [m for m in goal_seq if isinstance(m, nn.Linear)]
    for li, m in enumerate(linears):
        w = np.ascontiguousarray(m.weight.detach().numpy().astype(np.float32))
        b = np.ascontiguousarray(m.bias.detach().numpy().astype(np.float32))
        nxt = np.zeros(w.shape[0], dtype=np.float32)
        lib.zigMlpLayerRelu(
            cur.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
            w.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
            b.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
            nxt.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
            w.shape[1], w.shape[0], 0 if li == len(linears) - 1 else 1,
        )
        cur = nxt
    max_err = float(np.max(np.abs(cur - pt_out)))
    print(f"  Zig SIMD MLP vs PyTorch max_abs_diff = {max_err:.2e}")
    assert max_err < 1e-4, f"Zig parity mismatch: {max_err}"


OBS_SCHEMA_VER = 4
ACTION_EXEC_VER = 3
# Commit d336e8e3 fixed self-planted crop harvesting in structure_guard.go; mask earlier false farm failures.
CLEAN_FARM_TS_MS = 1798691006000
COORD_RE = re.compile(r"\[\s*(-?\d+)\s*,\s*(-?\d+)\s*,\s*(-?\d+)\s*\]")
EXPEDITION_KW = ("末地", "鞘翅", "潜影", "折跃门", "外岛", "下界", "堡垒", "烈焰", "要塞", "end_city", "elytra", "shulker", "fortress")


def _clamp(v, lo, hi):
    return lo if v < lo else (hi if v > hi else v)


def _log_norm(cnt, scale):
    if cnt <= 0:
        return 0.0
    return _clamp(math.log(float(cnt) + 1.0) / scale, 0.0, 1.0)


def _parse_todo_elev_delta(todo_text, cur_y):
    if not todo_text:
        return None
    m = COORD_RE.search(todo_text)
    if not m:
        return None
    ty = int(m.group(2))
    return _clamp((ty - cur_y) / 24.0, -1.0, 1.0)


def _is_expedition_context(dim, focus, todo_text):
    if dim in ("the_end", "the_nether"):
        return True
    if focus in ("expedition", "bridge", "climb"):
        return True
    if todo_text:
        low = todo_text.lower()
        return any(k in low for k in EXPEDITION_KW)
    return False


def _obs_from_progress_row(p_row, elev_delta=0.0, has_chasm=False):
    """Reconstructs a 36-dim observation vector from a `progress` telemetry snapshot."""
    (_, build, dim, x, y, z, hp, food, inv_used, inv_val, pick_tier,
     edible, focus, todo, farmland, crops_mature, struct_total, struct_missing,
     hostile_dist, underground, is_night) = p_row
    vec = np.zeros(OBS_DIM, dtype=np.float32)
    vec[0] = _clamp(float(hp or 20.0) / 20.0, 0.0, 1.0)
    vec[1] = _clamp(float(food or 20.0) / 20.0, 0.0, 1.0)
    vec[2] = _clamp(float(food or 20.0) * 0.35 / 20.0, 0.0, 1.0)
    if dim in ("", "overworld"):
        vec[3] = 1.0
    elif dim == "the_nether":
        vec[4] = 1.0
    else:
        vec[5] = 1.0
    vec[6] = _clamp((float(y or 64.0) + 64.0) / 384.0, 0.0, 1.0)
    vec[7] = 1.0 if underground else 0.0
    vec[8] = 1.0 if is_night else 0.0
    vec[10] = _clamp(float(pick_tier or 0) / 4.0, 0.0, 1.0)
    vec[11] = 0.85 if (pick_tier or 0) > 0 else 0.0
    vec[12] = _clamp(float(pick_tier or 0) / 4.0, 0.0, 1.0)
    vec[13] = _clamp(float(inv_used or 18) / 36.0, 0.0, 1.0)
    vec[14] = 0.25 if (inv_used or 0) >= 30 else 0.55
    vec[15] = _log_norm(int(edible or 0), 4.2)
    vec[16] = 0.55
    vec[17] = 0.35
    vec[22] = 1.0
    vec[27] = 1.0 if (crops_mature or 0) > 0 else 0.0
    vec[30] = _clamp(float(hostile_dist if hostile_dist is not None else 40.0) / 40.0, 0.0, 1.0)
    vec[31] = 1.0 if (pick_tier or 0) == 0 else 0.0
    if (struct_total or 0) > 0:
        vec[32] = _clamp(float(struct_missing or 0) / float(max(8, int(struct_total))), 0.0, 1.0)
    vec[33] = 1.0 if has_chasm else 0.0
    td_elev = _parse_todo_elev_delta(todo or "", float(y or 64.0))
    if abs(elev_delta) < 1e-4 and td_elev is not None:
        elev_delta = td_elev
    vec[34] = _clamp(0.5 + 0.5 * _clamp(elev_delta, -1.0, 1.0), 0.0, 1.0)
    vec[35] = 1.0 if _is_expedition_context(dim or "overworld", focus or "", todo or "") else 0.0
    return vec


def load_real_traces_sqlite(db_path, world_id="", since_ms=0, until_ms=0):
    """Multi-table real telemetry loader for MOOW v2 (36-dim, 16-action), scoped to one world/time window:
      1) Native v4 (144B) rl_traces + v3 (128B) rl_traces backfilled to 36-dim via `progress` & `pathfinds`
      2) Mined real transitions for new v2 actions (`repair_structure`, `bridge_gap`, `expedition_advance`,
         and steep-elevation negative margins) from `struct_events`, `tasks`, `tool_calls`, and `pathfinds`
      3) Layer-3 build-epoch off-policy filtering (masks pre-d336e8e3 crop-guard false farm failures).
      `world_id` / `since_ms` / `until_ms` prevent cross-world or stale-policy contamination."""
    if not db_path or not os.path.exists(db_path):
        return None
    action_to_idx = {name: i for i, name in enumerate(ACTION_NAMES)}
    conn = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
    try:
        if world_id and (since_ms <= 0 or until_ms <= 0):
            wrow = conn.execute("SELECT first_ts_ms, last_ts_ms FROM worlds WHERE id = ?", (world_id,)).fetchone()
            if wrow:
                if since_ms <= 0 and wrow[0]:
                    since_ms = int(wrow[0])
                if until_ms <= 0 and wrow[1]:
                    until_ms = int(wrow[1]) + 60_000
            elif since_ms <= 0:
                r = conn.execute("SELECT MIN(ts_ms) FROM rl_traces WHERE world_id = ?", (world_id,)).fetchone()
                if r and r[0]:
                    since_ms = int(r[0])
        if until_ms <= 0:
            until_ms = 10**15
        ts_where = "ts_ms >= ? AND ts_ms <= ?"
        prog_q = f"""SELECT ts_ms, build, dim, x, y, z, hp, food, inv_used, inv_value, pick_tier,
                   edible, focus, todo, farmland, crops_mature, struct_total, struct_missing,
                   hostile_dist, underground, is_night
            FROM progress WHERE {ts_where}"""
        prog_args = [since_ms, until_ms]
        if world_id:
            prog_q += " AND world_id = ?"
            prog_args.append(world_id)
        prog_q += " ORDER BY ts_ms ASC"
        prog_rows = conn.execute(prog_q, prog_args).fetchall()
        pf_rows = conn.execute(
            f"""SELECT ts_ms, dim, sy, gy, ok, reason, blocks_placed
            FROM pathfinds WHERE {ts_where} ORDER BY ts_ms ASC""",
            (since_ms, until_ms),
        ).fetchall()
        smelt_rows = conn.execute(
            f"""SELECT ts_ms, dim, args, ok, reason FROM tool_calls
                WHERE tool='use' AND ok=1 AND (args LIKE '%"action": "smelt"%' OR args LIKE '%"action":"smelt"%')
                  AND {ts_where} ORDER BY ts_ms ASC""",
            (since_ms, until_ms),
        ).fetchall()
        escape_pf_rows = conn.execute(
            f"""SELECT ts_ms, dim, sx, sy, sz, gx, gy, gz, ok, arrived FROM pathfinds
                WHERE ok=1 AND arrived=1 AND sy < 58 AND gy >= 58 AND {ts_where} ORDER BY ts_ms ASC""",
            (since_ms, until_ms),
        ).fetchall()
        bridge_pf_rows = conn.execute(
            f"""SELECT ts_ms, dim, sx, sy, sz, gx, gy, gz, dist, blocks_placed FROM pathfinds
                WHERE ok=1 AND arrived=1 AND blocks_placed >= 2 AND abs(sy-gy) <= 2 AND dist >= 2 AND {ts_where}
                ORDER BY ts_ms ASC""",
            (since_ms, until_ms),
        ).fetchall()
        rl_cols = {row[1] for row in conn.execute("PRAGMA table_info(rl_traces)").fetchall()}
        def opt_col(c, default_sql):
            return c if c in rl_cols else default_sql
        rl_q = f"""SELECT ts_ms, dim, obs_blob, action, reward, source, delta_inv_val, delta_y, delta_hp,
                   ok, valid_mask, obs_schema_ver,
                   {opt_col('chosen_by', "'goap'")},
                   {opt_col('delta_food', '0')}, {opt_col('delta_sat', '0')},
                   {opt_col('delta_slots', '0')}, {opt_col('meta_json', "''")}
            FROM rl_traces
            WHERE obs_schema_ver IN (3, 4)
              AND length(obs_blob) IN (128, 144)
              AND {ts_where}"""
        rl_args = [since_ms, until_ms]
        if world_id:
            rl_q += " AND world_id = ?"
            rl_args.append(world_id)
        rl_q += " ORDER BY ts_ms ASC"
        rl_rows = conn.execute(rl_q, rl_args).fetchall()
        repair_rows = conn.execute(
            f"SELECT ts_ms, done, missing, total FROM struct_events WHERE kind='repair' AND done > 0 AND {ts_where} ORDER BY ts_ms ASC",
            (since_ms, until_ms),
        ).fetchall()
        bridge_rows = conn.execute(
            f"SELECT ts_ms, status, done_steps FROM tasks WHERE phase='end' AND kind='bridge' AND {ts_where} ORDER BY ts_ms ASC",
            (since_ms, until_ms),
        ).fetchall()
        exp_go_rows = conn.execute(
            f"""SELECT ts_ms, dim, args, ok, reason, x0, y0, z0, x1, y1, z1, hp0, hp1
            FROM tool_calls
            WHERE tool='go' AND dim IN ('the_end', 'the_nether') AND dup = 0 AND {ts_where}
            ORDER BY ts_ms ASC""",
            (since_ms, until_ms),
        ).fetchall()
    finally:
        conn.close()

    prog_ts = [r[0] for r in prog_rows]
    pf_ts = [r[0] for r in pf_rows]

    def nearest_progress(ts):
        if not prog_rows:
            return None
        i = bisect.bisect_right(prog_ts, ts) - 1
        if i < 0:
            i = 0
        if i + 1 < len(prog_rows) and abs(prog_rows[i + 1][0] - ts) < abs(prog_rows[i][0] - ts):
            i += 1
        return prog_rows[i] if abs(prog_rows[i][0] - ts) <= 180_000 else None

    def recent_pathfind_context(ts, dim):
        if not pf_rows:
            return 0.0, False
        lo = bisect.bisect_left(pf_ts, ts - 25_000)
        hi = bisect.bisect_right(pf_ts, ts + 5_000)
        elev = 0.0
        chasm = False
        for r in pf_rows[lo:hi]:
            _, pdim, sy, gy, pok, preason, placed = r
            if dim and pdim and pdim != dim:
                continue
            dy = float((gy or 0) - (sy or 0))
            if abs(dy) > abs(elev):
                elev = dy
            if (placed or 0) > 0 and abs(dy) <= 1:
                chasm = True
            if not pok and pdim in ("the_end", "the_nether") and preason in ("no_path", "stuck") and abs(dy) <= 2:
                chasm = True
        return _clamp(elev / 24.0, -1.0, 1.0), chasm

    all_ts = [r[0] for r in rl_rows] + [r[0] for r in prog_rows]
    if not all_ts:
        return None
    max_ts = max(all_ts)

    obs_list, act_list, w_list, mask_list, sign_list = [], [], [], [], []
    counts_summary = {"rl_v4": 0, "rl_v3_backfilled": 0, "mined_repair": 0, "mined_bridge": 0, "mined_expedition": 0,
                      "mined_smelt": 0, "mined_escape": 0, "mined_bridge_pf": 0, "filtered_offpolicy": 0}

    # 1. Ingest v3 (backfilled to 36-dim) & v4 binary rl_traces
    for ts_ms, dim, blob, act, rew, src, d_inv, d_y, d_hp, ok_flag, vmask, sver, chosen_by, d_food, d_sat, d_slots, meta_json in rl_rows:
        idx = action_to_idx.get(act)
        if idx is None:
            continue
        meta_obj = {}
        if meta_json:
            try:
                meta_obj = json.loads(meta_json)
            except Exception:
                meta_obj = {}
        if ts_ms < CLEAN_FARM_TS_MS and act == "farm" and ok_flag == 0:
            counts_summary["filtered_offpolicy"] += 1
            continue
        if sver == 4 and len(blob) == 144:
            vec = np.frombuffer(blob, dtype="<f4", count=36).copy()
            counts_summary["rl_v4"] += 1
        elif len(blob) == 128:
            base32 = np.frombuffer(blob, dtype="<f4", count=32)
            vec = np.zeros(36, dtype=np.float32)
            vec[:32] = base32
            prow = nearest_progress(ts_ms)
            pf_elev, pf_chasm = recent_pathfind_context(ts_ms, dim)
            s_miss_frac = 0.0
            exp_act = dim in ("the_end", "the_nether")
            if prow is not None:
                st_tot, st_miss = int(prow[16] or 0), int(prow[17] or 0)
                if st_tot > 0:
                    s_miss_frac = _clamp(st_miss / float(max(8, st_tot)), 0.0, 1.0)
                td_elev = _parse_todo_elev_delta(prow[13] or "", float(prow[4] or 64.0))
                if abs(pf_elev) < 1e-4 and td_elev is not None:
                    pf_elev = td_elev
                exp_act = exp_act or _is_expedition_context(dim or prow[2], prow[12] or "", prow[13] or "")
            vec[32] = s_miss_frac
            vec[33] = 1.0 if pf_chasm else 0.0
            vec[34] = _clamp(0.5 + 0.5 * pf_elev, 0.0, 1.0)
            vec[35] = 1.0 if exp_act else 0.0
            counts_summary["rl_v3_backfilled"] += 1
        else:
            continue

        if not np.all(np.isfinite(vec)):
            continue
        age_days = max(0.0, (max_ts - ts_ms) / 86_400_000.0)
        recency = 0.5 ** (age_days / 7.0)
        if src == "brain_expert":
            src_boost = 1.35
        elif chosen_by in ("goap", "rule"):
            src_boost = 1.15
        elif chosen_by == "nn":
            src_boost = 0.35  # legacy/unvalidated policy traces: keep as weak data, never dominant
        else:  # explore / unknown
            src_boost = 0.30
        build_boost = 1.35 if ts_ms >= CLEAN_FARM_TS_MS else 0.9

        m = np.ones(NUM_ACTIONS, dtype=np.float32)
        if vmask and int(vmask) > 0:
            max_bits = 12 if sver == 3 else NUM_ACTIONS
            for bit in range(max_bits):
                if (int(vmask) & (1 << bit)) == 0:
                    m[bit] = 0.0
            if sver == 3:
                m[12] = 1.0 if vec[32] > 0.02 else 0.0
                m[13] = 1.0 if (vec[33] > 0.5 and vec[17] > 0.05) else 0.0
                m[14] = 1.0 if (abs(vec[34] - 0.5) >= 0.06 and (vec[17] > 0.05 or vec[16] > 0.1)) else 0.0
                m[15] = 1.0 if vec[35] > 0.5 else 0.0
            m[idx] = 1.0

        if ok_flag == 1:
            # KPI-aligned weighting: favor transitions that improved real survival/value outcomes
            # (inventory value delta, HP delta, upward escape) instead of hand-authored per-action reward shaping.
            inv_term = 0.0 if act in ("stash", "drop_clutter") else 0.03 * max(-20.0, min(50.0, float(d_inv or 0.0)))
            hp_term = 0.15 * max(-10.0, min(10.0, float(d_hp or 0.0)))
            food_term = 0.06 * max(-10.0, min(10.0, float(d_food or 0.0)))
            slot_term = -0.02 * max(-15.0, min(15.0, float(d_slots or 0.0)))
            dyn_rew = 0.35 + inv_term + hp_term + food_term + slot_term
            if act == "escape_surface" and (d_y or 0) > 0:
                dyn_rew += min(1.0, 0.10 * float(d_y))
            repeat_np = int(meta_obj.get("repeat_no_progress", 0) or 0) if meta_obj else 0
            if repeat_np > 0:
                dyn_rew -= min(1.2, 0.25 * repeat_np)
            if float(rew) < 0:  # keep explicit failure-labelled positives weak
                dyn_rew *= 0.5
            if dyn_rew <= 0:
                continue
            obs_list.append(vec)
            act_list.append(idx)
            w_list.append(min(3.8, max(0.35, dyn_rew)) * recency * src_boost * build_boost)
            mask_list.append(m)
            sign_list.append(1.0)
        else:
            obs_list.append(vec)
            act_list.append(idx)
            w_list.append(0.65 * recency * src_boost * build_boost)
            mask_list.append(m)
            sign_list.append(-1.0)

    # 2. Mine real `repair_structure` transitions from `struct_events`
    for ts_ms, done_cnt, miss_cnt, tot_cnt in repair_rows:
        prow = nearest_progress(ts_ms)
        if prow is None:
            continue
        vec = _obs_from_progress_row(prow)
        vec[32] = max(vec[32], _clamp(float(miss_cnt or done_cnt) / float(max(8, int(tot_cnt or 32))), 0.08, 1.0))
        m = np.zeros(NUM_ACTIONS, dtype=np.float32)
        m[11], m[12] = 1.0, 1.0
        obs_list.append(vec)
        act_list.append(action_to_idx["repair_structure"])
        w_list.append(2.4)
        mask_list.append(m)
        sign_list.append(1.0)
        counts_summary["mined_repair"] += 1

    # 3. Mine real `bridge_gap` transitions from completed `bridge` tasks
    for ts_ms, status, done_steps in bridge_rows:
        if status != "completed" or (done_steps or 0) <= 0:
            continue
        prow = nearest_progress(ts_ms)
        if prow is None:
            continue
        vec = _obs_from_progress_row(prow, has_chasm=True)
        vec[17] = max(vec[17], 0.35)
        m = np.zeros(NUM_ACTIONS, dtype=np.float32)
        m[11], m[13], m[15] = 1.0, 1.0, 1.0
        obs_list.append(vec)
        act_list.append(action_to_idx["bridge_gap"])
        w_list.append(2.7)
        mask_list.append(m)
        sign_list.append(1.0)
        counts_summary["mined_bridge"] += 1

    # 4. Mine real Nether/End `expedition_advance` & vertical/chasm failure transitions from `tool_calls`
    for ts_ms, dim, raw_args, ok_flag, reason, x0, y0, z0, x1, y1, z1, hp0, hp1 in exp_go_rows:
        prow = nearest_progress(ts_ms)
        if prow is None:
            continue
        try:
            args_obj = json.loads(raw_args or "{}")
        except Exception:
            args_obj = {}
        mode = str(args_obj.get("mode", "point"))
        if mode == "pickup":
            continue
        pf_elev, pf_chasm = recent_pathfind_context(ts_ms, dim)
        if "y" in args_obj and y0 is not None:
            try:
                pf_elev = _clamp((float(args_obj["y"]) - float(y0)) / 24.0, -1.0, 1.0)
            except Exception:
                pass
        vec = _obs_from_progress_row(prow, elev_delta=pf_elev, has_chasm=pf_chasm)
        vec[35] = 1.0
        age_days = max(0.0, (max_ts - ts_ms) / 86_400_000.0)
        recency = 0.5 ** (age_days / 7.0)
        moved_h = math.hypot(float((x1 or 0) - (x0 or 0)), float((z1 or 0) - (z0 or 0)))

        if ok_flag == 1 and moved_h >= 3.0 and (hp1 or 20) >= (hp0 or 20) - 2.0:
            m = np.zeros(NUM_ACTIONS, dtype=np.float32)
            m[11], m[13], m[14], m[15] = 1.0, (1.0 if pf_chasm else 0.0), (1.0 if abs(pf_elev) >= 0.125 else 0.0), 1.0
            obs_list.append(vec)
            act_list.append(action_to_idx["expedition_advance"])
            w_list.append(1.8 * recency)
            mask_list.append(m)
            sign_list.append(1.0)
            counts_summary["mined_expedition"] += 1
        elif ok_flag == 0 and reason in ("stuck", "no_path") and (abs(pf_elev) >= 0.125 or pf_chasm):
            # Real End City tower / void chasm failure: flat `go` got stuck when stairs or bridging was needed!
            m = np.zeros(NUM_ACTIONS, dtype=np.float32)
            m[13] = 1.0 if pf_chasm else 0.0
            m[14] = 1.0 if abs(pf_elev) >= 0.125 else 0.0
            m[15] = 1.0
            obs_list.append(vec)
            act_list.append(action_to_idx["expedition_advance"])
            w_list.append(0.85 * recency)
            mask_list.append(m)
            sign_list.append(-1.0)
            counts_summary["mined_expedition"] += 1

    # 5. Mine smelt_iron from successful LLM smelt tool calls (put/take/inspect) around nearest progress state.
    last_smelt_ts = -10**15
    for ts_ms, dim, raw_args, ok_flag, reason in smelt_rows:
        if ts_ms - last_smelt_ts < 15000:
            continue
        prow = nearest_progress(ts_ms)
        if prow is None:
            continue
        try:
            args_obj = json.loads(raw_args or "{}")
        except Exception:
            args_obj = {}
        op = str(args_obj.get("op", "")).lower()
        if op in ("inspect", "clear_input", "clear"):
            continue
        vec = _obs_from_progress_row(prow)
        if dim:
            vec[3], vec[4], vec[5] = (1.0 if dim == "overworld" else 0.0), (1.0 if dim == "the_nether" else 0.0), (1.0 if dim == "the_end" else 0.0)
        m = np.zeros(NUM_ACTIONS, dtype=np.float32)
        m[0], m[2], m[3], m[4], m[11] = 1.0, 1.0, 1.0, 1.0, 1.0
        age_days = max(0.0, (max_ts - ts_ms) / 86_400_000.0)
        recency = 0.5 ** (age_days / 7.0)
        obs_list.append(vec)
        act_list.append(action_to_idx["smelt_iron"])
        w_list.append(0.85 * recency)
        mask_list.append(m)
        sign_list.append(1.0)
        counts_summary["mined_smelt"] += 1
        last_smelt_ts = ts_ms

    # 6. Mine escape_surface from successful underground -> surface pathfind legs.
    last_escape_ts = -10**15
    for ts_ms, dim, sx, sy, sz, gx, gy, gz, ok_flag, arrived in escape_pf_rows:
        if ts_ms - last_escape_ts < 20000:
            continue
        prow = nearest_progress(ts_ms)
        if prow is None:
            continue
        vec = _obs_from_progress_row(prow, elev_delta=_clamp(float(gy - sy) / 24.0, -1.0, 1.0))
        vec[7] = 1.0
        vec[6] = _clamp((float(sy) + 64.0) / 384.0, 0.0, 1.0)
        m = np.zeros(NUM_ACTIONS, dtype=np.float32)
        m[1], m[11], m[14], m[15] = 1.0, 1.0, 1.0, (1.0 if (dim in ("the_end", "the_nether")) else 0.0)
        age_days = max(0.0, (max_ts - ts_ms) / 86_400_000.0)
        recency = 0.5 ** (age_days / 7.0)
        obs_list.append(vec)
        act_list.append(action_to_idx["escape_surface"])
        w_list.append(1.25 * recency)
        mask_list.append(m)
        sign_list.append(1.0)
        counts_summary["mined_escape"] += 1
        last_escape_ts = ts_ms

    # 7. Mine bridge_gap from horizontal pathfind legs that placed >=2 blocks.
    last_bridge_ts = -10**15
    for ts_ms, dim, sx, sy, sz, gx, gy, gz, dist, placed in bridge_pf_rows:
        if ts_ms - last_bridge_ts < 15000:
            continue
        prow = nearest_progress(ts_ms)
        if prow is None:
            continue
        vec = _obs_from_progress_row(prow, elev_delta=_clamp(float(gy - sy) / 24.0, -1.0, 1.0), has_chasm=True)
        vec[17] = max(vec[17], 0.35)
        m = np.zeros(NUM_ACTIONS, dtype=np.float32)
        m[11], m[13], m[15] = 1.0, 1.0, 1.0
        age_days = max(0.0, (max_ts - ts_ms) / 86_400_000.0)
        recency = 0.5 ** (age_days / 7.0)
        obs_list.append(vec)
        act_list.append(action_to_idx["bridge_gap"])
        w_list.append(1.45 * recency)
        mask_list.append(m)
        sign_list.append(1.0)
        counts_summary["mined_bridge_pf"] += 1
        last_bridge_ts = ts_ms

    counts_summary["chosen_by"] = dict(Counter(r[12] for r in rl_rows))
    print(f"[real-data] Extracted {len(obs_list)} real 36-dim transitions: {counts_summary}")
    if not obs_list:
        return None
    return (
        np.stack(obs_list, axis=0),
        np.array(act_list, dtype=np.int64),
        np.array(w_list, dtype=np.float32),
        np.stack(mask_list, axis=0),
        np.array(sign_list, dtype=np.float32),
    )


def eval_policy_on_sim(lib, goal_seq, n_envs=256, steps=48):
    import copy
    envs = (EnvState * n_envs)()
    obs_np = np.zeros((n_envs, OBS_DIM), dtype=np.float32)
    rew_np = np.zeros(n_envs, dtype=np.float32)
    done_np = np.zeros(n_envs, dtype=np.uint8)
    lib.simResetBatch(envs, obs_np.ctypes.data_as(ctypes.POINTER(ctypes.c_float)), n_envs, 777)
    tot_rew = 0.0
    deaths = 0
    goal_cpu = copy.deepcopy(goal_seq).cpu().eval()
    with torch.no_grad():
        for _ in range(steps):
            logits = goal_cpu(torch.from_numpy(obs_np))
            act_np = logits.argmax(dim=-1).numpy().astype(np.int32)
            lib.simStepBatch(
                envs,
                act_np.ctypes.data_as(ctypes.POINTER(ctypes.c_int32)),
                obs_np.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
                rew_np.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
                done_np.ctypes.data_as(ctypes.POINTER(ctypes.c_uint8)),
                n_envs,
            )
            tot_rew += float(rew_np.mean())
            deaths += int((rew_np < -8.0).sum())
    return tot_rew / steps, deaths


def sample_sim_replay_states(lib, prior_seq, n_states=16384):
    """Generates a diverse 16K-state replay buffer across all dimensions/situations so fine-tuning on
    small/skewed real telemetry NEVER causes catastrophic forgetting on unvisited survival states."""
    import copy
    n_envs = 512
    rounds = max(1, n_states // n_envs)
    envs = (EnvState * n_envs)()
    obs_np = np.zeros((n_envs, OBS_DIM), dtype=np.float32)
    rew_np = np.zeros(n_envs, dtype=np.float32)
    done_np = np.zeros(n_envs, dtype=np.uint8)
    lib.simResetBatch(envs, obs_np.ctypes.data_as(ctypes.POINTER(ctypes.c_float)), n_envs, 20261231)
    prior_cpu = copy.deepcopy(prior_seq).cpu().eval()
    collected = []
    with torch.no_grad():
        for _ in range(rounds):
            collected.append(obs_np.copy())
            logits = prior_cpu(torch.from_numpy(obs_np))
            act_np = torch.distributions.Categorical(logits=logits).sample().numpy().astype(np.int32)
            lib.simStepBatch(
                envs,
                act_np.ctypes.data_as(ctypes.POINTER(ctypes.c_int32)),
                obs_np.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
                rew_np.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
                done_np.ctypes.data_as(ctypes.POINTER(ctypes.c_uint8)),
                n_envs,
            )
    return np.concatenate(collected, axis=0)


def finetune_goal_from_sqlite(lib, goal_seq, db_path, device, epochs=32, lr=7e-4, replay_kl_coef=0.85, world_id="", since_ms=0, until_ms=0):
    data = load_real_traces_sqlite(db_path, world_id=world_id, since_ms=since_ms, until_ms=until_ms)
    if data is None:
        return goal_seq, {"real_transitions": 0, "val_transitions": 0, "val_pos_top1": 0.0, "val_mean_pos_prob": 0.0, "action_coverage": {}}
    obs_np, act_np, w_np, mask_np, sign_np = data
    n_total = len(obs_np)
    n_pos = int((sign_np > 0).sum())
    n_neg = int((sign_np < 0).sum())
    rng = np.random.default_rng(42)
    perm_idx = rng.permutation(n_total)
    val_n = max(1, int(n_total * 0.2)) if n_total >= 10 else 0
    val_idx_np = perm_idx[:val_n]
    tr_idx_np = perm_idx[val_n:] if val_n > 0 else perm_idx
    if len(tr_idx_np) == 0:
        tr_idx_np = perm_idx
    obs_np_fit, act_np_fit, w_np_fit, mask_np_fit, sign_np_fit = obs_np[tr_idx_np], act_np[tr_idx_np], w_np[tr_idx_np], mask_np[tr_idx_np], sign_np[tr_idx_np]
    obs_val_np, act_val_np, mask_val_np, sign_val_np = obs_np[val_idx_np], act_np[val_idx_np], mask_np[val_idx_np], sign_np[val_idx_np] if val_n > 0 else np.zeros(0, dtype=np.int64)
    coverage = {ACTION_NAMES[i]: int((act_np[sign_np > 0] == i).sum()) for i in range(NUM_ACTIONS)}

    # Inverse-sqrt class frequency balancing on real positive transitions so high-volume `farm`/`expedition`
    # rows never bias global action logits or drown out `repair_structure`/`bridge_gap`/`craft_tool`.
    w_bal = w_np_fit.copy()
    pos_indices = np.where(sign_np_fit > 0)[0]
    if len(pos_indices) > 0:
        act_counts = np.bincount(act_np_fit[pos_indices], minlength=NUM_ACTIONS)
        inv_freq = np.array([1.0 / math.sqrt(max(4.0, float(c))) for c in act_counts], dtype=np.float32)
        raw_scales = inv_freq[act_np_fit[pos_indices]]
        raw_scales /= max(1e-6, float(raw_scales.mean()))
        w_bal[pos_indices] *= raw_scales

    print(f"[bc-finetune] Joint Replay + Real Telemetry Fine-tuning on {n_total} real transitions (fit={len(tr_idx_np)}, val={val_n}, pos={n_pos}, neg={n_neg}, replay_kl={replay_kl_coef})")

    import copy
    prior_seq = copy.deepcopy(goal_seq).to(device).eval()

    # Build 16,384-state diverse simulated replay buffer to anchor global survival instincts!
    replay_obs_np = sample_sim_replay_states(lib, prior_seq, n_states=16384)
    rx = torch.from_numpy(replay_obs_np).to(device)
    with torch.no_grad():
        r_prior_logits = prior_seq(rx)
        r_prior_probs = F.softmax(r_prior_logits, dim=-1)
        r_prior_log_probs = F.log_softmax(r_prior_logits, dim=-1)

    goal_seq = goal_seq.to(device)
    x = torch.from_numpy(obs_np_fit).to(device)
    y = torch.from_numpy(act_np_fit).to(device)
    w = torch.from_numpy(w_bal).to(device)
    mask = torch.from_numpy(mask_np_fit).to(device)
    sign = torch.from_numpy(sign_np_fit).to(device)
    xv = torch.from_numpy(obs_val_np).to(device)
    yv = torch.from_numpy(act_val_np).to(device)
    maskv = torch.from_numpy(mask_val_np).to(device)
    signv = torch.from_numpy(sign_val_np).to(device)

    pos_all = sign > 0
    neg_all = sign < 0
    vpos_all = signv > 0
    vneg_all = signv < 0

    def eval_metrics(net, xx=x, yy=y, mm=mask, ss=sign, pos_m=pos_all, neg_m=neg_all):
        net.eval()
        with torch.no_grad():
            if len(xx) == 0:
                return 0.0, 0.0, 0.0
            lg = net(xx).masked_fill(mm < 0.5, -1e9)
            pr = F.softmax(lg, dim=-1)
            pos_acc = (lg[pos_m].argmax(dim=-1) == yy[pos_m]).float().mean().item() if pos_m.any() else 0.0
            pos_prob = pr[pos_m].gather(1, yy[pos_m].unsqueeze(1)).mean().item() if pos_m.any() else 0.0
            neg_prob = pr[neg_m].gather(1, yy[neg_m].unsqueeze(1)).mean().item() if neg_m.any() else 0.0
        return pos_acc, pos_prob, neg_prob

    acc0, pp0, np0 = eval_metrics(goal_seq)
    vacc0, vpp0, vnp0 = eval_metrics(goal_seq, xv, yv, maskv, signv, vpos_all, vneg_all)
    print(f"  [before real finetune] train_acc={acc0*100:.1f}% val_acc={vacc0*100:.1f}% val_pos_prob={vpp0:.3f} val_fail_prob={vnp0:.3f}")

    opt = torch.optim.Adam(goal_seq.parameters(), lr=lr)
    sched = torch.optim.lr_scheduler.CosineAnnealingLR(opt, T_max=epochs, eta_min=1e-4)
    mb_size = 128
    replay_bs = 512
    n_replay = len(rx)
    loss_val = 0.0

    for ep in range(epochs):
        goal_seq.train()
        perm = torch.randperm(len(x), device=device)
        for s in range(0, n_total, mb_size):
            idx = perm[s:s + mb_size]
            bx, by, bw, bm, bsign = x[idx], y[idx], w[idx], mask[idx], sign[idx]
            logits = goal_seq(bx).masked_fill(bm < 0.5, -1e9)
            probs = F.softmax(logits, dim=-1)

            p_mask = bsign > 0
            n_mask = bsign < 0
            per_sample = torch.zeros(len(idx), device=device)
            if p_mask.any():
                p_good = probs[p_mask].gather(1, by[p_mask].unsqueeze(1)).squeeze(1).clamp(min=1e-4)
                per_sample[p_mask] = -torch.log(p_good) * bw[p_mask]
            if n_mask.any():
                p_bad = probs[n_mask].gather(1, by[n_mask].unsqueeze(1)).squeeze(1).clamp(max=0.999)
                per_sample[n_mask] = (-torch.log(1.0 - p_bad) + 2.0 * p_bad) * bw[n_mask] * 1.4

            # Global 16K-state Sim Replay KL distillation prevents output-bias drift & catastrophic forgetting!
            r_idx = torch.randint(0, n_replay, (replay_bs,), device=device)
            r_log_probs = F.log_softmax(goal_seq(rx[r_idx]), dim=-1)
            replay_kl = (r_prior_probs[r_idx] * (r_prior_log_probs[r_idx] - r_log_probs)).sum(dim=-1).mean()

            loss = 0.45 * per_sample.mean() + replay_kl_coef * replay_kl
            opt.zero_grad()
            loss.backward()
            nn.utils.clip_grad_norm_(goal_seq.parameters(), 0.8)
            opt.step()
            loss_val = loss.item()
        sched.step()

    acc1, pp1, np1 = eval_metrics(goal_seq)
    vacc1, vpp1, vnp1 = eval_metrics(goal_seq, xv, yv, maskv, signv, vpos_all, vneg_all)
    print(f"  [after  real finetune] train_acc={acc1*100:.1f}% val_acc={vacc1*100:.1f}% val_pos_prob={vpp1:.3f} val_fail_prob={vnp1:.3f} | loss={loss_val:.4f}")
    meta = {
        "real_transitions": int(n_total),
        "val_transitions": int(val_n),
        "val_pos_top1": float(vacc1),
        "val_mean_pos_prob": float(vpp1),
        "action_coverage": coverage,
    }
    return goal_seq.cpu(), meta


def main():
    base_dir = os.path.dirname(os.path.abspath(__file__)) if "__file__" in globals() else os.getcwd()
    out_path = os.path.join(base_dir, "policy_weights.bin")
    db_path = None
    world_id = ""
    since_ms = 0
    until_ms = 0
    args = sys.argv[1:]
    skip_next = False
    for i, a in enumerate(args):
        if skip_next:
            skip_next = False
            continue
        if a in ("--telemetry-db", "--world-id", "--since-ms", "--until-ms") and i + 1 < len(args):
            val = args[i + 1]
            skip_next = True
            if a == "--telemetry-db":
                db_path = val
            elif a == "--world-id":
                world_id = val
            elif a == "--since-ms":
                since_ms = int(val)
            elif a == "--until-ms":
                until_ms = int(val)
        elif not a.startswith("-"):
            out_path = a
    device = torch.device(
        "cuda" if torch.cuda.is_available()
        else ("mps" if hasattr(torch.backends, "mps") and torch.backends.mps.is_available() else "cpu")
    )
    lib = load_zig_sim()
    goal_seq = train_goal_policy_ppo(lib, device, updates=260)
    sim_rew0, sim_deaths0 = eval_policy_on_sim(lib, goal_seq)
    print(f"[eval-sim] Pre-finetune greedy sim reward={sim_rew0:+.3f}/step (deaths={sim_deaths0}/256)")
    stats = {"real_transitions": 0, "val_transitions": 0, "val_pos_top1": 0.0, "val_mean_pos_prob": 0.0, "action_coverage": {}}
    sim_rew_final, sim_deaths_final = sim_rew0, sim_deaths0
    if db_path:
        goal_seq, stats = finetune_goal_from_sqlite(lib, goal_seq, db_path, device, world_id=world_id, since_ms=since_ms, until_ms=until_ms)
        sim_rew_final, sim_deaths_final = eval_policy_on_sim(lib, goal_seq)
        print(f"[eval-sim] Post-finetune greedy sim reward={sim_rew_final:+.3f}/step (deaths={sim_deaths_final}/256)")
        assert sim_rew_final >= 1.05, f"Catastrophic forgetting detected: sim_rew_final={sim_rew_final:+.3f}"
    inv_seq = train_inv_value_net(lib, device)
    verify_key_scenarios(lib, goal_seq, inv_seq)
    export_moow_weights(goal_seq, inv_seq, out_path)
    export_policy_meta(out_path, stats, sim_reward=sim_rew_final, sim_deaths=sim_deaths_final)


if __name__ == "__main__":
    main()
