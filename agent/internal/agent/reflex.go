package agent

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/tools"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// reflexLoop runs a lightweight, LLM-independent survival reflex daemon at 4Hz.
// It ONLY acts when Toolbox.ActionMu.TryLock() succeeds (i.e. while the LLM is thinking
// or idle between turns), so it never interferes with active tool executions.
func (a *MooAgent) reflexLoop(ctx context.Context, tb *tools.Toolbox) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	var lastEatAt time.Time
	var lastSwingAt time.Time
	var lastDefenseLogAt time.Time
	var lastHazardLogAt time.Time

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		a.mu.RLock()
		paused := a.paused
		a.mu.RUnlock()
		if paused || tb == nil || tb.World == nil || tb.Ctrl == nil || tb.Client == nil {
			continue
		}

		// Never contend with an actively executing tool.
		if !tb.ActionMu.TryLock() {
			continue
		}

		a.runReflexTick(ctx, tb, &lastEatAt, &lastSwingAt, &lastDefenseLogAt, &lastHazardLogAt)
		tb.ActionMu.Unlock()
	}
}

func (a *MooAgent) runReflexTick(
	ctx context.Context,
	tb *tools.Toolbox,
	lastEatAt, lastSwingAt, lastDefenseLogAt, lastHazardLogAt *time.Time,
) {
	w := tb.World
	w.Mu.RLock()
	ready := w.PositionReady
	hp := w.Health
	food := w.Food
	air := w.Air
	sleeping := w.Sleeping
	px, py, pz := w.X, w.Y, w.Z
	selfID := w.EntityID

	// Find closest melee-range hostile (within 3.4 blocks).
	var closeHostile *world.Entity
	bestHostileDist := 3.4
	for _, e := range w.Entities {
		if e == nil || e.ID == selfID {
			continue
		}
		if !world.HostileNames[e.TypeName] && e.TypeName != "ender_dragon" {
			continue
		}
		d := math.Sqrt((e.X-px)*(e.X-px) + (e.Y-py)*(e.Y-py) + (e.Z-pz)*(e.Z-pz))
		if d < bestHostileDist {
			bestHostileDist = d
			cp := *e
			closeHostile = &cp
		}
	}
	w.Mu.RUnlock()

	if !ready || hp <= 0 || sleeping {
		return
	}

	ix, iy, iz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	feetBlk := w.GetBlockName(ix, iy, iz)
	headBlk := w.GetBlockName(ix, iy+1, iz)

	// 1. Hazard escape: lava / fire / drowning.
	inFireOrLava := feetBlk == "lava" || headBlk == "lava" || feetBlk == "fire" || headBlk == "fire" || feetBlk == "soul_fire"
	if inFireOrLava {
		if safeTarget, ok := findNearestSafeEscape(w, ix, iy, iz); ok {
			if time.Since(*lastHazardLogAt) > 3*time.Second {
				a.Log("SYS", fmt.Sprintf("[REFLEX] 脚下处于 %s，自动脱离至 [%d,%d,%d]", feetBlk, int(math.Floor(safeTarget.X)), int(math.Floor(safeTarget.Y)), int(math.Floor(safeTarget.Z))))
				*lastHazardLogAt = time.Now()
			}
			tb.Ctrl.SetTarget(&safeTarget)
			deadline := time.Now().Add(900 * time.Millisecond)
			for time.Now().Before(deadline) && ctx.Err() == nil {
				nx, ny, nz := w.Pos()
				nf := w.GetBlockName(int(math.Floor(nx)), int(math.Floor(ny)), int(math.Floor(nz)))
				if nf != "lava" && nf != "fire" && nf != "soul_fire" {
					break
				}
				time.Sleep(60 * time.Millisecond)
			}
			tb.Ctrl.Stop()
			return
		}
	}

	if air < 120 && (feetBlk == "water" || headBlk == "water") {
		if time.Since(*lastHazardLogAt) > 3*time.Second {
			a.Log("SYS", "[REFLEX] 水下氧气偏低，自动上浮换气")
			*lastHazardLogAt = time.Now()
		}
		upTarget := motion.Vec3{X: px, Y: py + 2.5, Z: pz}
		tb.Ctrl.SetTarget(&upTarget)
		time.Sleep(500 * time.Millisecond)
		tb.Ctrl.Stop()
		return
	}

	// 2. Close-range self-defense while LLM is thinking (instant single knockback swing, never blocks long).
	if closeHostile != nil && time.Since(*lastSwingAt) >= 650*time.Millisecond {
		equipBestMeleeForReflex(tb)
		tb.Ctrl.LookAt(closeHostile.X, closeHostile.Y+1.0, closeHostile.Z)
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayAttack, pk.VarInt(closeHostile.ID)))
		*lastSwingAt = time.Now()
		if time.Since(*lastDefenseLogAt) > 3*time.Second {
			a.Log("SYS", fmt.Sprintf("[REFLEX] 遭遇近身 %s (%.1fm)，自动挥剑击退", closeHostile.TypeName, bestHostileDist))
			*lastDefenseLogAt = time.Now()
		}
		return
	}

	// 3. Auto-eat to heal when hurt or hungry and not immediately in melee danger.
	needEat := (hp <= 15 && food < 20) || food <= 12
	if needEat && closeHostile == nil && time.Since(*lastEatAt) >= 6*time.Second {
		*lastEatAt = time.Now()
		res := tb.Use(ctx, map[string]any{"action": "eat"})
		if ok, _ := res["ok"].(bool); ok {
			if already, _ := res["alreadyFull"].(bool); !already {
				a.Log("SYS", fmt.Sprintf("[REFLEX] 自动进食回血: %v (HP=%.0f, food=%v)", res["ate"], hp, res["food"]))
			}
		}
	}
}

func findNearestSafeEscape(w *world.World, ix, iy, iz int) (motion.Vec3, bool) {
	bestDist2 := 999
	var best motion.Vec3
	found := false
	for dy := -1; dy <= 1; dy++ {
		for dx := -2; dx <= 2; dx++ {
			for dz := -2; dz <= 2; dz++ {
				if dx == 0 && dz == 0 && dy == 0 {
					continue
				}
				tx, ty, tz := ix+dx, iy+dy, iz+dz
				below := w.GetBlockName(tx, ty-1, tz)
				feet := w.GetBlockName(tx, ty, tz)
				head := w.GetBlockName(tx, ty+1, tz)
				if !world.IsSolid(below) || below == "lava" || below == "fire" || below == "soul_fire" || below == "magma_block" || below == "cactus" {
					continue
				}
				if !world.IsPassable(feet) || feet == "lava" || feet == "fire" || feet == "soul_fire" {
					continue
				}
				if !world.IsPassable(head) || head == "lava" || head == "fire" || head == "soul_fire" {
					continue
				}
				d2 := dx*dx + dy*dy + dz*dz
				if d2 < bestDist2 {
					bestDist2 = d2
					best = motion.Vec3{X: float64(tx) + 0.5, Y: float64(ty), Z: float64(tz) + 0.5}
					found = true
				}
			}
		}
	}
	return best, found
}

func equipBestMeleeForReflex(tb *tools.Toolbox) {
	tb.World.Mu.RLock()
	bestSlot := -1
	bestScore := 0
	for s := 0; s < 9; s++ {
		name := tb.World.Inv[36+s].Name
		if name == "" {
			continue
		}
		sc := 0
		switch {
		case strings.Contains(name, "netherite_sword"):
			sc = 100
		case strings.Contains(name, "diamond_sword"):
			sc = 90
		case strings.Contains(name, "iron_sword"):
			sc = 80
		case strings.Contains(name, "sword"):
			sc = 70
		case strings.Contains(name, "axe") && !strings.Contains(name, "pickaxe"):
			sc = 60
		}
		if sc > bestScore {
			bestScore = sc
			bestSlot = s
		}
	}
	curSlot := tb.World.HeldSlot
	tb.World.Mu.RUnlock()
	if bestSlot >= 0 && bestSlot != curSlot {
		tb.World.Mu.Lock()
		tb.World.HeldSlot = bestSlot
		tb.World.Mu.Unlock()
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlaySetCarriedItem, pk.Short(bestSlot)))
	}
}
