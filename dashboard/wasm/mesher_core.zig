// Full zero-GC Zig -> WebAssembly voxel meshing engine for moo-mc 3D observatory.
// Handles RLE section decoding, FNV-1a hashing, pooled 16^3 section storage,
// 18x18x18 padded neighborhood assembly, BFS block-light propagation, 15-bit cave
// occlusion connectivity, 4-corner smooth AO, exact 2D greedy meshing, and all 5
// vertex-packed render buckets natively in WASM.
//
// Compiled with:
//   zig build-exe -target wasm32-freestanding -O ReleaseFast -fno-entry -rdynamic \
//     dashboard/wasm/mesher_core.zig -femit-bin=dashboard/static/mesher_core.wasm

const std = @import("std");
const alloc = std.heap.wasm_allocator;

const P_STRIDE_Z: usize = 18;
const P_STRIDE_Y: usize = 324; // 18 * 18
const PAD_LEN: usize = 5832; // 18 * 18 * 18

const PAD_OFF: [6]isize = .{
    @as(isize, P_STRIDE_Y),
    -@as(isize, P_STRIDE_Y),
    @as(isize, P_STRIDE_Z),
    -@as(isize, P_STRIDE_Z),
    1,
    -1,
};

const AO_CURVE: [4]f64 = .{ 0.48, 0.68, 0.85, 1.0 };
const DIR_SHADE: [6]f64 = .{ 1.0, 0.68, 0.92, 0.92, 0.84, 0.84 };
const DIR_NORM_I8: [6][3]i8 = .{
    .{ 0, 127, 0 },
    .{ 0, -127, 0 },
    .{ 0, 0, 127 },
    .{ 0, 0, -127 },
    .{ 127, 0, 0 },
    .{ -127, 0, 0 },
};

// Model flag bits
const MF_AO: u8 = 1 << 0;
const MF_EMISSIVE: u8 = 1 << 1;
const MF_FULL_GREEDY: u8 = 1 << 2;
const MF_OPAQUE_OCC: u8 = 1 << 3;

const FaceData = struct {
    tile: i32,
    tint: i32,
    cull_dir: i8,
    norm_i8: [3]i8,
    shade: f64,
    verts: [20]f64, // 4 corners * [px, py, pz, lu, lv]
    unrotated_uv: bool,
};

const MeshBucket = struct {
    has_tile_origin: bool = false,
    cap_v: usize = 0,
    cap_i: usize = 0,
    v_count: usize = 0,
    i_count: usize = 0,
    pos: []f32 = &.{},
    norm: []i8 = &.{},
    uv: []f32 = &.{},
    col: []u8 = &.{},
    tile_origin: []f32 = &.{},
    idx: []u32 = &.{},

    fn init(self: *MeshBucket, init_quads: usize, has_tile_origin: bool) bool {
        self.has_tile_origin = has_tile_origin;
        self.v_count = 0;
        self.i_count = 0;
        return self.ensure(init_quads * 4, init_quads * 6);
    }

    fn reset(self: *MeshBucket) void {
        self.v_count = 0;
        self.i_count = 0;
    }

    fn growSlice(comptime T: type, old: []T, new_len: usize) ?[]T {
        const next = alloc.alloc(T, new_len) catch return null;
        if (old.len > 0) {
            @memcpy(next[0..old.len], old);
            alloc.free(old);
        }
        return next;
    }

    fn ensure(self: *MeshBucket, add_v: usize, add_i: usize) bool {
        if (self.v_count + add_v > self.cap_v) {
            const next_cap = @max(@max(self.cap_v * 2, 256), self.v_count + add_v);
            self.pos = growSlice(f32, self.pos, next_cap * 3) orelse return false;
            self.norm = growSlice(i8, self.norm, next_cap * 3) orelse return false;
            self.uv = growSlice(f32, self.uv, next_cap * 2) orelse return false;
            self.col = growSlice(u8, self.col, next_cap * 3) orelse return false;
            if (self.has_tile_origin) {
                self.tile_origin = growSlice(f32, self.tile_origin, next_cap * 2) orelse return false;
            }
            self.cap_v = next_cap;
        }
        if (self.i_count + add_i > self.cap_i) {
            const next_cap = @max(@max(self.cap_i * 2, 384), self.i_count + add_i);
            self.idx = growSlice(u32, self.idx, next_cap) orelse return false;
            self.cap_i = next_cap;
        }
        return true;
    }
};

// Atlas parameters
var atlas_cols: u32 = 32;
var atlas_rows: u32 = 37;
var white_tile: i32 = 0;
var inv_cols: f64 = 1.0 / 32.0;
var inv_rows: f64 = 1.0 / 37.0;
var inv_w: f64 = 1.0 / 512.0;
var inv_h: f64 = 1.0 / 592.0;

// Static hot tables (undefined so they take 0 bytes in .wasm binary; zeroed in initMesher/buildSectionFull)
var state_model: [65536]u16 = undefined;
var state_occ_table: [65536]u8 = undefined;
var state_emit_table: [65536]u8 = undefined;
var num_states_loaded: usize = 0;

// Dynamically allocated model/face tables (exact size of vanilla_models.json)
var num_models_loaded: usize = 0;
var num_faces_loaded: usize = 0;
var model_flags: []u8 = &.{};
var model_alpha: []u8 = &.{};
var model_fluid: []u8 = &.{};
var model_emit: []u8 = &.{};
var model_face_start: []u32 = &.{};
var model_face_len: []u16 = &.{};
var model_greedy_face: []i32 = &.{};
var model_faces_flat: []u16 = &.{};
var face_table: []FaceData = &.{};

// Pooled 16x16x16 section storage in WASM memory
var max_section_slots: usize = 0;
var section_pool: []u16 = &.{};
var section_free_stack: []u16 = &.{};
var section_free_top: usize = 0;

// Scratch transfer buffers between JS and WASM
var rle_states_buf: [4096]u16 = undefined;
var rle_pairs_buf: [8192]u16 = undefined;
var neighbor_slots: [27]i32 = undefined;
var bin_upload_buf: []u8 = &.{};

// Hot per-section working arrays
var pad_state: [PAD_LEN]u16 = undefined;
var pad_occ: [PAD_LEN]u8 = undefined;
var pad_light: [PAD_LEN]u8 = undefined;
var light_queue: [PAD_LEN]u16 = undefined;
var vis_visited: [4096]u8 = undefined;
var vis_queue: [4096]u16 = undefined;
var solid_mask: [512]u8 = undefined;
var emitter_out: [24]f32 = undefined;

// 16x16 greedy scratch
var greedy_key: [256]u64 = undefined;
var greedy_tile: [256]i32 = undefined;
var greedy_tint: [256]i32 = undefined;
var greedy_ao: [256]u8 = undefined;
var greedy_light: [256]u8 = undefined;

// 5 output mesh buckets: 0=opaque, 1=cutout, 2=emissive, 3=emissiveTrans, 4=water
var buckets: [5]MeshBucket = .{ .{}, .{}, .{}, .{}, .{} };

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

fn faceDirShade(nx: f64, ny: f64, nz: f64) f64 {
    if (ny > 0.8) return 1.0;
    if (ny < -0.8) return 0.68;
    if (@abs(nz) > @abs(nx)) return 0.92;
    return 0.84;
}

fn jsRoundI8(v: f64) i8 {
    return @intFromFloat(@floor(v + 0.5));
}

fn isStandardUnrotatedUV(verts: *const [20]f64) bool {
    return @abs(verts[3]) < 0.01 and
        @abs(verts[4]) < 0.01 and
        @abs(verts[8]) < 0.01 and
        @abs(verts[9] - 16.0) < 0.01 and
        @abs(verts[13] - 16.0) < 0.01 and
        @abs(verts[14] - 16.0) < 0.01 and
        @abs(verts[18] - 16.0) < 0.01 and
        @abs(verts[19]) < 0.01;
}

export fn initMesher(
    a_cols: u32,
    a_rows: u32,
    w_tile: i32,
    n_states: u32,
    n_models: u32,
    n_faces: u32,
    total_mfaces: u32,
    max_secs: u32,
) u32 {
    atlas_cols = a_cols;
    atlas_rows = a_rows;
    white_tile = w_tile;
    inv_cols = 1.0 / @as(f64, @floatFromInt(a_cols));
    inv_rows = 1.0 / @as(f64, @floatFromInt(a_rows));
    inv_w = 1.0 / @as(f64, @floatFromInt(a_cols * 16));
    inv_h = 1.0 / @as(f64, @floatFromInt(a_rows * 16));

    num_states_loaded = @min(@as(usize, n_states), 65536);
    num_models_loaded = @as(usize, n_models);
    num_faces_loaded = @as(usize, n_faces);
    max_section_slots = @as(usize, max_secs);

    @memset(&state_model, 0);
    @memset(&state_occ_table, 0);
    @memset(&state_emit_table, 0);

    model_flags = alloc.alloc(u8, num_models_loaded) catch return 0;
    model_alpha = alloc.alloc(u8, num_models_loaded) catch return 0;
    model_fluid = alloc.alloc(u8, num_models_loaded) catch return 0;
    model_emit = alloc.alloc(u8, num_models_loaded) catch return 0;
    model_face_start = alloc.alloc(u32, num_models_loaded) catch return 0;
    model_face_len = alloc.alloc(u16, num_models_loaded) catch return 0;
    model_greedy_face = alloc.alloc(i32, num_models_loaded * 6) catch return 0;
    model_faces_flat = alloc.alloc(u16, @as(usize, total_mfaces)) catch return 0;
    face_table = alloc.alloc(FaceData, num_faces_loaded) catch return 0;

    @memset(model_flags, 0);
    @memset(model_alpha, 0);
    @memset(model_fluid, 0);
    @memset(model_emit, 0);
    @memset(model_face_start, 0);
    @memset(model_face_len, 0);
    @memset(model_greedy_face, -1);

    section_pool = alloc.alloc(u16, max_section_slots * 4096) catch return 0;
    section_free_stack = alloc.alloc(u16, max_section_slots) catch return 0;
    resetSectionPool();

    if (!buckets[0].init(2048, true)) return 0;
    if (!buckets[1].init(1024, false)) return 0;
    if (!buckets[2].init(256, false)) return 0;
    if (!buckets[3].init(128, false)) return 0;
    if (!buckets[4].init(512, false)) return 0;

    return 1;
}

fn readU16LE(b: []const u8, off: usize) u16 {
    return @as(u16, b[off]) | (@as(u16, b[off + 1]) << 8);
}

fn readU32LE(b: []const u8, off: usize) u32 {
    return @as(u32, b[off]) |
        (@as(u32, b[off + 1]) << 8) |
        (@as(u32, b[off + 2]) << 16) |
        (@as(u32, b[off + 3]) << 24);
}

fn readI32LE(b: []const u8, off: usize) i32 {
    return @bitCast(readU32LE(b, off));
}

fn readF32LE(b: []const u8, off: usize) f32 {
    return @bitCast(readU32LE(b, off));
}

export fn allocBinBuf(len: u32) ?[*]u8 {
    if (bin_upload_buf.len > 0) {
        alloc.free(bin_upload_buf);
        bin_upload_buf = &.{};
    }
    const n: usize = @as(usize, len);
    if (n == 0) return null;
    bin_upload_buf = alloc.alloc(u8, n) catch return null;
    return bin_upload_buf.ptr;
}

export fn getAtlasCols() u32 {
    return atlas_cols;
}

export fn getAtlasRows() u32 {
    return atlas_rows;
}

// Zero-parse binary loader for MOMB v1 (vanilla_models.bin):
// Parses header, stateModel, model metadata, model_faces_flat, and palette-indexed SoA faces
// directly inside Zig WASM linear memory, finalizes occupancy/emissive/greedy tables, and frees the upload buffer.
export fn loadModelsBin(len: u32, max_secs: u32) u32 {
    const n: usize = @as(usize, len);
    if (bin_upload_buf.len < n or n < 40) return 0;
    defer {
        if (bin_upload_buf.len > 0) {
            alloc.free(bin_upload_buf);
            bin_upload_buf = &.{};
        }
    }
    const b = bin_upload_buf[0..n];
    if (b[0] != 'M' or b[1] != 'O' or b[2] != 'M' or b[3] != 'B') return 0;
    const ver = readU32LE(b, 4);
    if (ver != 1) return 0;

    const a_cols = readU32LE(b, 8);
    const a_rows = readU32LE(b, 12);
    const w_tile = readI32LE(b, 16);
    const n_states = readU32LE(b, 20);
    const n_models = readU32LE(b, 24);
    const n_faces = readU32LE(b, 28);
    const total_mfaces = readU32LE(b, 32);
    const n_pal = readU32LE(b, 36);

    if (initMesher(a_cols, a_rows, w_tile, n_states, n_models, n_faces, total_mfaces, max_secs) == 0) {
        return 0;
    }

    var off: usize = 40;
    const st_bytes = @as(usize, n_states) * 2;
    const m_u8 = @as(usize, n_models);
    const m_u16 = m_u8 * 2;
    const mff_bytes = @as(usize, total_mfaces) * 2;
    const nf = @as(usize, n_faces);
    const np = @as(usize, n_pal);
    const need = 40 + st_bytes + m_u8 * 5 + m_u16 + mff_bytes + nf * (2 + 4 + 1 + 3) + np * 4 + nf * 20 * 2;
    if (need > n) return 0;

    // 1. stateModel[n_states]
    var si: usize = 0;
    while (si < num_states_loaded) : (si += 1) {
        state_model[si] = readU16LE(b, off + si * 2);
    }
    off += st_bytes;

    // 2. model meta SoA (k, alpha, fluid, emit, ao, face_len)
    const ks = b[off .. off + m_u8];
    off += m_u8;
    const als = b[off .. off + m_u8];
    off += m_u8;
    const fls = b[off .. off + m_u8];
    off += m_u8;
    const ems = b[off .. off + m_u8];
    off += m_u8;
    const aos = b[off .. off + m_u8];
    off += m_u8;
    const flens_off = off;
    off += m_u16;

    var mf_cursor: u32 = 0;
    var mi: usize = 1;
    while (mi < num_models_loaded) : (mi += 1) {
        const k = ks[mi];
        const alpha = als[mi];
        const fluid = fls[mi];
        const emit = ems[mi];
        const ao = aos[mi];
        const flen = readU16LE(b, flens_off + mi * 2);
        var fl: u8 = 0;
        if (ao != 0) fl |= MF_AO;
        if (emit > 0) fl |= MF_EMISSIVE;
        if (k == 1) fl |= MF_OPAQUE_OCC;
        if (k == 1 and alpha == 0 and emit == 0) fl |= MF_FULL_GREEDY;
        model_flags[mi] = fl;
        model_alpha[mi] = alpha;
        model_fluid[mi] = fluid;
        model_emit[mi] = emit;
        model_face_start[mi] = mf_cursor;
        model_face_len[mi] = flen;
        mf_cursor += @as(u32, flen);
    }

    // 3. model_faces_flat[total_mfaces]
    var mfi: usize = 0;
    while (mfi < @as(usize, total_mfaces)) : (mfi += 1) {
        model_faces_flat[mfi] = readU16LE(b, off + mfi * 2);
    }
    off += mff_bytes;

    // 4. faces SoA (tile u16, tint i32, cull i8, norm 3*i8)
    const tiles_off = off;
    off += nf * 2;
    const tints_off = off;
    off += nf * 4;
    const culls_off = off;
    off += nf;
    const norms_off = off;
    off += nf * 3;

    // 5. vertex f32 palette + 20 transposed u16 channels
    const pal_off = off;
    off += np * 4;
    const ch_base_off = off;
    const ch_stride = nf * 2;

    var fi: usize = 0;
    while (fi < nf) : (fi += 1) {
        const tile: i32 = @intCast(readU16LE(b, tiles_off + fi * 2));
        const tint: i32 = readI32LE(b, tints_off + fi * 4);
        const cull: i8 = @bitCast(b[culls_off + fi]);
        const nx_i8: i8 = @bitCast(b[norms_off + fi * 3]);
        const ny_i8: i8 = @bitCast(b[norms_off + fi * 3 + 1]);
        const nz_i8: i8 = @bitCast(b[norms_off + fi * 3 + 2]);
        const nx_f = @as(f64, @floatFromInt(nx_i8)) / 127.0;
        const ny_f = @as(f64, @floatFromInt(ny_i8)) / 127.0;
        const nz_f = @as(f64, @floatFromInt(nz_i8)) / 127.0;

        var verts: [20]f64 = undefined;
        var ch: usize = 0;
        while (ch < 20) : (ch += 1) {
            const p_idx: usize = @intCast(readU16LE(b, ch_base_off + ch * ch_stride + fi * 2));
            const v_f32: f32 = if (p_idx < np) readF32LE(b, pal_off + p_idx * 4) else 0.0;
            verts[ch] = @floatCast(v_f32);
        }

        face_table[fi] = .{
            .tile = tile,
            .tint = tint,
            .cull_dir = cull,
            .norm_i8 = .{ nx_i8, ny_i8, nz_i8 },
            .shade = faceDirShade(nx_f, ny_f, nz_f),
            .verts = verts,
            .unrotated_uv = isStandardUnrotatedUV(&verts),
        };
    }

    finalizeTables();
    return 1;
}

export fn finalizeTables() void {
    var st: usize = 1;
    while (st < num_states_loaded) : (st += 1) {
        const m_idx: usize = state_model[st];
        if (m_idx == 0 or m_idx >= num_models_loaded) continue;
        const fl = model_flags[m_idx];
        const fluid = model_fluid[m_idx];
        state_occ_table[st] = if ((fl & MF_OPAQUE_OCC) != 0) 1 else if (fluid == 1) 2 else if (fluid == 2) 3 else 0;
        const em = model_emit[m_idx];
        if (em > 0) state_emit_table[st] = if (em > 15) 15 else em;
    }

    @memset(model_greedy_face, -1);
    var m_idx: usize = 1;
    while (m_idx < num_models_loaded) : (m_idx += 1) {
        if ((model_flags[m_idx] & MF_FULL_GREEDY) == 0) continue;
        if (model_face_len[m_idx] != 6) continue;
        const fstart: usize = model_face_start[m_idx];
        var i: usize = 0;
        while (i < 6) : (i += 1) {
            const fid: usize = model_faces_flat[fstart + i];
            const fd = &face_table[fid];
            const cd = fd.cull_dir;
            if (cd >= 0 and cd < 6 and fd.unrotated_uv) {
                model_greedy_face[m_idx * 6 + @as(usize, @intCast(cd))] = @intCast(fid);
            }
        }
    }
}

export fn resetSectionPool() void {
    section_free_top = max_section_slots;
    var i: usize = 0;
    while (i < max_section_slots) : (i += 1) {
        section_free_stack[i] = @intCast(max_section_slots - 1 - i);
    }
}

export fn allocSectionSlot() i32 {
    if (section_free_top == 0) return -1;
    section_free_top -= 1;
    return @intCast(section_free_stack[section_free_top]);
}

export fn freeSectionSlot(slot: i32) void {
    if (slot < 0 or @as(usize, @intCast(slot)) >= max_section_slots) return;
    if (section_free_top >= max_section_slots) return;
    section_free_stack[section_free_top] = @intCast(slot);
    section_free_top += 1;
}

export fn getRleStatesPtr() [*]u16 {
    return &rle_states_buf;
}

export fn getRlePairsPtr() [*]u16 {
    return &rle_pairs_buf;
}

// Decodes RLE directly into section_pool[slot] and returns 32-bit FNV-1a hash.
export fn decodeRleIntoSlot(slot: i32, states_len: u32, rle_len: u32) u32 {
    if (slot < 0 or @as(usize, @intCast(slot)) >= max_section_slots) return 0;
    const base: usize = @as(usize, @intCast(slot)) * 4096;
    const dst = section_pool[base .. base + 4096];
    @memset(dst, 0);

    var pos: usize = 0;
    var i: usize = 0;
    const rlen: usize = @as(usize, rle_len);
    const slen: usize = @as(usize, states_len);
    while (i + 1 < rlen) : (i += 2) {
        const pal_idx: usize = rle_pairs_buf[i];
        const cnt: usize = rle_pairs_buf[i + 1];
        const end: usize = @min(4096, pos + cnt);
        const state_id: u16 = if (pal_idx < slen) rle_states_buf[pal_idx] else 0;
        if (state_id != 0 and end > pos) {
            @memset(dst[pos..end], state_id);
        }
        pos = end;
    }

    var h: u32 = 2166136261;
    var k: usize = 0;
    while (k < 4096) : (k += 1) {
        h ^= @as(u32, dst[k]);
        h *%= 16777619;
    }
    return h;
}

export fn getNeighborSlotsPtr() [*]i32 {
    return &neighbor_slots;
}

export fn getSolidMaskPtr() [*]u8 {
    return &solid_mask;
}

export fn getEmitterOutPtr() [*]f32 {
    return &emitter_out;
}

export fn getBucketVCount(b: u32) u32 {
    if (b >= 5) return 0;
    return @intCast(buckets[b].v_count);
}

export fn getBucketICount(b: u32) u32 {
    if (b >= 5) return 0;
    return @intCast(buckets[b].i_count);
}

export fn getBucketPosPtr(b: u32) [*]f32 {
    return buckets[b].pos.ptr;
}

export fn getBucketNormPtr(b: u32) [*]i8 {
    return buckets[b].norm.ptr;
}

export fn getBucketUvPtr(b: u32) [*]f32 {
    return buckets[b].uv.ptr;
}

export fn getBucketColPtr(b: u32) [*]u8 {
    return buckets[b].col.ptr;
}

export fn getBucketIdxPtr(b: u32) [*]u32 {
    return buckets[b].idx.ptr;
}

export fn getBucketTileOriginPtr(b: u32) [*]f32 {
    return buckets[b].tile_origin.ptr;
}

fn fillPaddedFromSlots() void {
    @memset(&pad_state, 0);

    // 1. Center 16x16x16 (slot at neighbor_slots[13])
    const c_slot = neighbor_slots[13];
    if (c_slot >= 0 and @as(usize, @intCast(c_slot)) < max_section_slots) {
        const src = section_pool[@as(usize, @intCast(c_slot)) * 4096 ..][0..4096];
        var ly: usize = 0;
        while (ly < 16) : (ly += 1) {
            const sy_off = ly << 8;
            const py_off = (ly + 1) * P_STRIDE_Y;
            var lz: usize = 0;
            while (lz < 16) : (lz += 1) {
                const sz_off = sy_off | (lz << 4);
                const pz_off = py_off + (lz + 1) * P_STRIDE_Z + 1;
                @memcpy(pad_state[pz_off .. pz_off + 16], src[sz_off .. sz_off + 16]);
            }
        }
    }

    // 2. 26 neighbor borders
    var dy_i: usize = 0;
    while (dy_i < 3) : (dy_i += 1) {
        const y_src0: usize = if (dy_i == 0) 15 else 0;
        const y_src1: usize = if (dy_i == 1) 16 else y_src0 + 1;
        const y_dst_base: usize = if (dy_i == 0) 0 else if (dy_i == 2) 17 else 1;
        var dz_i: usize = 0;
        while (dz_i < 3) : (dz_i += 1) {
            const z_src0: usize = if (dz_i == 0) 15 else 0;
            const z_src1: usize = if (dz_i == 1) 16 else z_src0 + 1;
            const z_dst_base: usize = if (dz_i == 0) 0 else if (dz_i == 2) 17 else 1;
            var dx_i: usize = 0;
            while (dx_i < 3) : (dx_i += 1) {
                const n_idx = dy_i * 9 + dz_i * 3 + dx_i;
                if (n_idx == 13) continue;
                const slot = neighbor_slots[n_idx];
                if (slot < 0 or @as(usize, @intCast(slot)) >= max_section_slots) continue;
                const src = section_pool[@as(usize, @intCast(slot)) * 4096 ..][0..4096];

                const x_src0: usize = if (dx_i == 0) 15 else 0;
                const x_src1: usize = if (dx_i == 1) 16 else x_src0 + 1;
                const x_dst_base: usize = if (dx_i == 0) 0 else if (dx_i == 2) 17 else 1;

                var ny = y_src0;
                while (ny < y_src1) : (ny += 1) {
                    const py_off = (if (dy_i == 1) ny + 1 else y_dst_base) * P_STRIDE_Y;
                    const sy_off = ny << 8;
                    var nz = z_src0;
                    while (nz < z_src1) : (nz += 1) {
                        const pz_off = py_off + (if (dz_i == 1) nz + 1 else z_dst_base) * P_STRIDE_Z;
                        const sz_off = sy_off | (nz << 4);
                        var nx = x_src0;
                        while (nx < x_src1) : (nx += 1) {
                            const st = src[sz_off | nx];
                            if (st != 0) {
                                pad_state[pz_off + (if (dx_i == 1) nx + 1 else x_dst_base)] = st;
                            }
                        }
                    }
                }
            }
        }
    }
}

fn prepareNeighborhoodAndLight(base_x: i32, base_y: i32, base_z: i32) u32 {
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
                            emitter_out[off] = @floatFromInt(base_x + @as(i32, @intCast(px - 1)));
                            emitter_out[off] += 0.5;
                            emitter_out[off + 1] = @floatFromInt(base_y + @as(i32, @intCast(py - 1)));
                            emitter_out[off + 1] += 0.72;
                            emitter_out[off + 2] = @floatFromInt(base_z + @as(i32, @intCast(pz - 1)));
                            emitter_out[off + 2] += 0.5;
                            emit_count += 1;
                        }
                    }
                }
                idx += 1;
            }
        }
    }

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

inline fn paddedCornerAO(p_idx: usize, cull_dir: i8, sx: isize, sy: isize, sz: isize) u8 {
    var s1: u8 = 0;
    var s2: u8 = 0;
    var cr: u8 = 0;
    const pi: isize = @intCast(p_idx);
    if (cull_dir == 0 or cull_dir == 1) {
        const base = pi + (if (cull_dir == 0) @as(isize, P_STRIDE_Y) else -@as(isize, P_STRIDE_Y));
        s1 = if (pad_occ[@intCast(base + sx)] == 1) 1 else 0;
        s2 = if (pad_occ[@intCast(base + sz * @as(isize, P_STRIDE_Z))] == 1) 1 else 0;
        cr = if (s1 != 0 and s2 != 0) 1 else if (pad_occ[@intCast(base + sx + sz * @as(isize, P_STRIDE_Z))] == 1) 1 else 0;
    } else if (cull_dir == 2 or cull_dir == 3) {
        const base = pi + (if (cull_dir == 2) @as(isize, P_STRIDE_Z) else -@as(isize, P_STRIDE_Z));
        s1 = if (pad_occ[@intCast(base + sx)] == 1) 1 else 0;
        s2 = if (pad_occ[@intCast(base + sy * @as(isize, P_STRIDE_Y))] == 1) 1 else 0;
        cr = if (s1 != 0 and s2 != 0) 1 else if (pad_occ[@intCast(base + sx + sy * @as(isize, P_STRIDE_Y))] == 1) 1 else 0;
    } else {
        const base = pi + (if (cull_dir == 4) @as(isize, 1) else -@as(isize, 1));
        s1 = if (pad_occ[@intCast(base + sz * @as(isize, P_STRIDE_Z))] == 1) 1 else 0;
        s2 = if (pad_occ[@intCast(base + sy * @as(isize, P_STRIDE_Y))] == 1) 1 else 0;
        cr = if (s1 != 0 and s2 != 0) 1 else if (pad_occ[@intCast(base + sz * @as(isize, P_STRIDE_Z) + sy * @as(isize, P_STRIDE_Y))] == 1) 1 else 0;
    }
    return if (s1 != 0 and s2 != 0) 0 else 3 - (s1 + s2 + cr);
}

fn emitNonGreedyFace(
    b: *MeshBucket,
    fd: *const FaceData,
    wx: i32,
    wy: i32,
    wz: i32,
    p_idx: usize,
    is_emissive: bool,
    do_ao: bool,
    fill_fluid_top: bool,
) void {
    if (!b.ensure(4, 6)) return;
    const tile: i32 = if (fd.tile >= 0) fd.tile else white_tile;
    const tint_int: i32 = fd.tint;
    const cull_dir: i8 = fd.cull_dir;

    const ac: i32 = @intCast(atlas_cols);
    const t_col: i32 = @mod(tile, ac);
    const t_row: i32 = @divTrunc(tile, ac);
    const tile_ox: f64 = @floatFromInt(t_col * 16);
    const tile_oy: f64 = @floatFromInt(t_row * 16);

    const tr: f64 = @floatFromInt(if (tint_int < 0) 255 else (tint_int >> 16) & 255);
    const tg: f64 = @floatFromInt(if (tint_int < 0) 255 else (tint_int >> 8) & 255);
    const tb: f64 = @floatFromInt(if (tint_int < 0) 255 else tint_int & 255);
    const shade: f64 = if (is_emissive) 1.0 else fd.shade;

    const nxi = fd.norm_i8[0];
    const nyi = fd.norm_i8[1];
    const nzi = fd.norm_i8[2];

    const v_start = b.v_count;
    const fw_x: f64 = @floatFromInt(wx);
    const fw_y: f64 = @floatFromInt(wy);
    const fw_z: f64 = @floatFromInt(wz);

    var ao0: u8 = 3;
    var ao1: u8 = 3;
    var ao2: u8 = 3;
    var ao3: u8 = 3;

    const bl: i32 = if (!is_emissive) blk: {
        const li: usize = if (cull_dir >= 0) @intCast(@as(isize, @intCast(p_idx)) + PAD_OFF[@intCast(cull_dir)]) else p_idx;
        break :blk pad_light[li];
    } else 0;

    var c: usize = 0;
    while (c < 4) : (c += 1) {
        const base = c * 5;
        const px = fd.verts[base];
        var py = fd.verts[base + 1];
        const pz = fd.verts[base + 2];
        if (fill_fluid_top and py > 0.8 and py < 1.0) py = 1.0;

        const lu = @max(0.06, @min(15.94, fd.verts[base + 3]));
        const lv = @max(0.06, @min(15.94, fd.verts[base + 4]));

        const vi = v_start + c;
        const v3 = vi * 3;
        const v2 = vi * 2;
        b.pos[v3] = @floatCast(fw_x + px);
        b.pos[v3 + 1] = @floatCast(fw_y + py);
        b.pos[v3 + 2] = @floatCast(fw_z + pz);
        b.norm[v3] = nxi;
        b.norm[v3 + 1] = nyi;
        b.norm[v3 + 2] = nzi;
        b.uv[v2] = @floatCast((tile_ox + lu) * inv_w);
        b.uv[v2 + 1] = @floatCast((tile_oy + lv) * inv_h);
        if (b.has_tile_origin) {
            b.tile_origin[v2] = -1.0;
            b.tile_origin[v2 + 1] = -1.0;
        }

        var ao_level: u8 = 3;
        if (do_ao) {
            const sx: isize = if (px < 0.5) -1 else 1;
            const sy: isize = if (py < 0.5) -1 else 1;
            const sz: isize = if (pz < 0.5) -1 else 1;
            ao_level = paddedCornerAO(p_idx, cull_dir, sx, sy, sz);
        }
        if (c == 0) ao0 = ao_level else if (c == 1) ao1 = ao_level else if (c == 2) ao2 = ao_level else ao3 = ao_level;

        const mult = shade * AO_CURVE[ao_level];
        var cr: i32 = @intFromFloat(tr * mult);
        var cg: i32 = @intFromFloat(tg * mult);
        var cb: i32 = @intFromFloat(tb * mult);
        if (bl > 0) {
            cr = @min(255, cr + bl * 7);
            cg = @min(255, cg + bl * 5);
            cb = @min(255, cb + bl * 2);
        }
        b.col[v3] = @intCast(cr);
        b.col[v3 + 1] = @intCast(cg);
        b.col[v3 + 2] = @intCast(cb);
    }

    var ic = b.i_count;
    const vs: u32 = @intCast(v_start);
    if (ao0 + ao2 > ao1 + ao3) {
        b.idx[ic] = vs;
        b.idx[ic + 1] = vs + 1;
        b.idx[ic + 2] = vs + 2;
        b.idx[ic + 3] = vs;
        b.idx[ic + 4] = vs + 2;
        b.idx[ic + 5] = vs + 3;
    } else {
        b.idx[ic] = vs + 1;
        b.idx[ic + 1] = vs + 2;
        b.idx[ic + 2] = vs + 3;
        b.idx[ic + 3] = vs + 1;
        b.idx[ic + 4] = vs + 3;
        b.idx[ic + 5] = vs;
    }
    ic += 6;
    b.v_count = v_start + 4;
    b.i_count = ic;
}

fn emitGreedyQuad(
    dir: usize,
    base_x: i32,
    base_y: i32,
    base_z: i32,
    slice: i32,
    gu0: i32,
    gv0: i32,
    W: i32,
    H: i32,
    tile: i32,
    tint_int: i32,
    ao_level: u8,
    block_light: u8,
) void {
    const b = &buckets[0];
    if (!b.ensure(4, 6)) return;
    const v_start = b.v_count;

    const ac: i32 = @intCast(atlas_cols);
    const t_col: i32 = @mod(tile, ac);
    const t_row: i32 = @divTrunc(tile, ac);
    const ox: f32 = @floatCast(@as(f64, @floatFromInt(t_col)) * inv_cols);
    const oy: f32 = @floatCast(@as(f64, @floatFromInt(t_row)) * inv_rows);

    const tr: f64 = @floatFromInt(if (tint_int < 0) 255 else (tint_int >> 16) & 255);
    const tg: f64 = @floatFromInt(if (tint_int < 0) 255 else (tint_int >> 8) & 255);
    const tb: f64 = @floatFromInt(if (tint_int < 0) 255 else tint_int & 255);
    const mult = DIR_SHADE[dir] * AO_CURVE[ao_level];
    var cr: i32 = @intFromFloat(tr * mult);
    var cg: i32 = @intFromFloat(tg * mult);
    var cb: i32 = @intFromFloat(tb * mult);
    const bl: i32 = block_light;
    if (bl > 0) {
        cr = @min(255, cr + bl * 7);
        cg = @min(255, cg + bl * 5);
        cb = @min(255, cb + bl * 2);
    }
    const n = DIR_NORM_I8[dir];

    var coords: [12]i32 = undefined;
    if (dir == 0) {
        const x = base_x + gu0;
        const y = base_y + slice + 1;
        const z = base_z + gv0;
        coords = .{ x, y, z, x, y, z + H, x + W, y, z + H, x + W, y, z };
    } else if (dir == 1) {
        const x = base_x + gu0;
        const y = base_y + slice;
        const z = base_z + gv0;
        coords = .{ x, y, z + H, x, y, z, x + W, y, z, x + W, y, z + H };
    } else if (dir == 2) {
        const x = base_x + gu0;
        const y = base_y + gv0;
        const z = base_z + slice + 1;
        coords = .{ x, y + H, z, x, y, z, x + W, y, z, x + W, y + H, z };
    } else if (dir == 3) {
        const x = base_x + gu0;
        const y = base_y + gv0;
        const z = base_z + slice;
        coords = .{ x + W, y + H, z, x + W, y, z, x, y, z, x, y + H, z };
    } else if (dir == 4) {
        const x = base_x + slice + 1;
        const y = base_y + gv0;
        const z = base_z + gu0;
        coords = .{ x, y + H, z + W, x, y, z + W, x, y, z, x, y + H, z };
    } else {
        const x = base_x + slice;
        const y = base_y + gv0;
        const z = base_z + gu0;
        coords = .{ x, y + H, z, x, y, z, x, y, z + W, x, y + H, z + W };
    }

    const fw: f32 = @floatFromInt(W);
    const fh: f32 = @floatFromInt(H);
    const uvs: [8]f32 = .{ 0, 0, 0, fh, fw, fh, fw, 0 };

    var c: usize = 0;
    while (c < 4) : (c += 1) {
        const vi = v_start + c;
        const v3 = vi * 3;
        const v2 = vi * 2;
        b.pos[v3] = @floatFromInt(coords[c * 3]);
        b.pos[v3 + 1] = @floatFromInt(coords[c * 3 + 1]);
        b.pos[v3 + 2] = @floatFromInt(coords[c * 3 + 2]);
        b.norm[v3] = n[0];
        b.norm[v3 + 1] = n[1];
        b.norm[v3 + 2] = n[2];
        b.uv[v2] = uvs[c * 2];
        b.uv[v2 + 1] = uvs[c * 2 + 1];
        b.tile_origin[v2] = ox;
        b.tile_origin[v2 + 1] = oy;
        b.col[v3] = @intCast(cr);
        b.col[v3 + 1] = @intCast(cg);
        b.col[v3 + 2] = @intCast(cb);
    }

    const vs: u32 = @intCast(v_start);
    const ic = b.i_count;
    b.idx[ic] = vs;
    b.idx[ic + 1] = vs + 1;
    b.idx[ic + 2] = vs + 2;
    b.idx[ic + 3] = vs;
    b.idx[ic + 4] = vs + 2;
    b.idx[ic + 5] = vs + 3;
    b.v_count = v_start + 4;
    b.i_count = ic + 6;
}

// One-call full section mesher: returns (visMask << 8) | emitCount.
export fn buildSectionFull(base_x: i32, base_y: i32, base_z: i32) u32 {
    fillPaddedFromSlots();
    const packed_res = prepareNeighborhoodAndLight(base_x, base_y, base_z);

    // 1. Build 512-byte solid bitmask for main-thread camera collision
    @memset(&solid_mask, 0);
    var ly: usize = 0;
    while (ly < 16) : (ly += 1) {
        const py_off = (ly + 1) * P_STRIDE_Y;
        const sy_off = ly << 8;
        var lz: usize = 0;
        while (lz < 16) : (lz += 1) {
            const pz_off = py_off + (lz + 1) * P_STRIDE_Z + 1;
            const sz_off = sy_off | (lz << 4);
            var lx: usize = 0;
            while (lx < 16) : (lx += 1) {
                if (pad_occ[pz_off + lx] == 1) {
                    const ci = sz_off | lx;
                    solid_mask[ci >> 3] |= @as(u8, 1) << @intCast(ci & 7);
                }
            }
        }
    }

    for (&buckets) |*b| b.reset();

    // 2. Greedy meshing pass over all 6 directions
    var dir: usize = 0;
    while (dir < 6) : (dir += 1) {
        const n_off = PAD_OFF[dir];
        const dir_i8: i8 = @intCast(dir);
        var slice: usize = 0;
        while (slice < 16) : (slice += 1) {
            @memset(&greedy_key, 0);
            var any_cell = false;

            var v: usize = 0;
            while (v < 16) : (v += 1) {
                const row_base = v << 4;
                var u: usize = 0;
                while (u < 16) : (u += 1) {
                    var lx: usize = undefined;
                    var ly2: usize = undefined;
                    var lz: usize = undefined;
                    if (dir == 0 or dir == 1) {
                        lx = u;
                        ly2 = slice;
                        lz = v;
                    } else if (dir == 2 or dir == 3) {
                        lx = u;
                        ly2 = v;
                        lz = slice;
                    } else {
                        lx = slice;
                        ly2 = v;
                        lz = u;
                    }
                    const p_idx = (ly2 + 1) * P_STRIDE_Y + (lz + 1) * P_STRIDE_Z + (lx + 1);
                    if (pad_occ[p_idx] != 1) continue;
                    const n_idx: usize = @intCast(@as(isize, @intCast(p_idx)) + n_off);
                    if (pad_occ[n_idx] == 1) continue;

                    const st = pad_state[p_idx];
                    const m_idx: usize = state_model[st];
                    const fid = model_greedy_face[m_idx * 6 + dir];
                    if (fid < 0) continue;

                    var ao0: u8 = undefined;
                    var ao1: u8 = undefined;
                    var ao2: u8 = undefined;
                    var ao3: u8 = undefined;
                    if (dir == 0 or dir == 1) {
                        ao0 = paddedCornerAO(p_idx, dir_i8, -1, 0, -1);
                        ao1 = paddedCornerAO(p_idx, dir_i8, -1, 0, 1);
                        ao2 = paddedCornerAO(p_idx, dir_i8, 1, 0, 1);
                        ao3 = paddedCornerAO(p_idx, dir_i8, 1, 0, -1);
                    } else if (dir == 2 or dir == 3) {
                        ao0 = paddedCornerAO(p_idx, dir_i8, -1, 1, 0);
                        ao1 = paddedCornerAO(p_idx, dir_i8, -1, -1, 0);
                        ao2 = paddedCornerAO(p_idx, dir_i8, 1, -1, 0);
                        ao3 = paddedCornerAO(p_idx, dir_i8, 1, 1, 0);
                    } else {
                        ao0 = paddedCornerAO(p_idx, dir_i8, 0, 1, -1);
                        ao1 = paddedCornerAO(p_idx, dir_i8, 0, -1, -1);
                        ao2 = paddedCornerAO(p_idx, dir_i8, 0, -1, 1);
                        ao3 = paddedCornerAO(p_idx, dir_i8, 0, 1, 1);
                    }

                    const fd = &face_table[@intCast(fid)];
                    if (ao0 != ao1 or ao1 != ao2 or ao2 != ao3) {
                        emitNonGreedyFace(
                            &buckets[0],
                            fd,
                            base_x + @as(i32, @intCast(lx)),
                            base_y + @as(i32, @intCast(ly2)),
                            base_z + @as(i32, @intCast(lz)),
                            p_idx,
                            false,
                            true,
                            false,
                        );
                        continue;
                    }

                    const tile: i32 = if (fd.tile >= 0) fd.tile else white_tile;
                    const tint: i32 = fd.tint;
                    const bl: u8 = pad_light[n_idx];
                    const bl_bucket: i32 = @intCast(bl >> 1);
                    const gi = row_base + u;
                    const hi: u64 = @intCast((tile + 1) * 32 + @as(i32, ao0) * 8 + bl_bucket);
                    const lo: u64 = @intCast((tint + 1) & 0x1ffffff);
                    greedy_key[gi] = (hi << 25) | lo;
                    greedy_tile[gi] = tile;
                    greedy_tint[gi] = tint;
                    greedy_ao[gi] = ao0;
                    greedy_light[gi] = bl;
                    any_cell = true;
                }
            }

            if (!any_cell) continue;

            // Exact 2D greedy rectangle sweep directly into emitGreedyQuad
            var gv: usize = 0;
            while (gv < 16) : (gv += 1) {
                var gu: usize = 0;
                while (gu < 16) {
                    const gi = (gv << 4) + gu;
                    const k = greedy_key[gi];
                    if (k == 0) {
                        gu += 1;
                        continue;
                    }
                    var w: usize = 1;
                    while (gu + w < 16 and greedy_key[gi + w] == k) : (w += 1) {}
                    var h: usize = 1;
                    outer: while (gv + h < 16) : (h += 1) {
                        const next_row = ((gv + h) << 4) + gu;
                        var du: usize = 0;
                        while (du < w) : (du += 1) {
                            if (greedy_key[next_row + du] != k) break :outer;
                        }
                    }
                    emitGreedyQuad(
                        dir,
                        base_x,
                        base_y,
                        base_z,
                        @intCast(slice),
                        @intCast(gu),
                        @intCast(gv),
                        @intCast(w),
                        @intCast(h),
                        greedy_tile[gi],
                        greedy_tint[gi],
                        greedy_ao[gi],
                        greedy_light[gi],
                    );
                    var dv: usize = 0;
                    while (dv < h) : (dv += 1) {
                        const row = ((gv + dv) << 4) + gu;
                        var du: usize = 0;
                        while (du < w) : (du += 1) {
                            greedy_key[row + du] = 0;
                        }
                    }
                    gu += w;
                }
            }
        }
    }

    // 3. Non-greedy pass (stairs, slabs, torches, grass, leaves, water, lava, glass, rotated logs, etc.)
    ly = 0;
    while (ly < 16) : (ly += 1) {
        const wy = base_y + @as(i32, @intCast(ly));
        const py_off = (ly + 1) * P_STRIDE_Y;
        var lz: usize = 0;
        while (lz < 16) : (lz += 1) {
            const wz = base_z + @as(i32, @intCast(lz));
            const pz_off = py_off + (lz + 1) * P_STRIDE_Z + 1;
            var lx: usize = 0;
            while (lx < 16) : (lx += 1) {
                const p_idx = pz_off + lx;
                const st = pad_state[p_idx];
                if (st == 0) continue;
                const m_idx: usize = state_model[st];
                if (m_idx == 0 or m_idx >= num_models_loaded) continue;

                const fl = model_flags[m_idx];
                const is_full_greedy = (fl & MF_FULL_GREEDY) != 0;
                const is_emissive = (fl & MF_EMISSIVE) != 0;
                const has_ao = (fl & MF_AO) != 0;
                const alpha = model_alpha[m_idx];
                const is_water = model_fluid[m_idx] == 1;
                const is_lava = pad_occ[p_idx] == 3;
                const bucket_idx: usize = if (is_emissive and alpha == 2)
                    3
                else if (is_emissive)
                    2
                else if (alpha == 2)
                    4
                else if (alpha == 1)
                    1
                else
                    0;

                const wx = base_x + @as(i32, @intCast(lx));
                const fill_fluid_top = (is_water and pad_occ[p_idx + P_STRIDE_Y] == 2) or
                    (is_lava and pad_occ[p_idx + P_STRIDE_Y] == 3);

                const fstart: usize = model_face_start[m_idx];
                const flen: usize = model_face_len[m_idx];
                var fi: usize = 0;
                while (fi < flen) : (fi += 1) {
                    const fid: i32 = @intCast(model_faces_flat[fstart + fi]);
                    const fd = &face_table[@intCast(fid)];
                    const cull_dir = fd.cull_dir;
                    if (is_full_greedy and cull_dir >= 0 and model_greedy_face[m_idx * 6 + @as(usize, @intCast(cull_dir))] == fid) {
                        continue;
                    }
                    if (cull_dir >= 0) {
                        const n_idx: usize = @intCast(@as(isize, @intCast(p_idx)) + PAD_OFF[@intCast(cull_dir)]);
                        const n_occ = pad_occ[n_idx];
                        if (n_occ == 1) continue;
                        if (is_water and n_occ == 2) continue;
                        if (is_lava and n_occ == 3) continue;
                        if (alpha > 0 and fd.tint == -1 and state_model[pad_state[n_idx]] == m_idx) continue;
                    }
                    const do_ao = has_ao and !is_emissive and cull_dir >= 0;
                    emitNonGreedyFace(&buckets[bucket_idx], fd, wx, wy, wz, p_idx, is_emissive, do_ao, fill_fluid_top);
                }
            }
        }
    }

    return packed_res;
}
