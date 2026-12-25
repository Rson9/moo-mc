package tools

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func (tb *Toolbox) moveResult(mode string, res motion.GotoResult) map[string]any {
	if res.OK {
		out := map[string]any{
			"ok":      true,
			"mode":    mode,
			"arrived": res.Arrived,
			"moved":   res.Moved,
			"pos":     res.Pos,
			"near":    tb.nearSummary(),
		}
		if !res.Arrived && res.Moved >= 6 {
			out["hint"] = fmt.Sprintf("已顺利前进 %.0f 格但路途较远尚未抵达，可继续朝目标前进。", res.Moved)
		}
		return out
	}
	ways := tb.findWalkableWays()
	hint := "前方被挡住了，可以换个方向绕行或先 observe 查看周围地形。"
	if len(ways) > 0 {
		hint = "被挡住了。可用 self.ways 里的实测可走坐标绕开。"
	}
	return map[string]any{
		"ok":     false,
		"mode":   mode,
		"reason": res.Reason,
		"moved":  res.Moved,
		"pos":    res.Pos,
		"self": map[string]any{
			"pos":  res.Pos,
			"ways": ways,
		},
		"hint": hint,
	}
}

func (tb *Toolbox) isSafeStand(x, y, z int) bool {
	if y < -60 || y > 318 {
		return false
	}
	below := tb.World.GetBlockName(x, y-1, z)
	feet := tb.World.GetBlockName(x, y, z)
	head := tb.World.GetBlockName(x, y+1, z)
	if !world.IsSolid(below) || world.IsLiquid(below) || below == "lava" || below == "cactus" || below == "magma_block" || below == "fire" {
		return false
	}
	if !world.IsPassable(feet) || world.IsLiquid(feet) || feet == "fire" || feet == "sweet_berry_bush" {
		return false
	}
	if !world.IsPassable(head) || head == "lava" || head == "fire" {
		return false
	}
	return true
}

// safeTeleportY guarantees we never teleport the bot into mid-air or inside a solid block
// whenever the target chunk is loaded.
func (tb *Toolbox) safeTeleportY(ix, iz int, reqY float64, hasY bool) float64 {
	if !tb.World.HasChunkAt(ix, iz) {
		if hasY {
			return math.Floor(reqY)
		}
		return float64(HomePos[1])
	}

	refY := HomePos[1]
	if hasY {
		refY = int(math.Floor(reqY))
		if tb.isSafeStand(ix, refY, iz) {
			return float64(refY)
		}
	} else {
		_, py, _ := tb.World.Pos()
		if py >= -60 && py <= 318 {
			refY = int(math.Floor(py))
		}
	}

	maxD := 24
	if hasY {
		maxD = 16
	}
	for d := 0; d <= maxD; d++ {
		if tb.isSafeStand(ix, refY+d, iz) {
			return float64(refY + d)
		}
		if d > 0 && tb.isSafeStand(ix, refY-d, iz) {
			return float64(refY - d)
		}
	}
	if hasY {
		return math.Floor(reqY)
	}
	for y := min(318, refY+80); y >= max(-60, refY-60); y-- {
		if tb.isSafeStand(ix, y, iz) {
			return float64(y)
		}
	}
	return float64(HomePos[1])
}

// ensureUnstuckAfterTP waits briefly for the destination chunk to stream in after a teleport,
// and ONLY if the bot is actually suffocating inside solid blocks, nudges it to the nearest 3D safe spot.
// Returns (true, newPos) when a nudge was performed so callers can report it transparently.
func (tb *Toolbox) ensureUnstuckAfterTP() (bool, [3]int) {
	if tb.RCON == nil || tb.RCON.Password == "" {
		return false, [3]int{}
	}
	var ix, iy, iz int
	for i := 0; i < 8; i++ {
		time.Sleep(100 * time.Millisecond)
		nx, ny, nz := tb.World.Pos()
		ix, iy, iz = int(math.Floor(nx)), int(math.Floor(ny)), int(math.Floor(nz))
		if tb.World.HasChunkAt(ix, iz) {
			break
		}
	}
	if !tb.World.HasChunkAt(ix, iz) {
		return false, [3]int{}
	}
	feet := tb.World.GetBlockName(ix, iy, iz)
	head := tb.World.GetBlockName(ix, iy+1, iz)
	// Only rescue if feet or head is actually embedded in a solid block (not open air!).
	if world.IsPassable(feet) && world.IsPassable(head) {
		return false, [3]int{}
	}

	// Search local 3D neighborhood first (dx,dz in [-3,3], dy in [-4,4]) by nearest 3D distance,
	// so adjacent dug chambers are always preferred over jumping dozens of blocks vertically.
	bestFound := false
	bestDist2 := 1 << 30
	var bx, by, bz int
	for dx := -3; dx <= 3; dx++ {
		for dz := -3; dz <= 3; dz++ {
			cx, cz := ix+dx, iz+dz
			if !tb.World.HasChunkAt(cx, cz) {
				continue
			}
			for dy := -4; dy <= 4; dy++ {
				cy := iy + dy
				if cy < -60 || cy > 318 {
					continue
				}
				d2 := dx*dx + dy*dy + dz*dz
				if d2 >= bestDist2 {
					continue
				}
				if tb.isSafeStand(cx, cy, cz) {
					bestFound = true
					bestDist2 = d2
					bx, by, bz = cx, cy, cz
				}
			}
		}
	}

	// Fallback: search vertically outward (nearest |dy| first, max ±16) in the same column.
	if !bestFound {
		for d := 5; d <= 16; d++ {
			if tb.isSafeStand(ix, iy+d, iz) {
				bestFound, bx, by, bz = true, ix, iy+d, iz
				break
			}
			if tb.isSafeStand(ix, iy-d, iz) {
				bestFound, bx, by, bz = true, ix, iy-d, iz
				break
			}
		}
	}
	if !bestFound {
		return false, [3]int{}
	}

	_, _ = tb.RCON.ExecOne(tb.tpCoordsCmd(float64(bx)+0.5, float64(by), float64(bz)+0.5))
	time.Sleep(250 * time.Millisecond)
	return true, [3]int{bx, by, bz}
}

func (tb *Toolbox) currentDimension() string {
	if tb.World == nil {
		return "minecraft:overworld"
	}
	tb.World.Mu.RLock()
	dim := strings.TrimSpace(tb.World.Dimension)
	tb.World.Mu.RUnlock()
	if dim == "" || dim == "overworld" {
		return "minecraft:overworld"
	}
	if !strings.Contains(dim, ":") {
		return "minecraft:" + dim
	}
	return dim
}

// tpCoordsCmd builds an RCON teleport command in the bot's current dimension
// so teleporting inside the Nether or the End never warps the bot back to the Overworld.
func (tb *Toolbox) tpCoordsCmd(x, y, z float64) string {
	dim := tb.currentDimension()
	if dim != "minecraft:overworld" {
		return fmt.Sprintf("execute in %s run tp %s %.1f %.1f %.1f", dim, tb.Username, x, y, z)
	}
	return fmt.Sprintf("tp %s %.1f %.1f %.1f", tb.Username, x, y, z)
}

func (tb *Toolbox) Go(ctx context.Context, args map[string]any) map[string]any {
	mode := strArg(args, "mode")
	if mode == "" {
		mode = "point"
	}
	px, py, pz := tb.World.Pos()

	switch mode {
	case "turn":
		if _, hasX := args["x"]; hasX {
			tb.Ctrl.LookAt(numArg(args, "x", px), numArg(args, "y", py+1.5), numArg(args, "z", pz))
			return map[string]any{"ok": true, "mode": "turn"}
		}
		deg := float32(numArg(args, "degrees", 90))
		tb.World.Mu.Lock()
		tb.World.Yaw += deg
		yaw, pitch := tb.World.Yaw, tb.World.Pitch
		onGround := tb.World.OnGround
		tb.World.Mu.Unlock()
		var flags byte
		if onGround {
			flags = 1
		}
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayMovePlayerRot, pk.Float(yaw), pk.Float(pitch), pk.Byte(flags)))
		return map[string]any{"ok": true, "mode": "turn", "degrees": deg}

	case "tp":
		tb.Ctrl.Stop()
		if tb.RCON == nil || tb.RCON.Password == "" {
			return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置，无法传送。"}
		}
		var cmd string
		if mk := strArg(args, "mark"); mk != "" {
			m, ok := tb.Marks.Find(mk)
			if !ok {
				return map[string]any{"ok": false, "reason": "mark_not_found", "hint": "没有这个书签，先 mark(list) 查看。"}
			}
			ix, iz := m.Pos[0], m.Pos[2]
			sy := tb.safeTeleportY(ix, iz, float64(m.Pos[1]), true)
			cmd = fmt.Sprintf("tp %s %.1f %.1f %.1f", tb.Username, float64(ix)+0.5, sy, float64(iz)+0.5)
		} else if tgt := strArg(args, "target"); tgt != "" {
			if e := tb.findEntityByName(tgt, 256); e != nil {
				ix, iz := int(math.Floor(e.X)), int(math.Floor(e.Z))
				sy := tb.safeTeleportY(ix, iz, e.Y, true)
				cmd = tb.tpCoordsCmd(float64(ix)+0.5, sy, float64(iz)+0.5)
			} else {
				clean := reNonIdent.ReplaceAllString(tgt, "")
				if clean == "" {
					return map[string]any{"ok": false, "reason": "target_not_found", "hint": "未找到传送目标。"}
				}
				cmd = fmt.Sprintf("tp %s %s", tb.Username, clean)
			}
		} else if _, hasX := args["x"]; hasX {
			if _, hasZ := args["z"]; !hasZ {
				return map[string]any{"ok": false, "reason": "invalid_coords", "hint": "请同时提供 x 和 z 坐标。"}
			}
			tx := numArg(args, "x", float64(HomePos[0]))
			tz := numArg(args, "z", float64(HomePos[2]))
			_, hasY := args["y"]
			reqY := numArg(args, "y", float64(HomePos[1]))
			ix, iz := int(math.Floor(tx)), int(math.Floor(tz))
			sy := tb.safeTeleportY(ix, iz, reqY, hasY)
			cmd = tb.tpCoordsCmd(float64(ix)+0.5, sy, float64(iz)+0.5)
		} else {
			ix, iz := HomePos[0], HomePos[2]
			sy := tb.safeTeleportY(ix, iz, float64(HomePos[1]), true)
			cmd = fmt.Sprintf("tp %s %.1f %.1f %.1f", tb.Username, float64(ix)+0.5, sy, float64(iz)+0.5)
		}
		resp, err := tb.RCON.ExecOne(cmd)
		if err != nil {
			return map[string]any{"ok": false, "mode": "tp", "reason": "rcon_error", "error": err.Error()}
		}
		trimmed := strings.TrimSpace(resp)
		if strings.Contains(strings.ToLower(trimmed), "no entity was found") {
			return map[string]any{"ok": false, "mode": "tp", "reason": "target_not_found", "rcon": trimmed, "hint": "未找到该传送目标。"}
		}
		adjusted, unstuckPos := tb.ensureUnstuckAfterTP()
		nx, ny, nz := tb.World.Pos()
		out := map[string]any{
			"ok":   true,
			"mode": "tp",
			"pos":  [3]int{int(math.Floor(nx)), int(math.Floor(ny)), int(math.Floor(nz))},
			"rcon": trimmed,
			"near": tb.nearSummary(),
		}
		if adjusted {
			out["unstuckTo"] = unstuckPos
			out["hint"] = "目标坐标卡在实心方块内，已自动微调到附近最近安全空位。"
		}
		return out

	case "target":
		wanted := strArg(args, "target")
		var e *world.Entity
		if wanted == "" {
			e = tb.findNearestPlayer(36)
		} else {
			e = tb.findEntityByName(wanted, 36)
		}
		if e == nil {
			return map[string]any{"ok": false, "reason": "target_not_found", "hint": "附近 36 格内没找到目标，先 observe 看看。"}
		}
		// Re-track moving targets in 4s legs so we don't walk to a 14s-old position.
		var res motion.GotoResult
		for leg := 0; leg < 3; leg++ {
			res = tb.Ctrl.Goto(ctx, e.X, e.Y, e.Z, 2.2, 4500*time.Millisecond)
			if res.Arrived || ctx.Err() != nil {
				break
			}
			tb.World.Mu.RLock()
			cur, ok := tb.World.Entities[e.ID]
			if ok {
				cp := *cur
				e = &cp
			}
			tb.World.Mu.RUnlock()
			if !ok {
				break
			}
		}
		tb.Ctrl.LookAt(e.X, e.Y+1.4, e.Z)
		return tb.moveResult("target", res)

	case "wander":
		rad := numArg(args, "radius", 12)
		if rad < 6 {
			rad = 6
		} else if rad > 20 {
			rad = 20
		}
		ways := tb.findWalkableWays()
		var tx, tz float64
		if len(ways) > 0 && rand.Float64() < 0.75 {
			pick := ways[rand.Intn(len(ways))]
			dx := float64(pick.X) - px
			dz := float64(pick.Z) - pz
			l := math.Max(1.0, math.Hypot(dx, dz))
			tx = math.Round(px + (dx/l)*rad)
			tz = math.Round(pz + (dz/l)*rad)
		} else {
			tx = math.Round(px + (rand.Float64()*2-1)*rad)
			tz = math.Round(pz + (rand.Float64()*2-1)*rad)
		}
		ty := tb.surfaceY(int(math.Floor(tx)), int(math.Floor(py)), int(math.Floor(tz)))
		res := tb.Ctrl.Goto(ctx, tx, float64(ty), tz, 2.0, 14*time.Second)
		return tb.moveResult("wander", res)

	default: // point
		_, hasX := args["x"]
		_, hasZ := args["z"]
		if !hasX || !hasZ {
			return map[string]any{"ok": false, "reason": "invalid_coords", "hint": "请提供有效 x、z 坐标"}
		}
		tx := math.Floor(numArg(args, "x", px)) + 0.5
		tz := math.Floor(numArg(args, "z", pz)) + 0.5
		var ty float64
		if _, hasY := args["y"]; hasY {
			ty = math.Floor(numArg(args, "y", py))
		} else {
			ty = float64(tb.surfaceY(int(math.Floor(tx)), int(math.Floor(py)), int(math.Floor(tz))))
		}
		res := tb.Ctrl.Goto(ctx, tx, ty, tz, 0.45, 15*time.Second)
		return tb.moveResult("point", res)
	}
}
