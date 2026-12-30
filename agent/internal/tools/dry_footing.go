package tools

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// Dry footing: floating / treading water is the wrong place to do work. Mining while !onGround is 5x slower
// (and 25x when submerged without Aqua Affinity), placing and interacting from the surface is unreliable, and the
// pathfinder keeps re-planning from a bobbing body. Before any physical work tool (dig / place / build / use) we
// therefore swim to the nearest solid, dry, safe standing spot first - unless the work itself is aquatic.

const (
	dryFootingMaxRadius = 16
	dryFootingCooldown  = 3 * time.Second
)

// nearestDryStand returns the closest standable cell (by horizontal then vertical distance) within radius of
// (cx,cy,cz), scanning y in [cy-1, cy+3]. stand reports whether a cell is a safe dry standing position.
func nearestDryStand(cx, cy, cz, radius int, stand func(x, y, z int) bool) ([3]int, bool) {
	return nearestDryStandScored(cx, cy, cz, radius, stand, nil)
}

func nearestDryStandScored(cx, cy, cz, radius int, stand func(x, y, z int) bool, penalty func(x, y, z int) float64) ([3]int, bool) {
	type cand struct {
		p [3]int
		d float64
	}
	var cands []cand
	for dx := -radius; dx <= radius; dx++ {
		for dz := -radius; dz <= radius; dz++ {
			for y := cy - 1; y <= cy+3; y++ {
				x, z := cx+dx, cz+dz
				if stand(x, y, z) {
					d := math.Hypot(float64(dx), float64(dz)) + 0.6*math.Abs(float64(y-cy))
					if penalty != nil {
						d += penalty(x, y, z)
					}
					cands = append(cands, cand{[3]int{x, y, z}, d})
				}
			}
		}
	}
	if len(cands) == 0 {
		return [3]int{}, false
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].d < cands[j].d })
	return cands[0].p, true
}

func isAquaticBlock(name string) bool {
	return name == "water" || name == "bubble_column" || strings.Contains(name, "kelp") || strings.Contains(name, "seagrass") ||
		strings.Contains(name, "coral") || strings.Contains(name, "prismarine") || name == "sea_lantern" ||
		name == "conduit" || name == "sea_pickle" || strings.Contains(name, "frogspawn") || strings.Contains(name, "turtle_egg")
}

// worksOnWater reports whether the tool call is intentionally aquatic (targets water/aquatic blocks, uses
// buckets/rods/boats/tridents), in which case standing in water is legitimate.
func (tb *Toolbox) worksOnWater(name string, args map[string]any) bool {
	item := strings.ToLower(strArg(args, "item"))
	for _, kw := range []string{"bucket", "fishing_rod", "boat", "raft", "trident", "kelp", "seagrass", "lily_pad", "frogspawn", "sea_pickle", "coral"} {
		if strings.Contains(item, kw) {
			return true
		}
	}
	if act := strings.ToLower(strArg(args, "action")); act == "fish" || act == "ride" || act == "mount" || act == "swim" {
		return true
	}
	if blk := strings.ToLower(strArg(args, "block")); blk != "" && isAquaticBlock(blk) {
		return true
	}
	if hasXYZ(args) && tb.World != nil {
		x, y, z := int(math.Floor(numArg(args, "x", 0))), int(math.Floor(numArg(args, "y", 0))), int(math.Floor(numArg(args, "z", 0)))
		if isAquaticBlock(tb.World.GetBlockName(x, y, z)) {
			return true
		}
	}
	if raw, ok := args["positions"].([]any); ok && tb.World != nil {
		for _, e := range raw {
			if p, ok := parsePos3(e); ok && isAquaticBlock(tb.World.GetBlockName(p[0], p[1], p[2])) {
				return true
			}
		}
	}
	return false
}

// ensureDryFooting swims to the nearest dry standing spot when the player is floating / submerged. It returns
// (moved, note): moved=true when a relocation was attempted; note explains an unresolved state for the caller.
func (tb *Toolbox) ensureDryFooting(ctx context.Context, name string, args map[string]any) (bool, string) {
	if tb == nil || tb.World == nil || tb.Ctrl == nil {
		return false, ""
	}
	switch name {
	case "dig", "place", "build", "use":
	default:
		return false, ""
	}
	px, py, pz := tb.World.Pos()
	bp := [3]int{int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))}
	feet := tb.World.GetBlockName(bp[0], bp[1], bp[2])
	eye := tb.World.GetBlockName(bp[0], int(math.Floor(py+1.62)), bp[2])
	under := tb.World.GetBlockName(bp[0], int(math.Floor(py-0.45)), bp[2])
	// Treading water at the top of a 1-block trench bobs py to y+0.02..0.20 (feet="air", under="water").
	surfaceBobbing := (under == "water" || under == "bubble_column") &&
		!world.IsSolid(feet) && feet != "lily_pad" && !strings.HasSuffix(feet, "_carpet")
	inWater := feet == "water" || feet == "bubble_column" || eye == "water" || eye == "bubble_column" || surfaceBobbing
	if !inWater {
		return false, ""
	}
	if tb.worksOnWater(name, args) {
		return false, ""
	}
	// Riding something (boat etc.) legitimately floats.
	tb.World.Mu.RLock()
	riding := tb.World.RidingID != 0
	tb.World.Mu.RUnlock()
	if riding {
		return false, ""
	}

	tb.dryMu.Lock()
	if time.Since(tb.lastDryAttempt) < dryFootingCooldown {
		tb.dryMu.Unlock()
		return false, ""
	}
	tb.lastDryAttempt = time.Now()
	tb.dryMu.Unlock()

	target, ok := nearestDryStandScored(bp[0], bp[1], bp[2], dryFootingMaxRadius, tb.isSafeStand, func(x, y, z int) float64 {
		if tb.World.GetBlockName(x, y-1, z) == "farmland" {
			return 3.5 // prefer stepping onto log/grass/stone banks rather than climbing onto farmland crops
		}
		return 0
	})
	if !ok {
		return false, "在水面且 16 格内找不到干燥落脚点，无法先上岸；操作效率/成功率会很低，建议先走到有陆地的方向。"
	}
	t0 := time.Now()
	// Use tight radius 0.45 (not 1.2) so an adjacent shore 1.0m from a 1-block water trench actually pulls us ashore!
	res := tb.Ctrl.Goto(ctx, float64(target[0])+0.5, float64(target[1]), float64(target[2])+0.5, 0.45, 8*time.Second)
	telemetry.Emit("footing", map[string]any{"tool": name, "ok": res.OK, "reason": res.Reason, "dist": int(math.Hypot(float64(target[0]-bp[0]), float64(target[2]-bp[2]))), "dur_ms": time.Since(t0).Milliseconds()})
	return true, ""
}
