package tools

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// Map-aware & vector telemetry:
//  1. block_ops: per-block dig/place spatial ledger (home zone, structural flag, protection reason)
//  2. motion_vectors: 5-second 3D polyline movement segments + risk exposure (hostile_dist, night, underground, water)
//  3. progress: 60-second KPI + vector-store / retrieval-cache health snapshot

const (
	samplerInterval      = 60 * time.Second
	motionVectorInterval = 5 * time.Second
)

func (tb *Toolbox) emitBlockOp(op, block string, pos [3]int, ok bool, reason, ctxName string, dur time.Duration) {
	if tb == nil || tb.World == nil || block == "" || world.IsAir(block) {
		return
	}
	dim := tb.World.DimName()
	if dim == "" {
		dim = "overworld"
	}
	wx, wy, wz := tb.World.Pos()
	playerPos := [3]int{int(math.Floor(wx)), int(math.Floor(wy)), int(math.Floor(wz))}
	home := tb.WorldMem != nil && tb.inHomeZone(dim, pos[0], pos[1], pos[2])
	structural := isStructuralBlock(block) || tb.isPlacedBlock(dim, pos[0], pos[1], pos[2])
	telemetry.Emit("block_op", map[string]any{
		"op": op, "dim": dim, "pos": pos, "player_pos": playerPos, "block": block, "ok": ok,
		"reason": telemetry.TruncateRunes(reason, 60), "home": home, "structural": structural,
		"ctx": ctxName, "dur_ms": dur.Milliseconds(),
	})
}

type motionSnap struct {
	ready       bool
	at          time.Time
	dim         string
	x, y, z     float64
	onWater     bool
	underground bool
	taskKind    string
}

// RunTelemetrySampler emits 5s motion_vector polylines and 60s progress + structure-health rows until ctx ends.
func (tb *Toolbox) RunTelemetrySampler(ctx context.Context) {
	progTick := time.NewTicker(samplerInterval)
	vecTick := time.NewTicker(motionVectorInterval)
	defer progTick.Stop()
	defer vecTick.Stop()

	var prev motionSnap
	for {
		select {
		case <-ctx.Done():
			return
		case <-vecTick.C:
			tb.sampleMotionVector(&prev)
		case <-progTick.C:
			tb.sampleProgress()
		}
	}
}

func (tb *Toolbox) riskContext() (dim string, px, py, pz float64, bp motion.BlockPos, onWater, underground, isNight bool, hostileDist float64, taskKind string) {
	dim = tb.World.DimName()
	if dim == "" {
		dim = "overworld"
	}
	var dayTime int64
	tb.World.Mu.RLock()
	px, py, pz = tb.World.X, tb.World.Y, tb.World.Z
	dayTime = tb.World.DayTime
	tb.World.Mu.RUnlock()

	bp = motion.BlockPos{X: int(math.Floor(px)), Y: int(math.Floor(py)), Z: int(math.Floor(pz))}
	feet := tb.World.GetBlockName(bp.X, bp.Y, bp.Z)
	onWater = feet == "water" || feet == "bubble_column"
	underground, _ = motion.IsUnderground(tb.World, bp)
	tDay := ((dayTime % 24000) + 24000) % 24000
	isNight = dim == "overworld" && tDay >= 12500 && tDay <= 23000
	hostileDist = 40.0
	if nh := tb.findNearestHostile(40, ""); nh != nil {
		hostileDist = math.Round(dist3(px, py, pz, nh.X, nh.Y, nh.Z)*10) / 10
	}
	if tb.Tasks != nil {
		if snap := tb.Tasks.Status(); snap != nil && snap.Status == "running" {
			taskKind = snap.Kind
		}
	}
	return
}

func (tb *Toolbox) sampleMotionVector(prev *motionSnap) {
	if tb == nil || tb.World == nil {
		return
	}
	tb.World.Mu.RLock()
	ready := tb.World.PositionReady
	lastTP := tb.World.LastTeleportAt
	tb.World.Mu.RUnlock()
	if !ready {
		return
	}
	now := time.Now()
	dim, px, py, pz, _, onWater, underground, isNight, hostileDist, taskKind := tb.riskContext()
	// Skip emitting a motion segment across same-dimension server teleports (e.g. End Gateway warp,
	// Ender Pearl land, respawn, or /tp) so instantaneous jumps never produce supersonic fake speeds.
	teleported := prev.ready && !lastTP.IsZero() && lastTP.After(prev.at)
	if prev.ready && prev.dim == dim && !teleported {
		dx, dy, dz := px-prev.x, py-prev.y, pz-prev.z
		d := math.Sqrt(dx*dx + dy*dy + dz*dz)
		dt := now.Sub(prev.at).Seconds()
		stateChanged := onWater != prev.onWater || underground != prev.underground || taskKind != prev.taskKind
		if d >= 0.5 || stateChanged || hostileDist <= 12.0 {
			speed := 0.0
			if dt > 0 {
				speed = math.Round((d/dt)*100) / 100
			}
			if speed <= 45.0 {
				telemetry.Emit("motion_vector", map[string]any{
					"dim":          dim,
					"x0":           math.Round(prev.x*100) / 100,
					"y0":           math.Round(prev.y*100) / 100,
					"z0":           math.Round(prev.z*100) / 100,
					"x1":           math.Round(px*100) / 100,
					"y1":           math.Round(py*100) / 100,
					"z1":           math.Round(pz*100) / 100,
					"dx":           math.Round(dx*100) / 100,
					"dy":           math.Round(dy*100) / 100,
					"dz":           math.Round(dz*100) / 100,
					"speed_mps":    speed,
					"on_water":     onWater,
					"underground":  underground,
					"is_night":     isNight,
					"hostile_dist": hostileDist,
					"task_kind":    taskKind,
				})
			}
		}
	}
	*prev = motionSnap{
		ready: true, at: now, dim: dim, x: px, y: py, z: pz,
		onWater: onWater, underground: underground, taskKind: taskKind,
	}
}

func (tb *Toolbox) sampleProgress() {
	if tb == nil || tb.World == nil {
		return
	}
	dim, px, py, pz, bp, onWater, underground, isNight, hostileDist, taskKind := tb.riskContext()
	tb.World.Mu.RLock()
	hp := tb.World.Health
	food := tb.World.Food
	invSlots := tb.World.Inv
	chunks := len(tb.World.Chunks)
	tb.World.Mu.RUnlock()

	invValue := 0.0
	for _, su := range ScoreInventorySlots(invSlots) {
		invValue += su.AssetValue
	}
	_, pickTier := bestCarriedToolForSpec(tb.World.InvSummary(), world.ToolPickaxe)
	wm := tb.ComputeSemanticWorldModel()
	sts := tb.structureStatuses(dim, px, py, pz, 1e9)
	total, missing := 0, 0
	for _, s := range sts {
		total += s.Total
		missing += s.Missing
		telemetry.Emit("struct_event", map[string]any{"kind": "health", "sid": s.ID, "skind": s.Kind, "total": s.Total, "missing": s.Missing})
	}
	var pois int
	var scanDone, scanSkip int64
	if tb.WorldMem != nil {
		tb.WorldMem.mu.RLock()
		pois = len(tb.WorldMem.pois)
		tb.WorldMem.mu.RUnlock()
		scanDone = tb.WorldMem.ChunksScanned.Load()
		scanSkip = tb.WorldMem.ChunksSkipped.Load()
	}
	vecChunks, vecBytes := 0, 0
	if tb.MapVec != nil {
		vecChunks, vecBytes = tb.MapVec.Totals()
	}
	stage := ""
	if tb.PlanHint != nil {
		stage = telemetry.TruncateRunes(strings.TrimSpace(tb.PlanHint()), 60)
	}
	telemetry.Emit("progress", map[string]any{
		"build": telemetry.BuildVersion(), "dim": dim, "pos": [3]int{bp.X, bp.Y, bp.Z}, "hp": hp, "food": food,
		"inv_used": wm.Storage.InvUsed, "inv_value": math.Round(invValue*10) / 10, "pick_tier": int(pickTier),
		"edible": wm.Food.CarriedEdible, "focus": tb.resolveAutoFocus("survival"), "stage": stage,
		"todo": telemetry.TruncateRunes(tb.activeTodoText(), 80), "task_kind": taskKind,
		"farmland": wm.Farm.Farmland, "crops_mature": wm.Farm.MatureCrops, "crops_growing": wm.Farm.GrowingCrops,
		"hydrated": wm.Farm.HydratedSoilNear, "structures": len(sts), "struct_total": total, "struct_missing": missing,
		"chunks": chunks, "pois": pois, "on_water": onWater,
		"vec_chunks": vecChunks, "vec_bytes": vecBytes,
		"scan_done": scanDone, "scan_skip": scanSkip,
		"supply_hits": tb.SupplyHits.Load(), "supply_misses": tb.SupplyMisses.Load(),
		"hostile_dist": hostileDist, "underground": underground, "is_night": isNight,
	})
}
