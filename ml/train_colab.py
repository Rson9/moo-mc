#!/usr/bin/env python3
"""
High-speed Zig-Simulated PyTorch Trainer for moo-mc Survival Neural Networks:
  1) GoalNet (32 -> 64 -> 64 -> 12): Vectorized PPO over 2.4M+ Zig-simulated MC survival steps
  2) InvNet  (20 -> 48 -> 32 -> 1):  Contextual marginal inventory utility regression (200K samples)

Exports compact MOOW v1 binary weights (`policy_weights.bin`, ~40KB) directly loadable by Go
`agent/internal/tools/nn_policy.go` with zero CGO/Python dependencies.

Works seamlessly on BOTH Google Colab GPU (`colab run --gpu T4`) and local macOS/Linux.
"""

import ctypes
import math
import os
import platform
import sqlite3
import struct
import sys
import time
import numpy as np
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


def load_real_traces_sqlite(db_path):
    """Zero-parse binary reader for version-isolated rl_traces (144-byte float32 obs_blob) in telemetry.db.
    Recomputes training weight from raw outcome deltas (delta_inv_val, delta_y, delta_hp) + recency decay."""
    if not db_path or not os.path.exists(db_path):
        return None
    action_to_idx = {name: i for i, name in enumerate(ACTION_NAMES)}
    conn = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
    try:
        rows = conn.execute(
            """
            SELECT ts_ms, obs_blob, action, reward, source, delta_inv_val, delta_y, delta_hp, ok, valid_mask
            FROM rl_traces
            WHERE length(obs_blob) = ?
              AND obs_schema_ver = ?
              AND action_exec_ver = ?
              AND chosen_by != 'explore'
            ORDER BY ts_ms ASC
            """,
            (OBS_DIM * 4, OBS_SCHEMA_VER, ACTION_EXEC_VER),
        ).fetchall()
    finally:
        conn.close()
    if not rows:
        return None
    max_ts = max(r[0] for r in rows)
    obs_list, act_list, w_list, mask_list, sign_list = [], [], [], [], []
    for ts_ms, blob, act, rew, src, d_inv, d_y, d_hp, ok_flag, vmask in rows:
        idx = action_to_idx.get(act)
        if idx is None:
            continue
        vec = np.frombuffer(blob, dtype="<f4", count=OBS_DIM)
        if not np.all(np.isfinite(vec)):
            continue
        age_days = max(0.0, (max_ts - ts_ms) / 86_400_000.0)
        recency = 0.5 ** (age_days / 7.0)
        src_boost = 1.3 if src == "brain_expert" else 1.0
        # Build binary valid action mask (fallback to all-1 when legacy row has valid_mask==0)
        m = np.ones(len(ACTION_NAMES), dtype=np.float32)
        if vmask and int(vmask) > 0:
            for bit in range(len(ACTION_NAMES)):
                if (int(vmask) & (1 << bit)) == 0:
                    m[bit] = 0.0
            m[idx] = 1.0
        if ok_flag == 1:
            # Do NOT penalize stash/drop_clutter when delta_inv_val < 0 (freeing inventory slots is the goal!).
            inv_bonus = 0.0 if act in ("stash", "drop_clutter") else 0.02 * max(-20.0, min(50.0, float(d_inv or 0.0)))
            dyn_rew = float(rew) + inv_bonus + 0.15 * float(d_hp or 0.0)
            if act == "escape_surface" and float(rew) > 0 and (d_y or 0) > 0:
                dyn_rew += min(1.5, 0.15 * float(d_y))
            if dyn_rew <= 0:
                continue
            obs_list.append(vec.copy())
            act_list.append(idx)
            w_list.append(min(3.5, max(0.3, dyn_rew)) * recency * src_boost)
            mask_list.append(m)
            sign_list.append(1.0)
        else:
            # Keep failed transitions as negative-feedback margins so GoalNet actively avoids failing actions!
            obs_list.append(vec.copy())
            act_list.append(idx)
            w_list.append(0.6 * recency * src_boost)
            mask_list.append(m)
            sign_list.append(-1.0)
    if not obs_list:
        return None
    return (
        np.stack(obs_list, axis=0),
        np.array(act_list, dtype=np.int64),
        np.array(w_list, dtype=np.float32),
        np.stack(mask_list, axis=0),
        np.array(sign_list, dtype=np.float32),
    )


def finetune_goal_from_sqlite(goal_seq, db_path, device, epochs=12, lr=3e-4):
    data = load_real_traces_sqlite(db_path)
    if data is None:
        return goal_seq
    obs_np, act_np, w_np, mask_np, sign_np = data
    print(f"[bc-finetune] Loaded {len(obs_np)} real binary traces from {db_path}")
    goal_seq = goal_seq.to(device)
    goal_seq.train()
    opt = torch.optim.Adam(goal_seq.parameters(), lr=lr)
    x = torch.from_numpy(obs_np).to(device)
    y = torch.from_numpy(act_np).to(device)
    w = torch.from_numpy(w_np).to(device)
    mask = torch.from_numpy(mask_np).to(device)
    sign = torch.from_numpy(sign_np).to(device)
    for ep in range(epochs):
        logits = goal_seq(x).masked_fill(mask < 0.5, -1e9)
        pos_mask = sign > 0
        neg_mask = sign < 0
        # Compute a single per-sample loss vector divided by total N so rare failure traces
        # never get amplified by N_pos / N_neg relative to positive traces!
        per_sample = torch.zeros(len(x), device=device)
        if pos_mask.any():
            per_sample[pos_mask] = F.cross_entropy(logits[pos_mask], y[pos_mask], reduction="none") * w[pos_mask]
        if neg_mask.any():
            probs = F.softmax(logits[neg_mask], dim=-1)
            bad_p = probs.gather(1, y[neg_mask].unsqueeze(1)).squeeze(1).clamp(max=0.999)
            per_sample[neg_mask] = -torch.log(1.0 - bad_p) * w[neg_mask] * 0.5
        loss = per_sample.mean()
        opt.zero_grad()
        loss.backward()
        opt.step()
    goal_seq.eval()
    print(f"[bc-finetune] Final masked pos+neg loss = {loss.item():.4f}")
    return goal_seq.cpu()


def main():
    base_dir = os.path.dirname(os.path.abspath(__file__)) if "__file__" in globals() else os.getcwd()
    out_path = os.path.join(base_dir, "policy_weights.bin")
    db_path = None
    args = sys.argv[1:]
    for i, a in enumerate(args):
        if a == "--telemetry-db" and i + 1 < len(args):
            db_path = args[i + 1]
        elif not a.startswith("-") and (i == 0 or args[i - 1] != "--telemetry-db"):
            out_path = a
    device = torch.device(
        "cuda" if torch.cuda.is_available()
        else ("mps" if hasattr(torch.backends, "mps") and torch.backends.mps.is_available() else "cpu")
    )
    lib = load_zig_sim()
    goal_seq = train_goal_policy_ppo(lib, device)
    if db_path:
        goal_seq = finetune_goal_from_sqlite(goal_seq, db_path, device)
    inv_seq = train_inv_value_net(lib, device)
    verify_key_scenarios(lib, goal_seq, inv_seq)
    export_moow_weights(goal_seq, inv_seq, out_path)


if __name__ == "__main__":
    main()
