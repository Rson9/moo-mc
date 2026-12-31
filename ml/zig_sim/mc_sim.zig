// High-speed vectorized Minecraft Survival RL Simulator + SIMD MLP Verifier in Zig.
// Cross-compiled for macOS & Linux/Colab:
//   zig build-lib -target x86_64-linux-gnu -O ReleaseFast -dynamic ml/zig_sim/mc_sim.zig -femit-bin=ml/libmc_sim_linux_x86_64.so
//   zig build-lib -O ReleaseFast -dynamic ml/zig_sim/mc_sim.zig -femit-bin=ml/libmc_sim_local.dylib

const std = @import("std");

pub const OBS_DIM: usize = 36;
pub const NUM_ACTIONS: usize = 16;
pub const INV_FEAT_DIM: usize = 20;

// Action IDs (1:1 synchronized with Go agent/internal/tools/nn_policy.go, MOOW v2):
//  0: eat
//  1: escape_surface
//  2: craft_tool
//  3: smelt_iron
//  4: stash
//  5: drop_clutter
//  6: pickup_drop
//  7: hunt
//  8: farm
//  9: gather_wood
// 10: gather_ore
// 11: explore
// 12: repair_structure
// 13: bridge_gap
// 14: build_stairs
// 15: expedition_advance

pub const EnvState = extern struct {
    rng: u64,
    step: i32,
    dim: i32, // 0=overworld, 1=nether, 2=end
    y: f32,
    underground: i32,
    hp: f32,
    food: f32,
    saturation: f32,
    is_night: i32,
    wearing_gold: i32,
    has_gold_in_inv: i32,
    pick_tier: i32, // 0=none, 1=wood, 2=stone, 3=iron, 4=diamond
    pick_dur: f32, // 0..1
    axe_tier: i32,
    used_slots: i32,
    lowest_slot_weight: f32,
    food_count: i32,
    wood_count: i32,
    cobble_stacks: i32, // 0..6
    raw_iron: i32,
    iron_ingot: i32,
    coal: i32,
    diamonds: i32,
    has_table: i32,
    has_furnace: i32,
    near_chest: i32,
    near_drop: i32,
    near_animal: i32,
    near_crop: i32,
    near_ore: i32,
    near_wood: i32,
    hostile_dist: f32, // 0..40
    focus: i32, // 0=survival, 1=mine, 2=wood, 3=farm, 4=hunt, 5=expedition, 6=build
    struct_missing: f32, // 0..1 damaged structure ratio nearby
    has_chasm_gap: i32, // 1 when lethal chasm / void / lava gap ahead
    elev_delta: f32, // -1..+1 normalized vertical elevation target delta
    expedition_active: i32, // 1 when active plan is expedition/bridge/climb
};

inline fn xorshift64(s: *u64) u64 {
    var x = s.*;
    if (x == 0) x = 0x9e3779b97f4a7c15;
    x ^= x << 13;
    x ^= x >> 7;
    x ^= x << 17;
    s.* = x;
    return x;
}

inline fn randF32(s: *u64) f32 {
    return @as(f32, @floatFromInt(xorshift64(s) & 0xffffff)) / 16777216.0;
}

inline fn randInt(s: *u64, max_excl: i32) i32 {
    return @intCast(xorshift64(s) % @as(u64, @intCast(max_excl)));
}

inline fn clampF(v: f32, lo: f32, hi: f32) f32 {
    return if (v < lo) lo else if (v > hi) hi else v;
}

inline fn logNorm(cnt: i32, scale: f32) f32 {
    if (cnt <= 0) return 0.0;
    return clampF(@log(@as(f32, @floatFromInt(cnt)) + 1.0) / scale, 0.0, 1.0);
}

fn canCraftBetterPick(e: *const EnvState) bool {
    const has_sticks_or_wood = e.wood_count >= 2;
    if (!has_sticks_or_wood) return false;
    // 1:1 with Go ExtractGoalFeatures obs[31] (EvaluateToolForGoal.ShouldCraft): only crafting a first tool,
    // replacing a worn one, or wood->stone is worth the time; stone->iron/diamond upgrades are NOT flagged.
    if (e.pick_tier == 0) return true;
    if (e.pick_dur < 0.15) return true;
    if (e.pick_tier < 2 and e.cobble_stacks >= 1) return true;
    return false;
}

fn canSmeltIron(e: *const EnvState) bool {
    return e.raw_iron >= 3 and e.coal >= 1 and (e.has_furnace != 0 or e.cobble_stacks >= 1);
}

fn writeObs(e: *const EnvState, out: [*]f32) void {
    out[0] = clampF(e.hp / 20.0, 0, 1);
    out[1] = clampF(e.food / 20.0, 0, 1);
    out[2] = clampF(e.saturation / 20.0, 0, 1);
    out[3] = if (e.dim == 0) 1.0 else 0.0;
    out[4] = if (e.dim == 1) 1.0 else 0.0;
    out[5] = if (e.dim == 2) 1.0 else 0.0;
    out[6] = clampF((e.y + 64.0) / 384.0, 0, 1);
    out[7] = if (e.underground != 0) 1.0 else 0.0;
    out[8] = if (e.is_night != 0) 1.0 else 0.0;
    out[9] = if (e.wearing_gold != 0) 1.0 else 0.0;
    out[10] = @as(f32, @floatFromInt(e.pick_tier)) / 4.0;
    out[11] = clampF(e.pick_dur, 0, 1);
    out[12] = @as(f32, @floatFromInt(e.axe_tier)) / 4.0;
    out[13] = clampF(@as(f32, @floatFromInt(e.used_slots)) / 36.0, 0, 1);
    out[14] = clampF(e.lowest_slot_weight / 100.0, 0, 1);
    out[15] = logNorm(e.food_count, 4.2);
    out[16] = logNorm(e.wood_count, 4.2);
    out[17] = clampF(@as(f32, @floatFromInt(e.cobble_stacks)) / 6.0, 0, 1);
    out[18] = logNorm(e.raw_iron, 3.5);
    out[19] = logNorm(e.iron_ingot, 3.5);
    out[20] = logNorm(e.coal, 4.2);
    out[21] = logNorm(e.diamonds, 3.0);
    out[22] = if (e.has_table != 0) 1.0 else 0.0;
    out[23] = if (e.has_furnace != 0) 1.0 else 0.0;
    out[24] = if (e.near_chest != 0) 1.0 else 0.0;
    out[25] = if (e.near_drop != 0) 1.0 else 0.0;
    out[26] = if (e.near_animal != 0) 1.0 else 0.0;
    out[27] = if (e.near_crop != 0) 1.0 else 0.0;
    out[28] = if (e.near_ore != 0) 1.0 else 0.0;
    out[29] = if (e.near_wood != 0) 1.0 else 0.0;
    out[30] = clampF(e.hostile_dist / 40.0, 0, 1);
    out[31] = if (canCraftBetterPick(e)) 1.0 else 0.0;
    out[32] = clampF(e.struct_missing, 0, 1);
    out[33] = if (e.has_chasm_gap != 0) 1.0 else 0.0;
    out[34] = clampF(0.5 + 0.5 * clampF(e.elev_delta, -1, 1), 0, 1);
    out[35] = if (e.expedition_active != 0) 1.0 else 0.0;
}

fn resetEnv(e: *EnvState, seed: u64) void {
    e.rng = seed;
    e.step = 0;
    const r_dim = randF32(&e.rng);
    e.dim = if (r_dim < 0.72) 0 else if (r_dim < 0.96) 1 else 2;
    e.underground = if (e.dim == 0 and randF32(&e.rng) < 0.30) 1 else 0;
    // Real worlds spend lots of time in deepslate (Y in [-64, 19]); sample it, not just Y>=20.
    e.y = if (e.underground != 0)
        (if (randF32(&e.rng) < 0.45) -60.0 + randF32(&e.rng) * 79.0 else 20.0 + randF32(&e.rng) * 34.0)
    else
        64.0 + randF32(&e.rng) * 28.0;
    e.hp = 6.0 + randF32(&e.rng) * 14.0;
    e.food = 5.0 + randF32(&e.rng) * 15.0;
    e.saturation = randF32(&e.rng) * e.food * 0.5;
    e.is_night = if (e.dim == 0 and randF32(&e.rng) < 0.35) 1 else 0;
    e.wearing_gold = if (randF32(&e.rng) < 0.4) 1 else 0;
    e.has_gold_in_inv = if (randF32(&e.rng) < 0.35) 1 else 0;
    e.pick_tier = randInt(&e.rng, 5); // 0..4 (late game is diamond/netherite)
    e.pick_dur = if (e.pick_tier == 0) 0.0 else 0.05 + randF32(&e.rng) * 0.95;
    e.axe_tier = randInt(&e.rng, 5);
    e.cobble_stacks = randInt(&e.rng, 6);
    e.used_slots = 8 + e.cobble_stacks * 2 + randInt(&e.rng, 20);
    if (e.used_slots > 36) e.used_slots = 36;
    e.lowest_slot_weight = if (e.cobble_stacks >= 3) 6.0 else if (e.cobble_stacks == 2) 24.0 else 55.0;
    e.food_count = randInt(&e.rng, 20);
    e.wood_count = randInt(&e.rng, 32);
    e.raw_iron = randInt(&e.rng, 10);
    e.iron_ingot = randInt(&e.rng, 8);
    e.coal = randInt(&e.rng, 16);
    e.diamonds = randInt(&e.rng, 4);
    e.has_table = if (randF32(&e.rng) < 0.5) 1 else 0;
    e.has_furnace = if (randF32(&e.rng) < 0.3) 1 else 0;
    e.near_chest = if (randF32(&e.rng) < 0.35) 1 else 0;
    e.near_drop = if (randF32(&e.rng) < 0.25) 1 else 0;
    e.near_animal = if (e.dim == 0 and e.underground == 0 and randF32(&e.rng) < 0.45) 1 else 0;
    e.near_crop = if (e.dim == 0 and e.underground == 0 and randF32(&e.rng) < 0.25) 1 else 0;
    e.near_ore = if (randF32(&e.rng) < 0.65) 1 else 0;
    e.near_wood = if (e.dim != 2 and e.underground == 0 and randF32(&e.rng) < 0.60) 1 else 0;
    e.hostile_dist = 4.0 + randF32(&e.rng) * 36.0;
    e.focus = randInt(&e.rng, 7);
    e.struct_missing = if (e.dim == 0 and e.underground == 0 and randF32(&e.rng) < 0.22) 0.15 + randF32(&e.rng) * 0.85 else 0.0;
    e.has_chasm_gap = if ((e.dim >= 1 and randF32(&e.rng) < 0.42) or randF32(&e.rng) < 0.14) 1 else 0;
    e.elev_delta = if (randF32(&e.rng) < 0.35) (randF32(&e.rng) * 2.0 - 1.0) else 0.0;
    e.expedition_active = if (e.focus == 5 or e.dim >= 1) 1 else 0;
}

pub export fn simResetBatch(envs: [*]EnvState, obs_out: [*]f32, n: u32, base_seed: u64) void {
    var i: usize = 0;
    while (i < n) : (i += 1) {
        resetEnv(&envs[i], base_seed ^ (@as(u64, i + 1) *% 0x9e3779b97f4a7c15));
        writeObs(&envs[i], obs_out + i * OBS_DIM);
    }
}

pub export fn simStepBatch(
    envs: [*]EnvState,
    actions: [*]const i32,
    obs_out: [*]f32,
    rewards_out: [*]f32,
    dones_out: [*]u8,
    n: u32,
) void {
    var i: usize = 0;
    while (i < n) : (i += 1) {
        var e = &envs[i];
        const act = actions[i];
        var rew: f32 = -0.05; // tiny time cost to encourage decisive progress

        // Natural metabolic tick
        e.step += 1;
        if (e.saturation > 0) {
            e.saturation = @max(0.0, e.saturation - 0.35);
        } else {
            e.food = @max(0.0, e.food - 0.25);
        }
        if (e.food <= 4.0) {
            e.hp = @max(0.0, e.hp - 1.0);
            rew -= 1.2;
        } else if (e.food >= 18.0 and e.hp < 20.0) {
            e.hp = @min(20.0, e.hp + 1.0);
        }

        // Hostile pressure: distance drifts every step; close mobs hurt, more so at night / underground.
        e.hostile_dist = clampF(e.hostile_dist + (randF32(&e.rng) - 0.5) * 9.0, 2.0, 40.0);
        if (e.hostile_dist < 6.0) {
            const exposure: f32 = if (e.is_night != 0 or e.underground != 0) 0.55 else 0.25;
            if (randF32(&e.rng) < exposure) {
                e.hp = @max(0.0, e.hp - 2.0);
                rew -= 0.6;
            }
        }

        // Execute selected survival action with realistic MC physics & utility rewards
        switch (act) {
            0 => { // eat
                if (e.food_count > 0 and (e.food <= 15.0 or e.hp <= 14.0)) {
                    const urgency: f32 = if (e.food <= 10.0 or e.hp <= 10.0) 3.6 else 2.2;
                    e.food_count -= 1;
                    e.food = @min(20.0, e.food + 7.0);
                    e.saturation = @min(20.0, e.saturation + 9.6);
                    e.hp = @min(20.0, e.hp + 2.5);
                    rew += urgency;
                } else {
                    rew -= 1.5; // wasted eat when full or no food
                }
            },
            1 => { // escape_surface
                if (e.dim == 0 and e.underground != 0 and e.y < 58.0 and e.focus != 1) {
                    e.underground = 0;
                    e.y = 66.0;
                    e.near_wood = 1;
                    e.near_animal = if (randF32(&e.rng) < 0.5) 1 else 0;
                    rew += 2.6;
                } else {
                    rew -= 1.4;
                }
            },
            2 => { // craft_tool
                if (canCraftBetterPick(e)) {
                    const need_urgent = (e.pick_tier == 0 or e.pick_dur < 0.15);
                    if (e.cobble_stacks >= 1 and (e.pick_tier < 2 or e.pick_dur < 0.15)) {
                        e.pick_tier = 2;
                        e.pick_dur = 1.0;
                        rew += if (need_urgent) 3.1 else 2.0;
                    } else if (e.wood_count >= 3 and (e.pick_tier == 0 or e.pick_dur < 0.15)) {
                        e.wood_count -= 2;
                        e.pick_tier = 1;
                        e.pick_dur = 1.0;
                        rew += 2.6;
                    } else {
                        rew -= 1.0;
                    }
                    e.has_table = 1;
                } else {
                    rew -= 1.6;
                }
            },
            3 => { // smelt_iron
                if (canSmeltIron(e)) {
                    e.raw_iron -= 3;
                    e.coal -= 1;
                    e.iron_ingot += 3;
                    e.has_furnace = 1;
                    rew += if (e.pick_tier < 3) 2.7 else 1.5;
                } else {
                    rew -= 1.5;
                }
            },
            4 => { // stash
                if (e.near_chest != 0 and e.used_slots >= 28 and e.lowest_slot_weight < 35.0) {
                    const freed = @min(10, e.used_slots - 14);
                    e.used_slots -= freed;
                    if (e.cobble_stacks > 1) e.cobble_stacks = 1;
                    e.lowest_slot_weight = 55.0;
                    rew += 2.4 + @as(f32, @floatFromInt(freed)) * 0.12;
                } else {
                    rew -= 1.4;
                }
            },
            5 => { // drop_clutter
                if (e.used_slots >= 33 and e.lowest_slot_weight <= 12.0 and e.near_chest == 0) {
                    e.used_slots -= 2;
                    if (e.cobble_stacks > 1) e.cobble_stacks -= 1;
                    e.lowest_slot_weight = if (e.cobble_stacks >= 3) 6.0 else 24.0;
                    rew += 2.3;
                } else {
                    rew -= 1.6;
                }
            },
            6 => { // pickup_drop
                if (e.near_drop != 0 and e.used_slots < 35) {
                    e.near_drop = 0;
                    e.used_slots = @min(36, e.used_slots + 1);
                    e.iron_ingot += 1;
                    rew += 2.0;
                } else {
                    rew -= 1.2;
                }
            },
            7 => { // hunt
                if (e.dim == 0 and e.near_animal != 0 and e.food_count < 10) {
                    e.food_count += 4;
                    e.near_animal = if (randF32(&e.rng) < 0.4) 1 else 0;
                    rew += if (e.food_count <= 5) 2.5 else 1.7;
                } else {
                    rew -= 1.2;
                }
            },
            8 => { // farm
                if (e.dim == 0 and e.underground == 0 and e.near_crop != 0) {
                    e.food_count += 3;
                    e.near_crop = 0;
                    rew += 1.9;
                } else {
                    rew -= 1.2;
                }
            },
            9 => { // gather_wood
                if (e.near_wood != 0 and e.used_slots < 35) {
                    const deficit_bonus: f32 = if (e.wood_count < 12) 1.8 else 0.7;
                    e.wood_count += 4;
                    if (e.axe_tier == 0) rew -= 0.25;
                    rew += deficit_bonus;
                } else {
                    rew -= 1.1;
                }
            },
            10 => { // gather_ore
                // Ore "seen" through terrain on the surface is rarely reachable: real data shows ~93% failure there.
                const surface = e.underground == 0 and e.y >= 58.0 and e.dim != 1;
                const reachable = !surface or randF32(&e.rng) < 0.07;
                if (e.near_ore != 0 and e.used_slots < 35 and !reachable) {
                    rew -= 0.5;
                } else if (e.near_ore != 0 and e.used_slots < 35) {
                    if (e.pick_tier == 0) {
                        rew -= 2.2; // bare-hand mining ore yields ZERO drops!
                    } else {
                        e.pick_dur = @max(0.0, e.pick_dur - 0.08);
                        if (e.pick_dur <= 0.01) e.pick_tier = 0;
                        if (e.dim == 1) {
                            e.coal += 2; // quartz/gold XP equivalent
                            rew += 1.6;
                        } else {
                            e.raw_iron += if (e.pick_tier >= 2) 2 else 0;
                            e.coal += 2;
                            if (e.y < 16.0 and e.pick_tier >= 3 and randF32(&e.rng) < 0.18) {
                                e.diamonds += 1;
                                rew += 1.0;
                            }
                            e.cobble_stacks = @min(6, e.cobble_stacks + 1);
                            e.used_slots = @min(36, e.used_slots + 1);
                            if (e.cobble_stacks >= 3) e.lowest_slot_weight = 6.0;
                            rew += if (e.pick_tier >= 2) 1.9 else 1.2;
                        }
                    }
                } else {
                    rew -= 1.2;
                }
            },
            11 => { // explore
                if (e.expedition_active != 0) {
                    rew -= 0.4; // prefer directed expedition_advance/bridge/stairs when on active expedition
                } else {
                    e.near_ore = if (randF32(&e.rng) < 0.65) 1 else 0;
                    e.near_wood = if (e.dim != 2 and e.underground == 0 and randF32(&e.rng) < 0.55) 1 else 0;
                    e.near_drop = if (randF32(&e.rng) < 0.25) 1 else 0;
                    e.near_chest = if (randF32(&e.rng) < 0.25) 1 else 0;
                    e.near_animal = if (e.dim == 0 and e.underground == 0 and randF32(&e.rng) < 0.4) 1 else 0;
                    rew += 0.45;
                }
            },
            12 => { // repair_structure
                if (e.struct_missing > 0.05 and (e.wood_count >= 4 or e.cobble_stacks >= 1)) {
                    const gain = 1.6 + e.struct_missing * 1.4;
                    e.struct_missing = 0.0;
                    if (e.wood_count >= 4) e.wood_count -= 2;
                    rew += gain;
                } else {
                    rew -= 1.3;
                }
            },
            13 => { // bridge_gap
                if (e.has_chasm_gap != 0 and e.cobble_stacks >= 1) {
                    e.has_chasm_gap = 0;
                    rew += if (e.dim >= 1 or e.expedition_active != 0) 2.8 else 2.2;
                } else {
                    rew -= 1.5;
                }
            },
            14 => { // build_stairs
                if (@abs(e.elev_delta) >= 0.15 and (e.cobble_stacks >= 1 or e.wood_count >= 6)) {
                    e.y = clampF(e.y + e.elev_delta * 8.0, -58.0, 220.0);
                    e.elev_delta *= 0.35;
                    if (@abs(e.elev_delta) < 0.12) e.elev_delta = 0.0;
                    rew += 2.6;
                } else {
                    rew -= 1.4;
                }
            },
            else => { // 15: expedition_advance
                if (e.expedition_active != 0 and e.has_chasm_gap == 0 and @abs(e.elev_delta) < 0.35) {
                    e.near_drop = if (randF32(&e.rng) < 0.30) 1 else 0;
                    e.near_chest = if (randF32(&e.rng) < 0.30) 1 else 0;
                    e.has_chasm_gap = if (e.dim >= 1 and randF32(&e.rng) < 0.25) 1 else 0;
                    e.elev_delta = if (e.dim == 2 and randF32(&e.rng) < 0.30) 0.45 else 0.0;
                    rew += 2.3;
                } else {
                    rew -= 1.3;
                }
            },
        }

        const done: u8 = if (e.hp <= 0.0 or e.step >= 48) 1 else 0;
        if (e.hp <= 0.0) rew -= 12.0;
        rewards_out[i] = rew;
        dones_out[i] = done;
        if (done != 0) {
            resetEnv(e, xorshift64(&e.rng));
        }
        writeObs(e, obs_out + i * OBS_DIM);
    }
}

// Generates realistic (20-dim slot+context feature -> target retention utility [0..1]) samples
// grounded in marginal diminishing returns, Nether gold armor, blast-proof cobblestone, and tool tiers.
pub export fn simSampleInvBatch(feats_out: [*]f32, targets_out: [*]f32, n: u32, seed: u64) void {
    var rng = seed;
    var i: usize = 0;
    while (i < n) : (i += 1) {
        const f = feats_out + i * INV_FEAT_DIM;
        @memset(f[0..INV_FEAT_DIM], 0);

        const dim = randInt(&rng, 3); // 0=overworld, 1=nether, 2=end
        const is_bridging: i32 = if (randF32(&rng) < 0.25) 1 else 0;
        const used_slots = 8 + randInt(&rng, 29);
        const near_chest: i32 = if (randF32(&rng) < 0.4) 1 else 0;
        const wearing_gold: i32 = if (randF32(&rng) < 0.5) 1 else 0;

        // Category: 0=rare, 1=best_tool, 2=dup_tool, 3=gold_armor, 4=spare_armor,
        // 5=food, 6=wood, 7=ore_ingot, 8=cobble, 9=other_bulk, 10=torch, 11=clutter
        const cat = randInt(&rng, 12);
        const stack_rank = randInt(&rng, 5); // 0=1st stack, 1=2nd, 2=3rd, 3=4th, 4=5th
        const enchanted: i32 = if (cat <= 4 and randF32(&rng) < 0.2) 1 else 0;
        const dur_ratio: f32 = if (cat >= 1 and cat <= 4) 0.05 + randF32(&rng) * 0.95 else 1.0;
        const count_frac: f32 = if (cat <= 4) 1.0 / 64.0 else (1.0 + randF32(&rng) * 63.0) / 64.0;

        // Pack 20-dim feature vector (1:1 synchronized with Go ExtractInvSlotFeatures!)
        f[0] = if (cat == 0) 1.0 else 0.0; // is_rare
        f[1] = if (cat == 1) 1.0 else 0.0; // is_best_tool
        f[2] = if (cat == 2) 1.0 else 0.0; // is_dup_tool
        f[3] = if (cat == 3) 1.0 else 0.0; // is_gold_armor
        f[4] = if (cat == 4) 1.0 else 0.0; // is_spare_armor
        f[5] = if (cat == 5) 1.0 else 0.0; // is_food
        f[6] = if (cat == 6) 1.0 else 0.0; // is_wood
        f[7] = if (cat == 7) 1.0 else 0.0; // is_ore_or_ingot
        f[8] = if (cat == 8) 1.0 else 0.0; // is_cobblestone
        f[9] = if (cat == 9) 1.0 else 0.0; // is_other_bulk
        f[10] = if (cat == 10) 1.0 else 0.0; // is_torch_or_utility
        f[11] = if (cat == 11) 1.0 else 0.0; // is_clutter
        f[12] = clampF(@as(f32, @floatFromInt(stack_rank)) / 4.0, 0, 1); // marginal stack index
        f[13] = if (enchanted != 0) 1.0 else 0.0;
        f[14] = dur_ratio;
        f[15] = count_frac;
        f[16] = if (dim == 1) 1.0 else 0.0; // in_nether
        f[17] = if (is_bridging != 0) 1.0 else 0.0;
        f[18] = clampF(@as(f32, @floatFromInt(used_slots)) / 36.0, 0, 1);
        f[19] = if (wearing_gold != 0) 1.0 else 0.0;
        _ = near_chest;

        // Ground-truth survival marginal utility [0..1]
        var u: f32 = 0.50;
        if (enchanted != 0 or cat == 0) {
            u = 0.96;
        } else if (cat == 1) {
            u = 0.92;
        } else if (cat == 2) {
            u = 0.16;
        } else if (cat == 3) {
            u = if (dim == 1 and wearing_gold == 0 and stack_rank == 0) 0.95 else 0.18;
        } else if (cat == 4) {
            u = 0.18;
        } else if (cat == 5) {
            u = if (stack_rank == 0) 0.86 else if (stack_rank == 1) (if (dim == 1) 0.75 else 0.62) else 0.34;
        } else if (cat == 6) {
            u = if (stack_rank == 0) 0.80 else if (stack_rank == 1) 0.42 else 0.20;
        } else if (cat == 7) {
            u = 0.82;
        } else if (cat == 8) { // cobblestone marginal curve!
            if (stack_rank == 0) {
                u = 0.72;
            } else if (stack_rank == 1) {
                u = if (dim == 1 or is_bridging != 0) 0.58 else 0.24;
            } else {
                u = 0.06;
            }
        } else if (cat == 9) { // netherrack / dirt / diorite / deepslate
            u = if (stack_rank == 0) 0.68 else if (stack_rank == 1) 0.22 else 0.05;
        } else if (cat == 10) {
            u = if (stack_rank == 0) 0.80 else 0.26;
        } else {
            u = 0.08;
        }
        // Slight inventory-scarcity pressure on low-tier surplus stacks
        if (used_slots >= 32 and stack_rank >= 2 and (cat == 8 or cat == 9 or cat == 11)) {
            u *= 0.85;
        }
        targets_out[i] = clampF(u, 0.0, 1.0);
    }
}

// Fast SIMD-friendly Zig MLP forward pass (for native verification / benchmarking).
pub export fn zigMlpLayerRelu(
    in_ptr: [*]const f32,
    w_ptr: [*]const f32, // [out_dim * in_dim]
    b_ptr: [*]const f32, // [out_dim]
    out_ptr: [*]f32,
    in_dim: u32,
    out_dim: u32,
    apply_relu: u32,
) void {
    const id: usize = @intCast(in_dim);
    const od: usize = @intCast(out_dim);
    var o: usize = 0;
    while (o < od) : (o += 1) {
        var acc: f32 = b_ptr[o];
        const row = w_ptr + o * id;
        var k: usize = 0;
        while (k < id) : (k += 1) {
            acc += row[k] * in_ptr[k];
        }
        if (apply_relu != 0 and acc < 0) acc = 0;
        out_ptr[o] = acc;
    }
}
