package tools

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// Structure registry + maintenance. Every designed build (house / farm) is recorded as a list of expected blocks.
// Maintenance diffs the record against the live world and repairs what is missing (creeper holes, broken
// windows, trampled farmland, dried-up water, gone torches) so structures stay healthy over time.

type StructBlock struct {
	Pos    [3]int `json:"p"`
	Item   string `json:"i"`
	Kind   string `json:"k,omitempty"` // "" = place item | "till" = hoe soil -> farmland | "water" = bucket source
	Facing string `json:"f,omitempty"`
	Half   string `json:"h,omitempty"`
}

type StructureRecord struct {
	ID        string        `json:"id"`
	Kind      string        `json:"kind"`
	Dim       string        `json:"dim"`
	CreatedAt int64         `json:"created_at"`
	Blocks    []StructBlock `json:"blocks"`
}

type structureStore struct {
	mu     sync.Mutex
	loaded bool
	sdb    *StateDB
	recs   map[string]*StructureRecord
}

func (tb *Toolbox) structsLocked() *structureStore {
	s := &tb.structs
	if !s.loaded {
		s.loaded = true
		s.recs = map[string]*StructureRecord{}
		if tb.WorldMem != nil && tb.WorldMem.sdb != nil {
			s.sdb = tb.WorldMem.sdb
			if s.sdb.db != nil {
				rows, err := s.sdb.db.Query(`SELECT id, kind, dim, created_at FROM structures`)
				if err == nil {
					for rows.Next() {
						r := &StructureRecord{}
						if rows.Scan(&r.ID, &r.Kind, &r.Dim, &r.CreatedAt) == nil && r.ID != "" {
							s.recs[r.ID] = r
						}
					}
					rows.Close()
				}
				brows, err := s.sdb.db.Query(`SELECT struct_id, x, y, z, item, kind, facing, half FROM structure_blocks ORDER BY struct_id ASC, idx ASC`)
				if err == nil {
					for brows.Next() {
						var sid string
						var sb StructBlock
						if brows.Scan(&sid, &sb.Pos[0], &sb.Pos[1], &sb.Pos[2], &sb.Item, &sb.Kind, &sb.Facing, &sb.Half) == nil {
							if rec := s.recs[sid]; rec != nil {
								rec.Blocks = append(rec.Blocks, sb)
							}
						}
					}
					brows.Close()
				}
			}
		}
	}
	return s
}

func (s *structureStore) upsertRecordLocked(rec *StructureRecord) {
	if s.sdb == nil || s.sdb.db == nil || rec == nil || rec.ID == "" {
		return
	}
	tx, err := s.sdb.db.Begin()
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()
	dim := normalizeDimName(rec.Dim)
	if _, err := tx.Exec(`INSERT OR REPLACE INTO structures (id, kind, dim, created_at) VALUES (?, ?, ?, ?)`,
		rec.ID, rec.Kind, dim, rec.CreatedAt); err != nil {
		return
	}
	_, _ = tx.Exec(`DELETE FROM structure_blocks WHERE struct_id = ?`, rec.ID)
	stmt, err := tx.Prepare(`INSERT INTO structure_blocks (struct_id, idx, dim, x, y, z, item, kind, facing, half) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return
	}
	defer stmt.Close()
	for idx, b := range rec.Blocks {
		if _, err := stmt.Exec(rec.ID, idx, dim, b.Pos[0], b.Pos[1], b.Pos[2], b.Item, b.Kind, b.Facing, b.Half); err != nil {
			return
		}
	}
	_ = tx.Commit()
}

func (tb *Toolbox) registerStructure(rec StructureRecord) {
	if tb == nil || rec.ID == "" || len(rec.Blocks) == 0 {
		return
	}
	rec.Dim = normalizeDimName(rec.Dim)
	rec.CreatedAt = time.Now().Unix()
	tb.structs.mu.Lock()
	defer tb.structs.mu.Unlock()
	s := tb.structsLocked()
	s.recs[rec.ID] = &rec
	s.upsertRecordLocked(&rec)
	telemetry.Emit("struct_event", map[string]any{"kind": "designed", "sid": rec.ID, "skind": rec.Kind, "total": len(rec.Blocks)})
}

func (tb *Toolbox) structureRecords(dim string) []*StructureRecord {
	tb.structs.mu.Lock()
	defer tb.structs.mu.Unlock()
	s := tb.structsLocked()
	var out []*StructureRecord
	for _, r := range s.recs {
		if r.Dim == dim {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// blockSatisfiesState reports whether the live block state st fulfils the expectation sb.
func blockSatisfiesState(st int32, cur string, sb StructBlock) bool {
	switch sb.Kind {
	case "till":
		return cur == "farmland"
	case "water":
		return proto.IsWaterSource(st)
	}
	if sb.Item == "" {
		return true
	}
	return cur == sb.Item || (strings.Contains(cur, sb.Item) && !world.IsAir(cur))
}

// missingBlocks lists expectations not met in loaded chunks (unloaded cells are skipped, never "repaired").
func (tb *Toolbox) missingBlocks(rec *StructureRecord) []StructBlock {
	var out []StructBlock
	for _, sb := range rec.Blocks {
		if !tb.World.HasChunkAt(sb.Pos[0], sb.Pos[2]) {
			continue
		}
		st := tb.World.GetBlockState(sb.Pos[0], sb.Pos[1], sb.Pos[2])
		cur := proto.BlockNameByState(st)
		if cur == "" {
			continue
		}
		if !blockSatisfiesState(st, cur, sb) {
			out = append(out, sb)
		}
	}
	return out
}

func (r *StructureRecord) center() [3]int {
	var sx, sy, sz int
	for _, b := range r.Blocks {
		sx += b.Pos[0]
		sy += b.Pos[1]
		sz += b.Pos[2]
	}
	n := len(r.Blocks)
	if n == 0 {
		return [3]int{}
	}
	return [3]int{sx / n, sy / n, sz / n}
}

// StructureStatus is the compact health summary exposed to the brains through the world model.
type StructureStatus struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Total   int    `json:"total"`
	Missing int    `json:"missing"`
	DistM   int    `json:"dist_m"`
}

func (tb *Toolbox) structureStatuses(dim string, px, py, pz float64, within float64) []StructureStatus {
	var out []StructureStatus
	for _, r := range tb.structureRecords(dim) {
		c := r.center()
		d := dist3(float64(c[0]), float64(c[1]), float64(c[2]), px, py, pz)
		if d > within {
			continue
		}
		out = append(out, StructureStatus{ID: r.ID, Kind: r.Kind, Total: len(r.Blocks), Missing: len(tb.missingBlocks(r)), DistM: int(d)})
	}
	return out
}

// RepairStructures fixes missing blocks of registered structures near the player. Materials missing from the
// inventory are reported rather than guessed. Resumable: call again to continue after a time-budget stop.
func (tb *Toolbox) RepairStructures(ctx context.Context, args map[string]any) map[string]any {
	dim := tb.World.DimName()
	if dim == "" {
		dim = "overworld"
	}
	radius := float64(intArg(args, "radius", 48))
	onlyID := strArg(args, "id")
	px, py, pz := tb.World.Pos()
	deadline := time.Now().Add(maxBuildBudget)

	type job struct {
		rec     *StructureRecord
		missing []StructBlock
	}
	var jobs []job
	totalMissing := 0
	for _, r := range tb.structureRecords(dim) {
		if onlyID != "" && r.ID != onlyID {
			continue
		}
		c := r.center()
		if dist3(float64(c[0]), float64(c[1]), float64(c[2]), px, py, pz) > radius {
			continue
		}
		if m := tb.missingBlocks(r); len(m) > 0 {
			jobs = append(jobs, job{r, m})
			totalMissing += len(m)
		}
	}
	if len(jobs) == 0 {
		return map[string]any{"ok": true, "shape": "repair", "missing": 0, "hint": "附近已登记的建筑/农田完好，无需维修。"}
	}

	inv := tb.World.InvSummary()
	repaired, stillMissing := 0, 0
	needMore := map[string]int{}
	stopped := ""
	for _, j := range jobs {
		type gkey struct{ item, facing, half string }
		groups := map[gkey][][3]int{}
		var till, water [][3]int
		for _, sb := range j.missing {
			switch sb.Kind {
			case "till":
				till = append(till, sb.Pos)
			case "water":
				water = append(water, sb.Pos)
			default:
				k := gkey{sb.Item, sb.Facing, sb.Half}
				groups[k] = append(groups[k], sb.Pos)
			}
		}
		keys := make([]gkey, 0, len(groups))
		for k := range groups {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(a, b int) bool { return keys[a].item < keys[b].item })
		for _, k := range keys {
			pos := groups[k]
			have := inv[k.item]
			if have < len(pos) {
				needMore[k.item] += len(pos) - have
				stillMissing += len(pos) - have
				pos = pos[:have]
			}
			for i := 0; i < len(pos); i += houseChunk {
				if ctx.Err() != nil {
					stopped = "cancelled"
					break
				}
				if time.Now().After(deadline) {
					stopped = "time_budget"
					break
				}
				end := min(i+houseChunk, len(pos))
				raw := make([]any, 0, end-i)
				for _, p := range pos[i:end] {
					raw = append(raw, []any{float64(p[0]), float64(p[1]), float64(p[2])})
				}
				sub := map[string]any{"shape": "blocks", "blocks": raw, "item": k.item}
				if k.facing != "" {
					sub["facing"] = k.facing
				}
				if k.half != "" {
					sub["half"] = k.half
				}
				res := tb.Build(ctx, sub)
				if n, ok := res["placed"].(int); ok {
					repaired += n
				}
				if r, _ := res["reason"].(string); r != "" && r != "time_budget" {
					stopped = r
					break
				}
			}
			if stopped != "" {
				break
			}
		}
		if stopped == "" && len(water) > 0 && inv["water_bucket"] > 0 {
			for _, wp := range water {
				if tb.pourWaterAt(ctx, wp) {
					repaired++
				} else {
					stillMissing++
				}
			}
		} else if len(water) > 0 {
			needMore["water_bucket"]++
			stillMissing += len(water)
		}
		if stopped == "" && len(till) > 0 {
			if hoe := pickInvItem(inv, "", func(n string) bool { return strings.HasSuffix(n, "_hoe") }); hoe != "" {
				tillRepaired, consecFail := 0, 0
				for idx, tp := range till {
					if ctx.Err() != nil || time.Now().After(deadline) {
						stopped = "time_budget"
						stillMissing += len(till) - idx
						break
					}
					if consecFail >= 3 && tillRepaired == 0 {
						stillMissing += len(till) - idx
						break
					}
					res := tb.Use(ctx, map[string]any{"action": "interact", "item": hoe, "x": float64(tp[0]), "y": float64(tp[1]), "z": float64(tp[2])})
					if ok, _ := res["ok"].(bool); ok && tb.World.GetBlockName(tp[0], tp[1], tp[2]) == "farmland" {
						repaired++
						tillRepaired++
						consecFail = 0
					} else {
						stillMissing++
						consecFail++
					}
				}
			} else {
				needMore["hoe"]++
				stillMissing += len(till)
			}
		}
		if stopped != "" {
			break
		}
	}
	tb.syncInventoryNow()
	telemetry.Emit("struct_event", map[string]any{"kind": "repair", "sid": onlyID, "total": len(jobs), "missing": totalMissing, "done": repaired, "remaining": stillMissing, "dur_ms": time.Since(deadline.Add(-maxBuildBudget)).Milliseconds(), "detail": stopped})
	okOut := stopped == "" || (stopped == "time_budget" && repaired > 0)
	if totalMissing > 0 && repaired == 0 {
		okOut = false
	}
	out := map[string]any{
		"ok":        okOut,
		"shape":     "repair",
		"missing":   totalMissing,
		"repaired":  repaired,
		"remaining": stillMissing,
	}
	if len(needMore) > 0 {
		out["need_materials"] = needMore
		if !okOut && stopped == "" {
			out["reason"] = "insufficient_materials"
		}
		out["hint"] = "部分方块缺材料，备齐 need_materials 后再次 build(shape=repair) 继续维修。"
	} else if !okOut && stopped == "" {
		out["reason"] = "repair_stalled"
		out["hint"] = "本次维修未能恢复任何缺失方块（如耕地无法翻耕或位置受阻），请检查现场障碍，勿连续空转重试。"
	}
	if stopped != "" {
		out["reason"] = stopped
		if stopped == "time_budget" && repaired > 0 {
			out["hint"] = "时间预算用尽，再次调用 build(shape=repair) 继续维修。"
		}
	}
	return out
}

// pourWaterAt pours a water source into the (already dug) 1x1 cell p by ensuring a solid basin floor beneath p
// (so water never drains into a hollow cave below) and standing right on an adjacent rim block so the downward
// BucketItem.use() eye-ray cleanly hits the bottom floor (p[0], p[1]-1, p[2]) top face.
func (tb *Toolbox) pourWaterAt(ctx context.Context, p [3]int) bool {
	st := tb.World.GetBlockState(p[0], p[1], p[2])
	if proto.IsWaterSource(st) {
		return true
	}
	cur := proto.BlockNameByState(st)
	if !world.IsAir(cur) && !world.IsReplaceable(cur) {
		return false
	}
	if below := tb.World.GetBlockName(p[0], p[1]-1, p[2]); !world.IsSolid(below) {
		plugItem := pickInvItem(tb.World.InvSummary(), "", func(n string) bool {
			return n == "dirt" || n == "cobblestone" || n == "stone" || n == "cobbled_deepslate"
		})
		if plugItem != "" {
			tb.gotoNearBlock(ctx, [3]int{p[0], p[1] - 1, p[2]})
			_ = tb.Place(ctx, map[string]any{"item": plugItem, "x": float64(p[0]), "y": float64(p[1] - 1), "z": float64(p[2]), "_no_move": true})
		}
	}
	px, py, pz := tb.World.Pos()
	// Stand directly adjacent to the pit (horiz dist <= 1.5m, not 3+ blocks away) so eye ray clears the pit rim!
	bestEdge := [3]int{p[0] + 1, p[1] + 1, p[2]}
	bestD := math.MaxFloat64
	foundEdge := false
	for _, off := range [4][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}} {
		ex, ey, ez := p[0]+off[0], p[1]+1, p[2]+off[1]
		if tb.isSafeStand(ex, ey, ez) {
			d := math.Hypot(float64(ex)+0.5-px, float64(ez)+0.5-pz)
			if d < bestD {
				bestD = d
				bestEdge = [3]int{ex, ey, ez}
				foundEdge = true
			}
		}
	}
	horizToPit := math.Hypot(float64(p[0])+0.5-px, float64(p[2])+0.5-pz)
	if foundEdge && (horizToPit > 1.55 || horizToPit < 0.55 || math.Abs(py-float64(p[1]+1)) > 0.6) {
		_ = tb.Ctrl.Goto(ctx, float64(bestEdge[0])+0.5, float64(bestEdge[1]), float64(bestEdge[2])+0.5, 0.45, 8*time.Second)
	}
	clickTarget := [3]int{p[0], p[1] - 1, p[2]}
	if !world.IsSolid(tb.World.GetBlockName(clickTarget[0], clickTarget[1], clickTarget[2])) {
		for _, off := range [][3]int{{1, 0, 0}, {-1, 0, 0}, {0, 0, 1}, {0, 0, -1}} {
			nb := [3]int{p[0] + off[0], p[1] + off[1], p[2] + off[2]}
			if world.IsSolid(tb.World.GetBlockName(nb[0], nb[1], nb[2])) {
				clickTarget = nb
				break
			}
		}
	}
	_ = tb.Use(ctx, map[string]any{"action": "interact", "item": "water_bucket", "x": float64(clickTarget[0]), "y": float64(clickTarget[1]), "z": float64(clickTarget[2])})
	for i := 0; i < 8; i++ {
		if proto.IsWaterSource(tb.World.GetBlockState(p[0], p[1], p[2])) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func (tb *Toolbox) distToNearestDamaged(dim string) (StructureStatus, bool) {
	px, py, pz := tb.World.Pos()
	best := StructureStatus{}
	found := false
	for _, st := range tb.structureStatuses(dim, px, py, pz, 64) {
		if st.Missing > 0 && (!found || st.DistM < best.DistM) {
			best, found = st, true
		}
	}
	return best, found
}

// maintainNearby is the cruise-time maintenance hook: if a registered structure nearby is damaged, repair it
// (rate limited). Returns true when it did work.
func (tb *Toolbox) maintainNearby(ctx context.Context) bool {
	tb.structs.mu.Lock()
	if time.Since(tb.lastMaintainAt) < 90*time.Second {
		tb.structs.mu.Unlock()
		return false
	}
	tb.lastMaintainAt = time.Now()
	tb.structs.mu.Unlock()
	dim := tb.World.DimName()
	if dim == "" {
		dim = "overworld"
	}
	st, ok := tb.distToNearestDamaged(dim)
	if !ok {
		return false
	}
	res := tb.RepairStructures(ctx, map[string]any{"id": st.ID, "radius": float64(64)})
	n, _ := res["repaired"].(int)
	return n > 0
}

func describeStatuses(sts []StructureStatus) string {
	var parts []string
	for _, s := range sts {
		parts = append(parts, fmt.Sprintf("%s 缺%d/%d(%dm)", s.ID, s.Missing, s.Total, s.DistM))
	}
	return strings.Join(parts, "; ")
}

var _ = math.Abs
