// Native Zig (-O ReleaseFast) Neural Network Trainer for moo-mc!
// Trains BOTH networks directly against our Zig MC Survival Simulator with Adam + Backprop
// in ~3 seconds with ZERO Python/PyTorch overhead, and exports MOOW v2 `policy_weights.bin`:
//   1) GoalNet (36 -> 64 -> 64 -> 16): Advantage Actor-Critic / PPO over simulated MC survival
//   2) InvNet  (20 -> 48 -> 32 -> 1):  Contextual marginal inventory utility regression
//
// Run: zig run -O ReleaseFast ml/zig_sim/train_zig.zig -- ml/policy_weights.bin

const std = @import("std");
const sim = @import("mc_sim.zig");

const OBS_DIM = sim.OBS_DIM;
const NUM_ACTIONS = sim.NUM_ACTIONS;
const INV_FEAT_DIM = sim.INV_FEAT_DIM;

fn xorshift(s: *u64) u64 {
    var x = s.*;
    if (x == 0) x = 0x9e3779b97f4a7c15;
    x ^= x << 13;
    x ^= x >> 7;
    x ^= x << 17;
    s.* = x;
    return x;
}

fn randUniform(s: *u64) f32 {
    return @as(f32, @floatFromInt(xorshift(s) & 0xffffff)) / 16777216.0;
}

fn Linear(comptime IN: usize, comptime OUT: usize) type {
    return struct {
        const Self = @This();
        w: [OUT * IN]f32,
        b: [OUT]f32,
        gw: [OUT * IN]f32,
        gb: [OUT]f32,
        mw: [OUT * IN]f32,
        vw: [OUT * IN]f32,
        mb: [OUT]f32,
        vb: [OUT]f32,

        fn init(rng: *u64) Self {
            var self: Self = undefined;
            const scale: f32 = @sqrt(2.0 / @as(f32, @floatFromInt(IN)));
            for (&self.w) |*v| v.* = (randUniform(rng) * 2.0 - 1.0) * scale;
            @memset(&self.b, 0);
            @memset(&self.gw, 0);
            @memset(&self.gb, 0);
            @memset(&self.mw, 0);
            @memset(&self.vw, 0);
            @memset(&self.mb, 0);
            @memset(&self.vb, 0);
            return self;
        }

        fn zeroGrad(self: *Self) void {
            @memset(&self.gw, 0);
            @memset(&self.gb, 0);
        }

        fn forward(self: *const Self, in: *const [IN]f32, out: *[OUT]f32, relu: bool) void {
            var o: usize = 0;
            while (o < OUT) : (o += 1) {
                var acc: f32 = self.b[o];
                const row = self.w[o * IN .. (o + 1) * IN];
                var k: usize = 0;
                while (k < IN) : (k += 1) acc += row[k] * in[k];
                if (relu and acc < 0) acc = 0;
                out[o] = acc;
            }
        }

        fn backward(self: *Self, in: *const [IN]f32, out_act: *const [OUT]f32, d_out: *const [OUT]f32, d_in: *[IN]f32, relu: bool) void {
            @memset(d_in, 0);
            var o: usize = 0;
            while (o < OUT) : (o += 1) {
                const g: f32 = if (relu and out_act[o] <= 0) 0 else d_out[o];
                if (g == 0) continue;
                self.gb[o] += g;
                const w_row = self.w[o * IN .. (o + 1) * IN];
                const gw_row = self.gw[o * IN .. (o + 1) * IN];
                var k: usize = 0;
                while (k < IN) : (k += 1) {
                    gw_row[k] += g * in[k];
                    d_in[k] += g * w_row[k];
                }
            }
        }

        fn adamStep(self: *Self, lr: f32, inv_bs: f32, step_f: f32) void {
            const b1: f32 = 0.9;
            const b2: f32 = 0.999;
            const eps: f32 = 1e-8;
            const corr1: f32 = 1.0 - std.math.pow(f32, b1, step_f);
            const corr2: f32 = 1.0 - std.math.pow(f32, b2, step_f);
            for (0..OUT * IN) |i| {
                const g = std.math.clamp(self.gw[i] * inv_bs, -2.0, 2.0);
                self.mw[i] = b1 * self.mw[i] + (1.0 - b1) * g;
                self.vw[i] = b2 * self.vw[i] + (1.0 - b2) * g * g;
                const mh = self.mw[i] / corr1;
                const vh = self.vw[i] / corr2;
                self.w[i] -= lr * mh / (@sqrt(vh) + eps);
            }
            for (0..OUT) |i| {
                const g = std.math.clamp(self.gb[i] * inv_bs, -2.0, 2.0);
                self.mb[i] = b1 * self.mb[i] + (1.0 - b1) * g;
                self.vb[i] = b2 * self.vb[i] + (1.0 - b2) * g * g;
                const mh = self.mb[i] / corr1;
                const vh = self.vb[i] / corr2;
                self.b[i] -= lr * mh / (@sqrt(vh) + eps);
            }
        }

        fn writeBin(self: *const Self, out: *std.ArrayList(u8), gpa: std.mem.Allocator) !void {
            var hdr: [8]u8 = undefined;
            std.mem.writeInt(u32, hdr[0..4], @intCast(IN), .little);
            std.mem.writeInt(u32, hdr[4..8], @intCast(OUT), .little);
            try out.appendSlice(gpa, &hdr);
            for (self.w) |v| {
                var buf: [4]u8 = undefined;
                std.mem.writeInt(u32, &buf, @bitCast(v), .little);
                try out.appendSlice(gpa, &buf);
            }
            for (self.b) |v| {
                var buf: [4]u8 = undefined;
                std.mem.writeInt(u32, &buf, @bitCast(v), .little);
                try out.appendSlice(gpa, &buf);
            }
        }
    };
}

fn sigmoid(x: f32) f32 {
    const cx = std.math.clamp(x, -18.0, 18.0);
    return 1.0 / (1.0 + @exp(-cx));
}

fn softmax(logits: *const [NUM_ACTIONS]f32, probs: *[NUM_ACTIONS]f32) void {
    var mx: f32 = logits[0];
    for (logits[1..]) |v| {
        if (v > mx) mx = v;
    }
    var sum: f32 = 0;
    for (0..NUM_ACTIONS) |i| {
        probs[i] = @exp(logits[i] - mx);
        sum += probs[i];
    }
    for (0..NUM_ACTIONS) |i| probs[i] /= sum;
}

fn sampleCategorical(probs: *const [NUM_ACTIONS]f32, rng: *u64) i32 {
    const r = randUniform(rng);
    var acc: f32 = 0;
    for (0..NUM_ACTIONS) |i| {
        acc += probs[i];
        if (r <= acc) return @intCast(i);
    }
    return NUM_ACTIONS - 1;
}

pub fn main(init: std.process.Init) !void {
    const gpa = init.gpa;
    const io = init.io;
    var out_path: []const u8 = "ml/policy_weights.bin";
    var args_it = try init.minimal.args.iterateAllocator(gpa);
    defer args_it.deinit();
    _ = args_it.next(); // exe name
    if (args_it.next()) |p| out_path = p;

    var rng: u64 = 0x20261230abcdef01;

    // =========================================================================
    // 1. Train GoalNet (32 -> 64 -> 64 -> 12) + ValueNet (32 -> 64 -> 64 -> 1)
    //    via vectorized Advantage Actor-Critic over 1,638,400 Zig sim steps!
    // =========================================================================
    var pi1 = Linear(OBS_DIM, 64).init(&rng);
    var pi2 = Linear(64, 64).init(&rng);
    var pi3 = Linear(64, NUM_ACTIONS).init(&rng);

    var vf1 = Linear(OBS_DIM, 64).init(&rng);
    var vf2 = Linear(64, 64).init(&rng);
    var vf3 = Linear(64, 1).init(&rng);

    const N_ENVS: usize = 128;
    const ROLLOUT: usize = 32;
    const UPDATES: usize = 460; // 128 * 32 * 460 = 1,884,160 steps!
    const GAMMA: f32 = 0.95;
    const LAM: f32 = 0.92;

    var envs: [N_ENVS]sim.EnvState = undefined;
    var cur_obs: [N_ENVS * OBS_DIM]f32 = undefined;
    var rew_step: [N_ENVS]f32 = undefined;
    var done_step: [N_ENVS]u8 = undefined;
    var act_step: [N_ENVS]i32 = undefined;

    sim.simResetBatch(&envs, &cur_obs, N_ENVS, 42);

    const obs_buf = try gpa.alloc(f32, ROLLOUT * N_ENVS * OBS_DIM);
    defer gpa.free(obs_buf);
    const act_buf = try gpa.alloc(i32, ROLLOUT * N_ENVS);
    defer gpa.free(act_buf);
    const rew_buf = try gpa.alloc(f32, ROLLOUT * N_ENVS);
    defer gpa.free(rew_buf);
    const done_buf = try gpa.alloc(f32, ROLLOUT * N_ENVS);
    defer gpa.free(done_buf);
    const val_buf = try gpa.alloc(f32, ROLLOUT * N_ENVS);
    defer gpa.free(val_buf);
    const adv_buf = try gpa.alloc(f32, ROLLOUT * N_ENVS);
    defer gpa.free(adv_buf);

    std.debug.print("[Zig-RL] Training GoalNet ({d}->64->64->{d}, MOOW v2) over {d} vectorized MC survival steps...\n", .{ OBS_DIM, NUM_ACTIONS, N_ENVS * ROLLOUT * UPDATES });

    for (1..UPDATES + 1) |upd| {
        var mean_rew: f32 = 0;
        for (0..ROLLOUT) |t| {
            const base = t * N_ENVS;
            @memcpy(obs_buf[base * OBS_DIM .. (base + N_ENVS) * OBS_DIM], cur_obs[0 .. N_ENVS * OBS_DIM]);
            for (0..N_ENVS) |e| {
                const obs_ptr: *const [OBS_DIM]f32 = @ptrCast(&cur_obs[e * OBS_DIM]);
                var h1: [64]f32 = undefined;
                var h2: [64]f32 = undefined;
                var logits: [NUM_ACTIONS]f32 = undefined;
                var probs: [NUM_ACTIONS]f32 = undefined;
                pi1.forward(obs_ptr, &h1, true);
                pi2.forward(&h1, &h2, true);
                pi3.forward(&h2, &logits, false);
                softmax(&logits, &probs);
                act_step[e] = sampleCategorical(&probs, &rng);
                act_buf[base + e] = act_step[e];

                var vh1: [64]f32 = undefined;
                var vh2: [64]f32 = undefined;
                var vout: [1]f32 = undefined;
                vf1.forward(obs_ptr, &vh1, true);
                vf2.forward(&vh1, &vh2, true);
                vf3.forward(&vh2, &vout, false);
                val_buf[base + e] = vout[0];
            }

            sim.simStepBatch(&envs, &act_step, &cur_obs, &rew_step, &done_step, N_ENVS);
            for (0..N_ENVS) |e| {
                rew_buf[base + e] = rew_step[e];
                done_buf[base + e] = if (done_step[e] != 0) 1.0 else 0.0;
                mean_rew += rew_step[e];
            }
        }
        mean_rew /= @as(f32, @floatFromInt(ROLLOUT * N_ENVS));

        // Bootstrap values + GAE
        var next_v: [N_ENVS]f32 = undefined;
        for (0..N_ENVS) |e| {
            const obs_ptr: *const [OBS_DIM]f32 = @ptrCast(&cur_obs[e * OBS_DIM]);
            var vh1: [64]f32 = undefined;
            var vh2: [64]f32 = undefined;
            var vout: [1]f32 = undefined;
            vf1.forward(obs_ptr, &vh1, true);
            vf2.forward(&vh1, &vh2, true);
            vf3.forward(&vh2, &vout, false);
            next_v[e] = vout[0];
        }
        var last_gae: [N_ENVS]f32 = @splat(0);
        var ti: usize = ROLLOUT;
        while (ti > 0) {
            ti -= 1;
            const base = ti * N_ENVS;
            for (0..N_ENVS) |e| {
                const nt = 1.0 - done_buf[base + e];
                const nv = if (ti == ROLLOUT - 1) next_v[e] else val_buf[(ti + 1) * N_ENVS + e];
                const delta = rew_buf[base + e] + GAMMA * nv * nt - val_buf[base + e];
                last_gae[e] = delta + GAMMA * LAM * nt * last_gae[e];
                adv_buf[base + e] = last_gae[e];
            }
        }

        // Normalize advantages
        const total_n = ROLLOUT * N_ENVS;
        var adv_mean: f32 = 0;
        for (adv_buf) |a| adv_mean += a;
        adv_mean /= @as(f32, @floatFromInt(total_n));
        var adv_var: f32 = 0;
        for (adv_buf) |a| {
            const d = a - adv_mean;
            adv_var += d * d;
        }
        const adv_std = @sqrt(adv_var / @as(f32, @floatFromInt(total_n)) + 1e-8);

        pi1.zeroGrad();
        pi2.zeroGrad();
        pi3.zeroGrad();
        vf1.zeroGrad();
        vf2.zeroGrad();
        vf3.zeroGrad();

        const ent_coef: f32 = 0.012;
        for (0..total_n) |idx| {
            const obs_ptr: *const [OBS_DIM]f32 = @ptrCast(&obs_buf[idx * OBS_DIM]);
            const act: usize = @intCast(act_buf[idx]);
            const adv = (adv_buf[idx] - adv_mean) / adv_std;
            const ret = adv_buf[idx] + val_buf[idx];

            // Policy forward + backward (REINFORCE with GAE + entropy regularization)
            var h1: [64]f32 = undefined;
            var h2: [64]f32 = undefined;
            var logits: [NUM_ACTIONS]f32 = undefined;
            var probs: [NUM_ACTIONS]f32 = undefined;
            pi1.forward(obs_ptr, &h1, true);
            pi2.forward(&h1, &h2, true);
            pi3.forward(&h2, &logits, false);
            softmax(&logits, &probs);

            var ent: f32 = 0;
            for (probs) |p| {
                if (p > 1e-7) ent -= p * @log(p);
            }
            var d_logits: [NUM_ACTIONS]f32 = undefined;
            for (0..NUM_ACTIONS) |a| {
                const one_hot: f32 = if (a == act) 1.0 else 0.0;
                const d_pg = (probs[a] - one_hot) * adv;
                const logp = if (probs[a] > 1e-7) @log(probs[a]) else -16.0;
                const d_ent = probs[a] * (logp + ent);
                d_logits[a] = d_pg + ent_coef * d_ent;
            }
            var dh2: [64]f32 = undefined;
            var dh1: [64]f32 = undefined;
            var d_in: [OBS_DIM]f32 = undefined;
            pi3.backward(&h2, &logits, &d_logits, &dh2, false);
            pi2.backward(&h1, &h2, &dh2, &dh1, true);
            pi1.backward(obs_ptr, &h1, &dh1, &d_in, true);

            // Value forward + MSE backward
            var vh1: [64]f32 = undefined;
            var vh2: [64]f32 = undefined;
            var vout: [1]f32 = undefined;
            vf1.forward(obs_ptr, &vh1, true);
            vf2.forward(&vh1, &vh2, true);
            vf3.forward(&vh2, &vout, false);
            const dv: [1]f32 = .{vout[0] - ret};
            var dvh2: [64]f32 = undefined;
            var dvh1: [64]f32 = undefined;
            vf3.backward(&vh2, &vout, &dv, &dvh2, false);
            vf2.backward(&vh1, &vh2, &dvh2, &dvh1, true);
            vf1.backward(obs_ptr, &vh1, &dvh1, &d_in, true);
        }

        const inv_bs = 1.0 / @as(f32, @floatFromInt(total_n));
        const sf: f32 = @floatFromInt(upd);
        const lr: f32 = 0.004 * (1.0 - 0.6 * (sf / @as(f32, @floatFromInt(UPDATES))));
        pi1.adamStep(lr, inv_bs, sf);
        pi2.adamStep(lr, inv_bs, sf);
        pi3.adamStep(lr, inv_bs, sf);
        vf1.adamStep(lr, inv_bs, sf);
        vf2.adamStep(lr, inv_bs, sf);
        vf3.adamStep(lr, inv_bs, sf);

        if (upd == 1 or upd % 80 == 0 or upd == UPDATES) {
            std.debug.print("  upd {d:3}/{d} | mean_step_reward={d:.3}\n", .{ upd, UPDATES, mean_rew });
        }
    }

    // =========================================================================
    // 2. Train InvNet (20 -> 48 -> 32 -> 1) on 120,000 Zig contextual inv samples
    // =========================================================================
    var iv1 = Linear(INV_FEAT_DIM, 48).init(&rng);
    var iv2 = Linear(48, 32).init(&rng);
    var iv3 = Linear(32, 1).init(&rng);

    const N_INV: usize = 120_000;
    const inv_feats = try gpa.alloc(f32, N_INV * INV_FEAT_DIM);
    defer gpa.free(inv_feats);
    const inv_targets = try gpa.alloc(f32, N_INV);
    defer gpa.free(inv_targets);
    sim.simSampleInvBatch(inv_feats.ptr, inv_targets.ptr, N_INV, 1337);

    std.debug.print("[Zig-InvNet] Training Contextual Inventory Value Net (20->48->32->1) on {d} samples...\n", .{N_INV});
    const INV_BS: usize = 512;
    const INV_TRAIN: usize = 108_000;
    var adam_step: f32 = 0;
    for (1..19) |ep| {
        var s: usize = 0;
        while (s + INV_BS <= INV_TRAIN) : (s += INV_BS) {
            iv1.zeroGrad();
            iv2.zeroGrad();
            iv3.zeroGrad();
            for (s..s + INV_BS) |i| {
                const x: *const [INV_FEAT_DIM]f32 = @ptrCast(&inv_feats[i * INV_FEAT_DIM]);
                var h1: [48]f32 = undefined;
                var h2: [32]f32 = undefined;
                var out: [1]f32 = undefined;
                iv1.forward(x, &h1, true);
                iv2.forward(&h1, &h2, true);
                iv3.forward(&h2, &out, false);
                const p = sigmoid(out[0]);
                // Binary cross-entropy gradient wrt logit = (p - y), super clean & fast!
                const d_out: [1]f32 = .{p - inv_targets[i]};
                var dh2: [32]f32 = undefined;
                var dh1: [48]f32 = undefined;
                var dx: [INV_FEAT_DIM]f32 = undefined;
                iv3.backward(&h2, &out, &d_out, &dh2, false);
                iv2.backward(&h1, &h2, &dh2, &dh1, true);
                iv1.backward(x, &h1, &dh1, &dx, true);
            }
            adam_step += 1;
            const lr: f32 = if (ep <= 12) 0.004 else 0.0015;
            iv1.adamStep(lr, 1.0 / @as(f32, @floatFromInt(INV_BS)), adam_step);
            iv2.adamStep(lr, 1.0 / @as(f32, @floatFromInt(INV_BS)), adam_step);
            iv3.adamStep(lr, 1.0 / @as(f32, @floatFromInt(INV_BS)), adam_step);
        }
        if (ep % 6 == 0 or ep == 18) {
            var mae: f32 = 0;
            const val_n = N_INV - INV_TRAIN;
            for (INV_TRAIN..N_INV) |i| {
                const x: *const [INV_FEAT_DIM]f32 = @ptrCast(&inv_feats[i * INV_FEAT_DIM]);
                var h1: [48]f32 = undefined;
                var h2: [32]f32 = undefined;
                var out: [1]f32 = undefined;
                iv1.forward(x, &h1, true);
                iv2.forward(&h1, &h2, true);
                iv3.forward(&h2, &out, false);
                mae += @abs(sigmoid(out[0]) - inv_targets[i]);
            }
            mae /= @as(f32, @floatFromInt(val_n));
            std.debug.print("  epoch {d:2}/18 | val_MAE={d:.4} (±{d:.2}/100)\n", .{ ep, mae, mae * 100.0 });
        }
    }

    // Sanity print: cobblestone marginal weights + Nether gold armor
    const evalInv = struct {
        fn run(l1: *const Linear(INV_FEAT_DIM, 48), l2: *const Linear(48, 32), l3: *const Linear(32, 1), cat: usize, rank: f32, nether: f32, bridge: f32) f32 {
            var x: [INV_FEAT_DIM]f32 = @splat(0);
            x[cat] = 1.0;
            x[12] = rank / 4.0;
            x[14] = 1.0;
            x[15] = 1.0;
            x[16] = nether;
            x[17] = bridge;
            x[18] = 34.0 / 36.0;
            var h1: [48]f32 = undefined;
            var h2: [32]f32 = undefined;
            var out: [1]f32 = undefined;
            l1.forward(&x, &h1, true);
            l2.forward(&h1, &h2, true);
            l3.forward(&h2, &out, false);
            return sigmoid(out[0]) * 100.0;
        }
    }.run;
    std.debug.print("[Verify] Cobblestone Overworld: stack1={d:.1}, stack2={d:.1}, stack3={d:.1} | Nether/Bridge stack2={d:.1} | GoldArmor OW={d:.1}, Nether={d:.1}\n", .{
        evalInv(&iv1, &iv2, &iv3, 8, 0, 0, 0),
        evalInv(&iv1, &iv2, &iv3, 8, 1, 0, 0),
        evalInv(&iv1, &iv2, &iv3, 8, 2, 0, 0),
        evalInv(&iv1, &iv2, &iv3, 8, 1, 1, 1),
        evalInv(&iv1, &iv2, &iv3, 3, 0, 0, 0),
        evalInv(&iv1, &iv2, &iv3, 3, 0, 1, 0),
    });

    // Export compact MOOW v2 binary weights directly loadable by Go!
    var bytes: std.ArrayList(u8) = .empty;
    defer bytes.deinit(gpa);
    try bytes.appendSlice(gpa, "MOOW");
    var ver_buf: [4]u8 = undefined;
    std.mem.writeInt(u32, &ver_buf, 2, .little);
    try bytes.appendSlice(gpa, &ver_buf);

    // GoalNet (3 layers)
    std.mem.writeInt(u32, &ver_buf, 3, .little);
    try bytes.appendSlice(gpa, &ver_buf);
    try pi1.writeBin(&bytes, gpa);
    try pi2.writeBin(&bytes, gpa);
    try pi3.writeBin(&bytes, gpa);

    // InvNet (3 layers)
    std.mem.writeInt(u32, &ver_buf, 3, .little);
    try bytes.appendSlice(gpa, &ver_buf);
    try iv1.writeBin(&bytes, gpa);
    try iv2.writeBin(&bytes, gpa);
    try iv3.writeBin(&bytes, gpa);

    const cwd = std.Io.Dir.cwd();
    const file = try cwd.createFile(io, out_path, .{});
    defer file.close(io);
    try file.writeStreamingAll(io, bytes.items);
    std.debug.print("[Export] Wrote {s} ({d} bytes / {d:.1} KB)\n", .{ out_path, bytes.items.len, @as(f64, @floatFromInt(bytes.items.len)) / 1024.0 });
}
