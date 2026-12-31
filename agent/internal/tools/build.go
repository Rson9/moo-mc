package tools

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

const (
	maxBuildBlocks = 128
	maxBuildBudget = 55 * time.Second
)

func (tb *Toolbox) hasSolidNeighbor(p [3]int) bool {
	if tb.World == nil {
		return true
	}
	dirs := [6][3]int{{0, -1, 0}, {0, 1, 0}, {1, 0, 0}, {-1, 0, 0}, {0, 0, 1}, {0, 0, -1}}
	for _, d := range dirs {
		if !world.IsPassable(tb.World.GetBlockName(p[0]+d[0], p[1]+d[1], p[2]+d[2])) {
			return true
		}
	}
	return false
}

func overlapsPlayerAABB(p [3]int, px, py, pz float64) bool {
	return float64(p[0]) < px+0.3 && float64(p[0]+1) > px-0.3 &&
		float64(p[1]) < py+1.8 && float64(p[1]+1) > py &&
		float64(p[2]) < pz+0.3 && float64(p[2]+1) > pz-0.3
}

// pickNextBuildIdx selects the next block index from pending using Baritone BuilderProcess
// principles:
//  1. Always prefer blocks ALREADY within reach (<= 4.35m) in the lowest active layers
//     ([minY, minY+1]) that have solid support and don't overlap the player's body -> zero walking.
//  2. Otherwise pick the closest block in the lowest active layer to the player's CURRENT
//     position (preferring blocks with solid support) so walls are traced continuously
//     instead of ping-ponging across the room.
func pickNextBuildIdx(
	pending [][3]int,
	px, py, pz float64,
	isClear bool,
	hasSupport func([3]int) bool,
) (idx int, inReach bool) {
	if len(pending) == 0 {
		return -1, false
	}
	minY := pending[0][1]
	for _, p := range pending[1:] {
		if p[1] < minY {
			minY = p[1]
		}
	}

	bestInReach := -1
	bestInReachScore := math.Inf(1)
	bestMove := -1
	bestMoveScore := math.Inf(1)

	for i, p := range pending {
		if p[1] > minY+1 {
			continue
		}
		d := dist3(float64(p[0])+0.5, float64(p[1])+0.5, float64(p[2])+0.5, px, py+1.62, pz)
		supported := isClear || hasSupport == nil || hasSupport(p)
		overlap := !isClear && overlapsPlayerAABB(p, px, py, pz)

		if d <= 4.35 && supported && !overlap {
			// Prefer lower Y slightly so foundations always precede upper courses, then nearest.
			score := float64(p[1]-minY)*1.2 + d
			if score < bestInReachScore {
				bestInReachScore = score
				bestInReach = i
			}
		}

		// For movement targets, stick strictly to minY (unless all minY lack support).
		if p[1] == minY {
			score := d
			if !supported {
				score += 50.0
			}
			if overlap {
				score += 6.0
			}
			if score < bestMoveScore {
				bestMoveScore = score
				bestMove = i
			}
		}
	}

	if bestInReach >= 0 {
		return bestInReach, true
	}
	if bestMove >= 0 {
		return bestMove, false
	}
	return 0, false
}

func parsePos3(v any) ([3]int, bool) {
	arr, ok := v.([]any)
	if !ok || len(arr) != 3 {
		return [3]int{}, false
	}
	var out [3]int
	for i := 0; i < 3; i++ {
		f, ok := arr[i].(float64)
		if !ok {
			return [3]int{}, false
		}
		out[i] = int(math.Round(f))
	}
	return out, true
}

func expandBuildPositions(shape string, from, to [3]int) [][3]int {
	minX, maxX := min(from[0], to[0]), max(from[0], to[0])
	minY, maxY := min(from[1], to[1]), max(from[1], to[1])
	minZ, maxZ := min(from[2], to[2]), max(from[2], to[2])

	var out [][3]int
	for y := minY; y <= maxY; y++ {
		for x := minX; x <= maxX; x++ {
			for z := minZ; z <= maxZ; z++ {
				include := false
				switch shape {
				case "solid", "box", "clear":
					include = true
				case "hollow", "hollow_box":
					onBoundary := x == minX || x == maxX || y == minY || y == maxY || z == minZ || z == maxZ
					include = onBoundary
				case "walls":
					onWall := x == minX || x == maxX || z == minZ || z == maxZ
					include = onWall
				default:
					include = true
				}
				if include {
					out = append(out, [3]int{x, y, z})
				}
			}
		}
	}
	return out
}

// Build implements a declarative layered builder (mini-Baritone BuilderProcess):
// executes bottom-up layer by layer with automatic obstacle clearing, hotbar refill,
// and a diff-based retry pass so constructing walls/floors/shelters takes 1 tool call instead of 30+.
func (tb *Toolbox) Build(ctx context.Context, args map[string]any) map[string]any {
	shape := strings.ToLower(strArg(args, "shape"))
	switch shape {
	case "house":
		return tb.buildHouse(ctx, args)
	case "farm":
		return tb.buildFarm(ctx, args)
	case "repair", "maintain":
		return tb.RepairStructures(ctx, args)
	case "stairs", "stair":
		return tb.buildStairsSync(ctx, args)
	}
	item := normalizeItemKeyword(strArg(args, "item"))
	if item != "" && tb.World != nil {
		// Resolve generic material keywords (planks/log/wool/...) to a concrete carried item before building.
		item = resolveInvMaterial(tb.World.InvSummary(), item)
	}
	if shape == "" {
		if _, hasBlocks := args["blocks"]; hasBlocks {
			shape = "blocks"
		} else {
			shape = "box"
		}
	}
	isClear := shape == "clear"
	if !isClear && item == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "建造需要指定 item（如 cobblestone / oak_planks），或将 shape 设为 clear。"}
	}
	facingArg := strings.ToLower(strings.TrimSpace(strArg(args, "facing")))
	if facingArg != "" {
		if _, _, _, ok := parseFacing(facingArg); !ok {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": "facing 仅支持 north / south / east / west / up / down。"}
		}
	}
	halfArg := strings.ToLower(strings.TrimSpace(strArg(args, "half")))
	if halfArg != "" && halfArg != "bottom" && halfArg != "top" {
		return map[string]any{"ok": false, "reason": "invalid_params", "hint": "half 仅支持 bottom / top。"}
	}

	var positions [][3]int
	if shape == "blocks" {
		rawList, ok := args["blocks"].([]any)
		if !ok || len(rawList) == 0 {
			return map[string]any{"ok": false, "reason": "missing_blocks", "hint": "shape=blocks 时请提供 blocks: [[x,y,z], ...]"}
		}
		for _, elem := range rawList {
			if p, ok := parsePos3(elem); ok {
				positions = append(positions, p)
			}
		}
	} else {
		from, ok1 := parsePos3(args["from"])
		to, ok2 := parsePos3(args["to"])
		if !ok1 || !ok2 {
			return map[string]any{"ok": false, "reason": "missing_bounds", "hint": "请提供 from:[x,y,z] 和 to:[x,y,z] 坐标范围。"}
		}
		positions = expandBuildPositions(shape, from, to)
	}

	if len(positions) == 0 {
		return map[string]any{"ok": false, "reason": "empty_blueprint", "hint": "蓝图坐标为空。"}
	}
	if len(positions) > maxBuildBlocks {
		return map[string]any{
			"ok":     false,
			"reason": "too_large",
			"count":  len(positions),
			"limit":  maxBuildBlocks,
			"hint":   fmt.Sprintf("单次建造上限 %d 格（当前 %d 格），请分段建造。", maxBuildBlocks, len(positions)),
		}
	}

	placed := 0
	cleared := 0
	skipped := 0
	var placedPositions [][3]int
	stoppedReason := ""
	startChat := tb.chatSeq()
	deadline := time.Now().Add(maxBuildBudget)

	// Pre-filter already-satisfied blocks so pending holds only actual work.
	pending := make([][3]int, 0, len(positions))
	for _, p := range positions {
		cur := tb.World.GetBlockName(p[0], p[1], p[2])
		if isClear {
			if world.IsPassable(cur) {
				skipped++
				continue
			}
		} else if cur == item || (strings.Contains(cur, item) && !world.IsPassable(cur)) {
			skipped++
			continue
		}
		pending = append(pending, p)
	}

	removePending := func(idx int) {
		last := len(pending) - 1
		pending[idx] = pending[last]
		pending = pending[:last]
	}

	moveTowardPending := func() (interrupted string) {
		px, py, pz := tb.World.Pos()
		minY := pending[0][1]
		for _, p := range pending[1:] {
			if p[1] < minY {
				minY = p[1]
			}
		}
		type cand struct {
			p     [3]int
			score float64
		}
		var cands []cand
		for _, p := range pending {
			if p[1] != minY {
				continue
			}
			d := dist3(float64(p[0])+0.5, float64(p[1])+0.5, float64(p[2])+0.5, px, py+1.62, pz)
			s := d
			if !isClear && !tb.hasSolidNeighbor(p) {
				s += 50.0
			}
			cands = append(cands, cand{p: p, score: s})
		}
		if len(cands) == 0 {
			return ""
		}
		sort.Slice(cands, func(i, j int) bool { return cands[i].score < cands[j].score })
		k := len(cands)
		if k > 8 {
			k = 8
		}
		goals := make([]motion.Goal, 0, k)
		for i := 0; i < k; i++ {
			p := cands[i].p
			goals = append(goals, motion.NewGoalLookAtBlock(p[0], p[1], p[2], 3.8))
		}
		mv := tb.Ctrl.GotoGoal(ctx, motion.GoalCompositeAny{Goals: goals}, nil, 0, 4*time.Second)
		if mv.Reason == "interrupted_by_damage" || mv.Reason == "interrupted_by_message" || mv.Reason == "cancelled" {
			return mv.Reason
		}
		return ""
	}

	var deferred [][3]int
	for len(pending) > 0 {
		if ctx.Err() != nil {
			stoppedReason = "cancelled"
			break
		}
		if tb.chatSeq() != startChat {
			stoppedReason = "interrupted_by_chat"
			break
		}
		if time.Now().After(deadline) {
			stoppedReason = "time_budget"
			break
		}

		px, py, pz := tb.World.Pos()
		idx, inReach := pickNextBuildIdx(pending, px, py, pz, isClear, tb.hasSolidNeighbor)
		if idx < 0 {
			break
		}

		if !inReach {
			if intr := moveTowardPending(); intr != "" {
				stoppedReason = intr
				break
			}
			px, py, pz = tb.World.Pos()
			idx, inReach = pickNextBuildIdx(pending, px, py, pz, isClear, tb.hasSolidNeighbor)
			if idx < 0 {
				break
			}
			if !inReach {
				// Target still unreachable after pathfinding; defer it instead of pacing forever.
				deferred = append(deferred, pending[idx])
				removePending(idx)
				continue
			}
		}

		p := pending[idx]
		removePending(idx)

		cur := tb.World.GetBlockName(p[0], p[1], p[2])
		if isClear {
			if world.IsPassable(cur) {
				skipped++
				continue
			}
			_, reason := tb.digBlockAt(withForceDig(ctx), p[0], p[1], p[2])
			if reason == "" {
				cleared++
			} else if reason == "interrupted_by_damage" || reason == "interrupted_by_message" || reason == "cancelled" {
				stoppedReason = reason
				pending = append(pending, p)
				break
			} else {
				deferred = append(deferred, p)
			}
			continue
		}

		if cur == item || (strings.Contains(cur, item) && !world.IsPassable(cur)) {
			skipped++
			continue
		}
		if !world.IsPassable(cur) {
			_, reason := tb.digBlockAt(ctx, p[0], p[1], p[2])
			if reason == "interrupted_by_damage" || reason == "interrupted_by_message" || reason == "cancelled" {
				stoppedReason = reason
				pending = append(pending, p)
				break
			}
			if reason == "" {
				cleared++
			}
		}

		placeArgs := map[string]any{
			"item":     item,
			"x":        float64(p[0]),
			"y":        float64(p[1]),
			"z":        float64(p[2]),
			"_no_move": true,
			"_op_ctx":  "build:" + shape,
		}
		if facingArg != "" {
			placeArgs["facing"] = facingArg
		}
		if halfArg != "" {
			placeArgs["half"] = halfArg
		}
		res := tb.Place(ctx, placeArgs)
		if ok, _ := res["ok"].(bool); ok {
			placed++
			placedPositions = append(placedPositions, p)
		} else {
			reason, _ := res["reason"].(string)
			if reason == "no_item" || reason == "interrupted_by_damage" || reason == "interrupted_by_message" {
				stoppedReason = reason
				pending = append(pending, p)
				break
			}
			deferred = append(deferred, p)
		}
	}

	finalFailed := append(deferred, pending...)
	if len(placedPositions) > 0 {
		dimName := tb.World.DimName()
		if dimName == "" {
			dimName = "overworld"
		}
		tb.markPlaced(dimName, placedPositions)
	}
	if placed > 0 || cleared > 0 {
		tb.syncInventoryNow()
	}

	out := map[string]any{
		"ok":        (stoppedReason == "" || stoppedReason == "time_budget") && (placed > 0 || cleared > 0 || (skipped == len(positions) && len(finalFailed) == 0)),
		"shape":     shape,
		"total":     len(positions),
		"placed":    placed,
		"cleared":   cleared,
		"skipped":   skipped,
		"remaining": len(finalFailed),
	}
	if item != "" {
		out["item"] = item
	}
	if stoppedReason != "" {
		out["reason"] = stoppedReason
	}
	if len(finalFailed) > 0 {
		limit := len(finalFailed)
		if limit > 8 {
			limit = 8
		}
		out["failedSample"] = finalFailed[:limit]
	}
	return out
}

func (tb *Toolbox) buildStairsSync(ctx context.Context, args map[string]any) map[string]any {
	if tb.World == nil {
		return map[string]any{"ok": false, "reason": "world_not_ready"}
	}
	if from, hasFrom := parsePos3(args["from"]); hasFrom && tb.Ctrl != nil {
		px, py, pz := tb.World.Pos()
		if dist3(float64(from[0])+0.5, float64(from[1]), float64(from[2])+0.5, px, py, pz) > 1.5 {
			mv := tb.Ctrl.Goto(ctx, float64(from[0])+0.5, float64(from[1]), float64(from[2])+0.5, 1.1, 10*time.Second)
			if mv.Reason == "interrupted_by_damage" {
				return map[string]any{"ok": false, "shape": "stairs", "reason": "interrupted_by_damage"}
			}
		}
	}
	dir := strings.TrimSpace(strArg(args, "direction"))
	if dir == "" {
		dir = strings.TrimSpace(strArg(args, "facing"))
	}
	vertical := strings.ToLower(strings.TrimSpace(strArg(args, "vertical")))
	steps := intArg(args, "count", intArg(args, "height", 0))
	if from, ok1 := parsePos3(args["from"]); ok1 {
		if to, ok2 := parsePos3(args["to"]); ok2 {
			dx, dy, dz := to[0]-from[0], to[1]-from[1], to[2]-from[2]
			if dir == "" {
				if math.Abs(float64(dx)) >= math.Abs(float64(dz)) {
					if dx >= 0 {
						dir = "east"
					} else {
						dir = "west"
					}
				} else {
					if dz >= 0 {
						dir = "south"
					} else {
						dir = "north"
					}
				}
			}
			if vertical == "" {
				if dy < 0 {
					vertical = "down"
				} else {
					vertical = "up"
				}
			}
			if steps <= 0 {
				steps = int(math.Abs(float64(dy)))
				if steps <= 0 {
					steps = int(math.Max(math.Abs(float64(dx)), math.Abs(float64(dz))))
				}
			}
		}
	}
	if vertical == "" {
		vertical = "up"
	}
	if steps <= 0 {
		steps = 6
	}
	prefItem := normalizeItemKeyword(strArg(args, "item"))
	status, summary, delta := tb.runStairTaskCore(ctx, nil, "build-stairs", dir, vertical, steps, prefItem, false)
	px, py, pz := tb.World.Pos()
	return map[string]any{
		"ok":       status == "completed",
		"shape":    "stairs",
		"status":   status,
		"summary":  summary,
		"end_pos":  [3]int{int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))},
		"invDelta": delta,
	}
}
