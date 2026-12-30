package tools

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func cropAgeOf(state int32) (int, bool, bool) { return proto.LookupCropAge(state) }

func isHoeTillable(name string) bool {
	switch name {
	case "grass_block", "dirt", "dirt_path", "coarse_dirt", "rooted_dirt":
		return true
	}
	return false
}

// prepareTillSpot makes (bx,by,bz) tillable: the block above must be air. Replaceable plants (grass, flowers,
// ferns...) are cleared; anything else is reported with a precise reason instead of a silent "no_effect".
func (tb *Toolbox) prepareTillSpot(ctx context.Context, bx, by, bz int) (reason, hint string) {
	above := tb.World.GetBlockName(bx, by+1, bz)
	if above == "" || world.IsAir(above) {
		return "", ""
	}
	if world.IsLiquid(above) {
		return "blocked_above", fmt.Sprintf("土块上方是 %s，不能耕地；选一块上方是空气的草/泥土。", above)
	}
	if !world.IsReplaceable(above) && !world.IsPassable(above) {
		return "blocked_above", fmt.Sprintf("土块上方被 %s 压着，锄头无法耕地；换一块上方是空气的草/泥土。", above)
	}
	if _, why := tb.digBlockAt(ctx, bx, by+1, bz); why != "" {
		return "blocked_above", fmt.Sprintf("土块上方的 %s 清不掉(%s)，换一块空地耕地。", above, why)
	}
	for i := 0; i < 6; i++ {
		if world.IsAir(tb.World.GetBlockName(bx, by+1, bz)) {
			return "", ""
		}
		time.Sleep(50 * time.Millisecond)
	}
	return "blocked_above", "清除上方植物后方块仍未变为空气，稍后重试。"
}

// tillHeadroomLocked reports whether the soil at (bx,by,bz) can be tilled and planted: air (or a clearable
// replaceable plant) directly above, and free space for the crop's own growth. Caller holds World.Mu.
func (tb *Toolbox) tillHeadroomLocked(bx, by, bz int) bool {
	above := tb.World.GetBlockNameLocked(bx, by+1, bz)
	if !(world.IsAir(above) || (world.IsReplaceable(above) && !world.IsLiquid(above))) {
		return false
	}
	return world.IsAir(tb.World.GetBlockNameLocked(bx, by+2, bz))
}

// boneMealAndHarvest fertilises immature crops near the player (bounded), then harvests and replants every crop
// that reached maturity. Returns (bone meal applications, harvested, replanted).
func (tb *Toolbox) boneMealAndHarvest(ctx context.Context, tr *TaskRunner, id, cropBlock, seedItem string, radius int, startDeath uint64) (int, int, int) {
	young := tb.findImmatureCrops(cropBlock, radius, 20)
	used := 0
	for i, pos := range young {
		if ctx.Err() != nil || tb.World.InvSummary()["bone_meal"] <= 0 || used >= 40 {
			break
		}
		if abort, _ := tb.taskDeathOrCrisis(startDeath); abort {
			break
		}
		tr.updateProgress(id, i, len(young), fmt.Sprintf("骨粉催熟 %s (%d/%d)", cropBlock, i+1, len(young)))
		for try := 0; try < 3; try++ {
			if tb.cropMature(pos) || ctx.Err() != nil || tb.World.InvSummary()["bone_meal"] <= 0 {
				break
			}
			// Target the crop block itself (not the farmland below).
			res := tb.runPhysicalStep(ctx, "use", map[string]any{
				"action": "interact", "item": "bone_meal",
				"x": float64(pos[0]), "y": float64(pos[1]), "z": float64(pos[2]),
			})
			if okv, _ := res["ok"].(bool); !okv {
				break
			}
			used++
		}
	}
	harvested, replanted := 0, 0
	for _, pos := range tb.findMatureCrops(cropBlock, radius, 24) {
		if ctx.Err() != nil {
			break
		}
		if dig := tb.runPhysicalStep(ctx, "dig", map[string]any{"x": float64(pos[0]), "y": float64(pos[1]), "z": float64(pos[2])}); dig["ok"] == true {
			harvested++
			if tb.World.InvSummary()[seedItem] > 0 {
				if pl := tb.runPhysicalStep(ctx, "place", map[string]any{"item": seedItem, "x": float64(pos[0]), "y": float64(pos[1]), "z": float64(pos[2])}); pl["ok"] == true {
					replanted++
				}
			}
		}
	}
	return used, harvested, replanted
}

func (tb *Toolbox) cropMature(pos [3]int) bool {
	st := tb.World.GetBlockState(pos[0], pos[1], pos[2])
	_, mature, ok := cropAgeOf(st)
	return ok && mature
}

func (tb *Toolbox) findImmatureCrops(cropBlock string, radius, limit int) [][3]int {
	return tb.scanCrops(cropBlock, radius, limit, false)
}

func (tb *Toolbox) findMatureCrops(cropBlock string, radius, limit int) [][3]int {
	return tb.scanCrops(cropBlock, radius, limit, true)
}

func (tb *Toolbox) scanCrops(cropBlock string, radius, limit int, wantMature bool) [][3]int {
	px, py, pz := tb.World.Pos()
	cx, cy, cz := int(px), int(py), int(pz)
	var out [][3]int
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	for dx := -radius; dx <= radius; dx++ {
		for dz := -radius; dz <= radius; dz++ {
			for dy := -4; dy <= 4; dy++ {
				bx, by, bz := cx+dx, cy+dy, cz+dz
				if tb.World.GetBlockNameLocked(bx, by, bz) != cropBlock {
					continue
				}
				if _, mature, ok := cropAgeOf(tb.World.GetBlockStateLocked(bx, by, bz)); ok && mature == wantMature {
					out = append(out, [3]int{bx, by, bz})
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		di := (out[i][0]-cx)*(out[i][0]-cx) + (out[i][2]-cz)*(out[i][2]-cz)
		dj := (out[j][0]-cx)*(out[j][0]-cx) + (out[j][2]-cz)*(out[j][2]-cz)
		return di < dj
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
