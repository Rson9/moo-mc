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

const maxBuildBlocks = 128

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
	item := normalizeItemKeyword(strArg(args, "item"))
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

	// Sort bottom-up by Y, then nearest-first within each layer so lower layers provide support for upper layers.
	px, py, pz := tb.World.Pos()
	sort.Slice(positions, func(i, j int) bool {
		if positions[i][1] != positions[j][1] {
			return positions[i][1] < positions[j][1]
		}
		di := dist3(float64(positions[i][0])+0.5, float64(positions[i][1]), float64(positions[i][2])+0.5, px, py, pz)
		dj := dist3(float64(positions[j][0])+0.5, float64(positions[j][1]), float64(positions[j][2])+0.5, px, py, pz)
		return di < dj
	})

	placed := 0
	cleared := 0
	skipped := 0
	var retryList [][3]int
	stoppedReason := ""

	digWithinReach := func(p [3]int) string {
		cpx, cpy, cpz := tb.World.Pos()
		if dist3(float64(p[0])+0.5, float64(p[1])+0.5, float64(p[2])+0.5, cpx, cpy+1.62, cpz) > 4.4 {
			mv := tb.Ctrl.GotoGoal(ctx, motion.NewGoalLookAtBlock(p[0], p[1], p[2], 3.8), nil, 0, 8*time.Second)
			if mv.Reason == "interrupted_by_damage" || mv.Reason == "interrupted_by_message" || mv.Reason == "cancelled" {
				return mv.Reason
			}
		}
		_, reason := tb.digBlockAt(ctx, p[0], p[1], p[2])
		return reason
	}

	runPass := func(targets [][3]int, collectRetries bool) [][3]int {
		var missed [][3]int
		for _, p := range targets {
			if ctx.Err() != nil {
				stoppedReason = "cancelled"
				break
			}
			cur := tb.World.GetBlockName(p[0], p[1], p[2])
			if isClear {
				if world.IsPassable(cur) {
					skipped++
					continue
				}
				reason := digWithinReach(p)
				if reason == "" {
					cleared++
				} else if reason == "interrupted_by_damage" || reason == "interrupted_by_message" || reason == "cancelled" {
					stoppedReason = reason
					break
				} else if collectRetries {
					missed = append(missed, p)
				}
				continue
			}

			// Already built with matching block.
			if cur == item || (strings.Contains(cur, item) && !world.IsPassable(cur)) {
				skipped++
				continue
			}
			// Clear obstructing non-passable block first.
			if !world.IsPassable(cur) {
				reason := digWithinReach(p)
				if reason == "interrupted_by_damage" || reason == "interrupted_by_message" || reason == "cancelled" {
					stoppedReason = reason
					break
				}
				if reason == "" {
					cleared++
				}
			}
			// Place target block (reuses Place's hotbar refill, support face scoring & step-back).
			res := tb.Place(ctx, map[string]any{
				"item": item,
				"x":    float64(p[0]),
				"y":    float64(p[1]),
				"z":    float64(p[2]),
			})
			if ok, _ := res["ok"].(bool); ok {
				placed++
			} else {
				reason, _ := res["reason"].(string)
				if reason == "no_item" || reason == "interrupted_by_damage" || reason == "interrupted_by_message" {
					stoppedReason = reason
					break
				}
				if collectRetries {
					missed = append(missed, p)
				}
			}
		}
		return missed
	}

	retryList = runPass(positions, true)
	var finalFailed [][3]int
	if stoppedReason == "" && len(retryList) > 0 {
		// Second diff-retry pass: blocks that previously lacked adjacent support often have support now.
		finalFailed = runPass(retryList, true)
	} else {
		finalFailed = retryList
	}

	out := map[string]any{
		"ok":        stoppedReason == "" && (placed > 0 || cleared > 0 || (skipped == len(positions) && len(finalFailed) == 0)),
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
