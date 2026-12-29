// Standalone zero-GC Zig -> WebAssembly voxel mesher kernel for moo-mc 3D observatory.
// Compiled with: zig build-exe -target wasm32-freestanding -O ReleaseFast -fno-entry -rdynamic mesher_core.zig -femit-bin=../static/mesher_core.wasm

const P_STRIDE_Z: usize = 18;
const P_STRIDE_Y: usize = 324; // 18 * 18
const PAD_LEN: usize = 5832; // 18 * 18 * 18

var state_occ_table: [65536]u8 = @splat(0);
var state_emit_table: [65536]u8 = @splat(0);

var pad_state: [PAD_LEN]u16 = @splat(0);
var pad_occ: [PAD_LEN]u8 = @splat(0);
var pad_light: [PAD_LEN]u8 = @splat(0);

var light_queue: [PAD_LEN]u16 = @splat(0);
var vis_visited: [4096]u8 = @splat(0);
var vis_queue: [4096]u16 = @splat(0);

// Packed interior emitter coords [lx, ly, lz] * up to 8 emitters = 24 bytes
var emitter_out: [24]u8 = @splat(0);

// 16x16 2D greedy merge scratch buffers
var greedy_key: [256]u64 = @splat(0);
// Output quads: 4 bytes per rect (u, v, w, h)
var greedy_rects: [256 * 4]u8 = @splat(0);

const pair_bit: [36]i8 = blk: {
    var t: [36]i8 = @splat(-1);
    var bit: i8 = 0;
    var a: usize = 0;
    while (a < 6) : (a += 1) {
        var b: usize = a + 1;
        while (b < 6) : (b += 1) {
            t[a * 6 + b] = bit;
            t[b * 6 + a] = bit;
            bit += 1;
        }
    }
    break :blk t;
};

export fn getStateOccTablePtr() [*]u8 {
    return &state_occ_table;
}

export fn getStateEmitTablePtr() [*]u8 {
    return &state_emit_table;
}

export fn getPadStatePtr() [*]u16 {
    return &pad_state;
}

export fn getPadOccPtr() [*]u8 {
    return &pad_occ;
}

export fn getPadLightPtr() [*]u8 {
    return &pad_light;
}

export fn getEmitterOutPtr() [*]u8 {
    return &emitter_out;
}

export fn getGreedyKeyPtr() [*]u64 {
    return &greedy_key;
}

export fn getGreedyRectsPtr() [*]u8 {
    return &greedy_rects;
}

// Populates pad_occ from pad_state, runs 18x18x18 BFS block-light propagation,
// and computes the 15-bit 6-face cave-culling visibility mask in one native pass.
// Returns (visMask << 8) | emitterCount (0..8).
export fn prepareNeighborhoodAndLight() u32 {
    @memset(&pad_light, 0);
    var q_head: usize = 0;
    var q_tail: usize = 0;
    var emit_count: u32 = 0;

    var idx: usize = 0;
    var py: usize = 0;
    while (py < 18) : (py += 1) {
        var pz: usize = 0;
        while (pz < 18) : (pz += 1) {
            var px: usize = 0;
            while (px < 18) : (px += 1) {
                const st = pad_state[idx];
                if (st == 0) {
                    pad_occ[idx] = 0;
                } else {
                    pad_occ[idx] = state_occ_table[st];
                    const em = state_emit_table[st];
                    if (em > 0) {
                        const lv: u8 = if (em > 15) 15 else em;
                        pad_light[idx] = lv;
                        light_queue[q_tail] = @intCast(idx);
                        q_tail += 1;
                        if (emit_count < 8 and em >= 7 and px >= 1 and px <= 16 and py >= 1 and py <= 16 and pz >= 1 and pz <= 16) {
                            const off: usize = @intCast(emit_count * 3);
                            emitter_out[off] = @intCast(px - 1);
                            emitter_out[off + 1] = @intCast(py - 1);
                            emitter_out[off + 2] = @intCast(pz - 1);
                            emit_count += 1;
                        }
                    }
                }
                idx += 1;
            }
        }
    }

    // BFS local block light propagation
    while (q_head < q_tail) {
        const cur: usize = light_queue[q_head];
        q_head += 1;
        const lv = pad_light[cur];
        if (lv <= 1) continue;
        const next_l: u8 = lv - 1;

        const cpy = cur / P_STRIDE_Y;
        const rem = cur - cpy * P_STRIDE_Y;
        const cpz = rem / P_STRIDE_Z;
        const cpx = rem - cpz * P_STRIDE_Z;

        if (cpx < 17) {
            const ni = cur + 1;
            if (pad_occ[ni] != 1 and pad_light[ni] < next_l) {
                pad_light[ni] = next_l;
                light_queue[q_tail] = @intCast(ni);
                q_tail += 1;
            }
        }
        if (cpx > 0) {
            const ni = cur - 1;
            if (pad_occ[ni] != 1 and pad_light[ni] < next_l) {
                pad_light[ni] = next_l;
                light_queue[q_tail] = @intCast(ni);
                q_tail += 1;
            }
        }
        if (cpz < 17) {
            const ni = cur + P_STRIDE_Z;
            if (pad_occ[ni] != 1 and pad_light[ni] < next_l) {
                pad_light[ni] = next_l;
                light_queue[q_tail] = @intCast(ni);
                q_tail += 1;
            }
        }
        if (cpz > 0) {
            const ni = cur - P_STRIDE_Z;
            if (pad_occ[ni] != 1 and pad_light[ni] < next_l) {
                pad_light[ni] = next_l;
                light_queue[q_tail] = @intCast(ni);
                q_tail += 1;
            }
        }
        if (cpy < 17) {
            const ni = cur + P_STRIDE_Y;
            if (pad_occ[ni] != 1 and pad_light[ni] < next_l) {
                pad_light[ni] = next_l;
                light_queue[q_tail] = @intCast(ni);
                q_tail += 1;
            }
        }
        if (cpy > 0) {
            const ni = cur - P_STRIDE_Y;
            if (pad_occ[ni] != 1 and pad_light[ni] < next_l) {
                pad_light[ni] = next_l;
                light_queue[q_tail] = @intCast(ni);
                q_tail += 1;
            }
        }
    }

    const vis_mask = computeVisibilityMask();
    return (vis_mask << 8) | emit_count;
}

fn computeVisibilityMask() u32 {
    @memset(&vis_visited, 0);
    var vis_mask: u32 = 0;

    var ly: usize = 0;
    while (ly < 16) : (ly += 1) {
        const y_edge = (ly == 0 or ly == 15);
        var lz: usize = 0;
        while (lz < 16) : (lz += 1) {
            const z_edge = (lz == 0 or lz == 15);
            var lx: usize = 0;
            while (lx < 16) : (lx += 1) {
                if (!y_edge and !z_edge and lx != 0 and lx != 15) continue;
                const c_idx = (ly << 8) | (lz << 4) | lx;
                if (vis_visited[c_idx] != 0) continue;
                const p_idx = (ly + 1) * P_STRIDE_Y + (lz + 1) * P_STRIDE_Z + (lx + 1);
                if (pad_occ[p_idx] == 1) continue;

                var q_head: usize = 0;
                var q_tail: usize = 0;
                vis_visited[c_idx] = 1;
                vis_queue[q_tail] = @intCast(c_idx);
                q_tail += 1;
                var touched: u32 = 0;

                while (q_head < q_tail) {
                    const cur: usize = vis_queue[q_head];
                    q_head += 1;
                    const x = cur & 15;
                    const z = (cur >> 4) & 15;
                    const y = cur >> 8;

                    if (y == 15) touched |= 1 << 0;
                    if (y == 0) touched |= 1 << 1;
                    if (z == 15) touched |= 1 << 2;
                    if (z == 0) touched |= 1 << 3;
                    if (x == 15) touched |= 1 << 4;
                    if (x == 0) touched |= 1 << 5;

                    const base_p = (y + 1) * P_STRIDE_Y + (z + 1) * P_STRIDE_Z + (x + 1);
                    if (x < 15) {
                        const ni = cur + 1;
                        if (vis_visited[ni] == 0 and pad_occ[base_p + 1] != 1) {
                            vis_visited[ni] = 1;
                            vis_queue[q_tail] = @intCast(ni);
                            q_tail += 1;
                        }
                    }
                    if (x > 0) {
                        const ni = cur - 1;
                        if (vis_visited[ni] == 0 and pad_occ[base_p - 1] != 1) {
                            vis_visited[ni] = 1;
                            vis_queue[q_tail] = @intCast(ni);
                            q_tail += 1;
                        }
                    }
                    if (z < 15) {
                        const ni = cur + 16;
                        if (vis_visited[ni] == 0 and pad_occ[base_p + P_STRIDE_Z] != 1) {
                            vis_visited[ni] = 1;
                            vis_queue[q_tail] = @intCast(ni);
                            q_tail += 1;
                        }
                    }
                    if (z > 0) {
                        const ni = cur - 16;
                        if (vis_visited[ni] == 0 and pad_occ[base_p - P_STRIDE_Z] != 1) {
                            vis_visited[ni] = 1;
                            vis_queue[q_tail] = @intCast(ni);
                            q_tail += 1;
                        }
                    }
                    if (y < 15) {
                        const ni = cur + 256;
                        if (vis_visited[ni] == 0 and pad_occ[base_p + P_STRIDE_Y] != 1) {
                            vis_visited[ni] = 1;
                            vis_queue[q_tail] = @intCast(ni);
                            q_tail += 1;
                        }
                    }
                    if (y > 0) {
                        const ni = cur - 256;
                        if (vis_visited[ni] == 0 and pad_occ[base_p - P_STRIDE_Y] != 1) {
                            vis_visited[ni] = 1;
                            vis_queue[q_tail] = @intCast(ni);
                            q_tail += 1;
                        }
                    }
                }

                var a: usize = 0;
                while (a < 6) : (a += 1) {
                    if ((touched & (@as(u32, 1) << @intCast(a))) == 0) continue;
                    var b: usize = a + 1;
                    while (b < 6) : (b += 1) {
                        if ((touched & (@as(u32, 1) << @intCast(b))) != 0) {
                            const pb: u5 = @intCast(pair_bit[a * 6 + b]);
                            vis_mask |= @as(u32, 1) << pb;
                        }
                    }
                }
                if (vis_mask == 0x7fff) return 0x7fff;
            }
        }
    }
    return vis_mask;
}

// Performs exact 2D greedy rectangle merging over greedy_key[0..256] (row-major v*16+u).
// Consumes merged entries in greedy_key (sets to 0) and writes quads (u, v, w, h) into greedy_rects.
// Returns number of merged rectangles.
export fn greedyMerge256() u32 {
    var rect_count: u32 = 0;
    var v: usize = 0;
    while (v < 16) : (v += 1) {
        var u: usize = 0;
        while (u < 16) {
            const k = greedy_key[v * 16 + u];
            if (k == 0) {
                u += 1;
                continue;
            }
            var w: usize = 1;
            while (u + w < 16 and greedy_key[v * 16 + u + w] == k) : (w += 1) {}
            var h: usize = 1;
            outer: while (v + h < 16) : (h += 1) {
                var uu: usize = 0;
                while (uu < w) : (uu += 1) {
                    if (greedy_key[(v + h) * 16 + u + uu] != k) break :outer;
                }
            }
            var dv: usize = 0;
            while (dv < h) : (dv += 1) {
                var du: usize = 0;
                while (du < w) : (du += 1) {
                    greedy_key[(v + dv) * 16 + u + du] = 0;
                }
            }
            const off: usize = @intCast(rect_count * 4);
            greedy_rects[off] = @intCast(u);
            greedy_rects[off + 1] = @intCast(v);
            greedy_rects[off + 2] = @intCast(w);
            greedy_rects[off + 3] = @intCast(h);
            rect_count += 1;
            u += w;
        }
    }
    return rect_count;
}
